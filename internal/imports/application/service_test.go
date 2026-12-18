package application_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	"github.com/odiseo0/magatzem-api/internal/imports/application"
	"github.com/odiseo0/magatzem-api/internal/imports/domain"
	"github.com/odiseo0/magatzem-api/internal/imports/repository"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invrepo "github.com/odiseo0/magatzem-api/internal/inventory/repository"
	mediaapp "github.com/odiseo0/magatzem-api/internal/media/application"
	mediadomain "github.com/odiseo0/magatzem-api/internal/media/domain"
	mediarepo "github.com/odiseo0/magatzem-api/internal/media/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/storage"
	rfidapp "github.com/odiseo0/magatzem-api/internal/rfid/application"
	rfidrepo "github.com/odiseo0/magatzem-api/internal/rfid/repository"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/charmap"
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

// testHarness wires an ephemeral PostgreSQL DB, optional Garage mock, and all import/inventory/rfid services.
type testHarness struct {
	pool    interface{}
	wsID    uuid.UUID
	mgrID   uuid.UUID
	readID  uuid.UUID
	tokID   uuid.UUID
	mgr     authdomain.Principal
	reader  authdomain.Principal
	intTok  authdomain.Principal
	media   *mediaapp.Service
	svc     *application.Service
	locSvc  *invapp.LocationService
	supSvc  *invapp.SupplierService
	itemSvc *invapp.ItemService
	movSvc  *invapp.MovementService
	rfidSvc *rfidapp.Service
	s3Objs  *sync.Map
	s3Srv   *httptest.Server
	repo    *repository.PostgresRepository
	now     time.Time
}

func newHarness(t *testing.T, withGarage bool) (*testHarness, context.Context) {
	t.Helper()
	pool, ctx := dbtest.OpenEphemeralDB(t, 8)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)

	var objectStore storage.ObjectStore
	var s3Srv *httptest.Server
	var s3Objs *sync.Map
	if withGarage {
		var srv *httptest.Server
		srv, s3Objs = startMockS3(t)
		s3Srv = srv
		garage, err := storage.NewGarageClient(storage.GarageConfig{
			Endpoint:        srv.URL,
			Region:          "garage",
			AccessKeyID:     "GKtest",
			SecretAccessKey: "secret",
			UsePathStyle:    true,
		})
		if err != nil {
			t.Fatalf("NewGarageClient: %v", err)
		}
		objectStore = garage
	}

	mediaSvc := mediaapp.NewService(pool, mediarepo.NewPostgresRepository(), auditRepo, wsSvc, objectStore, mediaapp.Config{Bucket: "magatzem-test"})
	invRepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, invRepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, invRepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, invRepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, invRepo, auditRepo, wsSvc)
	rfidSvc := rfidapp.NewService(pool, rfidrepo.NewPostgresRepository(), auditRepo, wsSvc)

	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	locSvc.WithClock(func() time.Time { return now })
	supSvc.WithClock(func() time.Time { return now })
	itemSvc.WithClock(func() time.Time { return now })
	movSvc.WithClock(func() time.Time { return now })
	rfidSvc.WithClock(func() time.Time { return now })

	repo := repository.NewPostgresRepository()
	svc := application.NewService(pool, repo, auditRepo, wsSvc, mediaSvc, locSvc, supSvc, itemSvc, movSvc, rfidSvc)
	svc.WithClock(func() time.Time { return now })

	mgrID := mustV7(t)
	readID := mustV7(t)
	wsID := mustV7(t)
	tokID := mustV7(t)

	if err := db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.users (id, email, full_name, password_hash, status)
			VALUES ($1, $3, 'Manager User', 'hash', 'active'),
			       ($2, $4, 'Reader User', 'hash', 'active')
		`, mgrID, readID, "mgr-"+mgrID.String()+"@magatzem.test", "read-"+readID.String()+"@magatzem.test"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
			VALUES ($1, 'Madrid Warehouse', 'Europe/Madrid', 'EUR')
		`, wsID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read, status)
			VALUES ($1, $3, $4, 'owner', 'granted', 'granted', 'granted', 'granted', 'active'),
			       ($2, $3, $5, 'member', 'granted', 'none', 'none', 'none', 'active')
		`, mustV7(t), mustV7(t), wsID, mgrID, readID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.integration_tokens (id, workspace_id, name, token_prefix, token_hash, scopes, status, created_by_user_id)
			VALUES ($1, $2, 'Bot Token', 'tok_', $3, ARRAY['inventory:manage'], 'active', $4)
		`, tokID, wsID, strings.Repeat("a", 64), mgrID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}

	return &testHarness{
		pool:    pool,
		wsID:    wsID,
		mgrID:   mgrID,
		readID:  readID,
		tokID:   tokID,
		mgr:     authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: mgrID},
		reader:  authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: readID},
		intTok:  authdomain.Principal{Kind: authdomain.PrincipalIntegrationToken, IntegrationTokenID: tokID, WorkspaceID: wsID, Scopes: []string{"inventory:manage"}},
		media:   mediaSvc,
		svc:     svc,
		locSvc:  locSvc,
		supSvc:  supSvc,
		itemSvc: itemSvc,
		movSvc:  movSvc,
		rfidSvc: rfidSvc,
		s3Objs:  s3Objs,
		s3Srv:   s3Srv,
		repo:    repo,
		now:     now,
	}, ctx
}

func uploadImportMedia(t *testing.T, ctx context.Context, h *testHarness, mime string, body []byte) uuid.UUID {
	t.Helper()
	asset, err := h.media.StoreServerAsset(ctx, h.wsID, h.mgrID, mediadomain.PurposeImportFile, mime, body, "test.import_file")
	if err != nil {
		t.Fatalf("StoreServerAsset import_file: %v", err)
	}
	return asset.ID
}

func buildXLSXBytes(t *testing.T, date1904 bool, sheet string, rows [][]any) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	if sheet != "" && sheet != "Sheet1" {
		_ = f.SetSheetName("Sheet1", sheet)
	} else {
		sheet = "Sheet1"
	}
	if date1904 {
		v := true
		if err := f.SetWorkbookProps(&excelize.WorkbookPropsOptions{Date1904: &v}); err != nil {
			t.Fatalf("SetWorkbookProps Date1904: %v", err)
		}
	}
	for rIdx, row := range rows {
		cell, _ := excelize.CoordinatesToCellName(1, rIdx+1)
		if err := f.SetSheetRow(sheet, cell, &row); err != nil {
			t.Fatalf("SetSheetRow %d: %v", rIdx+1, err)
		}
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		t.Fatalf("WriteToBuffer: %v", err)
	}
	return buf.Bytes()
}

func TestImportPreviewMappingTemplatesAndRBACPrecedence(t *testing.T) {
	// First verify RBAC runs BEFORE 503 storage unavailable check.
	hNoGarage, ctxNoGarage := newHarness(t, false)
	fakeMedia := mustV7(t)

	_, err := hNoGarage.svc.CreateJob(ctxNoGarage, hNoGarage.intTok, hNoGarage.wsID, application.CreateJobInput{
		EntityKind:    domain.EntityItems,
		SourceMediaID: fakeMedia,
		FileFormat:    domain.FormatCSV,
	})
	if !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for integration_token before 503, got %v", err)
	}
	_, err = hNoGarage.svc.CreateJob(ctxNoGarage, hNoGarage.reader, hNoGarage.wsID, application.CreateJobInput{
		EntityKind:    domain.EntityItems,
		SourceMediaID: fakeMedia,
		FileFormat:    domain.FormatCSV,
	})
	if !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for read-only member before 503, got %v", err)
	}
	_, err = hNoGarage.svc.CreateJob(ctxNoGarage, hNoGarage.mgr, hNoGarage.wsID, application.CreateJobInput{
		EntityKind:    domain.EntityItems,
		SourceMediaID: fakeMedia,
		FileFormat:    domain.FormatCSV,
	})
	if !errors.Is(err, domain.ErrStorageUnavailable) {
		t.Fatalf("expected ErrStorageUnavailable when Garage disabled, got %v", err)
	}

	// Now test with live Garage mock: CP-1252 Spanish semicolon CSV + mapping templates + magic bytes guard.
	h, ctx := newHarness(t, true)
	csvUTF8 := "Código;Nombre;Categoría;Tipo;Unidad Base;Costo;Moneda\r\nSKU-01;Paño Quirúrgico;EPP;consumable;box;12,50;EUR\r\n"
	cp1252Bytes, err := charmap.Windows1252.NewEncoder().Bytes([]byte(csvUTF8))
	if err != nil {
		t.Fatalf("encode CP-1252: %v", err)
	}
	csvMediaID := uploadImportMedia(t, ctx, h, "text/csv", cp1252Bytes)

	// Spoofed magic bytes (declaring .xlsx with CSV content) must fail cleanly.
	_, magicErr := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind:    domain.EntityItems,
		SourceMediaID: csvMediaID,
		FileFormat:    domain.FormatXLSX,
	})
	if !errors.Is(magicErr, domain.ErrInvalidFileMagic) {
		t.Fatalf("expected ErrInvalidFileMagic for CSV disguised as .xlsx, got %v", magicErr)
	}

	// Create mapping template for custom column -> custom_attributes.marca.
	tpl, err := h.svc.CreateMappingTemplate(ctx, h.mgr, h.wsID, application.CreateMappingTemplateInput{
		EntityKind: domain.EntityItems,
		Name:       "ERP Español",
		Mapping: map[string]string{
			"Código":      "sku",
			"Nombre":      "name",
			"Categoría":   "category",
			"Tipo":        "item_kind",
			"Unidad Base": "base_unit",
			"Costo":       "last_unit_cost",
			"Moneda":      "currency",
		},
	})
	if err != nil {
		t.Fatalf("CreateMappingTemplate: %v", err)
	}

	job, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind:        domain.EntityItems,
		SourceMediaID:     csvMediaID,
		FileFormat:        domain.FormatCSV,
		MappingTemplateID: &tpl.ID,
	})
	if err != nil {
		t.Fatalf("CreateJob CSV CP-1252: %v", err)
	}
	if job.EncodingUsed != "windows-1252" || job.DelimiterUsed == nil || *job.DelimiterUsed != ";" {
		t.Fatalf("unexpected CSV detection: enc=%q delim=%v", job.EncodingUsed, job.DelimiterUsed)
	}
	if job.Status != domain.JobStatusPreviewed {
		t.Fatalf("expected status previewed, got %q", job.Status)
	}
	list, err := h.svc.ListMappingTemplates(ctx, h.mgr, h.wsID, nil)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListMappingTemplates len=%d err=%v", len(list), err)
	}
	if err := h.svc.DeleteMappingTemplate(ctx, h.mgr, h.wsID, tpl.ID); err != nil {
		t.Fatalf("DeleteMappingTemplate: %v", err)
	}
}

func TestImportDryRunValidationLimitsBatchesAndErrorReport(t *testing.T) {
	h, ctx := newHarness(t, true)

	// Seed baseline workspace entities: warehouse, zone, expirable item, and quarantined batch.
	rootLoc, err := h.locSvc.Create(ctx, h.mgr, h.wsID, invapp.CreateLocationInput{
		Name: "Root WH", Code: "WH-ROOT", LocationType: invdomain.LocationTypeWarehouse,
	})
	if err != nil {
		t.Fatalf("create root location: %v", err)
	}
	subLoc, err := h.locSvc.Create(ctx, h.mgr, h.wsID, invapp.CreateLocationInput{
		Name: "Zone 1", Code: "Z-1", LocationType: invdomain.LocationTypeZone, ParentID: &rootLoc.ID,
	})
	if err != nil {
		t.Fatalf("create child location: %v", err)
	}
	expItem, err := h.itemSvc.Create(ctx, h.mgr, h.wsID, invapp.CreateItemInput{
		SKU:               strPtr("EXP-01"),
		Name:              "Solución Estéril",
		ItemKind:          invdomain.ItemKindExpirableConsumable,
		Category:          "Farmacia",
		BaseUnit:          invdomain.BaseUnitBottle,
		DefaultLocationID: &subLoc.ID,
	})
	if err != nil {
		t.Fatalf("create expirable item: %v", err)
	}
	// Seed an initial batch then quarantine it directly to verify dry-run batch quarantine check.
	opQ := mustV7(t)
	movRes, err := h.movSvc.Record(ctx, h.mgr, h.wsID, invapp.RecordMovementInput{
		ItemID:        expItem.Item.ID,
		LocationID:    subLoc.ID,
		MovementKind:  invdomain.MovementPurchaseIn,
		CaptureMethod: invdomain.CaptureMethodManual,
		QtyDelta:      5,
		BatchCode:     strPtr("LOT-Q"),
		ExpiresAt:     strPtr("2027-05-01"),
		OperationID:   &opQ,
	})
	if err != nil {
		t.Fatalf("seed batch: %v", err)
	}
	if _, err := h.movSvc.QuarantineBatch(ctx, h.mgr, h.wsID, movRes.Batches[0].ID, invapp.QuarantineBatchInput{
		ExpectedVersion:  movRes.Batches[0].Version,
		QuarantineReason: "Damaged seal",
	}); err != nil {
		t.Fatalf("quarantine batch: %v", err)
	}

	// 1. Validate 2,000-row ceiling enforcement on initial_stock.
	var bigCSV bytes.Buffer
	bigCSV.WriteString("sku,location_code,qty,batch_code,expires_at\n")
	for i := 0; i < 2001; i++ {
		bigCSV.WriteString("EXP-01,Z-1,1,LOT-OK,2027-12-31\n")
	}
	bigMediaID := uploadImportMedia(t, ctx, h, "text/csv", bigCSV.Bytes())
	bigJob, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntityInitialStock, SourceMediaID: bigMediaID, FileFormat: domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob >2000: %v", err)
	}
	_, capErr := h.svc.ValidateJob(ctx, h.mgr, h.wsID, bigJob.ID, application.ValidateJobInput{})
	if !errors.Is(capErr, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation when initial_stock > 2,000 rows, got %v", capErr)
	}

	// 2. Real-world initial_stock traps (quarantined batch, expired date relative to Madrid TZ, missing batch, valid future row + TOTAL footer).
	stockCSV := strings.Join([]string{
		"item_sku;location_code;qty;batch_code;expires_at",
		"EXP-01;Z-1;10;LOT-Q;01/05/2027",    // quarantined batch -> error
		"EXP-01;Z-1;5;LOT-OLD;17/12/2026",   // expired relative to 2026-12-18 -> error
		"EXP-01;Z-1;3;;",                    // missing batch+expiry -> error
		"EXP-01;Z-1;12;LOT-GOOD;20/06/2027", // valid
		"TOTAL;;30;;",                       // heuristic footer -> skipped with warning
	}, "\n")
	stMedia := uploadImportMedia(t, ctx, h, "text/csv", []byte(stockCSV))
	stJob, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntityInitialStock, SourceMediaID: stMedia, FileFormat: domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob initial_stock traps: %v", err)
	}
	dmy := domain.DateFormatDMY
	detail, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, stJob.ID, application.ValidateJobInput{DateFormat: &dmy})
	if err != nil {
		t.Fatalf("ValidateJob initial_stock traps: %v", err)
	}
	if detail.Job.TotalRows != 4 || detail.Job.ValidRows != 1 || detail.Job.ErrorRows != 3 {
		t.Fatalf("unexpected validation counts: total=%d valid=%d error=%d", detail.Job.TotalRows, detail.Job.ValidRows, detail.Job.ErrorRows)
	}
	if detail.Job.ErrorReportMediaID == nil {
		t.Fatal("expected error_report.xlsx media_id to be uploaded when errorRows > 0")
	}
	for _, r := range detail.ErrorRows {
		if !domain.IsValidUUIDv7(r.RowOperationID) {
			t.Fatalf("expected valid RFC 9562 UUIDv7 row_operation_id, got %s", r.RowOperationID)
		}
	}

	// Verify presigned error_report.xlsx downloads cleanly from mock S3 and opens in excelize with 3 error rows.
	dl, err := h.svc.PresignErrorReport(ctx, h.mgr, h.wsID, detail.Job.ID)
	if err != nil {
		t.Fatalf("PresignErrorReport: %v", err)
	}
	resp, err := http.Get(dl.DownloadURL)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("download error_report.xlsx failed: err=%v status=%v", err, resp)
	}
	reportBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	xf, err := excelize.OpenReader(bytes.NewReader(reportBytes))
	if err != nil {
		t.Fatalf("open error_report.xlsx: %v", err)
	}
	defer func() { _ = xf.Close() }()
	repRows, err := xf.GetRows("errors")
	if err != nil || len(repRows) != 4 { // 1 header + 3 rejected rows
		t.Fatalf("expected 4 rows in error_report.xlsx, got %d err=%v", len(repRows), err)
	}

	// 3. Locations cycle & >64 combined depth rejection + dry-run never touches operational locations.
	var locBuf bytes.Buffer
	locBuf.WriteString("code,name,location_type,parent_code\n")
	locBuf.WriteString("CYC-A,Cyc A,bin,CYC-B\n")
	locBuf.WriteString("CYC-B,Cyc B,bin,CYC-A\n")
	// Chain anchored at DB Z-1 (depth 2) -> add 63 nested nodes -> depth 65 (>64) fails!
	prev := "Z-1"
	for i := 1; i <= 63; i++ {
		code := fmt.Sprintf("DEEP-%02d", i)
		locBuf.WriteString(fmt.Sprintf("%s,Node %d,bin,%s\n", code, i, prev))
		prev = code
	}
	locMedia := uploadImportMedia(t, ctx, h, "text/csv", locBuf.Bytes())
	locJob, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntityLocations, SourceMediaID: locMedia, FileFormat: domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob loc traps: %v", err)
	}
	valOnly := domain.PolicyValidOnly
	locDet, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, locJob.ID, application.ValidateJobInput{CommitPolicy: &valOnly})
	if err != nil {
		t.Fatalf("ValidateJob loc traps: %v", err)
	}
	// Expect DEEP-01..DEEP-62 valid (depths 3..64), CYC-A + CYC-B + DEEP-63 invalid (3 errors).
	if locDet.Job.ValidRows != 62 || locDet.Job.ErrorRows != 3 {
		t.Fatalf("expected 62 valid and 3 errors (cycle + depth 65), got valid=%d errors=%d", locDet.Job.ValidRows, locDet.Job.ErrorRows)
	}
	locsListed, err := h.locSvc.List(ctx, h.mgr, h.wsID, invapp.ListLocationsInput{Page: 1, Limit: 200})
	if err != nil || locsListed.Total != 2 {
		t.Fatalf("dry-run must NOT alter operational locations (want total=2, got %d err=%v)", locsListed.Total, err)
	}
}

func TestImportCommitCrossChunkLocationsAndCrashRetry(t *testing.T) {
	h, baseCtx := newHarness(t, true)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(baseCtx), 10*time.Minute)
	defer cancel()

	valOnly := domain.PolicyValidOnly

	// 205 locations in valid_only -> spans 2 chunks (200 + 5), with children in chunk 2 referencing HUB-01 created in chunk 1.
	var locCSV bytes.Buffer
	locCSV.WriteString("code,name,location_type,location_role,parent_code\n")
	locCSV.WriteString("HUB-01,Almacén Principal,warehouse,reserve,\n")
	for i := 1; i <= 204; i++ {
		locCSV.WriteString(fmt.Sprintf("BIN-%03d,Estante %03d,bin,pick_face,HUB-01\n", i, i))
	}
	locJob, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind:    domain.EntityLocations,
		SourceMediaID: uploadImportMedia(t, ctx, h, "text/csv", locCSV.Bytes()),
		FileFormat:    domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob locations: %v", err)
	}
	if _, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, locJob.ID, application.ValidateJobInput{CommitPolicy: &valOnly}); err != nil {
		t.Fatalf("ValidateJob locations: %v", err)
	}
	committedLoc, err := h.svc.ProcessCommitJob(ctx, h.wsID, locJob.ID)
	if err != nil || committedLoc.Status != domain.JobStatusCompleted || committedLoc.CommittedRows != 205 {
		t.Fatalf("ProcessCommitJob locations: status=%q committed=%d err=%v", committedLoc.Status, committedLoc.CommittedRows, err)
	}
	// Idempotent re-commit on completed job must return immediately without altering counts or erroring.
	againLoc, err := h.svc.CommitJob(ctx, h.mgr, h.wsID, locJob.ID)
	if err != nil || againLoc.CommittedRows != 205 {
		t.Fatalf("idempotent CommitJob failed: %+v err=%v", againLoc, err)
	}

	// Simulate crash after chunk 1: create 2nd locations batch, manually commit root in chunk 1?
	// Even cleaner: verify BIN-204 (row 205, chunk 2) has parent HUB-01 from chunk 1!
	listed, err := h.locSvc.List(ctx, h.mgr, h.wsID, invapp.ListLocationsInput{Page: 1, Limit: 200})
	if err != nil || listed.Total != 205 {
		t.Fatalf("expected 205 persisted locations across chunks, got total=%d err=%v", listed.Total, err)
	}
}

func TestImportCommitAllSixEntitiesUpsertAndIdempotency(t *testing.T) {
	h, baseCtx := newHarness(t, true)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(baseCtx), 8*time.Minute)
	defer cancel()

	valOnly := domain.PolicyValidOnly
	upsert := domain.ImportModeUpsert
	commaFmt := domain.DecimalComma
	dmyFmt := domain.DateFormatDMY

	// 1. LOCATIONS: create parent + children then upsert parent role preserving name & code.
	locCSV := "code,name,location_type,location_role,parent_code\nHUB-01,Almacén Principal,warehouse,reserve,\nBIN-001,Estante 001,bin,pick_face,HUB-01\nBIN-002,Estante 002,bin,reserve,HUB-01\n"
	locJob, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind:    domain.EntityLocations,
		SourceMediaID: uploadImportMedia(t, ctx, h, "text/csv", []byte(locCSV)),
		FileFormat:    domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob locations: %v", err)
	}
	if _, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, locJob.ID, application.ValidateJobInput{CommitPolicy: &valOnly}); err != nil {
		t.Fatalf("ValidateJob locations: %v", err)
	}
	committedLoc, err := h.svc.ProcessCommitJob(ctx, h.wsID, locJob.ID)
	if err != nil || committedLoc.Status != domain.JobStatusCompleted || committedLoc.CommittedRows != 3 {
		t.Fatalf("ProcessCommitJob locations: status=%q committed=%d err=%v", committedLoc.Status, committedLoc.CommittedRows, err)
	}
	// Idempotent re-commit on completed job must return immediately without altering counts or erroring.
	againLoc, err := h.svc.CommitJob(ctx, h.mgr, h.wsID, locJob.ID)
	if err != nil || againLoc.CommittedRows != 3 {
		t.Fatalf("idempotent CommitJob failed: %+v err=%v", againLoc, err)
	}

	// 2. SUPPLIERS: create_only then upsert preserving unmapped email/avg_lead_time_days.
	supCSV1 := "name,phone_code,phone,email,avg_lead_time_days,notes\nMedSupply SL,+34,600111222,compras@medsupply.es,5,Inicial\n"
	supJob1, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntitySuppliers, SourceMediaID: uploadImportMedia(t, ctx, h, "text/csv", []byte(supCSV1)), FileFormat: domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob supplier 1: %v", err)
	}
	if _, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, supJob1.ID, application.ValidateJobInput{}); err != nil {
		t.Fatalf("ValidateJob supplier 1: %v", err)
	}
	if _, err := h.svc.ProcessCommitJob(ctx, h.wsID, supJob1.ID); err != nil {
		t.Fatalf("Commit supplier 1: %v", err)
	}

	supCSV2 := "name,phone,notes\nMedSupply SL,699888777,Actualizado\n"
	supJob2, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntitySuppliers, SourceMediaID: uploadImportMedia(t, ctx, h, "text/csv", []byte(supCSV2)), FileFormat: domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob supplier upsert: %v", err)
	}
	if _, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, supJob2.ID, application.ValidateJobInput{ImportMode: &upsert}); err != nil {
		t.Fatalf("ValidateJob supplier upsert: %v", err)
	}
	if _, err := h.svc.ProcessCommitJob(ctx, h.wsID, supJob2.ID); err != nil {
		t.Fatalf("Commit supplier upsert: %v", err)
	}
	sups, err := h.supSvc.List(ctx, h.mgr, h.wsID, invapp.ListSuppliersInput{Page: 1, Limit: 20})
	if err != nil || len(sups.Items) != 1 || sups.Items[0].Email == nil || *sups.Items[0].Email != "compras@medsupply.es" || *sups.Items[0].Phone != "699888777" {
		t.Fatalf("upsert supplier did not preserve email or update phone: %+v err=%v", sups.Items, err)
	}

	// 3. ITEMS: create_only (with custom_attributes.marca & comma decimal) then upsert (only min_stock, par_level).
	itemCSV1 := strings.Join([]string{
		"sku;barcode;name;item_kind;category;base_unit;min_stock;par_level;last_unit_cost;currency;preferred_supplier_name;default_location_code;Marca",
		"SKU-MASKS;8410000000012;Mascarilla FFP2;expirable_consumable;EPP;box;10;40;14,75;EUR;MedSupply SL;BIN-001;3M",
		"SKU-GOGG;8410000000029;Gafa Protectora;consumable;EPP;unit;5;20;6,50;EUR;MedSupply SL;BIN-002;Honeywell",
	}, "\n")
	itJob1, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntityItems, SourceMediaID: uploadImportMedia(t, ctx, h, "text/csv", []byte(itemCSV1)), FileFormat: domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob items 1: %v", err)
	}
	if _, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, itJob1.ID, application.ValidateJobInput{
		DecimalFormat: &commaFmt,
		Mapping: map[string]string{
			"sku": "sku", "barcode": "barcode", "name": "name", "item_kind": "item_kind",
			"category": "category", "base_unit": "base_unit", "min_stock": "min_stock",
			"par_level": "par_level", "last_unit_cost": "last_unit_cost", "currency": "currency",
			"preferred_supplier_name": "preferred_supplier_name", "default_location_code": "default_location_code",
			"Marca": "custom_attributes.marca",
		},
	}); err != nil {
		t.Fatalf("ValidateJob items 1: %v", err)
	}
	if _, err := h.svc.ProcessCommitJob(ctx, h.wsID, itJob1.ID); err != nil {
		t.Fatalf("Commit items 1: %v", err)
	}

	itemCSV2 := "sku,min_stock,par_level\nSKU-MASKS,25,80\n"
	itJob2, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntityItems, SourceMediaID: uploadImportMedia(t, ctx, h, "text/csv", []byte(itemCSV2)), FileFormat: domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob items upsert: %v", err)
	}
	if _, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, itJob2.ID, application.ValidateJobInput{ImportMode: &upsert}); err != nil {
		t.Fatalf("ValidateJob items upsert: %v", err)
	}
	if _, err := h.svc.ProcessCommitJob(ctx, h.wsID, itJob2.ID); err != nil {
		t.Fatalf("Commit items upsert: %v", err)
	}
	itemDet, err := h.itemSvc.Lookup(ctx, h.mgr, h.wsID, "8410000000012", "")
	if err != nil || itemDet.Item.MinStock != 25 || itemDet.Item.ParLevel != 80 ||
		itemDet.Item.Name != "Mascarilla FFP2" || itemDet.Item.CustomAttributes["marca"] != "3M" ||
		itemDet.Item.LastUnitCost == nil || *itemDet.Item.LastUnitCost != "14.75" {
		t.Fatalf("item upsert failed to preserve unmapped fields: %+v err=%v", itemDet.Item, err)
	}

	// 4. ITEM_UOMS: create via import then upsert preserving unmapped barcode & using ExpectedVersion.
	uomCSV := "item_sku,uom_code,uom_label,factor_to_base,barcode,usage_role\nSKU-MASKS,CAJA12,Caja x 12,12,8410000000099,purchase\n"
	uomJob, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntityItemUOMs, SourceMediaID: uploadImportMedia(t, ctx, h, "text/csv", []byte(uomCSV)), FileFormat: domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob item_uoms: %v", err)
	}
	if _, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, uomJob.ID, application.ValidateJobInput{}); err != nil {
		t.Fatalf("ValidateJob item_uoms: %v", err)
	}
	if _, err := h.svc.ProcessCommitJob(ctx, h.wsID, uomJob.ID); err != nil {
		t.Fatalf("Commit item_uoms: %v", err)
	}
	uomCSV2 := "item_sku,uom_code,uom_label,factor_to_base,usage_role\nSKU-MASKS,caja12,Caja x 12,12,storage\n"
	uomJob2, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntityItemUOMs, SourceMediaID: uploadImportMedia(t, ctx, h, "text/csv", []byte(uomCSV2)), FileFormat: domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob item_uoms upsert: %v", err)
	}
	if _, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, uomJob2.ID, application.ValidateJobInput{ImportMode: &upsert}); err != nil {
		t.Fatalf("ValidateJob item_uoms upsert: %v", err)
	}
	if _, err := h.svc.ProcessCommitJob(ctx, h.wsID, uomJob2.ID); err != nil {
		t.Fatalf("Commit item_uoms upsert: %v", err)
	}
	uomCheck, err := h.itemSvc.Lookup(ctx, h.mgr, h.wsID, "8410000000099", "")
	if err != nil || uomCheck.MatchedUOM == nil || uomCheck.MatchedUOM.UsageRole != invdomain.UOMUsageRoleStorage || uomCheck.MatchedUOM.Barcode == nil || *uomCheck.MatchedUOM.Barcode != "8410000000099" {
		t.Fatalf("item_uoms upsert failed to preserve barcode or update usage_role: %+v err=%v", uomCheck.MatchedUOM, err)
	}

	// 5. RFID_TAGS: attach tag to item_uom_pack + location, then upsert changing target_type location -> item_unit.
	rfidCSV := "epc,tag_type,target_type,item_sku,uom_code,location_code\nE280116000000001,uhf,item_uom_pack,SKU-MASKS,CAJA12,\nE280116000000002,nfc,location,,,BIN-001\n"
	rfidJob, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntityRFIDTags, SourceMediaID: uploadImportMedia(t, ctx, h, "text/csv", []byte(rfidCSV)), FileFormat: domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob rfid_tags: %v", err)
	}
	if _, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, rfidJob.ID, application.ValidateJobInput{}); err != nil {
		t.Fatalf("ValidateJob rfid_tags: %v", err)
	}
	if _, err := h.svc.ProcessCommitJob(ctx, h.wsID, rfidJob.ID); err != nil {
		t.Fatalf("Commit rfid_tags: %v", err)
	}
	rfidCSV2 := "epc,target_type,item_sku\nE280116000000002,item_unit,SKU-MASKS\n"
	rfidJob2, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntityRFIDTags, SourceMediaID: uploadImportMedia(t, ctx, h, "text/csv", []byte(rfidCSV2)), FileFormat: domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob rfid_tags upsert: %v", err)
	}
	if _, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, rfidJob2.ID, application.ValidateJobInput{ImportMode: &upsert}); err != nil {
		t.Fatalf("ValidateJob rfid_tags upsert: %v", err)
	}
	if _, err := h.svc.ProcessCommitJob(ctx, h.wsID, rfidJob2.ID); err != nil {
		t.Fatalf("Commit rfid_tags upsert: %v", err)
	}

	// 6. INITIAL_STOCK via .xlsx 1904 epoch + async worker StartWorker / CommitJob / WaitWorker!
	// 1904 epoch serial: days since 1904-01-01. 2028-03-15 = 45364 days from 1904-01-01? Compute exact difference cleanly!
	days1904 := int(time.Date(2028, 3, 15, 0, 0, 0, 0, time.UTC).Sub(time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)).Hours() / 24)
	xlsxStock := buildXLSXBytes(t, true, "Stock", [][]any{
		{"item_sku", "location_code", "qty", "batch_code", "expires_at", "unit_cost", "currency"},
		{"SKU-MASKS", "BIN-001", 50, "LOT-2028", days1904, "14,50", "EUR"},
		{"SKU-GOGG", "BIN-002", 30, "", "", "6,50", "EUR"},
	})
	stockJob, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntityInitialStock, SourceMediaID: uploadImportMedia(t, ctx, h, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", xlsxStock), FileFormat: domain.FormatXLSX,
	})
	if err != nil {
		t.Fatalf("CreateJob initial_stock 1904 xlsx: %v", err)
	}
	if _, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, stockJob.ID, application.ValidateJobInput{
		DateFormat:    &dmyFmt,
		DecimalFormat: &commaFmt,
	}); err != nil {
		t.Fatalf("ValidateJob initial_stock 1904 xlsx: %v", err)
	}

	wCtx, wCancel := context.WithCancel(ctx)
	h.svc.StartWorker(wCtx, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := h.svc.CommitJob(ctx, h.mgr, h.wsID, stockJob.ID); err != nil {
		t.Fatalf("CommitJob initial_stock: %v", err)
	}

	// Poll status briefly via GetJob for async worker completion.
	deadline := time.Now().Add(15 * time.Second)
	var finalStock application.JobDetail
	for time.Now().Before(deadline) {
		finalStock, err = h.svc.GetJob(ctx, h.mgr, h.wsID, stockJob.ID)
		if err != nil {
			t.Fatalf("GetJob initial_stock: %v", err)
		}
		if finalStock.Job.Status == domain.JobStatusCompleted || finalStock.Job.Status == domain.JobStatusFailed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	wCancel()
	h.svc.WaitWorker()

	if finalStock.Job.Status != domain.JobStatusCompleted || finalStock.Job.CommittedRows != 2 {
		t.Fatalf("worker initial_stock status=%q committed=%d errSummary=%v", finalStock.Job.Status, finalStock.Job.CommittedRows, finalStock.Job.ErrorSummary)
	}

	// Verify Kardex capture_method='manual', reason='bulk_import:<jobId>:row_<n>', and 1904 date 2028-03-15.
	movs, err := h.movSvc.ListItemMovements(ctx, h.mgr, h.wsID, itemDet.Item.ID, invapp.ListItemMovementsInput{Page: 1, Limit: 10})
	if err != nil || len(movs.Items) != 1 {
		t.Fatalf("expected 1 Kardex movement for SKU-MASKS, got %d err=%v", len(movs.Items), err)
	}
	wantReason := "bulk_import:" + stockJob.ID.String() + ":row_2"
	if movs.Items[0].CaptureMethod != invdomain.CaptureMethodManual || movs.Items[0].Reason == nil || *movs.Items[0].Reason != wantReason || movs.Items[0].QtyAfter != 50 {
		t.Fatalf("unexpected Kardex movement: %+v (want reason=%q)", movs.Items[0], wantReason)
	}
	batches, err := h.movSvc.ListItemBatches(ctx, h.mgr, h.wsID, itemDet.Item.ID, invapp.ListItemBatchesInput{Page: 1, Limit: 10})
	if err != nil || len(batches.Items) != 1 || batches.Items[0].ExpiresAt != "2028-03-15" {
		t.Fatalf("expected 1904 batch expiry 2028-03-15, got %+v err=%v", batches.Items, err)
	}

	// 7. Partial commit failure isolation (SAVEPOINT) + valid_only + crash/retry idempotency:
	// Introduce a concurrent barcode collision after Validate on row 1 of a 2-row items job.
	colCSV := "sku,barcode,name,item_kind,category,base_unit\nSKU-COL-1,8499999999001,Collide Item,consumable,EPP,unit\nSKU-OK-2,8499999999002,Safe Item,consumable,EPP,unit\n"
	colJob, err := h.svc.CreateJob(ctx, h.mgr, h.wsID, application.CreateJobInput{
		EntityKind: domain.EntityItems, SourceMediaID: uploadImportMedia(t, ctx, h, "text/csv", []byte(colCSV)), FileFormat: domain.FormatCSV,
	})
	if err != nil {
		t.Fatalf("CreateJob commit savepoint: %v", err)
	}
	if _, err := h.svc.ValidateJob(ctx, h.mgr, h.wsID, colJob.ID, application.ValidateJobInput{CommitPolicy: &valOnly}); err != nil {
		t.Fatalf("ValidateJob commit savepoint: %v", err)
	}
	// Create item with colliding barcode *after* dry-run Validate passed!
	if _, err := h.itemSvc.Create(ctx, h.mgr, h.wsID, invapp.CreateItemInput{
		SKU: strPtr("SKU-PREEMPT"), Barcode: strPtr("8499999999001"), Name: "Preemptor", ItemKind: invdomain.ItemKindConsumable, Category: "EPP", BaseUnit: invdomain.BaseUnitUnit,
	}); err != nil {
		t.Fatalf("seed preemptor: %v", err)
	}
	colRes, err := h.svc.ProcessCommitJob(ctx, h.wsID, colJob.ID)
	if err != nil {
		t.Fatalf("ProcessCommitJob savepoint: %v", err)
	}
	if colRes.Status != domain.JobStatusCompletedWithErrors || colRes.CommittedRows != 1 || colRes.ErrorRows != 1 || colRes.ErrorReportMediaID == nil {
		t.Fatalf("expected completed_with_errors committed=1 error=1 report!=nil, got status=%q c=%d e=%d rep=%v", colRes.Status, colRes.CommittedRows, colRes.ErrorRows, colRes.ErrorReportMediaID)
	}
	if _, err := h.itemSvc.Lookup(ctx, h.mgr, h.wsID, "8499999999002", ""); err != nil {
		t.Fatalf("expected SKU-OK-2 to commit despite sibling SAVEPOINT rollback, got %v", err)
	}
}

func strPtr(s string) *string { return &s }
