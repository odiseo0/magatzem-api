package httputil

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// DefaultMaxBodyBytes caps JSON request bodies at 1 MiB.
const DefaultMaxBodyBytes int64 = 1 << 20

// DecodeJSON strictly decodes a single JSON object into dst, rejecting unknown fields,
// oversized bodies, empty/null bodies, and trailing tokens with 400 VALIDATION_ERROR.
// Source: https://pkg.go.dev/net/http#MaxBytesReader
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBodyBytes
	}
	if r == nil || r.Body == nil {
		return &APIError{
			Status:  http.StatusBadRequest,
			Code:    CodeValidationError,
			Message: "Request body is required.",
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return classifyJSONDecodeError(err)
	}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return &APIError{
			Status:  http.StatusBadRequest,
			Code:    CodeValidationError,
			Message: "Request body must not be empty or truncated.",
		}
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return &APIError{
			Status:  http.StatusBadRequest,
			Code:    CodeValidationError,
			Message: "Request body must be a JSON object.",
		}
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		return classifyJSONDecodeError(err)
	}

	// Ensure no trailing non-whitespace tokens follow the first JSON value.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return &APIError{
			Status:  http.StatusBadRequest,
			Code:    CodeValidationError,
			Message: "Request body must contain a single JSON value.",
		}
	}

	return nil
}

func classifyJSONDecodeError(err error) *APIError {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		return &APIError{
			Status:  http.StatusBadRequest,
			Code:    CodeValidationError,
			Message: "Request body exceeds maximum allowed size.",
		}
	}

	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return &APIError{
			Status:  http.StatusBadRequest,
			Code:    CodeValidationError,
			Message: "Malformed JSON payload.",
		}
	}

	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return &APIError{
			Status:  http.StatusBadRequest,
			Code:    CodeValidationError,
			Message: "Invalid field type in JSON payload.",
			Details: map[string]any{"field": typeErr.Field},
		}
	}

	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &APIError{
			Status:  http.StatusBadRequest,
			Code:    CodeValidationError,
			Message: "Request body must not be empty or truncated.",
		}
	}

	if strings.HasPrefix(err.Error(), "json: unknown field ") {
		field := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
		return &APIError{
			Status:  http.StatusBadRequest,
			Code:    CodeValidationError,
			Message: "Unknown field in JSON payload.",
			Details: map[string]any{"field": field},
		}
	}

	return &APIError{
		Status:  http.StatusBadRequest,
		Code:    CodeValidationError,
		Message: "Invalid JSON payload.",
	}
}

// WriteJSON marshals payload before writing headers so encoding failures return 500 instead of truncated 200.
func WriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if payload == nil {
		w.WriteHeader(status)
		return
	}

	data, err := json.Marshal(payload)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"INTERNAL_ERROR","message":"Failed to encode response.","requestId":""}}` + "\n"))
		return
	}

	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
}
