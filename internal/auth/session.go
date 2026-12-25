package auth

import (
	"context"
	"errors"
	"sync"
	"time"
)

// DefaultSessionCacheTTL is how long SessionGuard trusts a cached user state.
// Changes made through this server take effect at once (the API invalidates
// the cache entry); the TTL bounds how long a change made elsewhere, such as
// by another server process or directly in the database, can go unnoticed.
const DefaultSessionCacheTTL = 15 * time.Second

// sessionCacheMaxEntries bounds the cache. Expired entries are dropped when
// the cache grows past this size.
const sessionCacheMaxEntries = 4096

// ErrTokenRevoked is returned when a token is no longer valid for its user:
// the user is gone or deactivated, or the token version has moved on.
var ErrTokenRevoked = errors.New("token revoked")

// UserLookup is the part of UserStore that SessionGuard needs.
type UserLookup interface {
	GetByID(ctx context.Context, id int64) (*User, error)
}

type sessionState struct {
	exists       bool
	active       bool
	tokenVersion int64
	fetchedAt    time.Time
}

// SessionGuard decides whether an already-verified token is still valid for
// its user, by comparing the token's version with the stored one. It keeps a
// short-lived cache so that an authenticated request costs at most one user
// lookup per TTL.
type SessionGuard struct {
	users UserLookup
	ttl   time.Duration
	now   func() time.Time

	mu    sync.Mutex
	cache map[int64]sessionState
}

// NewSessionGuard creates a SessionGuard. A ttl of zero or less disables
// caching: every check reads the user.
func NewSessionGuard(users UserLookup, ttl time.Duration) *SessionGuard {
	return &SessionGuard{
		users: users,
		ttl:   ttl,
		now:   time.Now,
		cache: make(map[int64]sessionState),
	}
}

// Check returns nil when the claims belong to an existing, active user whose
// token version matches. It returns ErrTokenRevoked when they do not, and the
// lookup error when the user could not be read.
func (g *SessionGuard) Check(ctx context.Context, claims *Claims) error {
	st, err := g.state(ctx, claims.UserID)
	if err != nil {
		return err
	}
	if !st.exists || !st.active || st.tokenVersion != claims.TokenVersion {
		return ErrTokenRevoked
	}
	return nil
}

// Invalidate drops the cached state of a user. Call it after any change that
// revokes the user's tokens, so the change applies to the next request.
func (g *SessionGuard) Invalidate(userID int64) {
	g.mu.Lock()
	delete(g.cache, userID)
	g.mu.Unlock()
}

func (g *SessionGuard) state(ctx context.Context, userID int64) (sessionState, error) {
	now := g.now()
	if g.ttl > 0 {
		g.mu.Lock()
		st, ok := g.cache[userID]
		g.mu.Unlock()
		if ok && now.Sub(st.fetchedAt) < g.ttl {
			return st, nil
		}
	}

	st := sessionState{fetchedAt: now}
	user, err := g.users.GetByID(ctx, userID)
	switch {
	case errors.Is(err, ErrUserNotFound):
		// Cached too, so tokens of a deleted user do not cost a query each.
	case err != nil:
		return sessionState{}, err
	default:
		st.exists = true
		st.active = user.Active
		st.tokenVersion = user.TokenVersion
	}

	if g.ttl > 0 {
		g.mu.Lock()
		if len(g.cache) >= sessionCacheMaxEntries {
			for id, old := range g.cache {
				if now.Sub(old.fetchedAt) >= g.ttl {
					delete(g.cache, id)
				}
			}
			if len(g.cache) >= sessionCacheMaxEntries {
				g.cache = make(map[int64]sessionState)
			}
		}
		g.cache[userID] = st
		g.mu.Unlock()
	}
	return st, nil
}
