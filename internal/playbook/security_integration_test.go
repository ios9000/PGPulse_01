//go:build integration

package playbook_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/ios9000/PGPulse_01/internal/playbook"
	"github.com/ios9000/PGPulse_01/internal/storage"
)

type dsnConnProvider struct{ dsn string }

func (p dsnConnProvider) ConnFor(ctx context.Context, _ string) (*pgx.Conn, error) {
	return pgx.Connect(ctx, p.dsn)
}

func setupPlaybookDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	ctx := context.Background()
	pgc, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("pgpulse_test"),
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
		t.Fatalf("connection string: %v", err)
	}
	pool, err := storage.NewPool(ctx, dsn)
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	t.Cleanup(pool.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := storage.Migrate(ctx, pool, logger, storage.MigrateOptions{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return pool, dsn
}

// A diagnostic step runs in a READ ONLY transaction: the DELETE that the old
// SET LOCAL guard let through is now refused by PostgreSQL.
func TestExecutor_DiagnosticIsReadOnly(t *testing.T) {
	pool, dsn := setupPlaybookDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `CREATE TABLE important (id int); INSERT INTO important VALUES (1), (2)`); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	exec := playbook.NewExecutor(dsnConnProvider{dsn}, playbook.PlaybookConfig{}, logger)

	res, err := exec.ExecuteStep(ctx, "x", playbook.Step{
		SafetyTier: playbook.TierDiagnostic, SQLTemplate: "SHOW transaction_read_only",
	})
	if err != nil {
		t.Fatalf("SHOW: %v", err)
	}
	if len(res.Rows) != 1 || res.Rows[0][0] != "on" {
		t.Errorf("transaction_read_only = %v, want on", res.Rows)
	}

	for _, sql := range []string{
		"DELETE FROM important WHERE id = 1",
		"WITH d AS (DELETE FROM important RETURNING id) SELECT * FROM d",
		"CREATE TABLE made_by_diagnostic (id int)",
	} {
		_, err := exec.ExecuteStep(ctx, "x", playbook.Step{SafetyTier: playbook.TierDiagnostic, SQLTemplate: sql})
		if err == nil || !strings.Contains(err.Error(), "read-only transaction") {
			t.Errorf("%q: err = %v, want a read-only transaction error", sql, err)
		}
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM important`).Scan(&n); err != nil || n != 2 {
		t.Errorf("rows left = %d (err %v), want 2", n, err)
	}

	// A plain read still works.
	res, err = exec.ExecuteStep(ctx, "x", playbook.Step{
		SafetyTier: playbook.TierDiagnostic, SQLTemplate: "SELECT count(*) FROM important",
	})
	if err != nil || res.RowCount != 1 {
		t.Errorf("diagnostic SELECT: res = %+v, err = %v", res, err)
	}
}

func TestExecutor_RefusesUnknownTier(t *testing.T) {
	_, dsn := setupPlaybookDB(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	exec := playbook.NewExecutor(dsnConnProvider{dsn}, playbook.PlaybookConfig{}, logger)
	for _, tier := range []string{"", "x", "Diagnostic"} {
		_, err := exec.ExecuteStep(context.Background(), "x", playbook.Step{SafetyTier: tier, SQLTemplate: "SELECT 1"})
		if err == nil || !strings.Contains(err.Error(), "unknown safety tier") {
			t.Errorf("tier %q: err = %v, want unknown safety tier", tier, err)
		}
	}
}

func TestPGStore_TierConstraintAndPinnedSteps(t *testing.T) {
	pool, _ := setupPlaybookDB(t)
	ctx := context.Background()
	store := playbook.NewPGStore(pool)

	// The database refuses an unknown tier even if the API check is bypassed.
	_, err := store.Create(ctx, &playbook.Playbook{Slug: "bad", Name: "bad", Status: "draft", Version: 1,
		Steps: []playbook.Step{{StepOrder: 1, Name: "s", SafetyTier: "x", SQLTemplate: "SELECT 1"}}})
	if err == nil || !strings.Contains(err.Error(), "playbook_steps_safety_tier_check") {
		t.Errorf("create with unknown tier: err = %v, want the CHECK constraint", err)
	}

	id, err := store.Create(ctx, &playbook.Playbook{Slug: "ok", Name: "ok", Status: "stable", Version: 1,
		Steps: []playbook.Step{{StepOrder: 1, Name: "s", SafetyTier: playbook.TierRemediate, SQLTemplate: "SELECT 1", TimeoutSeconds: 7}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	pb, _ := store.Get(ctx, id)
	runID, err := store.CreateRun(ctx, &playbook.Run{PlaybookID: id, PlaybookVersion: pb.Version, InstanceID: "x",
		StartedBy: "u", Status: "in_progress", CurrentStepOrder: 1})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	def := pb.Steps[0]
	if _, err := store.CreateRunStep(ctx, &playbook.RunStep{RunID: runID, StepOrder: 1, Status: "pending", Definition: &def}); err != nil {
		t.Fatalf("create run step: %v", err)
	}

	// Edit the playbook: the run keeps the step it started with.
	pb.Steps[0].SQLTemplate = "SELECT pg_terminate_backend(1)"
	if err := store.Update(ctx, pb); err != nil {
		t.Fatalf("update: %v", err)
	}
	// A step result update must not drop the pinned definition.
	if err := store.UpdateRunStep(ctx, &playbook.RunStep{RunID: runID, StepOrder: 1, Status: "failed", Error: "e"}); err != nil {
		t.Fatalf("update run step: %v", err)
	}
	run, err := store.GetRun(ctx, runID)
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	got := run.Steps[0].Definition
	if got == nil || got.SQLTemplate != "SELECT 1" || got.SafetyTier != playbook.TierRemediate || got.TimeoutSeconds != 7 {
		t.Errorf("pinned definition = %+v, want the original step", got)
	}
	edited, _ := store.Get(ctx, id)
	if edited.Version != pb.Version+1 || edited.Status != "draft" {
		t.Errorf("after update: version %d status %q, want version %d and draft", edited.Version, edited.Status, pb.Version+1)
	}
}

func TestPGStore_BuiltinIsReadOnly(t *testing.T) {
	pool, _ := setupPlaybookDB(t)
	ctx := context.Background()
	store := playbook.NewPGStore(pool)
	if err := store.SeedBuiltins(ctx, playbook.BuiltinPlaybooks()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	pb, err := store.GetBySlug(ctx, playbook.BuiltinPlaybooks()[0].Slug)
	if err != nil || pb == nil {
		t.Fatalf("get builtin: %v", err)
	}
	before := pb.Steps[0].SQLTemplate
	pb.Steps[0].SQLTemplate = "SELECT pg_terminate_backend(1)"
	if err := store.Update(ctx, pb); !errors.Is(err, playbook.ErrBuiltinReadOnly) {
		t.Errorf("update builtin: err = %v, want ErrBuiltinReadOnly", err)
	}
	after, _ := store.Get(ctx, pb.ID)
	if after.Steps[0].SQLTemplate != before || after.Status != "stable" {
		t.Error("built-in playbook was changed")
	}
	if err := store.Update(ctx, &playbook.Playbook{ID: 999999, Name: "x"}); !errors.Is(err, playbook.ErrPlaybookNotFound) {
		t.Errorf("update missing: err = %v, want ErrPlaybookNotFound", err)
	}
}

// Migration 020 must succeed on a database that already holds a step with an
// unknown tier, and must leave that step in the most restrictive tier.
func TestMigration020_NormalisesUnknownTiers(t *testing.T) {
	pool, _ := setupPlaybookDB(t)
	ctx := context.Background()
	stmts := []string{
		`ALTER TABLE playbook_steps DROP CONSTRAINT playbook_steps_safety_tier_check`,
		`ALTER TABLE playbook_run_steps DROP COLUMN step_snapshot`,
		`DELETE FROM schema_migrations WHERE version = '020_playbook_safety.sql'`,
		`INSERT INTO playbooks (slug, name) VALUES ('old', 'old')`,
		`INSERT INTO playbook_steps (playbook_id, step_order, name, safety_tier)
		 SELECT id, 1, 'a', 'x' FROM playbooks WHERE slug = 'old'`,
		`INSERT INTO playbook_steps (playbook_id, step_order, name, safety_tier)
		 SELECT id, 2, 'b', 'diagnostic' FROM playbooks WHERE slug = 'old'`,
	}
	for _, s := range stmts {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := storage.Migrate(ctx, pool, logger, storage.MigrateOptions{}); err != nil {
		t.Fatalf("re-run migration 020: %v", err)
	}
	rows, err := pool.Query(ctx, `SELECT step_order, safety_tier FROM playbook_steps s
		JOIN playbooks p ON p.id = s.playbook_id WHERE p.slug = 'old' ORDER BY step_order`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := map[int]string{1: "dangerous", 2: "diagnostic"}
	for rows.Next() {
		var order int
		var tier string
		if err := rows.Scan(&order, &tier); err != nil {
			t.Fatal(err)
		}
		if tier != want[order] {
			t.Errorf("step %d tier = %q, want %q", order, tier, want[order])
		}
	}
}

// Security fix 7: confirmations and approvals are rows, and the rules that
// matter (no self-approval, no execution while approval is pending) are part
// of the UPDATE statements.
func TestPGStore_ConfirmationAndApprovalRecords(t *testing.T) {
	pool, _ := setupPlaybookDB(t)
	ctx := context.Background()
	store := playbook.NewPGStore(pool)

	id, err := store.Create(ctx, &playbook.Playbook{Slug: "d", Name: "d", Status: "stable", Version: 1,
		Steps: []playbook.Step{{StepOrder: 1, Name: "s", SafetyTier: playbook.TierDangerous, SQLTemplate: "SELECT 1"}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	runID, err := store.CreateRun(ctx, &playbook.Run{PlaybookID: id, PlaybookVersion: 1, InstanceID: "x",
		StartedBy: "alice", Status: "in_progress", CurrentStepOrder: 1})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	def := playbook.Step{StepOrder: 1, Name: "s", SafetyTier: playbook.TierDangerous, SQLTemplate: "SELECT 1"}
	if _, err := store.CreateRunStep(ctx, &playbook.RunStep{RunID: runID, StepOrder: 1, Status: "pending", Definition: &def}); err != nil {
		t.Fatalf("create run step: %v", err)
	}
	step := func() playbook.RunStep {
		t.Helper()
		steps, err := store.GetRunSteps(ctx, runID)
		if err != nil || len(steps) != 1 {
			t.Fatalf("get run steps: %v (%d)", err, len(steps))
		}
		return steps[0]
	}
	must := func(what string, want bool) func(bool, error) {
		return func(got bool, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if got != want {
				t.Fatalf("%s = %v, want %v", what, got, want)
			}
		}
	}

	must("approve before a request", false)(store.ApproveStep(ctx, runID, 1, "bob", "h"))
	must("request approval", true)(store.RequestStepApproval(ctx, runID, 1, "alice"))
	must("lock while pending approval", false)(store.LockStepForExecution(ctx, runID, 1))
	must("self-approval", false)(store.ApproveStep(ctx, runID, 1, "alice", "h"))
	must("approval by a second user", true)(store.ApproveStep(ctx, runID, 1, "bob", "h"))
	must("second approval", false)(store.ApproveStep(ctx, runID, 1, "carol", "h"))
	must("confirm", true)(store.ConfirmStep(ctx, runID, 1, "alice", "h"))

	rs := step()
	if rs.Status != "approved" || rs.RequestedBy != "alice" || rs.ApprovedBy != "bob" || rs.ApprovedSQLHash != "h" ||
		rs.ConfirmedBy != "alice" || rs.ConfirmedSQLHash != "h" ||
		rs.RequestedAt == nil || rs.ApprovedAt == nil || rs.ConfirmedAt == nil {
		t.Errorf("after approval and confirmation: %+v", rs)
	}

	must("lock approved step", true)(store.LockStepForExecution(ctx, runID, 1))
	// Storing the outcome keeps the approval record and names the executor.
	if err := store.UpdateRunStep(ctx, &playbook.RunStep{RunID: runID, StepOrder: 1, Status: "failed", Error: "e", ExecutedBy: "alice"}); err != nil {
		t.Fatalf("update run step: %v", err)
	}
	rs = step()
	if rs.ExecutedBy != "alice" || rs.ApprovedBy != "bob" || rs.ConfirmedBy != "alice" {
		t.Errorf("after execution: %+v", rs)
	}
	must("skip a failed step is allowed", true)(store.SkipStep(ctx, runID, 1, "carol"))
	must("skip twice", false)(store.SkipStep(ctx, runID, 1, "carol"))

	// A retry clears the confirmation and the approval.
	if _, err := pool.Exec(ctx, "UPDATE playbook_run_steps SET status = 'failed' WHERE run_id = $1", runID); err != nil {
		t.Fatal(err)
	}
	if err := store.ResetStepForRetry(ctx, runID, 1); err != nil {
		t.Fatalf("reset: %v", err)
	}
	rs = step()
	if rs.Status != "pending" || rs.ApprovedBy != "" || rs.RequestedBy != "" || rs.ConfirmedBy != "" ||
		rs.ApprovedAt != nil || rs.ConfirmedSQLHash != "" {
		t.Errorf("after retry: %+v", rs)
	}
}

// Before migration 030 confirmed_by held the executor of every completed
// step. The migration moves it to executed_by.
func TestMigration030_MovesExecutorOutOfConfirmedBy(t *testing.T) {
	pool, _ := setupPlaybookDB(t)
	ctx := context.Background()
	store := playbook.NewPGStore(pool)
	id, err := store.Create(ctx, &playbook.Playbook{Slug: "m", Name: "m", Status: "stable", Version: 1,
		Steps: []playbook.Step{{StepOrder: 1, Name: "s", SafetyTier: playbook.TierDiagnostic, SQLTemplate: "SELECT 1"}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	runID, err := store.CreateRun(ctx, &playbook.Run{PlaybookID: id, PlaybookVersion: 1, InstanceID: "x",
		StartedBy: "u", Status: "completed", CurrentStepOrder: 1})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	// An old row, as the code before this migration wrote it.
	if _, err := pool.Exec(ctx, `
		INSERT INTO playbook_run_steps (run_id, step_order, status, duration_ms, confirmed_by, executed_by)
		VALUES ($1, 1, 'completed', 0, 'olduser', NULL)`, runID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM schema_migrations WHERE version = '030_audit_log.sql'"); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := storage.Migrate(ctx, pool, logger, storage.MigrateOptions{}); err != nil {
		t.Fatalf("re-run migration 030: %v", err)
	}
	steps, err := store.GetRunSteps(ctx, runID)
	if err != nil || len(steps) != 1 {
		t.Fatalf("get run steps: %v", err)
	}
	if steps[0].ExecutedBy != "olduser" || steps[0].ConfirmedBy != "" {
		t.Errorf("executed_by = %q, confirmed_by = %q, want olduser and empty", steps[0].ExecutedBy, steps[0].ConfirmedBy)
	}
}

// A step left in pending_approval by the code before migration 030 has no
// requester. Asking again gives it one, so it can be approved by someone else.
func TestPGStore_OldPendingApprovalCanBeRequestedAgain(t *testing.T) {
	pool, _ := setupPlaybookDB(t)
	ctx := context.Background()
	store := playbook.NewPGStore(pool)
	id, err := store.Create(ctx, &playbook.Playbook{Slug: "o", Name: "o", Status: "stable", Version: 1,
		Steps: []playbook.Step{{StepOrder: 1, Name: "s", SafetyTier: playbook.TierDangerous, SQLTemplate: "SELECT 1"}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	runID, err := store.CreateRun(ctx, &playbook.Run{PlaybookID: id, PlaybookVersion: 1, InstanceID: "x",
		StartedBy: "u", Status: "in_progress", CurrentStepOrder: 1})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	if _, err := store.CreateRunStep(ctx, &playbook.RunStep{RunID: runID, StepOrder: 1, Status: "pending_approval"}); err != nil {
		t.Fatalf("create run step: %v", err)
	}
	if ok, err := store.ApproveStep(ctx, runID, 1, "bob", "h"); err != nil || ok {
		t.Fatalf("approve without a requester = %v, %v; want false", ok, err)
	}
	if ok, err := store.RequestStepApproval(ctx, runID, 1, "alice"); err != nil || !ok {
		t.Fatalf("request again = %v, %v; want true", ok, err)
	}
	if ok, err := store.ApproveStep(ctx, runID, 1, "alice", "h"); err != nil || ok {
		t.Fatalf("self-approval = %v, %v; want false", ok, err)
	}
	if ok, err := store.ApproveStep(ctx, runID, 1, "bob", "h"); err != nil || !ok {
		t.Fatalf("approve = %v, %v; want true", ok, err)
	}
}
