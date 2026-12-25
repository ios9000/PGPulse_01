package collector

// OSSQLCollector — OS Metrics via PostgreSQL pg_read_file()
//
// Reads /proc files on the monitored server via pg_read_file(), parses them,
// and emits MetricPoints. Requires pg_read_server_files plus EXECUTE on
// pg_read_file(text); without them it degrades to reporting nothing (see readProcFile).
//
// Metric Key Mapping (matches agent's snapshotToMetricPoints for compatibility):
//
//   /proc/meminfo:
//     os.memory.total_kb        — MemTotal
//     os.memory.available_kb    — MemAvailable (fallback: Free+Buffers+Cached)
//     os.memory.used_kb         — Total - Available
//     os.memory.commit_limit_kb — CommitLimit
//     os.memory.committed_as_kb — Committed_AS
//
//   /proc/uptime:
//     os.uptime_seconds         — first float (system uptime)
//
//   /proc/loadavg:
//     os.load.1m                — 1-minute load average
//     os.load.5m                — 5-minute load average
//     os.load.15m               — 15-minute load average
//
//   /proc/stat (stateful — delta between cycles):
//     os.cpu.user_pct           — user + nice %
//     os.cpu.system_pct         — system + irq + softirq + steal %
//     os.cpu.iowait_pct         — iowait %
//     os.cpu.idle_pct           — idle %
//
//   /proc/diskstats (stateful — delta between cycles):
//     os.disk.reads_completed      (label: device)
//     os.disk.writes_completed     (label: device)
//     os.disk.read_bytes_per_second   (label: device) — value in bytes (ReadKB * 1024)
//     os.disk.write_bytes_per_second  (label: device) — value in bytes (WriteKB * 1024)
//     os.disk.read_await_ms        (label: device)
//     os.disk.write_await_ms       (label: device)
//     os.disk.util_pct             (label: device)
//
// Disk space metrics (os.disk.total_bytes, etc.) require syscall.Statfs
// and cannot be collected via pg_read_file — those remain agent-only.

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ios9000/PGPulse_01/internal/agent"
	"github.com/ios9000/PGPulse_01/internal/version"
)

// devicePattern matches whole-disk device names; partitions (sda1) are excluded.
var devicePattern = regexp.MustCompile(`^(sd[a-z]+|nvme\d+n\d+|vd[a-z]+|xvd[a-z]+)$`)

// OSSQLCollector collects OS metrics by reading /proc files via pg_read_file().
//
//   - Tier: os
//   - Question: Is the database host short on CPU, memory or disk throughput, when no agent is installed?
//   - Views: pg_read_file() on /proc/meminfo, /proc/uptime, /proc/loadavg, /proc/stat, /proc/diskstats
//   - Collection: 60s (medium group); registered only when os_metrics_method is explicitly "sql"
//   - PG versions: 14+ (no version gate)
//   - Privileges: pg_read_server_files plus EXECUTE on pg_read_file(text), on top of pg_monitor.
//     Without them the collector reports nothing, warns once and re-probes every osSQLDeniedRetry.
type OSSQLCollector struct {
	instanceID string
	pgVersion  version.PGVersion

	mu            sync.Mutex
	deniedUntil   time.Time // file reads are skipped until this time after a permission denial
	deniedWarned  bool      // the missing-grant warning was already logged
	prevCPU       *agent.CPURaw
	prevDisk      map[string]agent.DiskStatRaw
	prevTimestamp time.Time
}

// NewOSSQLCollector creates an OSSQLCollector for the given instance.
func NewOSSQLCollector(instanceID string, v version.PGVersion) *OSSQLCollector {
	return &OSSQLCollector{
		instanceID: instanceID,
		pgVersion:  v,
	}
}

func (c *OSSQLCollector) Name() string            { return "os_sql" }
func (c *OSSQLCollector) Interval() time.Duration { return 60 * time.Second }

// osSQLDeniedRetry is how long the collector waits before probing pg_read_file()
// again after the server answered "permission denied". A grant added later is
// picked up within this window, without restarting PGPulse.
const osSQLDeniedRetry = 10 * time.Minute

// errFileReadDenied is returned for file reads skipped because the monitoring
// role is known to lack the pg_read_file() grants.
var errFileReadDenied = errors.New("pg_read_file not permitted for the monitoring role")

// fileReadDenied reports whether file reads are currently suspended.
func (c *OSSQLCollector) fileReadDenied(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Before(c.deniedUntil)
}

// noteFileReadDenied suspends file reads for osSQLDeniedRetry. It returns true
// the first time, when the missing-grant warning should be logged.
func (c *OSSQLCollector) noteFileReadDenied(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deniedUntil = now.Add(osSQLDeniedRetry)
	// Deltas would span the gap once access returns; start from a fresh baseline.
	c.prevCPU = nil
	c.prevDisk = nil
	first := !c.deniedWarned
	c.deniedWarned = true
	return first
}

// noteFileReadOK clears a previous denial. It returns true when access was
// restored after the warning had been logged.
func (c *OSSQLCollector) noteFileReadOK() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	restored := c.deniedWarned
	c.deniedWarned = false
	c.deniedUntil = time.Time{}
	return restored
}

// Collect reads /proc files via pg_read_file and returns OS metric points.
// When the monitoring role lacks the pg_read_file() grants it returns no points
// and no error: OS metrics over SQL are optional.
func (c *OSSQLCollector) Collect(ctx context.Context, conn *pgx.Conn, _ InstanceContext) ([]MetricPoint, error) {
	if c.fileReadDenied(time.Now()) {
		return nil, nil
	}

	var points []MetricPoint

	if pts := c.readMeminfo(ctx, conn); pts != nil {
		points = append(points, pts...)
	}
	if pts := c.readUptime(ctx, conn); pts != nil {
		points = append(points, pts...)
	}
	if pts := c.readLoadAvg(ctx, conn); pts != nil {
		points = append(points, pts...)
	}
	if pts := c.readCPUStat(ctx, conn); pts != nil {
		points = append(points, pts...)
	}
	if pts := c.readDiskStats(ctx, conn); pts != nil {
		points = append(points, pts...)
	}

	return points, nil
}

// readProcFile reads a file from the monitored server via pg_read_file.
// After a permission denial it stops querying until osSQLDeniedRetry has passed,
// so one cycle issues a single failing statement instead of one per file.
func (c *OSSQLCollector) readProcFile(ctx context.Context, conn *pgx.Conn, path string) (string, error) {
	if c.fileReadDenied(time.Now()) {
		return "", errFileReadDenied
	}
	qctx, cancel := queryContext(ctx)
	defer cancel()
	var content string
	err := conn.QueryRow(qctx, "SELECT pg_read_file($1)", path).Scan(&content)
	if err != nil {
		if isPermissionDenied(err) {
			if c.noteFileReadDenied(time.Now()) {
				slog.Warn("os_sql: monitoring role may not call pg_read_file(); OS metrics over SQL are disabled "+
					"for this instance until the grants are added (or use os_metrics_method=agent)",
					"instance", c.instanceID, "required", fileReadGrantHint,
					"retry_in", osSQLDeniedRetry.String(), "error", err)
			} else {
				slog.Debug("os_sql: pg_read_file still not permitted", "instance", c.instanceID, "error", err)
			}
			return "", errFileReadDenied
		}
		slog.Warn("os_sql: cannot read proc file", "path", path, "instance", c.instanceID, "error", err)
		return "", err
	}
	if c.noteFileReadOK() {
		slog.Info("os_sql: pg_read_file is permitted again, OS metrics over SQL resumed", "instance", c.instanceID)
	}
	return content, nil
}

// point creates a MetricPoint with the given metric key (no prefix added).
func (c *OSSQLCollector) point(metric string, value float64, labels map[string]string) MetricPoint {
	return MetricPoint{
		InstanceID: c.instanceID,
		Metric:     metric,
		Value:      value,
		Labels:     labels,
		Timestamp:  time.Now(),
	}
}

// readMeminfo parses /proc/meminfo and emits memory metrics.
func (c *OSSQLCollector) readMeminfo(ctx context.Context, conn *pgx.Conn) []MetricPoint {
	content, err := c.readProcFile(ctx, conn, "/proc/meminfo")
	if err != nil {
		return nil
	}

	mem := agent.ParseMeminfo(content)

	return []MetricPoint{
		c.point("os.memory.total_kb", float64(mem.TotalKB), nil),
		c.point("os.memory.available_kb", float64(mem.AvailableKB), nil),
		c.point("os.memory.used_kb", float64(mem.UsedKB), nil),
		c.point("os.memory.commit_limit_kb", float64(mem.CommitLimitKB), nil),
		c.point("os.memory.committed_as_kb", float64(mem.CommittedAsKB), nil),
	}
}

// readUptime parses /proc/uptime and emits the uptime metric.
func (c *OSSQLCollector) readUptime(ctx context.Context, conn *pgx.Conn) []MetricPoint {
	content, err := c.readProcFile(ctx, conn, "/proc/uptime")
	if err != nil {
		return nil
	}

	fields := strings.Fields(content)
	if len(fields) < 1 {
		slog.Warn("os_sql: unexpected /proc/uptime format", "instance", c.instanceID)
		return nil
	}
	uptime, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		slog.Warn("os_sql: parse uptime", "instance", c.instanceID, "error", err)
		return nil
	}

	return []MetricPoint{c.point("os.uptime_seconds", uptime, nil)}
}

// readLoadAvg parses /proc/loadavg and emits load average metrics.
func (c *OSSQLCollector) readLoadAvg(ctx context.Context, conn *pgx.Conn) []MetricPoint {
	content, err := c.readProcFile(ctx, conn, "/proc/loadavg")
	if err != nil {
		return nil
	}

	fields := strings.Fields(content)
	if len(fields) < 3 {
		slog.Warn("os_sql: unexpected /proc/loadavg format", "instance", c.instanceID)
		return nil
	}
	one, _ := strconv.ParseFloat(fields[0], 64)
	five, _ := strconv.ParseFloat(fields[1], 64)
	fifteen, _ := strconv.ParseFloat(fields[2], 64)

	return []MetricPoint{
		c.point("os.load.1m", one, nil),
		c.point("os.load.5m", five, nil),
		c.point("os.load.15m", fifteen, nil),
	}
}

// readCPUStat parses /proc/stat and computes CPU usage deltas.
// Returns nil on the first cycle (no baseline).
func (c *OSSQLCollector) readCPUStat(ctx context.Context, conn *pgx.Conn) []MetricPoint {
	content, err := c.readProcFile(ctx, conn, "/proc/stat")
	if err != nil {
		return nil
	}

	curr, err := agent.ParseCPURaw(content)
	if err != nil {
		slog.Warn("os_sql: parse /proc/stat", "instance", c.instanceID, "error", err)
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.prevCPU == nil {
		c.prevCPU = &curr
		return nil
	}

	// Use 0 for numCPUs — OSSQLCollector cannot determine remote CPU count from /proc/stat alone.
	info := agent.CPUDelta(*c.prevCPU, curr, 0)
	c.prevCPU = &curr

	return []MetricPoint{
		c.point("os.cpu.user_pct", info.UserPct, nil),
		c.point("os.cpu.system_pct", info.SystemPct, nil),
		c.point("os.cpu.iowait_pct", info.IOWaitPct, nil),
		c.point("os.cpu.idle_pct", info.IdlePct, nil),
	}
}

// readDiskStats parses /proc/diskstats and computes I/O deltas per device.
// Returns nil on the first cycle (no baseline).
// Only reports whole-disk devices (sda, nvme0n1, vda, xvda); skips partitions and virtual devices.
func (c *OSSQLCollector) readDiskStats(ctx context.Context, conn *pgx.Conn) []MetricPoint {
	content, err := c.readProcFile(ctx, conn, "/proc/diskstats")
	if err != nil {
		return nil
	}

	allDevices := agent.ParseDiskStats(content)
	now := time.Now()

	// Filter to whole-disk devices only.
	current := make(map[string]agent.DiskStatRaw, len(allDevices))
	for name, raw := range allDevices {
		if devicePattern.MatchString(name) {
			current[name] = raw
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.prevDisk == nil {
		c.prevDisk = current
		c.prevTimestamp = now
		return nil
	}

	intervalMs := float64(now.Sub(c.prevTimestamp).Milliseconds())
	if intervalMs <= 0 {
		intervalMs = 1
	}

	var points []MetricPoint
	for name, curr := range current {
		prev, ok := c.prevDisk[name]
		if !ok {
			continue
		}
		info := agent.DiskStatsDelta(prev, curr, intervalMs)
		labels := map[string]string{"device": name}
		points = append(points,
			c.point("os.disk.reads_completed", float64(info.ReadsCompleted), labels),
			c.point("os.disk.writes_completed", float64(info.WritesCompleted), labels),
			c.point("os.disk.read_bytes_per_second", float64(info.ReadKB)*1024, labels),
			c.point("os.disk.write_bytes_per_second", float64(info.WriteKB)*1024, labels),
			c.point("os.disk.read_await_ms", info.ReadAwaitMs, labels),
			c.point("os.disk.write_await_ms", info.WriteAwaitMs, labels),
			c.point("os.disk.util_pct", info.UtilPct, labels),
		)
	}

	c.prevDisk = current
	c.prevTimestamp = now
	return points
}
