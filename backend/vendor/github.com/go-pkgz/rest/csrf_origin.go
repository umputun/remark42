package rest

import (
	"fmt"
	"net/url"
	"strings"
)

// parseTrustedOrigin validates a configured origin for both CSRF implementations.
func parseTrustedOrigin(origin string) (string, error) {
	u, err := url.Parse(origin)
	if err != nil {
		return "", fmt.Errorf("invalid origin: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("origin must have scheme and host: %s", origin)
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("origin must not have path: %s", origin)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("origin must not have query or fragment: %s", origin)
	}
	return originKey(u), nil
}

// originKey uses the lowercase form browsers send, as the stdlib compares origins exactly.
func originKey(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}
