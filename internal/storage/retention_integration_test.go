//go:build integration

package storage

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/ios9000/PGPulse_01/internal/collector"
)

func setupRetentionDB(t *testing.T, image string, useTimescale bool) *PGStore {
	t.Helper()
	ctx := context.Background()

	pgc, err := postgres.Run(ctx, image,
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
		t.Fatalf("get connection string: %v", err)
	}
	pool, err := NewPool(ctx, dsn)
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := Migrate(ctx, pool, storageDiscardLogger(), MigrateOptions{UseTimescaleDB: useTimescale}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return NewPGStore(pool, storageDiscardLogger())
}

// seedDaily writes pointsPerDay metric points for each of the last days days,
// at noon-relative offsets so every point is clearly on one side of a cutoff.
func seedDaily(t *testing.T, s *PGStore, now time.Time, days, pointsPerDay int) {
	t.Helper()
	var points []collector.MetricPoint
	for d := 0; d < days; d++ {
		for i := 0; i < pointsPerDay; i++ {
			points = append(points, collector.MetricPoint{
				InstanceID: "inst-1",
				Metric:     "pg.test.metric",
				Value:      float64(i),
				Labels:     map[string]string{"n": "x"},
				Timestamp:  now.AddDate(0, 0, -d).Add(-12 * time.Hour),
			})
		}
	}
	if err := s.Write(context.Background(), points); err != nil {
		t.Fatalf("seed metrics: %v", err)
	}
}

func countMetrics(t *testing.T, pool *pgxpool.Pool, where string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM metrics "+where, args...).Scan(&n); err != nil {
		t.Fatalf("count metrics: %v", err)
	}
	return n
}

func TestDeleteOlderThan_PlainPostgres(t *testing.T) {
	s := setupRetentionDB(t, "postgres:16-alpine", false)
	ctx := context.Background()
	now := time.Now()

	// 40 days x 10 points; days 0..29 (300 points) are inside a 30-day window.
	seedDaily(t, s, now, 40, 10)
	cutoff := now.AddDate(0, 0, -30)

	// A batch smaller than the backlog must still clear all of it.
	var total int64
	for {
		n, err := s.deleteMetricBatch(ctx, cutoff, 7)
		if err != nil {
			t.Fatalf("deleteMetricBatch: %v", err)
		}
		total += n
		if n < 7 {
			break
		}
	}
	if total != 100 {
		t.Errorf("batched delete removed %d rows, want 100", total)
	}

	res, err := s.DeleteOlderThan(ctx, cutoff)
	if err != nil {
		t.Fatalf("DeleteOlderThan: %v", err)
	}
	if res.Rows != 0 || res.Chunks != 0 {
		t.Errorf("second pass = %+v, want nothing left to delete", res)
	}
	if got := countMetrics(t, s.pool, "WHERE time < $1", cutoff); got != 0 {
		t.Errorf("rows older than cutoff = %d, want 0", got)
	}
	if got := countMetrics(t, s.pool, ""); got != 300 {
		t.Errorf("rows kept = %d, want 300", got)
	}
}

func TestDeleteOlderThan_PlainPostgres_SinglePass(t *testing.T) {
	s := setupRetentionDB(t, "postgres:16-alpine", false)
	now := time.Now()
	seedDaily(t, s, now, 40, 10)

	res, err := s.DeleteOlderThan(context.Background(), now.AddDate(0, 0, -30))
	if err != nil {
		t.Fatalf("DeleteOlderThan: %v", err)
	}
	if res.Rows != 100 || res.Chunks != 0 {
		t.Errorf("result = %+v, want 100 rows and 0 chunks", res)
	}
	if got := countMetrics(t, s.pool, ""); got != 300 {
		t.Errorf("rows kept = %d, want 300", got)
	}
}

func TestDeleteOlderThan_Hypertable(t *testing.T) {
	s := setupRetentionDB(t, "timescale/timescaledb:latest-pg16", true)
	ctx := context.Background()
	now := time.Now()

	hyper, err := s.metricsIsHypertable(ctx)
	if err != nil {
		t.Fatalf("metricsIsHypertable: %v", err)
	}
	if !hyper {
		t.Fatal("metrics is not a hypertable after the TimescaleDB migration")
	}

	// 60 days x 10 points over several 7-day chunks.
	seedDaily(t, s, now, 60, 10)
	cutoff := now.AddDate(0, 0, -30)

	res, err := s.DeleteOlderThan(ctx, cutoff)
	if err != nil {
		t.Fatalf("DeleteOlderThan: %v", err)
	}
	if res.Chunks == 0 {
		t.Errorf("no chunks dropped, want at least one for 30 days of expired data")
	}
	if got := countMetrics(t, s.pool, "WHERE time < $1", cutoff); got != 0 {
		t.Errorf("rows older than cutoff = %d, want 0", got)
	}
	if got := countMetrics(t, s.pool, ""); got != 300 {
		t.Errorf("rows kept = %d, want 300", got)
	}

	// Nothing left: a second pass is a no-op.
	res, err = s.DeleteOlderThan(ctx, cutoff)
	if err != nil {
		t.Fatalf("DeleteOlderThan (second pass): %v", err)
	}
	if res.Rows != 0 || res.Chunks != 0 {
		t.Errorf("second pass = %+v, want nothing left to delete", res)
	}
}

func TestRunRetention_DeletesAndStops(t *testing.T) {
	s := setupRetentionDB(t, "postgres:16-alpine", false)
	now := time.Now()
	seedDaily(t, s, now, 40, 10)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.runRetention(ctx, 30, 50*time.Millisecond)
		close(done)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for countMetrics(t, s.pool, "") != 300 {
		if time.Now().After(deadline) {
			t.Fatalf("retention worker did not delete expired rows; %d rows remain", countMetrics(t, s.pool, ""))
		}
		time.Sleep(50 * time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("retention worker did not stop after context cancel")
	}
}
