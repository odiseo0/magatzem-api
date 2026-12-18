package importshttp_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	importsapp "github.com/odiseo0/magatzem-api/internal/imports/application"
	importsdomain "github.com/odiseo0/magatzem-api/internal/imports/domain"
	importshttp "github.com/odiseo0/magatzem-api/internal/imports/http"
	importsrepo "github.com/odiseo0/magatzem-api/internal/imports/repository"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invrepo "github.com/odiseo0/magatzem-api/internal/inventory/repository"
	mediaapp "github.com/odiseo0/magatzem-api/internal/media/application"
	mediahttp "github.com/odiseo0/magatzem-api/internal/media/http"
	mediarepo "github.com/odiseo0/magatzem-api/internal/media/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	"github.com/odiseo0/magatzem-api/internal/platform/storage"
	rfidapp "github.com/odiseo0/magatzem-api/internal/rfid/application"
	rfidrepo "github.com/odiseo0/magatzem-api/internal/rfid/repository"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/charmap"
)

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	return uuid.Must(uuid.NewV7())
}

type stubAuthResolver struct {
	tokens map[string]authdomain.Principal
}

func (s stubAuthResolver) AuthenticateBearer(_ context.Context, rawToken string) (authdomain.Principal, error) {
	p, ok := s.tokens[rawToken]
	if !ok {
		return authdomain.Principal{}, authdomain.ErrInvalidToken
	}
	return p, nil
}

type mockS3Obj struct {
	body        []byte
	contentType string
}

func startMockS3(t *testing.T) *httptest.Server {
	t.Helper()
	objects := &sync.Map{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/")
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			objects.Store(key, mockS3Obj{body: b, contentType: r.Header.Get("Content-Type")})
			w.Header().Set("ETag", `"etag-1"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodHead:
			v, ok := objects.Load(key)
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			obj := v.(mockS3Obj)
			w.Header().Set("Content-Type", obj.contentType)
			w.Header().Set("Content-Length", strconv.Itoa(len(obj.body)))
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			v, ok := objects.Load(key)
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			obj := v.(mockS3Obj)
			w.Header().Set("Content-Type", obj.contentType)
			w.Header().Set("Content-Length", strconv.Itoa(len(obj.body)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(obj.body)
		case http.MethodDelete:
			if _, loaded := objects.LoadAndDelete(key); !loaded {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestImportsHTTPE2EWorkflowRBACAndRealWorldTraps(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 8)
	s3Srv := startMockS3(t)
	garage, err := storage.NewGarageClient(storage.GarageConfig{
		Endpoint:        s3Srv.URL,
		Region:          "garage",
		AccessKeyID:     "GK_IMP",
		SecretAccessKey: "SK_IMP",
		UsePathStyle:    true,
	})
	if err != nil {
		t.Fatalf("NewGarageClient: %v", err)
	}

	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	mediaSvc := mediaapp.NewService(pool, mediarepo.NewPostgresRepository(), auditRepo, wsSvc, garage, mediaapp.Config{Bucket: "magatzem-test"})
	invRepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, invRepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, invRepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, invRepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, invRepo, auditRepo, wsSvc)
	rfidSvc := rfidapp.NewService(pool, rfidrepo.NewPostgresRepository(), auditRepo, wsSvc)

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	locSvc.WithClock(func() time.Time { return now })
	supSvc.WithClock(func() time.Time { return now })
	itemSvc.WithClock(func() time.Time { return now })
	movSvc.WithClock(func() time.Time { return now })
	rfidSvc.WithClock(func() time.Time { return now })

	importsSvc := importsapp.NewService(pool, importsrepo.NewPostgresRepository(), auditRepo, wsSvc, mediaSvc, locSvc, supSvc, itemSvc, movSvc, rfidSvc)
	importsSvc.WithClock(func() time.Time { return now })

	mgrID := mustV7(t)
	readerID := mustV7(t)
	wsID := mustV7(t)
	tokID := mustV7(t)

	if err := db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.users (id, email, full_name, password_hash, status)
			VALUES ($1, $3, 'Imp Mgr', 'h', 'active'), ($2, $4, 'Imp Reader', 'h', 'active')
		`, mgrID, readerID, "impmgr-"+mgrID.String()+"@magatzem.test", "imprd-"+readerID.String()+"@magatzem.test"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
			VALUES ($1, 'Centro Logístico', 'Europe/Madrid', 'EUR')
		`, wsID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
			VALUES ($1, $3, $4, 'owner', 'granted', 'granted', 'granted', 'granted'),
			       ($2, $3, $5, 'member', 'granted', 'none', 'none', 'none')
		`, mustV7(t), mustV7(t), wsID, mgrID, readerID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.integration_tokens (id, workspace_id, name, token_prefix, token_hash, scopes, status, created_by_user_id)
			VALUES ($1, $2, 'IntBot', 'mgz_imp', $3, ARRAY['inventory:read','inventory:manage']::text[], 'active', $4)
		`, tokID, wsID, strings.Repeat("b", 64), mgrID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed E2E DB: %v", err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authMw := httputil.Auth(stubAuthResolver{
		tokens: map[string]authdomain.Principal{
			"tok-mgr":  {Kind: authdomain.PrincipalUser, UserID: mgrID},
			"tok-read": {Kind: authdomain.PrincipalUser, UserID: readerID},
			"tok-int":  {Kind: authdomain.PrincipalIntegrationToken, IntegrationTokenID: tokID, WorkspaceID: wsID, Scopes: []string{"inventory:read", "inventory:manage"}},
		},
	}, logger)

	mux := http.NewServeMux()
	mediahttp.NewHandler(mediaSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	importshttp.NewHandler(importsSvc, authMw, wsSvc, logger).RegisterRoutes(mux)

	workerCtx, workerCancel := context.WithCancel(ctx)
	importsSvc.StartWorker(workerCtx, 2, logger)
	defer func() {
		workerCancel()
		importsSvc.WaitWorker()
	}()

	doReq := func(method, path, token string, body any) *httptest.ResponseRecorder {
		var rBody io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rBody = bytes.NewReader(raw)
		}
		req := httptest.NewRequest(method, path, rBody)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Workspace-ID", wsID.String())
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	uploadViaPresign := func(token, mime string, content []byte) (uuid.UUID, int) {
		sum := sha256.Sum256(content)
		presignRec := doReq(http.MethodPost, "/v1/media/presign-upload", token, map[string]any{
			"purpose":   "import_file",
			"mimeType":  mime,
			"byteSize":  len(content),
			"sha256":    hex.EncodeToString(sum[:]),
		})
		if presignRec.Code != http.StatusCreated {
			return uuid.Nil, presignRec.Code
		}
		var pr struct {
			MediaID   uuid.UUID `json:"mediaId"`
			UploadURL string    `json:"uploadUrl"`
		}
		_ = json.Unmarshal(presignRec.Body.Bytes(), &pr)
		putReq, _ := http.NewRequest(http.MethodPut, pr.UploadURL, bytes.NewReader(content))
		putReq.Header.Set("Content-Type", mime)
		putResp, err := http.DefaultClient.Do(putReq)
		if err != nil || putResp.StatusCode != http.StatusOK {
			t.Fatalf("PUT presign S3 failed: err=%v resp=%v", err, putResp)
		}
		_ = putResp.Body.Close()

		confRec := doReq(http.MethodPost, "/v1/media/"+pr.MediaID.String()+"/confirm", token, map[string]any{"sha256": hex.EncodeToString(sum[:])})
		if confRec.Code != http.StatusOK {
			t.Fatalf("confirm upload failed status=%d body=%s", confRec.Code, confRec.Body.String())
		}
		return pr.MediaID, http.StatusCreated
	}

	// 1. RBAC guards on media upload & generic presign-download for import_file & export_report.
	if _, code := uploadViaPresign("tok-read", "text/csv", []byte("a,b\n1,2\n")); code != http.StatusForbidden {
		t.Fatalf("expected 403 for read-only presign-upload import_file, got %d", code)
	}
	if _, code := uploadViaPresign("tok-int", "text/csv", []byte("a,b\n1,2\n")); code != http.StatusForbidden {
		t.Fatalf("expected 403 for integration_token presign-upload import_file, got %d", code)
	}

	// 2. Upload bad Spanish CP-1252 CSV containing EAN-13 scientific notation & #REF! formula trap.
	badCSVUTF8 := "Código;Código de Barras;Nombre;Categoría;Tipo;Unidad Base;Costo;Moneda\r\nBAD-1;7.59123E+12;Guante Bad;EPP;consumable;box;10,50;EUR\r\nBAD-2;8410000000123;#REF!;EPP;consumable;box;10,50;EUR\r\n"
	badCP1252, _ := charmap.Windows1252.NewEncoder().Bytes([]byte(badCSVUTF8))
	badMediaID, code := uploadViaPresign("tok-mgr", "text/csv", badCP1252)
	if code != http.StatusCreated {
		t.Fatalf("presign-upload import_file failed code=%d", code)
	}

	// Generic /v1/media/{id}/presign-download MUST reject import_file with 403 FORBIDDEN_PERMISSION even for owner!
	if rec := doReq(http.MethodGet, "/v1/media/"+badMediaID.String()+"/presign-download", "tok-mgr", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on presign-download import_file, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Reject integration_token & reader on all /v1/imports* routes.
	fakeID := mustV7(t).String()
	for _, ep := range []struct{ m, p string }{
		{http.MethodPost, "/v1/imports"},
		{http.MethodGet, "/v1/imports/" + fakeID},
		{http.MethodPost, "/v1/imports/" + fakeID + "/validate"},
		{http.MethodPost, "/v1/imports/" + fakeID + "/commit"},
		{http.MethodGet, "/v1/imports/" + fakeID + "/error-report"},
		{http.MethodGet, "/v1/imports/mapping-templates"},
		{http.MethodPost, "/v1/imports/mapping-templates"},
		{http.MethodDelete, "/v1/imports/mapping-templates/" + fakeID},
	} {
		for _, tok := range []string{"tok-read", "tok-int"} {
			if rec := doReq(ep.m, ep.p, tok, nil); rec.Code != http.StatusForbidden {
				t.Fatalf("%s %s with %s status=%d want 403", ep.m, ep.p, tok, rec.Code)
			}
		}
	}

	// Preview -> Validate -> ErrorReport flow via HTTP.
	createRec := doReq(http.MethodPost, "/v1/imports", "tok-mgr", map[string]any{
		"entityKind":    "items",
		"sourceMediaId": badMediaID.String(),
		"fileFormat":    "csv",
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /v1/imports bad CSV status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var badJob importsrepo.ImportJob
	_ = json.Unmarshal(createRec.Body.Bytes(), &badJob)

	valRec := doReq(http.MethodPost, "/v1/imports/"+badJob.ID.String()+"/validate", "tok-mgr", map[string]any{
		"decimalFormat": "comma_decimal",
	})
	if valRec.Code != http.StatusOK {
		t.Fatalf("POST validate bad CSV status=%d body=%s", valRec.Code, valRec.Body.String())
	}
	var valDet importsapp.JobDetail
	_ = json.Unmarshal(valRec.Body.Bytes(), &valDet)
	if valDet.Job.ErrorRows != 2 || valDet.Job.ErrorReportMediaID == nil {
		t.Fatalf("expected 2 errors and errorReportMediaId, got %+v", valDet.Job)
	}

	// Export error_report MUST also be blocked via generic /v1/media/presign-download!
	if rec := doReq(http.MethodGet, "/v1/media/"+valDet.Job.ErrorReportMediaID.String()+"/presign-download", "tok-mgr", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on presign-download export_report, got %d", rec.Code)
	}
	// Download via dedicated GET /v1/imports/{jobId}/error-report succeeds and opens cleanly with excelize.
	erRec := doReq(http.MethodGet, "/v1/imports/"+badJob.ID.String()+"/error-report", "tok-mgr", nil)
	if erRec.Code != http.StatusOK {
		t.Fatalf("GET error-report status=%d body=%s", erRec.Code, erRec.Body.String())
	}
	var erDL struct {
		DownloadURL string `json:"downloadUrl"`
	}
	_ = json.Unmarshal(erRec.Body.Bytes(), &erDL)
	resp, err := http.Get(erDL.DownloadURL)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("download error_report S3: err=%v resp=%v", err, resp)
	}
	erBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	xf, err := excelize.OpenReader(bytes.NewReader(erBytes))
	if err != nil {
		t.Fatalf("excelize open error_report: %v", err)
	}
	rows, _ := xf.GetRows("errors")
	_ = xf.Close()
	if len(rows) != 3 {
		t.Fatalf("expected 3 rows in error_report.xlsx, got %d", len(rows))
	}

	// Attempting commit while all_or_nothing & errorRows > 0 MUST fail with 400 VALIDATION_ERROR.
	badCommit := doReq(http.MethodPost, "/v1/imports/"+badJob.ID.String()+"/commit", "tok-mgr", nil)
	if badCommit.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 committing all_or_nothing with errorRows > 0, got %d body=%s", badCommit.Code, badCommit.Body.String())
	}

	// 3. Corrected upload -> Mapping Template save/list -> Validate -> Commit via background worker -> 202 -> poll completed!
	tplRec := doReq(http.MethodPost, "/v1/imports/mapping-templates", "tok-mgr", map[string]any{
		"entityKind": "items",
		"name":       "Plantilla Española",
		"mapping": map[string]string{
			"Código":           "sku",
			"Código de Barras": "barcode",
			"Nombre":           "name",
			"Categoría":        "category",
			"Tipo":             "item_kind",
			"Unidad Base":      "base_unit",
			"Costo":            "last_unit_cost",
			"Moneda":           "currency",
		},
	})
	if tplRec.Code != http.StatusCreated {
		t.Fatalf("POST mapping-template status=%d body=%s", tplRec.Code, tplRec.Body.String())
	}
	var tpl importsrepo.MappingTemplate
	_ = json.Unmarshal(tplRec.Body.Bytes(), &tpl)

	goodCSVUTF8 := "Código;Código de Barras;Nombre;Categoría;Tipo;Unidad Base;Costo;Moneda\r\nSKU-E2E-1;7591234567890;Alcohol Gel 1L;Desinfección;expirable_consumable;bottle;8,90;EUR\r\n"
	goodCP1252, _ := charmap.Windows1252.NewEncoder().Bytes([]byte(goodCSVUTF8))
	goodMediaID, _ := uploadViaPresign("tok-mgr", "text/csv", goodCP1252)

	goodCreate := doReq(http.MethodPost, "/v1/imports", "tok-mgr", map[string]any{
		"entityKind":        "items",
		"sourceMediaId":     goodMediaID.String(),
		"fileFormat":        "csv",
		"mappingTemplateId": tpl.ID.String(),
	})
	if goodCreate.Code != http.StatusCreated {
		t.Fatalf("POST /v1/imports good CSV status=%d body=%s", goodCreate.Code, goodCreate.Body.String())
	}
	var goodJob importsrepo.ImportJob
	_ = json.Unmarshal(goodCreate.Body.Bytes(), &goodJob)

	goodVal := doReq(http.MethodPost, "/v1/imports/"+goodJob.ID.String()+"/validate", "tok-mgr", map[string]any{
		"decimalFormat": "comma_decimal",
	})
	if goodVal.Code != http.StatusOK {
		t.Fatalf("POST validate good CSV status=%d body=%s", goodVal.Code, goodVal.Body.String())
	}

	commitRec := doReq(http.MethodPost, "/v1/imports/"+goodJob.ID.String()+"/commit", "tok-mgr", nil)
	if commitRec.Code != http.StatusAccepted {
		t.Fatalf("POST commit status=%d body=%s", commitRec.Code, commitRec.Body.String())
	}

	deadline := time.Now().Add(15 * time.Second)
	var finalStatus importsdomain.JobStatus
	for time.Now().Before(deadline) {
		getRec := doReq(http.MethodGet, "/v1/imports/"+goodJob.ID.String(), "tok-mgr", nil)
		if getRec.Code != http.StatusOK {
			t.Fatalf("GET job status=%d", getRec.Code)
		}
		var d importsapp.JobDetail
		_ = json.Unmarshal(getRec.Body.Bytes(), &d)
		finalStatus = d.Job.Status
		if finalStatus == importsdomain.JobStatusCompleted || finalStatus == importsdomain.JobStatusFailed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if finalStatus != importsdomain.JobStatusCompleted {
		t.Fatalf("expected final job status completed, got %q", finalStatus)
	}

	// Verify item landed in catalog with preserved Spanish UTF-8 name, barcode text, and exact decimal cost.
	looked, err := itemSvc.Lookup(ctx, authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: mgrID}, wsID, "7591234567890", "")
	if err != nil || looked.Item.Name != "Alcohol Gel 1L" || looked.Item.LastUnitCost == nil || *looked.Item.LastUnitCost != "8.90" {
		t.Fatalf("committed item mismatch: %+v err=%v", looked, err)
	}

	// Delete mapping template cleanly.
	if delRec := doReq(http.MethodDelete, "/v1/imports/mapping-templates/"+tpl.ID.String(), "tok-mgr", nil); delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE mapping-template status=%d want 204", delRec.Code)
	}
}
