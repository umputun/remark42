package safehttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsPrivateIP(t *testing.T) {
	tbl := []struct {
		ip      string
		private bool
	}{
		{"127.0.0.1", true},
		{"10.0.0.1", true},
		{"10.255.255.255", true},
		{"172.16.0.1", true},
		{"172.31.255.255", true},
		{"192.168.0.1", true},
		{"192.168.255.255", true},
		{"169.254.1.1", true},
		{"100.64.0.1", true},
		{"100.127.255.255", true},
		{"::1", true},
		{"fc00::1", true},
		{"fe80::1", true},
		{"0.0.0.0", true},
		{"::", true},
		{"8.8.8.8", false},
		{"203.0.113.1", true},
		{"1.1.1.1", false},
		{"2001:db8::1", true},
		{"2606:4700:4700::1111", false},
	}

	for _, tt := range tbl {
		t.Run(tt.ip, func(t *testing.T) {
			ip := net.ParseIP(tt.ip)
			require.NotNil(t, ip)
			assert.Equal(t, tt.private, IsPrivateIP(ip))
		})
	}
}

func TestTransport_BlocksPrivate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := &http.Client{Transport: Transport(), Timeout: 2 * time.Second}
	resp, err := client.Get(srv.URL) // httptest.NewServer binds 127.0.0.1
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err, "private address must be refused")
	assert.Contains(t, err.Error(), "access to private address is not allowed")
	assert.ErrorIs(t, err, ErrPrivateAddress, "the refusal is found in the client's error chain")
}

func TestTransport_AllowsPublic(t *testing.T) {
	tr := Transport()
	// the policy check must reject the loopback literal
	_, err := tr.DialContext(context.Background(), "tcp", "127.0.0.1:1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "access to private address is not allowed")

	// public IP literal passes the policy check; bound the dial with a tight context
	// so the test does not depend on real-world routing of the address, which IANA has given to nobody.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = tr.DialContext(ctx, "tcp", "[4000::1]:1")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "access to private address is not allowed")
}

func TestTransport_RefusesZonedAddress(t *testing.T) {
	setProxyEnv(t, "", "")
	for _, host := range []string{"::ffff:8.8.8.8%.localhost", "4000::1%lo0", "fe80::1%lo0"} {
		t.Run(host, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			_, err := Transport().DialContext(ctx, "tcp", net.JoinHostPort(host, "1"))
			require.ErrorIs(t, err, ErrPrivateAddress)
		})
	}
}

func TestTransport_PreservesDefaultTransportSettings(t *testing.T) {
	def := http.DefaultTransport.(*http.Transport)
	tr := Transport()
	assert.NotNil(t, tr.Proxy, "Proxy must be inherited from http.DefaultTransport")
	assert.Equal(t, def.ForceAttemptHTTP2, tr.ForceAttemptHTTP2, "ForceAttemptHTTP2")
	assert.Equal(t, def.MaxIdleConns, tr.MaxIdleConns, "MaxIdleConns")
	assert.Equal(t, def.IdleConnTimeout, tr.IdleConnTimeout, "IdleConnTimeout")
	assert.Equal(t, def.TLSHandshakeTimeout, tr.TLSHandshakeTimeout, "TLSHandshakeTimeout")
	assert.Equal(t, def.ExpectContinueTimeout, tr.ExpectContinueTimeout, "ExpectContinueTimeout")
}

// TestTransport_ChecksProxiedTarget runs requests through a forward proxy on a loopback address: the proxy
// itself is reachable even though its address is private, and a private target is refused before the
// proxy sees it, for plain http, for an https CONNECT and after a redirect from a public target
func TestTransport_ChecksProxiedTarget(t *testing.T) {
	proxy := newFakeProxy(t)
	setProxyEnv(t, proxy.URL, proxy.URL)
	client := &http.Client{Transport: Transport(), Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()

	resp, err := client.Get("http://8.8.8.8/page")
	require.NoError(t, err, "a public target is fetched through a proxy on a private address")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "proxied http://8.8.8.8/page", string(body))

	for _, target := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://10.1.2.3/",
		"http://100.64.0.1/",
		"http://[fd00::1]/",
		"https://10.1.2.3/",
		"http://[fec0::1]/",
		"https://[::ffff:8.8.8.8%25.localhost]/",
		"http://8.8.4.4/redirect", // the proxy answers with a redirect to 169.254.169.254
	} {
		t.Run(target, func(t *testing.T) {
			resp, err := client.Get(target)
			if resp != nil {
				_ = resp.Body.Close()
			}
			require.ErrorIs(t, err, ErrPrivateAddress)
		})
	}
	assert.Equal(t, []string{"GET http://8.8.8.8/page", "GET http://8.8.4.4/redirect"}, proxy.seen(),
		"the proxy gets only the public targets")
}

// TestTransport_ProxyAddressReachedDirectly requests the proxy's own address, which is not proxied because it
// is a loopback address; the dialer's exemption for the proxy must not let such a direct request through
func TestTransport_ProxyAddressReachedDirectly(t *testing.T) {
	proxy := newFakeProxy(t)
	setProxyEnv(t, proxy.URL, "")
	client := &http.Client{Transport: Transport(), Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()

	resp, err := client.Get(proxy.URL + "/internal")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.ErrorIs(t, err, ErrPrivateAddress)
	assert.Empty(t, proxy.seen())
}

// TestTransport_UnconvertibleHostRefused checks a name the vendored idna refuses is not let through on the
// strength of the stdlib's own conversion: a last label that maps to an empty "xn--" becomes a trailing dot
// for net/http, which then dials a proxy named with one, whose address the dialer passes unchecked
func TestTransport_UnconvertibleHostRefused(t *testing.T) {
	proxy := newFakeProxy(t)
	u, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	setProxyEnv(t, "", "http://localhost.:"+u.Port()) // a proxy for https only, so an http target goes direct
	client := &http.Client{Transport: Transport(), Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()

	resp, err := client.Get("http://localhost.\uff58\uff4e\uff0d\uff0d:" + u.Port() + "/internal")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	dnsErr, ok := errors.AsType[*net.DNSError](err)
	require.True(t, ok, "refused as a name that does not resolve, which callers treat as final: %v", err)
	assert.True(t, dnsErr.IsNotFound)
	assert.Empty(t, proxy.seen(), "the proxy's address is not reached")
}

// TestTransport_UnicodeHost checks that an internationalised target name is resolved in its ASCII form, the one
// the pure Go resolver accepts, both when it goes through a proxy and when it is fetched directly
func TestTransport_UnicodeHost(t *testing.T) {
	var mu sync.Mutex
	var looked []string
	orig := lookupIPAddr
	lookupIPAddr = func(_ context.Context, host string) ([]net.IPAddr, error) {
		mu.Lock()
		looked = append(looked, host)
		mu.Unlock()
		for i := range len(host) {
			if host[i] >= 0x80 {
				return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true} // as the pure Go resolver does
			}
		}
		if host == "xn--bcher-kva.example" {
			return []net.IPAddr{{IP: net.ParseIP("4000::1")}}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	t.Cleanup(func() { lookupIPAddr = orig })

	proxy := newFakeProxy(t)
	setProxyEnv(t, proxy.URL, "")
	client := &http.Client{Transport: Transport(), Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://bücher.example/page")
	require.NoError(t, err, "a unicode host is fetched through the proxy")
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, []string{"GET http://xn--bcher-kva.example/page"}, proxy.seen())

	setProxyEnv(t, "", "")
	direct := &http.Client{Transport: Transport(), Timeout: 5 * time.Second}
	defer direct.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond) // the dial to 4000::1 need not succeed
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://bücher.example/page", http.NoBody)
	require.NoError(t, err)
	resp, err = direct.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "no such host", "the direct path resolves the ASCII name too")

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"xn--bcher-kva.example", "xn--bcher-kva.example"}, looked, "names given to the resolver")
}

// TestTransport_UnresolvedHostError checks that a name the resolver doesn't know, or resolves to no address,
// fails with a *net.DNSError in the client's error chain, directly and through a proxy: the image proxy tells
// it apart by that
func TestTransport_UnresolvedHostError(t *testing.T) {
	orig := lookupIPAddr
	lookupIPAddr = func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host == "empty.internal" {
			return nil, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	t.Cleanup(func() { lookupIPAddr = orig })

	proxy := newFakeProxy(t)
	for _, tt := range []struct{ name, proxyURL, host string }{
		{"direct", "", "unknown.internal"},
		{"through proxy", proxy.URL, "unknown.internal"},
		{"no addresses, direct", "", "empty.internal"},
		{"no addresses, through proxy", proxy.URL, "empty.internal"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setProxyEnv(t, tt.proxyURL, tt.proxyURL)
			client := &http.Client{Transport: Transport(), Timeout: 5 * time.Second}
			defer client.CloseIdleConnections()
			resp, err := client.Get("http://" + tt.host + "/")
			if resp != nil {
				_ = resp.Body.Close()
			}
			var dnsErr *net.DNSError
			require.ErrorAs(t, err, &dnsErr)
			assert.Equal(t, tt.host, dnsErr.Name)
		})
	}
	assert.Empty(t, proxy.seen())
}

type fakeProxy struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []string
}

// newFakeProxy starts a forward proxy that answers every request itself instead of connecting to the target
func newFakeProxy(t *testing.T) *fakeProxy {
	t.Helper()
	p := &fakeProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.reqs = append(p.reqs, r.Method+" "+r.URL.String())
		p.mu.Unlock()
		if r.URL.Host == "8.8.4.4" {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "proxied "+r.URL.String())
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *fakeProxy) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.reqs...)
}

// setProxyEnv sets the proxy variables in both cases and clears NO_PROXY, so values from the developer's shell
// do not leak in
func setProxyEnv(t *testing.T, httpProxy, httpsProxy string) {
	t.Helper()
	for name, val := range map[string]string{"HTTP_PROXY": httpProxy, "HTTPS_PROXY": httpsProxy, "NO_PROXY": "",
		"http_proxy": httpProxy, "https_proxy": httpsProxy, "no_proxy": "", "REQUEST_METHOD": ""} {
		t.Setenv(name, val)
	}
}

// TestIsPrivateIP_RangeBoundaries pins the refused set: the first and last address of every refused
// range are refused, and the addresses just outside them are not
func TestIsPrivateIP_RangeBoundaries(t *testing.T) {
	refused := []string{
		"0.0.0.0", "0.0.0.1", "0.255.255.255", "::", "::ffff:0.0.0.0",
		"10.0.0.0", "10.255.255.255", "::ffff:10.0.0.1",
		"172.16.0.0", "172.31.255.255", "::ffff:172.16.0.1",
		"192.168.0.0", "192.168.255.255", "::ffff:192.168.1.1",
		"100.64.0.0", "100.127.255.255", "::ffff:100.64.0.1",
		"127.0.0.0", "127.255.255.255", "::ffff:127.0.0.1",
		"169.254.0.0", "169.254.255.255", "::ffff:169.254.1.1",
		"168.63.129.16", "::ffff:168.63.129.16",
		"192.0.0.0", "192.0.0.255", "::ffff:192.0.0.192",
		"192.0.2.0", "192.0.2.255", "::ffff:192.0.2.1",
		"192.88.99.0", "192.88.99.255", "::ffff:192.88.99.1",
		"198.18.0.0", "198.19.255.255", "::ffff:198.19.0.10",
		"198.51.100.0", "198.51.100.255", "::ffff:198.51.100.1",
		"203.0.113.0", "203.0.113.255", "::ffff:203.0.113.1",
		"240.0.0.0", "255.255.255.255", "::ffff:240.0.0.10",
		"::1",
		"fc00::", "fdff:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		"fe80::", "febf:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		"fec0::", "feff:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		"100::", "100::ffff:ffff:ffff:ffff",
		"2001::", "2001::1", "2001:1ff:ffff:ffff:ffff:ffff:ffff:ffff",
		"2001:db8::", "2001:db8:ffff:ffff:ffff:ffff:ffff:ffff",
		"3fff::", "3fff:fff:ffff:ffff:ffff:ffff:ffff:ffff",
		"5f00::", "5f00:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		// ipv6 forms carrying a private ipv4 address: NAT64, IPv4-translated, IPv4-compatible, 6to4
		"64:ff9b::a00:1", "64:ff9b::127.0.0.1", "64:ff9b::169.254.169.254", "64:ff9b::100.64.0.1", "64:ff9b::198.18.0.1",
		"::ffff:0:10.0.0.1", "::ffff:0:127.0.0.1",
		"::2", "::10.0.0.1", "::127.0.0.1",
		"2002:a00:1::", "2002:a9fe:a9fe::1", "2002:c612:1::",
		"2002:a00:101::", // 10.0.1.1 in bytes 2 to 5, the public 1.1.0.0 in bytes 4 to 7
		// local-use NAT64, refused whole
		"64:ff9b:1::", "64:ff9b:1::808:808", "64:ff9b:1:ffff:ffff:ffff:ffff:ffff",
	}
	allowed := []string{
		"1.0.0.0", "::ffff:8.8.8.8",
		"9.255.255.255", "11.0.0.0",
		"172.15.255.255", "172.32.0.0",
		"192.167.255.255", "192.169.0.0",
		"100.63.255.255", "100.128.0.0",
		"126.255.255.255", "128.0.0.0",
		"169.253.255.255", "169.255.0.0",
		"168.63.129.15", "168.63.129.17",
		"191.255.255.255", "192.0.1.0",
		"192.0.1.255", "192.0.3.0",
		"192.88.98.255", "192.88.100.0",
		"198.17.255.255", "198.20.0.0",
		"198.51.99.255", "198.51.101.0",
		"203.0.112.255", "203.0.114.0",
		"239.255.255.255", "224.0.0.1", // multicast
		"fbff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "fe00::",
		"fe7f:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		"ff00::", "ff02::1", "ff01::1", // multicast
		"ff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "100:0:0:1::",
		"2000:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "2001:200::",
		"2001:db7:ffff:ffff:ffff:ffff:ffff:ffff", "2001:db9::",
		"3ffe:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "3fff:1000::",
		"5eff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "5f01::",
		// ipv6 forms carrying a public ipv4 address
		"64:ff9b::8.8.8.8", "::ffff:0:8.8.8.8", "::8.8.8.8", "2002:808:808::",
		"2002:808:a00::", // 8.8.10.0 in bytes 2 to 5, the private 10.0.0.0 in bytes 4 to 7
		"64:ff9b:0:0:0:1::", "64:ff9b:0:ffff::", "64:ff9b:2::", "2003::1",
	}
	for _, s := range refused {
		ip := net.ParseIP(s)
		require.NotNil(t, ip, s)
		assert.True(t, IsPrivateIP(ip), "%s must be refused", s)
		if v4 := ip.To4(); v4 != nil {
			assert.True(t, IsPrivateIP(v4), "4-byte %s must be refused", s)
		}
	}
	for _, s := range allowed {
		ip := net.ParseIP(s)
		require.NotNil(t, ip, s)
		assert.False(t, IsPrivateIP(ip), "%s must be allowed", s)
		if v4 := ip.To4(); v4 != nil {
			assert.False(t, IsPrivateIP(v4), "4-byte %s must be allowed", s)
		}
	}
	assert.False(t, IsPrivateIP(nil), "nil")
	assert.False(t, IsPrivateIP(net.IP{1, 2, 3}), "malformed length")
}
