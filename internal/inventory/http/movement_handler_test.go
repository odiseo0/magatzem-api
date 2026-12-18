package invhttp_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authapp "github.com/odiseo0/magatzem-api/internal/auth/application"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/auth/oidc"
	authrepo "github.com/odiseo0/magatzem-api/internal/auth/repository"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invhttp "github.com/odiseo0/magatzem-api/internal/inventory/http"
	invrepo "github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

func newEphemeralInventoryHTTPTestHarness(t *testing.T) *invTestHarness {
	t.Helper()
	pool, ctx := dbtest.OpenEphemeralDB(t, 15)
	return buildInventoryHTTPTestHarnessWithPool(t, pool, ctx)
}

func buildInventoryHTTPTestHarnessWithPool(t *testing.T, pool *pgxpool.Pool, ctx context.Context) *invTestHarness {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	const oidcAud = "magatzem-inv-http-test"
	const oidcKid = "inv-test-k1"
	var issuerURL string

	oidcMux := http.NewServeMux()
	oidcMux.HandleFunc("GET /application/o/magatzem/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":   issuerURL,
			"jwks_uri": issuerURL + "jwks/",
		})
	})
	oidcMux.HandleFunc("GET /application/o/magatzem/jwks/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []any{map[string]any{
				"kty": "RSA", "use": "sig", "alg": "RS256", "kid": oidcKid,
				"n": base64.RawURLEncoding.EncodeToString(rsaPriv.PublicKey.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString([]byte{1, 0, 1}),
			}},
		})
	})
	oidcSrv := httptest.NewServer(oidcMux)
	t.Cleanup(oidcSrv.Close)
	issuerURL = oidcSrv.URL + "/application/o/magatzem/"

	verifier, err := oidc.NewVerifier(oidc.Config{
		IssuerURL: issuerURL,
		Audience:  oidcAud,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("oidc.NewVerifier: %v", err)
	}

	auditRepo := auditrepo.NewPostgresRepository()
	authSvc := authapp.NewService(pool, authrepo.NewPostgresRepository(), verifier, authdomain.AuthPublicConfig{
		Provider: "authentik", IssuerURL: issuerURL, Audience: oidcAud,
	})
	authSvc.WithClock(func() time.Time { return now })
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	wsSvc.WithClock(func() time.Time { return now })
	repository := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, repository, auditRepo, wsSvc)
	locSvc.WithClock(func() time.Time { return now })
	supSvc := invapp.NewSupplierService(pool, repository, auditRepo, wsSvc)
	supSvc.WithClock(func() time.Time { return now })
	itemSvc := invapp.NewItemService(pool, repository, auditRepo, wsSvc)
	itemSvc.WithClock(func() time.Time { return now })
	movSvc := invapp.NewMovementService(pool, repository, auditRepo, wsSvc)
	movSvc.WithClock(func() time.Time { return now })

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	mux := http.NewServeMux()
	authMw := httputil.Auth(authSvc, logger)
	invhttp.NewLocationHandler(locSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewSupplierHandler(supSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewItemHandler(itemSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewMovementHandler(movSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	server := httputil.Chain(mux, httputil.RequestID, httputil.StructuredLogger(logger), httputil.RecoverPanic(logger))

	signJWT := func(sub, email, name string) string {
		hdr, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": oidcKid})
		claims, _ := json.Marshal(map[string]any{
			"iss": issuerURL, "aud": oidcAud, "sub": sub, "email": email,
			"email_verified": true, "name": name,
			"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		})
		signingInput := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(claims)
		h := sha256.Sum256([]byte(signingInput))
		sig, err := rsa.SignPKCS1v15(rand.Reader, rsaPriv, crypto.SHA256, h[:])
		if err != nil {
			t.Fatalf("sign jwt: %v", err)
		}
		return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	return &invTestHarness{
		pool:    pool,
		ctx:     ctx,
		server:  server,
		signJWT: signJWT,
		now:     now,
	}
}

func TestMovementsHTTPEndpointsFEFOAndRBAC(t *testing.T) {
	h := newEphemeralInventoryHTTPTestHarness(t)

	managerID := mustV7(t)
	operatorID := mustV7(t)
	readerID := mustV7(t)
	ws1 := mustV7(t)
	ws2 := mustV7(t)

	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO magatzem.users (id, email, full_name, status)
		VALUES ($1, 'mov-http-mgr@magatzem.test', 'Mov Manager', 'active'),
		       ($2, 'mov-http-op@magatzem.test', 'Mov Operator', 'active'),
		       ($3, 'mov-http-rdr@magatzem.test', 'Mov Reader', 'active')
	`, managerID, operatorID, readerID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'WS HTTP Mov 1', 'UTC', 'USD'), ($2, 'WS HTTP Mov 2', 'UTC', 'USD')
	`, ws1, ws2); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'member', 'granted', 'none', 'granted', 'none'),
			($4, $2, $5, 'member', 'granted', 'granted', 'none', 'none'),
			($6, $2, $7, 'member', 'granted', 'none', 'none', 'none')
	`, mustV7(t), ws1, managerID, mustV7(t), operatorID, mustV7(t), readerID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	mgrTok := h.signJWT("sub-mov-mgr", "mov-http-mgr@magatzem.test", "Mov Manager")
	opTok := h.signJWT("sub-mov-op", "mov-http-op@magatzem.test", "Mov Operator")
	rdrTok := h.signJWT("sub-mov-rdr", "mov-http-rdr@magatzem.test", "Mov Reader")

	parts := bytes.Split([]byte(mgrTok), []byte("."))
	claimsJSON, _ := base64.RawURLEncoding.DecodeString(string(parts[1]))
	var claims struct {
		Iss string `json:"iss"`
	}
	_ = json.Unmarshal(claimsJSON, &claims)
	for _, u := range []struct {
		id  uuid.UUID
		sub string
	}{
		{managerID, "sub-mov-mgr"},
		{operatorID, "sub-mov-op"},
		{readerID, "sub-mov-rdr"},
	} {
		if _, err := h.pool.Exec(h.ctx, `
			UPDATE magatzem.users SET auth_issuer = $1, external_subject = $2 WHERE id = $3
		`, claims.Iss, u.sub, u.id); err != nil {
			t.Fatalf("bind oidc %s: %v", u.sub, err)
		}
	}

	_, useIntTok := seedIntegrationToken(t, h, ws1, managerID, "mov-use-int", []string{"inventory:use"})
	_, manageIntTok := seedIntegrationToken(t, h, ws1, managerID, "mov-manage-int", []string{"inventory:manage"})

	// Create location + expirable item via HTTP.
	rec := doJSONReq(t, h.server, http.MethodPost, "/v1/locations", mgrTok, ws1.String(),
		`{"name":"Estante M","code":"EST-M","locationType":"rack"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create loc: got %d %s", rec.Code, rec.Body.String())
	}
	var loc domain.Location
	_ = json.Unmarshal(rec.Body.Bytes(), &loc)

	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/items", mgrTok, ws1.String(),
		`{"name":"Vacuna X","itemKind":"expirable_consumable","category":"Farma","baseUnit":"bottle"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create item: got %d %s", rec.Code, rec.Body.String())
	}
	var item domain.ItemWithUOMs
	_ = json.Unmarshal(rec.Body.Bytes(), &item)

	// Reader cannot POST /v1/movements (403); manager without inventory_use cannot purchase_in (403).
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/movements", rdrTok, ws1.String(),
		`{"itemId":"`+item.ID.String()+`","locationId":"`+loc.ID.String()+`","movementKind":"purchase_in","qtyDelta":2,"batchCode":"B1","expiresAt":"2027-05-01"}`)
	if rec.Code != http.StatusForbidden || decodeAPIErrorCode(t, rec) != httputil.CodeForbiddenPermission {
		t.Fatalf("reader post movement: got (%d, %s)", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/movements", manageIntTok, ws1.String(),
		`{"itemId":"`+item.ID.String()+`","locationId":"`+loc.ID.String()+`","movementKind":"purchase_in","qtyDelta":2,"batchCode":"B1","expiresAt":"2027-05-01"}`)
	if rec.Code != http.StatusForbidden || decodeAPIErrorCode(t, rec) != httputil.CodeForbiddenPermission {
		t.Fatalf("manage-only int token purchase_in: got (%d, %s)", rec.Code, rec.Body.String())
	}

	// Receive 2 batches via use integration token and operator.
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/movements", useIntTok, ws1.String(),
		`{"itemId":"`+item.ID.String()+`","locationId":"`+loc.ID.String()+`","movementKind":"purchase_in","qtyDelta":2,"batchCode":"L-1","expiresAt":"2027-01-10"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("purchase_in L-1: got %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/movements", opTok, ws1.String(),
		`{"itemId":"`+item.ID.String()+`","locationId":"`+loc.ID.String()+`","movementKind":"purchase_in","qtyDelta":4,"batchCode":"L-2","expiresAt":"2027-06-10"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("purchase_in L-2: got %d %s", rec.Code, rec.Body.String())
	}

	// Insufficient stock returns 409 INSUFFICIENT_STOCK with structured details.
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/movements", opTok, ws1.String(),
		`{"itemId":"`+item.ID.String()+`","locationId":"`+loc.ID.String()+`","movementKind":"usage_out","qtyDelta":-10}`)
	if rec.Code != http.StatusConflict || decodeAPIErrorCode(t, rec) != httputil.CodeInsufficientStock {
		t.Fatalf("insufficient stock: got (%d, %s)", rec.Code, rec.Body.String())
	}
	var errEnv httputil.ErrorEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &errEnv)
	if errEnv.Error.Details["itemId"] != item.ID.String() || errEnv.Error.Details["locationId"] != loc.ID.String() {
		t.Fatalf("expected itemId and locationId in INSUFFICIENT_STOCK details: %+v", errEnv.Error.Details)
	}

	// Automatic FEFO multi-batch split with Idempotency-Key header.
	opID := mustV7(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/movements", bytes.NewBufferString(
		`{"itemId":"`+item.ID.String()+`","locationId":"`+loc.ID.String()+`","movementKind":"usage_out","captureMethod":"barcode","qtyDelta":-3}`,
	))
	req.Header.Set("Authorization", "Bearer "+opTok)
	req.Header.Set("X-Workspace-Id", ws1.String())
	req.Header.Set("Idempotency-Key", opID.String())
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("FEFO multi-batch usage_out: got %d %s", rec.Code, rec.Body.String())
	}
	var movRes domain.RecordMovementResult
	if err := json.Unmarshal(rec.Body.Bytes(), &movRes); err != nil {
		t.Fatalf("unmarshal movRes: %v", err)
	}
	if len(movRes.Movements) != 2 || movRes.StockBalances[0].QtyOnHand != 3 {
		t.Fatalf("unexpected FEFO HTTP result: %+v", movRes)
	}

	// Retrying the exact same FEFO multi-batch request with Idempotency-Key returns 200 OK + Idempotent-Replayed: true
	// and does NOT deduct a second time from batch L-2.
	retryReq := httptest.NewRequest(http.MethodPost, "/v1/movements", bytes.NewBufferString(
		`{"itemId":"`+item.ID.String()+`","locationId":"`+loc.ID.String()+`","movementKind":"usage_out","captureMethod":"barcode","qtyDelta":-3}`,
	))
	retryReq.Header.Set("Authorization", "Bearer "+opTok)
	retryReq.Header.Set("X-Workspace-Id", ws1.String())
	retryReq.Header.Set("Idempotency-Key", opID.String())
	retryReq.Header.Set("Content-Type", "application/json")
	retryRec := httptest.NewRecorder()
	h.server.ServeHTTP(retryRec, retryReq)
	if retryRec.Code != http.StatusOK || retryRec.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("idempotent FEFO replay: got (%d, hdr=%q, %s)", retryRec.Code, retryRec.Header().Get("Idempotent-Replayed"), retryRec.Body.String())
	}
	var replayRes domain.RecordMovementResult
	if err := json.Unmarshal(retryRec.Body.Bytes(), &replayRes); err != nil {
		t.Fatalf("unmarshal replayRes: %v", err)
	}
	if len(replayRes.Movements) != 2 || replayRes.Movements[0].ID != movRes.Movements[0].ID || replayRes.StockBalances[0].QtyOnHand != 3 {
		t.Fatalf("unexpected replay result: %+v", replayRes)
	}

	// Reusing the same Idempotency-Key with a different payload returns 422 VALIDATION_ERROR.
	mismatchReq := httptest.NewRequest(http.MethodPost, "/v1/movements", bytes.NewBufferString(
		`{"itemId":"`+item.ID.String()+`","locationId":"`+loc.ID.String()+`","movementKind":"usage_out","captureMethod":"barcode","qtyDelta":-1}`,
	))
	mismatchReq.Header.Set("Authorization", "Bearer "+opTok)
	mismatchReq.Header.Set("X-Workspace-Id", ws1.String())
	mismatchReq.Header.Set("Idempotency-Key", opID.String())
	mismatchReq.Header.Set("Content-Type", "application/json")
	mismatchRec := httptest.NewRecorder()
	h.server.ServeHTTP(mismatchRec, mismatchReq)
	if mismatchRec.Code != http.StatusUnprocessableEntity || decodeAPIErrorCode(t, mismatchRec) != httputil.CodeValidationError {
		t.Fatalf("idempotency key payload mismatch: got (%d, %s)", mismatchRec.Code, mismatchRec.Body.String())
	}

	// Manage-only token can record waste_damaged.
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/movements", manageIntTok, ws1.String(),
		`{"itemId":"`+item.ID.String()+`","locationId":"`+loc.ID.String()+`","movementKind":"waste_damaged","qtyDelta":-1,"reason":"Frasco roto"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("manage int token waste_damaged: got %d %s", rec.Code, rec.Body.String())
	}

	// GET /v1/items/{itemId}/movements & GET /v1/items/{itemId}/batches.
	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/items/"+item.ID.String()+"/movements?page=1&limit=10", rdrTok, ws1.String(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get item movements: got %d %s", rec.Code, rec.Body.String())
	}
	var movList struct {
		Items []domain.Movement `json:"items"`
		Total int               `json:"total"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &movList)
	if movList.Total != 5 || len(movList.Items) != 5 {
		t.Fatalf("unexpected item movements list: total=%d len=%d", movList.Total, len(movList.Items))
	}

	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/items/"+item.ID.String()+"/batches", rdrTok, ws1.String(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get item batches: got %d %s", rec.Code, rec.Body.String())
	}
	var batchList struct {
		Items []domain.Batch `json:"items"`
		Total int            `json:"total"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &batchList)
	if batchList.Total != 2 || batchList.Items[0].Status != domain.BatchStatusDepleted || batchList.Items[1].QtyRemaining != 2 {
		t.Fatalf("unexpected item batches list: %+v", batchList)
	}

	// Quarantine & release HTTP endpoints (inventory_manage required).
	b2 := batchList.Items[1]
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/batches/"+b2.ID.String()+"/quarantine", opTok, ws1.String(),
		`{"expectedVersion":1,"quarantineReason":"Inspeccion"}`)
	if rec.Code != http.StatusForbidden || decodeAPIErrorCode(t, rec) != httputil.CodeForbiddenPermission {
		t.Fatalf("operator quarantine batch: got (%d, %s)", rec.Code, rec.Body.String())
	}

	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/batches/"+b2.ID.String()+"/quarantine", mgrTok, ws1.String(),
		`{"expectedVersion":`+jsonNumber(b2.Version)+`,"quarantineReason":"Empaque danado"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("quarantine batch: got %d %s", rec.Code, rec.Body.String())
	}
	var qBatch domain.Batch
	_ = json.Unmarshal(rec.Body.Bytes(), &qBatch)
	if qBatch.Status != domain.BatchStatusQuarantined || qBatch.Version != b2.Version+1 {
		t.Fatalf("unexpected quarantined batch response: %+v", qBatch)
	}

	// Outflow on quarantined batch -> 409 QUARANTINED_BATCH_BLOCKED.
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/movements", opTok, ws1.String(),
		`{"itemId":"`+item.ID.String()+`","locationId":"`+loc.ID.String()+`","movementKind":"usage_out","qtyDelta":-1,"batchId":"`+b2.ID.String()+`"}`)
	if rec.Code != http.StatusConflict || decodeAPIErrorCode(t, rec) != httputil.CodeQuarantinedBatchBlocked {
		t.Fatalf("usage on quarantined batch: got (%d, %s)", rec.Code, rec.Body.String())
	}

	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/batches/"+b2.ID.String()+"/release", mgrTok, ws1.String(),
		`{"expectedVersion":`+jsonNumber(qBatch.Version)+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("release batch: got %d %s", rec.Code, rec.Body.String())
	}
	var relBatch domain.Batch
	_ = json.Unmarshal(rec.Body.Bytes(), &relBatch)
	if relBatch.Status != domain.BatchStatusActive || relBatch.Version != qBatch.Version+1 {
		t.Fatalf("unexpected released batch response: %+v", relBatch)
	}
}

func jsonNumber(v int) string {
	b, _ := json.Marshal(v)
	return string(b)
}
