package invhttp_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
)

func TestSuppliersHTTPEndpointsAndRBAC(t *testing.T) {
	h := newInventoryHTTPTestHarness(t)

	managerID := mustV7(t)
	readerID := mustV7(t)
	ws1 := mustV7(t)
	ws2 := mustV7(t)
	cleanupHTTPTestRows(t, h.pool, []uuid.UUID{ws1, ws2}, []uuid.UUID{managerID, readerID})

	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO magatzem.users (id, email, full_name, status)
		VALUES ($1, 'sup-mgr@magatzem.test', 'Sup Manager', 'active'),
		       ($2, 'sup-rdr@magatzem.test', 'Sup Reader', 'active')
	`, managerID, readerID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'WS HTTP Sup 1', 'UTC', 'USD'), ($2, 'WS HTTP Sup 2', 'UTC', 'USD')
	`, ws1, ws2); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'member', 'granted', 'granted', 'granted', 'none'),
			($4, $2, $5, 'member', 'granted', 'none', 'none', 'none')
	`, mustV7(t), ws1, managerID, mustV7(t), readerID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	mgrTok := h.signJWT("sub-sup-mgr", "sup-mgr@magatzem.test", "Sup Manager")
	rdrTok := h.signJWT("sub-sup-rdr", "sup-rdr@magatzem.test", "Sup Reader")

	parts := bytes.Split([]byte(mgrTok), []byte("."))
	claimsJSON, _ := base64.RawURLEncoding.DecodeString(string(parts[1]))
	var claims struct {
		Iss string `json:"iss"`
	}
	_ = json.Unmarshal(claimsJSON, &claims)
	if _, err := h.pool.Exec(h.ctx, `
		UPDATE magatzem.users SET auth_issuer = $1, external_subject = 'sub-sup-mgr' WHERE id = $2
	`, claims.Iss, managerID); err != nil {
		t.Fatalf("bind manager oidc: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, `
		UPDATE magatzem.users SET auth_issuer = $1, external_subject = 'sub-sup-rdr' WHERE id = $2
	`, claims.Iss, readerID); err != nil {
		t.Fatalf("bind reader oidc: %v", err)
	}

	_, readIntTok := seedIntegrationToken(t, h, ws1, managerID, "sup-reader-int", []string{"inventory:read"})
	manageIntID, manageIntTok := seedIntegrationToken(t, h, ws1, managerID, "sup-manager-int", []string{"inventory:manage"})

	// 1. Reader and read-only integration token cannot POST /v1/suppliers (403); cross-workspace also 403.
	rec := doJSONReq(t, h.server, http.MethodPost, "/v1/suppliers", rdrTok, ws1.String(), `{"name":"Acme"}`)
	if rec.Code != http.StatusForbidden || decodeAPIErrorCode(t, rec) != httputil.CodeForbiddenPermission {
		t.Fatalf("reader create supplier: got (%d, %s)", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/suppliers", readIntTok, ws1.String(), `{"name":"Acme"}`)
	if rec.Code != http.StatusForbidden || decodeAPIErrorCode(t, rec) != httputil.CodeForbiddenPermission {
		t.Fatalf("read integration token create supplier: got (%d, %s)", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/suppliers", mgrTok, ws2.String(), "")
	if rec.Code != http.StatusForbidden || decodeAPIErrorCode(t, rec) != httputil.CodeForbiddenPermission {
		t.Fatalf("cross-workspace list suppliers: got (%d, %s)", rec.Code, rec.Body.String())
	}

	// 2. Manager (and inventory:manage integration token) creates supplier and rejects negative avgLeadTimeDays & duplicate name.
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/suppliers", mgrTok, ws1.String(),
		`{"name":"Bad Lead","avgLeadTimeDays":-1}`)
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("negative lead time: got (%d, %s)", rec.Code, rec.Body.String())
	}

	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/suppliers", manageIntTok, ws1.String(),
		`{"name":"Proveedora Sur","phoneCode":"+34","phone":"910000111","email":"sur@example.com","avgLeadTimeDays":3}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create supplier via integration token: got %d %s", rec.Code, rec.Body.String())
	}
	var sup domain.Supplier
	if err := json.Unmarshal(rec.Body.Bytes(), &sup); err != nil {
		t.Fatalf("unmarshal supplier: %v", err)
	}

	var intAuditCount int
	if err := h.pool.QueryRow(h.ctx, `
		SELECT COUNT(*) FROM magatzem.audit_events
		WHERE workspace_id = $1 AND entity_id = $2 AND integration_token_id = $3 AND actor_user_id IS NULL
	`, ws1, sup.ID, manageIntID).Scan(&intAuditCount); err != nil {
		t.Fatalf("query integration audit: %v", err)
	}
	if intAuditCount != 1 {
		t.Fatalf("expected 1 supplier integration token audit row, got %d", intAuditCount)
	}

	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/suppliers", mgrTok, ws1.String(),
		`{"name":" proveedora SUR "}`)
	if rec.Code != http.StatusUnprocessableEntity || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("duplicate supplier name: got (%d, %s)", rec.Code, rec.Body.String())
	}

	// 3. Reader and read-only integration token can list suppliers with pagination and search.
	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/suppliers?q=Sur&page=1&limit=10", readIntTok, ws1.String(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list suppliers via integration token: got %d %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Items []domain.Supplier `json:"items"`
		Total int               `json:"total"`
		Page  int               `json:"page"`
		Limit int               `json:"limit"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal supplier list: %v", err)
	}
	if listResp.Total != 1 || len(listResp.Items) != 1 || listResp.Items[0].ID != sup.ID {
		t.Fatalf("unexpected supplier list: %+v", listResp)
	}

	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/suppliers?limit=201", rdrTok, ws1.String(), "")
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("limit=201: got (%d, %s)", rec.Code, rec.Body.String())
	}

	// 4. Empty PATCH, null name/status, invalid email, nullable clearing, and expectedVersion -> 409.
	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/suppliers/"+sup.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1}`)
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("empty supplier patch: got (%d, %s)", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/suppliers/"+sup.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1,"name":null}`)
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("null name patch: got (%d, %s)", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/suppliers/"+sup.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1,"status":null}`)
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("null status patch: got (%d, %s)", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/suppliers/"+sup.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1,"email":"@"}`)
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("invalid email patch: got (%d, %s)", rec.Code, rec.Body.String())
	}

	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/suppliers/"+sup.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1,"email":null,"avgLeadTimeDays":null,"notes":"Sin correo"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch supplier: got %d %s", rec.Code, rec.Body.String())
	}
	var patched domain.Supplier
	if err := json.Unmarshal(rec.Body.Bytes(), &patched); err != nil {
		t.Fatalf("unmarshal patched supplier: %v", err)
	}
	if patched.Version != 2 || patched.Email != nil || patched.AvgLeadTimeDays != nil || patched.Notes == nil {
		t.Fatalf("unexpected patched supplier: %+v", patched)
	}

	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/suppliers/"+sup.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1,"name":"Stale"}`)
	if rec.Code != http.StatusConflict || decodeAPIErrorCode(t, rec) != httputil.CodeVersionConflict {
		t.Fatalf("stale patch: got (%d, %s)", rec.Code, rec.Body.String())
	}
}
