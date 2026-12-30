// Package notify provides notification functionality.
package notify

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Notifier defines common interface among all notifiers
type Notifier interface {
	fmt.Stringer
	Schema() string                                           // returns the scheme supported by this client, without the colon
	Send(ctx context.Context, destination, text string) error // sends message to provided destination
}

// Send passes the destination to the first notifier whose scheme matches the scheme of the destination,
// compared case-insensitively, and returns its error. A notifier with the "http" scheme also takes "https"
// destinations. A notifier whose Schema is empty takes any destination no other notifier matches, one
// without a scheme included; the first such notifier is used. Without a match, Send returns an
// "unsupported destination schema" error.
func Send(ctx context.Context, notifiers []Notifier, destination, text string) error {
	scheme, _, found := strings.Cut(destination, ":")
	var catchAll Notifier
	for _, n := range notifiers {
		schema := n.Schema()
		if schema == "" {
			if catchAll == nil {
				catchAll = n
			}
			continue
		}
		if found && schemeMatches(scheme, schema) {
			return n.Send(ctx, destination, text)
		}
	}
	if catchAll != nil {
		return catchAll.Send(ctx, destination, text)
	}
	if !found {
		// not the destination itself: a webhook URL that lost its scheme still has the secret path
		return errors.New("unsupported destination schema: no scheme in destination")
	}
	return fmt.Errorf("unsupported destination schema: %s", scheme)
}

// schemeMatches reports whether a destination with the given scheme goes to a notifier with the given schema.
// The comparison ignores case and a trailing ":" or "://" on the schema, so "mailto:" and "https://" match
// as well. A bare "http" also takes https; "http:" and "http://" take only http.
func schemeMatches(scheme, schema string) bool {
	if strings.EqualFold(schema, "http") && strings.EqualFold(scheme, "https") {
		return true
	}
	return strings.EqualFold(scheme, strings.TrimSuffix(strings.TrimSuffix(schema, "://"), ":"))
}

// destinationURL parses the destination of a notifier with the given schema
func destinationURL(destination, schema string) (*url.URL, error) {
	u, err := url.Parse(destination)
	if err != nil {
		return nil, err
	}
	if u.Scheme != schema {
		return nil, fmt.Errorf("unsupported scheme %s, should be %s", u.Scheme, schema)
	}
	return u, nil
}
