package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ios9000/PGPulse_01/internal/collector"
)

// The large object size must be read under the key the database collector
// emits (pg.db.large_objects.total_bytes), or it never reaches the UI.
func TestHandleGetDatabaseMetrics_LargeObjects(t *testing.T) {
	now := time.Now()
	labels := map[string]string{"database": "appdb"}
	store := &mockStore{points: []collector.MetricPoint{
		{InstanceID: "inst1", Metric: "pg.db.large_objects.count", Value: 3, Labels: labels, Timestamp: now},
		{InstanceID: "inst1", Metric: "pg.db.large_objects.total_bytes", Value: 16384, Labels: labels, Timestamp: now},
	}}
	s := newTestServer(t, store, nil, testInstance("inst1"))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/instances/inst1/databases/appdb/metrics", nil)
	s.Routes().ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	assert.Equal(t, "pg.db.", store.lastQuery.Metric)
	assert.Equal(t, "appdb", store.lastQuery.Labels["database"])

	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
	assert.JSONEq(t, "3", string(body["large_object_count"]))
	assert.JSONEq(t, "16384", string(body["large_object_size_bytes"]))
}

// The per-database view must read the keys the database collector stores, and
// count each series once although the query window spans two collection cycles.
func TestHandleGetDatabaseMetrics_StoredKeys(t *testing.T) {
	now := time.Now()
	earlier := now.Add(-5 * time.Minute)
	tbl := map[string]string{"database": "appdb", "schema": "public", "table": "orders"}
	idx := map[string]string{"database": "appdb", "schema": "public", "table": "orders", "index": "orders_old_idx"}
	fn := map[string]string{"database": "appdb", "schema": "public", "function": "f"}
	pt := func(metric string, v float64, labels map[string]string, ts time.Time) collector.MetricPoint {
		return collector.MetricPoint{InstanceID: "inst1", Metric: metric, Value: v, Labels: labels, Timestamp: ts}
	}
	// Newest first, as MetricStore.Query returns them.
	store := &mockStore{points: []collector.MetricPoint{
		pt("pg.db.table.total_bytes", 300, tbl, now),
		pt("pg.db.table.data_bytes", 200, tbl, now),
		pt("pg.db.bloat.table_ratio", 2.5, tbl, now),
		pt("pg.db.bloat.table_wasted_bytes", 120, tbl, now),
		pt("pg.db.index.scans", 7, idx, now),
		pt("pg.db.index.tuples_read", 70, idx, now),
		pt("pg.db.index.unused_scans", 0, idx, now),
		pt("pg.db.index.unused_size_bytes", 4096, idx, now),
		pt("pg.db.vacuum.autovacuum_age_seconds", 600, tbl, now),
		pt("pg.db.functions.calls", 11, fn, now),
		pt("pg.db.functions.total_time_ms", 22, fn, now),
		pt("pg.db.functions.self_time_ms", 3, fn, now),
		pt("pg.db.unlogged.size_bytes", 8192, tbl, now),
		pt("pg.db.unlogged.size_bytes", 8192, tbl, earlier),
		pt("pg.db.index.unused_scans", 0, idx, earlier),
		pt("pg.db.table.data_bytes", 100, tbl, earlier),
	}}
	s := newTestServer(t, store, nil, testInstance("inst1"))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/instances/inst1/databases/appdb/metrics", nil)
	s.Routes().ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var body databaseMetrics
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))

	require.Len(t, body.Tables, 1)
	assert.Equal(t, tableMetric{Schema: "public", Table: "orders", TotalBytes: 300, TableBytes: 200, BloatRatio: 2.5, WastedBytes: 120}, body.Tables[0])
	require.Len(t, body.Indexes, 1)
	assert.Equal(t, indexMetric{Schema: "public", Table: "orders", Index: "orders_old_idx", ScanCount: 7, TupRead: 70, Unused: true, UnusedBytes: 4096}, body.Indexes[0])
	require.Len(t, body.Vacuum, 1)
	assert.InDelta(t, 600, body.Vacuum[0].AutovacuumAgeSec, 0)
	require.Len(t, body.Functions, 1)
	assert.Equal(t, functionMetric{Schema: "public", Function: "f", Calls: 11, TotalTimeMs: 22, SelfTimeMs: 3}, body.Functions[0])
	assert.Equal(t, 1, body.UnusedIndexCount)
	assert.InDelta(t, 1, body.UnloggedCount, 0)
}
