package application_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invrepo "github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	"github.com/odiseo0/magatzem-api/internal/rfid/application"
	"github.com/odiseo0/magatzem-api/internal/rfid/domain"
	rfidhttp "github.com/odiseo0/magatzem-api/internal/rfid/http"
	"github.com/odiseo0/magatzem-api/internal/rfid/repository"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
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

func TestRFIDTagsAndScanSessionsBurstAllDirections(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 6)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	invRepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, invRepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, invRepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, invRepo, auditRepo, wsSvc)
	incSvc := invapp.NewIncidentService(pool, invRepo, auditRepo, wsSvc)

	rfidRepo := repository.NewPostgresRepository()
	tagSvc := application.NewService(pool, rfidRepo, auditRepo, wsSvc)
	scanSvc := application.NewScanService(pool, rfidRepo, movSvc, incSvc, auditRepo, wsSvc)

	fixedNow := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	movSvc.WithClock(func() time.Time { return fixedNow })
	incSvc.WithClock(func() time.Time { return fixedNow })
	tagSvc.WithClock(func() time.Time { return fixedNow })
	scanSvc.WithClock(func() time.Time { return fixedNow })

	wsID := mustV7(t)
	ownerID := mustV7(t)
	zeroHumanID := mustV7(t)
	rfidTokID := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES
			($1, 'https://auth.test/', 'sub-rfid-own', 'rfid-own@magatzem.test', NULL, 'Owner', 'active'),
			($2, 'https://auth.test/', 'sub-rfid-zero', 'rfid-zero@magatzem.test', NULL, 'Zero', 'active')
	`, ownerID, zeroHumanID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'RFID WS', 'UTC', 'USD')
	`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $3, $4, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($2, $3, $5, 'member', 'none', 'none', 'none', 'none')
	`, mustV7(t), mustV7(t), wsID, ownerID, zeroHumanID); err != nil {
		t.Fatalf("seed members: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.integration_tokens (id, workspace_id, name, token_prefix, token_hash, scopes, status, created_by_user_id)
		VALUES ($1, $2, 'Portal Gate', 'mgz_it_gate1', $3, ARRAY['rfid:ingest']::text[], 'active', $4)
	`, rfidTokID, wsID, strings.Repeat("f", 64), ownerID); err != nil {
		t.Fatalf("seed rfid token: %v", err)
	}

	owner := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: ownerID}
	rfidToken := authdomain.Principal{
		Kind: authdomain.PrincipalIntegrationToken, IntegrationTokenID: rfidTokID,
		WorkspaceID: wsID, Scopes: []string{"rfid:ingest"},
	}

	locA, err := locSvc.Create(ctx, owner, wsID, invapp.CreateLocationInput{
		Name: "Rack A", Code: "R-A", LocationType: invdomain.LocationTypeRack,
	})
	if err != nil {
		t.Fatalf("CreateLocation A: %v", err)
	}
	locB, err := locSvc.Create(ctx, owner, wsID, invapp.CreateLocationInput{
		Name: "Rack B", Code: "R-B", LocationType: invdomain.LocationTypeRack,
	})
	if err != nil {
		t.Fatalf("CreateLocation B: %v", err)
	}

	consItem, err := itemSvc.Create(ctx, owner, wsID, invapp.CreateItemInput{
		Name: "Taladro Caja", ItemKind: invdomain.ItemKindConsumable, Category: "Herramientas", BaseUnit: invdomain.BaseUnitUnit,
		UOMs: []invapp.ItemUOMWriteInput{
			{UOMCode: "PACK6", UOMLabel: "Pack x6", FactorToBase: 6, UsageRole: invdomain.UOMUsageRoleStorage},
		},
	})
	if err != nil {
		t.Fatalf("CreateItem cons: %v", err)
	}
	expItem, err := itemSvc.Create(ctx, owner, wsID, invapp.CreateItemInput{
		Name: "Vacuna", ItemKind: invdomain.ItemKindExpirableConsumable, Category: "Farma", BaseUnit: invdomain.BaseUnitBottle,
	})
	if err != nil {
		t.Fatalf("CreateItem exp: %v", err)
	}

	// Seed 5 units of consItem at locA.
	if _, err := movSvc.Record(ctx, owner, wsID, invapp.RecordMovementInput{
		ItemID: consItem.ID, LocationID: locA.ID, MovementKind: invdomain.MovementPurchaseIn, QtyDelta: 5,
	}); err != nil {
		t.Fatalf("seed cons stock: %v", err)
	}

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	zeroHuman := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: zeroHumanID}
	authMw := httputil.Auth(stubAuthResolver{
		tokens: map[string]authdomain.Principal{"tok-own": owner, "tok-rfid": rfidToken, "tok-zero": zeroHuman},
	}, logger)
	mux := http.NewServeMux()
	rfidhttp.NewHandler(tagSvc, scanSvc, authMw, wsSvc, logger).RegisterRoutes(mux)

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

	// 1. Register two item_unit tags for the SAME item, one location NFC tag, and one expirable item_unit tag.
	tag1ID := mustV7(t)
	tag2ID := mustV7(t)
	tagLocID := mustV7(t)
	tagExpID := mustV7(t)

	for _, payload := range []map[string]any{
		{"id": tag1ID.String(), "epc": "E280UNIT0001", "tid": "TID001", "tagType": "uhf", "targetType": "item_unit", "itemId": consItem.ID.String()},
		{"id": tag2ID.String(), "epc": "E280UNIT0002", "tid": "TID002", "tagType": "uhf", "targetType": "item_unit", "itemId": consItem.ID.String()},
		{"id": tagLocID.String(), "epc": "E280LOC0001", "tagType": "nfc", "targetType": "location", "locationId": locA.ID.String()},
		{"id": tagExpID.String(), "epc": "E280EXP0001", "tagType": "uhf", "targetType": "item_unit", "itemId": expItem.ID.String()},
	} {
		rec := doReq(http.MethodPost, "/v1/rfid/tags", "tok-own", payload)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /v1/rfid/tags status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	// Duplicate EPC returns 409 DUPLICATE_EPC.
	recDup := doReq(http.MethodPost, "/v1/rfid/tags", "tok-own", map[string]any{
		"epc": "e280unit0001", "tagType": "uhf", "targetType": "item_unit", "itemId": consItem.ID.String(),
	})
	if recDup.Code != http.StatusConflict || !strings.Contains(recDup.Body.String(), httputil.CodeDuplicateEPC) {
		t.Fatalf("duplicate EPC status=%d body=%s, want 409 DUPLICATE_EPC", recDup.Code, recDup.Body.String())
	}

	// Lookup EPC with integration_token (rfid:ingest) succeeds.
	recLookup := doReq(http.MethodGet, "/v1/rfid/tags/e280unit0001", "tok-rfid", nil)
	if recLookup.Code != http.StatusOK {
		t.Fatalf("GET /v1/rfid/tags/{epc} with rfid:ingest status=%d body=%s", recLookup.Code, recLookup.Body.String())
	}

	// Update tag with stale expectedVersion -> 409 VERSION_CONFLICT.
	recStale := doReq(http.MethodPatch, "/v1/rfid/tags/"+tagLocID.String(), "tok-own", map[string]any{
		"expectedVersion": 99,
		"status":          "detached",
	})
	if recStale.Code != http.StatusConflict || !strings.Contains(recStale.Body.String(), httputil.CodeVersionConflict) {
		t.Fatalf("stale PATCH tag status=%d body=%s, want 409 VERSION_CONFLICT", recStale.Code, recStale.Body.String())
	}

	// 2. Burst scan session (direction = out) with:
	//    - 2 duplicate reads of E280UNIT0001
	//    - 1 read of E280UNIT0002 (same item! tests uq_mag_mov_op_sub from 0007)
	//    - 1 unknown EPC E280UNKNOWN99 (non-blocking unknown_rfid_tag incident)
	opOut := mustV7(t)
	burstPayload := map[string]any{
		"operationId":   opOut.String(),
		"sourceApp":     "magatzem-handheld",
		"readerId":      "zebra-rfd40",
		"captureMethod": "rfid_uhf",
		"direction":     "out",
		"locationId":    locA.ID.String(),
		"reads": []map[string]any{
			{"epc": "E280UNIT0001", "rssi": -48},
			{"epc": "e280unit0001", "rssi": -44},
			{"epc": "E280UNIT0002", "rssi": -50},
			{"epc": "E280UNKNOWN99", "rssi": -60},
		},
	}
	recBurst := doReq(http.MethodPost, "/v1/rfid/scan-sessions", "tok-rfid", burstPayload)
	if recBurst.Code != http.StatusOK {
		t.Fatalf("scan-session out status=%d body=%s", recBurst.Code, recBurst.Body.String())
	}
	var resOut domain.ScanSessionResult
	if err := json.NewDecoder(recBurst.Body).Decode(&resOut); err != nil {
		t.Fatalf("decode scan-session out: %v", err)
	}
	if resOut.Status != domain.ScanStatusPartialError || resOut.RawTagCount != 4 || resOut.DeduplicatedCount != 3 ||
		resOut.AppliedCount != 2 || resOut.UnknownTagCount != 1 || len(resOut.MovementsCreated) != 2 || len(resOut.UnknownTags) != 1 {
		t.Fatalf("unexpected burst out result: %+v", resOut)
	}

	// Idempotent replay with same operationId returns exact same sessionId and no extra movements.
	recReplay := doReq(http.MethodPost, "/v1/rfid/scan-sessions", "tok-rfid", burstPayload)
	if recReplay.Code != http.StatusOK || recReplay.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("idempotent replay status=%d header=%q", recReplay.Code, recReplay.Header().Get("Idempotent-Replayed"))
	}

	// 3. Direction = in (2 tags) and Direction = transfer (1 tag to locB).
	recIn := doReq(http.MethodPost, "/v1/rfid/scan-sessions", "tok-rfid", map[string]any{
		"operationId": mustV7(t).String(),
		"sourceApp":   "portal-dock",
		"readerId":    "gate-1",
		"direction":   "in",
		"locationId":  locA.ID.String(),
		"reads":       []map[string]any{{"epc": "E280UNIT0001"}, {"epc": "E280UNIT0002"}},
	})
	if recIn.Code != http.StatusOK {
		t.Fatalf("scan-session in status=%d body=%s", recIn.Code, recIn.Body.String())
	}
	recXfer := doReq(http.MethodPost, "/v1/rfid/scan-sessions", "tok-rfid", map[string]any{
		"operationId":      mustV7(t).String(),
		"sourceApp":        "portal-dock",
		"readerId":         "gate-1",
		"direction":        "transfer",
		"locationId":       locA.ID.String(),
		"targetLocationId": locB.ID.String(),
		"reads":            []map[string]any{{"epc": "E280UNIT0001"}},
	})
	if recXfer.Code != http.StatusOK {
		t.Fatalf("scan-session transfer status=%d body=%s", recXfer.Code, recXfer.Body.String())
	}

	// 4. Direction = cycle_count:
	//    consItem at locA has 5 - 2 + 2 - 1 = 4 units; scanning 2 tags (= 2) adjusts -2.
	//    expItem at locA has 0 units; scanning 1 tag (= +1 without batch) is marked rejected (partial_error) without aborting consItem!
	recCC := doReq(http.MethodPost, "/v1/rfid/scan-sessions", "tok-rfid", map[string]any{
		"operationId": mustV7(t).String(),
		"sourceApp":   "handheld",
		"readerId":    "rdr-cc",
		"direction":   "cycle_count",
		"locationId":  locA.ID.String(),
		"reads": []map[string]any{
			{"epc": "E280UNIT0001"},
			{"epc": "E280UNIT0002"},
			{"epc": "E280EXP0001"},
		},
	})
	if recCC.Code != http.StatusOK {
		t.Fatalf("scan-session cycle_count status=%d body=%s", recCC.Code, recCC.Body.String())
	}
	var resCC domain.ScanSessionResult
	if err := json.NewDecoder(recCC.Body).Decode(&resCC); err != nil {
		t.Fatalf("decode scan-session cycle_count: %v", err)
	}
	if resCC.Status != domain.ScanStatusPartialError || resCC.AppliedCount != 2 || resCC.RejectedCount != 1 ||
		len(resCC.MovementsCreated) != 1 || resCC.MovementsCreated[0].QtyDelta != -2 ||
		resCC.RejectedTags[0].ErrorCode != "BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT" {
		t.Fatalf("unexpected cycle_count scan result: %+v", resCC)
	}

	// 5. Empty PATCH rejects with 400 VALIDATION_ERROR; Idempotency-Key fallback & mismatch.
	recEmptyPatch := doReq(http.MethodPatch, "/v1/rfid/tags/"+tagLocID.String(), "tok-own", map[string]any{
		"expectedVersion": 1,
	})
	if recEmptyPatch.Code != http.StatusBadRequest {
		t.Fatalf("empty PATCH status=%d body=%s, want 400", recEmptyPatch.Code, recEmptyPatch.Body.String())
	}

	// Mismatched Idempotency-Key vs operationId -> 400.
	mismatchPayload, _ := json.Marshal(map[string]any{
		"operationId": mustV7(t).String(),
		"sourceApp":   "handheld",
		"readerId":    "rdr-hdr",
		"direction":   "in",
		"locationId":  locA.ID.String(),
		"reads":       []map[string]any{{"epc": "E280LOC0001"}},
	})
	reqMismatch := httptest.NewRequest(http.MethodPost, "/v1/rfid/scan-sessions", bytes.NewReader(mismatchPayload))
	reqMismatch.Header.Set("Authorization", "Bearer tok-rfid")
	reqMismatch.Header.Set("X-Workspace-Id", wsID.String())
	reqMismatch.Header.Set("Content-Type", "application/json")
	reqMismatch.Header.Set("Idempotency-Key", mustV7(t).String())
	recMismatch := httptest.NewRecorder()
	mux.ServeHTTP(recMismatch, reqMismatch)
	if recMismatch.Code != http.StatusBadRequest {
		t.Fatalf("mismatched Idempotency-Key status=%d body=%s, want 400", recMismatch.Code, recMismatch.Body.String())
	}

	// Idempotency-Key fallback when operationId omitted -> 200 OK.
	hdrOp := mustV7(t)
	hdrPayload, _ := json.Marshal(map[string]any{
		"sourceApp":  "handheld",
		"readerId":   "rdr-hdr",
		"direction":  "in",
		"locationId": locA.ID.String(),
		"reads":      []map[string]any{{"epc": "E280LOC0001"}},
	})
	reqHdr := httptest.NewRequest(http.MethodPost, "/v1/rfid/scan-sessions", bytes.NewReader(hdrPayload))
	reqHdr.Header.Set("Authorization", "Bearer tok-rfid")
	reqHdr.Header.Set("X-Workspace-Id", wsID.String())
	reqHdr.Header.Set("Content-Type", "application/json")
	reqHdr.Header.Set("Idempotency-Key", hdrOp.String())
	recHdr := httptest.NewRecorder()
	mux.ServeHTTP(recHdr, reqHdr)
	if recHdr.Code != http.StatusOK {
		t.Fatalf("Idempotency-Key fallback status=%d body=%s", recHdr.Code, recHdr.Body.String())
	}

	// 6. Batch-targeted RFID tag: cycle_count negative adjustment + PATCH clearing batchId -> item_unit.
	bCode := "RF-BATCH-01"
	expDate := "2028-06-01"
	seedBatch, err := movSvc.Record(ctx, owner, wsID, invapp.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locB.ID, MovementKind: invdomain.MovementPurchaseIn, QtyDelta: 2,
		BatchCode: &bCode, ExpiresAt: &expDate,
	})
	if err != nil || seedBatch.Movements[0].BatchID == nil {
		t.Fatalf("seed batch stock: %v", err)
	}
	batchID := *seedBatch.Movements[0].BatchID
	batchTagID := mustV7(t)
	recRegBatchTag := doReq(http.MethodPost, "/v1/rfid/tags", "tok-own", map[string]any{
		"id": batchTagID.String(), "epc": "E280BATCH01", "tagType": "uhf", "targetType": "batch", "itemId": expItem.ID.String(), "batchId": batchID.String(),
	})
	if recRegBatchTag.Code != http.StatusCreated {
		t.Fatalf("register batch tag status=%d body=%s", recRegBatchTag.Code, recRegBatchTag.Body.String())
	}
	recCCBatch := doReq(http.MethodPost, "/v1/rfid/scan-sessions", "tok-rfid", map[string]any{
		"operationId": mustV7(t).String(),
		"sourceApp":   "handheld",
		"readerId":    "rdr-cc",
		"direction":   "cycle_count",
		"locationId":  locB.ID.String(),
		"reads":       []map[string]any{{"epc": "E280BATCH01"}},
	})
	if recCCBatch.Code != http.StatusOK {
		t.Fatalf("cycle_count batch tag status=%d body=%s", recCCBatch.Code, recCCBatch.Body.String())
	}
	var resCCBatch domain.ScanSessionResult
	if err := json.NewDecoder(recCCBatch.Body).Decode(&resCCBatch); err != nil {
		t.Fatalf("decode cycle_count batch: %v", err)
	}
	if resCCBatch.Status != domain.ScanStatusProcessed || resCCBatch.AppliedCount != 1 || len(resCCBatch.MovementsCreated) != 1 || resCCBatch.MovementsCreated[0].QtyDelta != -1 {
		t.Fatalf("unexpected batch cycle_count result: %+v", resCCBatch)
	}

	// Reassign batch tag -> item_unit clearing batchId via JSON null.
	recReassign := doReq(http.MethodPatch, "/v1/rfid/tags/"+batchTagID.String(), "tok-own", map[string]any{
		"expectedVersion": 1,
		"targetType":      "item_unit",
		"batchId":         nil,
	})
	if recReassign.Code != http.StatusOK {
		t.Fatalf("reassign batch tag status=%d body=%s", recReassign.Code, recReassign.Body.String())
	}
	var reassigned domain.RFIDTag
	if err := json.NewDecoder(recReassign.Body).Decode(&reassigned); err != nil {
		t.Fatalf("decode reassigned tag: %v", err)
	}
	if reassigned.TargetType != domain.TargetItemUnit || reassigned.BatchID != nil || reassigned.Version != 2 {
		t.Fatalf("unexpected reassigned tag: %+v", reassigned)
	}

	// 7. Manual captureMethod is rejected on RFID scan-sessions with 400 VALIDATION_ERROR.
	recManualCap := doReq(http.MethodPost, "/v1/rfid/scan-sessions", "tok-rfid", map[string]any{
		"operationId":   mustV7(t).String(),
		"sourceApp":     "handheld",
		"readerId":      "rdr-man",
		"captureMethod": "manual",
		"direction":     "in",
		"locationId":    locA.ID.String(),
		"reads":         []map[string]any{{"epc": "E280LOC0001"}},
	})
	if recManualCap.Code != http.StatusBadRequest || !strings.Contains(recManualCap.Body.String(), httputil.CodeValidationError) {
		t.Fatalf("manual captureMethod status=%d body=%s, want 400 VALIDATION_ERROR", recManualCap.Code, recManualCap.Body.String())
	}

	// 8. Zero-permission active human member gets 403 on lookup and scan-session ingestion.
	if recZeroGet := doReq(http.MethodGet, "/v1/rfid/tags/E280BATCH01", "tok-zero", nil); recZeroGet.Code != http.StatusForbidden {
		t.Fatalf("zero-perm human GET tag status=%d body=%s, want 403", recZeroGet.Code, recZeroGet.Body.String())
	}
	recZeroScan := doReq(http.MethodPost, "/v1/rfid/scan-sessions", "tok-zero", map[string]any{
		"operationId": mustV7(t).String(),
		"sourceApp":   "handheld",
		"readerId":    "rdr-zero",
		"direction":   "in",
		"locationId":  locA.ID.String(),
		"reads":       []map[string]any{{"epc": "E280LOC0001"}},
	})
	if recZeroScan.Code != http.StatusForbidden {
		t.Fatalf("zero-perm human POST scan-session status=%d body=%s, want 403", recZeroScan.Code, recZeroScan.Body.String())
	}
}

func TestRFIDServiceRespectsDeferredSyncCollectorInTx(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 6)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	invRepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, invRepo, auditRepo, wsSvc)
	rfidRepo := repository.NewPostgresRepository()
	rfidSvc := application.NewService(pool, rfidRepo, auditRepo, wsSvc)

	userID := mustV7(t)
	wsID := mustV7(t)
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.users (id, email, full_name, password_hash, status) VALUES ($1, $2, 'RFID Defer', 'hash', 'active')`, userID, "rfid-def-"+userID.String()+"@magatzem.test"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency) VALUES ($1, 'RFID Defer WS', 'UTC', 'EUR')`, wsID); err != nil {
		t.Fatalf("insert ws: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read, status) VALUES ($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted', 'active')`, mustV7(t), wsID, userID); err != nil {
		t.Fatalf("insert member: %v", err)
	}
	principal := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: userID}

	if err := db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		defCtx, collector, _ := invapp.WithDeferredSyncChanges(ctx)
		loc, seq, err := locSvc.CreateTx(defCtx, tx, principal, wsID, invapp.CreateLocationInput{
			Name:         "Dock Defer",
			Code:         "DOCK-DEF",
			LocationType: invdomain.LocationTypeWarehouse,
		})
		if err != nil {
			return err
		}
		if seq != 0 || collector.Len() != 1 {
			t.Fatalf("expected deferred location seq=0 len=1, got seq=%d len=%d", seq, collector.Len())
		}

		tag, seq, err := rfidSvc.CreateTx(defCtx, tx, principal, wsID, application.CreateTagInput{
			EPC:        "E280DEFER0001",
			TagType:    domain.TagTypeUHF,
			TargetType: domain.TargetLocation,
			LocationID: &loc.ID,
		})
		if err != nil {
			return err
		}
		if seq != 0 || collector.Len() != 2 {
			t.Fatalf("expected deferred rfid_tag create seq=0 len=2, got seq=%d len=%d", seq, collector.Len())
		}

		newStatus := domain.TagStatusDamaged
		_, seq, err = rfidSvc.UpdateTx(defCtx, tx, principal, wsID, tag.ID, application.UpdateTagInput{
			ExpectedVersion: tag.Version,
			Status:          &newStatus,
		})
		if err != nil {
			return err
		}
		if seq != 0 || collector.Len() != 3 {
			t.Fatalf("expected deferred rfid_tag update seq=0 len=3, got seq=%d len=%d", seq, collector.Len())
		}

		var preFlushCount int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM magatzem.sync_change_log WHERE workspace_id = $1`, wsID).Scan(&preFlushCount); err != nil {
			return err
		}
		if preFlushCount != 0 {
			t.Fatalf("expected 0 sync_change_log rows before flush, got %d", preFlushCount)
		}

		maxSeq, err := invapp.FlushDeferredSyncChanges(defCtx, tx, rfidRepo, collector)
		if err != nil || maxSeq == 0 {
			return err
		}

		rows, err := tx.Query(ctx, `SELECT entity_type FROM magatzem.sync_change_log WHERE workspace_id = $1 ORDER BY seq ASC`, wsID)
		if err != nil {
			return err
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var et string
			if err := rows.Scan(&et); err != nil {
				return err
			}
			got = append(got, et)
		}
		if len(got) != 3 || got[0] != "location" || got[1] != "rfid_tag" || got[2] != "rfid_tag" {
			t.Fatalf("unexpected sync order after flush: %v", got)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("rfid deferred sync tx: %v", err)
	}
}
