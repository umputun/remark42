package cmd

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRedisConfirmations_MarkUsed(t *testing.T) {
	fake := &fakeSetNX{keys: map[string]time.Duration{}}
	store := &redisConfirmations{client: fake}

	used, err := store.MarkUsed("token-key", time.Hour)
	require.NoError(t, err)
	assert.False(t, used, "the first redemption")
	assert.Equal(t, map[string]time.Duration{"remark42-confirmation:token-key": time.Hour}, fake.keys, "kept for the ttl")

	used, err = store.MarkUsed("token-key", time.Hour)
	require.NoError(t, err)
	assert.True(t, used, "the second redemption")

	fake.err = errors.New("connection refused")
	_, err = store.MarkUsed("other-key", time.Hour)
	require.EqualError(t, err, "redis SET failed: connection refused")
	assert.NotContains(t, err.Error(), "other-key")
}

func TestServerCommand_MakeConfirmations(t *testing.T) {
	opts := ServerCommand{}
	parseCmd(t, &opts, "https://demo.remark42.com")
	store, closer := opts.makeConfirmations()
	assert.Nil(t, store, "each instance keeps its own record with the memory cache")
	assert.Nil(t, closer)

	opts = ServerCommand{}
	parseCmd(t, &opts, "https://demo.remark42.com", "--cache.type=redis_pub_sub", "--cache.redis_addr=127.0.0.1:1")
	store, closer = opts.makeConfirmations()
	require.NotNil(t, store, "the instances share the record with the redis cache")
	require.NotNil(t, closer)
	_, err := store.MarkUsed("token-key", time.Minute) // nothing listens on port 1
	require.Error(t, err, "a failed redis call refuses the sign-in")
	require.NoError(t, closer.Close())
}

// fakeSetNX keeps the keys SetNX set, with their expiration
type fakeSetNX struct {
	mu   sync.Mutex
	keys map[string]time.Duration
	err  error
}

func (f *fakeSetNX) SetNX(ctx context.Context, key string, _ any, expiration time.Duration) *redis.BoolCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return redis.NewBoolResult(false, f.err)
	}
	if _, ok := f.keys[key]; ok {
		return redis.NewBoolResult(false, nil)
	}
	f.keys[key] = expiration
	_ = ctx
	return redis.NewBoolResult(true, nil)
}
