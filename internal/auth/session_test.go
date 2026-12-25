package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSessionGuard_Check(t *testing.T) {
	user := &User{ID: 1, Active: true, TokenVersion: 4}
	tests := []struct {
		name    string
		claims  Claims
		wantErr error
	}{
		{"matching version", Claims{UserID: 1, TokenVersion: 4}, nil},
		{"older version", Claims{UserID: 1, TokenVersion: 3}, ErrTokenRevoked},
		{"newer version", Claims{UserID: 1, TokenVersion: 5}, ErrTokenRevoked},
		{"unknown user", Claims{UserID: 2, TokenVersion: 4}, ErrTokenRevoked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			guard := NewSessionGuard(newFakeUsers(user), time.Minute)
			err := guard.Check(context.Background(), &tt.claims)
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("Check() = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestSessionGuard_InactiveUser(t *testing.T) {
	user := &User{ID: 1, Active: false, TokenVersion: 1}
	guard := NewSessionGuard(newFakeUsers(user), time.Minute)
	if err := guard.Check(context.Background(), &Claims{UserID: 1, TokenVersion: 1}); !errors.Is(err, ErrTokenRevoked) {
		t.Errorf("Check() = %v, want ErrTokenRevoked", err)
	}
}

func TestSessionGuard_CachesWithinTTL(t *testing.T) {
	user := &User{ID: 1, Active: true, TokenVersion: 1}
	users := newFakeUsers(user)
	guard := NewSessionGuard(users, time.Minute)
	now := time.Unix(1_800_000_000, 0)
	guard.now = func() time.Time { return now }
	claims := &Claims{UserID: 1, TokenVersion: 1}
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		if err := guard.Check(ctx, claims); err != nil {
			t.Fatalf("Check() = %v", err)
		}
	}
	if users.lookups != 1 {
		t.Errorf("lookups = %d, want 1 within the TTL", users.lookups)
	}

	// A change made behind the guard's back is picked up once the TTL passes.
	user.TokenVersion = 2
	if err := guard.Check(ctx, claims); err != nil {
		t.Errorf("Check() within TTL = %v, want cached nil", err)
	}
	now = now.Add(time.Minute)
	if err := guard.Check(ctx, claims); !errors.Is(err, ErrTokenRevoked) {
		t.Errorf("Check() after TTL = %v, want ErrTokenRevoked", err)
	}
	if users.lookups != 2 {
		t.Errorf("lookups = %d, want 2", users.lookups)
	}
}

func TestSessionGuard_InvalidateTakesEffectAtOnce(t *testing.T) {
	user := &User{ID: 1, Active: true, TokenVersion: 1}
	guard := NewSessionGuard(newFakeUsers(user), time.Hour)
	claims := &Claims{UserID: 1, TokenVersion: 1}
	ctx := context.Background()

	if err := guard.Check(ctx, claims); err != nil {
		t.Fatalf("Check() = %v", err)
	}
	user.TokenVersion = 2
	guard.Invalidate(1)
	if err := guard.Check(ctx, claims); !errors.Is(err, ErrTokenRevoked) {
		t.Errorf("Check() after Invalidate = %v, want ErrTokenRevoked", err)
	}
}

func TestSessionGuard_LookupErrorIsNotCached(t *testing.T) {
	user := &User{ID: 1, Active: true, TokenVersion: 1}
	users := newFakeUsers(user)
	users.err = errors.New("db down")
	guard := NewSessionGuard(users, time.Hour)
	claims := &Claims{UserID: 1, TokenVersion: 1}
	ctx := context.Background()

	err := guard.Check(ctx, claims)
	if err == nil || errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("Check() = %v, want the lookup error", err)
	}
	users.err = nil
	if err := guard.Check(ctx, claims); err != nil {
		t.Errorf("Check() after recovery = %v, want nil", err)
	}
}

func TestSessionGuard_CacheIsBounded(t *testing.T) {
	guard := NewSessionGuard(newFakeUsers(), time.Hour)
	ctx := context.Background()
	for id := int64(1); id <= sessionCacheMaxEntries+10; id++ {
		_ = guard.Check(ctx, &Claims{UserID: id})
	}
	if len(guard.cache) > sessionCacheMaxEntries {
		t.Errorf("cache holds %d entries, want at most %d", len(guard.cache), sessionCacheMaxEntries)
	}
}
