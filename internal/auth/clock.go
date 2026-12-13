package auth

import (
	"sync"
	"time"
)

// Clock abstracts "now" so session expiry, lockouts and the background
// purger can be tested deterministically. The project convention forbids
// time.Sleep in tests, so every time-dependent decision goes through here.
type Clock interface {
	Now() time.Time
}

// SystemClock is the real wall clock, always reported in UTC.
type SystemClock struct{}

// Now returns the current UTC time.
func (SystemClock) Now() time.Time { return time.Now().UTC() }

// FixedClock is an injectable clock: tests freeze it, then advance it to move
// past expiry or lockout windows without sleeping.
type FixedClock struct {
	mu sync.Mutex
	t  time.Time
}

// NewFixedClock returns a clock pinned to t.
func NewFixedClock(t time.Time) *FixedClock {
	return &FixedClock{t: t.UTC()}
}

// Now returns the pinned time.
func (c *FixedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// Set moves the clock to t.
func (c *FixedClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t.UTC()
}

// Advance moves the clock forward by d (negative values move it back).
func (c *FixedClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d).UTC()
}
