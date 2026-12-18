package tools

import (
	"context"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// ttlCacheFetchTimeout limits a fetch shared by concurrent callers, since it isn't canceled by any of them.
const ttlCacheFetchTimeout = 30 * time.Second

type ttlCacheEntry[V any] struct {
	value     V
	expiresAt time.Time
}

// ttlCache is a map with an absolute per-entry TTL: reading an entry doesn't extend its life,
// so a value is never used for longer than the TTL without being fetched again.
// The zero value is ready to use.
type ttlCache[V any] struct {
	mu    sync.Mutex
	items map[string]ttlCacheEntry[V]
	group singleflight.Group
}

// load returns the cached value for the key. On a miss it calls fetch and caches its result for the ttl.
func (c *ttlCache[V]) load(ctx context.Context, key string, ttl time.Duration, fetch func(ctx context.Context) (V, error)) (V, error) {
	if v, ok := c.get(key); ok {
		return v, nil
	}

	ch := c.group.DoChan(key, func() (any, error) {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ttlCacheFetchTimeout)
		defer cancel()
		v, err := fetch(fetchCtx)
		if err != nil {
			return nil, err
		}
		c.set(key, v, ttl)
		return v, nil
	})

	var zero V
	select {
	case r := <-ch:
		if r.Err != nil {
			return zero, r.Err
		}
		return r.Val.(V), nil
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

// deleteIf removes the key from the items if match returns true for its value.
// The check and the removal happen under one lock, so a newer value is never removed by mistake.
func (c *ttlCache[V]) deleteIf(key string, match func(value V) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[key]; ok && match(e.value) {
		delete(c.items, key)
	}
}

// get returns the value from the stored data
func (c *ttlCache[V]) get(key string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.items[key]
	if !ok || !time.Now().Before(e.expiresAt) {
		var zero V
		return zero, false
	}
	return e.value, true
}

// set stores the value for the given ttl. A zero ttl stores nothing.
func (c *ttlCache[V]) set(key string, value V, ttl time.Duration) {
	if ttl <= 0 {
		return
	}

	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = make(map[string]ttlCacheEntry[V])
	}

	for k, e := range c.items {
		if !now.Before(e.expiresAt) {
			delete(c.items, k)
		}
	}

	c.items[key] = ttlCacheEntry[V]{
		value:     value,
		expiresAt: now.Add(ttl),
	}
}

// reset removes all the items. The cache is emptied in place, so it stays safe to use
// by a fetch that is still in flight.
func (c *ttlCache[V]) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.items)
}

// expire makes all the items expired, as if their TTL has passed.
// The items stay in the cache until the next set removes them.
func (c *ttlCache[V]) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.items {
		e.expiresAt = time.Time{}
		c.items[k] = e
	}
}
