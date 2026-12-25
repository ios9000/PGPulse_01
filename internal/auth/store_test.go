//go:build integration

package auth_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/ios9000/PGPulse_01/internal/auth"
	"github.com/ios9000/PGPulse_01/internal/storage"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func setupIntegrationDB(t *testing.T) *pgxpool.Pool {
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
		t.Fatalf("get connection string: %v", err)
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

func TestPGUserStore_CreateAndGet(t *testing.T) {
	pool := setupIntegrationDB(t)
	store := auth.NewPGUserStore(pool)
	ctx := context.Background()

	created, err := store.Create(ctx, "testuser", "$2a$12$hash", string(auth.RoleDBA))
	if err != nil {
		t.Fatalf("Create error: %v", err)
	}
	if created.ID == 0 {
		t.Error("expected non-zero ID")
	}

	got, err := store.GetByUsername(ctx, "testuser")
	if err != nil {
		t.Fatalf("GetByUsername error: %v", err)
	}
	if got.Username != "testuser" {
		t.Errorf("Username = %q, want %q", got.Username, "testuser")
	}
}

func TestPGUserStore_GetByUsername_NotFound(t *testing.T) {
	pool := setupIntegrationDB(t)
	store := auth.NewPGUserStore(pool)

	_, err := store.GetByUsername(context.Background(), "nobody")
	if !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("error = %v, want ErrUserNotFound", err)
	}
}

func TestPGUserStore_Count(t *testing.T) {
	pool := setupIntegrationDB(t)
	store := auth.NewPGUserStore(pool)
	ctx := context.Background()

	count, err := store.Count(ctx)
	if err != nil {
		t.Fatalf("Count error: %v", err)
	}
	if count != 0 {
		t.Errorf("Count = %d, want 0 on fresh DB", count)
	}

	_, _ = store.Create(ctx, "user1", "hash", string(auth.RoleSuperAdmin))
	count, _ = store.Count(ctx)
	if count != 1 {
		t.Errorf("Count = %d, want 1 after insert", count)
	}
}

func TestPGUserStore_Update_KeepsLastSuperAdmin(t *testing.T) {
	pool := setupIntegrationDB(t)
	store := auth.NewPGUserStore(pool)
	ctx := context.Background()

	root, err := store.Create(ctx, "root", "hash", string(auth.RoleSuperAdmin))
	if err != nil {
		t.Fatalf("Create root: %v", err)
	}
	dba := string(auth.RoleDBA)
	inactive := false

	if err := store.Update(ctx, root.ID, auth.UpdateFields{Role: &dba}); !errors.Is(err, auth.ErrLastSuperAdmin) {
		t.Errorf("demote last super_admin: err = %v, want ErrLastSuperAdmin", err)
	}
	if err := store.Update(ctx, root.ID, auth.UpdateFields{Active: &inactive}); !errors.Is(err, auth.ErrLastSuperAdmin) {
		t.Errorf("deactivate last super_admin: err = %v, want ErrLastSuperAdmin", err)
	}
	if err := store.Delete(ctx, root.ID); !errors.Is(err, auth.ErrLastSuperAdmin) {
		t.Errorf("delete last super_admin: err = %v, want ErrLastSuperAdmin", err)
	}
	got, err := store.GetByID(ctx, root.ID)
	if err != nil || got.Role != string(auth.RoleSuperAdmin) || !got.Active {
		t.Fatalf("root after refused changes = %+v, err %v", got, err)
	}

	// With a second active super_admin the same changes are allowed.
	root2, err := store.Create(ctx, "root2", "hash", string(auth.RoleSuperAdmin))
	if err != nil {
		t.Fatalf("Create root2: %v", err)
	}
	if err := store.Update(ctx, root.ID, auth.UpdateFields{Role: &dba, Active: &inactive}); err != nil {
		t.Fatalf("demote root with root2 present: %v", err)
	}
	got, _ = store.GetByID(ctx, root.ID)
	if got.Role != dba || got.Active {
		t.Errorf("root after update = role %q active %v, want dba inactive", got.Role, got.Active)
	}
	// root2 is now the last one.
	if err := store.Delete(ctx, root2.ID); !errors.Is(err, auth.ErrLastSuperAdmin) {
		t.Errorf("delete root2: err = %v, want ErrLastSuperAdmin", err)
	}
	// An inactive super_admin does not count as a remaining one.
	super := string(auth.RoleSuperAdmin)
	if err := store.Update(ctx, root.ID, auth.UpdateFields{Role: &super}); err != nil {
		t.Fatalf("make root an inactive super_admin: %v", err)
	}
	if err := store.Update(ctx, root2.ID, auth.UpdateFields{Role: &dba}); !errors.Is(err, auth.ErrLastSuperAdmin) {
		t.Errorf("demote root2 with only an inactive super_admin left: err = %v, want ErrLastSuperAdmin", err)
	}

	if err := store.Update(ctx, 99999, auth.UpdateFields{Role: &dba}); !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("update unknown user: err = %v, want ErrUserNotFound", err)
	}
	if err := store.Delete(ctx, 99999); !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("delete unknown user: err = %v, want ErrUserNotFound", err)
	}
}

// Two super_admins demote each other at the same moment. Exactly one of the
// requests may succeed; without the lock both pass the count check.
func TestPGUserStore_Update_ConcurrentDemotion(t *testing.T) {
	pool := setupIntegrationDB(t)
	store := auth.NewPGUserStore(pool)
	ctx := context.Background()
	dba := string(auth.RoleDBA)
	super := string(auth.RoleSuperAdmin)

	a, err := store.Create(ctx, "a", "hash", super)
	if err != nil {
		t.Fatalf("Create a: %v", err)
	}
	b, err := store.Create(ctx, "b", "hash", super)
	if err != nil {
		t.Fatalf("Create b: %v", err)
	}

	for round := 0; round < 25; round++ {
		errs := make(chan error, 2)
		start := make(chan struct{})
		for _, id := range []int64{a.ID, b.ID} {
			go func(id int64) {
				<-start
				if round%2 == 0 {
					errs <- store.Update(ctx, id, auth.UpdateFields{Role: &dba})
				} else {
					errs <- store.Delete(ctx, id)
				}
			}(id)
		}
		close(start)
		var ok, refused int
		for i := 0; i < 2; i++ {
			switch err := <-errs; {
			case err == nil:
				ok++
			case errors.Is(err, auth.ErrLastSuperAdmin):
				refused++
			default:
				t.Fatalf("round %d: unexpected error: %v", round, err)
			}
		}
		if ok != 1 || refused != 1 {
			t.Fatalf("round %d: %d succeeded, %d refused; want 1 and 1", round, ok, refused)
		}
		n, err := store.CountActiveByRole(ctx, super)
		if err != nil || n != 1 {
			t.Fatalf("round %d: active super_admins = %d (err %v), want 1", round, n, err)
		}
		// Restore two super_admins for the next round.
		if _, err := pool.Exec(ctx, `DELETE FROM users`); err != nil {
			t.Fatal(err)
		}
		if a, err = store.Create(ctx, "a", "hash", super); err != nil {
			t.Fatal(err)
		}
		if b, err = store.Create(ctx, "b", "hash", super); err != nil {
			t.Fatal(err)
		}
	}
}

// Security fix 9: the token version moves on exactly when issued tokens must
// stop working, and the user's refresh tokens go with it.
func TestPGUserStore_TokenVersion(t *testing.T) {
	pool := setupIntegrationDB(t)
	store := auth.NewPGUserStore(pool)
	ctx := context.Background()

	if _, err := store.Create(ctx, "root", "hash", string(auth.RoleSuperAdmin)); err != nil {
		t.Fatalf("Create root: %v", err)
	}
	u, err := store.Create(ctx, "dana", "hash", string(auth.RoleDBA))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if u.TokenVersion != 1 {
		t.Fatalf("TokenVersion of a new user = %d, want 1", u.TokenVersion)
	}

	version := func() int64 {
		t.Helper()
		got, err := store.GetByID(ctx, u.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		return got.TokenVersion
	}
	refreshTokens := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx,
			`SELECT count(*) FROM auth_refresh_tokens WHERE user_id = $1`, u.ID).Scan(&n); err != nil {
			t.Fatalf("count refresh tokens: %v", err)
		}
		return n
	}
	save := func(id string) {
		t.Helper()
		if err := store.SaveRefreshToken(ctx, id, u.ID, time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("SaveRefreshToken: %v", err)
		}
	}

	dba := string(auth.RoleDBA)
	appAdmin := string(auth.RoleAppAdmin)
	active, inactive := true, false
	steps := []struct {
		name     string
		do       func() error
		wantBump bool
	}{
		{"update with the same role", func() error { return store.Update(ctx, u.ID, auth.UpdateFields{Role: &dba}) }, false},
		{"update with the same active flag", func() error { return store.Update(ctx, u.ID, auth.UpdateFields{Active: &active}) }, false},
		{"last login", func() error { return store.UpdateLastLogin(ctx, u.ID) }, false},
		{"role change", func() error { return store.Update(ctx, u.ID, auth.UpdateFields{Role: &appAdmin}) }, true},
		{"deactivation", func() error { return store.Update(ctx, u.ID, auth.UpdateFields{Active: &inactive}) }, true},
		{"reactivation", func() error { return store.Update(ctx, u.ID, auth.UpdateFields{Active: &active}) }, true},
		{"password change", func() error { return store.UpdatePassword(ctx, u.ID, "hash2") }, true},
		{"explicit revocation", func() error { return store.RevokeTokens(ctx, u.ID) }, true},
	}
	for i, step := range steps {
		save("step-" + step.name)
		before := version()
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		after := version()
		switch {
		case step.wantBump && after != before+1:
			t.Errorf("%s: token version %d -> %d, want +1", step.name, before, after)
		case !step.wantBump && after != before:
			t.Errorf("%s: token version %d -> %d, want unchanged", step.name, before, after)
		}
		if step.wantBump && refreshTokens() != 0 {
			t.Errorf("%s: %d refresh tokens left, want 0", step.name, refreshTokens())
		}
		if !step.wantBump && refreshTokens() == 0 {
			t.Errorf("%s (step %d): refresh tokens were removed", step.name, i)
		}
	}

	// Deleting the user removes its refresh tokens.
	save("before-delete")
	if err := store.Delete(ctx, u.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if refreshTokens() != 0 {
		t.Errorf("%d refresh tokens left after the user was deleted", refreshTokens())
	}
}

func TestPGUserStore_RefreshTokenUsedOnce(t *testing.T) {
	pool := setupIntegrationDB(t)
	store := auth.NewPGUserStore(pool)
	ctx := context.Background()

	u, err := store.Create(ctx, "dana", "hash", string(auth.RoleDBA))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	other, err := store.Create(ctx, "eve", "hash", string(auth.RoleDBA))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	consume := func(id string, userID int64) auth.RefreshUse {
		t.Helper()
		use, err := store.ConsumeRefreshToken(ctx, id, userID)
		if err != nil {
			t.Fatalf("ConsumeRefreshToken(%s): %v", id, err)
		}
		return use
	}

	if err := store.SaveRefreshToken(ctx, "tok-1", u.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("SaveRefreshToken: %v", err)
	}
	if got := consume("tok-1", other.ID).Outcome; got != auth.RefreshUnknown {
		t.Errorf("another user's token: outcome = %v, want RefreshUnknown", got)
	}
	if got := consume("tok-1", u.ID).Outcome; got != auth.RefreshConsumed {
		t.Errorf("first use: outcome = %v, want RefreshConsumed", got)
	}
	second := consume("tok-1", u.ID)
	if second.Outcome != auth.RefreshReused {
		t.Errorf("second use: outcome = %v, want RefreshReused", second.Outcome)
	}
	if second.SinceFirstUse < 0 || second.SinceFirstUse > time.Minute {
		t.Errorf("second use: SinceFirstUse = %v, want a small positive duration", second.SinceFirstUse)
	}
	// An earlier first use is reported as such.
	if _, err := pool.Exec(ctx,
		`UPDATE auth_refresh_tokens SET consumed_at = now() - interval '5 minutes' WHERE token_id = 'tok-1'`); err != nil {
		t.Fatal(err)
	}
	if got := consume("tok-1", u.ID).SinceFirstUse; got < 4*time.Minute || got > 6*time.Minute {
		t.Errorf("SinceFirstUse = %v, want about 5 minutes", got)
	}

	if got := consume("never-issued", u.ID).Outcome; got != auth.RefreshUnknown {
		t.Errorf("unknown token: outcome = %v, want RefreshUnknown", got)
	}

	// An expired token cannot be used, and the next save removes it.
	if err := store.SaveRefreshToken(ctx, "tok-expired", u.ID, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("SaveRefreshToken: %v", err)
	}
	if got := consume("tok-expired", u.ID).Outcome; got != auth.RefreshUnknown {
		t.Errorf("expired token: outcome = %v, want RefreshUnknown", got)
	}
	if err := store.SaveRefreshToken(ctx, "tok-2", u.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("SaveRefreshToken: %v", err)
	}
	var expired int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM auth_refresh_tokens WHERE token_id = 'tok-expired'`).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	if expired != 0 {
		t.Error("expired refresh token was not removed by the next save")
	}

	// Sign-out forgets the token.
	if err := store.DeleteRefreshToken(ctx, "tok-2", u.ID); err != nil {
		t.Fatalf("DeleteRefreshToken: %v", err)
	}
	if got := consume("tok-2", u.ID).Outcome; got != auth.RefreshUnknown {
		t.Errorf("deleted token: outcome = %v, want RefreshUnknown", got)
	}
}

// Of many concurrent requests with one refresh token, exactly one may be
// given a new pair.
func TestPGUserStore_RefreshTokenConcurrentUse(t *testing.T) {
	pool := setupIntegrationDB(t)
	store := auth.NewPGUserStore(pool)
	ctx := context.Background()

	u, err := store.Create(ctx, "dana", "hash", string(auth.RoleDBA))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.SaveRefreshToken(ctx, "tok", u.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("SaveRefreshToken: %v", err)
	}

	const workers = 8
	outcomes := make(chan auth.RefreshOutcome, workers)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		go func() {
			<-start
			use, err := store.ConsumeRefreshToken(ctx, "tok", u.ID)
			if err != nil {
				t.Errorf("ConsumeRefreshToken: %v", err)
			}
			outcomes <- use.Outcome
		}()
	}
	close(start)
	consumed := 0
	for i := 0; i < workers; i++ {
		if <-outcomes == auth.RefreshConsumed {
			consumed++
		}
	}
	if consumed != 1 {
		t.Errorf("%d requests consumed the token, want exactly 1", consumed)
	}
}
