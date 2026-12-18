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
