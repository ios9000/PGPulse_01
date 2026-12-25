package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/ios9000/PGPulse_01/internal/auth"
	"github.com/ios9000/PGPulse_01/internal/config"
)

type ctxKey string

const (
	requestIDKey ctxKey = "request_id"
	userKey      ctxKey = "user"
)

// requestIDMiddleware generates or passes through X-Request-ID.
func requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if id == "" {
			id = generateID()
		}
		w.Header().Set("X-Request-ID", id)
		ctx := context.WithValue(r.Context(), requestIDKey, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// generateID returns a 16-character hex string from crypto/rand.
func generateID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// responseWriter wraps http.ResponseWriter to capture the written status code.
type responseWriter struct {
	http.ResponseWriter
	status int
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.status = code
	rw.ResponseWriter.WriteHeader(code)
}

// loggerMiddleware logs each request's method, path, status, and duration.
func loggerMiddleware(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ww := &responseWriter{ResponseWriter: w, status: http.StatusOK}
			// Authentication runs further in; auditMiddleware reports the
			// caller back through this holder.
			ru := &requestUser{}
			next.ServeHTTP(ww, r.WithContext(context.WithValue(r.Context(), requestUserKey, ru)))
			reqID, _ := r.Context().Value(requestIDKey).(string)
			username, role := ru.get()
			logger.Info("http request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", ww.status,
				"duration_ms", time.Since(start).Milliseconds(),
				"request_id", reqID,
				"user", username,
				"role", role,
			)
		})
	}
}

// recovererMiddleware catches panics and returns a 500 response.
func recovererMiddleware(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rv := recover(); rv != nil {
					logger.Error("panic recovered",
						"error", rv,
						"stack", string(debug.Stack()),
					)
					writeError(w, http.StatusInternalServerError,
						"internal_error", "internal server error")
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// corsMiddleware returns a CORS middleware using the given allowed origin.
func corsMiddleware(origin string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Request-ID")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Max-Age", "86400")

			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// securityHeadersMiddleware sets security-related HTTP headers on all responses.
func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; img-src 'self' data:; font-src 'self' https://fonts.gstatic.com; connect-src 'self'")
		next.ServeHTTP(w, r)
	})
}

// authStubMiddleware sets user=anonymous in context. Replaced by JWT in M3.
func authStubMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), userKey, "anonymous")
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// UserFromContext retrieves the authenticated username from the request context.
// Checks real JWT claims first, then falls back to the stub value.
// Returns "anonymous" when neither is set.
func UserFromContext(ctx context.Context) string {
	if claims := auth.ClaimsFromContext(ctx); claims != nil {
		return claims.Username
	}
	if u, ok := ctx.Value(userKey).(string); ok {
		return u
	}
	return "anonymous"
}

// hstsMiddleware tells browsers to use HTTPS only for this host. It is
// installed only when the server itself terminates TLS.
func hstsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		next.ServeHTTP(w, r)
	})
}

// bulkImportPath is the one route with its own, higher body limit.
const bulkImportPath = "/api/v1/instances/bulk"

// bodyLimitFor returns the largest request body the route of r accepts.
func (s *APIServer) bodyLimitFor(r *http.Request) int64 {
	if r.Method == http.MethodPost && r.URL.Path == bulkImportPath {
		if s.serverCfg.BulkImportMaxBodyBytes > 0 {
			return s.serverCfg.BulkImportMaxBodyBytes
		}
		return config.DefaultBulkImportMaxBodyBytes
	}
	if s.serverCfg.MaxBodyBytes > 0 {
		return s.serverCfg.MaxBodyBytes
	}
	return config.DefaultMaxBodyBytes
}

// bodyLimitMiddleware caps the size of every request body.
//
// A request that declares a larger Content-Length is refused with 413 before
// any handler runs. A body without a declared length (chunked) is cut off at
// the limit by http.MaxBytesReader; the handler's decoder then fails, and the
// 400 the handler answers with is replaced by the same 413.
func (s *APIServer) bodyLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			next.ServeHTTP(w, r)
			return
		}
		limit := s.bodyLimitFor(r)
		if r.ContentLength > limit {
			writeBodyTooLarge(w, limit)
			return
		}
		lb := &limitedBody{ReadCloser: http.MaxBytesReader(w, r.Body, limit)}
		r.Body = lb
		next.ServeHTTP(&bodyLimitWriter{ResponseWriter: w, body: lb, limit: limit}, r)
	})
}

func writeBodyTooLarge(w http.ResponseWriter, limit int64) {
	writeError(w, http.StatusRequestEntityTooLarge, "body_too_large",
		fmt.Sprintf("request body exceeds the limit of %d bytes", limit))
}

// limitedBody remembers that the body limit was hit.
type limitedBody struct {
	io.ReadCloser
	exceeded bool
}

func (b *limitedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		b.exceeded = true
	}
	return n, err
}

// bodyLimitWriter turns a handler's 400 into a 413 when the reason the handler
// could not read the body is that it was cut off at the limit.
type bodyLimitWriter struct {
	http.ResponseWriter
	body        *limitedBody
	limit       int64
	wroteHeader bool
	replaced    bool
}

func (w *bodyLimitWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	if w.body.exceeded && code == http.StatusBadRequest {
		w.replaced = true
		writeBodyTooLarge(w.ResponseWriter, w.limit)
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *bodyLimitWriter) Write(p []byte) (int, error) {
	if w.replaced {
		return len(p), nil
	}
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *bodyLimitWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
