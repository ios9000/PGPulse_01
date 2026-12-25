//go:build integration

package audit_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/ios9000/PGPulse_01/internal/audit"
	"github.com/ios9000/PGPulse_01/internal/storage"
)

func setupAuditDB(t *testing.T) *pgxpool.Pool {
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
	return pool
}

func TestPGStore_RecordAndList(t *testing.T) {
	pool := setupAuditDB(t)
	ctx := context.Background()
	store := audit.NewPGStore(pool)

	entries := []audit.Entry{
		{RequestID: "r1", Phase: audit.PhaseAttempt, UserID: 3, Username: "dba", Role: "dba",
			SourceIP: "10.0.0.5", Action: "POST /api/v1/instances/{id}/sessions/{pid}/terminate",
			Target: "/api/v1/instances/prod/sessions/42/terminate", InstanceID: "prod"},
		{RequestID: "r1", Phase: audit.PhaseDetail, UserID: 3, Username: "dba", Role: "dba",
			Action: "POST /api/v1/instances/{id}/sessions/{pid}/terminate", InstanceID: "prod",
			Summary: map[string]any{"usename": "app", "query": "SELECT 1"}},
		{RequestID: "r1", Phase: audit.PhaseResult, UserID: 3, Username: "dba", Role: "dba",
			Action: "POST /api/v1/instances/{id}/sessions/{pid}/terminate", InstanceID: "prod",
			Result: audit.ResultOK, HTTPStatus: 200},
		{RequestID: "r2", Phase: audit.PhaseResult, UserID: 1, Username: "root", Role: "super_admin",
			Action: "PUT /api/v1/auth/users/{id}/password", Result: audit.ResultError, HTTPStatus: 500, Error: "boom"},
	}
	for _, e := range entries {
		if err := store.Record(ctx, e); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}

	all, total, err := store.List(ctx, audit.ListOpts{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if total != 4 || len(all) != 4 {
		t.Fatalf("total = %d, len = %d, want 4", total, len(all))
	}
	if all[0].RequestID != "r2" || all[0].Error != "boom" || all[0].HTTPStatus != 500 {
		t.Errorf("newest entry = %+v, want r2 first", all[0])
	}
	if all[0].OccurredAt.IsZero() || time.Since(all[0].OccurredAt) > time.Minute {
		t.Errorf("occurred_at = %v", all[0].OccurredAt)
	}

	tests := []struct {
		name string
		opts audit.ListOpts
		want int
	}{
		{"by username", audit.ListOpts{Username: "dba"}, 3},
		{"by instance", audit.ListOpts{InstanceID: "prod"}, 3},
		{"by request", audit.ListOpts{RequestID: "r2"}, 1},
		{"by phase", audit.ListOpts{Phase: audit.PhaseDetail}, 1},
		{"by result", audit.ListOpts{Result: audit.ResultError}, 1},
		{"by action substring", audit.ListOpts{Action: "sessions"}, 3},
		{"action is not a pattern", audit.ListOpts{Action: "%"}, 0},
		{"future window", audit.ListOpts{From: time.Now().Add(time.Hour)}, 0},
		{"past window", audit.ListOpts{To: time.Now().Add(time.Hour)}, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, total, err := store.List(ctx, tt.opts)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if total != tt.want {
				t.Errorf("total = %d, want %d", total, tt.want)
			}
		})
	}

	page, total, err := store.List(ctx, audit.ListOpts{Limit: 1, Offset: 1, Username: "dba"})
	if err != nil || total != 3 || len(page) != 1 || page[0].Phase != audit.PhaseDetail {
		t.Fatalf("page = %+v, total = %d, err = %v", page, total, err)
	}
	if page[0].Summary["usename"] != "app" {
		t.Errorf("summary = %v", page[0].Summary)
	}
}

// The table is append-only for the application role: UPDATE, DELETE and
// TRUNCATE are refused by trigger.
func TestAuditLog_IsAppendOnly(t *testing.T) {
	pool := setupAuditDB(t)
	ctx := context.Background()
	store := audit.NewPGStore(pool)
	if err := store.Record(ctx, audit.Entry{Phase: audit.PhaseAttempt, Username: "dba", Action: "POST /x"}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	for _, stmt := range []string{
		"UPDATE audit_log SET username = 'someone-else'",
		"DELETE FROM audit_log",
		"TRUNCATE audit_log",
	} {
		_, err := pool.Exec(ctx, stmt)
		if err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: err = %v, want an append-only refusal", stmt, err)
		}
	}
	if _, total, _ := store.List(ctx, audit.ListOpts{}); total != 1 {
		t.Errorf("rows after the attempts = %d, want 1", total)
	}

	// Migration 030 replaces the table that no code ever wrote to.
	var exists bool
	if err := pool.QueryRow(ctx, "SELECT to_regclass('session_audit_log') IS NOT NULL").Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Error("session_audit_log still exists")
	}
}
