//go:build integration

package rca_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/ios9000/PGPulse_01/internal/rca"
	"github.com/ios9000/PGPulse_01/internal/storage"
)

// Cleanup deletes incidents created before the retention period and keeps the rest.
func TestPGIncidentStore_Cleanup(t *testing.T) {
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

	store := rca.NewPGIncidentStore(pool)
	day := 24 * time.Hour
	now := time.Now()
	create := func(age time.Duration) int64 {
		t.Helper()
		at := now.Add(-age)
		id, err := store.Create(ctx, &rca.Incident{
			InstanceID:     "inst",
			TriggerMetric:  "pg.connections.utilization_pct",
			TriggerValue:   95,
			TriggerTime:    at,
			TriggerKind:    "manual",
			AnalysisWindow: rca.TimeWindow{From: at.Add(-30 * time.Minute), To: at},
			Summary:        "test",
			CreatedAt:      at,
		})
		if err != nil {
			t.Fatalf("create incident: %v", err)
		}
		return id
	}
	oldID := create(100 * day)
	recentID := create(10 * day)

	deleted, err := store.Cleanup(ctx, 90*day)
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if deleted != 1 {
		t.Errorf("deleted = %d, want 1", deleted)
	}
	if inc, err := store.Get(ctx, oldID); err == nil && inc != nil {
		t.Errorf("incident %d older than the retention period still exists", oldID)
	}
	if inc, err := store.Get(ctx, recentID); err != nil || inc == nil {
		t.Errorf("incident %d inside the retention period was deleted: %v", recentID, err)
	}
}
