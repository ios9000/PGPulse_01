//go:build integration

package orchestrator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/ios9000/PGPulse_01/internal/config"
)

// Review findings 7.2 and 7.3 against a real server: API reads share a small
// pool whose statement timeout is in force, and neither reads nor dedicated
// connections can exceed their per-instance limit.
func TestAPIConnections_PooledCappedAndTimed(t *testing.T) {
	ctx := context.Background()
	pgc, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("postgres"),
		postgres.WithUsername("pgpulse"),
		postgres.WithPassword("secret"),
		postgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() { _ = pgc.Terminate(ctx) })
	dsn, err := pgc.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}

	shortAcquireTimeout(t)
	apiAcquireTimeout = 500 * time.Millisecond

	cfg := config.Config{Instances: []config.InstanceConfig{{ID: "pg", DSN: dsn}}}
	orch := New(cfg, &mockStore{}, discardLogger(), nil, nil)
	t.Cleanup(orch.Stop)

	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	apiBackends := func() int {
		var n int
		if err := admin.QueryRow(ctx,
			"SELECT count(*) FROM pg_stat_activity WHERE application_name = 'pgpulse_api'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// 7.3: the timeout is set for the session and cancels a slow statement.
	conn, err := orch.ReadConnFor(ctx, "pg")
	if err != nil {
		t.Fatalf("ReadConnFor: %v", err)
	}
	var timeout string
	if err := conn.QueryRow(ctx, "SHOW statement_timeout").Scan(&timeout); err != nil {
		t.Fatal(err)
	}
	if timeout != "5s" {
		t.Errorf("statement_timeout = %q, want 5s", timeout)
	}
	start := time.Now()
	_, err = conn.Exec(ctx, "SELECT pg_sleep(8)")
	if err == nil || time.Since(start) > 7*time.Second {
		t.Errorf("pg_sleep(8): err = %v after %s, want a statement timeout near 5s", err, time.Since(start))
	}
	conn.Release()

	// 7.2: sequential reads reuse one backend instead of dialling each time.
	pids := map[uint32]bool{}
	for i := 0; i < 10; i++ {
		c, err := orch.ReadConnFor(ctx, "pg")
		if err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		pids[c.Conn().PgConn().PID()] = true
		c.Release()
	}
	if len(pids) != 1 {
		t.Errorf("10 sequential reads used %d backends, want 1", len(pids))
	}

	// 7.2: the read pool is capped.
	var held []*pgxpool.Conn
	for i := 0; i < apiReadPoolSize; i++ {
		c, err := orch.ReadConnFor(ctx, "pg")
		if err != nil {
			t.Fatalf("read conn %d: %v", i, err)
		}
		held = append(held, c)
	}
	var busy *BusyError
	if _, err := orch.ReadConnFor(ctx, "pg"); !errors.As(err, &busy) {
		t.Errorf("read past the pool size: err = %v, want *BusyError", err)
	}

	// 7.2: dedicated connections are capped as well, per instance.
	var dedicated []*pgx.Conn
	for i := 0; i < apiDedicatedConns; i++ {
		var c *pgx.Conn
		if i%2 == 0 {
			c, err = orch.ConnFor(ctx, "pg")
		} else {
			c, err = orch.ConnForDB(ctx, "pg", "template1")
		}
		if err != nil {
			t.Fatalf("dedicated conn %d: %v", i, err)
		}
		dedicated = append(dedicated, c)
	}
	if _, err := orch.ConnFor(ctx, "pg"); !errors.As(err, &busy) {
		t.Errorf("ConnFor past the limit: err = %v, want *BusyError", err)
	}
	if _, err := orch.ConnForDB(ctx, "pg", "postgres"); !errors.As(err, &busy) {
		t.Errorf("ConnForDB past the limit: err = %v, want *BusyError", err)
	}

	if got, want := apiBackends(), apiReadPoolSize+apiDedicatedConns; got != want {
		t.Errorf("API backends at the limit = %d, want %d", got, want)
	}

	// Closing a dedicated connection frees its slot.
	_ = dedicated[0].Close(ctx)
	c, err := orch.ConnFor(ctx, "pg")
	if err != nil {
		t.Fatalf("ConnFor after a close: %v", err)
	}
	_ = c.Close(ctx)
	_ = dedicated[1].Close(ctx)

	// Releasing a pooled connection makes it available again.
	held[0].Release()
	c2, err := orch.ReadConnFor(ctx, "pg")
	if err != nil {
		t.Fatalf("ReadConnFor after a release: %v", err)
	}
	c2.Release()
	for _, h := range held[1:] {
		h.Release()
	}

	// An unknown instance is still refused.
	if _, err := orch.ReadConnFor(ctx, "nope"); err == nil {
		t.Error("ReadConnFor for an unknown instance: want an error")
	}
}
