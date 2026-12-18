package application_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	analyticsapp "github.com/odiseo0/magatzem-api/internal/analytics/application"
	analyticsrepo "github.com/odiseo0/magatzem-api/internal/analytics/repository"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/exports/application"
	exportshttp "github.com/odiseo0/magatzem-api/internal/exports/http"
	"github.com/odiseo0/magatzem-api/internal/exports/repository"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invrepo "github.com/odiseo0/magatzem-api/internal/inventory/repository"
	mediaapp "github.com/odiseo0/magatzem-api/internal/media/application"
	mediadomain "github.com/odiseo0/magatzem-api/internal/media/domain"
	mediarepo "github.com/odiseo0/magatzem-api/internal/media/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	platformpdf "github.com/odiseo0/magatzem-api/internal/platform/pdf"
	"github.com/odiseo0/magatzem-api/internal/platform/storage"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
	"github.com/xuri/excelize/v2"
)

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

type mockS3Obj struct {
	body        []byte
	contentType string
}

func startMockS3(t *testing.T) (*httptest.Server, *sync.Map) {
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
	return srv, objects
}

type capturedGotenbergCall struct {
	files map[string][]byte
}

func startMockGotenberg(t *testing.T) (*httptest.Server, *[]capturedGotenbergCall, *sync.Mutex) {
	t.Helper()
	var (
		mu    sync.Mutex
		calls []capturedGotenbergCall
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/forms/chromium/convert/html" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mr, err := r.MultipartReader()
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		files := make(map[string][]byte)
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			data, _ := io.ReadAll(part)
			if part.FileName() != "" {
				files[part.FileName()] = data
			}
		}
		mu.Lock()
		calls = append(calls, capturedGotenbergCall{files: files})
		mu.Unlock()

		w.Header().Set("Content-Type", "application/pdf")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("%PDF-1.7\n%MockGotenberg\n%%EOF\n"))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls, &mu
}

type stubAuth struct {
	tokens map[string]authdomain.Principal
}

func (s stubAuth) AuthenticateBearer(_ context.Context, rawToken string) (authdomain.Principal, error) {
	p, ok := s.tokens[rawToken]
	if !ok {
		return authdomain.Principal{}, authdomain.ErrInvalidToken
	}
	return p, nil
}

func TestExportsSyncPDFsTemplatesAsyncWorkerAndRBAC(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 6)
	s3Srv, _ := startMockS3(t)
	gotSrv, gotCalls, gotMu := startMockGotenberg(t)

	garageClient, err := storage.NewGarageClient(storage.GarageConfig{
		Endpoint:        s3Srv.URL,
		Region:          "garage",
		AccessKeyID:     "GK_EXP",
		SecretAccessKey: "SK_EXP",
		UsePathStyle:    true,
	})
	if err != nil {
		t.Fatalf("NewGarageClient: %v", err)
	}
	gotClient, err := platformpdf.NewGotenbergClient(platformpdf.GotenbergConfig{
		URL:            gotSrv.URL,
		Timeout:        10 * time.Second,
		MaxConcurrency: 2,
	})
	if err != nil {
		t.Fatalf("NewGotenbergClient: %v", err)
	}

	wsID := mustV7(t)
	mgrID := mustV7(t)
	readOnlyID := mustV7(t)
	analyticsOnlyID := mustV7(t)
	tokID := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES
			($1, 'https://auth.test/', 'sub-exp-mgr', 'exp-mgr@magatzem.test', NULL, 'Exp Manager', 'active'),
			($2, 'https://auth.test/', 'sub-exp-rd', 'exp-rd@magatzem.test', NULL, 'Exp Reader', 'active'),
			($3, 'https://auth.test/', 'sub-exp-ana', 'exp-ana@magatzem.test', NULL, 'Exp Analytics', 'active')
	`, mgrID, readOnlyID, analyticsOnlyID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Almacén Exportación', 'UTC', 'EUR')
	`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $4, $5, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($2, $4, $6, 'member', 'granted', 'none', 'none', 'none'),
			($3, $4, $7, 'member', 'none', 'none', 'none', 'granted')
	`, mustV7(t), mustV7(t), mustV7(t), wsID, mgrID, readOnlyID, analyticsOnlyID); err != nil {
		t.Fatalf("seed members: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.integration_tokens (id, workspace_id, name, token_prefix, token_hash, scopes, status, created_by_user_id)
		VALUES ($1, $2, 'Scanner', 'mgz_sc', repeat('a', 64), ARRAY['inventory:read','inventory:manage']::text[], 'active', $3)
	`, tokID, wsID, mgrID); err != nil {
		t.Fatalf("seed token: %v", err)
	}

	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	mediaSvc := mediaapp.NewService(pool, mediarepo.NewPostgresRepository(), auditRepo, wsSvc, garageClient, mediaapp.Config{
		Bucket:      "magatzem-media",
		UploadTTL:   5 * time.Minute,
		DownloadTTL: 5 * time.Minute,
	})
	analyticsSvc := analyticsapp.NewService(pool, analyticsrepo.NewPostgresRepository(), wsSvc)
	invRepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, invRepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, invRepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, invRepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, invRepo, auditRepo, wsSvc)
	incSvc := invapp.NewIncidentService(pool, invRepo, auditRepo, wsSvc)
	ccSvc := invapp.NewCycleCountService(pool, invRepo, movSvc, auditRepo, wsSvc)
	restockSvc := invapp.NewRestockService(pool, invRepo, movSvc, incSvc, auditRepo, wsSvc)

	mgr := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: mgrID}
	loc, err := locSvc.Create(ctx, mgr, wsID, invapp.CreateLocationInput{
		Name: "Estante A1", Code: "EST-A1", LocationType: invdomain.LocationTypeRack,
	})
	if err != nil {
		t.Fatalf("CreateLocation: %v", err)
	}
	sup, err := supSvc.Create(ctx, mgr, wsID, invapp.CreateSupplierInput{Name: "Proveedor Formula =1+1"})
	if err != nil {
		t.Fatalf("CreateSupplier: %v", err)
	}

	// Upload a local photo via StoreServerAsset with item_photo purpose so catalog_visual attaches it.
	photoAsset, err := mediaSvc.StoreServerAsset(ctx, wsID, mgrID, mediadomain.PurposeItemPhoto, "image/webp", []byte("RIFF-MOCK-WEBP-IMG"), "media.test_photo")
	if err != nil {
		t.Fatalf("StoreServerAsset photo: %v", err)
	}
	sku1 := "00458"
	bc1 := "7591234567890"
	cost1 := "12.50"
	sale1 := "19.90"
	curr := "EUR"
	item, err := itemSvc.Create(ctx, mgr, wsID, invapp.CreateItemInput{
		SKU:                 &sku1,
		Barcode:             &bc1,
		Name:                `=HYPERLINK("http://evil","Guantes")`,
		PhotoMediaID:        &photoAsset.ID,
		ItemKind:            invdomain.ItemKindConsumable,
		Category:            "EPI",
		BaseUnit:            invdomain.BaseUnitBox,
		PreferredSupplierID: &sup.ID,
		DefaultLocationID:   &loc.ID,
		LastUnitCost:        &cost1,
		LastSalePrice:       &sale1,
		Currency:            &curr,
	})
	if err != nil {
		t.Fatalf("CreateItem: %v", err)
	}

	if _, err := movSvc.Record(ctx, mgr, wsID, invapp.RecordMovementInput{
		ItemID:        item.ID,
		LocationID:    loc.ID,
		MovementKind:  invdomain.MovementPurchaseIn,
		CaptureMethod: invdomain.CaptureMethodManual,
		QtyDelta:      20,
		UnitCost:      &cost1,
		Currency:      &curr,
	}); err != nil {
		t.Fatalf("Record purchase_in: %v", err)
	}
	if _, err := movSvc.Record(ctx, mgr, wsID, invapp.RecordMovementInput{
		ItemID:        item.ID,
		LocationID:    loc.ID,
		MovementKind:  invdomain.MovementSaleOut,
		CaptureMethod: invdomain.CaptureMethodBarcode,
		QtyDelta:      -3,
		UnitSalePrice: &sale1,
		Currency:      &curr,
	}); err != nil {
		t.Fatalf("Record sale_out: %v", err)
	}

	order, err := restockSvc.Create(ctx, mgr, wsID, invapp.CreateRestockOrderInput{
		SupplierID: &sup.ID,
		Items:      []invapp.RestockOrderItemInput{{ItemID: item.ID, DestinationLocationID: &loc.ID, RequestedQty: 10, UnitCost: &cost1, Currency: &curr}},
	})
	if err != nil {
		t.Fatalf("CreateOrder: %v", err)
	}
	cc, err := ccSvc.Start(ctx, mgr, wsID, invapp.StartCycleCountInput{LocationID: &loc.ID})
	if err != nil {
		t.Fatalf("StartCycleCount: %v", err)
	}

	expSvc, err := application.NewService(pool, repository.NewPostgresRepository(), auditRepo, wsSvc, mediaSvc, analyticsSvc, gotClient)
	if err != nil {
		t.Fatalf("NewService exports: %v", err)
	}

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	authMw := httputil.Auth(stubAuth{
		tokens: map[string]authdomain.Principal{
			"tok-mgr":  mgr,
			"tok-read": {Kind: authdomain.PrincipalUser, UserID: readOnlyID},
			"tok-ana":  {Kind: authdomain.PrincipalUser, UserID: analyticsOnlyID},
			"tok-int":  {Kind: authdomain.PrincipalIntegrationToken, WorkspaceID: wsID, IntegrationTokenID: tokID, Scopes: []string{"inventory:read", "inventory:manage"}},
		},
	}, logger)

	mux := http.NewServeMux()
	exportshttp.NewHandler(expSvc, authMw, wsSvc, logger).RegisterRoutes(mux)

	doReq := func(method, path, tok string, body any) *httptest.ResponseRecorder {
		var rBody io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rBody = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, rBody)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Workspace-Id", wsID.String())
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Integration token is rejected with 403 on every export/template/PDF endpoint.
	for _, ep := range []struct{ method, path string }{
		{http.MethodGet, "/v1/imports/templates/items/xlsx"},
		{http.MethodGet, "/v1/restock-orders/" + order.ID.String() + "/pdf"},
		{http.MethodGet, "/v1/cycle-counts/" + cc.ID.String() + "/pdf"},
		{http.MethodGet, "/v1/analytics/weekly-kpis/pdf"},
		{http.MethodPost, "/v1/exports/labels/pdf"},
		{http.MethodPost, "/v1/exports"},
	} {
		rec := doReq(ep.method, ep.path, "tok-int", nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("integration_token %s %s got %d, want 403", ep.method, ep.path, rec.Code)
		}
	}

	// 2. Smart .xlsx template requires inventory_manage (403 for inventory_read, 200 valid xlsx for manager).
	if rec := doReq(http.MethodGet, "/v1/imports/templates/items/xlsx", "tok-read", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("template as inventory_read got %d, want 403", rec.Code)
	}
	recTpl := doReq(http.MethodGet, "/v1/imports/templates/items/xlsx", "tok-mgr", nil)
	if recTpl.Code != http.StatusOK || !strings.Contains(recTpl.Header().Get("Content-Disposition"), "items-template.xlsx") {
		t.Fatalf("template download got %d cd=%q", recTpl.Code, recTpl.Header().Get("Content-Disposition"))
	}
	if _, err := excelize.OpenReader(bytes.NewReader(recTpl.Body.Bytes())); err != nil {
		t.Fatalf("downloaded template is invalid xlsx: %v", err)
	}

	// 3. Synchronous PDFs work for authorized users, while inventory_read without analytics_read gets 403 on weekly-kpis/pdf.
	for _, path := range []string{
		"/v1/restock-orders/" + order.ID.String() + "/pdf",
		"/v1/cycle-counts/" + cc.ID.String() + "/pdf",
	} {
		rec := doReq(http.MethodGet, path, "tok-read", nil)
		if rec.Code != http.StatusOK || !bytes.HasPrefix(rec.Body.Bytes(), []byte("%PDF-")) {
			t.Fatalf("sync PDF %s got %d body=%s", path, rec.Code, rec.Body.String())
		}
	}
	if rec := doReq(http.MethodGet, "/v1/analytics/weekly-kpis/pdf", "tok-read", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("weekly-kpis/pdf without analytics_read got %d, want 403", rec.Code)
	}
	if rec := doReq(http.MethodGet, "/v1/analytics/weekly-kpis/pdf", "tok-ana", nil); rec.Code != http.StatusOK {
		t.Fatalf("weekly-kpis/pdf as analytics_read-only got %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodGet, "/v1/analytics/weekly-kpis/pdf", "tok-mgr", nil); rec.Code != http.StatusOK {
		t.Fatalf("weekly-kpis/pdf as owner got %d body=%s", rec.Code, rec.Body.String())
	}
	recLbl := doReq(http.MethodPost, "/v1/exports/labels/pdf", "tok-read", map[string]any{
		"preset":      "thermal_50x30",
		"itemIds":     []string{item.ID.String()},
		"locationIds": []string{loc.ID.String()},
	})
	if recLbl.Code != http.StatusOK || !bytes.HasPrefix(recLbl.Body.Bytes(), []byte("%PDF-")) {
		t.Fatalf("labels/pdf got %d body=%s", recLbl.Code, recLbl.Body.String())
	}

	// 4. Async export RBAC:
	// - inventory_read gets 403 on analytics exports
	// - analytics_read-only CAN export/download analytics exports and gets 403 on operational exports.
	if rec := doReq(http.MethodPost, "/v1/exports", "tok-read", map[string]any{
		"reportKind": "abc_classification",
		"format":     "xlsx",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /v1/exports abc_classification without analytics_read got %d, want 403", rec.Code)
	}
	if rec := doReq(http.MethodPost, "/v1/exports", "tok-ana", map[string]any{
		"reportKind": "inventory_stock",
		"format":     "xlsx",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /v1/exports inventory_stock as analytics_read-only got %d, want 403", rec.Code)
	}

	// Manager & analytics-only create async jobs: inventory_stock (xlsx), kardex_movements (csv ;), catalog_visual (pdf), abc_classification (pdf 180d).
	createJob := func(tok string, payload map[string]any) repository.ExportJob {
		rec := doReq(http.MethodPost, "/v1/exports", tok, payload)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("POST /v1/exports %+v got %d body=%s, want 202", payload, rec.Code, rec.Body.String())
		}
		var j repository.ExportJob
		if err := json.Unmarshal(rec.Body.Bytes(), &j); err != nil {
			t.Fatalf("decode export job: %v", err)
		}
		return j
	}
	jobStock := createJob("tok-read", map[string]any{"reportKind": "inventory_stock", "format": "xlsx"})
	jobKardex := createJob("tok-read", map[string]any{"reportKind": "kardex_movements", "format": "csv", "delimiter": ";"})
	jobCat := createJob("tok-mgr", map[string]any{"reportKind": "catalog_visual", "format": "pdf"})
	jobABC := createJob("tok-ana", map[string]any{"reportKind": "abc_classification", "format": "pdf", "windowDays": 180})

	// inventory_read gets 403 inspecting/downloading analytics job; analytics_read-only gets 403 inspecting/downloading operational job.
	if rec := doReq(http.MethodGet, "/v1/exports/"+jobABC.ID.String(), "tok-read", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("GET analytics export job by inventory_read got %d, want 403", rec.Code)
	}
	if rec := doReq(http.MethodGet, "/v1/exports/"+jobABC.ID.String()+"/download", "tok-read", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("download analytics export job by inventory_read got %d, want 403", rec.Code)
	}
	if rec := doReq(http.MethodGet, "/v1/exports/"+jobStock.ID.String(), "tok-ana", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("GET operational export job by analytics_read-only got %d, want 403", rec.Code)
	}
	if rec := doReq(http.MethodGet, "/v1/exports/"+jobStock.ID.String()+"/download", "tok-ana", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("download operational export job by analytics_read-only got %d, want 403", rec.Code)
	}

	// Run worker via StartWorker + clean WaitWorker drain on cancel!
	workerCtx, cancelWorker := context.WithCancel(ctx)
	expSvc.StartWorker(workerCtx, 2, logger)

	waitCompleted := func(tok string, jobID uuid.UUID) repository.ExportJob {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			rec := doReq(http.MethodGet, "/v1/exports/"+jobID.String(), tok, nil)
			if rec.Code == http.StatusOK {
				var j repository.ExportJob
				_ = json.Unmarshal(rec.Body.Bytes(), &j)
				if j.Status == "completed" {
					return j
				}
				if j.Status == "failed" {
					t.Fatalf("export job %s failed: %v", jobID, j.ErrorMessage)
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for export job %s", jobID)
		return repository.ExportJob{}
	}

	doneStock := waitCompleted("tok-read", jobStock.ID)
	doneKardex := waitCompleted("tok-read", jobKardex.ID)
	doneCat := waitCompleted("tok-mgr", jobCat.ID)
	doneABC := waitCompleted("tok-ana", jobABC.ID)

	cancelWorker()
	expSvc.WaitWorker()

	// Verify presigned downloads from mock S3 for each completed job.
	fetchDownload := func(tok string, jobID uuid.UUID) []byte {
		rec := doReq(http.MethodGet, "/v1/exports/"+jobID.String()+"/download", tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("download %s got %d body=%s", jobID, rec.Code, rec.Body.String())
		}
		var dl mediaapp.PresignDownloadResult
		_ = json.Unmarshal(rec.Body.Bytes(), &dl)
		resp, err := http.Get(dl.DownloadURL)
		if err != nil {
			t.Fatalf("GET mock S3 %s: %v", dl.DownloadURL, err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return b
	}

	stockXLSX := fetchDownload("tok-read", doneStock.ID)
	fStock, err := excelize.OpenReader(bytes.NewReader(stockXLSX))
	if err != nil {
		t.Fatalf("OpenReader stock xlsx: %v", err)
	}
	gotItemName, _ := fStock.GetCellValue("inventory_stock", "C2")
	_ = fStock.Close()
	if !strings.HasPrefix(gotItemName, "'=HYPERLINK") {
		t.Fatalf("inventory_stock xlsx did not neutralize formula injection: got %q", gotItemName)
	}

	kardexCSV := fetchDownload("tok-read", doneKardex.ID)
	if !bytes.HasPrefix(kardexCSV, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("kardex CSV missing UTF-8 BOM")
	}
	if !strings.Contains(string(kardexCSV[3:]), ";-3;") {
		t.Fatalf("kardex CSV expected semicolon delimiter and numeric -3 delta, got %q", string(kardexCSV[3:]))
	}

	catPDF := fetchDownload("tok-mgr", doneCat.ID)
	if !bytes.HasPrefix(catPDF, []byte("%PDF-")) {
		t.Fatal("catalog_visual did not produce PDF")
	}
	// Verify mock Gotenberg received local multipart attachment img_0001.webp!
	gotMu.Lock()
	foundLocalImg := false
	for _, c := range *gotCalls {
		if b, ok := c.files["img_0001.webp"]; ok && string(b) == "RIFF-MOCK-WEBP-IMG" {
			foundLocalImg = true
		}
	}
	gotMu.Unlock()
	if !foundLocalImg {
		t.Fatal("expected catalog_visual Gotenberg call to attach local img_0001.webp from Garage")
	}

	abcPDF := fetchDownload("tok-ana", doneABC.ID)
	if !bytes.HasPrefix(abcPDF, []byte("%PDF-")) {
		t.Fatal("abc_classification pdf did not produce PDF")
	}

	// 5. Optional Gotenberg unset -> PDF endpoints return 503 INTERNAL_ERROR for authorized users,
	// while unauthorized users still receive 403 FORBIDDEN_PERMISSION first, and Excel/CSV still work.
	expNoPDF, err := application.NewService(pool, repository.NewPostgresRepository(), auditRepo, wsSvc, mediaSvc, analyticsSvc, nil)
	if err != nil {
		t.Fatalf("NewService without PDF: %v", err)
	}
	muxNoPDF := http.NewServeMux()
	exportshttp.NewHandler(expNoPDF, authMw, wsSvc, logger).RegisterRoutes(muxNoPDF)

	reqPDF403 := httptest.NewRequest(http.MethodGet, "/v1/restock-orders/"+order.ID.String()+"/pdf", nil)
	reqPDF403.Header.Set("Authorization", "Bearer tok-ana")
	reqPDF403.Header.Set("X-Workspace-Id", wsID.String())
	recPDF403 := httptest.NewRecorder()
	muxNoPDF.ServeHTTP(recPDF403, reqPDF403)
	if recPDF403.Code != http.StatusForbidden {
		t.Fatalf("unauthorized PDF without Gotenberg got %d body=%s, want 403", recPDF403.Code, recPDF403.Body.String())
	}

	reqPDF503 := httptest.NewRequest(http.MethodGet, "/v1/restock-orders/"+order.ID.String()+"/pdf", nil)
	reqPDF503.Header.Set("Authorization", "Bearer tok-read")
	reqPDF503.Header.Set("X-Workspace-Id", wsID.String())
	recPDF503 := httptest.NewRecorder()
	muxNoPDF.ServeHTTP(recPDF503, reqPDF503)
	if recPDF503.Code != http.StatusServiceUnavailable || !strings.Contains(recPDF503.Body.String(), httputil.CodeInternalError) {
		t.Fatalf("PDF without Gotenberg got %d body=%s, want 503 INTERNAL_ERROR", recPDF503.Code, recPDF503.Body.String())
	}

	reqTplOK := httptest.NewRequest(http.MethodGet, "/v1/imports/templates/locations/xlsx", nil)
	reqTplOK.Header.Set("Authorization", "Bearer tok-mgr")
	reqTplOK.Header.Set("X-Workspace-Id", wsID.String())
	recTplOK := httptest.NewRecorder()
	muxNoPDF.ServeHTTP(recTplOK, reqTplOK)
	if recTplOK.Code != http.StatusOK {
		t.Fatalf("template without Gotenberg got %d, want 200", recTplOK.Code)
	}
}
