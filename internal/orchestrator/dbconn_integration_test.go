//go:build integration

package orchestrator

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// A database whose name looks like DSN keywords, on an instance registered
// with a keyword/value DSN. This is the second path in review finding 3.3: a
// database user with CREATEDB could redirect the per-database collectors.
// The connection must stay on the monitored server and land in that database.
func TestConnConfigForDB_HostileDatabaseNameStaysOnServer(t *testing.T) {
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
	host, err := pgc.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := pgc.MappedPort(ctx, "5432/tcp")
	if err != nil {
		t.Fatal(err)
	}
	kv := fmt.Sprintf("host=%s port=%s user=pgpulse password=secret dbname=postgres sslmode=disable", host, port.Port())

	admin, err := pgx.Connect(ctx, kv)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = admin.Close(ctx) }()

	// 203.0.113.7 is TEST-NET-3: nothing answers there, so a redirected
	// connection would fail or hang instead of passing by accident.
	const hostile = "x host=203.0.113.7 port=6543 sslmode=disable"
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{hostile}.Sanitize()); err != nil {
		t.Fatalf("create database: %v", err)
	}

	connCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cfg, err := connConfigForDB(kv, hostile)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(connCtx, cfg)
	if err != nil {
		t.Fatalf("connect to the hostile-named database: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var current string
	if err := conn.QueryRow(connCtx, "SELECT current_database()").Scan(&current); err != nil {
		t.Fatal(err)
	}
	if current != hostile {
		t.Errorf("current_database() = %q, want %q", current, hostile)
	}

	poolCfg, err := poolConfigForDB(kv, hostile)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(connCtx, poolCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := pool.QueryRow(connCtx, "SELECT current_database()").Scan(&current); err != nil {
		t.Fatalf("pool query: %v", err)
	}
	if current != hostile {
		t.Errorf("pool current_database() = %q, want %q", current, hostile)
	}
}
