package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// fakeClock is a manually advanced clock so the tests never sleep.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestBucketAllowsCapacityThenBlocks(t *testing.T) {
	clock := newClock()
	l := New(Config{Capacity: 3, RefillInterval: time.Minute, Now: clock.Now})

	for i := 1; i <= 3; i++ {
		res := l.Allow("203.0.113.1")
		if !res.Allowed {
			t.Fatalf("request %d was denied, want allowed", i)
		}
		if res.Limit != 3 {
			t.Errorf("limit reported as %d, want 3", res.Limit)
		}
	}

	// The fourth request in the same burst is the one that must be blocked.
	res := l.Allow("203.0.113.1")
	if res.Allowed {
		t.Fatal("the request after the bucket emptied was allowed")
	}
	if res.Remaining != 0 {
		t.Errorf("remaining = %d, want 0", res.Remaining)
	}
	if res.RetryAfter <= 0 {
		t.Errorf("retry-after = %v, want a positive duration", res.RetryAfter)
	}
}

func TestBucketRefillsOverTime(t *testing.T) {
	clock := newClock()
	l := New(Config{Capacity: 2, RefillInterval: 30 * time.Second, Now: clock.Now})

	l.Allow("k")
	l.Allow("k")
	if l.Allow("k").Allowed {
		t.Fatal("bucket should be empty after two requests")
	}

	// One token recovers after half of the refill interval.
	clock.Advance(15 * time.Second)
	if !l.Allow("k").Allowed {
		t.Fatal("a token should have refilled after 15s")
	}
	if l.Allow("k").Allowed {
		t.Fatal("the bucket should be empty again")
	}

	// It never refills past capacity.
	clock.Advance(time.Hour)
	for i := 0; i < 2; i++ {
		if !l.Allow("k").Allowed {
			t.Fatalf("token %d should be available after a long idle period", i+1)
		}
	}
	if l.Allow("k").Allowed {
		t.Error("the bucket refilled past its capacity")
	}
}

func TestBucketsArePerKey(t *testing.T) {
	clock := newClock()
	l := New(Config{Capacity: 1, RefillInterval: time.Minute, Now: clock.Now})

	if !l.Allow("203.0.113.1").Allowed {
		t.Fatal("first key denied")
	}
	if l.Allow("203.0.113.1").Allowed {
		t.Error("second request from the same key should be denied")
	}
	if !l.Allow("203.0.113.2").Allowed {
		t.Error("a different key must get its own bucket")
	}
}

func TestConcurrentAllowHasExactlyOneBurst(t *testing.T) {
	l := New(Config{Capacity: 5, RefillInterval: time.Minute})
	var mu sync.Mutex
	allowed := 0
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.Allow("k").Allowed {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if allowed != 5 {
		t.Errorf("%d of 50 concurrent requests were allowed, want exactly the capacity 5", allowed)
	}
}

func TestIdleBucketsAreSwept(t *testing.T) {
	clock := newClock()
	l := New(Config{Capacity: 2, RefillInterval: time.Minute, Now: clock.Now, MaxKeys: 10})
	l.Allow("old")
	clock.Advance(5 * time.Minute) // longer than twice the refill interval
	l.Allow("new")
	l.mu.Lock()
	_, stillThere := l.buckets["old"]
	l.mu.Unlock()
	if stillThere {
		t.Error("an idle bucket should have been swept")
	}
}

func TestMaxKeysBoundsTheMap(t *testing.T) {
	clock := newClock()
	l := New(Config{Capacity: 2, RefillInterval: time.Minute, Now: clock.Now, MaxKeys: 3})
	for i := 0; i < 20; i++ {
		l.Allow(string(rune('a'+i%26)) + "-key")
	}
	l.mu.Lock()
	n := len(l.buckets)
	l.mu.Unlock()
	if n > 3 {
		t.Errorf("the limiter tracks %d buckets, want at most MaxKeys=3", n)
	}
}

func TestMiddlewareRespondsWith429(t *testing.T) {
	clock := newClock()
	l := New(Config{Capacity: 1, RefillInterval: time.Minute, Now: clock.Now})
	handler := l.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("first request = %d, want 200", rec.Code)
	}
	if rec.Header().Get("X-RateLimit-Remaining") != "0" {
		t.Errorf("remaining header = %q, want 0", rec.Header().Get("X-RateLimit-Remaining"))
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/login", nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second request = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 must carry Retry-After")
	}
	if body := rec.Body.String(); body == "" || !contains(body, "rate_limited") {
		t.Errorf("unexpected 429 body: %q", body)
	}
}

func TestClientIPIgnoresForwardedHeaders(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "198.51.100.4:51234"
	r.Header.Set("X-Forwarded-For", "6.6.6.6")
	if got := ClientIP(r); got != "198.51.100.4" {
		t.Errorf("ClientIP = %q, want the socket address (a forged X-Forwarded-For must not create buckets)", got)
	}

	r = httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "[2001:db8::1]:443"
	if got := ClientIP(r); got != "2001:db8::1" {
		t.Errorf("ClientIP for IPv6 = %q", got)
	}

	r = httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = ""
	if got := ClientIP(r); got != "unknown" {
		t.Errorf("ClientIP with no address = %q, want unknown", got)
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
