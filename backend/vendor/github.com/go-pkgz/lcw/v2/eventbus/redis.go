package eventbus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// NewRedisPubSub creates new RedisPubSub with given parameters.
// Returns an error in case of problems with creating PubSub client for specified channel.
func NewRedisPubSub(addr, channel string) (*RedisPubSub, error) {
	// RESP2, because with RESP3 go-redis before v9.20.1 drops a message if its first bytes arrive in two reads
	client := redis.NewClient(&redis.Options{Addr: addr, Protocol: 2})
	pubSub := client.Subscribe(context.Background(), channel)
	// wait for subscription to be created and ignore the message
	if _, err := pubSub.Receive(context.Background()); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("problem subscribing to channel %s on address %s: %w", channel, addr, err)
	}
	return &RedisPubSub{client: client, pubSub: pubSub, channel: channel, done: make(chan struct{})}, nil
}

// RedisPubSub provides Redis implementation for PubSub interface
type RedisPubSub struct {
	client  *redis.Client
	pubSub  *redis.PubSub
	channel string

	done chan struct{}
}

// Subscribe calls provided function on subscription channel provided on new RedisPubSub instance creation.
// It also calls the function with an empty fromID and an empty key once it has subscribed again after a lost
// connection, because Redis does not keep what was published meanwhile.
// Should not be called more than once. Spawns a goroutine and does not return an error.
func (m *RedisPubSub) Subscribe(fn func(fromID, key string)) error {
	go func(done <-chan struct{}, pubsub *redis.PubSub) {
		for {
			select {
			case <-done:
				return
			default:
			}
			msg, err := pubsub.Receive(context.Background())
			if err != nil {
				// with redis unreachable every read dials it and fails at once, the pause limits the dials
				select {
				case <-done:
					return
				case <-time.After(100 * time.Millisecond):
				}
				continue
			}

			switch msg := msg.(type) {
			case *redis.Message:
				fromID, key, _ := strings.Cut(msg.Payload, "$")
				fn(fromID, key)
			case *redis.Subscription: // NewRedisPubSub took the first one, any other follows a lost connection
				fn("", "")
			}
		}
	}(m.done, m.pubSub)

	return nil
}

// Publish publishes provided message to channel provided on new RedisPubSub instance creation
func (m *RedisPubSub) Publish(fromID, key string) error {
	return m.client.Publish(context.Background(), m.channel, fromID+"$"+key).Err()
}

// Close cleans up running goroutines and closes Redis clients. Should not be called more than once.
func (m *RedisPubSub) Close() error {
	close(m.done)

	var errs []error
	if err := m.pubSub.Close(); err != nil {
		errs = append(errs, fmt.Errorf("problem closing pubSub client: %w", err))
	}
	if err := m.client.Close(); err != nil {
		errs = append(errs, fmt.Errorf("problem closing redis client: %w", err))
	}
	return errors.Join(errs...)
}
