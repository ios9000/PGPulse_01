package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ios9000/PGPulse_01/internal/audit"
	"github.com/ios9000/PGPulse_01/internal/auth"
)

const (
	auditStateKey  ctxKey = "audit_state"
	requestUserKey ctxKey = "request_user"

	// auditWriteTimeout bounds one audit insert. The result row is written on
	// a context detached from the request, so a client that disconnects cannot
	// stop it.
	auditWriteTimeout = 5 * time.Second

	// auditTextLimit caps free text (SQL, query text) copied into a summary.
	auditTextLimit = 4000
)

// requestUser is filled in by auditMiddleware, which runs after
// authentication, so that the outer request logger can name the caller.
type requestUser struct {
	mu       sync.Mutex
	username string
	role     string
}

func (u *requestUser) set(username, role string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.username, u.role = username, role
}

func (u *requestUser) get() (string, string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.username, u.role
}

// auditState collects what a handler wants on the result row of its request.
type auditState struct {
	mu      sync.Mutex
	base    audit.Entry
	summary map[string]any
	errText string
}

// SetAuditStore sets the store for the audit trail. Without one (live and
// log-only modes have no database) audit entries go to the server log.
func (s *APIServer) SetAuditStore(store audit.Store) {
	s.auditStore = store
}

// auditSet adds a key to the summary of the current request's result row.
// It is a no-op for requests that are not audited (reads).
func auditSet(r *http.Request, key string, value any) {
	st, _ := r.Context().Value(auditStateKey).(*auditState)
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.summary == nil {
		st.summary = map[string]any{}
	}
	st.summary[key] = value
}

// auditFail marks the current request as failed in the audit trail even when
// the HTTP status is 2xx (several handlers report a failed action in a 200
// body).
func auditFail(r *http.Request, msg string) {
	st, _ := r.Context().Value(auditStateKey).(*auditState)
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.errText = auditTruncate(msg)
}

// auditDetail writes a detail row for the current request right away. Use it
// for facts that must be on record before the handler acts. The handler must
// stop when it returns an error.
func (s *APIServer) auditDetail(r *http.Request, summary map[string]any) error {
	st, _ := r.Context().Value(auditStateKey).(*auditState)
	if st == nil {
		return nil
	}
	e := st.base
	e.Phase = audit.PhaseDetail
	e.Summary = summary
	return s.writeAudit(r.Context(), e)
}

// writeAudit stores one entry, or logs it when there is no audit store.
func (s *APIServer) writeAudit(ctx context.Context, e audit.Entry) error {
	if s.auditStore == nil {
		s.logger.Info("audit",
			"phase", e.Phase, "request_id", e.RequestID, "user", e.Username, "role", e.Role,
			"source_ip", e.SourceIP, "action", e.Action, "target", e.Target,
			"instance_id", e.InstanceID, "summary", e.Summary, "result", e.Result,
			"http_status", e.HTTPStatus, "error", e.Error)
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, auditWriteTimeout)
	defer cancel()
	return s.auditStore.Record(ctx, e)
}

// auditMiddleware records every state-changing request (anything but GET,
// HEAD and OPTIONS) in the audit trail: an attempt row before the handler runs
// and a result row after it. If the attempt row cannot be written the request
// is refused, so nothing changes without a record.
//
// It must be installed after authentication. root is the top-level router; it
// is used to resolve the route pattern before the handler runs, because chi
// only completes the pattern while it descends into sub-routers.
func (s *APIServer) auditMiddleware(root chi.Routes) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			username, role := "anonymous", ""
			var userID int64
			if claims := auth.ClaimsFromContext(ctx); claims != nil {
				username, role, userID = claims.Username, claims.Role, claims.UserID
			}
			if ru, _ := ctx.Value(requestUserKey).(*requestUser); ru != nil {
				ru.set(username, role)
			}

			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}

			rctx := chi.NewRouteContext()
			pattern := root.Find(rctx, r.Method, r.URL.Path)
			if pattern == "" {
				pattern = r.URL.Path
			}
			reqID, _ := ctx.Value(requestIDKey).(string)
			base := audit.Entry{
				RequestID: reqID,
				UserID:    userID,
				Username:  username,
				Role:      role,
				SourceIP:  peerIP(r),
				Action:    r.Method + " " + pattern,
				Target:    r.URL.Path,
			}
			if strings.HasPrefix(pattern, "/api/v1/instances/{id}") {
				base.InstanceID = rctx.URLParam("id")
			}

			attempt := base
			attempt.Phase = audit.PhaseAttempt
			attempt.Summary = map[string]any{}
			if s.authMode == auth.AuthDisabled || !s.authCfg.Enabled {
				attempt.Summary["auth"] = "disabled"
			}
			if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
				attempt.Summary["forwarded_for"] = auditTruncate(fwd)
			}
			if err := s.writeAudit(ctx, attempt); err != nil {
				s.logger.ErrorContext(ctx, "audit log write failed; request refused",
					"action", base.Action, "target", base.Target, "user", username, "error", err)
				writeError(w, http.StatusServiceUnavailable, "AUDIT_UNAVAILABLE",
					"the audit log cannot be written; the request was not carried out")
				return
			}

			st := &auditState{base: base}
			ww := &responseWriter{ResponseWriter: w, status: http.StatusOK}
			finish := func(status int, panicked bool) {
				st.mu.Lock()
				e := st.base
				e.Summary = st.summary
				e.Error = st.errText
				st.mu.Unlock()
				e.Phase = audit.PhaseResult
				e.HTTPStatus = status
				switch {
				case panicked:
					e.Result, e.Error = audit.ResultError, "panic in handler"
				case status == http.StatusUnauthorized || status == http.StatusForbidden:
					e.Result = audit.ResultDenied
				case status >= 400 || e.Error != "":
					e.Result = audit.ResultError
				default:
					e.Result = audit.ResultOK
				}
				if err := s.writeAudit(context.WithoutCancel(ctx), e); err != nil {
					// The action has already happened; the log line is the
					// only record left of its outcome.
					s.logger.Error("audit log result write failed",
						"request_id", e.RequestID, "user", e.Username, "action", e.Action,
						"target", e.Target, "result", e.Result, "http_status", e.HTTPStatus,
						"summary", e.Summary, "error", err)
				}
			}
			defer func() {
				if rv := recover(); rv != nil {
					finish(http.StatusInternalServerError, true)
					panic(rv)
				}
			}()
			next.ServeHTTP(ww, r.WithContext(context.WithValue(ctx, auditStateKey, st)))
			finish(ww.status, false)
		})
	}
}

// requireSuperAdmin lets only the super_admin role through.
func requireSuperAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims := auth.ClaimsFromContext(r.Context())
		if claims == nil {
			writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
			return
		}
		if auth.Role(claims.Role) != auth.RoleSuperAdmin {
			writeError(w, http.StatusForbidden, "FORBIDDEN", "only super_admin can read the audit log")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handleListAuditLog returns the audit trail, newest first.
// GET /api/v1/audit-log?username=&action=&instance_id=&request_id=&phase=&result=&from=&to=&limit=&offset=
func (s *APIServer) handleListAuditLog(w http.ResponseWriter, r *http.Request) {
	if s.auditStore == nil {
		writeError(w, http.StatusServiceUnavailable, "AUDIT_UNAVAILABLE",
			"the audit log needs persistent storage; in this mode audit entries are written to the server log")
		return
	}
	q := r.URL.Query()
	opts := audit.ListOpts{
		Username:   q.Get("username"),
		Action:     q.Get("action"),
		InstanceID: q.Get("instance_id"),
		RequestID:  q.Get("request_id"),
		Phase:      q.Get("phase"),
		Result:     q.Get("result"),
		Limit:      queryInt(r, "limit", 100),
		Offset:     queryInt(r, "offset", 0),
	}
	if opts.Limit <= 0 || opts.Limit > audit.MaxListLimit {
		opts.Limit = audit.MaxListLimit
	}
	if opts.Offset < 0 {
		opts.Offset = 0
	}
	for name, dst := range map[string]*time.Time{"from": &opts.From, "to": &opts.To} {
		v := q.Get(name)
		if v == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "BAD_REQUEST", name+" must be an RFC 3339 timestamp")
			return
		}
		*dst = t
	}
	entries, total, err := s.auditStore.List(r.Context(), opts)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "failed to list audit log", "error", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to read the audit log")
		return
	}
	writeJSON(w, http.StatusOK, Envelope{
		Data: entries,
		Meta: map[string]any{"total": total, "limit": opts.Limit, "offset": opts.Offset},
	})
}

// peerIP returns the address of the TCP peer. Forwarding headers are set by
// the client and are recorded separately, never in place of the peer.
func peerIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// auditTruncate caps text copied into the audit trail.
func auditTruncate(s string) string {
	if len(s) <= auditTextLimit {
		return s
	}
	return strings.ToValidUTF8(s[:auditTextLimit], "") + "…[truncated]"
}

// sqlSHA256 returns the hex SHA-256 of a SQL text.
func sqlSHA256(sql string) string {
	sum := sha256.Sum256([]byte(sql))
	return hex.EncodeToString(sum[:])
}
