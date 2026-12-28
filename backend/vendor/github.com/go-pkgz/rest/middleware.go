package rest

import (
	"context"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/go-pkgz/rest/internal/logtext"
	"github.com/go-pkgz/rest/internal/urlmask"
	"github.com/go-pkgz/rest/logger"
	"github.com/go-pkgz/rest/realip"
)

// Wrap converts a list of middlewares to nested calls (in reverse order)
func Wrap(handler http.Handler, mws ...func(http.Handler) http.Handler) http.Handler {
	for _, mw := range slices.Backward(mws) {
		handler = mw(handler)
	}
	return handler
}

// AppInfo adds custom app-info to the response header
func AppInfo(app, author, version string) func(http.Handler) http.Handler {
	f := func(h http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Author", author)
			w.Header().Set("App-Name", app)
			w.Header().Set("App-Version", version)
			if mhost := os.Getenv("MHOST"); mhost != "" {
				w.Header().Set("Host", mhost)
			}
			h.ServeHTTP(w, r)
		}
		return http.HandlerFunc(fn)
	}
	return f
}

// Ping middleware response with pong to /ping. Stops chain if ping request detected.
// Handles both GET and HEAD methods - HEAD returns headers only without body,
// which is useful for lightweight health checks by monitoring tools.
func Ping(next http.Handler) http.Handler {
	fn := func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == "GET" || r.Method == "HEAD") && strings.HasSuffix(strings.ToLower(r.URL.Path), "/ping") {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
			if r.Method == "GET" {
				_, _ = w.Write([]byte("pong"))
			}
			return
		}
		next.ServeHTTP(w, r)
	}
	return http.HandlerFunc(fn)
}

// Health middleware response with health info and status (200 if healthy). Stops chain if health request detected
// passed checkers implements custom health checks and returns error if health check failed. The check has to return name
// regardless to the error state.
// For production usage this middleware should be used with throttler and, optionally, with BasicAuth middlewares
func Health(path string, checkers ...func(ctx context.Context) (name string, err error)) func(http.Handler) http.Handler {

	type hr struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Error  string `json:"error,omitempty"`
	}

	return func(h http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || !strings.EqualFold(r.URL.Path, path) {
				h.ServeHTTP(w, r) // not the health check request, continue the chain
				return
			}
			resp := []hr{}
			var anyError bool
			for _, check := range checkers {
				name, err := check(r.Context())
				hh := hr{Name: name, Status: "ok"}
				if err != nil {
					hh.Status = "failed"
					hh.Error = err.Error()
					anyError = true
				}
				resp = append(resp, hh)
			}
			status := http.StatusOK
			if anyError {
				status = http.StatusServiceUnavailable
			}
			_ = EncodeJSON(w, status, resp)
		}
		return http.HandlerFunc(fn)
	}
}

// Recoverer is a middleware that recovers from panics, logs the panic and returns a HTTP 500 status if possible.
// Once the response has started it panics with http.ErrAbortHandler instead, so the server cuts the response off.
// Directly inside Timeout it drops the buffered response, if there is a status in it, and still returns the 500,
// until the deadline.
// http.ErrAbortHandler is passed through untouched, as net/http relies on it reaching the server to abort
// the response and close the connection.
func Recoverer(l logger.Backend) func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			sw := &startedWriter{ResponseWriter: w}
			tw, buffered := w.(*timeoutWriter)
			var outerHeader http.Header
			if buffered {
				outerHeader = tw.Header().Clone()
			}
			defer func() {
				if rvr := recover(); rvr != nil {
					if rvr == http.ErrAbortHandler {
						panic(rvr)
					}
					l.Logf("request panic for %s from %s, %v", logtext.OneLine(urlmask.String(r.URL)), r.RemoteAddr, rvr)
					l.Logf("%s", debug.Stack()) // an argument, as a stack can have "%" in it: yaml.v3 is "yaml%2ev3" there
					if sw.started || (buffered && tw.hasStatus()) {
						if r.MultipartForm != nil {
							_ = r.MultipartForm.RemoveAll() // over HTTP/1 net/http does it only for a handler that returns
						}
						if !buffered || !tw.reset(outerHeader) {
							panic(http.ErrAbortHandler)
						}
					}
					http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				}
			}()
			h.ServeHTTP(wrapStartedWriter(sw), r)
		}
		return http.HandlerFunc(fn)
	}
}

// Headers middleware adds headers to request. Each entry is "key:value", split on the first colon,
// so the value may contain colons; an entry without a colon is skipped.
func Headers(headers ...string) func(http.Handler) http.Handler {

	return func(h http.Handler) http.Handler {

		fn := func(w http.ResponseWriter, r *http.Request) {
			for _, h := range headers {
				key, value, ok := strings.Cut(h, ":")
				if !ok {
					continue
				}
				r.Header.Set(strings.TrimSpace(key), strings.TrimSpace(value))
			}
			h.ServeHTTP(w, r)
		}
		return http.HandlerFunc(fn)
	}
}

// Maybe middleware will allow you to change the flow of the middleware stack execution depending on return
// value of maybeFn(request). This is useful for example if you'd like to skip a middleware handler if
// a request does not satisfy the maybeFn logic.
// borrowed from https://github.com/go-chi/chi/blob/master/middleware/maybe.go
func Maybe(mw func(http.Handler) http.Handler, maybeFn func(r *http.Request) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		wrapped := mw(next) // once, the middleware can keep a state for all requests in it
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if maybeFn(r) {
				wrapped.ServeHTTP(w, r)
			} else {
				next.ServeHTTP(w, r)
			}
		})
	}
}

// RealIP is a middleware that sets a http.Request's RemoteAddr to the client's real IP.
// It checks headers in the following priority order:
//  1. X-Real-IP - trusted proxy (nginx/reproxy) sets this to actual client
//  2. CF-Connecting-IP - Cloudflare's header for original client
//  3. X-Forwarded-For - leftmost public IP (original client in CDN/proxy chain)
//  4. RemoteAddr - fallback for direct connections
//
// Only public IPs are accepted from headers; private/loopback/link-local IPs are skipped.
//
// This middleware should only be used if user can trust the headers sent with request.
// If reverse proxies are configured to pass along arbitrary header values from the client,
// or if this middleware used without a reverse proxy, malicious clients could set anything
// as these headers and spoof their IP address.
func RealIP(h http.Handler) http.Handler {
	fn := func(w http.ResponseWriter, r *http.Request) {
		if rip, err := realip.Get(r); err == nil {
			r.RemoteAddr = rip
		}
		h.ServeHTTP(w, r)
	}

	return http.HandlerFunc(fn)
}

// ipForwardingHeaders are the request headers realip.Get reads the client IP from
var ipForwardingHeaders = []string{"X-Real-IP", "X-Forwarded-For", "CF-Connecting-IP"}

// RealIPWithTrustedProxies is a middleware that sets a http.Request's RemoteAddr to the client IP, which it
// takes from X-Forwarded-For only when the direct peer is one of the trusted proxies, see realip.GetTrusted;
// realip.PreferXRealIP makes it read X-Real-IP first. Any other peer is known by its own address, without the
// port. A RemoteAddr that holds no IP, such as a Unix-socket peer, is left as it is and the client address is
// lost, so the middleware does not fit a Unix-socket listener. With no trusted proxies every request keeps its
// peer's address. Build the list with realip.ParseTrustedProxies, and keep only proxies in it: any host in a
// trusted range can set the client address. A trusted proxy has to append to X-Forwarded-For unless
// realip.PreferXRealIP fits, see realip.GetTrusted.
//
// The forwarding headers, X-Real-IP, X-Forwarded-For and CF-Connecting-IP, are removed from every request,
// so realip.Get, the request logger and OnlyFrom further down the chain see the same address, and a header
// a client sent cannot change it there. Mount it ahead of (outside) the request logger: the headers go from
// the map that request copies above it share, while RemoteAddr changes only on the request it is given, so a
// logger above it logs the proxy's address when a middleware in between copies the request, as Trace does.
// An httputil.ReverseProxy below it forwards no client address unless its Rewrite sets X-Forwarded-For from
// the RemoteAddr this middleware wrote, after any SetXForwarded.
func RealIPWithTrustedProxies(trustedProxies []*net.IPNet, opts ...realip.TrustedOption) func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			if rip, err := realip.GetTrusted(r, trustedProxies, opts...); err == nil {
				r.RemoteAddr = rip
			}
			for _, name := range ipForwardingHeaders {
				r.Header.Del(name)
			}
			h.ServeHTTP(w, r)
		}
		return http.HandlerFunc(fn)
	}
}

// Reject is a middleware that conditionally rejects requests with a given status code and message.
// user-defined condition function rejectFn is used to determine if the request should be rejected.
func Reject(errCode int, errMsg string, rejectFn func(r *http.Request) bool) func(h http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			if rejectFn(r) {
				http.Error(w, errMsg, errCode)
				return
			}
			h.ServeHTTP(w, r)
		}
		return http.HandlerFunc(fn)
	}
}
