package catalog

import (
	"container/list"
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// SuggestStats reports typeahead cache behaviour.
type SuggestStats struct {
	Hits      int64 `json:"hits"`
	Misses    int64 `json:"misses"`
	Coalesced int64 `json:"coalesced"`
	Entries   int   `json:"entries"`
}

// suggestEntry is one cached result set.
type suggestEntry struct {
	key         string
	at          time.Time
	suggestions []Suggestion
}

// inflight is a computation shared by concurrent callers with the same key.
type inflight struct {
	done        chan struct{}
	suggestions []Suggestion
	err         error
}

// suggestCache is a small TTL cache with LRU eviction and in-flight
// coalescing, so a burst of identical typeahead keystrokes triggers one query.
type suggestCache struct {
	mu       sync.Mutex
	ttl      time.Duration
	max      int
	entries  map[string]*list.Element
	order    *list.List
	inFlight map[string]*inflight
	hits     atomic.Int64
	misses   atomic.Int64
	merged   atomic.Int64
}

func newSuggestCache(ttl time.Duration, max int) *suggestCache {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	if max < 1 {
		max = 64
	}
	return &suggestCache{
		ttl:      ttl,
		max:      max,
		entries:  map[string]*list.Element{},
		order:    list.New(),
		inFlight: map[string]*inflight{},
	}
}

// get returns the cached suggestions for key, computing them once if needed.
func (c *suggestCache) get(ctx context.Context, key string, compute func() ([]Suggestion, error)) ([]Suggestion, error) {
	c.mu.Lock()
	if el, ok := c.entries[key]; ok {
		e := el.Value.(*suggestEntry)
		if time.Since(e.at) < c.ttl {
			c.order.MoveToFront(el)
			c.hits.Add(1)
			c.mu.Unlock()
			return e.suggestions, nil
		}
		c.order.Remove(el)
		delete(c.entries, key)
	}
	if fl, ok := c.inFlight[key]; ok {
		c.merged.Add(1)
		c.mu.Unlock()
		select {
		case <-fl.done:
			return fl.suggestions, fl.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c.misses.Add(1)
	fl := &inflight{done: make(chan struct{})}
	c.inFlight[key] = fl
	c.mu.Unlock()

	fl.suggestions, fl.err = compute()

	c.mu.Lock()
	delete(c.inFlight, key)
	if fl.err == nil {
		// Only successful results are cached: a transient database error must
		// not be sticky for the whole TTL.
		c.order.PushFront(&suggestEntry{key: key, at: time.Now(), suggestions: fl.suggestions})
		c.entries[key] = c.order.Front()
		for c.order.Len() > c.max {
			oldest := c.order.Back()
			if oldest == nil {
				break
			}
			c.order.Remove(oldest)
			delete(c.entries, oldest.Value.(*suggestEntry).key)
		}
	}
	c.mu.Unlock()

	close(fl.done)
	return fl.suggestions, fl.err
}

// clear empties the cache.
func (c *suggestCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = map[string]*list.Element{}
	c.order = list.New()
}

func (c *suggestCache) stats() SuggestStats {
	c.mu.Lock()
	n := len(c.entries)
	c.mu.Unlock()
	return SuggestStats{
		Hits:      c.hits.Load(),
		Misses:    c.misses.Load(),
		Coalesced: c.merged.Load(),
		Entries:   n,
	}
}
