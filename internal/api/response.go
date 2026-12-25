package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"

	"github.com/jackc/pgx/v5/pgconn"
)

// Envelope wraps successful JSON responses.
type Envelope struct {
	Data any `json:"data"`
	Meta any `json:"meta,omitempty"`
}

// ErrorResponse wraps error JSON responses.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody contains the machine-readable code and human-readable message.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeJSON encodes v as JSON with the given HTTP status code.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError writes a standard JSON error envelope.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, ErrorResponse{
		Error: ErrorBody{Code: code, Message: message},
	})
}

// writeErrorRaw matches the callback signature expected by auth middleware,
// allowing auth middleware to write JSON error responses without importing api.
func writeErrorRaw(w http.ResponseWriter, code int, errCode, message string) {
	writeError(w, code, errCode, message)
}

// writeInternalError logs err with the request ID and returns only a stable
// code and a short message. Driver, database and network error text must not
// reach the client: it names hosts, users, columns and constraints.
func (s *APIServer) writeInternalError(w http.ResponseWriter, r *http.Request, status int, code, message string, err error) {
	reqID, _ := r.Context().Value(requestIDKey).(string)
	s.logger.ErrorContext(r.Context(), message, "code", code, "request_id", reqID, "error", err)
	writeError(w, status, code, message)
}

// statementErrorMessage returns what a caller may see when a statement they
// submitted fails: PostgreSQL's own message and SQLSTATE for that statement,
// or a refusal this package wrote itself (an error that wraps nothing).
// Anything that wraps a driver or network error becomes the fallback.
func statementErrorMessage(err error, fallback string) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return fmt.Sprintf("%s (SQLSTATE %s)", pgErr.Message, pgErr.Code)
	}
	var netErr net.Error
	if errors.Unwrap(err) == nil && !errors.As(err, &netErr) {
		if _, joined := err.(interface{ Unwrap() []error }); !joined {
			return err.Error()
		}
	}
	return fallback
}
