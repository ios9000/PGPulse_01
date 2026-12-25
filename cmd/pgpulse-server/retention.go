package main

import (
	"context"
	"log/slog"
	"time"
)

// retentionInterval is how often the row retention workers run.
const retentionInterval = time.Hour

// retentionPassTimeout bounds one cleanup pass.
const retentionPassTimeout = 5 * time.Minute

// cleanupFunc deletes rows older than olderThan and returns how many it removed.
type cleanupFunc func(ctx context.Context, olderThan time.Duration) (int64, error)

// startRetention starts a background worker that applies a retention_days
// setting: it deletes old rows once at startup and then every hour until ctx
// is cancelled. A value that is not positive keeps everything and starts no
// worker. what names the rows in log messages, setting is the config key.
func startRetention(ctx context.Context, logger *slog.Logger, what, setting string, days int, cleanup cleanupFunc) {
	if days <= 0 {
		logger.Info(what+" retention disabled, rows are kept indefinitely", "setting", setting)
		return
	}
	go runRetention(ctx, logger, what, days, retentionInterval, cleanup)
	logger.Info(what+" retention worker started", "setting", setting, "retention_days", days)
}

// runRetention blocks, calling cleanup immediately and then once per interval
// until ctx is cancelled. A failed pass is logged and retried on the next tick.
func runRetention(
	ctx context.Context, logger *slog.Logger, what string, days int, interval time.Duration, cleanup cleanupFunc,
) {
	if days <= 0 {
		return
	}
	olderThan := time.Duration(days) * 24 * time.Hour

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		passCtx, cancel := context.WithTimeout(ctx, retentionPassTimeout)
		deleted, err := cleanup(passCtx, olderThan)
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			logger.Warn(what+" retention cleanup failed", "err", err)
		case deleted > 0:
			logger.Info(what+" retention: deleted old rows", "rows", deleted, "retention_days", days)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
