package collector

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ios9000/PGPulse_01/internal/agent"
	"github.com/ios9000/PGPulse_01/internal/version"
)

func TestIsPermissionDenied(t *testing.T) {
	denied := &pgconn.PgError{Code: "42501", Message: "permission denied for function pg_read_file"}
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"plain error", errors.New("boom"), false},
		{"permission denied", denied, true},
		{"wrapped permission denied", fmt.Errorf("pg_read_file /etc/hostname: %w", denied), true},
		{"undefined column", &pgconn.PgError{Code: "42703"}, false},
		{"absolute path not allowed", &pgconn.PgError{Code: "42501", Message: "absolute path not allowed"}, true},
		{"context deadline", context.DeadlineExceeded, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isPermissionDenied(tt.err); got != tt.want {
				t.Errorf("isPermissionDenied(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestOSSQLCollector_FileReadDeniedBackoff(t *testing.T) {
	c := NewOSSQLCollector("test", version.PGVersion{Major: 17})
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	if c.fileReadDenied(now) {
		t.Fatal("a new collector must attempt file reads")
	}

	// Baselines from before the denial must not survive it.
	c.prevCPU = &agent.CPURaw{}
	c.prevDisk = map[string]agent.DiskStatRaw{"sda": {}}

	if !c.noteFileReadDenied(now) {
		t.Error("first denial must ask for the warning to be logged")
	}
	if c.prevCPU != nil || c.prevDisk != nil {
		t.Error("denial must reset the CPU and disk delta baselines")
	}
	if !c.fileReadDenied(now.Add(osSQLDeniedRetry - time.Second)) {
		t.Error("file reads must stay suspended inside the retry window")
	}
	if c.fileReadDenied(now.Add(osSQLDeniedRetry)) {
		t.Error("file reads must be probed again once the retry window has passed")
	}

	// Still denied at the re-probe: suspended again, but no second warning.
	later := now.Add(osSQLDeniedRetry)
	if c.noteFileReadDenied(later) {
		t.Error("repeated denial must not log the warning again")
	}
	if !c.fileReadDenied(later.Add(time.Minute)) {
		t.Error("repeated denial must suspend file reads again")
	}

	// Grant added: access restored is reported once, and reads resume.
	if !c.noteFileReadOK() {
		t.Error("first success after a denial must report the restore")
	}
	if c.noteFileReadOK() {
		t.Error("later successes must not report a restore")
	}
	if c.fileReadDenied(later.Add(time.Minute)) {
		t.Error("file reads must resume after a success")
	}
	if !c.noteFileReadDenied(later.Add(time.Hour)) {
		t.Error("a new denial after a restore must warn again")
	}
}

// A suspended collector must not touch the connection at all (conn is nil here).
func TestOSSQLCollector_CollectSkipsWhileDenied(t *testing.T) {
	c := NewOSSQLCollector("test", version.PGVersion{Major: 17})
	c.noteFileReadDenied(time.Now())

	points, err := c.Collect(context.Background(), nil, InstanceContext{})
	if err != nil {
		t.Fatalf("Collect() error = %v, want nil", err)
	}
	if len(points) != 0 {
		t.Errorf("Collect() returned %d points, want 0", len(points))
	}
	if _, err := c.readProcFile(context.Background(), nil, "/proc/loadavg"); !errors.Is(err, errFileReadDenied) {
		t.Errorf("readProcFile() error = %v, want errFileReadDenied", err)
	}
}

// loQueryer is a Queryer that answers one QueryRow call and records its SQL.
type loQueryer struct {
	sql   string
	count int64
	bytes int64
	err   error
}

func (q *loQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query call")
}

func (q *loQueryer) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	q.sql = sql
	return loRow{q}
}

type loRow struct{ q *loQueryer }

func (r loRow) Scan(dest ...any) error {
	if r.q.err != nil {
		return r.q.err
	}
	*dest[0].(*int64) = r.q.count
	*dest[1].(*int64) = r.q.bytes
	return nil
}

func TestCollectLargeObjectSizes(t *testing.T) {
	q := &loQueryer{count: 3, bytes: 16384}
	points, err := collectLargeObjectSizes(context.Background(), q, "appdb")
	if err != nil {
		t.Fatalf("collectLargeObjectSizes() error = %v", err)
	}

	// pg_largeobject is superuser-only: it may be sized, never selected from.
	normalized := strings.Join(strings.Fields(q.sql), " ")
	if strings.Contains(normalized, "FROM pg_largeobject ") || strings.HasSuffix(normalized, "FROM pg_largeobject") {
		t.Errorf("query reads pg_largeobject, which pg_monitor cannot: %s", normalized)
	}
	if !strings.Contains(normalized, "pg_table_size('pg_catalog.pg_largeobject'::regclass)") {
		t.Errorf("query must size pg_largeobject with pg_table_size(): %s", normalized)
	}
	if !strings.Contains(normalized, "COUNT(*) FROM pg_largeobject_metadata") {
		t.Errorf("query must count rows of pg_largeobject_metadata: %s", normalized)
	}

	want := map[string]float64{
		"pg.db.large_objects.total_count": 3,
		"pg.db.large_objects.total_bytes": 16384,
	}
	if len(points) != len(want) {
		t.Fatalf("got %d points, want %d", len(points), len(want))
	}
	for _, p := range points {
		v, ok := want[p.Metric]
		if !ok {
			t.Errorf("unexpected metric %q", p.Metric)
			continue
		}
		if p.Value != v {
			t.Errorf("%s = %v, want %v", p.Metric, p.Value, v)
		}
		if p.Labels["database"] != "appdb" {
			t.Errorf("%s database label = %q, want appdb", p.Metric, p.Labels["database"])
		}
	}
}

func TestCollectLargeObjectSizes_Error(t *testing.T) {
	q := &loQueryer{err: errors.New("boom")}
	if _, err := collectLargeObjectSizes(context.Background(), q, "appdb"); err == nil {
		t.Fatal("collectLargeObjectSizes() error = nil, want error")
	}
}
