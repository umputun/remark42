//go:build go1.25

package rest

import "net/http"

// CrossOriginProtection provides CSRF protection using modern browser Fetch metadata.
// It validates requests using Sec-Fetch-Site and Origin headers, rejecting cross-origin
// state-changing requests. Safe methods (GET, HEAD, OPTIONS) are always allowed.
//
// Built with a Go 1.25+ toolchain, this wraps the stdlib http.CrossOriginProtection.
// With an earlier toolchain, it provides a custom implementation with simpler bypass patterns.
type CrossOriginProtection struct {
	stdlib *http.CrossOriginProtection
}

// NewCrossOriginProtection creates a new CSRF protection middleware.
func NewCrossOriginProtection() *CrossOriginProtection {
	return &CrossOriginProtection{
		stdlib: http.NewCrossOriginProtection(),
	}
}

// AddTrustedOrigin adds an origin that should be allowed to make cross-origin requests.
// The origin must be in the format "scheme://host" or "scheme://host:port".
// Returns an error if the origin format is invalid.
func (c *CrossOriginProtection) AddTrustedOrigin(origin string) error {
	normalized, err := parseTrustedOrigin(origin)
	if err != nil {
		return err
	}
	return c.stdlib.AddTrustedOrigin(normalized)
}

// AddBypassPattern adds a URL pattern that should bypass CSRF protection.
// Patterns follow the same syntax as http.ServeMux (e.g., "/api/webhook", "/oauth/", "POST /hooks/{id}"),
// and it panics if the pattern conflicts with one already added.
// Use sparingly and only for endpoints that have alternative authentication.
func (c *CrossOriginProtection) AddBypassPattern(pattern string) {
	c.stdlib.AddInsecureBypassPattern(pattern)
}

// SetDenyHandler sets a custom handler for rejected requests.
// If not set, rejected requests receive a 403 Forbidden response.
func (c *CrossOriginProtection) SetDenyHandler(h http.Handler) {
	c.stdlib.SetDenyHandler(h)
}

// Check validates a request against CSRF protection rules.
// Returns nil if the request is allowed, or an error describing why it was rejected.
// It only reports the result; the deny handler is used by Handler alone.
func (c *CrossOriginProtection) Check(r *http.Request) error {
	return c.stdlib.Check(r)
}

// Handler wraps an http.Handler with CSRF protection.
// Rejected requests receive a 403 Forbidden response (or custom deny handler).
func (c *CrossOriginProtection) Handler(h http.Handler) http.Handler {
	return c.stdlib.Handler(h)
}
