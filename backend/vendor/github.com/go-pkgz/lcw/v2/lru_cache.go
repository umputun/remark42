package lcw

import (
	"fmt"
	"math"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/go-pkgz/lcw/v2/eventbus"
)

// LruCache wraps lru.Cache with loading cache Get and size limits
type LruCache[V any] struct {
	Workers[V]
	CacheStat // not updated, Stat reports the statistics
	counters
	flushRelay
	backend     *lru.Cache[string, V]
	currentSize atomic.Int64
	id          string // uuid identifying cache instance
	loads       loadGroup[V]
	updateMu    sync.Mutex // held while the backend changes, so each change collects only its own entries in evicted
	evicted     []evictedEntry[V]
	sizes       map[string]int64 // as counted by store for the cached keys, guarded by updateMu
}

type evictedEntry[V any] struct {
	key   string
	value V
}

// NewLruCache makes LRU LoadingCache implementation, 1000 max keys by default
func NewLruCache[V any](opts ...Option[V]) (*LruCache[V], error) {
	res := LruCache[V]{
		Workers: Workers[V]{
			maxKeys:      1000,
			maxValueSize: 0,
			eventBus:     &eventbus.NopPubSub{},
		},
		id:    uuid.New().String(),
		sizes: map[string]int64{},
	}
	if err := res.applyOptions(opts); err != nil {
		return nil, err
	}

	err := res.init()
	return &res, err
}

func (c *LruCache[V]) init() error {
	onEvicted := func(key string, value V) { // runs inside the backend call that removed the entry, under updateMu
		c.currentSize.Add(-c.sizes[key]) // Size of the value could call back into the cache
		delete(c.sizes, key)
		c.evicted = append(c.evicted, evictedEntry[V]{key: key, value: value})
	}

	var err error
	// OnEvicted called automatically for evicted and manually deleted
	maxKeys := c.maxKeys
	if maxKeys <= 0 { // 0 means unlimited, lru backend requires a positive size
		maxKeys = math.MaxInt
	}
	if c.backend, err = lru.NewWithEvict[string, V](maxKeys, onEvicted); err != nil {
		return fmt.Errorf("failed to make lru cache backend: %w", err)
	}

	// subscribed once the backend exists, as the bus can deliver an event from another instance right away
	if err := c.eventBus.Subscribe(c.onBusEvent); err != nil {
		return fmt.Errorf("can't subscribe to event bus: %w", err)
	}
	return nil
}

// Get gets value by key or load with fn if not found in cache
func (c *LruCache[V]) Get(key string, fn func() (V, error)) (data V, err error) {
	if v, ok := c.backend.Get(key); ok {
		c.hits.Add(1)
		return v, nil
	}

	// concurrent callers for the same key wait for the first load instead of loading on their own,
	// otherwise each of them would add the value and count its size again
	var evicted []evictedEntry[V]
	data, err = c.loads.do(key, func() (V, error) {
		if v, ok := c.backend.Get(key); ok { // filled by the load we were waiting for
			c.hits.Add(1)
			return v, nil
		}

		loaded, e := fn()
		if e != nil {
			c.errors.Add(1)
			return loaded, e
		}
		c.misses.Add(1)

		evicted = c.store(key, loaded)
		return loaded, nil
	})
	c.report(evicted) // once the load of the key is over, as OnEvicted may load it again
	return data, err
}

// store adds data to the backend if the limits allow it, and removes the oldest entries while the cache is over MaxCacheSize.
// It returns the removed entries for the caller to report.
func (c *LruCache[V]) store(key string, data V) []evictedEntry[V] {
	if !c.fits(key, data) {
		return nil
	}
	size, sized := sizeOf(data)
	if sized && c.maxCacheSize > 0 && int64(size) > c.maxCacheSize { // it would evict all entries and then itself
		return nil
	}
	return c.collect(func() {
		c.backend.Add(key, data)
		if !sized {
			return
		}
		c.sizes[key] = int64(size)
		c.currentSize.Add(int64(size))
		for c.maxCacheSize > 0 && c.currentSize.Load() > c.maxCacheSize {
			if _, _, ok := c.backend.RemoveOldest(); !ok { // nothing left to evict
				break
			}
		}
	})
}

// update runs fn, a change of the backend, and reports the entries it removed
func (c *LruCache[V]) update(fn func()) {
	c.report(c.collect(fn))
}

func (c *LruCache[V]) report(evicted []evictedEntry[V]) {
	for _, e := range evicted {
		c.drop(e)
		_ = c.eventBus.Publish(c.id, e.key) // signal invalidation to other nodes
	}
}

// collect runs fn, a change of the backend, and returns the entries it removed. The caller handles them after the
// lock is released, as OnEvicted may call back into the cache.
func (c *LruCache[V]) collect(fn func()) []evictedEntry[V] {
	c.updateMu.Lock()
	defer c.updateMu.Unlock()
	fn()
	res := c.evicted
	c.evicted = nil
	return res
}

func (c *LruCache[V]) drop(e evictedEntry[V]) {
	if c.onEvicted != nil {
		c.onEvicted(e.key, e.value)
	}
}

// Peek returns the key value (or undefined if not found) without updating the "recently used"-ness of the key.
func (c *LruCache[V]) Peek(key string) (V, bool) {
	return c.backend.Peek(key)
}

// Purge clears the cache completely.
func (c *LruCache[V]) Purge() {
	c.update(c.backend.Purge)
}

// Invalidate removes keys with passed predicate fn, i.e. fn(key) should be true to get evicted
func (c *LruCache[V]) Invalidate(fn func(key string) bool) {
	for _, k := range c.backend.Keys() { // Keys() returns copy of cache's key, safe to remove directly
		if fn(k) {
			c.Delete(k)
		}
	}
}

// Delete cache item by key
func (c *LruCache[V]) Delete(key string) {
	c.update(func() { c.backend.Remove(key) })
}

// Keys returns cache keys
func (c *LruCache[V]) Keys() (res []string) {
	return c.backend.Keys()
}

// Stat returns cache statistics
func (c *LruCache[V]) Stat() CacheStat {
	return c.stat(c.size(), c.keys())
}

// String formats the hits, misses and errors, with no call to the backend, so it is safe in an OnEvicted handler
func (c *LruCache[V]) String() string {
	return c.stat(0, 0).String()
}

// Close does nothing for this type of cache
func (c *LruCache[V]) Close() error {
	return nil
}

// onBusEvent reacts on invalidation message triggered by event bus from another cache instance. The removal of
// a key is not published again: with OnEvicted handlers that reload it, two instances would invalidate each other
// without end.
func (c *LruCache[V]) onBusEvent(id, key string) {
	if id == c.id { // prevent reaction on event from this cache
		return
	}
	if c.relayFlush(id, key) {
		return
	}
	for _, e := range c.collect(func() { c.backend.Remove(key) }) {
		c.drop(e)
	}
}

// dropStale removes the keys and does not publish them. It does not wait for OnEvicted, as the bus and Get of Scache
// call it, and the handler may wait for either of them.
func (c *LruCache[V]) dropStale(keys ...string) {
	evicted := c.collect(func() {
		for _, key := range keys {
			c.backend.Remove(key)
		}
	})
	go func() {
		for _, e := range evicted {
			c.drop(e)
		}
	}()
}

// publishFlush sends a Scache Flush event to the other instances
func (c *LruCache[V]) publishFlush(event string) {
	_ = c.eventBus.Publish(c.id, event)
}

func (c *LruCache[V]) size() int64 {
	return c.currentSize.Load()
}

func (c *LruCache[V]) keys() int {
	return c.backend.Len()
}
