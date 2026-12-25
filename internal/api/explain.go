package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/ios9000/PGPulse_01/internal/auth"
)

// explainAllowedKeywords are the statement types /explain accepts. They are
// the statements that read: SELECT, WITH ... SELECT, VALUES and TABLE.
// INSERT, UPDATE, DELETE, MERGE, CREATE TABLE AS and EXECUTE are refused
// before a connection is opened.
var explainAllowedKeywords = map[string]bool{
	"SELECT": true,
	"WITH":   true,
	"VALUES": true,
	"TABLE":  true,
}

// explainLeadingKeyword returns the first keyword of a SQL statement in upper
// case, skipping whitespace, comments and opening parentheses. It returns ""
// when the statement does not start with a keyword.
func explainLeadingKeyword(sql string) string {
	i := 0
	for i < len(sql) {
		switch {
		case sql[i] == ' ' || sql[i] == '\t' || sql[i] == '\n' || sql[i] == '\r' || sql[i] == '\f' || sql[i] == '(':
			i++
		case strings.HasPrefix(sql[i:], "--"):
			nl := strings.IndexByte(sql[i:], '\n')
			if nl < 0 {
				return ""
			}
			i += nl + 1
		case strings.HasPrefix(sql[i:], "/*"):
			// PostgreSQL block comments nest.
			depth := 1
			i += 2
			for i < len(sql) && depth > 0 {
				switch {
				case strings.HasPrefix(sql[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(sql[i:], "*/"):
					depth--
					i += 2
				default:
					i++
				}
			}
			if depth > 0 {
				return ""
			}
		default:
			j := i
			for j < len(sql) && (sql[j] >= 'a' && sql[j] <= 'z' || sql[j] >= 'A' && sql[j] <= 'Z') {
				j++
			}
			return strings.ToUpper(sql[i:j])
		}
	}
	return ""
}

// checkExplainQuery refuses statements that are not on the allow-list.
// The allow-list is the first of two controls: a data-modifying CTE
// (WITH d AS (DELETE ...) SELECT ...) or SELECT ... INTO passes it and is then
// stopped by the READ ONLY transaction in runExplain.
func checkExplainQuery(query string) error {
	kw := explainLeadingKeyword(query)
	if !explainAllowedKeywords[kw] {
		if kw == "" {
			return fmt.Errorf("query must start with SELECT, WITH, VALUES or TABLE")
		}
		return fmt.Errorf("%s statements cannot be explained here; only SELECT, WITH, VALUES and TABLE are allowed", kw)
	}
	return nil
}

// runExplain runs EXPLAIN for query on conn inside a READ ONLY transaction
// that is always rolled back, and returns the plan as JSON.
//
// READ ONLY makes PostgreSQL refuse INSERT, UPDATE, DELETE, MERGE, row locks
// and sequence changes even under EXPLAIN ANALYZE. One case gets through it:
// EXPLAIN ANALYZE SELECT ... INTO creates its table inside the transaction, and
// only the rollback removes it, so the rollback is a control and not a tidy-up.
// Neither stops functions with effects outside the transaction
// (pg_terminate_backend, pg_reload_conf). With ANALYZE those would be called,
// so checkExplainSideEffects refuses a query that reaches a VOLATILE function
// before anything is executed.
func runExplain(ctx context.Context, conn *pgx.Conn, query string, analyze, buffers bool) ([]byte, error) {
	if err := checkExplainQuery(query); err != nil {
		return nil, err
	}

	if analyze {
		if err := checkExplainSideEffects(ctx, conn, query); err != nil {
			return nil, err
		}
	}

	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin read-only transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '30s'"); err != nil {
		return nil, fmt.Errorf("set statement_timeout: %w", err)
	}
	if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '5s'"); err != nil {
		return nil, fmt.Errorf("set lock_timeout: %w", err)
	}

	// The query text cannot be a bind parameter: EXPLAIN takes a statement,
	// not a value. The allow-list, the side-effect check, the READ ONLY
	// transaction and the instance_management gate are the controls.
	opts := []string{"FORMAT JSON"}
	if analyze {
		opts = append(opts, "ANALYZE")
	}
	if buffers {
		opts = append(opts, "BUFFERS")
	}
	explainSQL := fmt.Sprintf("EXPLAIN (%s) %s", strings.Join(opts, ", "), query)

	var planJSON []byte
	if err := tx.QueryRow(ctx, explainSQL).Scan(&planJSON); err != nil {
		return nil, err
	}
	return planJSON, nil
}

type explainRequest struct {
	Database string `json:"database"`
	Query    string `json:"query"`
	Analyze  bool   `json:"analyze"`
	Buffers  bool   `json:"buffers"`
}

// handleExplain runs EXPLAIN on a user-supplied query against the specified database.
// POST /instances/{id}/explain
func (s *APIServer) handleExplain(w http.ResponseWriter, r *http.Request) {
	instanceID := chi.URLParam(r, "id")

	var req explainRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if req.Database == "" || req.Query == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "database and query are required")
		return
	}

	auditSet(r, "database", req.Database)
	auditSet(r, "analyze", req.Analyze)
	auditSet(r, "query", auditTruncate(req.Query))
	auditSet(r, "sql_sha256", sqlSHA256(req.Query))
	if err := checkExplainQuery(req.Query); err != nil {
		writeError(w, http.StatusBadRequest, "statement_not_allowed", err.Error())
		return
	}

	if !s.instanceExists(instanceID) {
		writeError(w, http.StatusNotFound, "not_found", "instance not found")
		return
	}

	if s.connProvider == nil {
		writeError(w, http.StatusServiceUnavailable, "not_available",
			"instance connection provider not configured")
		return
	}

	ctx := r.Context()

	conn, err := s.connProvider.ConnForDB(ctx, instanceID, req.Database)
	if err != nil {
		if isInstanceBusy(err) {
			writeInstanceBusy(w)
			return
		}
		s.logger.ErrorContext(ctx, "failed to connect for explain",
			"instance_id", instanceID, "database", req.Database, "error", err)
		writeError(w, http.StatusBadGateway, "connection_error", "cannot connect to the database")
		return
	}
	defer func() { _ = conn.Close(ctx) }()

	if _, err := conn.Exec(ctx, "SET application_name = 'pgpulse_explain'"); err != nil {
		s.logger.ErrorContext(ctx, "failed to set application_name for explain",
			"instance_id", instanceID, "error", err)
	}

	// Record who ran what before it runs. This goes to the server log until
	// the audit table exists.
	username := "anonymous"
	if claims := auth.ClaimsFromContext(ctx); claims != nil {
		username = claims.Username
	}
	s.logger.InfoContext(ctx, "explain requested",
		"user", username, "instance_id", instanceID, "database", req.Database,
		"analyze", req.Analyze, "buffers", req.Buffers, "query", req.Query)

	planJSON, err := runExplain(ctx, conn, req.Query, req.Analyze, req.Buffers)
	if err != nil {
		s.logger.WarnContext(ctx, "explain failed",
			"user", username, "instance_id", instanceID, "database", req.Database, "error", err)
		var volatile *explainVolatileError
		if errors.As(err, &volatile) {
			writeError(w, http.StatusBadRequest, "side_effect_function", err.Error())
			return
		}
		writeError(w, http.StatusUnprocessableEntity, "explain_error",
			statementErrorMessage(err, "EXPLAIN failed; see the server log"))
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(planJSON)
}
