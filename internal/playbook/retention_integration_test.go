//go:build integration

package playbook_test

import (
	"context"
	"testing"
	"time"

	"github.com/ios9000/PGPulse_01/internal/playbook"
)

// CleanOldRuns deletes finished runs by completion time and unfinished runs by
// their last update, and removes their step records with them.
func TestPGStore_CleanOldRuns(t *testing.T) {
	pool, _ := setupPlaybookDB(t)
	ctx := context.Background()
	store := playbook.NewPGStore(pool)

	var playbookID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO playbooks (slug, name, description, status)
		VALUES ('retention-test', 'Retention test', '', 'stable') RETURNING id`).Scan(&playbookID); err != nil {
		t.Fatalf("insert playbook: %v", err)
	}

	day := 24 * time.Hour
	now := time.Now()
	insertRun := func(status string, updatedAgo time.Duration, completedAgo *time.Duration) int64 {
		t.Helper()
		var completedAt *time.Time
		if completedAgo != nil {
			ts := now.Add(-*completedAgo)
			completedAt = &ts
		}
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO playbook_runs
				(playbook_id, playbook_version, instance_id, started_by, status, started_at, updated_at, completed_at)
			VALUES ($1, 1, 'inst', 'tester', $2, $3, $3, $4) RETURNING id`,
			playbookID, status, now.Add(-updatedAgo), completedAt).Scan(&id); err != nil {
			t.Fatalf("insert run: %v", err)
		}
		if _, err := pool.Exec(ctx,
			`INSERT INTO playbook_run_steps (run_id, step_order) VALUES ($1, 1)`, id); err != nil {
			t.Fatalf("insert run step: %v", err)
		}
		return id
	}
	ago := func(d time.Duration) *time.Duration { return &d }

	oldDone := insertRun("completed", 100*day, ago(100*day))
	recentDone := insertRun("completed", 100*day, ago(10*day)) // started long ago, finished recently
	oldAbandoned := insertRun("in_progress", 100*day, nil)
	recentOpen := insertRun("in_progress", time.Hour, nil)

	deleted, err := store.CleanOldRuns(ctx, 90*day)
	if err != nil {
		t.Fatalf("CleanOldRuns: %v", err)
	}
	if deleted != 2 {
		t.Errorf("deleted = %d, want 2", deleted)
	}

	exists := func(table, column string, id int64) bool {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx,
			"SELECT count(*) FROM "+table+" WHERE "+column+" = $1", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	for id, want := range map[int64]bool{oldDone: false, recentDone: true, oldAbandoned: false, recentOpen: true} {
		if got := exists("playbook_runs", "id", id); got != want {
			t.Errorf("run %d exists = %v, want %v", id, got, want)
		}
		if got := exists("playbook_run_steps", "run_id", id); got != want {
			t.Errorf("steps of run %d exist = %v, want %v", id, got, want)
		}
	}
}
