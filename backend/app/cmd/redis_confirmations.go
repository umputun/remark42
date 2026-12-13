package cmd

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/go-pkgz/auth/v2/provider"
	"github.com/redis/go-redis/v9"
)

// redisConfirmations records the redeemed email confirmations in Redis, so a confirmation link signs in once
// across all the instances that share the Redis of the redis_pub_sub cache. Without it each instance keeps
// its own record, and a link redeemed on one instance would sign in again on another.
type redisConfirmations struct {
	client redisSetNX
	closer io.Closer
}

// redisSetNX is the part of the Redis client the confirmations use
type redisSetNX interface {
	SetNX(ctx context.Context, key string, value any, expiration time.Duration) *redis.BoolCmd
}

// redisConfirmationTimeout limits one Redis call, socket reads and writes included, to below the auth routes'
// 5s timeout, so a stalled Redis refuses the sign-in before the route answers 504. A SET that Redis applied
// but answered too late still uses the link up, and the reader asks for a new one
const redisConfirmationTimeout = 3 * time.Second

// MarkUsed records the confirmation and reports whether it was recorded already
func (r *redisConfirmations) MarkUsed(key string, ttl time.Duration) (alreadyUsed bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), redisConfirmationTimeout)
	defer cancel()
	set, err := r.client.SetNX(ctx, "remark42-confirmation:"+key, 1, ttl).Result()
	if err != nil {
		return false, fmt.Errorf("redis SET failed: %w", err) // the key stays out of the error, which is logged
	}
	return !set, nil
}

// Close closes the Redis connection
func (r *redisConfirmations) Close() error { return r.closer.Close() }

// makeConfirmations returns the store of redeemed email confirmations shared by the instances, with what closes
// it, for the redis_pub_sub cache; for the other caches it returns nil, and each instance keeps its own record
func (s *ServerCommand) makeConfirmations() (provider.VerifConfirmationStore, io.Closer) {
	if s.Cache.Type != "redis_pub_sub" {
		return nil, nil
	}
	client := redis.NewClient(&redis.Options{Addr: s.Cache.RedisAddr, ContextTimeoutEnabled: true})
	res := &redisConfirmations{client: client, closer: client}
	return res, res
}
