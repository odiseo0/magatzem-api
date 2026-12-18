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

func TestItemsHTTPEndpointsAndRBAC(t *testing.T) {
	h := newInventoryHTTPTestHarness(t)

	managerID := mustV7(t)
	readerID := mustV7(t)
	ws1 := mustV7(t)
	ws2 := mustV7(t)
	cleanupHTTPTestRows(t, h.pool, []uuid.UUID{ws1, ws2}, []uuid.UUID{managerID, readerID})

	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO magatzem.users (id, email, full_name, status)
		VALUES ($1, 'itm-mgr@magatzem.test', 'Item Manager', 'active'),
		       ($2, 'itm-rdr@magatzem.test', 'Item Reader', 'active')
	`, managerID, readerID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'WS HTTP Item 1', 'UTC', 'USD'), ($2, 'WS HTTP Item 2', 'UTC', 'USD')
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

	mgrTok := h.signJWT("sub-itm-mgr", "itm-mgr@magatzem.test", "Item Manager")
	rdrTok := h.signJWT("sub-itm-rdr", "itm-rdr@magatzem.test", "Item Reader")

	parts := bytes.Split([]byte(mgrTok), []byte("."))
	claimsJSON, _ := base64.RawURLEncoding.DecodeString(string(parts[1]))
	var claims struct {
		Iss string `json:"iss"`
	}
	_ = json.Unmarshal(claimsJSON, &claims)
	if _, err := h.pool.Exec(h.ctx, `
		UPDATE magatzem.users SET auth_issuer = $1, external_subject = 'sub-itm-mgr' WHERE id = $2
	`, claims.Iss, managerID); err != nil {
		t.Fatalf("bind manager oidc: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, `
		UPDATE magatzem.users SET auth_issuer = $1, external_subject = 'sub-itm-rdr' WHERE id = $2
	`, claims.Iss, readerID); err != nil {
		t.Fatalf("bind reader oidc: %v", err)
	}

	_, readIntTok := seedIntegrationToken(t, h, ws1, managerID, "itm-reader-int", []string{"inventory:read"})
	_, manageIntTok := seedIntegrationToken(t, h, ws1, managerID, "itm-manager-int", []string{"inventory:manage"})

	// 1. Reader & read-only token cannot POST /v1/items; cross-workspace returns 403.
	rec := doJSONReq(t, h.server, http.MethodPost, "/v1/items", rdrTok, ws1.String(),
		`{"name":"Tornillo","itemKind":"consumable","category":"Ferreteria","baseUnit":"unit"}`)
	if rec.Code != http.StatusForbidden || decodeAPIErrorCode(t, rec) != httputil.CodeForbiddenPermission {
		t.Fatalf("reader create item: got (%d, %s)", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/items", readIntTok, ws1.String(),
		`{"name":"Tornillo","itemKind":"consumable","category":"Ferreteria","baseUnit":"unit"}`)
	if rec.Code != http.StatusForbidden || decodeAPIErrorCode(t, rec) != httputil.CodeForbiddenPermission {
		t.Fatalf("read int create item: got (%d, %s)", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/items", mgrTok, ws2.String(), "")
	if rec.Code != http.StatusForbidden || decodeAPIErrorCode(t, rec) != httputil.CodeForbiddenPermission {
		t.Fatalf("cross-workspace list items: got (%d, %s)", rec.Code, rec.Body.String())
	}

	// 2. Unconfirmed photoMediaId -> 409 MEDIA_NOT_CONFIRMED; parLevel < minStock -> 400 VALIDATION_ERROR.
	missingMedia := mustV7(t)
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/items", mgrTok, ws1.String(),
		`{"name":"Tornillo","itemKind":"consumable","category":"Ferreteria","baseUnit":"unit","photoMediaId":"`+missingMedia.String()+`"}`)
	if rec.Code != http.StatusConflict || decodeAPIErrorCode(t, rec) != httputil.CodeMediaNotConfirmed {
		t.Fatalf("missing mediaId: got (%d, %s)", rec.Code, rec.Body.String())
	}

	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/items", mgrTok, ws1.String(),
		`{"name":"Tornillo","itemKind":"consumable","category":"Ferreteria","baseUnit":"unit","minStock":10,"parLevel":5}`)
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("parLevel < minStock: got (%d, %s)", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/items", mgrTok, ws1.String(),
		`{"name":"Tornillo","itemKind":"consumable","category":"Ferreteria","baseUnit":"unit","customAttributes":{"bad":"a\u0000b"}}`)
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("customAttributes NUL byte: got (%d, %s)", rec.Code, rec.Body.String())
	}

	// 3. Create expirable_consumable with Multi-UOM using manage integration token.
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/items", manageIntTok, ws1.String(), `{
		"sku": "FER-CINT-01",
		"barcode": "7509990001112",
		"name": "Cinta Aislante",
		"itemKind": "expirable_consumable",
		"category": "Electrico",
		"baseUnit": "roll",
		"minStock": 4,
		"parLevel": 20,
		"lastUnitCost": "1.25",
		"currency": "USD",
		"uoms": [
			{"uomCode": "PACK10", "uomLabel": "Paquete x 10", "factorToBase": 10, "barcode": "7509990001105", "usageRole": "purchase"}
		]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create item: got %d %s", rec.Code, rec.Body.String())
	}
	var created domain.ItemWithUOMs
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created item: %v", err)
	}
	if created.Version != 1 || len(created.UOMs) != 1 || created.UOMs[0].FactorToBase != 10 {
		t.Fatalf("unexpected created item response: %+v", created)
	}

	// 4. Lookup by UOM barcode and by qrToken, get detail, and list with filters.
	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/items/lookup?barcode=7509990001105", readIntTok, ws1.String(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("lookup by uom barcode: got %d %s", rec.Code, rec.Body.String())
	}
	var lookupResp domain.ItemLookupResult
	if err := json.Unmarshal(rec.Body.Bytes(), &lookupResp); err != nil {
		t.Fatalf("unmarshal lookup: %v", err)
	}
	if lookupResp.MatchedBy != domain.ItemLookupMatchUOMBarcode || lookupResp.FactorToBase != 10 || lookupResp.MatchedUOM == nil {
		t.Fatalf("unexpected lookup response: %+v", lookupResp)
	}

	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/items/lookup?qrToken="+created.QRToken, readIntTok, ws1.String(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("lookup by qrToken: got %d %s", rec.Code, rec.Body.String())
	}
	var qrLookupResp domain.ItemLookupResult
	if err := json.Unmarshal(rec.Body.Bytes(), &qrLookupResp); err != nil {
		t.Fatalf("unmarshal qr lookup: %v", err)
	}
	if qrLookupResp.MatchedBy != domain.ItemLookupMatchItemQRToken || qrLookupResp.FactorToBase != 1 {
		t.Fatalf("unexpected qr lookup response: %+v", qrLookupResp)
	}

	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/items/"+created.ID.String(), rdrTok, ws1.String(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get item detail: got %d %s", rec.Code, rec.Body.String())
	}
	var detailResp domain.ItemDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detailResp); err != nil {
		t.Fatalf("unmarshal detail: %v", err)
	}
	if detailResp.AlertStatus != domain.ItemAlertOutOfStock || len(detailResp.UOMs) != 1 {
		t.Fatalf("unexpected item detail: %+v", detailResp)
	}

	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/items?q=7509990001105&itemKind=expirable_consumable&alertStatus=out_of_stock", rdrTok, ws1.String(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list items: got %d %s", rec.Code, rec.Body.String())
	}

	// 5. PATCH rejects unknown fields inside nested uoms[], rejects null uoms, updates item & clears UOMs with [], enforces expectedVersion -> 409.
	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/items/"+created.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1,"uoms":[{"uomCode":"BOX","uomLabel":"Box","factorToBase":5,"usageRole":"purchase","bogus":true}]}`)
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("unknown field in nested uoms patch: got (%d, %s)", rec.Code, rec.Body.String())
	}
	var errEnv httputil.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &errEnv); err != nil {
		t.Fatalf("decode unknown field error envelope: %v", err)
	}
	if errEnv.Error.Details["field"] != "bogus" {
		t.Fatalf("unknown field error details.field = %#v, want %q", errEnv.Error.Details["field"], "bogus")
	}

	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/items/"+created.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1,"uoms":null}`)
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("null uoms patch: got (%d, %s)", rec.Code, rec.Body.String())
	}

	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/items/"+created.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1,"name":"Cinta Aislante Pro","uoms":[]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch item: got %d %s", rec.Code, rec.Body.String())
	}
	var patched domain.ItemWithUOMs
	if err := json.Unmarshal(rec.Body.Bytes(), &patched); err != nil {
		t.Fatalf("unmarshal patched item: %v", err)
	}
	if patched.Version != 2 || len(patched.UOMs) != 0 || patched.Name != "Cinta Aislante Pro" {
		t.Fatalf("unexpected patched item: %+v", patched)
	}

	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/items/"+created.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1,"name":"Stale"}`)
	if rec.Code != http.StatusConflict || decodeAPIErrorCode(t, rec) != httputil.CodeVersionConflict {
		t.Fatalf("stale item patch: got (%d, %s)", rec.Code, rec.Body.String())
	}
}
