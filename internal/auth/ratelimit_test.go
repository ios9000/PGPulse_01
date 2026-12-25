package auth

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// fakeClock is a manually advanced clock for limiter tests.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newTestLimiter(maxAttempts int, window time.Duration, maxKeys int) (*RateLimiter, *fakeClock) {
	clock := newFakeClock()
	rl := NewRateLimiterWithCap(maxAttempts, window, maxKeys)
	rl.now = clock.Now
	return rl, clock
}

func TestRateLimiter_AllowWithinLimit(t *testing.T) {
	rl := NewRateLimiter(3, time.Minute)
	rl.RecordFailure("1.2.3.4")
	rl.RecordFailure("1.2.3.4")
	if !rl.Allow("1.2.3.4") {
		t.Error("Allow should be true when under the limit")
	}
}

func TestRateLimiter_DenyAtLimit(t *testing.T) {
	rl := NewRateLimiter(3, time.Minute)
	rl.RecordFailure("1.2.3.4")
	rl.RecordFailure("1.2.3.4")
	rl.RecordFailure("1.2.3.4")
	if rl.Allow("1.2.3.4") {
		t.Error("Allow should be false when at the limit")
	}
	if !rl.Allow("5.6.7.8") {
		t.Error("another key must not be affected")
	}
}

func TestRateLimiter_WindowExpiry(t *testing.T) {
	rl, clock := newTestLimiter(1, time.Minute, 10)
	rl.RecordFailure("10.0.0.1")
	if rl.Allow("10.0.0.1") {
		t.Error("Allow should be false right after limit reached")
	}
	clock.Advance(61 * time.Second)
	if !rl.Allow("10.0.0.1") {
		t.Error("Allow should be true after window expires")
	}
}

func TestRateLimiter_RetryAfter(t *testing.T) {
	rl, clock := newTestLimiter(2, time.Minute, 10)
	if after := rl.RetryAfter("5.5.5.5"); after != 0 {
		t.Errorf("RetryAfter = %d, want 0 when not rate-limited", after)
	}
	rl.RecordFailure("5.5.5.5")
	clock.Advance(20 * time.Second)
	rl.RecordFailure("5.5.5.5")
	// The oldest failure leaves the window 40s from now.
	if after := rl.RetryAfter("5.5.5.5"); after != 41 {
		t.Errorf("RetryAfter = %d, want 41", after)
	}
}

func TestRateLimiter_Reset(t *testing.T) {
	rl := NewRateLimiter(1, time.Minute)
	rl.RecordFailure("a")
	rl.Reset("a")
	if !rl.Allow("a") {
		t.Error("Allow should be true after Reset")
	}
	if rl.Len() != 0 {
		t.Errorf("Len = %d, want 0 after Reset", rl.Len())
	}
}

// Keys that are never queried again must still be removed (review finding 1.3).
func TestRateLimiter_SweepRemovesAbandonedKeys(t *testing.T) {
	rl, clock := newTestLimiter(10, 15*time.Minute, 100000)
	for i := 0; i < 5000; i++ {
		rl.RecordFailure(fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}
	if rl.Len() != 5000 {
		t.Fatalf("Len = %d, want 5000", rl.Len())
	}
	clock.Advance(16 * time.Minute)
	// One unrelated call is enough to trigger the sweep.
	rl.Allow("192.0.2.1")
	if rl.Len() != 0 {
		t.Errorf("Len = %d after the window passed, want 0", rl.Len())
	}
}

func TestRateLimiter_KeyCap(t *testing.T) {
	const maxKeys = 100
	rl, clock := newTestLimiter(3, time.Minute, maxKeys)

	// A tracked key near its limit.
	rl.RecordFailure("victim")
	rl.RecordFailure("victim")

	// A flood of new keys cannot grow the table past the cap plus the overflow bucket.
	for i := 0; i < 10000; i++ {
		rl.RecordFailure(fmt.Sprintf("flood-%d", i))
	}
	if got := rl.Len(); got > maxKeys+1 {
		t.Errorf("Len = %d, want at most %d", got, maxKeys+1)
	}

	// The flood must not have pushed out the tracked key's counter.
	rl.RecordFailure("victim")
	if rl.Allow("victim") {
		t.Error("tracked key lost its counter during the flood")
	}

	// While the table is full, untracked keys share the overflow bucket, which is over its limit.
	if rl.Allow("never-seen-before") {
		t.Error("an untracked key should be limited while the table is full")
	}
	if rl.RetryAfter("never-seen-before") <= 0 {
		t.Error("RetryAfter should be positive for an untracked key while the table is full")
	}

	// After the window the table drains and new keys are tracked on their own again.
	clock.Advance(2 * time.Minute)
	if !rl.Allow("never-seen-before") {
		t.Error("new key should be allowed after the table drained")
	}
	if got := rl.Len(); got != 0 {
		t.Errorf("Len = %d after the window passed, want 0", got)
	}
}

func TestRateLimiter_PerKeyTimestampsBounded(t *testing.T) {
	rl := NewRateLimiter(5, time.Minute)
	for i := 0; i < 1000; i++ {
		rl.RecordFailure("k")
	}
	rl.mu.Lock()
	n := len(rl.attempts["k"])
	rl.mu.Unlock()
	if n != 5 {
		t.Errorf("stored %d timestamps for one key, want 5", n)
	}
}

func TestRateLimiter_ConcurrentSafety(t *testing.T) {
	rl := NewRateLimiter(100, time.Minute)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := fmt.Sprintf("key-%d", i%5)
			rl.RecordFailure(key)
			rl.Allow(key)
			rl.RetryAfter(key)
			rl.Reset(key)
		}(i)
	}
	wg.Wait()
}

func TestUsernameRateKey(t *testing.T) {
	a := UsernameRateKey("admin")
	if a != UsernameRateKey("admin") {
		t.Error("key must be stable")
	}
	if a == UsernameRateKey("Admin") {
		t.Error("usernames are case-sensitive, so the keys must differ")
	}
	long := make([]byte, 1<<20)
	if got := len(UsernameRateKey(string(long))); got != len(a) {
		t.Errorf("key length %d for a 1 MiB username, want the fixed length %d", got, len(a))
	}
}
