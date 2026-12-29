package rest

import (
	"net/http"
)

// Throttle middleware checks how many request in-fly and rejects with 503 if exceeded.
// A limit of 0 or less disables it.
func Throttle(limit int64) func(http.Handler) http.Handler {
	if limit <= 0 {
		return func(h http.Handler) http.Handler {
			// not h itself: callers get a non-nil http.HandlerFunc whatever the limit is
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) })
		}
	}
	slots := make(chan struct{}, limit) // one per request in flight, shared by all the handlers this middleware wraps
	return func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
				h.ServeHTTP(w, r)
			default:
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		})
	}
}
