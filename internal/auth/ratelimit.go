package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

// DefaultMaxTrackedKeys is the number of distinct keys a RateLimiter tracks
// before further new keys share one overflow bucket.
const DefaultMaxTrackedKeys = 20000

// overflowKey is the bucket shared by keys that arrive while the table is
// full. It contains a NUL byte, so it cannot collide with an IP key or with a
// hashed username key.
const overflowKey = "\x00overflow"

// maxSweepInterval bounds how long expired keys can stay in the table.
const maxSweepInterval = time.Minute

// RateLimiter counts failed login attempts per key in a sliding window.
//
// Memory is bounded: a key holds at most maxAttempts timestamps, expired keys
// are swept at least once per minute while the limiter is in use, and no more
// than maxKeys keys are tracked. When the table is full, new keys share one
// overflow bucket, so a flood of new keys can neither grow the table nor push
// out the counters of keys that are already tracked.
type RateLimiter struct {
	mu          sync.Mutex
	attempts    map[string][]time.Time
	maxAttempts int
	window      time.Duration
	maxKeys     int
	lastSweep   time.Time
	now         func() time.Time
}

// NewRateLimiter creates a RateLimiter that allows maxAttempts failures per
// window for each key and tracks up to DefaultMaxTrackedKeys keys.
func NewRateLimiter(maxAttempts int, window time.Duration) *RateLimiter {
	return NewRateLimiterWithCap(maxAttempts, window, DefaultMaxTrackedKeys)
}

// NewRateLimiterWithCap is NewRateLimiter with an explicit cap on tracked keys.
func NewRateLimiterWithCap(maxAttempts int, window time.Duration, maxKeys int) *RateLimiter {
	if maxKeys < 1 {
		maxKeys = 1
	}
	return &RateLimiter{
		attempts:    make(map[string][]time.Time),
		maxAttempts: maxAttempts,
		window:      window,
		maxKeys:     maxKeys,
		now:         time.Now,
	}
}

// Allow reports whether key is within the attempt limit.
// It does NOT record an attempt — call RecordFailure on failed logins.
func (rl *RateLimiter) Allow(key string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.now()
	rl.sweep(now)
	key = rl.bucket(key)
	rl.pruneExpired(key, now)
	return len(rl.attempts[key]) < rl.maxAttempts
}

// RecordFailure records a failed login attempt for key.
func (rl *RateLimiter) RecordFailure(key string) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.now()
	rl.sweep(now)
	key = rl.bucket(key)
	rl.pruneExpired(key, now)
	entries := append(rl.attempts[key], now)
	// Concurrent requests can pass Allow together; keep only the newest
	// maxAttempts timestamps so one key cannot grow without bound.
	if rl.maxAttempts > 0 && len(entries) > rl.maxAttempts {
		entries = append([]time.Time(nil), entries[len(entries)-rl.maxAttempts:]...)
	}
	rl.attempts[key] = entries
}

// Reset forgets the failures recorded for key. It does not touch the shared
// overflow bucket.
func (rl *RateLimiter) Reset(key string) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	delete(rl.attempts, key)
}

// RetryAfter returns the number of seconds until key may try again.
// Returns 0 if key is not currently rate-limited.
func (rl *RateLimiter) RetryAfter(key string) int {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.now()
	key = rl.bucket(key)
	rl.pruneExpired(key, now)
	entries := rl.attempts[key]
	if len(entries) < rl.maxAttempts || len(entries) == 0 {
		return 0
	}
	remaining := rl.window - now.Sub(entries[0])
	if remaining <= 0 {
		return 0
	}
	return int(remaining.Seconds()) + 1
}

// Len returns the number of keys currently tracked, the overflow bucket included.
func (rl *RateLimiter) Len() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	return len(rl.attempts)
}

// bucket returns the map key that holds the counter for key: key itself when
// it is tracked or there is room to track it, otherwise the overflow bucket.
// Must be called with rl.mu held.
func (rl *RateLimiter) bucket(key string) string {
	if _, ok := rl.attempts[key]; ok {
		return key
	}
	tracked := len(rl.attempts)
	if _, ok := rl.attempts[overflowKey]; ok {
		tracked--
	}
	if tracked >= rl.maxKeys {
		return overflowKey
	}
	return key
}

// sweep removes every expired key. It runs at most once per sweep interval,
// piggybacked on Allow and RecordFailure, so keys that are never queried
// again are still removed. Must be called with rl.mu held.
func (rl *RateLimiter) sweep(now time.Time) {
	interval := rl.window
	if interval > maxSweepInterval {
		interval = maxSweepInterval
	}
	if now.Sub(rl.lastSweep) < interval {
		return
	}
	rl.lastSweep = now
	for key := range rl.attempts {
		rl.pruneExpired(key, now)
	}
}

// pruneExpired removes attempts outside the sliding window for key.
// Must be called with rl.mu held.
func (rl *RateLimiter) pruneExpired(key string, now time.Time) {
	entries, ok := rl.attempts[key]
	if !ok {
		return
	}
	cutoff := now.Add(-rl.window)
	i := 0
	for i < len(entries) && entries[i].Before(cutoff) {
		i++
	}
	if i == len(entries) {
		delete(rl.attempts, key)
		return
	}
	if i > 0 {
		rl.attempts[key] = entries[i:]
	}
}

// UsernameRateKey returns the rate-limit key for a login username. The name is
// hashed so that a client cannot make the limiter store arbitrarily long keys.
// Usernames are compared exactly, as the user store does.
func UsernameRateKey(username string) string {
	sum := sha256.Sum256([]byte(username))
	return "user:" + hex.EncodeToString(sum[:16])
}
