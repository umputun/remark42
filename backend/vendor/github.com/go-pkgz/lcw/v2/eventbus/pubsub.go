// Package eventbus provides PubSub interface used for distributed cache invalidation,
// as well as NopPubSub and RedisPubSub implementations.
package eventbus

// PubSub interface is used for distributed cache invalidation.
// Publish sends an invalidation to the subscribers, LruCache does not publish again a key it received from the bus.
// Subscribe sets the func that receives the invalidations.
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
