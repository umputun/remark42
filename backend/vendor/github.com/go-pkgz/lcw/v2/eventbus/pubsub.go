// Package eventbus provides PubSub interface used for distributed cache invalidation,
// as well as NopPubSub and RedisPubSub implementations.
package eventbus

// PubSub interface is used for distributed cache invalidation.
// Publish sends an invalidation to the subscribers, LruCache does not publish again a key it received from the bus.
// Subscribe sets the func that receives the invalidations.
// A call of that func with an empty fromID and an empty key means that some invalidations may have been missed.
// A Scache then removes all entries of its cache, and a cache without a Scache ignores the call.
type PubSub interface {
	Publish(fromID, key string) error
	Subscribe(fn func(fromID, key string)) error
}

// NopPubSub implements default do-nothing pub-sub (event bus)
type NopPubSub struct{}

// Subscribe does nothing for NopPubSub
func (n *NopPubSub) Subscribe(func(fromID string, key string)) error {
	return nil
}

// Publish does nothing for NopPubSub
func (n *NopPubSub) Publish(string, string) error {
	return nil
}
