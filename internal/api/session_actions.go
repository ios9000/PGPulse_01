package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ios9000/PGPulse_01/internal/auth"
)

// sessionActionResponse is the response body for session cancel/terminate.
type sessionActionResponse struct {
	PID     int    `json:"pid"`
	Action  string `json:"action"`
	Success bool   `json:"success"`
}

// sessionActionRequest is the optional JSON body of session cancel/terminate.
type sessionActionRequest struct {
	// Reason is free text kept in the audit trail.
	Reason string `json:"reason"`
	// Force lets a super_admin signal a session that the guards protect:
	// a non-client backend (for example a walsender) or one of PGPulse's own
	// connections. It never applies to superuser sessions.
	Force bool `json:"force"`
}

// sessionTarget is what pg_stat_activity says about the session at the time
// of the action. The PID alone means nothing a minute later, so this goes
// into the audit trail before the signal is sent.
type sessionTarget struct {
	Username        string
	ApplicationName string
	ClientAddr      string
	BackendType     string
	State           string
	Query           string
	IsSuperuser     bool
}

// pgpulseAppNamePrefix is the application_name prefix of PGPulse's own
// connections to a monitored instance.
const pgpulseAppNamePrefix = "pgpulse_"

// sessionGuard decides whether a session may be signalled. It returns an
// empty string when it may, and the reason for the refusal otherwise.
func sessionGuard(t sessionTarget, forced bool) string {
	switch {
	case t.IsSuperuser:
		return "cannot signal a superuser session"
	case forced:
		return ""
	case t.BackendType != "client backend":
		return "only client backends can be signalled; this session is a " + t.BackendType +
			" (a super_admin can send force)"
	case strings.HasPrefix(t.ApplicationName, pgpulseAppNamePrefix):
		return "this is one of PGPulse's own connections (a super_admin can send force)"
	}
	return ""
}

// handleSessionCancel cancels the current query on the specified backend PID.
// POST /instances/{id}/sessions/{pid}/cancel
func (s *APIServer) handleSessionCancel(w http.ResponseWriter, r *http.Request) {
	s.handleSessionAction(w, r, "cancel")
}

// handleSessionTerminate terminates the backend with the specified PID.
// POST /instances/{id}/sessions/{pid}/terminate
func (s *APIServer) handleSessionTerminate(w http.ResponseWriter, r *http.Request) {
	s.handleSessionAction(w, r, "terminate")
}

func (s *APIServer) handleSessionAction(w http.ResponseWriter, r *http.Request, action string) {
	instanceID := chi.URLParam(r, "id")
	pidStr := chi.URLParam(r, "pid")

	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid <= 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid pid")
		return
	}

	var req sessionActionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	req.Reason = auditTruncate(strings.TrimSpace(req.Reason))
	auditSet(r, "pid", pid)
	auditSet(r, "operation", action)

	claims := auth.ClaimsFromContext(r.Context())
	if req.Force && (claims == nil || auth.Role(claims.Role) != auth.RoleSuperAdmin) {
		writeError(w, http.StatusForbidden, "forbidden", "only super_admin can send force")
		return
	}

	if !s.instanceExists(instanceID) {
		writeError(w, http.StatusNotFound, "not_found", "instance not found")
		return
	}

	if s.connProvider == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "connection provider not available")
		return
	}

	ctx := r.Context()

	conn, err := s.connProvider.ConnFor(ctx, instanceID)
	if err != nil {
		if isInstanceBusy(err) {
			writeInstanceBusy(w)
			return
		}
		s.logger.ErrorContext(ctx, "failed to get connection for session action",
			"instance_id", instanceID, "error", err)
		writeError(w, http.StatusBadGateway, "connection_error", "failed to connect to instance")
		return
	}
	defer func() { _ = conn.Close(ctx) }()

	// Safety guard 1: never signal the backend this request runs on. If the
	// lookup fails the guard cannot be applied, so the request stops.
	var ownPID int
	if err := conn.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&ownPID); err != nil {
		s.logger.ErrorContext(ctx, "session action: pg_backend_pid failed", "instance_id", instanceID, "error", err)
		writeError(w, http.StatusBadGateway, "query_error", "failed to query the instance")
		return
	}
	if pid == ownPID {
		writeError(w, http.StatusBadRequest, "bad_request", "cannot target PGPulse's own backend")
		return
	}

	// What the target is, at the time of the action.
	var t sessionTarget
	err = conn.QueryRow(ctx, `
		SELECT COALESCE(a.usename::text, ''), COALESCE(a.application_name, ''),
			COALESCE(host(a.client_addr), ''), COALESCE(a.backend_type, ''),
			COALESCE(a.state, ''), COALESCE(left(a.query, 4000), ''),
			COALESCE(ro.rolsuper, false)
		FROM pg_stat_activity a
		LEFT JOIN pg_roles ro ON ro.oid = a.usesysid
		WHERE a.pid = $1
	`, pid).Scan(&t.Username, &t.ApplicationName, &t.ClientAddr, &t.BackendType, &t.State, &t.Query, &t.IsSuperuser)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "not_found", "no session with this pid")
		return
	}
	if err != nil {
		// A timeout or a permission error is not "pid not found".
		s.logger.ErrorContext(ctx, "session action: target lookup failed",
			"instance_id", instanceID, "pid", pid, "error", err)
		writeError(w, http.StatusBadGateway, "query_error", "failed to look up the session")
		return
	}

	target := map[string]any{
		"pid":              pid,
		"operation":        action,
		"usename":          t.Username,
		"application_name": t.ApplicationName,
		"client_addr":      t.ClientAddr,
		"backend_type":     t.BackendType,
		"state":            t.State,
		"query":            t.Query,
		"reason":           req.Reason,
		"force":            req.Force,
	}

	// Safety guard 2: superuser sessions, non-client backends and PGPulse's
	// own connections.
	if refusal := sessionGuard(t, req.Force); refusal != "" {
		target["refused"] = refusal
		_ = s.auditDetail(r, target)
		writeError(w, http.StatusForbidden, "forbidden", refusal)
		return
	}

	// The target is on record before the signal is sent; without the record
	// nothing is sent.
	if err := s.auditDetail(r, target); err != nil {
		s.logger.ErrorContext(ctx, "audit log write failed; session action refused",
			"instance_id", instanceID, "pid", pid, "error", err)
		writeError(w, http.StatusServiceUnavailable, "AUDIT_UNAVAILABLE",
			"the audit log cannot be written; the session was not signalled")
		return
	}

	// The function name is one of two constants, never user input.
	query := "SELECT pg_terminate_backend($1)"
	if action == "cancel" {
		query = "SELECT pg_cancel_backend($1)"
	}
	var success bool
	if err := conn.QueryRow(ctx, query, pid).Scan(&success); err != nil {
		auditFail(r, err.Error())
		s.logger.ErrorContext(ctx, "session action failed",
			"instance_id", instanceID, "pid", pid, "action", action, "error", err)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42501" {
			writeError(w, http.StatusBadGateway, "permission_denied",
				"the monitoring role is not allowed to signal this session")
			return
		}
		writeError(w, http.StatusBadGateway, "query_error", "failed to signal the session")
		return
	}
	auditSet(r, "signal_sent", success)
	if !success {
		auditFail(r, "the server did not send the signal (the session may have ended)")
	}

	writeJSON(w, http.StatusOK, Envelope{Data: sessionActionResponse{
		PID: pid, Action: action, Success: success,
	}})
}
