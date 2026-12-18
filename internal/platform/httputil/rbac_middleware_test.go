package httputil_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

type stubAuthorizer struct {
	fn func(ctx context.Context, principal authdomain.Principal, workspaceID uuid.UUID, req wsdomain.AccessRequirement) (wsdomain.WorkspaceContext, error)
}

func (s stubAuthorizer) Authorize(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	req wsdomain.AccessRequirement,
) (wsdomain.WorkspaceContext, error) {
	return s.fn(ctx, principal, workspaceID, req)
}

func TestWorkspaceRBACMiddleware(t *testing.T) {
	userID, _ := uuid.NewV7()
	wsAllowed, _ := uuid.NewV7()
	wsOther, _ := uuid.NewV7()

	authz := stubAuthorizer{
		fn: func(_ context.Context, p authdomain.Principal, wsID uuid.UUID, req wsdomain.AccessRequirement) (wsdomain.WorkspaceContext, error) {
			if wsID != wsAllowed {
				return wsdomain.WorkspaceContext{}, wsdomain.ErrForbidden
			}
			if req.HumanPermission == wsdomain.PermInventoryManage && p.Kind == authdomain.PrincipalUser {
				return wsdomain.WorkspaceContext{}, wsdomain.ErrForbidden
			}
			return wsdomain.WorkspaceContext{
				WorkspaceID:     wsID,
				Name:            "Almacen",
				TimeZone:        "UTC",
				DefaultCurrency: "USD",
				Status:          "active",
				Role:            "member",
			}, nil
		},
	}

	reqSpec := wsdomain.AccessRequirement{HumanPermission: wsdomain.PermInventoryRead}
	baseHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotID, ok := httputil.WorkspaceIDFromContext(r.Context())
		if !ok || gotID != wsAllowed {
			t.Fatalf("WorkspaceIDFromContext = (%s, %v)", gotID, ok)
		}
		gotCtx, ok := httputil.WorkspaceContextFromContext(r.Context())
		if !ok || gotCtx.WorkspaceID != wsAllowed {
			t.Fatalf("WorkspaceContextFromContext = (%+v, %v)", gotCtx, ok)
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"workspaceId": gotID.String()})
	})

	// 1. Nil authorizer returns 500.
	nilH := httputil.Chain(baseHandler, httputil.RequestID, httputil.WorkspaceRBAC(nil, reqSpec, nil))
	nilRec := httptest.NewRecorder()
	nilH.ServeHTTP(nilRec, httptest.NewRequest(http.MethodGet, "/v1/items", nil))
	if nilRec.Code != http.StatusInternalServerError {
		t.Fatalf("nil authorizer status = %d, want 500", nilRec.Code)
	}

	// 2. Missing principal returns 401.
	noPrincipalH := httputil.Chain(baseHandler, httputil.RequestID, httputil.WorkspaceRBAC(authz, reqSpec, nil))
	noPrincipalRec := httptest.NewRecorder()
	noPrincipalH.ServeHTTP(noPrincipalRec, httptest.NewRequest(http.MethodGet, "/v1/items", nil))
	if noPrincipalRec.Code != http.StatusUnauthorized {
		t.Fatalf("missing principal status = %d, want 401", noPrincipalRec.Code)
	}

	injectUser := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: userID}
			next.ServeHTTP(w, r.WithContext(httputil.WithPrincipal(r.Context(), p)))
		})
	}

	cases := []struct {
		name       string
		wsHeader   string
		req        wsdomain.AccessRequirement
		authz      httputil.WorkspaceAuthorizer
		wantStatus int
		wantCode   string
	}{
		{name: "missing workspace header", wsHeader: "", req: reqSpec, authz: authz, wantStatus: http.StatusBadRequest, wantCode: httputil.CodeValidationError},
		{name: "non-uuidv7 header", wsHeader: uuid.New().String(), req: reqSpec, authz: authz, wantStatus: http.StatusBadRequest, wantCode: httputil.CodeValidationError},
		{name: "cross-workspace forbidden", wsHeader: wsOther.String(), req: reqSpec, authz: authz, wantStatus: http.StatusForbidden, wantCode: httputil.CodeForbiddenPermission},
		{name: "missing permission forbidden", wsHeader: wsAllowed.String(), req: wsdomain.AccessRequirement{HumanPermission: wsdomain.PermInventoryManage}, authz: authz, wantStatus: http.StatusForbidden, wantCode: httputil.CodeForbiddenPermission},
		{
			name:     "internal error from authorizer",
			wsHeader: wsAllowed.String(),
			req:      reqSpec,
			authz: stubAuthorizer{fn: func(context.Context, authdomain.Principal, uuid.UUID, wsdomain.AccessRequirement) (wsdomain.WorkspaceContext, error) {
				return wsdomain.WorkspaceContext{}, errors.New("db error")
			}},
			wantStatus: http.StatusInternalServerError,
			wantCode:   httputil.CodeInternalError,
		},
		{name: "authorized", wsHeader: wsAllowed.String(), req: reqSpec, authz: authz, wantStatus: http.StatusOK},
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := httputil.Chain(baseHandler, httputil.RequestID, injectUser, httputil.WorkspaceRBAC(tc.authz, tc.req, logger))
			req := httptest.NewRequest(http.MethodGet, "/v1/items", nil)
			if tc.wsHeader != "" {
				req.Header.Set("X-Workspace-Id", tc.wsHeader)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantCode != "" {
				var env httputil.ErrorEnvelope
				if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
					t.Fatalf("decode error envelope: %v", err)
				}
				if env.Error.Code != tc.wantCode || env.Error.RequestID == "" {
					t.Fatalf("unexpected error envelope: %+v", env)
				}
			}
		})
	}

	if logged := logBuf.String(); !strings.Contains(logged, "workspace rbac authorization failed") || !strings.Contains(logged, "db error") {
		t.Fatalf("expected internal rbac error in slog, got: %s", logged)
	}

	// Duplicate X-Workspace-Id header returns 400 VALIDATION_ERROR without hitting authorizer.
	dupH := httputil.Chain(baseHandler, httputil.RequestID, injectUser, httputil.WorkspaceRBAC(authz, reqSpec, logger))
	dupReq := httptest.NewRequest(http.MethodGet, "/v1/items", nil)
	dupReq.Header.Add("X-Workspace-Id", wsAllowed.String())
	dupReq.Header.Add("X-Workspace-Id", wsOther.String())
	dupRec := httptest.NewRecorder()
	dupH.ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate X-Workspace-Id status = %d, want 400 (body=%s)", dupRec.Code, dupRec.Body.String())
	}
}
