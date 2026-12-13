package authmiddleware

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"nexus/internal/auth"
)

// DefaultPurgeInterval is how often the janitor sweeps expired sessions.
const DefaultPurgeInterval = 10 * time.Minute

// Janitor removes expired session rows on a background ticker. Sessions are
// also purged lazily when they are presented, so the janitor only keeps the
// table tidy; tests call PurgeExpired directly with an explicit timestamp and
// never sleep.
type Janitor struct {
	svc      *auth.Service
	interval time.Duration

	purged   atomic.Int64
	rounds   atomic.Int64
	lastErr  atomic.Value // string
	mu       sync.Mutex
	stopCh   chan struct{}
	stopOnce sync.Once
}

// NewJanitor builds a janitor. A non-positive interval falls back to
// DefaultPurgeInterval.
func NewJanitor(svc *auth.Service, interval time.Duration) *Janitor {
	if interval <= 0 {
		interval = DefaultPurgeInterval
	}
	return &Janitor{svc: svc, interval: interval, stopCh: make(chan struct{})}
}

// Start runs the purge loop until ctx is cancelled or Stop is called. It
// blocks, so callers normally run it in a goroutine.
func (j *Janitor) Start(ctx context.Context) {
	ticker := time.NewTicker(j.interval)
	defer ticker.Stop()
	j.sweep(ctx, "startup")
	for {
		select {
		case <-ctx.Done():
			j.sweep(context.WithoutCancel(ctx), "shutdown")
			return
		case <-j.stopCh:
			j.sweep(context.WithoutCancel(ctx), "stopped")
			return
		case <-ticker.C:
			j.sweep(ctx, "ticker")
		}
	}
}

// Stop ends the loop started by Start (idempotent).
func (j *Janitor) Stop() {
	j.stopOnce.Do(func() { close(j.stopCh) })
}

// PurgeExpired deletes sessions that expired at or before now and returns how
// many rows were removed. A zero now means "the service clock's now".
func (j *Janitor) PurgeExpired(ctx context.Context, now time.Time) (int64, error) {
	if now.IsZero() {
		now = j.svc.Clock().Now()
	}
	n, err := j.svc.PurgeExpired(ctx, now)
	j.rounds.Add(1)
	if err == nil {
		j.purged.Add(n)
		j.lastErr.Store("")
	} else {
		j.lastErr.Store(err.Error())
	}
	return n, err
}

// Stats reports the janitor's counters for logs, health endpoints and tests.
func (j *Janitor) Stats() (purged int64, rounds int64, lastErr string) {
	if v, ok := j.lastErr.Load().(string); ok {
		lastErr = v
	}
	return j.purged.Load(), j.rounds.Load(), lastErr
}

// sweep runs one purge round and logs anything noteworthy.
func (j *Janitor) sweep(ctx context.Context, trigger string) {
	n, err := j.PurgeExpired(ctx, time.Time{})
	if err != nil {
		slog.Error("purge expired sessions", "trigger", trigger, "err", err)
		return
	}
	if n > 0 {
		slog.Info("purged expired sessions", "trigger", trigger, "count", n)
	}
}
