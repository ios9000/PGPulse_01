package api

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// explainProbeView is the temporary view the side-effect check creates and
// rolls back. It lives in the session's pg_temp schema.
const explainProbeView = "pgpulse_explain_probe"

// explainHarmlessVolatile are pg_catalog functions PostgreSQL marks VOLATILE
// only because their result changes from call to call. They change nothing,
// so EXPLAIN ANALYZE may call them.
var explainHarmlessVolatile = []string{
	"random", "random_normal", "clock_timestamp", "timeofday", "gen_random_uuid", "uuidv4", "uuidv7",
}

// explainVolatileError reports that EXPLAIN ANALYZE was refused because the
// query would call VOLATILE functions.
type explainVolatileError struct {
	Functions []string
}

func (e *explainVolatileError) Error() string {
	return fmt.Sprintf("EXPLAIN ANALYZE would execute functions that can have side effects (%s); "+
		"run the query without analyze or remove the call", strings.Join(e.Functions, ", "))
}

// explainFunctionsSQL lists the VOLATILE functions the probe view can reach.
// It reads the view's stored parse tree (pg_rewrite.ev_action), not pg_depend,
// because pg_depend holds no rows for built-in functions. It follows views the
// query selects from, except system views, and resolves operators and
// aggregates to the functions behind them.
const explainFunctionsSQL = `
WITH RECURSIVE rels(oid) AS (
    SELECT ('pg_temp.' || @view)::regclass::oid
    UNION
    SELECT c.oid
    FROM rels
    JOIN pg_catalog.pg_rewrite r ON r.ev_class = rels.oid
    CROSS JOIN LATERAL regexp_matches(r.ev_action::text, ':relid (\d+)', 'g') AS m
    JOIN pg_catalog.pg_class c ON c.oid = m[1]::oid AND c.relkind = 'v'
    JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
),
trees AS (
    SELECT r.ev_action::text AS tree
    FROM rels JOIN pg_catalog.pg_rewrite r ON r.ev_class = rels.oid
),
direct(fn) AS (
    SELECT m[1]::oid
    FROM trees CROSS JOIN LATERAL regexp_matches(tree, ':(?:funcid|aggfnoid|winfnoid) (\d+)', 'g') AS m
),
operators(op) AS (
    SELECT m[1]::oid
    FROM trees CROSS JOIN LATERAL regexp_matches(tree, ':(?:opno|eqop|sortop) (\d+)', 'g') AS m
    UNION
    SELECT o::oid
    FROM trees
    CROSS JOIN LATERAL regexp_matches(tree, ':opnos \(o ([0-9 ]+)\)', 'g') AS m
    CROSS JOIN LATERAL regexp_split_to_table(m[1], ' ') AS o
),
aggregates(fn) AS (
    SELECT f::oid
    FROM direct
    JOIN pg_catalog.pg_aggregate a ON a.aggfnoid = direct.fn
    CROSS JOIN LATERAL unnest(ARRAY[a.aggtransfn, a.aggfinalfn, a.aggcombinefn, a.aggserialfn,
        a.aggdeserialfn, a.aggmtransfn, a.aggminvtransfn, a.aggmfinalfn]::oid[]) AS f
),
fns(fn) AS (
    SELECT fn FROM direct
    UNION
    SELECT fn FROM aggregates
    UNION
    SELECT o.oprcode::oid FROM operators JOIN pg_catalog.pg_operator o ON o.oid = operators.op
)
SELECT p.oid::regprocedure::text
FROM fns
JOIN pg_catalog.pg_proc p ON p.oid = fns.fn
JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
WHERE p.provolatile = 'v'
  AND NOT (n.nspname = 'pg_catalog' AND p.proname = ANY(@harmless::text[]))
ORDER BY 1`

// explainVolatileNamesSQL lists the names of every VOLATILE function a query
// could call, for the name check. Handlers and functions with an "internal"
// argument cannot be called from SQL and are left out.
const explainVolatileNamesSQL = `
SELECT DISTINCT p.proname::text
FROM pg_catalog.pg_proc p
JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
WHERE p.provolatile = 'v'
  AND p.prokind <> 'p'
  AND NOT (n.nspname = 'pg_catalog' AND p.proname = ANY(@harmless::text[]))
  AND p.prorettype NOT IN ('tsm_handler'::regtype, 'index_am_handler'::regtype, 'table_am_handler'::regtype,
      'fdw_handler'::regtype, 'language_handler'::regtype, 'trigger'::regtype, 'event_trigger'::regtype)
  AND NOT ('internal'::regtype = ANY(p.proargtypes::oid[]))
ORDER BY 1`

// checkExplainSideEffects refuses a query that EXPLAIN ANALYZE must not run
// because executing it would call a VOLATILE function. PostgreSQL requires
// every function with side effects to be VOLATILE, so this covers
// pg_terminate_backend, pg_reload_conf, pg_read_file, dblink and the like,
// which a READ ONLY transaction does not stop.
//
// The check lets PostgreSQL parse the query: in a transaction that is rolled
// back it creates a temporary view over the query, which parses but neither
// plans nor executes it, and reads the functions out of the stored parse tree.
// A standby, or a role without TEMP on the database, cannot create the view;
// there the check falls back to explainVolatileNamesIn.
//
// What it cannot see: a function that is declared STABLE or IMMUTABLE and has
// side effects anyway, and calls made inside another function's body, by a
// row-level security policy or by a type's input/output function. Those need
// an object that already exists on the server; /explain cannot create one.
func checkExplainSideEffects(ctx context.Context, conn *pgx.Conn, query string) error {
	var inRecovery, canTemp bool
	err := conn.QueryRow(ctx,
		`SELECT pg_is_in_recovery(), has_database_privilege(current_database(), 'TEMP')`).Scan(&inRecovery, &canTemp)
	if err != nil {
		return fmt.Errorf("side-effect check: %w", err)
	}

	var found []string
	if inRecovery || !canTemp {
		found, err = explainVolatileByName(ctx, conn, query)
	} else {
		found, err = explainVolatileByProbe(ctx, conn, query)
	}
	if err != nil {
		return err
	}
	if len(found) > 0 {
		return &explainVolatileError{Functions: found}
	}
	return nil
}

// explainVolatileByProbe returns the VOLATILE functions query reaches, found
// through a temporary view that is rolled back.
func explainVolatileByProbe(ctx context.Context, conn *pgx.Conn, query string) ([]string, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("side-effect check: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '30s'"); err != nil {
		return nil, fmt.Errorf("side-effect check: set statement_timeout: %w", err)
	}
	if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '5s'"); err != nil {
		return nil, fmt.Errorf("side-effect check: set lock_timeout: %w", err)
	}

	// The query text cannot be a bind parameter. It goes inside parentheses,
	// so only a complete, balanced query parses, and the line breaks keep a
	// trailing "--" comment from swallowing the closing parenthesis.
	//
	// It is sent with Query, not Exec: pgx sends an Exec without arguments
	// over the simple protocol, where "SELECT 1) AS q; COMMIT; ..." would run
	// every statement in this read-write transaction. Query always uses the
	// extended protocol, which accepts one statement only.
	body := strings.TrimRight(query, " \t\r\n\f;")
	probeSQL := fmt.Sprintf("CREATE TEMPORARY VIEW %s AS SELECT 1 AS probe FROM (\n%s\n) AS pgpulse_explain_query",
		explainProbeView, body)
	probe, err := tx.Query(ctx, probeSQL)
	if err != nil {
		return nil, fmt.Errorf("side-effect check: %w", err)
	}
	probe.Close()
	if err := probe.Err(); err != nil {
		return nil, fmt.Errorf("side-effect check: %w", err)
	}

	rows, err := tx.Query(ctx, explainFunctionsSQL,
		pgx.NamedArgs{"view": explainProbeView, "harmless": explainHarmlessVolatile})
	if err != nil {
		return nil, fmt.Errorf("side-effect check: list functions: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("side-effect check: list functions: %w", err)
	}
	return found, nil
}

// explainVolatileByName returns the VOLATILE functions whose name appears in
// query. It is the fallback where the probe view cannot be created.
func explainVolatileByName(ctx context.Context, conn *pgx.Conn, query string) ([]string, error) {
	rows, err := conn.Query(ctx, explainVolatileNamesSQL, pgx.NamedArgs{"harmless": explainHarmlessVolatile})
	if err != nil {
		return nil, fmt.Errorf("side-effect check: list volatile functions: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("side-effect check: list volatile functions: %w", err)
	}
	return explainVolatileNamesIn(query, names), nil
}

// explainVolatileNamesIn returns the entries of names that occur in query as
// a whole word, compared without case. It looks at the raw text, string
// literals and comments included, so it refuses more than it has to: a column
// or a string that carries a volatile function's name is enough. That is the
// price of not depending on a SQL lexer. A Unicode-escaped identifier
// (U&"...") can spell a name without containing it, so any is refused.
//
// Unlike the probe it does not see functions behind operators, casts or views.
func explainVolatileNamesIn(query string, names []string) []string {
	q := strings.ToLower(query)
	var found []string
	if strings.Contains(q, `u&"`) {
		found = append(found, `Unicode-escaped identifier (U&"...")`)
	}
	for _, name := range names {
		if name != "" && containsWord(q, strings.ToLower(name)) {
			found = append(found, name)
		}
	}
	sort.Strings(found)
	return found
}

// containsWord reports whether word occurs in s with no identifier character
// directly before or after it.
func containsWord(s, word string) bool {
	for from := 0; ; {
		i := strings.Index(s[from:], word)
		if i < 0 {
			return false
		}
		start := from + i
		end := start + len(word)
		if (start == 0 || !isIdentByte(s[start-1])) && (end == len(s) || !isIdentByte(s[end])) {
			return true
		}
		from = start + 1
	}
}

func isIdentByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '$'
}
