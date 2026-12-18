//go:build integration

package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func setupExplainConn(t *testing.T) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	pgc, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("app"),
		postgres.WithUsername("pgpulse"),
		postgres.WithPassword("secret"),
		postgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() { _ = pgc.Terminate(ctx) })
	dsn, err := pgc.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	if _, err := conn.Exec(ctx, `CREATE TABLE important (id int); INSERT INTO important SELECT generate_series(1, 5);
		CREATE SEQUENCE s`); err != nil {
		t.Fatal(err)
	}
	return conn
}

func importantCount(t *testing.T, conn *pgx.Conn) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM important`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRunExplain_ReadsWork(t *testing.T) {
	conn := setupExplainConn(t)
	ctx := context.Background()
	for _, tt := range []struct {
		query            string
		analyze, buffers bool
	}{
		{"SELECT * FROM important", false, false},
		{"SELECT * FROM important WHERE id = 2", true, true},
		{"WITH x AS (SELECT id FROM important) SELECT count(*) FROM x", true, false},
		{"VALUES (1), (2)", true, false},
		{"TABLE important", false, false},
	} {
		plan, err := runExplain(ctx, conn, tt.query, tt.analyze, tt.buffers)
		if err != nil {
			t.Errorf("%q: %v", tt.query, err)
			continue
		}
		if !strings.Contains(string(plan), `"Plan"`) {
			t.Errorf("%q: result is not a JSON plan: %s", tt.query, plan)
		}
		if tt.analyze && !strings.Contains(string(plan), `"Actual Rows"`) {
			t.Errorf("%q: ANALYZE did not run", tt.query)
		}
	}
}

// Statements that pass the allow-list but write. With ANALYZE they would be
// executed; the READ ONLY transaction makes PostgreSQL refuse them.
func TestRunExplain_WritesAreRefusedByReadOnlyTransaction(t *testing.T) {
	conn := setupExplainConn(t)
	ctx := context.Background()
	for _, query := range []string{
		"WITH d AS (DELETE FROM important WHERE id = 2 RETURNING id) SELECT * FROM d",
		"WITH u AS (UPDATE important SET id = id + 100 RETURNING id) SELECT * FROM u",
		"WITH i AS (INSERT INTO important VALUES (99) RETURNING id) SELECT * FROM i",
		"WITH x AS (SELECT 1) DELETE FROM important",
		"SELECT nextval('s')",
		"SELECT * FROM important FOR UPDATE",
	} {
		_, err := runExplain(ctx, conn, query, true, false)
		if err == nil || !strings.Contains(err.Error(), "read-only transaction") {
			t.Errorf("%q: err = %v, want a read-only transaction error", query, err)
		}
	}
	if n := importantCount(t, conn); n != 5 {
		t.Errorf("rows in important = %d, want 5", n)
	}
}

// EXPLAIN ANALYZE SELECT ... INTO is not refused by a READ ONLY transaction:
// PostgreSQL creates the table inside it. The rollback is what removes it.
func TestRunExplain_SelectIntoIsRolledBack(t *testing.T) {
	conn := setupExplainConn(t)
	ctx := context.Background()
	if _, err := runExplain(ctx, conn, "SELECT * INTO copied FROM important", true, false); err != nil {
		t.Logf("SELECT INTO was refused outright: %v", err)
	}
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass('copied') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Errorf("table copied exists = %v (err %v), want false", exists, err)
	}
}

// The statements the review used, sent straight to runExplain.
func TestRunExplain_AllowListStopsDirectWrites(t *testing.T) {
	conn := setupExplainConn(t)
	ctx := context.Background()
	for _, query := range []string{
		"DELETE FROM important WHERE id = 2",
		"INSERT INTO important VALUES (6)",
		"CREATE TABLE t2 AS SELECT 1",
		"TRUNCATE important",
	} {
		if _, err := runExplain(ctx, conn, query, true, false); err == nil {
			t.Errorf("%q: err = nil, want refusal", query)
		}
	}
	if n := importantCount(t, conn); n != 5 {
		t.Errorf("rows in important = %d, want 5", n)
	}
}

// A second statement cannot ride along, and the session is left clean.
func TestRunExplain_NoSecondStatementAndNoLeftoverState(t *testing.T) {
	conn := setupExplainConn(t)
	ctx := context.Background()
	if _, err := runExplain(ctx, conn, "SELECT 1; DELETE FROM important", true, false); err == nil {
		t.Error("multi-statement query: err = nil, want an error")
	}
	if n := importantCount(t, conn); n != 5 {
		t.Errorf("rows in important = %d, want 5", n)
	}
	if _, err := runExplain(ctx, conn, "SELECT 1", false, false); err != nil {
		t.Fatal(err)
	}
	var ro, timeout string
	if err := conn.QueryRow(ctx, `SELECT current_setting('transaction_read_only'), current_setting('statement_timeout')`).Scan(&ro, &timeout); err != nil {
		t.Fatal(err)
	}
	if ro != "off" || timeout != "0" {
		t.Errorf("after runExplain: transaction_read_only = %s, statement_timeout = %s; want off and 0", ro, timeout)
	}
}
