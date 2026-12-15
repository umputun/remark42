package lcw

import (
	"fmt"
	"math"
	"sync/atomic"

	"github.com/google/uuid"
	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/go-pkgz/lcw/v2/eventbus"
)

// LruCache wraps lru.LruCache with loading cache Get and size limits
type LruCache[V any] struct {
	Workers[V]
	CacheStat // not updated, Stat reports the statistics
	counters
	flushRelay
	backend     *lru.Cache[string, V]
	currentSize atomic.Int64
	id          string // uuid identifying cache instance
	loads       loadGroup[V]
}

// NewLruCache makes LRU LoadingCache implementation, 1000 max keys by default
func NewLruCache[V any](opts ...Option[V]) (*LruCache[V], error) {
	res := LruCache[V]{
		Workers: Workers[V]{
			maxKeys:      1000,
			maxValueSize: 0,
			eventBus:     &eventbus.NopPubSub{},
		},
		id: uuid.New().String(),
	}
	for _, opt := range opts {
		if err := opt(&res.Workers); err != nil {
			return nil, fmt.Errorf("failed to set cache option: %w", err)
		}
	}

	err := res.init()
	return &res, err
}

func (c *LruCache[V]) init() error {
	onEvicted := func(key string, value V) {
		if c.onEvicted != nil {
			c.onEvicted(key, value)
		}
		if size, ok := sizeOf(value); ok {
			c.currentSize.Add(-1 * int64(size))
		}
		_ = c.eventBus.Publish(c.id, key) // signal invalidation to other nodes
	}

	var err error
	// OnEvicted called automatically for expired and manually deleted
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
	return c.loads.do(key, func() (V, error) {
		if v, ok := c.backend.Get(key); ok { // filled by the load we were waiting for
			c.hits.Add(1)
			return v, nil
		}

		data, err := fn()
		if err != nil {
			c.errors.Add(1)
			return data, err
		}

		c.misses.Add(1)

		if !c.allowed(key, data) {
			return data, nil
		}

		c.backend.Add(key, data)

		if size, ok := sizeOf(data); ok {
			c.currentSize.Add(int64(size))
			for c.maxCacheSize > 0 && c.currentSize.Load() > c.maxCacheSize {
				if _, _, ok := c.backend.RemoveOldest(); !ok { // nothing left to evict
					break
				}
			}
		}

		return data, nil
	})
}

// Peek returns the key value (or undefined if not found) without updating the "recently used"-ness of the key.
func (c *LruCache[V]) Peek(key string) (V, bool) {
	return c.backend.Peek(key)
}

// Purge clears the cache completely.
func (c *LruCache[V]) Purge() {
	c.backend.Purge()
	c.currentSize.Store(0)
}

// Invalidate removes keys with passed predicate fn, i.e. fn(key) should be true to get evicted
func (c *LruCache[V]) Invalidate(fn func(key string) bool) {
	for _, k := range c.backend.Keys() { // Keys() returns copy of cache's key, safe to remove directly
		if fn(k) {
			c.backend.Remove(k)
		}
	}
}

// Delete cache item by key
func (c *LruCache[V]) Delete(key string) {
	c.backend.Remove(key)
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

// onBusEvent reacts on invalidation message triggered by event bus from another cache instance
func (c *LruCache[V]) onBusEvent(id, key string) {
	if id == c.id { // prevent reaction on event from this cache
		return
	}
	if c.relayFlush(key) {
		return
	}
	if c.backend.Contains(key) {
		c.backend.Remove(key)
	}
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

func (c *LruCache[V]) allowed(key string, data V) bool {
	if c.maxKeySize > 0 && len(key) > c.maxKeySize {
		return false
	}
	if size, ok := sizeOf(data); ok {
		if c.maxValueSize > 0 && size > c.maxValueSize {
			return false
		}
	}
	return true
}
