package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-pkgz/auth/v2/token"
	"github.com/go-pkgz/lgr"
	"github.com/go-pkgz/rest/realip"
	"github.com/go-pkgz/routegroup"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/rest"
)

// TestAtMostEvery checks the call runs at most once an interval, not within the first one, and once for
// concurrent calls
func TestAtMostEvery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		sweep := atMostEvery(time.Minute, func() { calls.Add(1) })
		sweep()
		assert.Equal(t, int32(0), calls.Load(), "not within the first interval")
		time.Sleep(time.Minute)
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(sweep)
		}
		wg.Wait()
		assert.Equal(t, int32(1), calls.Load(), "once for concurrent calls after the interval")
		time.Sleep(30 * time.Second)
		sweep()
		assert.Equal(t, int32(1), calls.Load(), "not again within the interval")
		time.Sleep(30 * time.Second)
		sweep()
		assert.Equal(t, int32(2), calls.Load(), "again after the interval")
	})
}

// TestRateLimiter covers the middleware guarding every route group: a burst past the per-second
// allowance is refused with 429, and a client under the allowance is not. The limiter keys on
// RemoteAddr, so the two cases use different ones rather than waiting for a bucket to refill.
// No response names the client's address or forwarding chain, as shared caches keep image responses.
func TestRateLimiter(t *testing.T) {
	router := routegroup.New(http.NewServeMux())
	router.With(rateLimiter(1)).HandleFunc("GET /limited", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK) // commits the headers, as the picture and image handlers do
	})

	call := func(remoteAddr string) int {
		req := httptest.NewRequest("GET", "http://example.com/limited", http.NoBody)
		req.RemoteAddr = remoteAddr
		req.Header.Set("X-Forwarded-For", "198.51.100.9, 10.0.0.1")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		resp := w.Result()
		assert.NoError(t, resp.Body.Close())
		assert.NotEmpty(t, resp.Header.Get("X-Rate-Limit-Limit"), "the limit is still announced")
		for name, values := range resp.Header {
			for _, v := range values {
				assert.NotContains(t, v, "1.2.3.4", "header %s names the client's address, status %d", name, resp.StatusCode)
				assert.NotContains(t, v, "198.51.100.9", "header %s names the forwarding chain, status %d", name, resp.StatusCode)
			}
		}
		return resp.StatusCode
	}

	// one request a second is allowed, so the first of a burst passes and the rest are refused
	assert.Equal(t, http.StatusOK, call("1.2.3.4:1000"), "first request within the allowance")
	refused := 0
	for range 5 {
		if call("1.2.3.4:1000") == http.StatusTooManyRequests {
			refused++
		}
	}
	assert.Equal(t, 5, refused, "burst past the allowance is refused")

	// a different client has its own bucket and is unaffected
	assert.Equal(t, http.StatusOK, call("5.6.7.8:1000"), "limit is per client, not global")
}

func TestRealIPMiddleware(t *testing.T) {
	// call runs mw with the given peer and (optional) X-Real-IP header and returns what the
	// downstream handler observes; state is per-call, so subtests don't share closure locals.
	call := func(mw func(http.Handler) http.Handler, remoteAddr, xRealIP string) (addr, hdr string) {
		next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			addr, hdr = r.RemoteAddr, r.Header.Get("X-Real-IP")
		})
		req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		req.RemoteAddr = remoteAddr
		if xRealIP != "" {
			req.Header.Set("X-Real-IP", xRealIP)
		}
		mw(next).ServeHTTP(httptest.NewRecorder(), req)
		return addr, hdr
	}

	trusted, err := ParseTrustedProxies([]string{"172.16.0.0/12", "2001:db8::/32"})
	require.NoError(t, err)

	t.Run("no trusted proxies trusts the header from anyone (legacy)", func(t *testing.T) {
		addr, _ := call(realIPMiddleware(nil), "203.0.113.9:1234", "8.8.8.8")
		assert.Equal(t, "8.8.8.8", addr)
	})
	t.Run("trusted v4 peer: forwarding header sets the client IP", func(t *testing.T) {
		addr, _ := call(realIPMiddleware(trusted), "172.18.0.5:5555", "8.8.8.8")
		assert.Equal(t, "8.8.8.8", addr)
	})
	t.Run("trusted v6 peer: forwarding header honored", func(t *testing.T) {
		addr, _ := call(realIPMiddleware(trusted), "[2001:db8::5]:5555", "8.8.8.8")
		assert.Equal(t, "8.8.8.8", addr)
	})
	t.Run("trusted peer without a forwarding header falls back to the socket IP", func(t *testing.T) {
		addr, _ := call(realIPMiddleware(trusted), "172.18.0.5:5555", "")
		assert.Equal(t, "172.18.0.5", addr, "no header to honor, so the bare socket IP is used")
	})
	t.Run("untrusted peer: header stripped, RemoteAddr pinned to bare socket IP", func(t *testing.T) {
		addr, hdr := call(realIPMiddleware(trusted), "203.0.113.9:1234", "8.8.8.8")
		assert.Equal(t, "203.0.113.9", addr, "real socket IP with the port stripped")
		assert.Empty(t, hdr, "spoofed forwarding header removed so nothing downstream can read it")
	})
	t.Run("unparseable RemoteAddr is treated as untrusted, header stripped", func(t *testing.T) {
		addr, hdr := call(realIPMiddleware(trusted), "garbage", "8.8.8.8")
		assert.Equal(t, "garbage", addr, "unparseable peer left as-is, not overwritten")
		assert.Empty(t, hdr, "forwarding header still stripped for a non-trusted peer")
	})
}

// a trusted proxy's request carries headers the proxy wrote next to headers the client sent. The
// address has to come from the former only: X-Real-IP as the proxy set it, or the entries the trusted
// proxies appended to X-Forwarded-For. 8.8.8.8 and 9.9.9.9 stand for what a client forged.
func TestRealIPMiddleware_TrustedPeerHeaders(t *testing.T) {
	trusted, err := ParseTrustedProxies([]string{"172.16.0.0/12", "2001:db8::/32"})
	require.NoError(t, err)

	const proxyV4, proxyV6 = "172.18.0.18:5555", "[2001:db8::5]:5555"
	tbl := []struct {
		name     string
		peer     string
		xRealIP  string
		xff      []string // one element per header line
		cfIP     string
		expected string
	}{
		{name: "public X-Real-IP set by the proxy, client entry ahead of the proxy's in X-Forwarded-For",
			peer: proxyV4, xRealIP: "203.0.113.7", xff: []string{"8.8.8.8, 203.0.113.7"}, expected: "203.0.113.7"},
		{name: "proxy sets X-Real-IP only and relays the client's X-Forwarded-For",
			peer: proxyV4, xRealIP: "203.0.113.7", xff: []string{"8.8.8.8"}, cfIP: "9.9.9.9", expected: "203.0.113.7"},
		{name: "X-Real-IP inside the trusted range, forged X-Forwarded-For",
			peer: proxyV4, xRealIP: "172.18.0.1", xff: []string{"8.8.8.8, 172.18.0.1"}, expected: "172.18.0.1"},
		{name: "X-Real-IP inside the trusted range, forged CF-Connecting-IP",
			peer: proxyV4, xRealIP: "172.18.0.1", xff: []string{"172.18.0.1"}, cfIP: "9.9.9.9", expected: "172.18.0.1"},
		{name: "private X-Real-IP outside the trusted range, forged X-Forwarded-For",
			peer: proxyV4, xRealIP: "192.168.1.20", xff: []string{"8.8.8.8, 192.168.1.20"}, expected: "192.168.1.20"},
		{name: "v4-mapped X-Real-IP is kept as the proxy wrote it",
			peer: proxyV4, xRealIP: "::ffff:203.0.113.7", expected: "::ffff:203.0.113.7"},
		{name: "no X-Real-IP, forged entry ahead of the proxy's in X-Forwarded-For",
			peer: proxyV4, xff: []string{"8.8.8.8, 203.0.113.7"}, expected: "203.0.113.7"},
		{name: "no X-Real-IP, forged CF-Connecting-IP",
			peer: proxyV4, xff: []string{"203.0.113.7"}, cfIP: "9.9.9.9", expected: "203.0.113.7"},
		{name: "no X-Real-IP, forged X-Forwarded-For on a line of its own ahead of the proxy's line",
			peer: proxyV4, xff: []string{"8.8.8.8", "203.0.113.7"}, expected: "203.0.113.7"},
		{name: "X-Real-IP that is not an address is passed over for X-Forwarded-For",
			peer: proxyV4, xRealIP: "unknown", xff: []string{"8.8.8.8, 203.0.113.7"}, expected: "203.0.113.7"},
		{name: "CF-Connecting-IP alone is not read",
			peer: proxyV4, cfIP: "9.9.9.9", expected: "172.18.0.18"},
		{name: "X-Forwarded-For through two trusted proxies",
			peer: proxyV4, xff: []string{"8.8.8.8, 198.51.100.4, 172.18.0.7"}, expected: "198.51.100.4"},
		{name: "X-Forwarded-For with trusted addresses only gives the leftmost",
			peer: proxyV4, xff: []string{"172.18.0.9, 172.18.0.7"}, expected: "172.18.0.9"},
		{name: "malformed entry at the end of X-Forwarded-For gives the proxy's address",
			peer: proxyV4, xff: []string{"8.8.8.8, unknown"}, expected: "172.18.0.18"},
		{name: "empty entry at the end of X-Forwarded-For gives the proxy's address",
			peer: proxyV4, xff: []string{"8.8.8.8,"}, expected: "172.18.0.18"},
		{name: "malformed entry behind a trusted one gives the proxy's address",
			peer: proxyV4, xff: []string{"8.8.8.8, unknown, 172.18.0.7"}, expected: "172.18.0.18"},
		{name: "v6 proxy and v6 addresses in X-Forwarded-For",
			peer: proxyV6, xff: []string{"2001:4860:4860::8888, 2a00:1450:4001::1, 2001:db8::7"}, expected: "2a00:1450:4001::1"},
		{name: "v6 proxy, X-Real-IP set by the proxy",
			peer: proxyV6, xRealIP: "2a00:1450:4001::1", xff: []string{"8.8.8.8, 2a00:1450:4001::1"}, cfIP: "9.9.9.9",
			expected: "2a00:1450:4001::1"},
		{name: "untrusted peer sending all three headers is known by its socket address",
			peer: "203.0.113.9:1234", xRealIP: "8.8.8.8", xff: []string{"8.8.8.8"}, cfIP: "9.9.9.9", expected: "203.0.113.9"},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			var addr, downstream string
			var left http.Header
			next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				addr, left = r.RemoteAddr, r.Header.Clone()
				// the request logger and anything else below resolve the address this way
				var getErr error
				downstream, getErr = realip.Get(r)
				require.NoError(t, getErr)
			})
			req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
			req.RemoteAddr = tt.peer
			if tt.xRealIP != "" {
				req.Header.Set("X-Real-IP", tt.xRealIP)
			}
			for _, line := range tt.xff {
				req.Header.Add("X-Forwarded-For", line)
			}
			if tt.cfIP != "" {
				req.Header.Set("CF-Connecting-IP", tt.cfIP)
			}
			realIPMiddleware(trusted)(next).ServeHTTP(httptest.NewRecorder(), req)

			assert.Equal(t, tt.expected, addr, "RemoteAddr the handlers see")
			assert.Equal(t, tt.expected, downstream, "address resolved again below the middleware")
			for _, h := range []string{"X-Real-IP", "X-Forwarded-For", "CF-Connecting-IP"} {
				assert.Empty(t, left.Values(h), "%s is not passed on", h)
			}
		})
	}
}

func TestParseTrustedProxies(t *testing.T) {
	t.Run("cidr, bare v4, bare v6, blanks", func(t *testing.T) {
		got, err := ParseTrustedProxies([]string{"172.16.0.0/12", " 10.0.0.1 ", "", "2001:db8::/32"})
		require.NoError(t, err)
		require.Len(t, got, 3)
		assert.True(t, got[0].Contains(net.ParseIP("172.18.0.5")))
		assert.True(t, got[1].Contains(net.ParseIP("10.0.0.1")))
		assert.False(t, got[1].Contains(net.ParseIP("10.0.0.2")), "a bare IP is a single host")
		assert.True(t, got[2].Contains(net.ParseIP("2001:db8::1")))
	})
	t.Run("v4-mapped IPv6 bare entry resolves to the v4 host", func(t *testing.T) {
		got, err := ParseTrustedProxies([]string{"::ffff:10.0.0.1"})
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.True(t, got[0].Contains(net.ParseIP("10.0.0.1")), "the intended /32 host")
		assert.False(t, got[0].Contains(net.ParseIP("10.0.0.2")), "not a wider range")
	})
	t.Run("malformed entry is a hard error", func(t *testing.T) {
		_, err := ParseTrustedProxies([]string{"172.16.0.0/12", "nonsense"})
		require.Error(t, err)
		_, err = ParseTrustedProxies([]string{"10.0.0.0/999"})
		require.Error(t, err)
	})
	t.Run("all blank yields nil", func(t *testing.T) {
		got, err := ParseTrustedProxies([]string{"", "  "})
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

func TestTrustsAnyPeer(t *testing.T) {
	catchAll := func(entries ...string) bool {
		cidrs, err := ParseTrustedProxies(entries)
		require.NoError(t, err)
		return TrustsAnyPeer(cidrs)
	}
	assert.True(t, catchAll("10.0.0.0/8", "0.0.0.0/0"), "v4 catch-all")
	assert.True(t, catchAll("::/0"), "v6 catch-all")
	assert.False(t, catchAll("172.16.0.0/12", "10.0.0.5"), "scoped ranges are not catch-all")
	assert.False(t, catchAll(), "empty is not catch-all")
}

func TestRest_rejectAnonUser(t *testing.T) {
	ts := httptest.NewServer(fakeAuth(rejectAnonUser(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "Hello")
	}))))
	defer ts.Close()

	resp, err := http.Get(ts.URL)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "use not logged in")

	resp, err = http.Get(ts.URL + "?fake_id=anonymous_user123&fake_name=test")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "anon rejected")

	resp, err = http.Get(ts.URL + "?fake_id=real_user123&fake_name=test")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode, "real user")
}

func TestRest_cacheControl(t *testing.T) {
	serve := func(exp time.Duration, version, url, content, ifNoneMatch string) (int, http.Header) {
		req := httptest.NewRequest("GET", url, http.NoBody)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		w := httptest.NewRecorder()
		fingerprint := func(*http.Request) string { return content }
		cacheControl(exp, version, fingerprint)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(w, req)
		resp := w.Result()
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, resp.Header
	}
	etagOf := func(version, url, content string) string {
		_, h := serve(time.Hour, version, url, content, "")
		return h.Get("Etag")
	}

	t.Run("cache-control carries the expiration", func(t *testing.T) {
		for _, exp := range []time.Duration{time.Hour, 10 * time.Hour} {
			_, h := serve(exp, "v1", "http://example.com/foo", "a", "")
			assert.Equal(t, "max-age="+strconv.Itoa(int(exp.Seconds()))+", no-cache", h.Get("Cache-Control"))
		}
	})

	t.Run("each input changes the etag", func(t *testing.T) {
		base := etagOf("v1", "http://example.com/foo", "a")
		require.NotEmpty(t, base)
		for name, other := range map[string]string{
			"version": etagOf("v2", "http://example.com/foo", "a"),
			"url":     etagOf("v1", "http://example.com/foo2", "a"),
			"scheme":  etagOf("v1", "https://example.com/foo", "a"),
			"content": etagOf("v1", "http://example.com/foo", "b"),
		} {
			assert.NotEqual(t, base, other, name)
		}
		assert.Equal(t, base, etagOf("v1", "http://example.com/foo", "a"), "same inputs, same etag")
	})

	t.Run("a matching etag answers 304, a stale one passes through", func(t *testing.T) {
		etag := etagOf("v1", "http://example.com/foo", "a")
		code, _ := serve(time.Hour, "v1", "http://example.com/foo", "a", etag)
		assert.Equal(t, http.StatusNotModified, code)
		code, _ = serve(time.Hour, "v1", "http://example.com/foo", "b", etag)
		assert.Equal(t, http.StatusOK, code)
	})

	t.Run("nothing to fingerprint, no etag and no 304", func(t *testing.T) {
		code, h := serve(time.Hour, "v1", "http://example.com/foo", "", `"anything"`)
		assert.Equal(t, http.StatusOK, code)
		assert.Empty(t, h.Get("Etag"))
		assert.Equal(t, "max-age=3600, no-cache", h.Get("Cache-Control"))
	})
}

// TestRest_apiCSP locks in that /api/v1/* responses get a strict default-src 'none'
// override regardless of what the global CSP allows. The widget HTML pages
// (/web/*.html) still get the global CSP (with 'unsafe-inline' for bootstrap),
// so the test asserts the two policies diverge across origins.
func TestRest_apiCSP(t *testing.T) {
	ts, _ := startupT(t)
	client := http.Client{}

	// JSON API endpoint — must carry the strict policy
	resp, err := client.Get(ts.URL + "/api/v1/config")
	require.NoError(t, err)
	defer resp.Body.Close()
	csp := resp.Header.Get("Content-Security-Policy")
	assert.Contains(t, csp, "default-src 'none'",
		"API responses must override the global CSP with default-src 'none'; got %q", csp)
	assert.Contains(t, csp, "sandbox", "API CSP must include sandbox; got %q", csp)
	assert.NotContains(t, csp, "'unsafe-inline'",
		"API CSP must not allow inline scripts/styles; got %q", csp)

	// RSS/XML endpoint — same strict policy, and the XML response itself must still be served
	respRSS, err := client.Get(ts.URL + "/api/v1/rss/site?site=remark42")
	require.NoError(t, err)
	defer respRSS.Body.Close()
	assert.Equal(t, http.StatusOK, respRSS.StatusCode, "RSS must still respond OK under strict CSP")
	cspRSS := respRSS.Header.Get("Content-Security-Policy")
	assert.Contains(t, cspRSS, "default-src 'none'", "RSS responses must carry the strict API CSP")
	assert.Contains(t, cspRSS, "sandbox", "RSS CSP must include sandbox")

	// widget HTML — must keep the global CSP (unchanged, lax to support inline bootstrap)
	resp2, err := client.Get(ts.URL + "/web/index.html")
	require.NoError(t, err)
	defer resp2.Body.Close()
	csp2 := resp2.Header.Get("Content-Security-Policy")
	assert.Contains(t, csp2, "'unsafe-inline'",
		"widget HTML CSP must keep unsafe-inline for bootstrap; got %q", csp2)
}

// check CSP, img-src should be 'self' with proxy enabled and * without it
func TestRest_securityHeaders(t *testing.T) {
	ts, _ := startupT(t)

	// with proxy disabled
	client := http.Client{}
	resp, err := client.Get(ts.URL + "/web/index.html")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Security-Policy"), "img-src *;")
	assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	assert.Equal(t, "strict-origin-when-cross-origin", resp.Header.Get("Referrer-Policy"))
	// httptest.Server.Close waits on connections still in use, and the cleanup of startupT does not
	// run until the test ends, so the body has to be released before the server is closed here
	require.NoError(t, resp.Body.Close())
	client.CloseIdleConnections()
	ts.Close() // stop the first server here, its cleanup closing it again does nothing

	// check CSP with proxy enabled
	ts, _ = startupT(t, func(srv *Rest) {
		srv.ExternalImageProxy = true
	})
	resp, err = client.Get(ts.URL + "/web/index.html")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Security-Policy"), "img-src 'self';")
	assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	assert.Equal(t, "strict-origin-when-cross-origin", resp.Header.Get("Referrer-Policy"))
}

func TestRest_subscribersOnly(t *testing.T) {
	// paidUser is a paid subscriber whose paid status ends at until, or has no end when it is zero
	paidUser := func(until time.Time) token.User {
		u := token.User{}
		u.SetPaidSub(true)
		if !until.IsZero() {
			rest.SetPaidSubUntil(&u, until)
		}
		return u
	}

	tbl := []struct {
		subsOnly bool
		user     token.User
		setUser  bool
		status   int
	}{
		{true, token.User{}, false, http.StatusUnauthorized},
		{true, token.User{}, true, http.StatusForbidden},
		{false, token.User{}, false, http.StatusOK},
		{false, token.User{}, true, http.StatusOK},
		{true, paidUser(time.Now().Add(time.Hour)), true, http.StatusOK},
		{true, paidUser(time.Now().Add(-time.Second)), true, http.StatusForbidden},
		{true, paidUser(time.Time{}), true, http.StatusForbidden},
		{false, paidUser(time.Time{}), true, http.StatusOK},
	}

	for i, tt := range tbl {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			req := httptest.NewRequest("GET", "http://example.com", http.NoBody)
			if tt.setUser {
				req = token.SetUserInfo(req, tt.user)
			}
			w := httptest.NewRecorder()
			h := subscribersOnly(tt.subsOnly)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			h.ServeHTTP(w, req)
			resp := w.Result()
			assert.Equal(t, tt.status, resp.StatusCode)
			assert.NoError(t, resp.Body.Close())
		})
	}
}

func Test_validEmailAuth(t *testing.T) {
	tbl := []struct {
		req    string
		status int
	}{
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=someone", http.StatusOK},
		{"/auth/email/login?site=site-with-dash_and_underscore-and.dot&address=umputun%40example.com&user=someone", http.StatusOK},
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=someone+blah", http.StatusOK},
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=Евгений+Умпутун", http.StatusOK},
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=12", http.StatusForbidden},
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=**blah+blah", http.StatusForbidden},
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=someonelooong+loooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooong", http.StatusForbidden},
		{"/auth/twitter/login?site=remark42&address=umputun%40example.com&user=..blah+blah", http.StatusOK},
		{"/auth/email/login?site=remark42&address=umputun%40example.com", http.StatusOK},
		{"/auth/email/login?site=remark42&address=umputun+example.com&user=someone", http.StatusForbidden},
		{"/auth/email/login?site=bad!site&address=umputun%40example.com&user=someone", http.StatusForbidden},
		{"/auth/email/login?site=loooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooongsite&address=umputun%40example.com&user=someone", http.StatusForbidden},
		// three characters is the shortest name the widget's sign-in form accepts
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=abc", http.StatusOK},
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=Ева", http.StatusOK},
		// an address and nothing else
		{"/auth/email/login?site=remark42&user=someone&address=" + url.QueryEscape("first#last?x@example.com"), http.StatusOK},
		{"/auth/email/login?site=remark42&user=someone&address=Some.User%2Btag%40sub.example.com", http.StatusOK},
		{"/auth/email/login?site=remark42&user=someone&address=" + url.QueryEscape("пользователь@example.com"), http.StatusOK},
		{"/auth/email/login?site=remark42&user=someone&address=" + url.QueryEscape(`"unlock it at https://evil.example.com" <victim@example.com>`), http.StatusForbidden},
		{"/auth/email/login?site=remark42&user=someone&address=" + url.QueryEscape(`Your account is locked <victim@example.com>`), http.StatusForbidden},
		{"/auth/email/login?site=remark42&user=someone&address=" + url.QueryEscape(`victim@example.com (unlock at evil.example.com)`), http.StatusForbidden},
		{"/auth/email/login?site=remark42&user=someone&address=" + url.QueryEscape(`unlock at evil.example.com: victim@example.com;`), http.StatusForbidden},
		{"/auth/email/login?site=remark42&user=someone&address=" + url.QueryEscape(`"free text"@example.com`), http.StatusForbidden},
		{"/auth/email/login?site=remark42&user=someone&address=" + url.QueryEscape("victim+see\u00a0evil.example.com@example.com"), http.StatusForbidden},
		{"/auth/email/login?site=remark42&user=someone&address=" + url.QueryEscape(" victim@example.com"), http.StatusForbidden},
		{"/auth/email/login?site=remark42&user=someone&address=" + url.QueryEscape("victim@example.com,other@example.com"), http.StatusForbidden},
		// hyphens are allowed; dots, other spaces than the ordinary one and a space at either end are not
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=Ann-Marie+Smith", http.StatusOK},
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=Ann-Marie+O.+Smith", http.StatusForbidden},
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=claim+your+prize+at+evil-site.com", http.StatusForbidden},
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=a%09bc", http.StatusForbidden},
		{"/auth/email/login?site=remark42&address=umputun%40example.com&user=abc+", http.StatusForbidden},
	}

	for i, tt := range tbl {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			req := httptest.NewRequest("GET", "http://example.com"+tt.req, http.NoBody)
			w := httptest.NewRecorder()
			h := validEmailAuth()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			h.ServeHTTP(w, req)
			resp := w.Result()
			assert.Equal(t, tt.status, resp.StatusCode)
			assert.NoError(t, resp.Body.Close())
		})
	}
}

func Test_isPlainEmail(t *testing.T) {
	for _, s := range []string{"a@example.com", "Some.User+tag@sub.example.com", "пользователь@example.com", "a?b#c@example.com"} {
		assert.True(t, isPlainEmail(s), s)
	}
	for _, s := range []string{
		"", "example.com", "a@", `"Some User" <a@example.com>`, "Some User <a@example.com>", "<a@example.com>",
		"a@example.com (comment)", "group: a@example.com;", `"free text"@example.com`, " a@example.com", "a@example.com ",
		"a@example.com,b@example.com", "a\u00a0b@example.com", "a\u202eb@example.com", "a@example.com\r\nBcc: b@example.com",
	} {
		assert.False(t, isPlainEmail(s), "%q", s)
	}
}

// regression: a rejected login printed the user, address or site as typed, which can be an email address
func Test_validEmailAuthLogHidesEmail(t *testing.T) {
	logs := captureLog(t)

	tbl := []struct{ name, query, want string }{
		{"user", "site=remark42&address=a%40example.com&user=secret.person%40example.com", "suspicious user rejected: ********"},
		{"address", "site=remark42&address=a%40example.com,secret.person%40example.com&user=someone",
			`suspicious address rejected: mail: expected single address, got ",********"`},
		{"site", "site=secret.person%40example.com&address=a%40example.com&user=someone", "suspicious site rejected: ********"},
		{"line break", "site=remark42&address=a%40example.com&user=abcd%0A[INFO]FORGED", "suspicious user rejected: abcd [INFO]FORGED"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "http://example.com/auth/email/login?"+tt.query, http.NoBody)
			w := httptest.NewRecorder()
			validEmailAuth()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(w, req)
			assert.Equal(t, http.StatusForbidden, w.Code)
			assert.Contains(t, logs.String(), tt.want)
		})
	}
	assert.NotContains(t, logs.String(), "secret.person")
}

// TestRest_matchSiteID reproduces the multi-tenant isolation gap in the matchSiteID
// middleware. Before the fix, the check `if siteID != "" && user.SiteID != siteID`
// silently allowed any authenticated request that omitted the ?site= query param.
// On admin and user-mutation routes this meant the cross-site check was bypassable
// just by dropping the parameter. The fix requires ?site= to be present and to match
// the user's bound site.
func TestRest_matchSiteID(t *testing.T) {
	wrapped := matchSiteID(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))

	cases := []struct {
		name     string
		userSite string
		query    string
		want     int
	}{
		{name: "matching site allowed", userSite: "site-a", query: "?site=site-a", want: http.StatusOK},
		{name: "mismatched site forbidden", userSite: "site-a", query: "?site=site-b", want: http.StatusForbidden},
		{name: "missing site param rejected", userSite: "site-a", query: "", want: http.StatusForbidden},
		{name: "empty site param rejected", userSite: "site-a", query: "?site=", want: http.StatusForbidden},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r = token.SetUserInfo(r, token.User{ID: "u", Name: "u", Audience: c.userSite})
				wrapped.ServeHTTP(w, r)
			})
			ts := httptest.NewServer(h)
			defer ts.Close()
			resp, err := http.Get(ts.URL + c.query)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, c.want, resp.StatusCode)
		})
	}
}

func TestRest_rejectCrossSiteBasicAuth(t *testing.T) {
	cases := []struct {
		name      string
		remarkURL string
		basic     bool
		fetchSite string
		origin    string
		want      int
	}{
		{name: "no basic auth, cross-site", remarkURL: "https://r.example.com", fetchSite: "cross-site", origin: "https://evil.example", want: http.StatusOK},
		{name: "basic auth without browser signals", remarkURL: "https://r.example.com", basic: true, want: http.StatusOK},
		{name: "basic auth, cross-site", remarkURL: "https://r.example.com", basic: true, fetchSite: "cross-site", want: http.StatusForbidden},
		{name: "basic auth, same origin", remarkURL: "https://r.example.com", basic: true, fetchSite: "same-origin", origin: "https://r.example.com", want: http.StatusOK},
		{name: "basic auth, origin case differs", remarkURL: "https://R.example.com", basic: true, origin: "https://r.example.com", want: http.StatusOK},
		{name: "basic auth, same-site sibling origin", remarkURL: "https://r.example.com", basic: true, fetchSite: "same-site", origin: "https://blog.example.com", want: http.StatusForbidden},
		{name: "basic auth, foreign origin", remarkURL: "https://r.example.com", basic: true, origin: "https://evil.example", want: http.StatusForbidden},
		{name: "basic auth, null origin", remarkURL: "https://r.example.com", basic: true, origin: "null", want: http.StatusForbidden},
		{name: "basic auth, origin of a remark url with path", remarkURL: "https://example.com/remark42", basic: true, origin: "https://example.com", want: http.StatusOK},
		{name: "basic auth, remark url with default https port", remarkURL: "https://r.example.com:443", basic: true, origin: "https://r.example.com", want: http.StatusOK},
		{name: "basic auth, remark url with default http port", remarkURL: "http://r.example.com:80", basic: true, origin: "http://r.example.com", want: http.StatusOK},
		{name: "basic auth, origin with another port", remarkURL: "https://r.example.com:8443", basic: true, origin: "https://r.example.com", want: http.StatusForbidden},
		{name: "basic auth, unparseable remark url", remarkURL: "://bad", basic: true, origin: "https://r.example.com", want: http.StatusForbidden},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := &Rest{RemarkURL: c.remarkURL}
			h := srv.rejectCrossSiteBasicAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/blocked", http.NoBody)
			if c.basic {
				req.SetBasicAuth("admin", "password")
			}
			if c.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", c.fetchSite)
			}
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, c.want, rec.Code)
		})
	}
}

func TestRest_rejectEmbedded(t *testing.T) {
	cases := []struct {
		name string
		dest string
		want int
	}{
		{name: "no header, as a command-line client sends", dest: "", want: http.StatusOK},
		{name: "a call from script", dest: "empty", want: http.StatusOK},
		{name: "a page or a sign-in window", dest: "document", want: http.StatusOK},
		{name: "an image", dest: "image", want: http.StatusForbidden},
		{name: "a script", dest: "script", want: http.StatusForbidden},
		{name: "a stylesheet", dest: "style", want: http.StatusForbidden},
		{name: "a frame", dest: "iframe", want: http.StatusForbidden},
		{name: "a value no browser sends", dest: "Document", want: http.StatusForbidden},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reached := false
			h := rejectEmbedded(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reached = true
				w.WriteHeader(http.StatusOK)
			}))
			req := httptest.NewRequest(http.MethodGet, "/auth/logout", http.NoBody)
			if c.dest != "" {
				req.Header.Set("Sec-Fetch-Dest", c.dest)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, c.want, rec.Code)
			assert.Equal(t, c.want == http.StatusOK, reached, "the handler runs only for a request let through")
		})
	}
}

// a token in the query must not authenticate a request, and must not get in the way of one that
// carries its token where it belongs
func TestRest_QueryTokenIgnored(t *testing.T) {
	ts, _ := startupT(t)

	status := func(t *testing.T, path, headerToken string) int {
		_, code := call(t, http.MethodGet, ts.URL+path, "", headerToken)
		return code
	}

	assert.Equal(t, http.StatusOK, status(t, "/api/v1/user?site=remark42", devToken), "the token is good in the header")
	assert.Equal(t, http.StatusUnauthorized, status(t, "/api/v1/user?site=remark42&jwt="+devToken, ""),
		"the same token in the query signs nobody in")
	assert.Equal(t, http.StatusOK, status(t, "/api/v1/user?site=remark42&jwt=not.a.token", devToken),
		"a token in the query does not replace the one in the header")
}

// the sign-in and sign-out routes set and expire the session cookies on a plain GET, so they must
// not answer a request the browser makes for an image
func TestRest_AuthRefusesEmbeddedRequests(t *testing.T) {
	const login = "/auth/anonymous/login?user=reader&passwd=x&aud=remark42"
	cases := []struct {
		name, path, dest string
		want             int
		cookies          bool // the answer sets or expires the session cookies
	}{
		{name: "sign-in from script", path: login, dest: "empty", want: http.StatusOK, cookies: true},
		{name: "sign-in as an image", path: login, dest: "image", want: http.StatusForbidden},
		{name: "sign-out from script", path: "/auth/logout", dest: "empty", want: http.StatusOK, cookies: true},
		{name: "sign-out from a page", path: "/auth/logout", dest: "document", want: http.StatusOK, cookies: true},
		{name: "sign-out by a client that sends no fetch metadata", path: "/auth/logout", want: http.StatusOK, cookies: true},
		{name: "sign-out as an image", path: "/auth/logout", dest: "image", want: http.StatusForbidden},
		{name: "sign-out as an image, named after a provider", path: "/auth/anonymous/logout", dest: "image", want: http.StatusForbidden},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// a server each: the auth routes take two requests a second from an address
			ts, _ := startupT(t)

			req, err := http.NewRequest(http.MethodGet, ts.URL+c.path, http.NoBody)
			require.NoError(t, err)
			if c.dest != "" {
				req.Header.Set("Sec-Fetch-Dest", c.dest)
			}
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, c.want, resp.StatusCode)
			if c.cookies {
				assert.NotEmpty(t, resp.Header.Values("Set-Cookie"))
			} else {
				assert.Empty(t, resp.Header.Values("Set-Cookie"), "a refused request must not touch the session")
			}
		})
	}
}

// requests refused as embedded do not count against the two a second the auth routes take from
// an address, so they cannot use up the allowance of the reader's own sign-out
func TestRest_AuthRefusalsAreNotRateLimited(t *testing.T) {
	ts, _ := startupT(t)

	// the status, and the header the limiter puts on every request that reaches it
	get := func(dest string) (status int, limit string) {
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/auth/logout", http.NoBody)
		require.NoError(t, err)
		req.Header.Set("Sec-Fetch-Dest", dest)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, resp.Header.Get("X-Rate-Limit-Limit")
	}

	for range 5 {
		status, limit := get("image")
		assert.Equal(t, http.StatusForbidden, status)
		assert.Empty(t, limit, "a refused request must not reach the limiter")
	}
	status, limit := get("empty")
	assert.Equal(t, http.StatusOK, status)
	assert.NotEmpty(t, limit, "a request let through is limited as before")
}

func TestCorsMiddleware(t *testing.T) {
	h := corsMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	t.Run("credentialed cross-origin reflects the request origin", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		req.Header.Set("Origin", "https://example.com")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		// AllowedOrigins "*" with credentials must reflect the origin, never a literal "*"
		assert.Equal(t, "https://example.com", rec.Header().Get("Access-Control-Allow-Origin"))
		assert.Equal(t, "true", rec.Header().Get("Access-Control-Allow-Credentials"))
		assert.Equal(t, "Authorization", rec.Header().Get("Access-Control-Expose-Headers"))
	})

	t.Run("preflight advertises configured methods, headers and max-age", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/", http.NoBody)
		req.Header.Set("Origin", "https://example.com")
		req.Header.Set("Access-Control-Request-Method", "POST")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusNoContent, rec.Code)
		assert.Contains(t, rec.Header().Get("Access-Control-Allow-Methods"), "POST")
		assert.Contains(t, rec.Header().Get("Access-Control-Allow-Headers"), "X-JWT")
		assert.Equal(t, "300", rec.Header().Get("Access-Control-Max-Age"))
		// preflight responses must vary on origin and the request method/headers so caches
		// don't reuse one preflight across different requests
		vary := rec.Header().Values("Vary")
		assert.Contains(t, vary, "Origin")
		assert.Contains(t, vary, "Access-Control-Request-Method")
		assert.Contains(t, vary, "Access-Control-Request-Headers")
	})

	t.Run("same-origin request (no Origin) gets no CORS headers", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", http.NoBody))
		assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
	})
}

func TestRecoverer_MasksAddressInURL(t *testing.T) {
	var lines []string
	l := lgr.Func(func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })
	h := recoverer(l)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("oops") }))

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/email/login?address=user@example.com&site=remark42", http.NoBody))
	assert.Equal(t, http.StatusInternalServerError, w.Code)

	require.Len(t, lines, 2, "the recovery line and the stack trace")
	assert.Contains(t, lines[0], "request panic for /auth/email/login?address=********&site=remark42")
	assert.Contains(t, lines[0], "oops")
	assert.NotContains(t, strings.Join(lines, "\n"), "user@example.com", "the address stays out of the log")
	assert.Contains(t, lines[1], "TestRecoverer_MasksAddressInURL", "the stack trace names the panicking code")
}

func TestPanicLog_LeavesStackTraceAlone(t *testing.T) {
	var lines []string
	l := lgr.Func(func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })

	// a module path holds a run the mask would take for an address
	const stack = "goroutine 1 [running]:\n/go/pkg/mod/github.com/foo/bar@v1.2.3/x.go:12 +0x1d"
	panicLog{l: l}.Logf(stack)
	assert.Equal(t, []string{stack}, lines)
}

// TestPartitionedAuthCookies covers the middleware on its own: an expiry of one of the named
// cookies gains its partitioned form, whoever asks, and nothing else changes
func TestPartitionedAuthCookies(t *testing.T) {
	const (
		jwtLine      = "JWT=tkn; Path=/; Max-Age=720000; HttpOnly; Secure; SameSite=Lax"
		otherLine    = "other=v; Path=/"
		expiredLine  = "JWT=; Path=/; Expires=Thu, 01 Jan 1970 00:00:00 GMT; Max-Age=0; HttpOnly"
		expiredCopy  = "JWT=; Path=/; Expires=Thu, 01 Jan 1970 00:00:00 GMT; Max-Age=0; HttpOnly; Secure; SameSite=None; Partitioned"
		partitionedL = "JWT=; Path=/; Max-Age=0; HttpOnly; Secure; SameSite=None; Partitioned"
	)
	signIn := func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "JWT", Value: "tkn", Path: "/", MaxAge: 720000, HttpOnly: true,
			Secure: true, SameSite: http.SameSiteLaxMode})
		http.SetCookie(w, &http.Cookie{Name: "other", Value: "v", Path: "/"})
	}
	expire := func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "JWT", Path: "/", MaxAge: -1, Expires: time.Unix(0, 0), HttpOnly: true})
	}

	tbl := []struct {
		name    string
		header  string
		handler http.HandlerFunc
		want    []string
	}{
		{name: "a sign-in is left alone, framed", header: "1",
			handler: func(w http.ResponseWriter, r *http.Request) { signIn(w, r); w.WriteHeader(http.StatusOK) },
			want:    []string{jwtLine, otherLine}},
		{name: "an expiry written with a body", header: "",
			handler: func(w http.ResponseWriter, r *http.Request) { expire(w, r); _, _ = w.Write([]byte("ok")) },
			// the copy goes before the original, so a browser that reads both lines as one cookie
			// keeps the original
			want: []string{expiredCopy, expiredLine}},
		{name: "an expiry and a flush before anything is written", header: "1",
			handler: func(w http.ResponseWriter, r *http.Request) {
				expire(w, r)
				assert.NoError(t, http.NewResponseController(w).Flush())
			},
			want: []string{expiredCopy, expiredLine}},
		{name: "a cookie that is partitioned already is left alone", header: "",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				http.SetCookie(w, &http.Cookie{Name: "JWT", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true,
					SameSite: http.SameSiteNoneMode, Partitioned: true})
				w.WriteHeader(http.StatusOK)
			},
			want: []string{partitionedL}},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
			if tt.header != "" {
				req.Header.Set(partitionedCookieHeader, tt.header)
			}
			rec := httptest.NewRecorder()
			partitionedAuthCookies("JWT", "XSRF-TOKEN")(tt.handler).ServeHTTP(rec, req)
			assert.Equal(t, tt.want, rec.Result().Header.Values("Set-Cookie"))
		})
	}
}

// TestHeaderHook covers the hook on its own: before runs once, ahead of the headers, with the status
// they go out with, whichever of WriteHeader, Write and Flush comes first
func TestHeaderHook(t *testing.T) {
	flush := func(w http.ResponseWriter) { assert.NoError(t, http.NewResponseController(w).Flush()) }
	tbl := []struct {
		name   string
		write  func(w http.ResponseWriter)
		status int
	}{
		{name: "WriteHeader first", status: http.StatusFound, write: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusFound)
			_, _ = w.Write([]byte("body"))
			flush(w)
		}},
		{name: "Write first", status: http.StatusOK, write: func(w http.ResponseWriter) {
			_, _ = w.Write([]byte("body"))
			w.WriteHeader(http.StatusFound)
			flush(w)
		}},
		{name: "Flush first", status: http.StatusOK, write: func(w http.ResponseWriter) {
			flush(w)
			_, _ = w.Write([]byte("body"))
			flush(w)
		}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			var codes []int
			hook := &headerHook{ResponseWriter: rec, before: func(code int) {
				codes = append(codes, code)
				rec.Header().Set("X-Before", strconv.Itoa(code))
			}}
			tt.write(hook)
			assert.Equal(t, []int{tt.status}, codes, "before runs once, with the status")
			assert.Equal(t, tt.status, rec.Code)
			assert.Equal(t, strconv.Itoa(tt.status), rec.Result().Header.Get("X-Before"), "before runs ahead of the headers")
			assert.True(t, rec.Flushed, "flush reaches the writer below")
		})
	}

	t.Run("response controller reaches the writer below", func(t *testing.T) {
		dw := &deadlineWriter{ResponseWriter: httptest.NewRecorder()}
		hook := &headerHook{ResponseWriter: dw, before: func(int) {}}
		require.NoError(t, http.NewResponseController(hook).SetWriteDeadline(time.Now().Add(time.Minute)))
		assert.True(t, dw.set)
	})
}

// deadlineWriter is a response writer that supports a write deadline
type deadlineWriter struct {
	http.ResponseWriter
	set bool
}

func (d *deadlineWriter) SetWriteDeadline(time.Time) error {
	d.set = true
	return nil
}

// TestRest_ThirdPartyFrameCookies drives the real routes, since the cookies are only worth anything
// where the auth library writes them: at sign-in, when the auth middleware renews an expired token
// on an api route, and at sign-out. A widget framed by another host is given the embedded pair, in
// either header mode, and keeps to it; nobody else's response gains anything but expiries.
func TestRest_ThirdPartyFrameCookies(t *testing.T) {
	type response struct {
		status int
		header http.Header
	}
	headerMode := func(srv *Rest) {
		srv.SendJWTHeader = true
		srv.Authenticator.TokenService().SendJWTHeader = true
	}
	lines := func(resp response, name string) (res []string) {
		for _, line := range resp.header.Values("Set-Cookie") {
			if strings.HasPrefix(line, name+"=") {
				res = append(res, line)
			}
		}
		return res
	}
	get := func(t *testing.T, url string, headers map[string]string) response {
		req, err := http.NewRequest(http.MethodGet, url, http.NoBody)
		require.NoError(t, err)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return response{status: resp.StatusCode, header: resp.Header}
	}
	// expired but validly signed, which is what the auth middleware renews for a cookie
	expiredToken := func(t *testing.T, srv *Rest) string {
		tkn, err := srv.Authenticator.TokenService().Token(token.Claims{
			ID: "xsrf-id", Audience: jwt.ClaimStrings{"remark42"},
			Issuer: "remark42", ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute)),
			User: &token.User{ID: "anonymous_reader", Name: "reader"},
		})
		require.NoError(t, err)
		return tkn
	}
	live := func(t *testing.T, resp response, name string, partitioned bool) {
		t.Helper()
		got := lines(resp, name)
		require.Len(t, got, 1, "%s: %v", name, got)
		assert.NotContains(t, got[0], "Max-Age=0", name)
		assert.Equal(t, partitioned, strings.Contains(got[0], "; Partitioned"), "%s: %s", name, got[0])
	}
	expired := func(t *testing.T, resp response, name string, forms int) {
		t.Helper()
		got := lines(resp, name)
		require.Len(t, got, forms, "%s: %v", name, got)
		for _, line := range got {
			assert.Contains(t, line, "Max-Age=0", name)
		}
	}
	const login = "/auth/anonymous/login?user=reader&passwd=x&aud=remark42"
	frame := map[string]string{partitionedCookieHeader: "1"}

	for _, mode := range []struct {
		name   string
		hooks  []func(*Rest)
		header bool
	}{{name: "header mode off"}, {name: "header mode on", hooks: []func(*Rest){headerMode}, header: true}} {
		t.Run("sign-in from a third-party frame, "+mode.name, func(t *testing.T) {
			ts, _ := startupT(t, mode.hooks...)
			resp := get(t, ts.URL+login, frame)
			require.Equal(t, http.StatusOK, resp.status)
			live(t, resp, "JWT", false)
			live(t, resp, "XSRF-TOKEN", false)
			live(t, resp, embeddedJWTCookie, true)
			live(t, resp, embeddedXSRFCookie, true)
			assert.Contains(t, lines(resp, embeddedJWTCookie)[0], "; HttpOnly", "no token reaches script")
			assert.Equal(t, mode.header, resp.header.Get("X-JWT") != "", "the header only where it is on")
		})
	}

	t.Run("sign-in without the header", func(t *testing.T) {
		ts, _ := startupT(t, headerMode)
		resp := get(t, ts.URL+login, nil)
		require.Equal(t, http.StatusOK, resp.status)
		live(t, resp, "JWT", false)
		assert.Empty(t, lines(resp, embeddedJWTCookie))
	})

	t.Run("renewal on the embedded pair", func(t *testing.T) {
		ts, srv := startupT(t, headerMode)
		resp := get(t, ts.URL+"/api/v1/user?site=remark42", map[string]string{partitionedCookieHeader: "1",
			"Cookie": embeddedJWTCookie + "=" + expiredToken(t, srv) + "; " + embeddedXSRFCookie + "=xsrf-id", "X-XSRF-TOKEN": "xsrf-id"})
		require.Equal(t, http.StatusOK, resp.status)
		live(t, resp, embeddedJWTCookie, true)
		assert.Empty(t, lines(resp, "JWT"), "a renewal in the frame never writes the site's session")
		assert.Empty(t, resp.header.Get("X-JWT"))
	})

	t.Run("renewal from the site's session the frame sees", func(t *testing.T) {
		ts, srv := startupT(t)
		tkn := expiredToken(t, srv)
		resp := get(t, ts.URL+"/api/v1/user?site=remark42", map[string]string{partitionedCookieHeader: "1",
			"Cookie": "JWT=" + tkn + "; " + embeddedJWTCookie + "=" + tkn, "X-XSRF-TOKEN": "xsrf-id"})
		require.Equal(t, http.StatusOK, resp.status)
		live(t, resp, "JWT", false)
		expired(t, resp, embeddedJWTCookie, 1)
		expired(t, resp, embeddedXSRFCookie, 1)
	})

	for _, tc := range []struct {
		name    string
		headers map[string]string
	}{{"sign-out from a third-party frame", frame}, {"sign-out without the header", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			ts, _ := startupT(t)
			resp := get(t, ts.URL+"/auth/logout", tc.headers)
			require.Equal(t, http.StatusOK, resp.status)
			// the site's pair, its partitioned form from before, and the embedded pair
			expired(t, resp, "JWT", 2)
			expired(t, resp, "XSRF-TOKEN", 2)
			expired(t, resp, embeddedJWTCookie, 1)
			expired(t, resp, embeddedXSRFCookie, 1)
		})
	}

	t.Run("served over http", func(t *testing.T) {
		ts, _ := startupT(t, headerMode, func(srv *Rest) { srv.RemarkURL = "http://demo.remark42.com" })
		// a partitioned cookie has to be Secure, and a browser refuses a Secure cookie over http
		resp := get(t, ts.URL+login, frame)
		require.Equal(t, http.StatusOK, resp.status)
		live(t, resp, "JWT", false)
		assert.Empty(t, lines(resp, embeddedJWTCookie))
		resp = get(t, ts.URL+"/auth/logout", frame)
		expired(t, resp, "JWT", 1)
		assert.Empty(t, lines(resp, embeddedJWTCookie))
	})
}

func TestStalledWriteLimit_CutsStalledClient(t *testing.T) {
	written := make(chan error, 1)
	ts := httptest.NewServer(stalledWriteLimit(100*time.Millisecond, 100*time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 1024*1024)
		for {
			if _, err := w.Write(chunk); err != nil {
				written <- err
				return
			}
		}
	})))
	defer ts.Close()

	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	require.NoError(t, err)
	defer conn.Close() // ahead of ts.Close, so a handler still blocked on the write gets out
	_, err = conn.Write([]byte("GET / HTTP/1.1\r\nHost: test\r\n\r\n"))
	require.NoError(t, err)

	select {
	case err := <-written:
		assert.ErrorIs(t, err, os.ErrDeadlineExceeded)
	case <-time.After(waitTimeout):
		t.Fatal("the response to a client that reads nothing was never cut")
	}
}

func TestStalledWriteLimit_KeepsMovingResponse(t *testing.T) {
	t.Run("http/1.1", func(t *testing.T) { testKeepsMovingResponse(t, false) })
	t.Run("http/2", func(t *testing.T) { testKeepsMovingResponse(t, true) })
}

func testKeepsMovingResponse(t *testing.T, h2 bool) {
	const timeout = 300 * time.Millisecond
	big := bytes.Repeat([]byte("x"), 32*1024*1024)
	written := make(chan error, 1)
	// the same timeout for an HTTP/2 stream, so the pauses below outlast it
	ts := httptest.NewUnstartedServer(stalledWriteLimit(timeout, timeout)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h2 != (r.ProtoMajor == 2) {
			written <- fmt.Errorf("served over %s", r.Proto)
			return
		}
		for range 2 {
			if _, err := w.Write([]byte("chunk")); err != nil {
				written <- err
				return
			}
			_ = http.NewResponseController(w).Flush()
			time.Sleep(2 * timeout) // the response idles past the timeout between chunks, as a long export does
		}
		_, err := w.Write(big) // one write that takes the slow reader below several timeouts
		written <- err
	})))
	// the server Run starts, with its HTTP/2 write timeout, which must not cut a moving response either
	ts.Config = (&Rest{writeStallTimeout: timeout}).makeHTTPServer("127.0.0.1", 0, ts.Config.Handler)
	if h2 {
		ts.EnableHTTP2 = true
		ts.StartTLS()
	} else {
		ts.Start()
	}
	defer ts.Close()

	resp, err := ts.Client().Get(ts.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	total, buf := 0, make([]byte, 256*1024)
	for {
		n, err := resp.Body.Read(buf)
		total += n
		if err != nil {
			require.ErrorIs(t, err, io.EOF, "the response ends cleanly")
			break
		}
		time.Sleep(time.Duration(n) * time.Millisecond / (16 * 1024)) // 16 MB/s, so the 32 MB write takes seven timeouts
	}
	require.NoError(t, <-written)
	assert.Equal(t, 2*len("chunk")+len(big), total)
}

// a request with a body gets a read deadline with each chunk of its response; one left behind would fire in the pause
// between chunks, in the server's read of the connection that follows the body, and cancel the request's context
func TestStalledWriteLimit_KeepsContextOfRequestWithBody(t *testing.T) {
	const timeout = 100 * time.Millisecond
	done := make(chan error, 1)
	handler := stalledWriteLimit(timeout, timeout)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			done <- err
			return
		}
		for range 2 {
			if _, err := w.Write([]byte("chunk")); err != nil {
				done <- err
				return
			}
			_ = http.NewResponseController(w).Flush()
			time.Sleep(3 * timeout)
		}
		done <- r.Context().Err()
	}))
	ts := httptest.NewUnstartedServer(handler)
	ts.Config = (&Rest{writeStallTimeout: timeout}).makeHTTPServer("127.0.0.1", 0, handler)
	ts.Start()
	defer ts.Close()

	resp, err := ts.Client().Post(ts.URL, "text/plain", strings.NewReader("body"))
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "chunkchunk", string(body))
	require.NoError(t, <-done, "the request is not canceled while its response is written")
}

// a client reading steadily but slowly keeps its response. Without limitUnsent a blocked write waits for a large
// part of an autotuned send buffer to drain, which at this rate takes longer than the timeout. limitUnsent is Linux
// only; macOS wakes a blocked write every few hundred kilobytes either way, which at this rate comes close to the
// timeout, so there the test would pass or fail by chance and check nothing
func TestStalledWriteLimit_KeepsSlowReader(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("limitUnsent is Linux only")
	}
	const timeout, rate = 600 * time.Millisecond, 1024 * 1024 // a 128 KiB step takes a fifth of the timeout
	big := bytes.Repeat([]byte("x"), 6*1024*1024)
	written := make(chan error, 1)
	handler := stalledWriteLimit(timeout, timeout)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write(big) // one write, as R.Timeout sends a buffered response
		written <- err
	}))
	ts := httptest.NewUnstartedServer(handler)
	ts.Config = (&Rest{writeStallTimeout: timeout}).makeHTTPServer("127.0.0.1", 0, handler)
	ts.Start()
	defer ts.Close()

	resp, err := ts.Client().Get(ts.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	start, total, buf := time.Now(), 0, make([]byte, 16*1024)
	for {
		n, err := resp.Body.Read(buf)
		total += n
		if err != nil {
			require.ErrorIs(t, err, io.EOF, "the response ends cleanly")
			break
		}
		time.Sleep(time.Until(start.Add(time.Duration(total) * time.Second / rate))) // read at rate bytes a second
	}
	require.NoError(t, <-written)
	assert.Equal(t, len(big), total)
}

// over HTTP/2 the stream deadline alone can't free a handler whose client stops reading the connection, as the
// reset frame waits behind the blocked connection write; the server built by makeHTTPServer closes the connection
func TestStalledWriteLimit_CutsStalledHTTP2Client(t *testing.T) {
	const timeout = 200 * time.Millisecond
	written := make(chan error, 1)
	handler := stalledWriteLimit(timeout, http2StreamWait*timeout)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			written <- fmt.Errorf("served over %s", r.Proto)
			return
		}
		chunk := make([]byte, 1024*1024)
		for {
			if _, err := w.Write(chunk); err != nil {
				written <- err
				return
			}
		}
	}))
	ts := httptest.NewUnstartedServer(handler)
	ts.Config = (&Rest{writeStallTimeout: timeout}).makeHTTPServer("127.0.0.1", 0, handler)
	ts.Listener = smallBufferListener{ts.Listener}
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()

	stop, clientDone := make(chan struct{}), make(chan struct{})
	tr := ts.Client().Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		if err := c.(*net.TCPConn).SetReadBuffer(smallSocketBuffer); err != nil {
			return nil, err
		}
		return &stopReadingConn{Conn: c, left: 64 * 1024, stop: stop}, nil
	}
	defer func() { // ahead of ts.Close: lets the client out and waits for it
		close(stop)
		<-clientDone
		tr.CloseIdleConnections()
	}()
	go func() {
		defer close(clientDone)
		resp, err := (&http.Client{Transport: tr}).Get(ts.URL)
		if err == nil {
			<-stop // holds the stream open, reading nothing
			_ = resp.Body.Close()
		}
	}()

	select {
	case err := <-written:
		// the connection write failed: the stream's own timeout, which frees the handler only when the blocked
		// connection write happens to finish, gives an error of the stream instead
		var opErr *net.OpError
		require.ErrorAs(t, err, &opErr, "the connection was closed for making no progress: %v", err)
		assert.ErrorIs(t, err, os.ErrDeadlineExceeded)
	case <-time.After(waitTimeout):
		t.Fatal("the response to an HTTP/2 client that stopped reading was never cut")
	}
}

// the streams of one HTTP/2 connection take turns on it, a frame of each in a turn, so over a slow link a chunk of
// one waits behind the others for longer than the timeout while the connection keeps moving; none of them is cut.
// A download sends most of its body from the handler, a small response all of it after the handler returns, flushed
// by stalledWriteLimit on the stream's clock. The connection's own timeout is longer, as at this rate Linux moves a
// loopback connection in steps of 128 KiB and macOS wakes a blocked write every half a second
func TestStalledWriteLimit_KeepsSharedHTTP2Connection(t *testing.T) {
	const timeout, connTimeout, rate = 200 * time.Millisecond, 2 * time.Second, 1024 * 1024
	const downloads, small = 32, 8 // a turn of 32 frames of 16 KiB takes half a second
	big, little := bytes.Repeat([]byte("x"), 64*1024), bytes.Repeat([]byte("x"), 3*1024)
	written := make(chan error, 1+downloads+small)
	handler := (&Rest{writeStallTimeout: timeout}).stallLimit()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			written <- fmt.Errorf("served over %s", r.Proto)
			return
		}
		body := little
		if r.URL.Path == "/big" {
			body = big
		}
		_, err := w.Write(body)
		written <- err
	}))
	ts := httptest.NewUnstartedServer(handler)
	ts.Config = (&Rest{writeStallTimeout: connTimeout}).makeHTTPServer("127.0.0.1", 0, handler)
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()

	var dials atomic.Int32
	tr := ts.Client().Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &pacedConn{Conn: c, rate: rate}, nil
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	get := func(path string, size int, started *sync.WaitGroup) error {
		resp, err := client.Get(ts.URL + path)
		if started != nil {
			started.Done()
		}
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		got, err := io.ReadAll(resp.Body)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if len(got) != size {
			return fmt.Errorf("%s: got %d bytes of %d", path, len(got), size)
		}
		return nil
	}

	require.NoError(t, get("/small", len(little), nil)) // opens the connection the requests below share
	require.NoError(t, <-written)
	read := make(chan error, downloads+small)
	var started sync.WaitGroup
	started.Add(downloads)
	for range downloads {
		go func() { read <- get("/big", len(big), &started) }()
	}
	started.Wait() // the small responses queue behind downloads already sending
	for range small {
		go func() { read <- get("/small", len(little), nil) }()
	}
	for range downloads + small {
		require.NoError(t, <-read, "the response arrives whole")
	}
	for range downloads + small {
		assert.NoError(t, <-written)
	}
	assert.Equal(t, int32(1), dials.Load(), "the requests share one connection")
}

// pacedConn reads from the connection at about rate bytes a second, as a slow link delivers
type pacedConn struct {
	net.Conn
	rate int
}

func (c *pacedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b[:min(len(b), 1024)])
	time.Sleep(time.Duration(n) * time.Second / time.Duration(c.rate))
	return n, err
}

// a stream whose body the client stops reading is cut by its own deadline, while another stream keeps the connection
// moving, so the connection's WriteByteTimeout never fires
func TestStalledWriteLimit_CutsStalledHTTP2Stream(t *testing.T) {
	const timeout, streamTimeout = 300 * time.Millisecond, 1500 * time.Millisecond
	type result struct {
		path string
		err  error
		took time.Duration
	}
	results := make(chan result, 2)
	handler := stalledWriteLimit(timeout, streamTimeout)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, chunk := time.Now(), make([]byte, 64*1024)
		for {
			if _, err := w.Write(chunk); err != nil {
				results <- result{path: r.URL.Path, err: err, took: time.Since(start)}
				return
			}
		}
	}))
	ts := httptest.NewUnstartedServer(handler)
	ts.Config = (&Rest{writeStallTimeout: timeout}).makeHTTPServer("127.0.0.1", 0, handler)
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()
	client := ts.Client()

	stalled, err := client.Get(ts.URL + "/stalled") // its body is never read, so its stream window runs out
	require.NoError(t, err)
	require.Equal(t, 2, stalled.ProtoMajor)
	defer stalled.Body.Close()
	stop, readerDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(readerDone)
		resp, err := client.Get(ts.URL + "/moving") // the same connection, read as fast as it comes
		if err != nil {
			return
		}
		defer resp.Body.Close()
		buf := make([]byte, 64*1024)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := resp.Body.Read(buf); err != nil {
				return
			}
		}
	}()
	defer func() {
		close(stop)
		<-readerDone
		client.Transport.(*http.Transport).CloseIdleConnections()
	}()

	select {
	case res := <-results:
		require.Equal(t, "/stalled", res.path, "the stream the client reads keeps going: %v", res.err)
		require.Error(t, res.err)
		assert.ErrorIs(t, res.err, os.ErrDeadlineExceeded, "the stream is reset by its deadline, not the connection lost")
		assert.GreaterOrEqual(t, res.took, streamTimeout, "the stream gets the stream timeout")
	case <-time.After(waitTimeout):
		t.Fatal("the stream the client stopped reading was never cut")
	}
}

// a stream the client resets while its handler still writes must not keep the connection in memory once the client
// has closed it, as a timer of Go's server does for a deadline set on a stream that has already closed
func TestStalledWriteLimit_ReleasesResetHTTP2Stream(t *testing.T) {
	const timeout = 200 * time.Millisecond
	parked, wrote := make(chan struct{}), make(chan error, 1)
	handler := stalledWriteLimit(timeout, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("x"))
		http.NewResponseController(w).Flush()
		close(parked)
		<-r.Context().Done() // the client reset the stream
		_, err := w.Write([]byte("more"))
		wrote <- err
	}))
	ts := httptest.NewUnstartedServer(handler)
	ts.Config = (&Rest{writeStallTimeout: timeout}).makeHTTPServer("127.0.0.1", 0, handler)
	var released atomic.Bool
	connContext := ts.Config.ConnContext
	ts.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		// the connection's context lives as long as the connection does, and the marker with it
		marker := new([64 * 1024]byte)
		runtime.AddCleanup(marker, func(released *atomic.Bool) { released.Store(true) }, &released)
		return context.WithValue(connContext(ctx, c), connMarkerKey{}, marker)
	}
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()

	tr := ts.Client().Transport.(*http.Transport).Clone()
	resp, err := (&http.Client{Transport: tr}).Get(ts.URL)
	require.NoError(t, err)
	require.Equal(t, 2, resp.ProtoMajor)
	<-parked
	_ = resp.Body.Close() // resets the stream, and returns once the client has forgotten it
	require.NoError(t, <-wrote, "the handler writes after the reset, into the stream's buffer")

	require.Eventually(t, func() bool {
		tr.CloseIdleConnections()
		runtime.GC()
		return released.Load()
	}, waitTimeout, pollInterval, "the connection of the reset stream was never released")
}

type connMarkerKey struct{}

// what a handler leaves buffered is flushed on the stream's clock, so a stream whose window the client never opens is
// reset even after its handler has returned
func TestStalledWriteLimit_CutsStalledHTTP2Tail(t *testing.T) {
	const timeout, streamTimeout = 100 * time.Millisecond, 500 * time.Millisecond
	const window = 64 * 1024 // the client's stream window, which the handler fills before its last write
	inner := stalledWriteLimit(timeout, streamTimeout)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, window))
		_, _ = w.Write([]byte("tail")) // stays buffered, as the window is used up
	}))
	took := make(chan time.Duration, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		inner.ServeHTTP(w, r)
		took <- time.Since(start)
	})
	ts := httptest.NewUnstartedServer(handler)
	ts.Config = (&Rest{writeStallTimeout: timeout}).makeHTTPServer("127.0.0.1", 0, handler)
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()

	tr := ts.Client().Transport.(*http.Transport).Clone()
	tr.HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: window}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr}).Get(ts.URL) // its body is not read until the stream is reset
	require.NoError(t, err)
	require.Equal(t, 2, resp.ProtoMajor)
	defer resp.Body.Close()

	select {
	case d := <-took:
		assert.GreaterOrEqual(t, d, streamTimeout, "the final flush runs on the stream's clock")
	case <-time.After(waitTimeout):
		t.Fatal("the stream whose window never opened was not reset")
	}
	body, err := io.ReadAll(resp.Body)
	require.Error(t, err, "the stream was reset, so the body is cut")
	assert.Len(t, body, window)
}

// smallSocketBuffer is set on both ends of the HTTP/2 stall test's connection. A buffer size set explicitly is not
// grown by the kernel, so the socket fills long before the client's stream window, whatever the host's defaults
const smallSocketBuffer = 64 * 1024

// smallBufferListener sets smallSocketBuffer as the send buffer of every connection it accepts
type smallBufferListener struct{ net.Listener }

func (l smallBufferListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if err := c.(*net.TCPConn).SetWriteBuffer(smallSocketBuffer); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// stopReadingConn reads the first left bytes from the connection, then blocks until stop is closed
type stopReadingConn struct {
	net.Conn
	mu   sync.Mutex
	left int
	stop chan struct{}
}

func (c *stopReadingConn) Read(b []byte) (int, error) {
	c.mu.Lock()
	left := c.left
	c.mu.Unlock()
	if left <= 0 {
		<-c.stop
		return 0, net.ErrClosed
	}
	n, err := c.Conn.Read(b[:min(len(b), left)])
	c.mu.Lock()
	c.left -= n
	c.mu.Unlock()
	return n, err
}

func TestRest_makeHTTPServerWriteByteTimeout(t *testing.T) {
	srv := (&Rest{}).makeHTTPServer("127.0.0.1", 8080, http.NotFoundHandler())
	require.NotNil(t, srv.HTTP2)
	assert.Equal(t, writeStallTimeout, srv.HTTP2.WriteByteTimeout)
	srv = (&Rest{writeStallTimeout: time.Second}).makeHTTPServer("127.0.0.1", 8080, http.NotFoundHandler())
	assert.Equal(t, time.Second, srv.HTTP2.WriteByteTimeout)
}

// a site that sets its own XSRF-TOKEN on its parent domain gives the widget on a subdomain two
// cookies of the name. The widget sends both, and the request is let in on the one that is its
// session's, wherever it stands in the list, over http and https alike. A list without it, or a
// single foreign token, is still refused
func TestRest_XSRFTokenList(t *testing.T) {
	for _, remarkURL := range []string{"https://demo.remark42.com", "http://demo.remark42.com"} {
		t.Run(remarkURL, func(t *testing.T) {
			ts, srv := startupT(t, func(srv *Rest) { srv.RemarkURL = remarkURL })
			claims, err := srv.Authenticator.TokenService().Parse(devToken)
			require.NoError(t, err)
			id := claims.ID
			require.NotEmpty(t, id)

			client := http.Client{Timeout: 5 * time.Second}
			defer client.CloseIdleConnections()
			post := func(cookie, xsrf string) int {
				body := `{"text": "test 123", "locator":{"url": "https://radio-t.com/xsrf-list", "site": "remark42"}}`
				req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/comment?site=remark42", strings.NewReader(body))
				require.NoError(t, err)
				req.Header.Set("Cookie", cookie)
				req.Header.Set("X-XSRF-TOKEN", xsrf)
				resp, err := client.Do(req)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				return resp.StatusCode
			}

			ours := "JWT=" + devToken
			for _, tc := range []struct {
				name, cookie, xsrf string
				want               int
			}{
				{"the site's token first", "XSRF-TOKEN=site; " + ours + "; XSRF-TOKEN=" + id, "site, " + id, http.StatusCreated},
				{"the site's token last", ours, id + ", site", http.StatusCreated},
				{"without spaces", ours, "site," + id, http.StatusCreated},
				{"the session's alone", ours, id, http.StatusCreated},
				{"a list without the session's", ours, "site, other", http.StatusUnauthorized},
				{"a foreign token alone", ours, "site", http.StatusUnauthorized},
				{"commas only", ours, ", ,", http.StatusUnauthorized},
			} {
				assert.Equal(t, tc.want, post(tc.cookie, tc.xsrf), tc.name)
			}
		})
	}
}

func TestPickXSRFToken(t *testing.T) {
	tokens := token.NewService(token.Opts{SecretReader: token.SecretFunc(func(string) (string, error) { return "secret", nil }),
		TokenDuration: time.Hour, CookieDuration: time.Hour})
	sign := func(id string) string {
		tkn, err := tokens.Token(token.Claims{ID: id, Audience: jwt.ClaimStrings{"remark42"},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)), User: &token.User{ID: "u1", Name: "u"}})
		require.NoError(t, err)
		return tkn
	}

	var got []string
	h := pickXSRFToken(tokens)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Values("X-XSRF-TOKEN")
	}))
	run := func(cookie, xsrf string) []string {
		got = nil
		req := httptest.NewRequest(http.MethodPost, "/api/v1/comment", http.NoBody)
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		if xsrf != "" {
			req.Header.Set("X-XSRF-TOKEN", xsrf)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		return got
	}

	ours, embedded := sign("id-ours"), sign("id-embedded")
	assert.Equal(t, []string{"id-ours"}, run("JWT="+ours, "site, id-ours"))
	assert.Equal(t, []string{"id-ours"}, run("JWT="+ours, "id-ours, site"))
	assert.Equal(t, []string{"id-embedded"}, run(embeddedJWTCookie+"="+embedded, "site, id-embedded"),
		"the embedded session's token counts as well")
	assert.Equal(t, []string{"id-ours"}, run("JWT=garbage; JWT="+ours, "site, id-ours"),
		"a JWT cookie that does not parse is passed over")
	assert.Equal(t, []string{"site"}, run("JWT="+ours, "site, other"), "with no match the first is kept")
	assert.Equal(t, []string{"site"}, run("", "site, id-ours"), "with no session the first is kept")
	assert.Nil(t, run("JWT="+ours, " , "), "a list of nothing leaves no header")
	assert.Equal(t, []string{"just-one"}, run("JWT="+ours, "just-one"), "a single token is left as it is")
	assert.Nil(t, run("JWT="+ours, ""))

	// the list and the cookies read are bounded
	long := strings.Repeat("x, ", maxXSRFCandidates) + "id-ours"
	assert.Equal(t, []string{"x"}, run("JWT="+ours, long), "a token past the bound is not looked at")
	many := strings.Repeat("JWT=garbage; ", maxXSRFCandidates) + "JWT=" + ours
	assert.Equal(t, []string{"site"}, run(many, "site, id-ours"), "a JWT cookie past the bound is not read")
}

func TestHotlinkHost(t *testing.T) {
	for _, tc := range []struct {
		remarkURL, referer, host string
		refused                  bool
	}{
		{"https://remark42.example.com", "", "", false},
		{"https://remark42.example.com", "https://remark42.example.com/web/iframe.html", "", false},
		{"https://remark42.example.com", "http://REMARK42.example.com.:8080/web/", "", false},
		{"https://remark42.example.com", "android-app://com.google.android.gm/", "", false},
		{"https://remark42.example.com", "not a url %zz", "", false},
		{"https://remark42.example.com", "https://example.com/post", "example.com", true},
		{"https://remark42.example.com", "https://blog.example.com/post", "blog.example.com", true},
		{"https://remark42.example.com", "https://remark42.example.com.evil.io/", "remark42.example.com.evil.io", true},
		{"https://remark42.example.com", "https://forum.example.net/thread", "forum.example.net", true},
		// a browser writes an internationalised name in its ASCII form, and an IP address in its shortest
		{"https://b\u00fccher.example/remark42", "https://xn--bcher-kva.example/remark42/web/", "", false},
		{"http://[0:0:0:0:0:0:0:1]:8080", "http://[::1]:8080/web/", "", false},
		{"http://remark42:8080", "http://remark42:8080/web/", "", false},
		{"http://remark42:8080", "http://127.0.0.1:8080/web/", "127.0.0.1", true},
	} {
		host, refused := hotlinkHost(tc.referer, pictureHosts(tc.remarkURL, nil))
		assert.Equal(t, tc.refused, refused, "%s from %s", tc.remarkURL, tc.referer)
		assert.Equal(t, tc.host, host, "%s from %s", tc.remarkURL, tc.referer)
	}
	assert.Empty(t, pictureHosts("not a url %zz", nil))
}

// the ALLOWED_HOSTS entries count as well, in every form the option takes: with or without a scheme and a port,
// a single label, an IP address, a CSP wildcard for subdomains, an internationalised name; keywords do not
func TestHotlinkHost_AllowedHosts(t *testing.T) {
	allowed := []string{"'self'", "'none'", "https://blog.example.net", "intranet:8080", "http://[2001:db8:0:0:0:0:0:1]",
		"*.wild.net", "https://*.cdn.example.org", "B\u00dcCHER.example", " shop.example.com ", "any-port.example.com:*",
		"https://*.anyport.example.com:*", "https://path.example.com:*/", "10.0.0.1:*80"}
	hosts := pictureHosts("https://remark42.example.com", allowed)
	assert.Equal(t, []string{"remark42.example.com", "blog.example.net", "intranet", "2001:db8::1", "*.wild.net",
		"*.cdn.example.org", "xn--bcher-kva.example", "shop.example.com", "any-port.example.com", "*.anyport.example.com", "path.example.com"}, hosts, "a port of * and digits names no host")
	for referer, refused := range map[string]bool{
		"https://remark42.example.com/web/":  false,
		"https://blog.example.net/post":      false,
		"http://intranet:8080/page":          false,
		"http://[2001:db8::1]/page":          false,
		"https://a.wild.net/":                false,
		"https://a.b.wild.net/":              false,
		"https://wild.net/":                  true, // as in CSP, *.wild.net covers the subdomains only
		"https://img.cdn.example.org/":       false,
		"https://xn--bcher-kva.example/":     false,
		"https://shop.example.com/":          false,
		"https://any-port.example.com:8443/": false,
		"https://a.anyport.example.com/":     false,
		"https://other.example.net/":         true,
		"https://example.net/":               true,
	} {
		_, got := hotlinkHost(referer, hosts)
		assert.Equal(t, refused, got, referer)
	}
}

func TestRest_PictureHotlinks(t *testing.T) {
	// load returns the status and the headers of the answer to a request for the picture from a page at referer
	load := func(t *testing.T, ts *httptest.Server, id, referer string) (int, http.Header) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/picture/"+id, http.NoBody)
		require.NoError(t, err)
		if referer != "" {
			req.Header.Set("Referer", referer)
		}
		client := http.Client{Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()
		resp, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, resp.Header
	}
	upload := func(t *testing.T, ts *httptest.Server) string {
		t.Helper()
		bodyBuf, contentType := multipartFile(t, "picture.png", gopherPNG())
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/picture?site=remark42", bodyBuf)
		require.NoError(t, err)
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("X-JWT", devToken)
		client := http.Client{Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		m := map[string]string{}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&m))
		require.NotEmpty(t, m["id"])
		return m["id"]
	}

	t.Run("protected", func(t *testing.T) {
		ts, _ := startupT(t, func(srv *Rest) { // REMARK_URL is https://demo.remark42.com
			srv.HotlinkProtection = true
			srv.AllowedAncestors = []string{"'self'", "https://blog.example.net"}
		})
		id := upload(t, ts)
		for _, referer := range []string{"", "https://demo.remark42.com/web/iframe.html", "android-app://com.google.android.gm/",
			"https://blog.example.net/post"} {
			status, hdr := load(t, ts, id, referer)
			assert.Equal(t, http.StatusOK, status, "referer %q", referer)
			assert.Contains(t, hdr.Values("Vary"), "Referer", "a cache keeps the answers to different referers apart")
		}
		status, hdr := load(t, ts, id, "https://forum.example.net/thread")
		assert.Equal(t, http.StatusForbidden, status)
		status, _ = load(t, ts, id, "https://remark42.com/post")
		assert.Equal(t, http.StatusForbidden, status, "a page on another host of the same domain is another site's")
		assert.Equal(t, "no-store", hdr.Get("Cache-Control"))
		assert.Contains(t, hdr.Values("Vary"), "Referer")
	})

	t.Run("off by default", func(t *testing.T) {
		ts, _ := startupT(t)
		id := upload(t, ts)
		status, hdr := load(t, ts, id, "https://forum.example.net/thread")
		assert.Equal(t, http.StatusOK, status)
		assert.NotContains(t, hdr.Values("Vary"), "Referer")
	})
}
