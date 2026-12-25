package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
