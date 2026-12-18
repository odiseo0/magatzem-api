package invhttp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

type jsonOptional[T any] struct {
	Set   bool
	Value *T
}

func (o *jsonOptional[T]) UnmarshalJSON(data []byte) error {
	o.Set = true
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		o.Value = nil
		return nil
	}
	var v T
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON token")
	}
	o.Value = &v
	return nil
}

func (o jsonOptional[T]) toDomain() domain.Optional[T] {
	return domain.Optional[T]{Set: o.Set, Value: o.Value}
}

func setNoStoreHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

func extractCaller(w http.ResponseWriter, r *http.Request, logger *slog.Logger) (authdomain.Principal, uuid.UUID, bool) {
	principal, ok := httputil.PrincipalFromContext(r.Context())
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		httputil.WriteError(w, r, http.StatusUnauthorized, httputil.CodeUnauthorized, "Authentication is required.", nil)
		return authdomain.Principal{}, uuid.Nil, false
	}
	wsID, ok := httputil.WorkspaceIDFromContext(r.Context())
	if !ok {
		if logger != nil {
			logger.Error("inventory handler missing workspace id in context",
				slog.String("request_id", httputil.RequestIDFromContext(r.Context())),
			)
		}
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Workspace context unavailable.", nil)
		return authdomain.Principal{}, uuid.Nil, false
	}
	return principal, wsID, true
}

func parseUUIDv7Path(raw, field string) (uuid.UUID, error) {
	id, err := uuid.Parse(strings.TrimSpace(raw))
	if err != nil || !domain.IsValidUUIDv7(id) {
		return uuid.Nil, &httputil.APIError{
			Status:  http.StatusBadRequest,
			Code:    httputil.CodeValidationError,
			Message: field + " must be a valid UUIDv7.",
			Details: map[string]any{"field": field},
		}
	}
	return id, nil
}

func resolveOperationID(w http.ResponseWriter, r *http.Request, bodyOpID *uuid.UUID) (*uuid.UUID, bool) {
	opID := bodyOpID
	rawHeader, present, duplicate := httputil.SingleHeader(r, "Idempotency-Key")
	if duplicate {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Idempotency-Key header must not be duplicated.", map[string]any{"field": "Idempotency-Key"})
		return nil, false
	}
	if !present {
		return opID, true
	}
	rawIdem := strings.TrimSpace(rawHeader)
	if rawIdem == "" {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Idempotency-Key header must be a valid UUIDv7.", map[string]any{"field": "Idempotency-Key"})
		return nil, false
	}
	hdrID, err := parseUUIDv7Path(rawIdem, "Idempotency-Key")
	if err != nil {
		writeMappedError(w, r, nil, err)
		return nil, false
	}
	if opID != nil && *opID != hdrID {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Idempotency-Key header does not match operationId in body.", map[string]any{"field": "operationId"})
		return nil, false
	}
	if opID == nil {
		opID = &hdrID
	}
	return opID, true
}

func parsePaginationQuery(q url.Values) (page int, limit int, err error) {
	page = 1
	limit = 50
	if rawPage := strings.TrimSpace(q.Get("page")); rawPage != "" {
		v, convErr := strconv.Atoi(rawPage)
		if convErr != nil || v < 1 || v > 1_000_000 {
			return 0, 0, &httputil.APIError{
				Status:  http.StatusBadRequest,
				Code:    httputil.CodeValidationError,
				Message: "page must be an integer >= 1.",
				Details: map[string]any{"field": "page"},
			}
		}
		page = v
	}
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		v, convErr := strconv.Atoi(rawLimit)
		if convErr != nil || v < 1 || v > 200 {
			return 0, 0, &httputil.APIError{
				Status:  http.StatusBadRequest,
				Code:    httputil.CodeValidationError,
				Message: "limit must be an integer between 1 and 200.",
				Details: map[string]any{"field": "limit"},
			}
		}
		limit = v
	}
	return page, limit, nil
}

func writeMappedError(w http.ResponseWriter, r *http.Request, logger *slog.Logger, err error) {
	var apiErr *httputil.APIError
	if errors.As(err, &apiErr) {
		httputil.WriteAPIError(w, r, apiErr)
		return
	}

	var ruleErr *domain.RuleError
	if errors.As(err, &ruleErr) {
		status := http.StatusBadRequest
		if ruleErr.Unprocessable {
			status = http.StatusUnprocessableEntity
		}
		var details map[string]any
		if ruleErr.Field != "" {
			details = map[string]any{"field": ruleErr.Field}
		}
		httputil.WriteError(w, r, status, httputil.CodeValidationError, ruleErr.Message, details)
		return
	}

	var stockErr *domain.InsufficientStockError
	if errors.As(err, &stockErr) {
		details := map[string]any{
			"availableQty":   stockErr.AvailableQty,
			"requestedDelta": stockErr.RequestedDelta,
		}
		if stockErr.ItemID != nil {
			details["itemId"] = stockErr.ItemID.String()
		}
		if stockErr.LocationID != nil {
			details["locationId"] = stockErr.LocationID.String()
		}
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeInsufficientStock, "Insufficient stock available.", details)
		return
	}

	switch {
	case errors.Is(err, wsdomain.ErrForbidden):
		httputil.WriteError(w, r, http.StatusForbidden, httputil.CodeForbiddenPermission, "Insufficient permissions for workspace.", nil)
	case errors.Is(err, wsdomain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), wsdomain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	case errors.Is(err, domain.ErrBatchRequiredPositiveAdjustment):
		httputil.WriteError(w, r, http.StatusUnprocessableEntity, httputil.CodeBatchRequiredPositiveAdjust, "Batch and expiration date are required for positive adjustment on expirable items.", nil)
	case errors.Is(err, domain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	case errors.Is(err, domain.ErrNotFound):
		httputil.WriteError(w, r, http.StatusNotFound, httputil.CodeNotFound, "Resource not found.", nil)
	case errors.Is(err, domain.ErrVersionConflict):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeVersionConflict, "Resource version conflict.", nil)
	case errors.Is(err, domain.ErrDuplicateEPC):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeDuplicateEPC, "RFID EPC is already assigned in the workspace.", nil)
	case errors.Is(err, domain.ErrInsufficientStock):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeInsufficientStock, "Insufficient stock available.", nil)
	case errors.Is(err, domain.ErrExpiredBatchBlocked):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeExpiredBatchBlocked, "Expired batch cannot be consumed.", nil)
	case errors.Is(err, domain.ErrQuarantinedBatchBlocked):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeQuarantinedBatchBlocked, "Quarantined batch cannot be consumed.", nil)
	case errors.Is(err, domain.ErrMediaNotConfirmed):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeMediaNotConfirmed, "Referenced media asset does not exist or is not confirmed.", nil)
	default:
		if logger != nil {
			logger.Error("inventory handler failed",
				slog.String("error", err.Error()),
				slog.String("request_id", httputil.RequestIDFromContext(r.Context())),
			)
		}
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Internal server error.", nil)
	}
}
