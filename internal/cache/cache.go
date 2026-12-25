// Package cache is a bounded in-memory cache with per-entry expiry and single-flight loading:
// callers asking for the same missing key at once share one load.
package cache

import (
	"container/list"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

type Cache[K comparable, V any] struct {
	max int
	now func() time.Time

	mu    sync.Mutex
	order *list.List // most recently used first
	items map[K]*list.Element
	calls map[K]*call[V]

	hits, misses atomic.Int64
}

type entry[K comparable, V any] struct {
	key     K
	val     V
	expires time.Time
}

type call[V any] struct {
	done chan struct{}
	val  V
	err  error
}

// New makes a cache that keeps at most max entries, dropping the least recently used.
func New[K comparable, V any](max int) *Cache[K, V] {
	return &Cache[K, V]{max: max, now: time.Now, order: list.New(), items: map[K]*list.Element{}, calls: map[K]*call[V]{}}
}

// Get returns a live entry.
func (c *Cache[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.get(key)
}

func (c *Cache[K, V]) get(key K) (V, bool) {
	if el, ok := c.items[key]; ok {
		e := el.Value.(*entry[K, V])
		if c.now().Before(e.expires) {
			c.order.MoveToFront(el)
			c.hits.Add(1)
			return e.val, true
		}
		c.order.Remove(el)
		delete(c.items, key)
	}
	c.misses.Add(1)
	var zero V
	return zero, false
}

// Set stores val for ttl.
func (c *Cache[K, V]) Set(key K, val V, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.set(key, val, ttl)
}

func (c *Cache[K, V]) set(key K, val V, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	if el, ok := c.items[key]; ok {
		c.order.Remove(el)
	}
	c.items[key] = c.order.PushFront(&entry[K, V]{key: key, val: val, expires: c.now().Add(ttl)})
	for c.order.Len() > c.max {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.items, oldest.Value.(*entry[K, V]).key)
	}
}

// Do returns the entry for key, or loads it and stores it for as long as load says. Concurrent
// callers for the same key wait for one load and share its result. Errors are returned to them all
// and not stored.
func (c *Cache[K, V]) Do(key K, load func() (V, time.Duration, error)) (V, error) {
	c.mu.Lock()
	if val, ok := c.get(key); ok {
		c.mu.Unlock()
		return val, nil
	}
	if cl, ok := c.calls[key]; ok {
		c.mu.Unlock()
		<-cl.done
		return cl.val, cl.err
	}
	cl := &call[V]{done: make(chan struct{})}
	var ttl time.Duration
	c.calls[key] = cl
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.calls, key)
		if cl.err == nil {
			c.set(key, cl.val, ttl)
		}
		c.mu.Unlock()
		close(cl.done)
	}()
	cl.err = errPanicked // until load returns: a panic must not store or hand out a zero value
	cl.val, ttl, cl.err = load()
	return cl.val, cl.err
}

var errPanicked = errors.New("cache: load panicked")

// Len counts the entries, expired ones included until they are next touched.
func (c *Cache[K, V]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// Clear drops every entry and returns how many there were. Loads in flight still store theirs.
func (c *Cache[K, V]) Clear() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.order.Len()
	c.order.Init()
	clear(c.items)
	return n
}

// Stats are the hits and misses so far.
func (c *Cache[K, V]) Stats() (hits, misses int64) { return c.hits.Load(), c.misses.Load() }
