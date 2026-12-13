package authmiddleware

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nexus/internal/auth"
	"nexus/internal/store"
)

func init() {
	if _, set := os.LookupEnv("NEXUS_TEST_LOG"); !set {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "nexus.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// TestPurgeExpiredWithExplicitTimeIsDeterministic is the no-sleep contract:
// the caller supplies the timestamp, so a test controls what "now" means.
func TestPurgeExpiredWithExplicitTimeIsDeterministic(t *testing.T) {
	st := openTestStore(t)
	clock := auth.NewFixedClock(time.Now().UTC())
	svc := auth.New(st, auth.Options{Clock: clock, SessionTTL: time.Hour})
	j := NewJanitor(svc, time.Minute)
	ctx := context.Background()

	var adminID *int64
	live, err := st.CreateSession(ctx, store.SessionKindCart, adminID, nil, 2*time.Hour, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	expired, err := st.CreateSession(ctx, store.SessionKindCart, adminID, nil, 5*time.Second, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Purging at a time before the expiry changes nothing (the doomed session
	// only expires 5s from now).
	if n, err := j.PurgeExpired(ctx, clock.Now()); err != nil || n != 0 {
		t.Fatalf("early purge: n=%d err=%v", n, err)
	}
	if _, err := st.GetSession(ctx, expired.ID); err != nil {
		t.Errorf("session purged too early: %v", err)
	}

	// Purging past it removes exactly the expired row.
	now := clock.Now().Add(time.Hour)
	n, err := j.PurgeExpired(ctx, now)
	if err != nil {
		t.Fatalf("PurgeExpired: %v", err)
	}
	if n != 1 {
		t.Errorf("purged = %d, want 1", n)
	}
	if _, err := st.GetSession(ctx, expired.ID); err == nil {
		t.Error("expired session still present")
	}
	if _, err := st.GetSession(ctx, live.ID); err != nil {
		t.Errorf("live session was purged: %v", err)
	}

	purged, rounds, lastErr := j.Stats()
	if purged != 1 || rounds != 2 || lastErr != "" {
		t.Errorf("stats = purged %d, rounds %d, err %q", purged, rounds, lastErr)
	}
}

// TestPurgeExpiredWithoutATimeUsesTheServiceClock covers the zero-time path.
func TestPurgeExpiredWithoutATimeUsesTheServiceClock(t *testing.T) {
	st := openTestStore(t)
	clock := auth.NewFixedClock(time.Now().UTC())
	svc := auth.New(st, auth.Options{Clock: clock, SessionTTL: time.Hour})
	j := NewJanitor(svc, time.Minute)

	stale, err := st.CreateSession(context.Background(), store.SessionKindCart, nil, nil,
		time.Millisecond, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	clock.Advance(time.Hour)

	n, err := j.PurgeExpired(context.Background(), time.Time{})
	if err != nil {
		t.Fatalf("PurgeExpired: %v", err)
	}
	if n != 1 {
		t.Errorf("purged = %d, want 1", n)
	}
	if _, err := st.GetSession(context.Background(), stale.ID); err == nil {
		t.Error("stale session survived")
	}
}

// TestJanitorSweepsOnStartAndOnShutdown checks the background loop without
// depending on sleeps: the sweep counter is polled with a deadline.
func TestJanitorSweepsOnStartAndOnShutdown(t *testing.T) {
	st := openTestStore(t)
	svc := auth.New(st, auth.Options{Clock: auth.SystemClock{}, SessionTTL: time.Millisecond})
	j := NewJanitor(svc, time.Millisecond) // interval only matters for steady state

	if _, err := st.CreateSession(context.Background(), store.SessionKindCart, nil, nil,
		time.Millisecond, "10.0.0.1", "t"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		j.Start(ctx)
		close(done)
	}()

	// The startup sweep runs in the goroutine, so poll for it with a deadline
	// rather than sleeping a fixed amount.
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, rounds, lastErr := j.Stats()
		if rounds >= 1 {
			if lastErr != "" {
				t.Errorf("startup sweep failed: %s", lastErr)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the janitor never swept at startup")
		}
		time.Sleep(2 * time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after the context was cancelled")
	}
	// A second Stop is a no-op, and the loop is finished.
	j.Stop()

	purged, rounds, lastErr := j.Stats()
	if rounds < 2 {
		t.Errorf("rounds = %d, want at least 2 (startup and shutdown)", rounds)
	}
	if lastErr != "" {
		t.Errorf("lastErr = %q", lastErr)
	}
	if purged < 1 {
		t.Errorf("purged = %d, want at least 1 expired session", purged)
	}
}

// TestStopEndsTheLoopWithoutACancelledContext proves Stop alone is enough.
func TestStopEndsTheLoopWithoutACancelledContext(t *testing.T) {
	st := openTestStore(t)
	svc := auth.New(st, auth.Options{Clock: auth.SystemClock{}, SessionTTL: time.Hour})
	j := NewJanitor(svc, time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		j.Start(ctx)
		close(done)
	}()

	j.Stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not end the sweep loop")
	}
	j.Stop() // idempotent
}

// TestNewJanitorRejectsNonPositiveInterval checks the fallback.
func TestNewJanitorFallsBackToTheDefaultInterval(t *testing.T) {
	svc := auth.New(openTestStore(t), auth.Options{})
	if got := NewJanitor(svc, 0).interval; got != DefaultPurgeInterval {
		t.Errorf("interval = %s, want %s", got, DefaultPurgeInterval)
	}
	if got := NewJanitor(svc, -time.Minute).interval; got != DefaultPurgeInterval {
		t.Errorf("interval = %s, want %s", got, DefaultPurgeInterval)
	}
	if got := NewJanitor(svc, time.Minute).interval; got != time.Minute {
		t.Errorf("interval = %s, want 1m", got)
	}
}

// TestGuardRejectsNonAdminSessionsAndLoadsTheAdmin covers the middleware that
// sits in front of every /admin route.
func TestGuardLoadsTheAdminIntoTheContext(t *testing.T) {
	st := openTestStore(t)
	svc := auth.New(st, auth.Options{Clock: auth.SystemClock{}, SessionTTL: time.Hour})
	guard := NewGuard(svc)

	hash, err := store.HashPassword("Guard-Test-Passphrase-1")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	admin, err := st.CreateAdmin(context.Background(), "admin@nexus.dev", "Guard Admin", hash, auth.RoleAdmin)
	if err != nil {
		t.Fatalf("CreateAdmin: %v", err)
	}

	var seenAdmin, seenSession, seenToken string
	handler := guard.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := AdminFromContext(r.Context())
		if !ok {
			t.Error("admin missing from the context")
		} else {
			seenAdmin = a.Email
		}
		s, ok := SessionFromContext(r.Context())
		if !ok {
			t.Error("session missing from the context")
		} else {
			seenSession = s.ID
		}
		seenToken = CSRFTokenFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	sess, err := st.CreateSession(context.Background(), store.SessionKindAdmin, &admin.ID, nil,
		time.Hour, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.AddCookie(&http.Cookie{Name: svc.CookieName(), Value: sess.ID, Path: SessionCookiePath})
	handler.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200 (body %.200s)", rec.Code, rec.Body.String())
	}
	if seenAdmin != admin.Email {
		t.Errorf("admin = %q, want %q", seenAdmin, admin.Email)
	}
	if seenSession != sess.ID {
		t.Errorf("session = %q, want %q", seenSession, sess.ID)
	}
	if seenToken != sess.CSRFToken {
		t.Errorf("csrf token = %q, want the session token", seenToken)
	}
}
