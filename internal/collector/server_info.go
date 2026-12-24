package collector

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ios9000/PGPulse_01/internal/agent"
	"github.com/ios9000/PGPulse_01/internal/version"
)

// backupStateGate gates the pg_is_in_backup() call to PG 14 only.
// The function was removed in PostgreSQL 15.
var backupStateGate = version.Gate{
	Name: "backup_state",
	Variants: []version.SQLVariant{
		{
			Range: version.VersionRange{MinMajor: 14, MinMinor: 0, MaxMajor: 14, MaxMinor: 99},
			SQL:   "SELECT pg_is_in_backup()::int AS is_backup",
		},
	},
}

// ServerInfoCollector collects PostgreSQL server identity and state metrics.
//
//   - Tier: postgres
//   - Question: When did this server start, is it a primary or standby, and how close is it to XID or multixact wraparound?
//   - Views: pg_postmaster_start_time(), pg_is_in_backup() (14 only), pg_database (datfrozenxid, datminmxid), pg_read_file('/etc/hostname'), pg_read_file('/etc/os-release')
//   - Collection: 300s (low group)
//   - PG versions: 14 / 15+ via backupStateGate (pg_is_in_backup() was removed in 15; is_in_backup reports 0 there)
//   - Privileges: pg_monitor; hostname and OS labels additionally need pg_read_server_files plus EXECUTE on pg_read_file(text) and are omitted without them
//
// Recovery state comes from InstanceContext, which the orchestrator queries once per cycle.
type ServerInfoCollector struct {
	Base
}

// NewServerInfoCollector creates a new ServerInfoCollector for the given PostgreSQL instance.
func NewServerInfoCollector(instanceID string, v version.PGVersion) *ServerInfoCollector {
	return &ServerInfoCollector{
		Base: newBase(instanceID, v, 60*time.Second),
	}
}

// Name returns the collector's identifier.
func (c *ServerInfoCollector) Name() string { return "server_info" }

// Collect executes server identity queries and returns metric points.
// Emits: server.start_time_unix, server.uptime_seconds, server.version_num,
// server.is_in_recovery, server.is_in_backup.
func (c *ServerInfoCollector) Collect(ctx context.Context, conn *pgx.Conn, ic InstanceContext) ([]MetricPoint, error) {
	var points []MetricPoint

	// Postmaster start time.
	tctx, cancel := queryContext(ctx)
	var startEpoch int64
	err := conn.QueryRow(tctx, "SELECT extract(epoch FROM pg_postmaster_start_time())::bigint").Scan(&startEpoch)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("server_info collect start_time: %w", err)
	}
	points = append(points, c.point("server.start_time_unix", float64(startEpoch), nil))
	points = append(points, c.point("server.uptime_seconds", float64(time.Now().Unix()-startEpoch), nil))
	// server_version_num as detected on connect (for example 170002). The UI
	// shows the version from this point.
	if c.pgVersion.Num > 0 {
		points = append(points, c.point("server.version_num", float64(c.pgVersion.Num), nil))
	}

	// Recovery state — read from InstanceContext (queried once per cycle by orchestrator).
	recoveryVal := 0.0
	if ic.IsRecovery {
		recoveryVal = 1.0
	}
	points = append(points, c.point("server.is_in_recovery", recoveryVal, nil))

	// Backup state — PG 14 only; pg_is_in_backup() was removed in PG 15.
	if sql, ok := backupStateGate.Select(c.pgVersion); ok {
		tctx3, cancel3 := queryContext(ctx)
		var isBackup int64
		err = conn.QueryRow(tctx3, sql).Scan(&isBackup)
		cancel3()
		if err != nil {
			return nil, fmt.Errorf("server_info collect is_backup: %w", err)
		}
		points = append(points, c.point("server.is_in_backup", float64(isBackup), nil))
	} else {
		// PG 15+: pg_is_in_backup() was removed; emit 0 to indicate no backup tracking
		points = append(points, c.point("server.is_in_backup", 0.0, nil))
	}

	// Wraparound risk: max transaction age as percentage of 2B limit
	tctx4, cancel4 := queryContext(ctx)
	var wraparoundPct float64
	err = conn.QueryRow(tctx4,
		"SELECT COALESCE(max(age(datfrozenxid))::float / 2147483647 * 100, 0) FROM pg_database WHERE datallowconn",
	).Scan(&wraparoundPct)
	cancel4()
	if err != nil {
		slog.Warn("server_info: failed to collect wraparound", "error", err)
	} else {
		points = append(points, c.point("server.wraparound_pct", wraparoundPct, nil))
	}

	// Multixact wraparound risk: max multixact age as percentage of 2B limit
	tctx5, cancel5 := queryContext(ctx)
	var multixactPct float64
	err = conn.QueryRow(tctx5,
		"SELECT COALESCE(max(mxid_age(datminmxid))::float8 / (2147483648)::float8 * 100, 0) FROM pg_database WHERE datallowconn",
	).Scan(&multixactPct)
	cancel5()
	if err != nil {
		slog.Warn("server_info: failed to collect multixact_pct", "error", err)
	} else {
		points = append(points, c.point("server.multixact_pct", multixactPct, nil))
	}

	// Hostname and OS distribution are optional: they need pg_read_server_files
	// plus EXECUTE on pg_read_file(text). Without the grants both labels are
	// simply absent; the second read is skipped once the first is denied.
	hostname, err := readServerFile(ctx, conn, "/etc/hostname")
	if err == nil {
		points = append(points, c.point("server.hostname", 0, map[string]string{
			"hostname": strings.TrimSpace(hostname),
		}))
	}
	if isPermissionDenied(err) {
		return points, nil
	}

	osRelease, err := readServerFile(ctx, conn, "/etc/os-release")
	if err == nil {
		rel := agent.ParseOSRelease(osRelease)
		prettyName := rel.Name
		if rel.Version != "" {
			prettyName += " " + rel.Version
		}
		points = append(points, c.point("server.os", 0, map[string]string{
			"os": prettyName,
		}))
	}

	return points, nil
}

// readServerFile reads a file from the monitored server via pg_read_file.
func readServerFile(ctx context.Context, conn *pgx.Conn, path string) (string, error) {
	qctx, cancel := queryContext(ctx)
	defer cancel()
	var content string
	err := conn.QueryRow(qctx, "SELECT pg_read_file($1)", path).Scan(&content)
	if err != nil {
		slog.Debug("server_info: cannot read file", "path", path, "error", err)
		return "", fmt.Errorf("pg_read_file %s: %w", path, err)
	}
	return content, nil
}
