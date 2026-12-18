//go:build integration

package collector_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ios9000/PGPulse_01/internal/collector"
	"github.com/ios9000/PGPulse_01/internal/version"
)

// connectAs opens a connection to the test database as another role.
func (d *testDB) connectAs(user, password string) *pgx.Conn {
	d.t.Helper()
	ctx := context.Background()
	cfg, err := pgx.ParseConfig(d.connStr)
	require.NoError(d.t, err)
	cfg.User = user
	cfg.Password = password
	conn, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(d.t, err)
	d.t.Cleanup(func() { conn.Close(ctx) })
	return conn
}

// TestMonitorRolePrivileges runs the collectors that reach beyond pg_monitor as
// a pg_monitor-only role (they must degrade, not fail), then with the documented
// optional grants (they must report the extra metrics).
func TestMonitorRolePrivileges(t *testing.T) {
	for _, pgVersion := range []string{"14", "15", "16", "17", "18"} {
		t.Run("PG"+pgVersion, func(t *testing.T) {
			db := newTestDB(t, pgVersion)
			admin := db.connect()
			ctx := context.Background()

			for _, stmt := range []string{
				"CREATE ROLE mon LOGIN PASSWORD 'mon'",
				"GRANT pg_monitor TO mon",
				"SELECT lo_from_bytea(0, 'large object payload')",
			} {
				_, err := admin.Exec(ctx, stmt)
				require.NoError(t, err, stmt)
			}

			mon := db.connectAs("mon", "mon")
			v, err := version.Detect(ctx, mon)
			require.NoError(t, err)
			ic := collector.InstanceContext{}

			// pg_monitor only.
			osSQL := collector.NewOSSQLCollector("test", v)
			points, err := osSQL.Collect(ctx, mon, ic)
			require.NoError(t, err)
			assert.Empty(t, points, "os_sql must report nothing without the pg_read_file grants")
			points, err = osSQL.Collect(ctx, mon, ic)
			require.NoError(t, err)
			assert.Empty(t, points)

			points, err = collector.NewServerInfoCollector("test", v).Collect(ctx, mon, ic)
			require.NoError(t, err)
			names := metricNames(points)
			assert.Contains(t, names, "pg.server.start_time_unix")
			assert.Contains(t, names, "pg.server.wraparound_pct")
			assert.NotContains(t, names, "pg.server.hostname")
			assert.NotContains(t, names, "pg.server.os")

			points, err = collector.NewDatabaseCollector().CollectDB(ctx, mon, "testdb", ic)
			require.NoError(t, err, "database collector must not need more than pg_monitor")
			loCount := findMetric(points, "pg.db.large_objects.total_count")
			require.NotNil(t, loCount)
			assert.Equal(t, 1.0, loCount.Value)
			loBytes := findMetric(points, "pg.db.large_objects.total_bytes")
			require.NotNil(t, loBytes)
			assert.Greater(t, loBytes.Value, 0.0)

			// Documented optional grants for OS metrics over SQL.
			for _, stmt := range []string{
				"GRANT pg_read_server_files TO mon",
				"GRANT EXECUTE ON FUNCTION pg_read_file(text) TO mon",
			} {
				_, err := admin.Exec(ctx, stmt)
				require.NoError(t, err, stmt)
			}

			points, err = collector.NewOSSQLCollector("test", v).Collect(ctx, mon, ic)
			require.NoError(t, err)
			names = metricNames(points)
			assert.Contains(t, names, "os.memory.total_kb")
			assert.Contains(t, names, "os.load.1m")

			points, err = collector.NewServerInfoCollector("test", v).Collect(ctx, mon, ic)
			require.NoError(t, err)
			names = metricNames(points)
			assert.Contains(t, names, "pg.server.hostname")
			assert.Contains(t, names, "pg.server.os")
		})
	}
}
