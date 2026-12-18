package httputil

import (
	"fmt"
	"net/http"
)

// Contract error codes matching docs/api-v1.md §1.1.
const (
	CodeValidationError             = "VALIDATION_ERROR"
	CodeUnauthorized                = "UNAUTHORIZED"
	CodeForbiddenPermission         = "FORBIDDEN_PERMISSION"
	CodeNotFound                    = "NOT_FOUND"
	CodeVersionConflict             = "VERSION_CONFLICT"
	CodeInsufficientStock           = "INSUFFICIENT_STOCK"
	CodeExpiredBatchBlocked         = "EXPIRED_BATCH_BLOCKED"
	CodeQuarantinedBatchBlocked     = "QUARANTINED_BATCH_BLOCKED"
	CodeBatchRequiredPositiveAdjust = "BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT"
	CodeDuplicateEPC                = "DUPLICATE_EPC"
	CodeUnknownRFIDTag              = "UNKNOWN_RFID_TAG"
	CodeMediaNotConfirmed           = "MEDIA_NOT_CONFIRMED"
	CodeInternalError               = "INTERNAL_ERROR"
)

// ErrorEnvelope is the uniform JSON error response wrapper.
type ErrorEnvelope struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody carries the structured error payload inside ErrorEnvelope.
type ErrorBody struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details,omitempty"`
	RequestID string         `json:"requestId"`
}

// APIError maps domain or transport failures to an HTTP status and contract error code.
type APIError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s (%d): %s", e.Code, e.Status, e.Message)
}

// WriteError writes a uniform ErrorEnvelope response with the requestId from r's context.
func WriteError(w http.ResponseWriter, r *http.Request, status int, code, message string, details map[string]any) {
	reqID := ""
	if r != nil {
		reqID = RequestIDFromContext(r.Context())
	}
	WriteJSON(w, status, ErrorEnvelope{
		Error: ErrorBody{
			Code:      code,
			Message:   message,
			Details:   details,
			RequestID: reqID,
		},
	})
}

// WriteAPIError writes an *APIError using WriteError.
func WriteAPIError(w http.ResponseWriter, r *http.Request, err *APIError) {
	if err == nil {
		return
	}
	WriteError(w, r, err.Status, err.Code, err.Message, err.Details)
}
