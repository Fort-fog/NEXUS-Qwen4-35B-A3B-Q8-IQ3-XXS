// Package ratelimit provides a small, dependency-free token bucket limiter
// keyed by client IP. It is used to blunt brute-force attempts against the
// authentication and checkout endpoints.
//
// The bucket refills continuously: every key recovers Capacity tokens per
// RefillInterval, and each request costs one token. Buckets that have not been
// used for a while are dropped so the map cannot grow without bound.
package ratelimit

import (
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config describes a limiter.
type Config struct {
	// Capacity is the bucket size: how many requests may be made in a burst.
	Capacity int
	// RefillInterval is how long a full bucket takes to recover.
	RefillInterval time.Duration
	// Now is the clock; nil means time.Now. Injectable for tests.
	Now func() time.Time
	// MaxKeys bounds the number of tracked keys (0 = unlimited). Oldest idle
	// buckets are evicted when the limit is exceeded.
	MaxKeys int
}

// Limiter is a concurrency-safe token bucket set.
type Limiter struct {
	mu        sync.Mutex
	cfg       Config
	buckets   map[string]*bucket
	lastSweep time.Time
}

type bucket struct {
	tokens   float64
	updated  time.Time
	usedSeen bool
}

// New builds a limiter. Zero or negative configuration falls back to sensible
// defaults (60 requests, recovering over one minute).
func New(cfg Config) *Limiter {
	if cfg.Capacity <= 0 {
		cfg.Capacity = 60
	}
	if cfg.RefillInterval <= 0 {
		cfg.RefillInterval = time.Minute
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.MaxKeys <= 0 {
		cfg.MaxKeys = 4096
	}
	return &Limiter{
		cfg:       cfg,
		buckets:   make(map[string]*bucket),
		lastSweep: cfg.Now(),
	}
}

// Result is the outcome of one Allow call.
type Result struct {
	// Allowed reports whether the request may proceed.
	Allowed bool
	// Remaining is how many tokens the bucket has left after this call.
	Remaining int
	// RetryAfter is how long until at least one token is available when the
	// request was denied.
	RetryAfter time.Duration
	// Limit is the bucket capacity.
	Limit int
}

// Allow consumes one token for key.
func (l *Limiter) Allow(key string) Result {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.cfg.Now()
	l.sweepLocked(now)

	refillPerSecond := float64(l.cfg.Capacity) / l.cfg.RefillInterval.Seconds()
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: float64(l.cfg.Capacity), updated: now}
		l.buckets[key] = b
	}
	l.enforceMaxKeysLocked(now)

	// Refill up to capacity.
	elapsed := now.Sub(b.updated).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * refillPerSecond
		if b.tokens > float64(l.cfg.Capacity) {
			b.tokens = float64(l.cfg.Capacity)
		}
		b.updated = now
	}

	if b.tokens < 1 {
		need := 1 - b.tokens
		return Result{
			Allowed:    false,
			Remaining:  0,
			RetryAfter: time.Duration(need / refillPerSecond * float64(time.Second)),
			Limit:      l.cfg.Capacity,
		}
	}
	b.tokens--
	return Result{
		Allowed:    true,
		Remaining:  int(b.tokens),
		RetryAfter: 0,
		Limit:      l.cfg.Capacity,
	}
}

// Reset forgets every bucket (used by tests and after a configuration change).
func (l *Limiter) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buckets = make(map[string]*bucket)
}

// sweepLocked drops buckets that have been fully refilled for a long time, and
// enforces MaxKeys by evicting the least recently used entries.
func (l *Limiter) sweepLocked(now time.Time) {
	full := l.cfg.RefillInterval * 2
	for k, b := range l.buckets {
		if now.Sub(b.updated) > full {
			delete(l.buckets, k)
		}
	}
	l.lastSweep = now
	l.enforceMaxKeysLocked(now)
}

// enforceMaxKeysLocked evicts the least recently used buckets so the map can
// never grow past Config.MaxKeys. It runs after a new bucket is inserted, so
// the bound holds for the key just seen as well.
func (l *Limiter) enforceMaxKeysLocked(now time.Time) {
	if l.cfg.MaxKeys <= 0 || len(l.buckets) <= l.cfg.MaxKeys {
		return
	}
	type entry struct {
		key string
		at  time.Time
	}
	entries := make([]entry, 0, len(l.buckets))
	for k, b := range l.buckets {
		entries = append(entries, entry{k, b.updated})
	}
	// Sorting is fine here: the map is bounded and this path is rare.
	sort.Slice(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
	for _, e := range entries[:len(l.buckets)-l.cfg.MaxKeys] {
		delete(l.buckets, e.key)
	}
}

// Middleware wraps a handler with the limiter, keyed by client IP. Denied
// requests get 429 with a Retry-After header. The handler is still reached
// when allowed.
func (l *Limiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := ClientIP(r)
		res := l.Allow(key)
		w.Header().Set("X-RateLimit-Limit", strconv.Itoa(res.Limit))
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(res.Remaining))
		if !res.Allowed {
			secs := int((res.RetryAfter + time.Second - 1) / time.Second)
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"rate_limited","message":"Too many requests. Please slow down and try again."}}` + "\n"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ClientIP extracts the client address used as the rate-limit key.
//
// Only the socket address is trusted: X-Forwarded-For is ignored because the
// application is not (yet) behind a trusted proxy, and honouring a client
// supplied header would let anyone mint unlimited buckets.
func ClientIP(r *http.Request) string {
	host := r.RemoteAddr
	if host == "" {
		return "unknown"
	}
	// SplitHostPort understands both "1.2.3.4:5678" and "[2001:db8::1]:443".
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		return ip.String()
	}
	if host == "" {
		return "unknown"
	}
	return host
}
