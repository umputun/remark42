// Package lcw adds a thin layer on top of lru and expirable cache providing more limits and common interface.
// The primary method to get (and set) data to/from the cache is LoadingCache.Get returning stored data for a given key or
// call provided func to retrieve and store, similar to Guava loading cache.
// Limits allow max values for key size, number of keys, value size and total size of values in the cache.
// CacheStat gives general stats on cache performance.
// 4 flavors of cache provided - NoP (do-nothing cache), ExpirableCache (TTL based), LruCache and RedisCache
package lcw

import (
	"fmt"
	"strings"
	"sync/atomic"
)

// Sizer allows to perform size-based restrictions, optional.
// Values implementing it define their own size, []byte and string are sized by length.
// For any other type both maxValueSize and maxCacheSize checks are ignored.
type Sizer interface {
	Size() int
}

// sizeOf returns the size of the value for size-based restrictions and reports
// whether the value can be sized at all. Sizer takes priority over the built-in types.
func sizeOf(value any) (int, bool) {
	switch v := value.(type) {
	case Sizer:
		return v.Size(), true
	case []byte:
		return len(v), true
	case string:
		return len(v), true
	}
	return 0, false
}

// LoadingCache defines guava-like cache with Get method returning cached value ao retrieving it if not in cache
type LoadingCache[V any] interface {
	Get(key string, fn func() (V, error)) (val V, err error) // load or get from cache
	Peek(key string) (V, bool)                               // get from cache by key
	Invalidate(fn func(key string) bool)                     // invalidate items for func(key) == true
	Delete(key string)                                       // delete by key
	Purge()                                                  // clear cache
	Stat() CacheStat                                         // cache stats
	Keys() []string                                          // list of all keys
	Close() error                                            // close open connections
}

// CacheStat represent stats values
type CacheStat struct {
	Hits   int64
	Misses int64
	Keys   int
	Size   int64
	Errors int64
}

// flushPrefix starts the key of a bus event that carries a Scache Flush to the other cache instances.
// A Scache key never starts with @ followed by anything but @, so it can't be taken for one.
const flushPrefix = "@flush@"

// flushRelay passes a Scache Flush between the cache instances sharing an event bus.
// The cache Scache wraps embeds it, and Scache sets the handler that applies a Flush coming from another instance.
type flushRelay struct {
	handler atomic.Pointer[func(event string)]
}

// setFlushHandler sets the func that applies a Flush event from another instance; the bus may already deliver events
func (f *flushRelay) setFlushHandler(fn func(event string)) {
	f.handler.Store(&fn)
}

// relayFlush hands a Flush event to the handler and reports whether the key was one it took
func (f *flushRelay) relayFlush(key string) bool {
	if !strings.HasPrefix(key, flushPrefix) {
		return false
	}
	fn := f.handler.Load()
	if fn == nil { // no Scache on this cache, the key is handled as any other
		return false
	}
	(*fn)(key)
	return true
}

// counters hold the hits, misses and errors of a cache. The caches embed CacheStat, but don't count in its fields:
// a 64-bit atomic operation on them panics on 32-bit platforms, where they are not always 8-byte aligned, and the
// fields can't be read without a race. Stat reports the counters.
type counters struct {
	hits, misses, errors atomic.Int64
}

// stat returns the counters with the size and the number of keys of the cache
func (c *counters) stat(size int64, keys int) CacheStat {
	return CacheStat{Hits: c.hits.Load(), Misses: c.misses.Load(), Keys: keys, Size: size, Errors: c.errors.Load()}
}

// String formats cache stats
func (s CacheStat) String() string {
	ratio := 0.0
	if s.Hits+s.Misses > 0 {
		ratio = float64(s.Hits) / float64(s.Hits+s.Misses)
	}
	return fmt.Sprintf("{hits:%d, misses:%d, ratio:%.2f, keys:%d, size:%d, errors:%d}",
		s.Hits, s.Misses, ratio, s.Keys, s.Size, s.Errors)
}

// Nop is do-nothing implementation of LoadingCache
type Nop[V any] struct{}

// NewNopCache makes new do-nothing cache
func NewNopCache[V any]() *Nop[V] {
	return &Nop[V]{}
}

// Get calls fn without any caching
func (n *Nop[V]) Get(_ string, fn func() (V, error)) (V, error) { return fn() }

// Peek does nothing and always returns false
func (n *Nop[V]) Peek(string) (V, bool) { var emptyValue V; return emptyValue, false }

// Invalidate does nothing for nop cache
func (n *Nop[V]) Invalidate(func(key string) bool) {}

// Purge does nothing for nop cache
func (n *Nop[V]) Purge() {}

// Delete does nothing for nop cache
func (n *Nop[V]) Delete(string) {}

// Keys does nothing for nop cache
func (n *Nop[V]) Keys() []string { return nil }

// Stat always 0s for nop cache
func (n *Nop[V]) Stat() CacheStat {
	return CacheStat{}
}

// Close does nothing for nop cache
func (n *Nop[V]) Close() error {
	return nil
}
