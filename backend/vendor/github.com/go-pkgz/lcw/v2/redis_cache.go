package lcw

import (
	"context"
	"encoding"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisValueSizeLimit is maximum allowed value size in Redis
const RedisValueSizeLimit = 512 * 1024 * 1024

// RedisCache implements LoadingCache for Redis.
type RedisCache[V any] struct {
	Workers[V]
	CacheStat // not updated, Stat reports the statistics
	counters
	backend redis.UniversalClient
	loads   loadGroup[V]
}

// NewRedisCache makes Redis LoadingCache implementation.
// Supports only string and string-based types and will return error otherwise.
// Without RedisKeyPrefix the cache assumes exclusive ownership of the selected Redis database,
// i.e. Purge flushes it entirely and Keys, Stat and MaxKeys count every key in it.
// MaxCacheSize is not supported by this backend, it is accepted but ignored, and Stat reports size 0.
func NewRedisCache[V any](backend redis.UniversalClient, opts ...Option[V]) (*RedisCache[V], error) {
	// check if V is string, not underlying type but directly, and otherwise return error if strToV is nil as it should be defined

	res := RedisCache[V]{
		Workers: Workers[V]{
			ttl: 5 * time.Minute,
		},
	}
	if err := res.applyOptions(opts); err != nil {
		return nil, err
	}

	// check if underlying type is string, so we can safely store it in Redis
	// the type is taken from a nil *V, as reflect.TypeOf of a zero V is nil for an interface type
	var v V
	if reflect.TypeOf((*V)(nil)).Elem().Kind() != reflect.String {
		return nil, fmt.Errorf("can't store non-string types in Redis cache")
	}
	switch any(v).(type) {
	case string:
	// check strToV option only for string-like but non string types
	default:
		if res.strToV == nil {
			return nil, fmt.Errorf("StrToV option should be set for string-like type")
		}
	}

	if res.maxValueSize <= 0 || res.maxValueSize > RedisValueSizeLimit {
		res.maxValueSize = RedisValueSizeLimit
	}

	res.backend = backend

	return &res, nil
}

// fullKey makes the physical redis key for the given logical key
func (c *RedisCache[V]) fullKey(key string) string {
	return c.redisKeyPrefix + key
}

// nodeAttempts is the number of attempts for a command sent to a node of a cluster or a ring
const nodeAttempts = 3

// eachNode calls fn for every server with keys: all masters of a cluster, all shards of a ring, or the only server of
// another client. The calls for several servers run at the same time.
// Cluster and ring clients send commands without a key, such as Keys and FlushDB, to a single node.
// A failed fn is repeated on a node up to the number of attempts, or not at all if the client has retries turned off.
func (c *RedisCache[V]) eachNode(attempts int, fn func(ctx context.Context, node redis.Cmdable) error) {
	onNode := func(ctx context.Context, node *redis.Client) error {
		for i := 0; i < attempts; i++ { // node clients have retries disabled by default
			if fn(ctx, node) == nil {
				break
			}
		}
		return nil
	}
	switch client := c.backend.(type) {
	case *redis.ClusterClient:
		if client.Options().MaxRedirects == 0 {
			attempts = 1
		}
		_ = client.ForEachMaster(context.Background(), onNode)
	case *redis.Ring:
		if client.Options().MaxRetries == 0 {
			attempts = 1
		}
		_ = client.ForEachShard(context.Background(), onNode)
	default:
		_ = fn(context.Background(), client)
	}
}

// scanKeys returns all physical keys belonging to this cache
func (c *RedisCache[V]) scanKeys(attempts int) (res []string) {
	pattern := escapeGlob(c.redisKeyPrefix) + "*"
	var lock sync.Mutex
	c.eachNode(attempts, func(ctx context.Context, node redis.Cmdable) error {
		keys, err := node.Keys(ctx, pattern).Result()
		if err != nil {
			return err
		}
		lock.Lock()
		defer lock.Unlock()
		res = append(res, keys...)
		return nil
	})
	slices.Sort(res) // two shards of a ring can have the same key after one of them was down
	return slices.Compact(res)
}

// del removes a physical key, on a ring from every live shard: a shard that was down can have an old copy
func (c *RedisCache[V]) del(key string) {
	ring, ok := c.backend.(*redis.Ring)
	if !ok {
		c.backend.Del(context.Background(), key)
		return
	}
	owner, _ := ring.GetShardClientForKey(key)
	c.eachNode(nodeAttempts, func(ctx context.Context, node redis.Cmdable) error {
		if node == owner {
			ring.Del(ctx, key) // sent to the owner with the ring's own attempts and pauses between them
			return nil
		}
		return node.Del(ctx, key).Err()
	})
}

// Get gets value by key or load with fn if not found in cache
func (c *RedisCache[V]) Get(key string, fn func() (V, error)) (data V, err error) {
	val, found, err := c.lookup(key)
	if found || err != nil {
		return c.toV(val), err
	}

	// concurrent callers for the same key wait for the first load instead of loading on their own
	return c.loads.do(key, func() (V, error) {
		val, found, err := c.lookup(key)
		if err != nil {
			var empty V // val holds no value here, no point running StrToV over it
			return empty, err
		}
		if found { // filled by the load we were waiting for
			return c.toV(val), nil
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

		if _, setErr := c.backend.Set(context.Background(), c.fullKey(key), c.toRedis(data), c.ttl).Result(); setErr != nil {
			c.errors.Add(1)
			return data, setErr
		}

		return data, nil
	})
}

// lookup reads the key from redis and counts a hit or an error; a miss is counted by the load that follows it
func (c *RedisCache[V]) lookup(key string) (val string, found bool, err error) {
	val, err = c.backend.Get(context.Background(), c.fullKey(key)).Result()
	switch {
	case err == nil:
		c.hits.Add(1)
		return val, true, nil
	case errors.Is(err, redis.Nil): // no such key
		return "", false, nil
	default: // a broken backend is not a miss
		c.errors.Add(1)
		return val, false, err
	}
}

// toRedis returns the value to hand to the redis client. go-redis writes a string or an
// encoding.BinaryMarshaler but refuses other named string types, so those are passed as their
// underlying string, which StrToV turns back into V on read
func (c *RedisCache[V]) toRedis(data V) any {
	switch v := any(data).(type) {
	case string, encoding.BinaryMarshaler:
		return v
	}
	return reflect.ValueOf(data).String() // NewRedisCache accepts only types of string kind
}

// toV converts the string stored in redis back to V, directly for string and via StrToV for string-based types
func (c *RedisCache[V]) toV(s string) V {
	var v V
	if _, ok := any(v).(string); ok {
		return any(s).(V)
	}
	return c.strToV(s)
}

// Invalidate removes keys with passed predicate fn, i.e. fn(key) should be true to get evicted
func (c *RedisCache[V]) Invalidate(fn func(key string) bool) {
	for _, key := range c.scanKeys(nodeAttempts) { // Keys() returns copy of cache's key, safe to remove directly
		if fn(strings.TrimPrefix(key, c.redisKeyPrefix)) {
			c.del(key)
		}
	}
}

// Peek returns the key value (or undefined if not found) without updating the "recently used"-ness of the key.
func (c *RedisCache[V]) Peek(key string) (data V, found bool) {
	ret, err := c.backend.Get(context.Background(), c.fullKey(key)).Result()
	if err != nil {
		var emptyValue V
		return emptyValue, false
	}
	return c.toV(ret), true
}

// Purge clears the cache completely. Without RedisKeyPrefix set it flushes the whole redis database.
func (c *RedisCache[V]) Purge() {
	if c.redisKeyPrefix == "" {
		c.eachNode(nodeAttempts, func(ctx context.Context, node redis.Cmdable) error { return node.FlushDB(ctx).Err() })
		return
	}
	// deleted one by one, a multi-key Del is routed by the first key's slot
	// and fails across slots on a cluster client
	for _, key := range c.scanKeys(nodeAttempts) {
		c.del(key)
	}
}

// Delete cache item by key
func (c *RedisCache[V]) Delete(key string) {
	c.del(c.fullKey(key))
}

// Keys gets all keys for the cache
func (c *RedisCache[V]) Keys() (res []string) {
	keys := c.scanKeys(nodeAttempts)
	res = make([]string, 0, len(keys))
	for _, key := range keys {
		res = append(res, strings.TrimPrefix(key, c.redisKeyPrefix))
	}
	return res
}

// Stat returns cache statistics
func (c *RedisCache[V]) Stat() CacheStat {
	return c.stat(c.size(), c.keys())
}

// String formats the hits, misses and errors, with no call to the backend, so it is safe in an OnEvicted handler
func (c *RedisCache[V]) String() string {
	return c.stat(0, 0).String()
}

// Close closes underlying connections
func (c *RedisCache[V]) Close() error {
	return c.backend.Close()
}

func (c *RedisCache[V]) size() int64 {
	return 0
}

// keys counts the keys. It runs for every new key if MaxKeys is set, so a failed command is not repeated.
func (c *RedisCache[V]) keys() int {
	if c.redisKeyPrefix == "" {
		var size atomic.Int64
		c.eachNode(1, func(ctx context.Context, node redis.Cmdable) error {
			size.Add(node.DBSize(ctx).Val())
			return nil
		})
		return int(size.Load())
	}
	return len(c.scanKeys(1))
}

func (c *RedisCache[V]) allowed(key string, data V) bool {
	if c.maxKeys > 0 && c.keys() >= c.maxKeys {
		return false
	}
	return c.fits(key, data)
}

// escapeGlob escapes redis glob-style pattern metacharacters, so a key prefix
// containing them still matches literally
func escapeGlob(s string) string {
	replacer := strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`, "]", `\]`)
	return replacer.Replace(s)
}
