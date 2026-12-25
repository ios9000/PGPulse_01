//go:build integration

package settings_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/ios9000/PGPulse_01/internal/settings"
	"github.com/ios9000/PGPulse_01/internal/storage"
)

const conninfo = "host=primary user=repl password=ReplSecret1"

func setupSettingsDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	pgc, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("pgpulse_test"),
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
	pool, err := storage.NewPool(ctx, dsn)
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	t.Cleanup(pool.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := storage.Migrate(ctx, pool, logger, storage.MigrateOptions{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return pool
}

// rawSettings returns the settings column of every stored snapshot as text.
func rawSettings(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var all string
	if err := pool.QueryRow(context.Background(),
		`SELECT COALESCE(string_agg(settings::text, ' '), '') FROM settings_snapshots`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	return all
}

// The secret must not reach the metadata database, must not come back from a
// read, and a change of the value must still show in a diff.
func TestPGSnapshotStore_SecretsNeverStored(t *testing.T) {
	pool := setupSettingsDB(t)
	ctx := context.Background()
	store := settings.NewPGSnapshotStore(pool)

	in := map[string]settings.SettingValue{
		"primary_conninfo": {Setting: conninfo, Source: "configuration file"},
		"archive_command":  {Setting: "wal-g --token=abc123 wal-push %p"},
		"work_mem":         {Setting: "4096", Unit: "kB"},
	}
	if err := store.SaveSnapshot(ctx, settings.Snapshot{InstanceID: "i", CapturedAt: time.Now().Add(-time.Minute),
		TriggerType: "manual", Settings: in}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if in["primary_conninfo"].Setting != conninfo {
		t.Error("SaveSnapshot modified the caller's map")
	}
	raw := rawSettings(t, pool)
	for _, secret := range []string{"ReplSecret1", "abc123", "host=primary"} {
		if strings.Contains(raw, secret) {
			t.Errorf("stored snapshot contains %q", secret)
		}
	}

	first, err := store.LatestSnapshot(ctx, "i")
	if err != nil {
		t.Fatalf("latest: %v", err)
	}
	if got := first.Settings["primary_conninfo"]; !strings.HasPrefix(got.Setting, "<redacted ") || got.Source != "configuration file" {
		t.Errorf("primary_conninfo read back as %+v", got)
	}
	if got := first.Settings["work_mem"]; got.Setting != "4096" || got.Unit != "kB" {
		t.Errorf("work_mem read back as %+v", got)
	}

	// Same value again, from a new store (as after a restart): no change.
	// Then a new password: a change, without either value.
	restarted := settings.NewPGSnapshotStore(pool)
	if err := restarted.SaveSnapshot(ctx, settings.Snapshot{InstanceID: "i", CapturedAt: time.Now().Add(-30 * time.Second),
		TriggerType: "scheduled", Settings: in}); err != nil {
		t.Fatal(err)
	}
	second, _ := restarted.LatestSnapshot(ctx, "i")
	if d := settings.DiffSnapshots(first.Settings, second.Settings); len(d.Changed) != 0 {
		t.Errorf("unchanged settings diff as changed after a restart: %+v", d.Changed)
	}
	in["primary_conninfo"] = settings.SettingValue{Setting: "host=primary user=repl password=Rotated2"}
	if err := restarted.SaveSnapshot(ctx, settings.Snapshot{InstanceID: "i", CapturedAt: time.Now(),
		TriggerType: "scheduled", Settings: in}); err != nil {
		t.Fatal(err)
	}
	third, _ := restarted.LatestSnapshot(ctx, "i")
	d := settings.DiffSnapshots(second.Settings, third.Settings)
	if len(d.Changed) != 1 || d.Changed[0].Name != "primary_conninfo" {
		t.Fatalf("diff = %+v, want primary_conninfo changed", d.Changed)
	}
	if s := d.Changed[0].OldValue + d.Changed[0].NewValue; strings.Contains(s, "Secret") || strings.Contains(s, "Rotated") {
		t.Errorf("diff leaks a value: %+v", d.Changed[0])
	}
}

// Snapshots written by an older version hold the secret in clear text.
func TestPGSnapshotStore_RedactStored(t *testing.T) {
	pool := setupSettingsDB(t)
	ctx := context.Background()

	legacy, _ := json.Marshal(map[string]settings.SettingValue{
		"primary_conninfo": {Setting: conninfo},
		"restore_command":  {Setting: "sshpass -p hunter2 scp b:/wal/%f %p"},
		"work_mem":         {Setting: "4096", Unit: "kB"},
	})
	clean, _ := json.Marshal(map[string]settings.SettingValue{"work_mem": {Setting: "4096", Unit: "kB"}})
	const total = 120 // more than two scrub batches
	for i := 0; i < total; i++ {
		body := legacy
		if i%3 == 0 {
			body = clean
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO settings_snapshots (instance_id, captured_at, trigger_type, settings)
			VALUES ('i', now() - make_interval(mins => $1), 'scheduled', $2)`, total-i, body); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(rawSettings(t, pool), "ReplSecret1") {
		t.Fatal("test setup: legacy rows should hold the secret")
	}

	store := settings.NewPGSnapshotStore(pool)

	// Even before the cleanup runs, a read does not return the secret.
	snap, err := store.LatestSnapshot(ctx, "i")
	if err != nil {
		t.Fatalf("latest: %v", err)
	}
	if strings.Contains(snap.Settings["primary_conninfo"].Setting, "ReplSecret1") {
		t.Error("a legacy snapshot was read back with its secret")
	}

	n, err := store.RedactStored(ctx)
	if err != nil {
		t.Fatalf("RedactStored: %v", err)
	}
	if want := total - total/3; n != want {
		t.Errorf("rewritten = %d, want %d", n, want)
	}
	raw := rawSettings(t, pool)
	for _, secret := range []string{"ReplSecret1", "hunter2", "host=primary"} {
		if strings.Contains(raw, secret) {
			t.Errorf("after RedactStored the database still contains %q", secret)
		}
	}
	var workMem int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM settings_snapshots WHERE settings->'work_mem'->>'setting' = '4096'`).Scan(&workMem); err != nil || workMem != total {
		t.Errorf("snapshots with work_mem intact = %d (err %v), want %d", workMem, err, total)
	}

	// Every legacy row got the same fingerprint, so old diffs stay quiet.
	var distinct int
	if err := pool.QueryRow(ctx, `SELECT count(DISTINCT settings->'primary_conninfo'->>'setting')
		FROM settings_snapshots WHERE settings ? 'primary_conninfo'`).Scan(&distinct); err != nil || distinct != 1 {
		t.Errorf("distinct primary_conninfo fingerprints = %d (err %v), want 1", distinct, err)
	}

	// It runs once.
	if n, err := store.RedactStored(ctx); err != nil || n != 0 {
		t.Errorf("second RedactStored = %d, %v; want 0, nil", n, err)
	}
	if n, err := settings.NewPGSnapshotStore(pool).RedactStored(ctx); err != nil || n != 0 {
		t.Errorf("RedactStored from a new store = %d, %v; want 0, nil", n, err)
	}
}

// Cleanup deletes snapshots older than the retention period, but never the
// newest snapshot of an instance.
func TestPGSnapshotStore_Cleanup(t *testing.T) {
	pool := setupSettingsDB(t)
	ctx := context.Background()
	store := settings.NewPGSnapshotStore(pool)

	insert := func(instance string, age time.Duration) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO settings_snapshots (instance_id, captured_at, trigger_type) VALUES ($1, $2, 'manual')`,
			instance, time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	day := 24 * time.Hour
	insert("active", 200*day)
	insert("active", 100*day)
	insert("active", 10*day)
	insert("active", time.Hour)
	insert("stale", 300*day)
	insert("stale", 200*day) // newest of its instance: kept although expired

	deleted, err := store.Cleanup(ctx, 90*day)
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if deleted != 3 {
		t.Errorf("deleted = %d, want 3", deleted)
	}
	for instance, want := range map[string]int{"active": 2, "stale": 1} {
		var got int
		if err := pool.QueryRow(ctx,
			`SELECT count(*) FROM settings_snapshots WHERE instance_id = $1`, instance).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: %d snapshots left, want %d", instance, got, want)
		}
	}
	latest, err := store.LatestSnapshot(ctx, "stale")
	if err != nil || latest == nil {
		t.Fatalf("LatestSnapshot(stale) = %v, %v; want the kept snapshot", latest, err)
	}

	if again, err := store.Cleanup(ctx, 90*day); err != nil || again != 0 {
		t.Errorf("second Cleanup = %d, %v; want 0, nil", again, err)
	}
}
