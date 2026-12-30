package rest

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"
)

// Timeout is a middleware that enforces a maximum duration for handling a request.
// It runs the next handler with a context deadline and, if the handler has not finished
// by the time the deadline is reached, responds with StatusGatewayTimeout (504) at the
// deadline — regardless of whether the handler observes the context.
//
// The handler's output is buffered until it completes: on success the buffered response
// (status, headers and body) is written through unchanged, except that its Vary values are
// appended to any set outside Timeout; if the deadline fires first, the buffered output is
// discarded, a 504 is sent, and any further writes by the still running handler return
// http.ErrHandlerTimeout. If the parent request context is
// canceled (rather than the deadline being exceeded) Timeout stops waiting for the handler without a
// 504, since the request is being abandoned, and its later writes return the context's
// error (e.g. context.Canceled).
//
// Because the response is buffered, the wrapped ResponseWriter does not support
// http.Flusher or http.Hijacker (matching net/http.TimeoutHandler); streaming and
// connection hijacking are not available under Timeout.
//
// A non-positive timeout disables the middleware: the handler is called directly, with
// no deadline, buffering or 504.
func Timeout(timeout time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if timeout <= 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()
			r = r.WithContext(ctx)

			done := make(chan struct{})
			panicChan := make(chan any, 1)
			tw := &timeoutWriter{h: make(http.Header)}

			go func() {
				defer func() {
					if p := recover(); p != nil {
						panicChan <- p
					}
				}()
				next.ServeHTTP(tw, r)
				close(done)
			}()

			select {
			case p := <-panicChan:
				panic(p)
			case <-done:
				tw.mu.Lock()
				defer tw.mu.Unlock()
				if outside := w.Header().Values("Vary"); len(outside) > 0 {
					// a cache has to know about all of them, those of CORS and Gzip outside Timeout too
					tw.h["Vary"] = slices.Concat(outside, tw.h.Values("Vary"))
				}
				maps.Copy(w.Header(), tw.h)
				w.WriteHeader(cmp.Or(tw.code, http.StatusOK))
				_, _ = w.Write(tw.wbuf.Bytes())
			case <-ctx.Done():
				tw.mu.Lock()
				defer tw.mu.Unlock()
				// discard the buffer and stop further handler writes, recording the cause so a
				// late write returns the real error. Only the deadline yields a 504; a canceled
				// parent means the request is being abandoned, so there is nobody to send it to.
				switch err := ctx.Err(); err {
				case context.DeadlineExceeded:
					tw.err = http.ErrHandlerTimeout
					w.WriteHeader(http.StatusGatewayTimeout)
				default:
					tw.err = err
				}
			}
		})
	}
}

// timeoutWriter buffers a handler's response so the Timeout middleware can either flush
// it on success or discard it and send a 504 once the deadline is reached. All fields
// after mu are guarded by mu, which is also held by the middleware while it drains the
// buffer, so it is safe against a handler goroutine that keeps writing after the timeout.
type timeoutWriter struct {
	h http.Header

	mu   sync.Mutex
	wbuf bytes.Buffer
	code int   // zero means no status is buffered
	err  error // set once the response is timed out or canceled; returned by Write
}

// Header implements http.ResponseWriter and returns the buffered header map.
func (tw *timeoutWriter) Header() http.Header { return tw.h }

// Write implements http.ResponseWriter, buffering the response body. Once the response has
// timed out or been canceled it buffers nothing and returns the recorded error
// (http.ErrHandlerTimeout on deadline, or the context error on cancellation).
func (tw *timeoutWriter) Write(p []byte) (int, error) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.err != nil {
		return 0, tw.err
	}
	tw.setHeaderLocked(http.StatusOK)
	return tw.wbuf.Write(p)
}

// WriteHeader implements http.ResponseWriter, recording the status for the buffered
// response. It is a no-op after the timeout has fired or after the first call. A status that net/http
// panics on makes it panic here, in the handler, where a Recoverer inside Timeout can answer it.
func (tw *timeoutWriter) WriteHeader(code int) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	tw.setHeaderLocked(code)
}

// hasStatus tells whether the buffered response has a status. A write sets it too, and so does an informational
// status such as 103.
func (tw *timeoutWriter) hasStatus() bool {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	return tw.code != 0
}

// reset drops the buffered response and puts header in place of its headers, as http.Error would keep a
// Content-Encoding that doesn't fit its text. It returns false when the response is timed out or canceled, and
// nothing can replace it.
func (tw *timeoutWriter) reset(header http.Header) bool {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.err != nil {
		return false
	}
	clear(tw.h)
	maps.Copy(tw.h, header)
	tw.wbuf.Reset()
	tw.code = 0
	return true
}

func (tw *timeoutWriter) setHeaderLocked(code int) {
	if tw.err != nil || tw.code != 0 {
		return
	}
	if code < 100 || code > 999 {
		panic(fmt.Sprintf("invalid WriteHeader code %v", code))
	}
	tw.code = code
}
