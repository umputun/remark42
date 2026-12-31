package lcw

import (
	"fmt"
	"time"

	"github.com/go-pkgz/lcw/v2/eventbus"
)

// Workers holds cache configuration options
type Workers[V any] struct {
	maxKeys      int
	maxValueSize int
	maxKeySize   int
	maxCacheSize int64
	ttl          time.Duration
	onEvicted    func(key string, value V)
	eventBus     eventbus.PubSub
	strToV       func(string) V

	redisKeyPrefix string
}

// fits checks the key and the value against MaxKeySize and MaxValSize
func (o *Workers[V]) fits(key string, data V) bool {
	if o.maxKeySize > 0 && len(key) > o.maxKeySize {
		return false
	}
	size, ok := sizeOf(data)
	return !ok || o.maxValueSize <= 0 || size <= o.maxValueSize
}

// Option func type
type Option[V any] func(o *Workers[V]) error

func (o *Workers[V]) applyOptions(opts []Option[V]) error {
	for _, opt := range opts {
		if err := opt(o); err != nil {
			return fmt.Errorf("failed to set cache option: %w", err)
		}
	}
	return nil
}

// WorkerOptions holds the option setting methods
type WorkerOptions[T any] struct{}

// NewOpts creates a new WorkerOptions instance
func NewOpts[T any]() *WorkerOptions[T] {
	return &WorkerOptions[T]{}
}

// MaxValSize functional option defines the largest value's size allowed to be cached.
// Applies to values implementing Sizer as well as []byte and string, other types are not limited.
// By default it is 0, which means unlimited.
func (o *WorkerOptions[V]) MaxValSize(maximum int) Option[V] {
	return func(o *Workers[V]) error {
		if maximum < 0 {
			return fmt.Errorf("negative max value size")
		}
		o.maxValueSize = maximum
		return nil
	}
}

// MaxKeySize functional option defines the largest key's size allowed to be used in cache
// By default it is 0, which means unlimited.
func (o *WorkerOptions[V]) MaxKeySize(maximum int) Option[V] {
	return func(o *Workers[V]) error {
		if maximum < 0 {
			return fmt.Errorf("negative max key size")
		}
		o.maxKeySize = maximum
		return nil
	}
}

// MaxKeys functional option defines how many keys to keep.
// By default, it is 1000 for LruCache and ExpirableCache, and unlimited for RedisCache. 0 means unlimited.
func (o *WorkerOptions[V]) MaxKeys(maximum int) Option[V] {
	return func(o *Workers[V]) error {
		if maximum < 0 {
			return fmt.Errorf("negative max keys")
		}
		o.maxKeys = maximum
		return nil
	}
}

// MaxCacheSize functional option defines the total size of cached data.
// Applies to values implementing Sizer as well as []byte and string, other types are not counted.
// Not supported by RedisCache, which accepts the option but ignores it.
// By default, it is 0, which means unlimited.
func (o *WorkerOptions[V]) MaxCacheSize(maximum int64) Option[V] {
	return func(o *Workers[V]) error {
		if maximum < 0 {
			return fmt.Errorf("negative max cache size")
		}
		o.maxCacheSize = maximum
		return nil
	}
}

// TTL functional option defines how long an entry is kept.
// Used by ExpirableCache and RedisCache. TTL of 0 means entries do not expire.
func (o *WorkerOptions[V]) TTL(ttl time.Duration) Option[V] {
	return func(o *Workers[V]) error {
		if ttl < 0 {
			return fmt.Errorf("negative ttl")
		}
		o.ttl = ttl
		return nil
	}
}

// OnEvicted sets callback on invalidation event.
// LruCache calls it with no lock held and after the load that evicted the value, but ExpirableCache calls it while
// its backend lock is held, so with ExpirableCache the handler must not call back into the same cache.
// The handler has to be safe for concurrent calls. For the entries a Scache removes after the event bus reconnects, and
// for a value it does not keep because its key was published during the load, it runs in the background with no lock
// held, and the key may be loaded again by then.
func (o *WorkerOptions[V]) OnEvicted(fn func(key string, value V)) Option[V] {
	return func(o *Workers[V]) error {
		o.onEvicted = fn
		return nil
	}
}

// EventBus sets PubSub for distributed cache invalidation
func (o *WorkerOptions[V]) EventBus(pubSub eventbus.PubSub) Option[V] {
	return func(o *Workers[V]) error {
		o.eventBus = pubSub
		return nil
	}
}

// RedisKeyPrefix sets the prefix for all keys stored in redis, making the cache
// use only its own namespace instead of the whole redis database.
// Applies to RedisCache only, ignored by other backends. Empty by default, which means
// the cache assumes exclusive ownership of the selected redis database.
// Note that with a prefix set and MaxKeys defined, key counting scans the keyspace on every miss.
func (o *WorkerOptions[V]) RedisKeyPrefix(prefix string) Option[V] {
	return func(o *Workers[V]) error {
		o.redisKeyPrefix = prefix
		return nil
	}
}

// StrToV sets strToV function for RedisCache
func (o *WorkerOptions[V]) StrToV(fn func(string) V) Option[V] {
	return func(o *Workers[V]) error {
		o.strToV = fn
		return nil
	}
}
