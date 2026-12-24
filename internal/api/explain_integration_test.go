//go:build integration

package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func setupExplainConn(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, _ := setupExplainConnDSN(t)
	return conn
}

// setupExplainConnDSN also returns the superuser DSN, for tests that open
// further connections.
func setupExplainConnDSN(t *testing.T) (*pgx.Conn, string) {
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
	return conn, dsn
}

// monitorConn creates the role "mon" with what the README grants a monitoring
// role, plus SELECT on the test table, and connects as it.
func monitorConn(t *testing.T, admin *pgx.Conn, dsn string) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	if _, err := admin.Exec(ctx, `CREATE ROLE mon LOGIN PASSWORD 'mon';
		GRANT pg_monitor, pg_signal_backend TO mon;
		GRANT SELECT ON ALL TABLES IN SCHEMA public TO mon`); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.User, cfg.Password = "mon", "mon"
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect as mon: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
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
		{"SELECT * FROM important ORDER BY random() LIMIT 2;", true, false},
		{"SELECT a.id, b.id FROM important a JOIN important b USING (id) -- same column name twice", true, false},
		{"SELECT count(*), now(), clock_timestamp() FROM pg_stat_activity", true, false},
		{"SELECT * FROM pg_locks", true, false},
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
// executed. The side-effect check refuses most of them first (a data-modifying
// CTE cannot sit inside the probe view, nextval is VOLATILE); the READ ONLY
// transaction refuses the rest.
func TestRunExplain_WritesAreRefused(t *testing.T) {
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
		if _, err := runExplain(ctx, conn, query, true, false); err == nil {
			t.Errorf("%q: err = nil, want a refusal", query)
		}
	}
	if n := importantCount(t, conn); n != 5 {
		t.Errorf("rows in important = %d, want 5", n)
	}
}

// The READ ONLY transaction on its own, without the side-effect check in
// front of it: it is still what stops a write the check does not look for.
func TestExplainReadOnlyTransactionRefusesWrites(t *testing.T) {
	conn := setupExplainConn(t)
	ctx := context.Background()
	for _, query := range []string{
		"WITH d AS (DELETE FROM important WHERE id = 2 RETURNING id) SELECT * FROM d",
		"SELECT nextval('s')",
		"SELECT * FROM important FOR UPDATE",
	} {
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(ctx, "EXPLAIN (ANALYZE) "+query)
		_ = tx.Rollback(ctx)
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

// Objects with side effects that exist on the server before /explain is used.
const explainSideEffectFixtures = `
	CREATE TABLE touched (n int);
	CREATE FUNCTION touch() RETURNS int LANGUAGE sql VOLATILE AS 'SELECT 1';
	CREATE FUNCTION touch_op(int, int) RETURNS boolean LANGUAGE sql VOLATILE AS 'SELECT true';
	CREATE OPERATOR === (LEFTARG = int, RIGHTARG = int, FUNCTION = touch_op);
	CREATE FUNCTION touch_trans(int, int) RETURNS int LANGUAGE sql VOLATILE AS 'SELECT $2';
	CREATE AGGREGATE touch_agg(int) (SFUNC = touch_trans, STYPE = int);
	CREATE VIEW v_touch AS SELECT touch() AS t;
	CREATE VIEW v_outer AS SELECT * FROM v_touch`

// EXPLAIN ANALYZE must not run a query that reaches a VOLATILE function. The
// READ ONLY transaction does not stop pg_terminate_backend: this test fails
// with the victim connection closed if the check is removed.
func TestRunExplain_AnalyzeRefusesVolatileFunctions(t *testing.T) {
	admin, dsn := setupExplainConnDSN(t)
	ctx := context.Background()
	if _, err := admin.Exec(ctx, explainSideEffectFixtures); err != nil {
		t.Fatal(err)
	}
	conn := monitorConn(t, admin, dsn)

	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.User, cfg.Password = "mon", "mon"
	victim, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = victim.Close(ctx) }()
	var victimPID uint32
	if err := victim.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&victimPID); err != nil {
		t.Fatal(err)
	}
	terminate := fmt.Sprintf("pg_terminate_backend(%d)", victimPID)

	for _, tt := range []struct {
		query string
		want  string // function named in the refusal
	}{
		{"SELECT " + terminate, "pg_terminate_backend"},
		{"SELECT PG_CATALOG.\"pg_terminate_backend\" /* c */ (" + fmt.Sprint(victimPID) + ")", "pg_terminate_backend"},
		{`SELECT U&"pg\005fterminate\005fbackend"(` + fmt.Sprint(victimPID) + `)`, "pg_terminate_backend"},
		{"SELECT 1 FROM important WHERE " + terminate, "pg_terminate_backend"},
		{"SELECT 1 FROM important LIMIT (SELECT " + terminate + "::int)", "pg_terminate_backend"},
		{"SELECT id FROM important ORDER BY " + terminate, "pg_terminate_backend"},
		{"WITH unused AS (SELECT " + terminate + ") SELECT 1", "pg_terminate_backend"},
		{"WITH x AS MATERIALIZED (SELECT " + terminate + ") SELECT * FROM x", "pg_terminate_backend"},
		{"SELECT * FROM " + terminate, "pg_terminate_backend"},
		{"SELECT 1 UNION ALL SELECT " + terminate + "::int", "pg_terminate_backend"},
		{"VALUES (" + terminate + ")", "pg_terminate_backend"},
		{"SELECT pg_reload_conf() -- trailing comment", "pg_reload_conf"},
		{"SELECT pg_reload_conf();", "pg_reload_conf"},
		{"SELECT pg_read_file('PG_VERSION')", "pg_read_file"},
		{"SELECT pg_sleep(0)", "pg_sleep"},
		{"SELECT touch()", "touch()"},
		{"SELECT 1 === 2", "touch_op"},
		{"SELECT touch_agg(id) FROM important", "touch_trans"},
		{"SELECT * FROM v_touch", "touch()"},
		{"SELECT * FROM v_outer", "touch()"},
	} {
		_, err := runExplain(ctx, conn, tt.query, true, false)
		var volatile *explainVolatileError
		if !errors.As(err, &volatile) {
			t.Errorf("%q: err = %v, want a volatile-function refusal", tt.query, err)
			continue
		}
		if !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: refusal %q does not name %s", tt.query, err, tt.want)
		}
	}

	var alive int
	if err := victim.QueryRow(ctx, `SELECT 1`).Scan(&alive); err != nil {
		t.Errorf("victim connection was terminated: %v", err)
	}

	// Without ANALYZE nothing is executed, so the plan is still available.
	if _, err := runExplain(ctx, conn, "SELECT "+terminate, false, false); err != nil {
		t.Errorf("plain EXPLAIN of a volatile call: %v", err)
	}
	if err := victim.QueryRow(ctx, `SELECT 1`).Scan(&alive); err != nil {
		t.Errorf("victim connection was terminated by plain EXPLAIN: %v", err)
	}
}

// The probe runs in a read-write transaction, so text that closes the
// wrapping parenthesis must not get a second statement executed there.
func TestRunExplain_ProbeCannotBeEscaped(t *testing.T) {
	admin, dsn := setupExplainConnDSN(t)
	ctx := context.Background()
	if _, err := admin.Exec(ctx, `GRANT ALL ON important TO PUBLIC`); err != nil {
		t.Fatal(err)
	}
	conn := monitorConn(t, admin, dsn)
	for _, query := range []string{
		"SELECT 1) AS q; DELETE FROM important; COMMIT; SELECT 1 FROM (SELECT 1",
		"SELECT 1) AS q; DELETE FROM important; COMMIT; --",
		"SELECT 1\n) AS q, (DELETE FROM important RETURNING 1",
		"SELECT 1 /*",
		"SELECT 1 --\n) AS q; DELETE FROM important; COMMIT",
	} {
		if _, err := runExplain(ctx, conn, query, true, false); err == nil {
			t.Errorf("%q: err = nil, want an error", query)
		}
	}
	if n := importantCount(t, admin); n != 5 {
		t.Errorf("rows in important = %d, want 5", n)
	}
	var status string
	var views int
	if err := conn.QueryRow(ctx, `SELECT current_setting('transaction_read_only'),
		(SELECT count(*) FROM pg_class WHERE relname = $1)`, explainProbeView).Scan(&status, &views); err != nil {
		t.Fatal(err)
	}
	if status != "off" || views != 0 {
		t.Errorf("after the probe: transaction_read_only = %s, probe views = %d; want off and 0", status, views)
	}
}

// A role without TEMP on the database cannot create the probe view; the name
// check takes over. A standby takes the same path.
func TestRunExplain_NameCheckWithoutTempPrivilege(t *testing.T) {
	admin, dsn := setupExplainConnDSN(t)
	ctx := context.Background()
	if _, err := admin.Exec(ctx, explainSideEffectFixtures+`; REVOKE TEMPORARY ON DATABASE app FROM PUBLIC`); err != nil {
		t.Fatal(err)
	}
	conn := monitorConn(t, admin, dsn)

	for _, query := range []string{
		"SELECT pg_reload_conf()",
		`SELECT "pg_reload_conf"()`,
		`SELECT U&"pg\005freload\005fconf"()`,
		"SELECT touch()",
		"SELECT 1 FROM important LIMIT (SELECT pg_sleep(0)::text::int)",
	} {
		_, err := runExplain(ctx, conn, query, true, false)
		var volatile *explainVolatileError
		if !errors.As(err, &volatile) {
			t.Errorf("%q: err = %v, want a volatile-function refusal", query, err)
		}
	}
	for _, query := range []string{
		"SELECT * FROM important WHERE id = 2",
		"SELECT count(*), now() FROM pg_stat_activity",
		"SELECT * FROM important TABLESAMPLE SYSTEM (50) ORDER BY random()",
	} {
		if _, err := runExplain(ctx, conn, query, true, false); err != nil {
			t.Errorf("%q: %v", query, err)
		}
	}
}
