package httputil

import (
	"context"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/google/uuid"
)

const requestIDHeader = "X-Request-Id"

type ctxKey string

const requestIDCtxKey ctxKey = "request_id"

// RequestIDFromContext returns the request ID bound to ctx, or empty string if absent.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(requestIDCtxKey).(string)
	return id
}

// RequestID accepts a safe caller-supplied X-Request-Id or generates a UUIDv7-backed ID.
// Source: https://pkg.go.dev/github.com/google/uuid#NewV7
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := r.Header.Get(requestIDHeader)
		if !isSafeRequestID(reqID) {
			id, err := uuid.NewV7()
			if err != nil {
				id = uuid.New()
			}
			reqID = "req_" + id.String()
		}
		w.Header().Set(requestIDHeader, reqID)
		ctx := context.WithValue(r.Context(), requestIDCtxKey, reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func isSafeRequestID(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
	wrote  bool
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController (Flush, deadlines).
// Source: https://pkg.go.dev/net/http#ResponseController
func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

func (sr *statusRecorder) headersWritten() bool {
	return sr.wrote
}

func ensureRecorder(w http.ResponseWriter) *statusRecorder {
	if sr, ok := w.(*statusRecorder); ok {
		return sr
	}
	return &statusRecorder{
		ResponseWriter: w,
		status:         http.StatusOK,
	}
}

func (sr *statusRecorder) WriteHeader(code int) {
	if sr.wrote {
		return
	}
	sr.status = code
	sr.wrote = true
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(p []byte) (int, error) {
	if !sr.wrote {
		sr.WriteHeader(http.StatusOK)
	}
	n, err := sr.ResponseWriter.Write(p)
	sr.bytes += n
	return n, err
}

// StructuredLogger emits request completion logs without touching headers or bodies.
func StructuredLogger(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := ensureRecorder(w)

			next.ServeHTTP(rec, r)

			if logger != nil {
				logger.Info("http request",
					slog.String("method", r.Method),
					slog.String("path", r.URL.Path),
					slog.Int("status", rec.status),
					slog.Int("bytes", rec.bytes),
					slog.Int64("duration_ms", time.Since(start).Milliseconds()),
					slog.String("request_id", RequestIDFromContext(r.Context())),
				)
			}
		})
	}
}

// RecoverPanic catches handler panics, logs the stack trace without headers, and returns 500 INTERNAL_ERROR.
func RecoverPanic(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sr := ensureRecorder(w)
			defer func() {
				if rec := recover(); rec != nil {
					if rec == http.ErrAbortHandler {
						// Preserve net/http abort semantics without logging or writing a response.
						// Source: https://pkg.go.dev/net/http#ErrAbortHandler
						panic(http.ErrAbortHandler)
					}
					if logger != nil {
						logger.Error("http handler panic",
							slog.Any("panic", rec),
							slog.String("method", r.Method),
							slog.String("path", r.URL.Path),
							slog.String("request_id", RequestIDFromContext(r.Context())),
							slog.String("stack", string(debug.Stack())),
						)
					}
					if !sr.headersWritten() {
						WriteError(sr, r, http.StatusInternalServerError, CodeInternalError, "Internal server error.", nil)
					}
				}
			}()
			next.ServeHTTP(sr, r)
		})
	}
}

// Chain applies middlewares around h in order (mws[0] is outermost).
func Chain(h http.Handler, mws ...func(http.Handler) http.Handler) http.Handler {
	wrapped := h
	for i := len(mws) - 1; i >= 0; i-- {
		wrapped = mws[i](wrapped)
	}
	return wrapped
}
