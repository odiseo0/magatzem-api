package application_test

import (
	"bytes"
	"encoding/json"
	"errors"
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
	"github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invhttp "github.com/odiseo0/magatzem-api/internal/inventory/http"
	"github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

func TestIncidentServiceAndHTTPFlow(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 6)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	repo := repository.NewPostgresRepository()
	incSvc := application.NewIncidentService(pool, repo, auditRepo, wsSvc)
	locSvc := application.NewLocationService(pool, repo, auditRepo, wsSvc)
	itemSvc := application.NewItemService(pool, repo, auditRepo, wsSvc)

	fixedNow := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	incSvc.WithClock(func() time.Time { return fixedNow })

	ws1 := mustV7(t)
	ws2 := mustV7(t)
	mgrID := mustV7(t)
	useID := mustV7(t)
	pendingMediaID := mustV7(t)
	readyMediaID := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES
			($1, 'https://auth.test/', 'sub-inc-mgr', 'inc-mgr@magatzem.test', NULL, 'Mgr', 'active'),
			($2, 'https://auth.test/', 'sub-inc-use', 'inc-use@magatzem.test', NULL, 'Use', 'active')
	`, mgrID, useID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Inc WS1', 'UTC', 'USD'), ($2, 'Inc WS2', 'UTC', 'USD')
	`, ws1, ws2); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage)
		VALUES
			($1, $4, $6, 'member', 'granted', 'granted', 'granted'),
			($2, $4, $7, 'member', 'granted', 'granted', 'none'),
			($3, $5, $6, 'member', 'granted', 'granted', 'granted')
	`, mustV7(t), mustV7(t), mustV7(t), ws1, ws2, mgrID, useID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	mgr := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: mgrID}
	use := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: useID}

	roleDock := domain.LocationRoleDock
	loc1, err := locSvc.Create(ctx, mgr, ws1, application.CreateLocationInput{
		Name: "Muelle 1", Code: "DOCK-1", LocationType: domain.LocationTypeZone, LocationRole: &roleDock,
	})
	if err != nil {
		t.Fatalf("CreateLocation ws1: %v", err)
	}
	loc2, err := locSvc.Create(ctx, mgr, ws2, application.CreateLocationInput{
		Name: "Muelle 2", Code: "DOCK-2", LocationType: domain.LocationTypeZone, LocationRole: &roleDock,
	})
	if err != nil {
		t.Fatalf("CreateLocation ws2: %v", err)
	}
	item1, err := itemSvc.Create(ctx, mgr, ws1, application.CreateItemInput{
		Name: "Caja Dañada", ItemKind: domain.ItemKindConsumable, Category: "General", BaseUnit: domain.BaseUnitBox,
	})
	if err != nil {
		t.Fatalf("CreateItem ws1: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.media_assets (id, workspace_id, bucket, object_key, purpose, mime_type, byte_size, status, created_by_user_id)
		VALUES
			($1, $3, 'bkt', 'k/pending.webp', 'incident_photo', 'image/webp', 100, 'pending_upload', $4),
			($2, $3, 'bkt', 'k/ready.webp', 'incident_photo', 'image/webp', 100, 'ready', $4)
	`, pendingMediaID, readyMediaID, ws1, useID); err != nil {
		t.Fatalf("seed media_assets: %v", err)
	}

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	authMw := httputil.Auth(stubAuthForInv{
		tokens: map[string]authdomain.Principal{"tok-mgr": mgr, "tok-use": use},
	}, logger)
	mux := http.NewServeMux()
	invhttp.NewIncidentHandler(incSvc, authMw, wsSvc, logger).RegisterRoutes(mux)

	doReq := func(method, path, tok string, body any) *httptest.ResponseRecorder {
		var rBody io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rBody = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, rBody)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Workspace-Id", ws1.String())
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Pending photoMediaId returns 409 MEDIA_NOT_CONFIRMED.
	recPending := doReq(http.MethodPost, "/v1/incidents", "tok-use", map[string]any{
		"incidentType": "damaged",
		"itemId":       item1.ID.String(),
		"locationId":   loc1.ID.String(),
		"photoMediaId": pendingMediaID.String(),
	})
	if recPending.Code != http.StatusConflict || !strings.Contains(recPending.Body.String(), httputil.CodeMediaNotConfirmed) {
		t.Fatalf("pending photoMediaId status=%d body=%s, want 409 MEDIA_NOT_CONFIRMED", recPending.Code, recPending.Body.String())
	}

	// 2. Cross-workspace locationId fails cleanly with 422 VALIDATION_ERROR (never 500).
	recCross := doReq(http.MethodPost, "/v1/incidents", "tok-use", map[string]any{
		"incidentType": "damaged",
		"locationId":   loc2.ID.String(),
	})
	if recCross.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cross-workspace locationId status=%d body=%s, want 422", recCross.Code, recCross.Body.String())
	}

	// 3. Valid create with client UUIDv7 & confirmed photoMediaId returns 201 Created.
	clientIncID := mustV7(t)
	note := "Caja aplastada en muelle"
	recOK := doReq(http.MethodPost, "/v1/incidents", "tok-use", map[string]any{
		"id":           clientIncID.String(),
		"incidentType": "damaged",
		"itemId":       item1.ID.String(),
		"locationId":   loc1.ID.String(),
		"photoMediaId": readyMediaID.String(),
		"notes":        note,
	})
	if recOK.Code != http.StatusCreated {
		t.Fatalf("create incident status=%d body=%s, want 201", recOK.Code, recOK.Body.String())
	}

	// 4. inventory_use cannot resolve (403); inventory_manage resolves (200); re-resolve fails (422).
	recResForbid := doReq(http.MethodPatch, "/v1/incidents/"+clientIncID.String()+"/resolve", "tok-use", map[string]any{
		"status": "resolved",
		"notes":  "Reemplazada",
	})
	if recResForbid.Code != http.StatusForbidden {
		t.Fatalf("inventory_use resolve status=%d, want 403", recResForbid.Code)
	}

	recResOK := doReq(http.MethodPatch, "/v1/incidents/"+clientIncID.String()+"/resolve", "tok-mgr", map[string]any{
		"status": "resolved",
		"notes":  "Reemplazada",
	})
	if recResOK.Code != http.StatusOK {
		t.Fatalf("resolve incident status=%d body=%s, want 200", recResOK.Code, recResOK.Body.String())
	}
	var resolved domain.Incident
	if err := json.NewDecoder(recResOK.Body).Decode(&resolved); err != nil {
		t.Fatalf("decode resolved incident: %v", err)
	}
	if resolved.Status != domain.IncidentStatusResolved || resolved.ResolvedByUserID == nil || *resolved.ResolvedByUserID != mgrID {
		t.Fatalf("unexpected resolved incident: %+v", resolved)
	}

	recReResolve := doReq(http.MethodPatch, "/v1/incidents/"+clientIncID.String()+"/resolve", "tok-mgr", map[string]any{
		"status": "dismissed",
	})
	if recReResolve.Code != http.StatusUnprocessableEntity {
		t.Fatalf("re-resolve closed incident status=%d, want 422", recReResolve.Code)
	}

	// 5. List filters and sync_change_log verification.
	recList := doReq(http.MethodGet, "/v1/incidents?status=resolved&incidentType=damaged", "tok-use", nil)
	if recList.Code != http.StatusOK {
		t.Fatalf("list incidents status=%d body=%s", recList.Code, recList.Body.String())
	}
	var listRes application.ListIncidentsResult
	if err := json.NewDecoder(recList.Body).Decode(&listRes); err != nil {
		t.Fatalf("decode list incidents: %v", err)
	}
	if listRes.Total != 1 || len(listRes.Items) != 1 || listRes.Items[0].ID != clientIncID {
		t.Fatalf("unexpected list incidents result: %+v", listRes)
	}

	var sclCount int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM magatzem.sync_change_log
		WHERE workspace_id = $1 AND entity_type = 'incident' AND entity_id = $2
	`, ws1, clientIncID).Scan(&sclCount); err != nil {
		t.Fatalf("count incident sync_change_log: %v", err)
	}
	if sclCount != 2 {
		t.Fatalf("expected 2 incident sync_change_log entries (create+resolve), got %d", sclCount)
	}

	// Regression T04: fallback CheckMediaReady rejects ready media with import_file/export_report purpose (409 MEDIA_NOT_CONFIRMED).
	wrongPurposeMediaID := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.media_assets
			(id, workspace_id, bucket, object_key, purpose, mime_type, byte_size, status, created_by_user_id, confirmed_at)
		VALUES ($1, $2, 'bkt', 'k-exp-wrong-purpose', 'export_report', 'application/pdf', 128, 'ready', $3, $4)
	`, wrongPurposeMediaID, ws1, mgrID, fixedNow); err != nil {
		t.Fatalf("seed export_report media_asset: %v", err)
	}
	recWrongPurpose := doReq(http.MethodPost, "/v1/incidents", "tok-use", map[string]any{
		"incidentType": "damaged",
		"itemId":       item1.ID.String(),
		"locationId":   loc1.ID.String(),
		"photoMediaId": wrongPurposeMediaID.String(),
	})
	if recWrongPurpose.Code != http.StatusConflict || !strings.Contains(recWrongPurpose.Body.String(), httputil.CodeMediaNotConfirmed) {
		t.Fatalf("POST /v1/incidents with export_report photoMediaId got %d body=%s, want 409 MEDIA_NOT_CONFIRMED", recWrongPurpose.Code, recWrongPurpose.Body.String())
	}

	// Ensure unused error imports stay clean.
	_ = errors.Is(wsdomain.ErrForbidden, wsdomain.ErrForbidden)
	_ = uuid.Nil
}
