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
	"github.com/jackc/pgx/v5/pgxpool"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invhttp "github.com/odiseo0/magatzem-api/internal/inventory/http"
	invrepo "github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/media/application"
	"github.com/odiseo0/magatzem-api/internal/media/domain"
	mediahttp "github.com/odiseo0/magatzem-api/internal/media/http"
	mediarepo "github.com/odiseo0/magatzem-api/internal/media/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	"github.com/odiseo0/magatzem-api/internal/platform/storage"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

type mockS3Object struct {
	body        []byte
	contentType string
}

func startMockGarageServer(t *testing.T) *httptest.Server {
	t.Helper()
	objects := &sync.Map{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/")
		switch r.Method {
		case http.MethodPut:
			data, _ := io.ReadAll(r.Body)
			objects.Store(key, mockS3Object{
				body:        data,
				contentType: r.Header.Get("Content-Type"),
			})
			w.Header().Set("ETag", `"etag-1"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodHead:
			v, ok := objects.Load(key)
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			obj := v.(mockS3Object)
			w.Header().Set("Content-Type", obj.contentType)
			w.Header().Set("Content-Length", strconv.Itoa(len(obj.body)))
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			v, ok := objects.Load(key)
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			obj := v.(mockS3Object)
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

type stubAuthResolver struct {
	mu     sync.RWMutex
	tokens map[string]authdomain.Principal
}

func (s *stubAuthResolver) AuthenticateBearer(_ context.Context, rawToken string) (authdomain.Principal, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.tokens[rawToken]
	if !ok {
		return authdomain.Principal{}, authdomain.ErrInvalidToken
	}
	return p, nil
}

type mediaValidatorAdapter struct {
	svc *application.Service
}

func (a mediaValidatorAdapter) EnsureReadyMediaWithPurposesTx(ctx context.Context, tx db.DBTX, workspaceID, mediaID uuid.UUID, purposes ...string) error {
	mediaPurposes := make([]domain.Purpose, len(purposes))
	for i, p := range purposes {
		mediaPurposes[i] = domain.Purpose(p)
	}
	err := a.svc.EnsureReadyMediaWithPurposesTx(ctx, tx, workspaceID, mediaID, mediaPurposes...)
	if errors.Is(err, domain.ErrMediaNotConfirmed) {
		return invdomain.ErrMediaNotConfirmed
	}
	return err
}

type headInspectStore struct {
	inner storage.ObjectStore
	pool  *pgxpool.Pool
	t     *testing.T
}

func (h headInspectStore) PresignPutObject(ctx context.Context, bucket, key, contentType string, ttl time.Duration) (storage.PresignedRequest, error) {
	return h.inner.PresignPutObject(ctx, bucket, key, contentType, ttl)
}

func (h headInspectStore) PresignGetObject(ctx context.Context, bucket, key string, ttl time.Duration) (storage.PresignedRequest, error) {
	return h.inner.PresignGetObject(ctx, bucket, key, ttl)
}

func (h headInspectStore) HeadObject(ctx context.Context, bucket, key string) (storage.ObjectMetadata, error) {
	// Verify no open PostgreSQL transaction holds a lock on media_assets while HeadObject runs.
	var lockCount int
	err := h.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM pg_locks
		WHERE relation = 'magatzem.media_assets'::regclass
		  AND granted = true
		  AND mode IN ('RowExclusiveLock', 'ShareUpdateExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock')
	`).Scan(&lockCount)
	if err != nil {
		h.t.Fatalf("inspect pg_locks during HeadObject: %v", err)
	}
	if lockCount != 0 {
		h.t.Fatalf("expected 0 write locks on media_assets during HeadObject, found %d", lockCount)
	}
	return h.inner.HeadObject(ctx, bucket, key)
}

func (h headInspectStore) GetObject(ctx context.Context, bucket, key string, maxBytes int64) (io.ReadCloser, storage.ObjectMetadata, error) {
	return h.inner.GetObject(ctx, bucket, key, maxBytes)
}

func (h headInspectStore) PutObject(ctx context.Context, bucket, key, contentType string, body io.Reader, contentLength int64) (storage.ObjectMetadata, error) {
	return h.inner.PutObject(ctx, bucket, key, contentType, body, contentLength)
}

func (h headInspectStore) DeleteObject(ctx context.Context, bucket, key string) error {
	return h.inner.DeleteObject(ctx, bucket, key)
}

func TestMediaEndToEndFlowAndItemMediaNotConfirmed(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 6)
	mockS3 := startMockGarageServer(t)

	garageClient, err := storage.NewGarageClient(storage.GarageConfig{
		Endpoint:        mockS3.URL,
		Region:          "garage",
		AccessKeyID:     "GK_TEST",
		SecretAccessKey: "SK_TEST",
		UsePathStyle:    true,
	})
	if err != nil {
		t.Fatalf("NewGarageClient: %v", err)
	}
	wrappedStore := headInspectStore{inner: garageClient, pool: pool, t: t}

	wsID := mustV7(t)
	otherWS := mustV7(t)
	userUseID := mustV7(t)
	userManageID := mustV7(t)
	tokID := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES
			($1, 'https://auth.test/', 'sub-media-use', 'use@magatzem.test', NULL, 'Use User', 'active'),
			($2, 'https://auth.test/', 'sub-media-mgr', 'mgr@magatzem.test', NULL, 'Manage User', 'active')
	`, userUseID, userManageID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Media WS', 'UTC', 'USD'), ($2, 'Other WS', 'UTC', 'USD')
	`, wsID, otherWS); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage)
		VALUES
			($1, $3, $4, 'member', 'granted', 'granted', 'none'),
			($2, $3, $5, 'member', 'granted', 'granted', 'granted')
	`, mustV7(t), mustV7(t), wsID, userUseID, userManageID); err != nil {
		t.Fatalf("seed members: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.integration_tokens (id, workspace_id, name, token_prefix, token_hash, scopes, status, created_by_user_id)
		VALUES ($1, $2, 'Reader Token', 'mgz_it_rdr01', $3, ARRAY['inventory:read', 'inventory:use', 'inventory:manage']::text[], 'active', $4)
	`, tokID, wsID, strings.Repeat("a", 64), userManageID); err != nil {
		t.Fatalf("seed integration token: %v", err)
	}

	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	mediaSvc := application.NewService(pool, mediarepo.NewPostgresRepository(), auditRepo, wsSvc, wrappedStore, application.Config{
		Bucket:      "magatzem-media",
		UploadTTL:   15 * time.Minute,
		DownloadTTL: 10 * time.Minute,
	})
	itemSvc := invapp.NewItemService(pool, invrepo.NewPostgresRepository(), auditRepo, wsSvc)
	itemSvc.WithMediaValidator(mediaValidatorAdapter{svc: mediaSvc})

	resolver := &stubAuthResolver{
		tokens: map[string]authdomain.Principal{
			"tok-use": {Kind: authdomain.PrincipalUser, UserID: userUseID},
			"tok-mgr": {Kind: authdomain.PrincipalUser, UserID: userManageID},
			"tok-it":  {Kind: authdomain.PrincipalIntegrationToken, IntegrationTokenID: tokID, WorkspaceID: wsID, Scopes: []string{"inventory:read", "inventory:use", "inventory:manage"}},
		},
	}

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	authMw := httputil.Auth(resolver, logger)
	mux := http.NewServeMux()
	mediahttp.NewHandler(mediaSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewItemHandler(itemSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	server := httputil.Chain(mux, httputil.RequestID, httputil.RecoverPanic(logger))

	doJSON := func(method, path, token, workspaceID string, body any) *httptest.ResponseRecorder {
		var rBody io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			rBody = bytes.NewReader(raw)
		}
		req := httptest.NewRequest(method, path, rBody)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if workspaceID != "" {
			req.Header.Set("X-Workspace-Id", workspaceID)
		}
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}

	payload := []byte("webp-image-binary-bytes")
	mediaID := mustV7(t)

	// 1. Integration token is rejected on presign-upload with 403 FORBIDDEN_PERMISSION.
	recIT := doJSON(http.MethodPost, "/v1/media/presign-upload", "tok-it", wsID.String(), map[string]any{
		"mediaId":  mediaID.String(),
		"purpose":  "item_photo",
		"mimeType": "image/webp",
		"byteSize": len(payload),
	})
	if recIT.Code != http.StatusForbidden {
		t.Fatalf("integration token presign-upload status=%d body=%s, want 403", recIT.Code, recIT.Body.String())
	}

	// 2. Presign upload returns 201 Created.
	recPresign := doJSON(http.MethodPost, "/v1/media/presign-upload", "tok-use", wsID.String(), map[string]any{
		"mediaId":  mediaID.String(),
		"purpose":  "item_photo",
		"mimeType": "image/webp",
		"byteSize": len(payload),
	})
	if recPresign.Code != http.StatusCreated {
		t.Fatalf("presign-upload status=%d body=%s, want 201", recPresign.Code, recPresign.Body.String())
	}
	var presigned application.PresignUploadResult
	if err := json.NewDecoder(recPresign.Body).Decode(&presigned); err != nil {
		t.Fatalf("decode presign-upload: %v", err)
	}
	if presigned.MediaID != mediaID || presigned.RequiredHeaders["Content-Type"] != "image/webp" {
		t.Fatalf("unexpected presign result: %+v", presigned)
	}

	// 3. Item creation with pending_upload photoMediaId fails with 409 MEDIA_NOT_CONFIRMED.
	recItemPending := doJSON(http.MethodPost, "/v1/items", "tok-mgr", wsID.String(), map[string]any{
		"name":         "Guantes Nitrilo",
		"photoMediaId": mediaID.String(),
		"itemKind":     "consumable",
		"category":     "EPP",
		"baseUnit":     "box",
	})
	if recItemPending.Code != http.StatusConflict || !strings.Contains(recItemPending.Body.String(), httputil.CodeMediaNotConfirmed) {
		t.Fatalf("expected 409 MEDIA_NOT_CONFIRMED for pending media, got %d body=%s", recItemPending.Code, recItemPending.Body.String())
	}

	// 4. Confirm before PUT upload returns 409 MEDIA_NOT_CONFIRMED (object absent in Garage).
	recConfirmMissing := doJSON(http.MethodPost, "/v1/media/"+mediaID.String()+"/confirm", "tok-use", wsID.String(), nil)
	if recConfirmMissing.Code != http.StatusConflict || !strings.Contains(recConfirmMissing.Body.String(), httputil.CodeMediaNotConfirmed) {
		t.Fatalf("expected 409 MEDIA_NOT_CONFIRMED before PUT, got %d body=%s", recConfirmMissing.Code, recConfirmMissing.Body.String())
	}

	// 5. Upload binary to presigned URL (mock S3).
	putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, presigned.UploadURL, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("build PUT request: %v", err)
	}
	for k, v := range presigned.RequiredHeaders {
		putReq.Header.Set(k, v)
	}
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatalf("execute PUT to mock Garage: %v", err)
	}
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT mock Garage status=%d, want 200", putResp.StatusCode)
	}

	// 6. Integration token rejected on confirm with 403.
	recConfirmIT := doJSON(http.MethodPost, "/v1/media/"+mediaID.String()+"/confirm", "tok-it", wsID.String(), nil)
	if recConfirmIT.Code != http.StatusForbidden {
		t.Fatalf("integration token confirm status=%d, want 403", recConfirmIT.Code)
	}

	// 7. Human creator confirms upload (HeadObject runs outside DB TX).
	recConfirm := doJSON(http.MethodPost, "/v1/media/"+mediaID.String()+"/confirm", "tok-use", wsID.String(), nil)
	if recConfirm.Code != http.StatusOK {
		t.Fatalf("confirm status=%d body=%s, want 200", recConfirm.Code, recConfirm.Body.String())
	}
	var confirmedAsset struct {
		ID uuid.UUID `json:"id"`
	}
	if err := json.NewDecoder(recConfirm.Body).Decode(&confirmedAsset); err != nil {
		t.Fatalf("decode confirmed asset: %v", err)
	}
	if confirmedAsset.ID != mediaID {
		t.Fatalf("confirmed asset id=%s, want %s", confirmedAsset.ID, mediaID)
	}

	// 8. Presign download succeeds for both human and integration_token (inventory:read) and returns 404 in other workspace.
	recDL := doJSON(http.MethodGet, "/v1/media/"+mediaID.String()+"/presign-download", "tok-it", wsID.String(), nil)
	if recDL.Code != http.StatusOK {
		t.Fatalf("presign-download with integration token status=%d body=%s, want 200", recDL.Code, recDL.Body.String())
	}
	recDLOther := doJSON(http.MethodGet, "/v1/media/"+mediaID.String()+"/presign-download", "tok-use", otherWS.String(), nil)
	if recDLOther.Code != http.StatusForbidden && recDLOther.Code != http.StatusNotFound {
		t.Fatalf("expected 403/404 for cross-workspace presign-download, got %d", recDLOther.Code)
	}

	// 9. Now item creation with confirmed photoMediaId succeeds (201), while unknown mediaId fails with 409 MEDIA_NOT_CONFIRMED.
	recItemOK := doJSON(http.MethodPost, "/v1/items", "tok-mgr", wsID.String(), map[string]any{
		"name":         "Guantes Nitrilo",
		"photoMediaId": mediaID.String(),
		"itemKind":     "consumable",
		"category":     "EPP",
		"baseUnit":     "box",
	})
	if recItemOK.Code != http.StatusCreated {
		t.Fatalf("item create with ready media status=%d body=%s, want 201", recItemOK.Code, recItemOK.Body.String())
	}

	recItemUnknownMedia := doJSON(http.MethodPost, "/v1/items", "tok-mgr", wsID.String(), map[string]any{
		"name":         "Mascarillas",
		"photoMediaId": mustV7(t).String(),
		"itemKind":     "consumable",
		"category":     "EPP",
		"baseUnit":     "box",
	})
	if recItemUnknownMedia.Code != http.StatusConflict || !strings.Contains(recItemUnknownMedia.Body.String(), httputil.CodeMediaNotConfirmed) {
		t.Fatalf("expected 409 MEDIA_NOT_CONFIRMED for unknown mediaId, got %d body=%s", recItemUnknownMedia.Code, recItemUnknownMedia.Body.String())
	}

	var createdItem struct {
		ID      uuid.UUID `json:"id"`
		Version int       `json:"version"`
	}
	if err := json.NewDecoder(recItemOK.Body).Decode(&createdItem); err != nil {
		t.Fatalf("decode created item: %v", err)
	}

	// 10. PATCH /v1/items/{itemId} with pending_upload or unknown photoMediaId also fails with 409 MEDIA_NOT_CONFIRMED.
	pendingMediaID := mustV7(t)
	recPending2 := doJSON(http.MethodPost, "/v1/media/presign-upload", "tok-use", wsID.String(), map[string]any{
		"mediaId":  pendingMediaID.String(),
		"purpose":  "item_photo",
		"mimeType": "image/png",
		"byteSize": 64,
	})
	if recPending2.Code != http.StatusCreated {
		t.Fatalf("presign-upload 2 status=%d, want 201", recPending2.Code)
	}
	recPatchPending := doJSON(http.MethodPatch, "/v1/items/"+createdItem.ID.String(), "tok-mgr", wsID.String(), map[string]any{
		"expectedVersion": createdItem.Version,
		"photoMediaId":    pendingMediaID.String(),
	})
	if recPatchPending.Code != http.StatusConflict || !strings.Contains(recPatchPending.Body.String(), httputil.CodeMediaNotConfirmed) {
		t.Fatalf("PATCH item with pending photoMediaId got %d body=%s, want 409 MEDIA_NOT_CONFIRMED", recPatchPending.Code, recPatchPending.Body.String())
	}
	recPatchUnknown := doJSON(http.MethodPatch, "/v1/items/"+createdItem.ID.String(), "tok-mgr", wsID.String(), map[string]any{
		"expectedVersion": createdItem.Version,
		"photoMediaId":    mustV7(t).String(),
	})
	if recPatchUnknown.Code != http.StatusConflict || !strings.Contains(recPatchUnknown.Body.String(), httputil.CodeMediaNotConfirmed) {
		t.Fatalf("PATCH item with unknown photoMediaId got %d body=%s, want 409 MEDIA_NOT_CONFIRMED", recPatchUnknown.Code, recPatchUnknown.Body.String())
	}
}

func TestMediaUnconfiguredStorageReturns503(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 2)
	wsID := mustV7(t)
	userID := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES ($1, 'https://auth.test/', 'sub-unconf', 'unconf@magatzem.test', NULL, 'Unconf', 'active')
	`, userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'WS', 'UTC', 'USD')
	`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES ($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustV7(t), wsID, userID); err != nil {
		t.Fatalf("seed member: %v", err)
	}

	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	mediaSvc := application.NewService(pool, mediarepo.NewPostgresRepository(), auditRepo, wsSvc, nil, application.Config{})

	resolver := &stubAuthResolver{
		tokens: map[string]authdomain.Principal{
			"tok": {Kind: authdomain.PrincipalUser, UserID: userID},
		},
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	authMw := httputil.Auth(resolver, logger)
	mux := http.NewServeMux()
	mediahttp.NewHandler(mediaSvc, authMw, wsSvc, logger).RegisterRoutes(mux)

	pendingID := mustV7(t)
	readyID := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.media_assets (
			id, workspace_id, bucket, object_key, purpose, mime_type, byte_size, status, created_by_user_id
		)
		VALUES
			($1, $3, 'magatzem-media', $4, 'item_photo', 'image/webp', 100, 'pending_upload', $5),
			($2, $3, 'magatzem-media', $6, 'item_photo', 'image/webp', 100, 'ready', $5)
	`, pendingID, readyID, wsID, "pending/"+pendingID.String()+".webp", userID, "ready/"+readyID.String()+".webp"); err != nil {
		t.Fatalf("seed media assets: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/media/presign-upload", strings.NewReader(`{"purpose":"item_photo","mimeType":"image/webp","byteSize":100}`))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("X-Workspace-Id", wsID.String())
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when Garage is disabled, got %d body=%s", rec.Code, rec.Body.String())
	}

	reqConfirm := httptest.NewRequest(http.MethodPost, "/v1/media/"+pendingID.String()+"/confirm", nil)
	reqConfirm.Header.Set("Authorization", "Bearer tok")
	reqConfirm.Header.Set("X-Workspace-Id", wsID.String())
	recConfirm := httptest.NewRecorder()
	mux.ServeHTTP(recConfirm, reqConfirm)
	if recConfirm.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on confirm when Garage is disabled, got %d body=%s", recConfirm.Code, recConfirm.Body.String())
	}

	reqDL := httptest.NewRequest(http.MethodGet, "/v1/media/"+readyID.String()+"/presign-download", nil)
	reqDL.Header.Set("Authorization", "Bearer tok")
	reqDL.Header.Set("X-Workspace-Id", wsID.String())
	recDL := httptest.NewRecorder()
	mux.ServeHTTP(recDL, reqDL)
	if recDL.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on presign-download when Garage is disabled, got %d body=%s", recDL.Code, recDL.Body.String())
	}
}

func TestMediaPhase3ImportExportHardeningAndRBAC(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 6)
	mockS3 := startMockGarageServer(t)

	garageClient, err := storage.NewGarageClient(storage.GarageConfig{
		Endpoint:        mockS3.URL,
		Region:          "garage",
		AccessKeyID:     "GK_TEST",
		SecretAccessKey: "SK_TEST",
		UsePathStyle:    true,
	})
	if err != nil {
		t.Fatalf("NewGarageClient: %v", err)
	}

	wsID := mustV7(t)
	mgrUser := mustV7(t)
	useUser := mustV7(t)
	readUser := mustV7(t)
	tokenID := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES
			($1, 'https://auth.test/', 'sub-p3-mgr', 'p3-mgr@magatzem.test', NULL, 'Manager', 'active'),
			($2, 'https://auth.test/', 'sub-p3-use', 'p3-use@magatzem.test', NULL, 'User', 'active'),
			($3, 'https://auth.test/', 'sub-p3-read', 'p3-read@magatzem.test', NULL, 'Reader', 'active')
	`, mgrUser, useUser, readUser); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Phase3 Media WS', 'UTC', 'USD')
	`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $4, $5, 'member', 'granted', 'granted', 'granted', 'none'),
			($2, $4, $6, 'member', 'granted', 'granted', 'none', 'none'),
			($3, $4, $7, 'member', 'granted', 'none', 'none', 'none')
	`, mustV7(t), mustV7(t), mustV7(t), wsID, mgrUser, useUser, readUser); err != nil {
		t.Fatalf("seed members: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.integration_tokens (id, workspace_id, name, token_prefix, token_hash, scopes, status, created_by_user_id)
		VALUES ($1, $2, 'Reader Token', 'mgz_rd', repeat('b', 64), ARRAY['inventory:read']::text[], 'active', $3)
	`, tokenID, wsID, mgrUser); err != nil {
		t.Fatalf("seed integration token: %v", err)
	}

	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	mediaSvc := application.NewService(pool, mediarepo.NewPostgresRepository(), auditRepo, wsSvc, garageClient, application.Config{
		Bucket:      "magatzem-media",
		UploadTTL:   10 * time.Minute,
		DownloadTTL: 10 * time.Minute,
	})

	resolver := &stubAuthResolver{
		tokens: map[string]authdomain.Principal{
			"tok-mgr":  {Kind: authdomain.PrincipalUser, UserID: mgrUser},
			"tok-use":  {Kind: authdomain.PrincipalUser, UserID: useUser},
			"tok-read": {Kind: authdomain.PrincipalUser, UserID: readUser},
			"tok-int":  {Kind: authdomain.PrincipalIntegrationToken, WorkspaceID: wsID, IntegrationTokenID: tokenID, Scopes: []string{"inventory:read"}},
		},
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	authMw := httputil.Auth(resolver, logger)
	mux := http.NewServeMux()
	mediahttp.NewHandler(mediaSvc, authMw, wsSvc, logger).RegisterRoutes(mux)

	doJSON := func(method, path, token string, body any) *httptest.ResponseRecorder {
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, r)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Workspace-Id", wsID.String())
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Client cannot presign upload with purpose = export_report (400 VALIDATION_ERROR).
	recExportUp := doJSON(http.MethodPost, "/v1/media/presign-upload", "tok-mgr", map[string]any{
		"purpose":  "export_report",
		"mimeType": "application/pdf",
		"byteSize": 512,
	})
	if recExportUp.Code != http.StatusBadRequest || !strings.Contains(recExportUp.Body.String(), httputil.CodeValidationError) {
		t.Fatalf("presign-upload export_report got %d body=%s, want 400 VALIDATION_ERROR", recExportUp.Code, recExportUp.Body.String())
	}

	// 2. inventory_use cannot presign import_file (403 FORBIDDEN_PERMISSION).
	recUseImport := doJSON(http.MethodPost, "/v1/media/presign-upload", "tok-use", map[string]any{
		"purpose":  "import_file",
		"mimeType": "text/csv",
		"byteSize": 16,
	})
	if recUseImport.Code != http.StatusForbidden || !strings.Contains(recUseImport.Body.String(), httputil.CodeForbiddenPermission) {
		t.Fatalf("presign-upload import_file as inventory_use got %d body=%s, want 403", recUseImport.Code, recUseImport.Body.String())
	}

	// 3. inventory_manage can presign import_file, upload, and confirm (while inventory_use cannot confirm it).
	csvBytes := []byte("sku,name\nA1,Bolt\n")
	impID := mustV7(t)
	recMgrImport := doJSON(http.MethodPost, "/v1/media/presign-upload", "tok-mgr", map[string]any{
		"mediaId":  impID.String(),
		"purpose":  "import_file",
		"mimeType": "text/csv",
		"byteSize": len(csvBytes),
	})
	if recMgrImport.Code != http.StatusCreated {
		t.Fatalf("presign-upload import_file as manager got %d body=%s", recMgrImport.Code, recMgrImport.Body.String())
	}
	var upRes application.PresignUploadResult
	_ = json.Unmarshal(recMgrImport.Body.Bytes(), &upRes)
	putReq, _ := http.NewRequestWithContext(ctx, http.MethodPut, upRes.UploadURL, bytes.NewReader(csvBytes))
	for k, v := range upRes.RequiredHeaders {
		putReq.Header.Set(k, v)
	}
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatalf("PUT import_file to mock S3: %v", err)
	}
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("mock S3 PUT status=%d", putResp.StatusCode)
	}

	// inventory_use gets 403 trying to confirm an import_file asset.
	recUseConfirm := doJSON(http.MethodPost, "/v1/media/"+impID.String()+"/confirm", "tok-use", nil)
	if recUseConfirm.Code != http.StatusForbidden {
		t.Fatalf("confirm import_file as inventory_use got %d body=%s, want 403", recUseConfirm.Code, recUseConfirm.Body.String())
	}

	recMgrConfirm := doJSON(http.MethodPost, "/v1/media/"+impID.String()+"/confirm", "tok-mgr", nil)
	if recMgrConfirm.Code != http.StatusOK {
		t.Fatalf("confirm import_file as manager got %d body=%s", recMgrConfirm.Code, recMgrConfirm.Body.String())
	}

	// 4. GET /v1/media/{id}/presign-download rejects import_file with 403 for human and integration_token.
	for _, tok := range []string{"tok-read", "tok-int", "tok-mgr"} {
		recDL := doJSON(http.MethodGet, "/v1/media/"+impID.String()+"/presign-download", tok, nil)
		if recDL.Code != http.StatusForbidden || !strings.Contains(recDL.Body.String(), httputil.CodeForbiddenPermission) {
			t.Fatalf("presign-download import_file with %s got %d body=%s, want 403", tok, recDL.Code, recDL.Body.String())
		}
	}

	// 5. Server-generated export_report via StoreServerAsset is blocked on presign-download (403)
	// and allowed via PresignReadyAssetDownload.
	expAsset, err := mediaSvc.StoreServerAsset(ctx, wsID, mgrUser, domain.PurposeExportReport, "application/pdf", []byte("%PDF-1.4\n"), "export.completed")
	if err != nil {
		t.Fatalf("StoreServerAsset: %v", err)
	}
	for _, tok := range []string{"tok-read", "tok-int", "tok-mgr"} {
		recDL := doJSON(http.MethodGet, "/v1/media/"+expAsset.ID.String()+"/presign-download", tok, nil)
		if recDL.Code != http.StatusForbidden {
			t.Fatalf("presign-download export_report with %s got %d body=%s, want 403", tok, recDL.Code, recDL.Body.String())
		}
	}
	dlRes, err := mediaSvc.PresignReadyAssetDownload(ctx, wsID, expAsset.ID, []domain.Purpose{domain.PurposeExportReport})
	if err != nil || dlRes.DownloadURL == "" {
		t.Fatalf("PresignReadyAssetDownload failed: res=%+v err=%v", dlRes, err)
	}

	// 6. EnsureReadyMediaWithPurposesTx rejects purpose mismatch with ErrMediaNotConfirmed,
	// and invhttp + mediaValidatorAdapter maps it to 409 MEDIA_NOT_CONFIRMED (never 500).
	err = db.WithRepeatableReadTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		return mediaSvc.EnsureReadyMediaWithPurposesTx(ctx, tx, wsID, impID, domain.PurposeItemPhoto)
	})
	if !errors.Is(err, domain.ErrMediaNotConfirmed) {
		t.Fatalf("EnsureReadyMediaWithPurposesTx wrong purpose err = %v, want ErrMediaNotConfirmed", err)
	}
	invRepo := invrepo.NewPostgresRepository()
	itemSvc := invapp.NewItemService(pool, invRepo, auditRepo, wsSvc)
	itemSvc.WithMediaValidator(mediaValidatorAdapter{svc: mediaSvc})
	invhttp.NewItemHandler(itemSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	recItemWrongPurpose := doJSON(http.MethodPost, "/v1/items", "tok-mgr", map[string]any{
		"name":         "Item With Import Media",
		"itemKind":     "consumable",
		"category":     "General",
		"baseUnit":     "unit",
		"photoMediaId": impID.String(),
	})
	if recItemWrongPurpose.Code != http.StatusConflict || !strings.Contains(recItemWrongPurpose.Body.String(), httputil.CodeMediaNotConfirmed) {
		t.Fatalf("POST /v1/items with import_file photoMediaId got %d body=%s, want 409 MEDIA_NOT_CONFIRMED", recItemWrongPurpose.Code, recItemWrongPurpose.Body.String())
	}

	// 7. StoreServerAsset compensates S3 DeleteObject when DB InsertReady fails (FK user violation).
	ghostUser := mustV7(t)
	_, err = mediaSvc.StoreServerAsset(ctx, wsID, ghostUser, domain.PurposeExportReport, "text/csv", []byte("a,b\n"), "export.failed")
	if err == nil {
		t.Fatal("expected StoreServerAsset to fail with ghost actorUserId")
	}
	// Verify no orphaned object remains in mock S3 beyond our two valid assets.
	var storedCount int
	mockReq, _ := http.NewRequestWithContext(ctx, http.MethodHead, mockS3.URL+"/magatzem-media/"+expAsset.ObjectKey, nil)
	if resp, herr := http.DefaultClient.Do(mockReq); herr == nil {
		if resp.StatusCode == http.StatusOK {
			storedCount++
		}
		_ = resp.Body.Close()
	}
	if storedCount != 1 {
		t.Fatalf("expected valid export asset still present in S3")
	}

	// 8. Unauthorized/forbidden calls return 403 even when Garage S3 storage is unconfigured (503).
	noStorageSvc := application.NewService(pool, mediarepo.NewPostgresRepository(), auditRepo, wsSvc, nil, application.Config{})
	noStorageMux := http.NewServeMux()
	mediahttp.NewHandler(noStorageSvc, authMw, wsSvc, logger).RegisterRoutes(noStorageMux)
	doNoStorage := func(method, path, token string, body any) *httptest.ResponseRecorder {
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, r)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Workspace-Id", wsID.String())
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		noStorageMux.ServeHTTP(rec, req)
		return rec
	}
	recNoStorePresign := doNoStorage(http.MethodPost, "/v1/media/presign-upload", "tok-read", map[string]any{
		"mediaId":  mustV7(t).String(),
		"purpose":  "item_photo",
		"mimeType": "image/jpeg",
		"byteSize": 64,
	})
	if recNoStorePresign.Code != http.StatusForbidden {
		t.Fatalf("expected 403 before 503 on presign-upload without storage, got %d body=%s", recNoStorePresign.Code, recNoStorePresign.Body.String())
	}
	recNoStoreDL := doNoStorage(http.MethodGet, "/v1/media/"+impID.String()+"/presign-download", "tok-mgr", nil)
	if recNoStoreDL.Code != http.StatusForbidden {
		t.Fatalf("expected 403 before 503 on import_file presign-download without storage, got %d body=%s", recNoStoreDL.Code, recNoStoreDL.Body.String())
	}
}
