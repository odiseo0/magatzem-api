package httputil_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
)

type samplePayload struct {
	Name string `json:"name"`
	Qty  int    `json:"qty"`
}

func TestDecodeJSONStrictValidation(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		maxSize int64
		wantOK  bool
		wantMsg string
	}{
		{name: "valid object", body: `{"name":"Widget","qty":3}`, wantOK: true},
		{name: "unknown field", body: `{"name":"Widget","extra":1}`, wantOK: false},
		{name: "trailing tokens", body: `{"name":"Widget"}{"qty":2}`, wantOK: false},
		{name: "empty body", body: "", wantOK: false},
		{name: "null body", body: "null", wantOK: false, wantMsg: "JSON object"},
		{name: "oversized body", body: `{"name":"` + strings.Repeat("a", 64) + `"}`, maxSize: 32, wantOK: false, wantMsg: "maximum allowed size"},
		{name: "oversized trailing padding", body: `{"name":"a"}` + strings.Repeat(" ", 40), maxSize: 32, wantOK: false, wantMsg: "maximum allowed size"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/test", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			var dst samplePayload

			err := httputil.DecodeJSON(rec, req, &dst, tc.maxSize)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if dst.Name != "Widget" || dst.Qty != 3 {
					t.Fatalf("unexpected decoded payload: %+v", dst)
				}
				return
			}

			var apiErr *httputil.APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("expected *APIError, got %T (%v)", err, err)
			}
			if apiErr.Status != http.StatusBadRequest || apiErr.Code != httputil.CodeValidationError {
				t.Fatalf("got (%d, %s), want (400, VALIDATION_ERROR)", apiErr.Status, apiErr.Code)
			}
			if tc.wantMsg != "" && !strings.Contains(apiErr.Message, tc.wantMsg) {
				t.Fatalf("message = %q, want substring %q", apiErr.Message, tc.wantMsg)
			}
		})
	}
}

func TestRequestIDAndErrorEnvelope(t *testing.T) {
	h := httputil.RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeInsufficientStock, "Not enough stock.", map[string]any{
			"availableQty":   1,
			"requestedDelta": -3,
		})
	}))

	// Generated UUIDv7-prefixed requestId when header is missing or unsafe.
	req := httptest.NewRequest(http.MethodPost, "/v1/movements", nil)
	req.Header.Set("X-Request-Id", "bad\nheader")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	headerReqID := rec.Header().Get("X-Request-Id")
	if !strings.HasPrefix(headerReqID, "req_") {
		t.Fatalf("X-Request-Id = %q, want req_ prefix", headerReqID)
	}

	var env httputil.ErrorEnvelope
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if env.Error.Code != httputil.CodeInsufficientStock || env.Error.RequestID != headerReqID {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	// Valid caller-supplied X-Request-Id is preserved.
	req2 := httptest.NewRequest(http.MethodPost, "/v1/movements", nil)
	req2.Header.Set("X-Request-Id", "client-req-01")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Header().Get("X-Request-Id") != "client-req-01" {
		t.Fatalf("X-Request-Id = %q, want client-req-01", rec2.Header().Get("X-Request-Id"))
	}
}

func TestStructuredLoggerOmitsAuthHeaderAndRecoverPanic(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	h := httputil.Chain(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/panic" {
				panic("boom")
			}
			httputil.WriteJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		}),
		httputil.RequestID,
		httputil.StructuredLogger(logger),
		httputil.RecoverPanic(logger),
	)

	req := httptest.NewRequest(http.MethodGet, "/ok", nil)
	req.Header.Set("Authorization", "Bearer super-secret-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	panicReq := httptest.NewRequest(http.MethodGet, "/panic", nil)
	panicReq.Header.Set("Authorization", "Bearer another-secret-token")
	panicRec := httptest.NewRecorder()
	h.ServeHTTP(panicRec, panicReq)

	if panicRec.Code != http.StatusInternalServerError {
		t.Fatalf("panic status = %d, want 500", panicRec.Code)
	}
	var env httputil.ErrorEnvelope
	if err := json.NewDecoder(panicRec.Body).Decode(&env); err != nil {
		t.Fatalf("decode panic envelope: %v", err)
	}
	if env.Error.Code != httputil.CodeInternalError || env.Error.RequestID == "" {
		t.Fatalf("unexpected panic envelope: %+v", env)
	}

	logged := logBuf.String()
	if strings.Contains(logged, "super-secret-token") || strings.Contains(logged, "another-secret-token") {
		t.Fatalf("bearer token leaked in logs: %s", logged)
	}
	if !strings.Contains(logged, `"request_id"`) {
		t.Fatalf("expected request_id in structured logs: %s", logged)
	}
}

func TestWriteJSONMarshalFailureReturns500(t *testing.T) {
	rec := httptest.NewRecorder()
	httputil.WriteJSON(rec, http.StatusOK, map[string]any{"bad": math.NaN()})

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	var env httputil.ErrorEnvelope
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatalf("decode fallback error envelope: %v", err)
	}
	if env.Error.Code != httputil.CodeInternalError {
		t.Fatalf("code = %q, want INTERNAL_ERROR", env.Error.Code)
	}
}

func TestRecoverPanicEdgeCasesAndResponseControllerUnwrap(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	h := httputil.Chain(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/abort":
				panic(http.ErrAbortHandler)
			case "/partial-panic":
				_, _ = w.Write([]byte(`{"partial":true}`))
				panic("late panic")
			case "/flush":
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Fatalf("ResponseController.Flush failed: %v", err)
				}
				_, _ = w.Write([]byte("flushed"))
			}
		}),
		httputil.RequestID,
		httputil.StructuredLogger(logger),
		httputil.RecoverPanic(logger),
	)

	// 1. ErrAbortHandler must re-panic without logging or writing 500.
	var rePanicked any
	func() {
		defer func() {
			rePanicked = recover()
		}()
		abortReq := httptest.NewRequest(http.MethodGet, "/abort", nil)
		abortRec := httptest.NewRecorder()
		h.ServeHTTP(abortRec, abortReq)
	}()
	if rePanicked != http.ErrAbortHandler {
		t.Fatalf("expected http.ErrAbortHandler re-panic, got %v", rePanicked)
	}
	if strings.Contains(logBuf.String(), "http handler panic") {
		t.Fatalf("ErrAbortHandler should not be logged as panic: %s", logBuf.String())
	}

	// 2. Panic after headers/body started must NOT append INTERNAL_ERROR JSON.
	partialReq := httptest.NewRequest(http.MethodGet, "/partial-panic", nil)
	partialRec := httptest.NewRecorder()
	h.ServeHTTP(partialRec, partialReq)
	if partialRec.Code != http.StatusOK {
		t.Fatalf("partial status = %d, want 200", partialRec.Code)
	}
	if partialRec.Body.String() != `{"partial":true}` {
		t.Fatalf("partial body corrupted: %q", partialRec.Body.String())
	}

	// 3. StructuredLogger Unwrap supports ResponseController.Flush (e.g. for SSE).
	flushReq := httptest.NewRequest(http.MethodGet, "/flush", nil)
	flushRec := httptest.NewRecorder()
	h.ServeHTTP(flushRec, flushReq)
	if !flushRec.Flushed || flushRec.Body.String() != "flushed" {
		t.Fatalf("expected flushed=true and body=flushed, got flushed=%v body=%q", flushRec.Flushed, flushRec.Body.String())
	}
}

func TestSingleHeaderAndParseStrictQueryHardening(t *testing.T) {
	reqMissing := httptest.NewRequest(http.MethodGet, "/v1/items", nil)
	if v, present, dup := httputil.SingleHeader(reqMissing, "Idempotency-Key"); v != "" || present || dup {
		t.Fatalf("missing SingleHeader = (%q, %v, %v), want empty/false/false", v, present, dup)
	}
	reqOne := httptest.NewRequest(http.MethodGet, "/v1/items", nil)
	reqOne.Header.Add("Idempotency-Key", "abc")
	if v, present, dup := httputil.SingleHeader(reqOne, "Idempotency-Key"); v != "abc" || !present || dup {
		t.Fatalf("single SingleHeader = (%q, %v, %v), want abc/true/false", v, present, dup)
	}
	reqDup := httptest.NewRequest(http.MethodGet, "/v1/items", nil)
	reqDup.Header.Add("Idempotency-Key", "abc")
	reqDup.Header.Add("Idempotency-Key", "def")
	if _, present, dup := httputil.SingleHeader(reqDup, "Idempotency-Key"); !present || !dup {
		t.Fatalf("duplicate SingleHeader = (present=%v, dup=%v), want true/true", present, dup)
	}

	// ParseStrictQuery rejects duplicate allowed key with 400 VALIDATION_ERROR.
	dupReq := httptest.NewRequest(http.MethodGet, "/v1/items?page=1&page=2", nil)
	dupRec := httptest.NewRecorder()
	if _, ok := httputil.ParseStrictQuery(dupRec, dupReq, "page", "limit"); ok || dupRec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate query got ok=%v status=%d, want false/400", ok, dupRec.Code)
	}
	if !strings.Contains(dupRec.Body.String(), "Duplicate query parameter: page.") {
		t.Fatalf("expected duplicate query error, got: %s", dupRec.Body.String())
	}

	// Deterministic sorted unknown-key reporting: "alpha" precedes "zeta".
	unkReq := httptest.NewRequest(http.MethodGet, "/v1/items?zeta=1&alpha=2", nil)
	unkRec := httptest.NewRecorder()
	if _, ok := httputil.ParseStrictQuery(unkRec, unkReq, "page"); ok || unkRec.Code != http.StatusBadRequest {
		t.Fatalf("unknown query got ok=%v status=%d, want false/400", ok, unkRec.Code)
	}
	if !strings.Contains(unkRec.Body.String(), "Unsupported query parameter: alpha.") {
		t.Fatalf("expected deterministic sorted unknown key error (alpha), got: %s", unkRec.Body.String())
	}
}
