package forecast

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/ios9000/PGPulse_01/internal/collector"
)

func TestAppendSample_RingBuffer(t *testing.T) {
	op := &TrackedOperation{}
	for i := 0; i < 15; i++ {
		appendSample(op, ProgressSample{PctDone: float64(i)}, 10)
	}
	if len(op.Samples) != 10 {
		t.Fatalf("expected 10 samples, got %d", len(op.Samples))
	}
	// Oldest should be 5 (0-4 evicted).
	if op.Samples[0].PctDone != 5 {
		t.Errorf("expected oldest sample PctDone=5, got %f", op.Samples[0].PctDone)
	}
	if op.Samples[9].PctDone != 14 {
		t.Errorf("expected newest sample PctDone=14, got %f", op.Samples[9].PctDone)
	}
}

func TestClassifyOutcome_Completed(t *testing.T) {
	tracker := &OperationTracker{}
	op := &TrackedOperation{
		StartedAt:  time.Now().Add(-5 * time.Minute),
		LastSeenAt: time.Now(),
		Samples:    []ProgressSample{{PctDone: 100.0}},
	}
	if outcome := tracker.classifyOutcome(op); outcome != "completed" {
		t.Errorf("expected 'completed', got %q", outcome)
	}
}

func TestClassifyOutcome_Disappeared(t *testing.T) {
	tracker := &OperationTracker{}
	op := &TrackedOperation{
		StartedAt:  time.Now().Add(-5 * time.Minute),
		LastSeenAt: time.Now(),
		Samples:    []ProgressSample{{PctDone: 45.0}},
	}
	if outcome := tracker.classifyOutcome(op); outcome != "disappeared" {
		t.Errorf("expected 'disappeared', got %q", outcome)
	}
}

func TestClassifyOutcome_Unknown(t *testing.T) {
	tracker := &OperationTracker{}
	op := &TrackedOperation{
		StartedAt:  time.Now(),
		LastSeenAt: time.Now().Add(1 * time.Second),
		Samples:    []ProgressSample{{PctDone: 5.0}},
	}
	if outcome := tracker.classifyOutcome(op); outcome != "unknown" {
		t.Errorf("expected 'unknown', got %q", outcome)
	}
}

func TestClassifyOutcome_EmptySamples(t *testing.T) {
	tracker := &OperationTracker{}
	op := &TrackedOperation{}
	if outcome := tracker.classifyOutcome(op); outcome != "unknown" {
		t.Errorf("expected 'unknown', got %q", outcome)
	}
}

func TestAtoi(t *testing.T) {
	tests := []struct {
		input string
		want  int
	}{
		{"123", 123},
		{"0", 0},
		{"", 0},
		{"42abc", 42},
	}
	for _, tt := range tests {
		if got := atoi(tt.input); got != tt.want {
			t.Errorf("atoi(%q) = %d, want %d", tt.input, got, tt.want)
		}
	}
}

func TestDebounce_SingleMissDoesNotFinalize(t *testing.T) {
	op := &TrackedOperation{
		InstanceID:  "test",
		PID:         100,
		Operation:   "vacuum",
		MissedPolls: 0,
		Samples:     []ProgressSample{{PctDone: 50.0}},
	}
	// Simulate one missed poll.
	op.MissedPolls++
	if op.MissedPolls >= 2 {
		t.Fatal("operation should NOT be finalized after 1 missed poll")
	}

	// Simulate second missed poll.
	op.MissedPolls++
	if op.MissedPolls < 2 {
		t.Fatal("operation SHOULD be finalized after 2 missed polls")
	}
}

// progressPoints builds one collection cycle of vacuum progress the way the
// collectors store it: "pg."-prefixed keys and a "table_name" label.
func progressPoints(ts time.Time, pct, blksVacuumed float64) (completion, work collector.MetricPoint) {
	labels := map[string]string{"pid": "4242", "datname": "mydb", "table_name": "public.orders", "phase": "vacuuming heap"}
	completion = collector.MetricPoint{
		InstanceID: "inst-1", Metric: "pg.progress.vacuum.completion_pct", Value: pct, Labels: labels, Timestamp: ts,
	}
	work = collector.MetricPoint{
		InstanceID: "inst-1", Metric: "pg.progress.vacuum.heap_blks_vacuumed", Value: blksVacuumed, Labels: labels, Timestamp: ts,
	}
	return completion, work
}

func TestTrackerTick_ReadsCollectorKeys(t *testing.T) {
	now := time.Now()
	c1, w1 := progressPoints(now.Add(-20*time.Second), 10, 100)
	c2, w2 := progressPoints(now.Add(-10*time.Second), 20, 200)
	store := &mockMetricStore{points: map[string][]collector.MetricPoint{
		c1.Metric: {c1, c2},
		w1.Metric: {w1, w2},
	}}
	tracker := NewOperationTracker(store, &NullForecastStore{}, nil, 15*time.Second, 10, slog.Default())

	tracker.tick(context.Background())

	ops := tracker.GetActiveOps("inst-1")
	if len(ops) != 1 {
		t.Fatalf("expected 1 active operation, got %d", len(ops))
	}
	op := ops[0]
	if op.Operation != "vacuum" || op.PID != 4242 || op.Database != "mydb" || op.Table != "public.orders" {
		t.Errorf("unexpected operation: %+v", op)
	}
	if len(op.Samples) != 1 {
		t.Fatalf("expected 1 sample, got %d", len(op.Samples))
	}
	// The newest point in the window wins, whatever order the store returns.
	if got := op.Samples[0]; got.PctDone != 20 || got.WorkDone != 200 {
		t.Errorf("sample = %+v, want PctDone=20 WorkDone=200", got)
	}
}

func TestTrackerTick_NoDuplicateSamples(t *testing.T) {
	now := time.Now()
	c1, w1 := progressPoints(now.Add(-10*time.Second), 10, 100)
	store := &mockMetricStore{points: map[string][]collector.MetricPoint{
		c1.Metric: {c1},
		w1.Metric: {w1},
	}}
	tracker := NewOperationTracker(store, &NullForecastStore{}, nil, 15*time.Second, 10, slog.Default())

	tracker.tick(context.Background())
	tracker.tick(context.Background()) // same collection cycle still in the window

	if n := len(tracker.GetActiveOps("inst-1")[0].Samples); n != 1 {
		t.Fatalf("expected 1 sample after a tick with no new data, got %d", n)
	}

	c2, w2 := progressPoints(now.Add(-1*time.Second), 30, 300)
	store.points[c1.Metric] = append(store.points[c1.Metric], c2)
	store.points[w1.Metric] = append(store.points[w1.Metric], w2)
	tracker.tick(context.Background())

	samples := tracker.GetActiveOps("inst-1")[0].Samples
	if len(samples) != 2 || samples[1].PctDone != 30 || samples[1].WorkDone != 300 {
		t.Fatalf("samples = %+v, want second sample PctDone=30 WorkDone=300", samples)
	}
}

// The progress collectors run every 60s by default while the tracker polls
// every 15s. An operation must stay active between two collections.
func TestTrackerTick_SurvivesCollectionGap(t *testing.T) {
	c1, w1 := progressPoints(time.Now().Add(-100*time.Second), 10, 100)
	store := &mockMetricStore{points: map[string][]collector.MetricPoint{
		c1.Metric: {c1},
		w1.Metric: {w1},
	}}
	fs := &countingForecastStore{}
	tracker := NewOperationTracker(store, fs, nil, 15*time.Second, 10, slog.Default())

	for i := 0; i < 4; i++ {
		tracker.tick(context.Background())
	}

	if n := len(tracker.GetActiveOps("inst-1")); n != 1 {
		t.Fatalf("expected the operation to stay active across the collection gap, got %d active", n)
	}
	if fs.written != 0 {
		t.Fatalf("operation was finalized %d time(s) while still running", fs.written)
	}
}

func TestTrackerTick_FinalizesAfterProgressStops(t *testing.T) {
	c1, w1 := progressPoints(time.Now().Add(-10*time.Second), 60, 600)
	store := &mockMetricStore{points: map[string][]collector.MetricPoint{
		c1.Metric: {c1},
		w1.Metric: {w1},
	}}
	fs := &countingForecastStore{}
	tracker := NewOperationTracker(store, fs, nil, 15*time.Second, 10, slog.Default())
	tracker.tick(context.Background())

	// The operation ends: no progress rows are collected any more.
	store.points = nil
	tracker.tick(context.Background()) // first miss is tolerated
	if fs.written != 0 {
		t.Fatalf("finalized after a single missed poll")
	}
	tracker.tick(context.Background())

	if fs.written != 1 || len(tracker.GetActiveOps("inst-1")) != 0 {
		t.Fatalf("expected 1 finalized operation and none active, got written=%d active=%d",
			fs.written, len(tracker.GetActiveOps("inst-1")))
	}
}

type countingForecastStore struct {
	NullForecastStore
	written int
}

func (s *countingForecastStore) WriteOperation(_ context.Context, _ *MaintenanceOperation) error {
	s.written++
	return nil
}
