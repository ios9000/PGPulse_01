package orchestrator

import (
	"context"
	"errors"
	"testing"
	"time"
)

func shortAcquireTimeout(t *testing.T) {
	t.Helper()
	old := apiAcquireTimeout
	apiAcquireTimeout = 50 * time.Millisecond
	t.Cleanup(func() { apiAcquireTimeout = old })
}

func TestAPIConns_DedicatedSlotLimit(t *testing.T) {
	shortAcquireTimeout(t)
	ac := &apiConns{slots: make(chan struct{}, apiDedicatedConns)}
	ctx := context.Background()

	for i := 0; i < apiDedicatedConns; i++ {
		if err := ac.acquireSlot(ctx, "x"); err != nil {
			t.Fatalf("slot %d: %v", i, err)
		}
	}

	err := ac.acquireSlot(ctx, "x")
	var busy *BusyError
	if !errors.As(err, &busy) || !busy.InstanceBusy() || busy.InstanceID != "x" {
		t.Fatalf("acquire past the limit: err = %v, want *BusyError for x", err)
	}

	ac.releaseSlot()
	if err := ac.acquireSlot(ctx, "x"); err != nil {
		t.Errorf("acquire after a release: %v", err)
	}
}

func TestAPIConns_AcquireSlotHonoursContext(t *testing.T) {
	ac := &apiConns{slots: make(chan struct{}, 1)}
	ac.slots <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ac.acquireSlot(ctx, "x"); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestAPIConnSet_Lifecycle(t *testing.T) {
	var set apiConnSet
	const dsnA = "postgres://u@127.0.0.1:1/a"
	const dsnB = "postgres://u@127.0.0.1:1/b"

	first, err := set.get("x", dsnA)
	if err != nil {
		t.Fatal(err)
	}
	if got := first.pool.Config().MaxConns; got != apiReadPoolSize {
		t.Errorf("pool MaxConns = %d, want %d", got, apiReadPoolSize)
	}
	params := first.pool.Config().ConnConfig.RuntimeParams
	if params["statement_timeout"] != apiReadStatementTimeout || params["application_name"] != "pgpulse_api" {
		t.Errorf("runtime params = %v", params)
	}

	again, err := set.get("x", dsnA)
	if err != nil || again != first {
		t.Errorf("same DSN: got a different pool (err = %v)", err)
	}
	changed, err := set.get("x", dsnB)
	if err != nil || changed == first {
		t.Errorf("changed DSN: pool was not replaced (err = %v)", err)
	}

	if _, err := set.get("y", dsnA); err != nil {
		t.Fatal(err)
	}
	set.prune(func(id string) bool { return id == "x" })
	if _, ok := set.byID["y"]; ok {
		t.Error("prune kept an instance it should drop")
	}
	if _, ok := set.byID["x"]; !ok {
		t.Error("prune dropped an instance it should keep")
	}

	set.closeAll()
	if _, err := set.get("x", dsnA); err == nil {
		t.Error("get after closeAll: want an error")
	}
}
