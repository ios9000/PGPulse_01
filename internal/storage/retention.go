package storage

import (
	"context"
	"fmt"
	"time"
)

const (
	// retentionInterval is how often the metric retention worker runs.
	retentionInterval = time.Hour

	// retentionBatchSize bounds how many rows one DELETE removes on a plain
	// PostgreSQL table, so a large backlog is cleared in short transactions.
	retentionBatchSize = 50000

	// retentionStatementTimeout bounds each retention statement.
	retentionStatementTimeout = 5 * time.Minute
)

// RunRetention blocks and deletes metric data older than retentionDays: once at
// startup and then hourly until ctx is cancelled. It returns immediately when
// retentionDays is not positive (retention disabled).
func (s *PGStore) RunRetention(ctx context.Context, retentionDays int) {
	s.runRetention(ctx, retentionDays, retentionInterval)
}

func (s *PGStore) runRetention(ctx context.Context, retentionDays int, interval time.Duration) {
	if retentionDays <= 0 {
		return
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		cutoff := time.Now().AddDate(0, 0, -retentionDays)
		deleted, err := s.DeleteOlderThan(ctx, cutoff)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			s.logger.Warn("metric retention cleanup failed", "err", err, "cutoff", cutoff)
		case deleted.Chunks > 0 || deleted.Rows > 0:
			s.logger.Info("metric retention: deleted old metrics",
				"chunks", deleted.Chunks, "rows", deleted.Rows, "cutoff", cutoff)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// RetentionResult reports what one retention pass removed.
type RetentionResult struct {
	Chunks int   // TimescaleDB chunks dropped whole (0 on plain PostgreSQL)
	Rows   int64 // rows removed by DELETE
}

// DeleteOlderThan removes all metric points with a timestamp before cutoff.
//
// When metrics is a TimescaleDB hypertable, chunks that lie entirely before the
// cutoff are dropped (instant, no bloat) and the remaining rows in the boundary
// chunk are deleted. On plain PostgreSQL rows are deleted in batches.
func (s *PGStore) DeleteOlderThan(ctx context.Context, cutoff time.Time) (RetentionResult, error) {
	var res RetentionResult

	hyper, err := s.metricsIsHypertable(ctx)
	if err != nil {
		return res, err
	}

	if hyper {
		// The batched path below addresses rows by ctid, which is not unique
		// across the chunks of a hypertable, so the hypertable path never uses it.
		res.Chunks, err = s.dropMetricChunks(ctx, cutoff)
		if err != nil {
			return res, err
		}
		qCtx, cancel := context.WithTimeout(ctx, retentionStatementTimeout)
		defer cancel()
		tag, err := s.pool.Exec(qCtx, `DELETE FROM metrics WHERE time < $1`, cutoff)
		if err != nil {
			return res, fmt.Errorf("delete old metrics: %w", err)
		}
		res.Rows = tag.RowsAffected()
		return res, nil
	}

	for {
		n, err := s.deleteMetricBatch(ctx, cutoff, retentionBatchSize)
		if err != nil {
			return res, err
		}
		res.Rows += n
		if n < retentionBatchSize {
			return res, nil
		}
	}
}

// deleteMetricBatch deletes up to limit rows older than cutoff from a plain
// (non-hypertable) metrics table.
func (s *PGStore) deleteMetricBatch(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	qCtx, cancel := context.WithTimeout(ctx, retentionStatementTimeout)
	defer cancel()

	tag, err := s.pool.Exec(qCtx, `
		DELETE FROM metrics
		WHERE ctid = ANY (ARRAY(
			SELECT ctid FROM metrics WHERE time < $1 LIMIT $2
		))`, cutoff, limit)
	if err != nil {
		return 0, fmt.Errorf("delete old metrics: %w", err)
	}
	return tag.RowsAffected(), nil
}

// metricsIsHypertable reports whether the metrics table in the current schema
// is a TimescaleDB hypertable. It is checked on every pass rather than taken
// from config, because storage.use_timescaledb only controls the migration.
func (s *PGStore) metricsIsHypertable(ctx context.Context) (bool, error) {
	qCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var installed bool
	if err := s.pool.QueryRow(qCtx,
		`SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'timescaledb')`,
	).Scan(&installed); err != nil {
		return false, fmt.Errorf("check timescaledb extension: %w", err)
	}
	if !installed {
		return false, nil
	}

	var hyper bool
	if err := s.pool.QueryRow(qCtx, `
		SELECT EXISTS (
			SELECT 1 FROM timescaledb_information.hypertables
			WHERE hypertable_schema = current_schema() AND hypertable_name = 'metrics'
		)`).Scan(&hyper); err != nil {
		return false, fmt.Errorf("check metrics hypertable: %w", err)
	}
	return hyper, nil
}

// dropMetricChunks drops every chunk of the metrics hypertable whose data is
// entirely older than cutoff and returns how many were dropped.
func (s *PGStore) dropMetricChunks(ctx context.Context, cutoff time.Time) (int, error) {
	qCtx, cancel := context.WithTimeout(ctx, retentionStatementTimeout)
	defer cancel()

	var n int
	if err := s.pool.QueryRow(qCtx,
		`SELECT count(*) FROM drop_chunks('metrics'::regclass, older_than => $1::timestamptz)`,
		cutoff,
	).Scan(&n); err != nil {
		return 0, fmt.Errorf("drop old metric chunks: %w", err)
	}
	return n, nil
}
