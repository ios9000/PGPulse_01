package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ios9000/PGPulse_01/internal/auth"
)

func TestExplainLeadingKeyword(t *testing.T) {
	tests := []struct {
		sql  string
		want string
	}{
		{"SELECT 1", "SELECT"},
		{"  select 1", "SELECT"},
		{"\n\t(SELECT 1) UNION (SELECT 2)", "SELECT"},
		{"-- a comment\nSELECT 1", "SELECT"},
		{"/* c */ SELECT 1", "SELECT"},
		{"/* outer /* nested */ still comment */ DELETE FROM t", "DELETE"},
		{"/* SELECT */ DELETE FROM t", "DELETE"},
		{"-- SELECT\nDELETE FROM t", "DELETE"},
		{"WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d", "WITH"},
		{"VALUES (1)", "VALUES"},
		{"TABLE pg_class", "TABLE"},
		{"selectx", "SELECTX"},
		{"", ""},
		{"-- only a comment", ""},
		{"/* never closed SELECT 1", ""},
		{"1 + 1", ""},
		{";SELECT 1", ""},
	}
	for _, tt := range tests {
		if got := explainLeadingKeyword(tt.sql); got != tt.want {
			t.Errorf("explainLeadingKeyword(%q) = %q, want %q", tt.sql, got, tt.want)
		}
	}
}

func TestCheckExplainQuery(t *testing.T) {
	allowed := []string{
		"SELECT 1",
		"select * from pg_class",
		"WITH x AS (SELECT 1) SELECT * FROM x",
		"VALUES (1), (2)",
		"TABLE pg_class",
		"(SELECT 1)",
		"/* hint */ SELECT 1",
	}
	refused := []string{
		"DELETE FROM important_table",
		"INSERT INTO t VALUES (1)",
		"UPDATE t SET a = 1",
		"MERGE INTO t USING s ON true WHEN MATCHED THEN DELETE",
		"CREATE TABLE t2 AS SELECT 1",
		"EXECUTE stmt",
		"DROP TABLE t",
		"TRUNCATE t",
		"CALL p()",
		"DO $$ BEGIN END $$",
		"EXPLAIN SELECT 1",
		"/* SELECT */ DELETE FROM t",
		"-- SELECT\nDELETE FROM t",
		"SELECTX 1",
		"",
		"   ",
	}
	for _, q := range allowed {
		if err := checkExplainQuery(q); err != nil {
			t.Errorf("checkExplainQuery(%q) = %v, want nil", q, err)
		}
	}
	for _, q := range refused {
		if err := checkExplainQuery(q); err == nil {
			t.Errorf("checkExplainQuery(%q) = nil, want an error", q)
		}
	}
}

// countingConnProvider refuses every connection and counts the attempts.
type countingConnProvider struct{ calls atomic.Int32 }

func (p *countingConnProvider) ReadConnFor(context.Context, string) (*pgxpool.Conn, error) {
	p.calls.Add(1)
	return nil, errors.New("test: no database")
}

func (p *countingConnProvider) ConnFor(context.Context, string) (*pgx.Conn, error) {
	p.calls.Add(1)
	return nil, errors.New("test: no database")
}

func (p *countingConnProvider) ConnForDB(context.Context, string, string) (*pgx.Conn, error) {
	p.calls.Add(1)
	return nil, errors.New("test: no database")
}

// The review's reproduction: EXPLAIN ANALYZE DELETE as dba. It must be refused
// before any connection to the monitored database is opened.
func TestHandleExplain_RefusesWritesBeforeConnecting(t *testing.T) {
	dba := &auth.User{ID: 1, Username: "dba", Role: string(auth.RoleDBA), Active: true}
	jwtSvc := testJWTSvc()
	srv := newAuthTestServer(t, newMockUserStore(dba), jwtSvc)
	conns := &countingConnProvider{}
	srv.SetConnProvider(conns)
	token, err := jwtSvc.GenerateAccessToken(dba)
	if err != nil {
		t.Fatal(err)
	}
	post := func(body string) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, "/api/v1/instances/x/explain", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		srv.Routes().ServeHTTP(rr, req)
		return rr.Code, rr.Body.String()
	}

	code, body := post(`{"database":"postgres","query":"DELETE FROM important_table","analyze":true}`)
	if code != http.StatusBadRequest || !strings.Contains(body, "statement_not_allowed") {
		t.Errorf("DELETE: status = %d, body = %s; want 400 statement_not_allowed", code, body)
	}
	if n := conns.calls.Load(); n != 0 {
		t.Errorf("connection attempts for a refused statement = %d, want 0", n)
	}

	// An allowed statement gets past the check and reaches the connection step.
	code, _ = post(`{"database":"postgres","query":"SELECT 1","analyze":true}`)
	if code != http.StatusBadGateway {
		t.Errorf("SELECT: status = %d, want 502 from the refusing test provider", code)
	}
	if n := conns.calls.Load(); n != 1 {
		t.Errorf("connection attempts for an allowed statement = %d, want 1", n)
	}
}

func TestExplainVolatileNamesIn(t *testing.T) {
	names := []string{"pg_terminate_backend", "pg_reload_conf", "nextval", "My Func"}
	tests := []struct {
		query string
		want  []string
	}{
		{"SELECT 1", nil},
		{"SELECT pg_terminate_backend(42)", []string{"pg_terminate_backend"}},
		{"SELECT PG_Reload_Conf ()", []string{"pg_reload_conf"}},
		{`SELECT pg_catalog."pg_reload_conf"()`, []string{"pg_reload_conf"}},
		{"SELECT pg_reload_conf/**/()", []string{"pg_reload_conf"}},
		{`SELECT "My Func"()`, []string{"My Func"}},
		{"SELECT nextval('s'), pg_reload_conf()", []string{"nextval", "pg_reload_conf"}},
		// Whole words only: a longer identifier is a different name.
		{"SELECT nextval_log, my_pg_reload_conf FROM t", nil},
		{"SELECT pg_reload_conf2()", nil},
		// The raw text is searched, so a string literal is enough.
		{"SELECT 'pg_reload_conf'", []string{"pg_reload_conf"}},
		// A Unicode-escaped identifier can hide a name.
		{`SELECT U&"pg\005freload_conf"()`, []string{`Unicode-escaped identifier (U&"...")`}},
		{`SELECT u&"pg_reload_conf"()`, []string{`Unicode-escaped identifier (U&"...")`, "pg_reload_conf"}},
	}
	for _, tt := range tests {
		got := explainVolatileNamesIn(tt.query, names)
		if strings.Join(got, "|") != strings.Join(tt.want, "|") {
			t.Errorf("explainVolatileNamesIn(%q) = %q, want %q", tt.query, got, tt.want)
		}
	}
}
