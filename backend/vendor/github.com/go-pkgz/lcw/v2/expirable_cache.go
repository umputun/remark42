package lcw

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/golang-lru/v2/expirable"

	"github.com/go-pkgz/lcw/v2/eventbus"
)

// ExpirableCache implements LoadingCache with TTL.
type ExpirableCache[V any] struct {
	Workers[V]
	CacheStat // not updated, Stat reports the statistics
	counters
	flushRelay
	currentSize atomic.Int64
	id          string
	backend     *expirable.LRU[string, V]
	loads       loadGroup[V]
	storeMu     sync.Mutex
	closed      atomic.Bool                     // set by Close, evictions reported after it are not published on the event bus
	storing     atomic.Pointer[string]          // key whose expired entry store is removing, keeps the callback from publishing it
	unpublished atomic.Pointer[evictedEntry[V]] // key dropStale is removing, the callback only sets its value
	closeMu     sync.Mutex                      // held to set closed, and to add to dropping unless it is set
	dropping    sync.WaitGroup                  // dropStale calls whose OnEvicted calls are not over
}

// minExpirableTTL is the shortest TTL the backend takes. It removes expired entries every 1/100 of the TTL, and
// the interval of its ticker has to be at least one nanosecond, or it panics in a goroutine of its own.
const minExpirableTTL = 100 * time.Nanosecond

// NewExpirableCache makes expirable LoadingCache implementation, 1000 max keys by default and 5m TTL.
// A TTL from 1 to 99 nanoseconds is an error, TTL(0) makes entries never expire.
// Note that the underlying hashicorp/golang-lru expirable backend calls eviction callbacks while
// holding its own lock, so an OnEvicted handler must not call back into the same cache, it would deadlock.
// The same handler is safe to use with LruCache and with the v1 ExpirableCache.
// Reported upstream as https://github.com/hashicorp/golang-lru/issues/230
// The handler has to be safe for concurrent calls. For the entries a Scache removes after the event bus reconnects, and
// for a value it does not keep because its key was published during the load, it runs in the background with no lock
// held, and the key may be loaded again by then.
func NewExpirableCache[V any](opts ...Option[V]) (*ExpirableCache[V], error) {
	res := ExpirableCache[V]{
		Workers: Workers[V]{
			maxKeys:      1000,
			maxValueSize: 0,
			ttl:          5 * time.Minute,
			eventBus:     &eventbus.NopPubSub{},
		},
		id: uuid.New().String(),
	}

	if err := res.applyOptions(opts); err != nil {
		return nil, err
	}
	if res.ttl > 0 && res.ttl < minExpirableTTL {
		return nil, fmt.Errorf("ttl %v is too short, the minimum is %v", res.ttl, minExpirableTTL)
	}

	res.backend = expirable.NewLRU[string, V](res.maxKeys, func(key string, value V) {
		if e := res.unpublished.Load(); e != nil && e.key == key {
			e.value = value
			res.unpublished.Store(nil)
			return
		}
		// read before OnEvicted: Close sets the flag without the backend lock, and a Close that starts while the
		// handler runs must not stop this removal from being published. The callbacks of Close's own purge read true
		closed := res.closed.Load()
		if res.onEvicted != nil {
			res.onEvicted(key, value)
		}
		if size, ok := sizeOf(value); ok {
			res.currentSize.Add(-1 * int64(size))
		}
		if closed {
			return // a closed cache drops its entries locally, other instances keep their copies
		}
		if k := res.storing.Load(); k != nil && *k == key && res.storing.CompareAndSwap(k, nil) {
			return // the expired entry store removes, see there
		}
		// ignore the error on Publish as we don't have log inside the module and
		// there is no other way to handle it: we publish the cache invalidation
		// and hope for the best
		_ = res.eventBus.Publish(res.id, key)
	}, res.ttl)

	// subscribed once the backend exists, as the bus can deliver an event from another instance right away
	if err := res.eventBus.Subscribe(res.onBusEvent); err != nil {
		return nil, fmt.Errorf("can't subscribe to event bus: %w", err)
	}
	return &res, nil
}

// Get gets value by key or load with fn if not found in cache
func (c *ExpirableCache[V]) Get(key string, fn func() (V, error)) (data V, err error) {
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

		c.store(key, data)
		return data, nil
	})
}

// store adds data to the backend if the limits allow it.
// the checks and the insert run under one lock, otherwise concurrent loads of different keys
// all pass the checks and overshoot MaxCacheSize, or evict entries to stay within MaxKeys.
func (c *ExpirableCache[V]) store(key string, data V) {
	c.storeMu.Lock()
	defer c.storeMu.Unlock()

	// Add would replace an expired entry of the key without the eviction callback, so its size would never
	// be subtracted; it is removed here through the callback, and the marker keeps that removal off the bus.
	// The callback of the first removal of the key takes the marker and skips the publish: when that was another
	// removal, it is published here at once, and when it was this one, only if the limits refuse the new value.
	marker := &key
	c.storing.Store(marker)
	removed := c.backend.Remove(key)
	taken := !c.storing.CompareAndSwap(marker, nil)
	if taken && !removed {
		_ = c.eventBus.Publish(c.id, key)
	}

	if c.admit(key, data) {
		c.backend.Add(key, data)
		return
	}
	if taken && removed {
		_ = c.eventBus.Publish(c.id, key)
	}
}

// admit checks the limits for data and, if they allow it, adds its size to the cache size
func (c *ExpirableCache[V]) admit(key string, data V) bool {
	if !c.allowed(key, data) {
		return false
	}
	if size, ok := sizeOf(data); ok {
		if c.maxCacheSize > 0 && c.currentSize.Load()+int64(size) > c.maxCacheSize {
			return false
		}
		c.currentSize.Add(int64(size))
	}
	return true
}

// Invalidate removes keys with passed predicate fn, i.e. fn(key) should be true to get evicted
func (c *ExpirableCache[V]) Invalidate(fn func(key string) bool) {
	// the keys are read under storeMu, so a key whose expired entry store is replacing is not missed
	c.storeMu.Lock()
	keys := c.backend.Keys()
	c.storeMu.Unlock()
	for _, key := range keys {
		if fn(key) {
			c.Delete(key)
		}
	}
}

// Peek returns the key value (or undefined if not found) without updating the "recently used"-ness of the key.
func (c *ExpirableCache[V]) Peek(key string) (V, bool) {
	return c.backend.Peek(key)
}

// Purge clears the cache completely.
func (c *ExpirableCache[V]) Purge() {
	c.storeMu.Lock()
	defer c.storeMu.Unlock()
	c.backend.Purge()
	c.currentSize.Store(0)
}

// Delete cache item by key
func (c *ExpirableCache[V]) Delete(key string) {
	// under storeMu, so the removal can't fall between store's removal of an expired entry and its add,
	// where it would find nothing to publish
	c.storeMu.Lock()
	defer c.storeMu.Unlock()
	c.backend.Remove(key)
}

// Keys returns cache keys
func (c *ExpirableCache[V]) Keys() (res []string) {
	return c.backend.Keys()
}

// Stat returns cache statistics
func (c *ExpirableCache[V]) Stat() CacheStat {
	return c.stat(c.size(), c.keys())
}

// String formats the hits, misses and errors, with no call to the backend, so it is safe in an OnEvicted handler
func (c *ExpirableCache[V]) String() string {
	return c.stat(0, 0).String()
}

// Close removes all entries, calling OnEvicted for each of them, and publishes none of them on the event bus.
// It returns after all OnEvicted calls for the entries a Scache removed because of a bus event.
// With a TTL other than 0 the cleanup goroutine keeps running, see https://github.com/hashicorp/golang-lru/issues/159.
func (c *ExpirableCache[V]) Close() error {
	c.closeMu.Lock()
	c.closed.Store(true)
	c.closeMu.Unlock()
	c.backend.Purge()
	c.dropping.Wait()
	return nil
}

// onBusEvent reacts on invalidation message triggered by event bus from another cache instance
func (c *ExpirableCache[V]) onBusEvent(id, key string) {
	if id == c.id {
		return
	}
	if c.relayFlush(id, key) {
		return
	}
	c.backend.Remove(key)
}

// dropStale removes the keys and does not publish them. It does nothing once the cache is closed. It does not wait for
// OnEvicted, as the bus and Get of Scache call it, and the handler may wait for either of them.
func (c *ExpirableCache[V]) dropStale(keys ...string) {
	c.closeMu.Lock()
	if c.closed.Load() {
		c.closeMu.Unlock()
		return
	}
	c.dropping.Add(1)
	c.closeMu.Unlock()

	var removed []evictedEntry[V]
	c.storeMu.Lock()
	for _, key := range keys {
		e := &evictedEntry[V]{key: key}
		c.unpublished.Store(e)
		c.backend.Remove(key)
		if c.unpublished.CompareAndSwap(e, nil) { // the callback did not run, the key is not there
			continue
		}
		if size, ok := sizeOf(e.value); ok {
			c.currentSize.Add(-1 * int64(size))
		}
		removed = append(removed, *e)
	}
	c.storeMu.Unlock()
	go func() {
		defer c.dropping.Done()
		if c.onEvicted == nil {
			return
		}
		for _, e := range removed {
			c.onEvicted(e.key, e.value)
		}
	}()
}

// publishFlush sends a Scache Flush event to the other instances, unless the cache is closed
func (c *ExpirableCache[V]) publishFlush(event string) {
	if c.closed.Load() {
		return
	}
	_ = c.eventBus.Publish(c.id, event)
}

func (c *ExpirableCache[V]) size() int64 {
	return c.currentSize.Load()
}

func (c *ExpirableCache[V]) keys() int {
	return c.backend.Len()
}

func (c *ExpirableCache[V]) allowed(key string, data V) bool {
	if c.maxKeys > 0 && c.backend.Len() >= c.maxKeys {
		return false
	}
	return c.fits(key, data)
}
