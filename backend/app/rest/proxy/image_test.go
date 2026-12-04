package proxy

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/safehttp"
	"github.com/umputun/remark42/backend/app/store/image"
)

// gopher png for test, from https://golang.org/src/image/png/example_test.go
const gopher = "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"

func gopherPNG() io.Reader { return base64.NewDecoder(base64.StdEncoding, strings.NewReader(gopher)) }
func gopherPNGBytes() []byte {
	img, _ := io.ReadAll(gopherPNG())
	return img
}

func TestImage_Routes(t *testing.T) {
	// no image supposed to be cached
	imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) { return nil, nil }}
	ts := startProxy(t, Image{
		HTTP2HTTPS:   true,
		ImageService: image.NewService(&imageStore, image.ServiceParams{}),
		Transport:    http.DefaultTransport,
	})
	httpSrv := imgHTTPTestsServer(t)
	defer httpSrv.Close()

	t.Run("valid image", func(t *testing.T) {
		encodedImgURL := base64.URLEncoding.EncodeToString([]byte(httpSrv.URL + "/image/img1.png"))
		resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedImgURL))
		require.NoError(t, err)
		assert.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "1462", resp.Header["Content-Length"][0])
		assert.Equal(t, "image/png", resp.Header["Content-Type"][0])
	})

	t.Run("no image", func(t *testing.T) {
		encodedImgURL := base64.URLEncoding.EncodeToString([]byte(httpSrv.URL + "/image/no-such-image.png"))
		resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedImgURL))
		require.NoError(t, err)
		assert.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("bad encoding", func(t *testing.T) {
		encodedImgURL := base64.URLEncoding.EncodeToString([]byte(httpSrv.URL + "bad encoding"))
		resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedImgURL))
		require.NoError(t, err)
		assert.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Equal(t, 2, len(imageStore.LoadCalls()))
	})

	t.Run("non-image reference", func(t *testing.T) {
		encodedImgURL := base64.URLEncoding.EncodeToString([]byte(httpSrv.URL + "/page.html"))
		resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedImgURL))
		require.NoError(t, err)
		assert.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Equal(t, 3, len(imageStore.LoadCalls()))
	})
}

func TestImage_DisabledCachingAndHTTP2HTTPS(t *testing.T) {
	imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) { return nil, nil }}
	ts := startProxy(t, Image{
		ImageService: image.NewService(&imageStore, image.ServiceParams{}),
		Transport:    http.DefaultTransport,
	})
	httpSrv := imgHTTPTestsServer(t)
	defer httpSrv.Close()

	encodedImgURL := base64.URLEncoding.EncodeToString([]byte(httpSrv.URL + "/image/img1.png"))

	resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedImgURL))
	require.NoError(t, err)
	assert.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "1462", resp.Header["Content-Length"][0])
	assert.Equal(t, "image/png", resp.Header["Content-Type"][0])

	assert.Equal(t, 1, len(imageStore.LoadCalls()))
}

// TestImage_RoutesDontStoreImage requests an image no stored copy exists for with CacheExternal on: a request alone,
// signed or not, stores nothing, so the image is proxied and not stored. Posted comments have theirs stored by the
// image service
func TestImage_RoutesDontStoreImage(t *testing.T) {
	imageStore := image.StoreMock{
		LoadFunc: func(string) ([]byte, error) {
			return nil, nil
		},
		SaveFunc: func(string, []byte) error {
			return nil
		},
	}
	ts := startProxy(t, Image{
		CacheExternal: true,
		ImageService:  image.NewService(&imageStore, image.ServiceParams{MaxSize: 1500}),
		Transport:     http.DefaultTransport,
	})
	httpSrv := imgHTTPTestsServer(t)
	defer httpSrv.Close()

	imgURL := httpSrv.URL + "/image/img1.png"
	encodedImgURL := base64.URLEncoding.EncodeToString([]byte(imgURL))

	resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedImgURL))
	require.NoError(t, err)
	assert.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "1462", resp.Header["Content-Length"][0])
	assert.Equal(t, "image/png", resp.Header["Content-Type"][0])

	assert.Equal(t, 1, len(imageStore.LoadCalls()))
	assert.Empty(t, imageStore.SaveCalls(), "a request alone stores nothing")
}

// TestImage_Download fetches an image the way the image service does for a posted comment, and checks that the
// transport the proxy builds for itself doesn't ask for compressed answers
func TestImage_Download(t *testing.T) {
	httpSrv := imgHTTPTestsServer(t)
	defer httpSrv.Close()
	img := Image{Transport: http.DefaultTransport}

	data, err := img.Download(t.Context(), httpSrv.URL+"/image/img1.png")
	require.NoError(t, err)
	assert.Equal(t, gopherPNGBytes(), data)
	_, err = img.Download(t.Context(), httpSrv.URL+"/page.html")
	require.ErrorIs(t, err, errInvalidUpstreamContentType)

	assert.Same(t, http.DefaultTransport, img.transport(), "a given transport is used as it is")
	own, ok := Image{}.transport().(*http.Transport)
	require.True(t, ok)
	assert.True(t, own.DisableCompression, "the proxy's own transport asks for images as they are")
}

func TestImage_RoutesUsingCachedImage(t *testing.T) {
	t.Run("cached image is served", func(t *testing.T) {
		imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) {
			return gopherPNGBytes(), nil
		}}
		ts := startProxy(t, Image{
			CacheExternal: true,
			ImageService:  image.NewService(&imageStore, image.ServiceParams{}),
		})
		httpSrv := imgHTTPTestsServer(t)
		defer httpSrv.Close()

		encodedImgURL := base64.URLEncoding.EncodeToString([]byte(httpSrv.URL + "/image/img1.png"))
		resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedImgURL))
		require.NoError(t, err)
		assert.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "image/png", resp.Header.Get("Content-Type"))
		assert.Equal(t, 1, len(imageStore.LoadCalls()))
	})

	t.Run("non-image cached bytes are rejected (cache poisoning defense)", func(t *testing.T) {
		nonImage := fmt.Appendf(nil, "%256s", "X")
		imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) {
			return nonImage, nil
		}}
		ts := startProxy(t, Image{
			CacheExternal: true,
			ImageService:  image.NewService(&imageStore, image.ServiceParams{}),
		})
		httpSrv := imgHTTPTestsServer(t)
		defer httpSrv.Close()

		encodedImgURL := base64.URLEncoding.EncodeToString([]byte(httpSrv.URL + "/image/img1.png"))
		resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedImgURL))
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		assert.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode,
			"non-image bytes from cache must be rejected, not served as text/plain (XSS defense)")
		assert.False(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html"),
			"reject response must not be text/html; got %q", resp.Header.Get("Content-Type"))
		assert.NotContains(t, string(body), "XXXXX", "non-image bytes must not be echoed back")
	})
}

func TestImage_RoutesTimedOut(t *testing.T) {
	// no image supposed to be cached
	imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) { return nil, nil }}
	ts := startProxy(t, Image{
		HTTP2HTTPS:   true,
		Timeout:      50 * time.Millisecond,
		ImageService: image.NewService(&imageStore, image.ServiceParams{}),
		Transport:    http.DefaultTransport,
	})
	httpSrv := imgHTTPTestsServer(t)
	defer httpSrv.Close()

	encodedImgURL := base64.URLEncoding.EncodeToString([]byte(httpSrv.URL + "/image/img-slow.png"))

	resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedImgURL))
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	b, err := io.ReadAll(resp.Body)
	assert.NoError(t, resp.Body.Close())
	require.NoError(t, err)
	t.Log(string(b))
	assert.Contains(t, string(b), "failed to fetch")
	assert.NotContains(t, string(b), "deadline exceeded", "should not leak transport details")
	assert.Equal(t, 1, len(imageStore.LoadCalls()))
}

func TestImage_ConvertProxyMode(t *testing.T) {
	img := Image{HTTP2HTTPS: true, RoutePath: "/img"}
	r := img.Convert(`<img src="http://radio-t.com/img3.png"/> xyz <img src="http://images.pexels.com/67636/img4.jpeg">`)
	assert.Equal(t, `<img src="/img?src=aHR0cDovL3JhZGlvLXQuY29tL2ltZzMucG5n"/> xyz <img src="/img?src=aHR0cDovL2ltYWdlcy5wZXhlbHMuY29tLzY3NjM2L2ltZzQuanBlZw=="/>`, r)

	r = img.Convert(`<img src="https://radio-t.com/img3.png"/> xyz <img src="http://images.pexels.com/67636/img4.jpeg">`)
	assert.Equal(t, `<img src="https://radio-t.com/img3.png"/> xyz <img src="/img?src=aHR0cDovL2ltYWdlcy5wZXhlbHMuY29tLzY3NjM2L2ltZzQuanBlZw=="/>`, r)

	img = Image{HTTP2HTTPS: true, RoutePath: "/img", RemarkURL: "http://example.com"}
	r = img.Convert(`<img src="http://radio-t.com/img3.png"/> xyz`)
	assert.Equal(t, `<img src="http://radio-t.com/img3.png"/> xyz`, r, "http:// remark url, no proxy")

	img = Image{HTTP2HTTPS: false, RoutePath: "/img"}
	r = img.Convert(`<img src="http://radio-t.com/img3.png"/> xyz`)
	assert.Equal(t, `<img src="http://radio-t.com/img3.png"/> xyz`, r, "disabled, no proxy")
}

func TestImage_ConvertCachingMode(t *testing.T) {
	img := Image{CacheExternal: true, RoutePath: "/img", RemarkURL: "https://remark42.com"}
	r := img.Convert(`<img src="http://radio-t.com/img3.png"/> xyz <img src="http://images.pexels.com/67636/img4.jpeg">`)
	assert.Equal(t, `<img src="https://remark42.com/img?src=aHR0cDovL3JhZGlvLXQuY29tL2ltZzMucG5n"/> xyz <img src="https://remark42.com/img?src=aHR0cDovL2ltYWdlcy5wZXhlbHMuY29tLzY3NjM2L2ltZzQuanBlZw=="/>`, r)

	r = img.Convert(`<img src="https://radio-t.com/img3.png"/> xyz <img src="https://images.pexels.com/67636/img4.jpeg">`)
	assert.Equal(t, `<img src="https://remark42.com/img?src=aHR0cHM6Ly9yYWRpby10LmNvbS9pbWczLnBuZw=="/> xyz <img src="https://remark42.com/img?src=aHR0cHM6Ly9pbWFnZXMucGV4ZWxzLmNvbS82NzYzNi9pbWc0LmpwZWc="/>`, r)

	r = img.Convert(`<img src="https://remark42.com/pictures/1.png"/>`)
	assert.Equal(t, `<img src="https://remark42.com/pictures/1.png"/>`, r)

	img = Image{CacheExternal: false, RoutePath: "/img", RemarkURL: "https://remark42.com"}
	r = img.Convert(`<img src="http://radio-t.com/img3.png"/>`)
	assert.Equal(t, `<img src="http://radio-t.com/img3.png"/>`, r)

	// both Caching and Proxy enabled
	img = Image{CacheExternal: true, HTTP2HTTPS: true, RoutePath: "/img", RemarkURL: "https://remark42.com"}
	r = img.Convert(`<img src="http://radio-t.com/img3.png"/> xyz <img src="http://images.pexels.com/67636/img4.jpeg">`)
	assert.Equal(t, `<img src="https://remark42.com/img?src=aHR0cDovL3JhZGlvLXQuY29tL2ltZzMucG5n"/> xyz <img src="https://remark42.com/img?src=aHR0cDovL2ltYWdlcy5wZXhlbHMuY29tLzY3NjM2L2ltZzQuanBlZw=="/>`, r)
}

// TestImage_ConvertSrcForms covers image sources a search of the html text for the src got wrong: one that is
// escaped in the html, one that occurs in the text outside src, one that occurs inside the proxy URL itself
// (an empty src or "/"), and one that only starts with the remark42 URL
func TestImage_ConvertSrcForms(t *testing.T) {
	img := Image{CacheExternal: true, RoutePath: "/img", RemarkURL: "https://remark42.com"}
	proxied := func(src string) string {
		return "https://remark42.com/img?src=" + base64.URLEncoding.EncodeToString([]byte(src))
	}

	t.Run("escaped src", func(t *testing.T) {
		r := img.Convert(`<img src="http://a.test/p.gif?a=1&amp;b=2"/>`)
		assert.Equal(t, `<img src="`+proxied("http://a.test/p.gif?a=1&b=2")+`"/>`, r)
	})

	t.Run("link to the image's URL is kept", func(t *testing.T) {
		r := img.Convert(`<a href="http://a.test/c.gif">http://a.test/c.gif</a> <img src="http://a.test/c.gif"/>`)
		assert.Equal(t, `<a href="http://a.test/c.gif">http://a.test/c.gif</a> <img src="`+proxied("http://a.test/c.gif")+`"/>`, r)
	})

	t.Run("empty src", func(t *testing.T) {
		in := strings.Repeat(`<img src=""/>`, 8) + strings.Repeat("A", 400)
		assert.Equal(t, in, img.Convert(in), "an empty src is left as it is")
	})

	t.Run("src inside the proxy URL", func(t *testing.T) {
		for _, src := range []string{"/", "t", "h"} {
			r := img.Convert(strings.Repeat(`<img src="`+src+`"/>`, 40))
			assert.Equal(t, strings.Repeat(`<img src="`+proxied(src)+`"/>`, 40), r, "src %q", src)
		}
	})

	t.Run("URL that only starts with remark42's", func(t *testing.T) {
		for _, src := range []string{"https://remark42.com.attacker.example/a.png", "https://remark42.com@attacker.example/a.png",
			"https://remark42.comattacker.example/a.png"} {
			assert.Equal(t, `<img src="`+proxied(src)+`"/>`, img.Convert(`<img src="`+src+`"/>`), src)
		}
		own := `<img src="https://remark42.com/api/v1/picture/dev/1.png"/>`
		assert.Equal(t, own, img.Convert(own), "remark42's own image")
	})

	t.Run("html nested too deep to parse", func(t *testing.T) {
		in := strings.Repeat("<b>", 520) + `<img src="http://a.test/nested.gif"/>`
		r := img.Convert(in)
		assert.NotContains(t, r, "<img", "no image is left in a comment whose images can't be found")
		assert.Contains(t, r, "nested.gif", "the text is kept, escaped")
	})

	t.Run("upper case http in https mode", func(t *testing.T) {
		https := Image{HTTP2HTTPS: true, RoutePath: "/img", RemarkURL: "https://remark42.com"}
		assert.Equal(t, `<img src="`+proxied("HTTP://a.test/c.gif")+`"/>`, https.Convert(`<img src="HTTP://a.test/c.gif"/>`))
	})
}

func TestImage_PrivateIPBlocking(t *testing.T) {
	imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) { return nil, nil }}
	ts := startProxy(t, Image{
		HTTP2HTTPS:   true,
		Timeout:      100 * time.Millisecond,
		ImageService: image.NewService(&imageStore, image.ServiceParams{}),
		// no Transport override — uses SSRF-safe transport
	})

	tbl := []struct {
		name string
		url  string
	}{
		{"loopback", "http://127.0.0.1/image.png"},
		{"rfc1918 10.x", "http://10.0.0.1/image.png"},
		{"rfc1918 172.16.x", "http://172.16.0.1/image.png"},
		{"rfc1918 192.168.x", "http://192.168.1.1/image.png"},
		{"link-local", "http://169.254.1.1/image.png"},
		{"ipv6 loopback", "http://[::1]/image.png"},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			encodedImgURL := base64.URLEncoding.EncodeToString([]byte(tt.url))
			resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedImgURL))
			require.NoError(t, err)
			b, err := io.ReadAll(resp.Body)
			assert.NoError(t, resp.Body.Close())
			require.NoError(t, err)
			assert.Equal(t, http.StatusNotFound, resp.StatusCode)
			assert.NotContains(t, string(b), "private address", "should not leak private IP check details")
			assert.Contains(t, string(b), "failed to fetch")
		})
	}
}

func TestImage_ErrorSanitization(t *testing.T) {
	// server that immediately closes connections to simulate transport errors
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		conn, _, _ := hj.Hijack()
		conn.Close() // forcefully close to trigger transport error
	}))
	defer httpSrv.Close()

	imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) { return nil, nil }}
	ts := startProxy(t, Image{
		Timeout:      100 * time.Millisecond,
		ImageService: image.NewService(&imageStore, image.ServiceParams{}),
		Transport:    http.DefaultTransport,
	})

	encodedImgURL := base64.URLEncoding.EncodeToString([]byte(httpSrv.URL + "/image.png"))
	resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedImgURL))
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	assert.NoError(t, resp.Body.Close())
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.Contains(t, string(b), "failed to fetch")
	assert.NotContains(t, string(b), "EOF", "should not leak transport details")
	assert.NotContains(t, string(b), "connection", "should not leak transport details")
	assert.NotContains(t, string(b), httpSrv.Listener.Addr().String(), "should not leak the upstream address")
}

func TestImage_ResponseSizeLimit(t *testing.T) {
	// create a test server that returns a large image
	largeImg := make([]byte, 2000)
	for i := range largeImg {
		largeImg[i] = 0xFF
	}
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(largeImg)
	}))
	defer httpSrv.Close()

	imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) { return nil, nil }}
	ts := startProxy(t, Image{
		ImageService: image.NewService(&imageStore, image.ServiceParams{MaxSize: 1000}),
		Transport:    http.DefaultTransport,
	})

	encodedImgURL := base64.URLEncoding.EncodeToString([]byte(httpSrv.URL + "/big-image.png"))
	resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedImgURL))
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	assert.NoError(t, resp.Body.Close())
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.Contains(t, string(b), "failed to fetch")
}

// TestImage_ContentTypeHandling covers both the rock-solid acceptance of legitimate
// images and the rejection of content-type-spoofing payloads (the XSS vector where
// upstream lies about Content-Type and the proxy serves attacker HTML back from the
// remark42 origin). Every response — accept or reject — must carry the layered
// defense headers (strict CSP, nosniff, Content-Disposition: inline).
//
// The defense must not depend on the upstream Content-Type header: each row controls
// it independently of the body so the matrix exercises attackers who flip the upstream
// header on the fly, and polyglot bodies where image magic bytes prefix HTML payloads.
func TestImage_ContentTypeHandling(t *testing.T) {
	htmlBody := []byte("<html><body><script>alert(document.domain)</script></body></html>")
	// polyglot: real PNG magic + trailing HTML. Sniffs as image/png, must be served
	// as image/png so the browser renders as image (broken or otherwise) — never as HTML.
	polyglot := append(append([]byte{}, gopherPNGBytes()...), []byte("<script>alert(1)</script>")...)

	tbl := []struct {
		name          string
		upstreamCT    string // Content-Type header the upstream sends
		body          []byte
		accept        bool   // true: legitimate image, served back; false: attack, rejected
		wantCT        string // exact Content-Type if accept
		payloadMarker string // attack substring that must NOT appear in the response body
	}{
		// legitimate
		{name: "real png", upstreamCT: "image/png", body: gopherPNGBytes(), accept: true, wantCT: "image/png"},

		// upstream lies — body is HTML, header varies. All must be rejected at body-sniff.
		{name: "html body claimed as image/png", upstreamCT: "image/png", body: htmlBody, payloadMarker: "<script>"},
		{name: "html body claimed as image/jpeg", upstreamCT: "image/jpeg", body: htmlBody, payloadMarker: "<script>"},
		{name: "html body claimed as image/gif", upstreamCT: "image/gif", body: htmlBody, payloadMarker: "<script>"},
		// upstream claims svg+xml; body still sniffs as text/html (the stdlib sniffer
		// never returns image/svg+xml, see rest.SafeImgContentType godoc).
		{name: "html body upstream claims image/svg+xml", upstreamCT: "image/svg+xml", body: htmlBody, payloadMarker: "<script>"},
		{name: "html body claimed as image/webp", upstreamCT: "image/webp", body: htmlBody, payloadMarker: "<script>"},

		// svg payloads — even if upstream claims a valid image format, the sniffer sees XML/text and we must reject
		{
			name:          "svg with xml declaration and onload",
			upstreamCT:    "image/png",
			body:          []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`),
			payloadMarker: "onload",
		},
		{
			name:          "html fragment without doctype",
			upstreamCT:    "image/png",
			body:          []byte(`<body><img src=x onerror=alert(1)></body>`),
			payloadMarker: "onerror",
		},

		// polyglot — image magic + appended HTML. Sniffs as image/png so we accept and serve as image/png.
		// Safety comes from the response headers (Content-Type: image/png + X-Content-Type-Options: nosniff),
		// not from body filtering: the bytes round-trip verbatim by design (assertion below). The browser
		// cannot execute the trailing HTML when the response type is image/png with nosniff.
		{name: "polyglot png+html served as png", upstreamCT: "image/png", body: polyglot, accept: true, wantCT: "image/png"},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tt.upstreamCT)
				_, _ = w.Write(tt.body)
			}))
			defer upstream.Close()

			imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) { return nil, nil }}
			ts := startProxy(t, Image{
				ImageService: image.NewService(&imageStore, image.ServiceParams{}),
				Transport:    http.DefaultTransport,
			})

			encodedURL := base64.URLEncoding.EncodeToString([]byte(upstream.URL + "/logo.png"))
			resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedURL))
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			// every response — accept or reject — must carry the defense headers
			assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
			assert.Contains(t, resp.Header.Get("Content-Disposition"), "inline")
			csp := resp.Header.Get("Content-Security-Policy")
			assert.Contains(t, csp, "default-src 'none'", "strict CSP missing")
			assert.Contains(t, csp, "sandbox", "CSP sandbox missing")

			if tt.accept {
				assert.Equal(t, http.StatusOK, resp.StatusCode)
				assert.Equal(t, tt.wantCT, resp.Header.Get("Content-Type"))
				assert.Equal(t, tt.body, body, "body bytes must round-trip")
				assert.Contains(t, resp.Header.Get("Cache-Control"), "max-age=2592000",
					"validated success path carries the 30-day TTL")
				assert.True(t, strings.HasPrefix(resp.Header.Get("Etag"), `"v2:`),
					"validated success path carries the versioned etag")
				return
			}

			// reject path
			assert.GreaterOrEqual(t, resp.StatusCode, 400, "must reject non-image content")
			// reject responses must NOT inherit the success path's long-lived cache
			// headers — a transient 4xx would otherwise be pinned in browser/intermediary
			// caches alongside the versioned etag for 30 days.
			assert.Contains(t, resp.Header.Get("Cache-Control"), "no-store",
				"reject path must set Cache-Control: no-store; got %q", resp.Header.Get("Cache-Control"))
			assert.NotContains(t, resp.Header.Get("Cache-Control"), "max-age=2592000",
				"reject path must not carry the success-path 30-day TTL")
			assert.Empty(t, resp.Header.Get("Etag"),
				"reject path must not carry the versioned etag (would pin the failure in cache)")
			ct := resp.Header.Get("Content-Type")
			assert.False(t, strings.HasPrefix(ct, "text/html"),
				"reject response must not be text/html; got %q", ct)
			assert.NotContains(t, string(body), tt.payloadMarker,
				"reject response must not echo attack payload; got body=%q", string(body))
		})
	}
}

// TestEtagMatches lives in the rest package alongside the shared EtagMatches helper
// (see backend/app/rest/image_headers_test.go). The proxy handler delegates to it.

// TestImage_ContentTypeHandling_CacheHit exercises the cache-hit branch of the handler:
// the StoreMock returns attacker bytes directly, so the upstream is never contacted.
// Without the body-sniff at serve time, pre-fix code would have echoed cached HTML as
// text/html. After the fix the same content-type defense applies on the cache path.
func TestImage_ContentTypeHandling_CacheHit(t *testing.T) {
	htmlBody := []byte("<html><body><script>alert(document.domain)</script></body></html>")
	polyglot := append(append([]byte{}, gopherPNGBytes()...), []byte("<script>alert(1)</script>")...)

	tbl := []struct {
		name          string
		cached        []byte
		accept        bool
		wantCT        string
		payloadMarker string
	}{
		{name: "html in cache claimed as image/png", cached: htmlBody, payloadMarker: "<script>"},
		{name: "polyglot in cache served as png", cached: polyglot, accept: true, wantCT: "image/png"},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) {
				return tt.cached, nil
			}}
			ts := startProxy(t, Image{
				CacheExternal: true,
				ImageService:  image.NewService(&imageStore, image.ServiceParams{}),
				// no Transport — cache hit must not reach upstream
			})

			encodedURL := base64.URLEncoding.EncodeToString([]byte("https://attacker.example.com/logo.png"))
			resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedURL))
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			assert.Equal(t, 1, len(imageStore.LoadCalls()), "served from cache")
			assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
			assert.Contains(t, resp.Header.Get("Content-Disposition"), "inline")
			assert.Contains(t, resp.Header.Get("Content-Security-Policy"),
				"default-src 'none'; sandbox; frame-ancestors 'none'")

			if tt.accept {
				assert.Equal(t, http.StatusOK, resp.StatusCode)
				assert.Equal(t, tt.wantCT, resp.Header.Get("Content-Type"))
				return
			}
			assert.GreaterOrEqual(t, resp.StatusCode, 400, "must reject non-image cached content")
			assert.False(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html"),
				"reject response must not be text/html; got %q", resp.Header.Get("Content-Type"))
			assert.NotContains(t, string(body), tt.payloadMarker,
				"reject response must not echo cached attack payload")
		})
	}
}

// TestImage_EtagVersioned proves browser/proxy caches with pre-fix etags (the
// unversioned base64 of src that used to be served alongside text/html bodies)
// no longer satisfy revalidation: the server returns a fresh 200 with image
// content instead of 304-ing the poisoned cached entry. The 30-day Cache-Control
// max-age is unchanged — local browser caches still serving pre-fix bytes within
// their TTL are not reached; the prefix only helps clients that revalidate during
// the cached lifetime (Ctrl+R, intermediaries, post-expiry). See etagVersionPrefix
// godoc for the tradeoff.
func TestImage_EtagVersioned(t *testing.T) {
	imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) { return nil, nil }}
	ts := startProxy(t, Image{
		ImageService: image.NewService(&imageStore, image.ServiceParams{}),
		Transport:    http.DefaultTransport,
	})
	httpSrv := imgHTTPTestsServer(t)
	defer httpSrv.Close()

	srcRaw := httpSrv.URL + "/image/img1.png"
	encodedSrc := base64.URLEncoding.EncodeToString([]byte(srcRaw))
	preFixEtag := `"` + encodedSrc + `"` // what a pre-fix browser would have cached

	req, err := http.NewRequest("GET", ts.URL+"/?"+signedQuery(encodedSrc), http.NoBody)
	require.NoError(t, err)
	req.Header.Set("If-None-Match", preFixEtag)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode,
		"pre-fix etag must NOT validate as 304 — old cached text/html must be replaced")
	assert.Equal(t, "image/png", resp.Header.Get("Content-Type"))
	assert.NotEqual(t, preFixEtag, resp.Header.Get("Etag"), "new etag must differ from pre-fix")
	assert.True(t, strings.HasPrefix(resp.Header.Get("Etag"), `"v2:`), "new etag must carry the version prefix")
	cc := resp.Header.Get("Cache-Control")
	assert.Contains(t, cc, "max-age=2592000", "success path keeps 30-day TTL for cache efficiency")

	// sanity: the NEW etag round-trips as 304 when sent back
	loadsBefore := len(imageStore.LoadCalls())
	req2, err := http.NewRequest("GET", ts.URL+"/?"+signedQuery(encodedSrc), http.NoBody)
	require.NoError(t, err)
	req2.Header.Set("If-None-Match", resp.Header.Get("Etag"))
	resp2, err := http.DefaultClient.Do(req2)
	require.NoError(t, err)
	defer resp2.Body.Close()
	assert.Equal(t, http.StatusNotModified, resp2.StatusCode, "new etag must validate against itself")
	body, _ := io.ReadAll(resp2.Body)
	assert.Empty(t, body, "304 must have no body")
	// 304 path must skip the store lookup entirely — revalidation must not amplify load
	assert.Equal(t, loadsBefore, len(imageStore.LoadCalls()),
		"revalidation 304 must not trigger any store Load (avoids upstream DoS amplification)")
	// 304 path must still carry the layered defense headers
	assert.Equal(t, "nosniff", resp2.Header.Get("X-Content-Type-Options"))
	assert.Contains(t, resp2.Header.Get("Content-Disposition"), "inline")
	assert.Contains(t, resp2.Header.Get("Content-Security-Policy"), "default-src 'none'")
	assert.Contains(t, resp2.Header.Get("Content-Security-Policy"), "sandbox")
}

// TestImage_RevalidationSkipsIO proves that a matching current-version If-None-Match
// short-circuits before any cache lookup or upstream fetch. With no Transport and no
// upstream server reachable, the only way this test can pass with 304 is if Load is
// never called and downloadImage is never attempted. This closes the DoS amplification
// where every reuse on a hot comment page would otherwise re-hit the upstream when
// CacheExternal is false.
func TestImage_RevalidationSkipsIO(t *testing.T) {
	imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) {
		t.Fatal("Load must not be called on the revalidation short-circuit path")
		return nil, nil
	}}
	ts := startProxy(t, Image{
		ImageService: image.NewService(&imageStore, image.ServiceParams{}),
		// no Transport — any downloadImage attempt would also fail
	})

	encodedSrc := base64.URLEncoding.EncodeToString([]byte("https://example.com/whatever.png"))
	currentEtag := `"v2:` + encodedSrc + `"`

	req, err := http.NewRequest("GET", ts.URL+"/?"+signedQuery(encodedSrc), http.NoBody)
	require.NoError(t, err)
	req.Header.Set("If-None-Match", currentEtag)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusNotModified, resp.StatusCode,
		"matching current-version etag must short-circuit to 304 without I/O")
	assert.Equal(t, 0, len(imageStore.LoadCalls()),
		"revalidation must not trigger store Load")
	body, _ := io.ReadAll(resp.Body)
	assert.Empty(t, body, "304 must have no body")
	// defense headers must still be set on the short-circuit path
	assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	assert.Contains(t, resp.Header.Get("Content-Disposition"), "inline")
	assert.Contains(t, resp.Header.Get("Content-Security-Policy"), "default-src 'none'")
	assert.Contains(t, resp.Header.Get("Content-Security-Policy"), "sandbox")
	assert.Equal(t, currentEtag, resp.Header.Get("Etag"))
	assert.Contains(t, resp.Header.Get("Cache-Control"), "max-age=2592000")
}

// TestImage_PerRequestRevalidation proves the defense holds when upstream flips its
// response body between requests (give a real PNG once, HTML next time, etc.). Each
// proxy response is independently validated against the body actually returned, so
// trust never accumulates and an earlier "good" response cannot grant the next one a
// free pass.
func TestImage_PerRequestRevalidation(t *testing.T) {
	htmlBody := []byte("<html><script>alert(1)</script></html>")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png") // always lie consistently
		switch r.URL.Path {
		case "/png":
			_, _ = w.Write(gopherPNGBytes())
		case "/html":
			_, _ = w.Write(htmlBody)
		}
	}))
	defer upstream.Close()

	imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) { return nil, nil }}
	ts := startProxy(t, Image{
		ImageService: image.NewService(&imageStore, image.ServiceParams{}),
		Transport:    http.DefaultTransport,
	})

	// alternate calls: PNG, HTML, PNG, HTML — each must be judged on its own bytes.
	type step struct {
		path       string
		wantStatus int
		wantCT     string // prefix match
	}
	steps := []step{
		{path: "/png", wantStatus: http.StatusOK, wantCT: "image/png"},
		{path: "/html", wantStatus: http.StatusUnsupportedMediaType, wantCT: "application/json"},
		{path: "/png", wantStatus: http.StatusOK, wantCT: "image/png"},
		{path: "/html", wantStatus: http.StatusUnsupportedMediaType, wantCT: "application/json"},
	}
	for i, s := range steps {
		t.Run(fmt.Sprintf("step_%d_%s", i, s.path), func(t *testing.T) {
			encodedURL := base64.URLEncoding.EncodeToString([]byte(upstream.URL + s.path))
			resp, err := http.Get(ts.URL + "/?" + signedQuery(encodedURL))
			require.NoError(t, err)
			body, _ := io.ReadAll(resp.Body)
			require.NoError(t, resp.Body.Close())

			assert.Equal(t, s.wantStatus, resp.StatusCode)
			assert.True(t, strings.HasPrefix(resp.Header.Get("Content-Type"), s.wantCT),
				"expected Content-Type prefix %q, got %q", s.wantCT, resp.Header.Get("Content-Type"))
			assert.False(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html"),
				"must never serve text/html under any flip")
			assert.NotContains(t, string(body), "<script>",
				"attacker payload must never appear in response body")
			// every response must still carry the defense headers
			assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
			assert.Contains(t, resp.Header.Get("Content-Disposition"), "inline")
			assert.Contains(t, resp.Header.Get("Content-Security-Policy"),
				"default-src 'none'; sandbox; frame-ancestors 'none'")
		})
	}
}

func imgHTTPTestsServer(t *testing.T) *httptest.Server {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/image/img1.png" {
			t.Log("http img request", r.URL)
			w.Header().Add("Content-Length", "1462")
			w.Header().Add("Content-Type", "image/png")
			_, err := w.Write(gopherPNGBytes())
			assert.NoError(t, err)
			return
		}
		if r.URL.Path == "/page.html" {
			w.Header().Add("Content-Type", "text/html; charset=utf-8")
			_, err := w.Write([]byte("<html><body>not an image</body></html>"))
			assert.NoError(t, err)
			return
		}
		if r.URL.Path == "/image/img-slow.png" {
			// hold the response until the proxy gives up on its own timeout
			<-r.Context().Done()
			return
		}
		t.Log("http img request - not found", r.URL)
		w.WriteHeader(404)
	}))

	return ts
}

// failingTransport fails every request with err, the way safehttp.Transport fails a refused or unknown host
type failingTransport struct {
	err   error
	calls atomic.Int32
}

func (rt *failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	rt.calls.Add(1)
	return nil, rt.err
}

// TestImage_DownloadRetries checks that a refused address and a name that doesn't resolve fail after one
// attempt, so both answer equally fast, while other network errors are retried
func TestImage_DownloadRetries(t *testing.T) {
	tbl := []struct {
		name  string
		err   error
		calls int32
	}{
		{"private address", fmt.Errorf("dial: %w", safehttp.ErrPrivateAddress), 1},
		{"unknown name", fmt.Errorf("can't resolve host x.internal: %w",
			&net.DNSError{Err: "no such host", Name: "x.internal", IsNotFound: true}), 1},
		{"resolver failure", fmt.Errorf("can't resolve host x.internal: %w",
			&net.DNSError{Err: "server misbehaving", Name: "x.internal", IsTemporary: true}), 1},
		{"connection refused", errors.New("dial tcp 203.0.113.1:80: connect: connection refused"), 5},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := &failingTransport{err: tt.err}
				img := Image{Timeout: 10 * time.Second, Transport: rt}
				_, err := img.downloadImage(context.Background(), "http://x.internal/image.png")
				require.Error(t, err)
				assert.Equal(t, tt.calls, rt.calls.Load())
			})
		})
	}
}

// testSecret is the Secret startProxy gives a proxy without one
const testSecret = "test secret"

// signedQuery is the query of a request to a proxy started by startProxy, signed for the base64 src encoded
func signedQuery(encoded string) string {
	return "src=" + encoded + "&" + sigParam + "=" + Image{Secret: testSecret}.signature(encoded, 0)
}

// startProxy serves img's handler from a test server closed when the test ends
func startProxy(t *testing.T, img Image) *httptest.Server {
	t.Helper()
	if img.Secret == "" {
		img.Secret = testSecret
	}
	ts := httptest.NewServer(http.HandlerFunc(img.Handler))
	t.Cleanup(ts.Close)
	return ts
}

func TestImage_SignURLs(t *testing.T) {
	p := Image{RemarkURL: "https://remark42.example.com", RoutePath: "/api/v1/img", Secret: testSecret}
	src := base64.URLEncoding.EncodeToString([]byte("https://images.example.com/pic.png"))
	sig := p.signature(src, 0)
	other := base64.URLEncoding.EncodeToString([]byte("https://images.example.com/other.png"))
	signed := `<img src="https://remark42.example.com/api/v1/img?src=` + src + `&amp;sig=` + sig + `"/>`

	for _, tt := range []struct {
		name, in, want string
	}{
		{"own proxied image", `<img src="https://remark42.example.com/api/v1/img?src=` + src + `"/>`, signed},
		{"own proxied image under http", `<p><img src="http://remark42.example.com/api/v1/img?src=` + src + `" alt="x"></p>`,
			`<p><img src="http://remark42.example.com/api/v1/img?src=` + src + `&amp;sig=` + sig + `" alt="x"></p>`},
		{"host in another case", `<img src="https://REMARK42.example.com/api/v1/img?src=` + src + `"/>`,
			`<img src="https://REMARK42.example.com/api/v1/img?src=` + src + `&amp;sig=` + sig + `"/>`},
		{"signature already there is replaced", `<img src="https://remark42.example.com/api/v1/img?src=` + src +
			`&amp;sig=forged&amp;exp=1&amp;x=1#frag"/>`, signed},
		{"signing twice changes nothing", signed, signed},
		{"two images", `<img src="https://remark42.example.com/api/v1/img?src=` + src + `"/> and ` +
			`<img src="https://remark42.example.com/api/v1/img?src=` + src + `"/>`, signed + ` and ` + signed},
		{"escaped src parameter", `<img src="https://remark42.example.com/api/v1/img?src=` + strings.ReplaceAll(src, "=", "%3D") + `"/>`, signed},
		{"another host", `<img src="https://attacker.example/api/v1/img?src=` + src + `"/>`, ""},
		{"own host as user info", `<img src="https://remark42.example.com@attacker.example/api/v1/img?src=` + src + `"/>`, ""},
		{"own host as a prefix", `<img src="https://remark42.example.com.attacker.example/api/v1/img?src=` + src + `"/>`, ""},
		{"user info before own host", `<img src="https://u@remark42.example.com/api/v1/img?src=` + src + `"/>`, ""},
		{"another scheme", `<img src="ftp://remark42.example.com/api/v1/img?src=` + src + `"/>`, ""},
		{"relative", `<img src="/api/v1/img?src=` + src + `"/>`, ""},
		{"another path", `<img src="https://remark42.example.com/api/v1/img2?src=` + src + `"/>`, ""},
		{"no src parameter", `<img src="https://remark42.example.com/api/v1/img?x=1"/>`, ""},
		{"link to the proxy", `<a href="https://remark42.example.com/api/v1/img?src=` + src + `">pic</a>`, ""},
		{"linked image", `<a href="https://remark42.example.com/api/v1/img?src=` + src + `" rel="nofollow ugc">` +
			`<img src="https://remark42.example.com/api/v1/img?src=` + src + `"/></a>`,
			`<a href="https://remark42.example.com/api/v1/img?src=` + src + `&amp;sig=` + sig + `" rel="nofollow ugc">` + signed + `</a>`},
		{"link to another image than the one shown", `<a href="https://remark42.example.com/api/v1/img?src=` + other + `">x</a>` +
			`<img src="https://remark42.example.com/api/v1/img?src=` + src + `"/>`,
			`<a href="https://remark42.example.com/api/v1/img?src=` + other + `">x</a>` + signed},
		{"linked image map", `<img src="https://remark42.example.com/api/v1/img?src=` + src + `" usemap="#m"/><map name="m">` +
			`<area href="https://remark42.example.com/api/v1/img?src=` + src + `" shape="rect" coords="0,0,1,1"/></map>`,
			`<img src="https://remark42.example.com/api/v1/img?src=` + src + `&amp;sig=` + sig + `" usemap="#m"/><map name="m">` +
				`<area href="https://remark42.example.com/api/v1/img?src=` + src + `&amp;sig=` + sig + `" shape="rect" coords="0,0,1,1"/></map>`},
		{"default port named", `<img src="https://remark42.example.com:443/api/v1/img?src=` + src + `"/>`,
			`<img src="https://remark42.example.com:443/api/v1/img?src=` + src + `&amp;sig=` + sig + `"/>`},
		{"default port of http named", `<img src="http://remark42.example.com:80/api/v1/img?src=` + src + `"/>`,
			`<img src="http://remark42.example.com:80/api/v1/img?src=` + src + `&amp;sig=` + sig + `"/>`},
		{"another port", `<img src="https://remark42.example.com:8443/api/v1/img?src=` + src + `"/>`, ""},
		{"http with the https port", `<img src="http://remark42.example.com:443/api/v1/img?src=` + src + `"/>`, ""},
		{"proxy url as text", `<p>https://remark42.example.com/api/v1/img?src=` + src + `</p>`, ""},
		{"no image", `<p>text</p>`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := tt.want
			if want == "" {
				want = tt.in
			}
			assert.Equal(t, want, p.SignURLs(tt.in))
		})
	}

	t.Run("no secret, no signature", func(t *testing.T) {
		in := `<img src="https://remark42.example.com/api/v1/img?src=` + src + `"/>`
		assert.Equal(t, in, Image{RemarkURL: p.RemarkURL, RoutePath: p.RoutePath}.SignURLs(in))
	})

	t.Run("the signature depends on src and secret", func(t *testing.T) {
		assert.NotEqual(t, sig, p.signature(other, 0))
		assert.NotEqual(t, sig, Image{Secret: "another secret"}.signature(src, 0))
		assert.NotEqual(t, sig, p.signature(src, 1), "an expiring signature differs from one that does not expire")
		mac := hmac.New(sha256.New, []byte(testSecret))
		mac.Write([]byte(src))
		assert.NotEqual(t, base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16]), sig, "the secret is not the key")
		mac = hmac.New(sha256.New, []byte(testSecret))
		mac.Write([]byte("p:" + src))
		assert.NotEqual(t, base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16]), sig, "the secret is not the key")
	})

	t.Run("host names in Unicode and Punycode", func(t *testing.T) {
		for _, tt := range []struct{ remarkURL, stored string }{
			{"https://xn--bcher-kva.example", "https://b%C3%BCcher.example"},
			{"https://bücher.example", "https://xn--bcher-kva.example"},
			{"https://XN--BCHER-KVA.example", "https://bücher.example"},
		} {
			pp := Image{RemarkURL: tt.remarkURL, RoutePath: "/api/v1/img", Secret: testSecret}
			in := `<img src="` + tt.stored + `/api/v1/img?src=` + src + `"/>`
			assert.Contains(t, pp.SignURLs(in), `&amp;sig=`+sig, "%s read under %s", tt.stored, tt.remarkURL)
		}
		pp := Image{RemarkURL: "https://bücher.example", RoutePath: "/api/v1/img", Secret: testSecret}
		in := `<img src="https://bucher.example/api/v1/img?src=` + src + `"/>`
		assert.Equal(t, in, pp.SignURLs(in), "a different name")
	})

	t.Run("ip addresses in other spellings", func(t *testing.T) {
		for _, tt := range []struct{ remarkURL, stored string }{
			{"https://[2001:db8::1]", "https://[2001:db8:0:0:0:0:0:1]"},
			{"https://[2001:DB8::1]:8443", "https://[2001:db8::1]:8443"},
			{"https://192.0.2.1", "https://192.0.2.1:443"},
		} {
			pp := Image{RemarkURL: tt.remarkURL, RoutePath: "/api/v1/img", Secret: testSecret}
			in := `<img src="` + tt.stored + `/api/v1/img?src=` + src + `"/>`
			assert.Contains(t, pp.SignURLs(in), `&amp;sig=`+sig, "%s read under %s", tt.stored, tt.remarkURL)
		}
		pp := Image{RemarkURL: "https://[2001:db8::1]", RoutePath: "/api/v1/img", Secret: testSecret}
		in := `<img src="https://[2001:db8::2]/api/v1/img?src=` + src + `"/>`
		assert.Equal(t, in, pp.SignURLs(in), "another address")
	})

	t.Run("remark url with its default port", func(t *testing.T) {
		withPort := Image{RemarkURL: "https://remark42.example.com:443", RoutePath: "/api/v1/img", Secret: testSecret}
		in := `<img src="https://remark42.example.com/api/v1/img?src=` + src + `"/>`
		assert.Equal(t, signed, withPort.SignURLs(in))
	})

	t.Run("until", func(t *testing.T) {
		until := time.Unix(2000000000, 0)
		in := `<img src="https://remark42.example.com/api/v1/img?src=` + src + `"/>`
		assert.Equal(t, `<img src="https://remark42.example.com/api/v1/img?src=`+src+`&amp;exp=2000000000&amp;sig=`+
			p.signature(src, 2000000000)+`"/>`, p.SignURLsUntil(in, until))
	})
}

func TestImage_HandlerRefusesUnsigned(t *testing.T) {
	var upstream atomic.Int32
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstream.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(gopherPNGBytes())
	}))
	defer httpSrv.Close()
	imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) { return nil, nil }}
	p := Image{ImageService: image.NewService(&imageStore, image.ServiceParams{}), Transport: http.DefaultTransport, Secret: testSecret}
	ts := startProxy(t, p)
	src := base64.URLEncoding.EncodeToString([]byte(httpSrv.URL + "/pic.png"))
	future := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	past := strconv.FormatInt(time.Now().Add(-time.Second).Unix(), 10)

	for _, tt := range []struct {
		name, query string
		header      http.Header
	}{
		{"no signature", "src=" + src, nil},
		{"empty signature", "src=" + src + "&sig=", nil},
		{"forged signature", "src=" + src + "&sig=AAAAAAAAAAAAAAAAAAAAAA", nil},
		{"signature of another secret", "src=" + src + "&sig=" + Image{Secret: "another secret"}.signature(src, 0), nil},
		{"signature of another src", "src=" + src + "&sig=" + p.signature(src+"x", 0), nil},
		{"signature that never expires given an expiry", "src=" + src + "&exp=" + future + "&sig=" + p.signature(src, 0), nil},
		{"expiring signature without its expiry", "src=" + src + "&sig=" + p.signature(src, 2000000000), nil},
		{"expiring signature with another expiry", "src=" + src + "&exp=" + future + "&sig=" + p.signature(src, 2000000000), nil},
		{"expired signature", "src=" + src + "&exp=" + past + "&sig=" + p.signature(src, mustInt(t, past)), nil},
		{"bad expiry", "src=" + src + "&exp=soon&sig=" + p.signature(src, 0), nil},
		{"no signature, matching etag", "src=" + src, http.Header{"If-None-Match": []string{`"` + etagVersionPrefix + src + `"`}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, ts.URL+"/?"+tt.query, http.NoBody)
			require.NoError(t, err)
			maps.Copy(req.Header, tt.header)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			assert.NoError(t, resp.Body.Close())
			assert.Equal(t, http.StatusForbidden, resp.StatusCode)
			assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
			assert.Empty(t, resp.Header.Get("Etag"))
		})
	}
	assert.Zero(t, upstream.Load(), "no refused request reached the image's site")
	assert.Empty(t, imageStore.LoadCalls(), "or the image store")

	t.Run("signed", func(t *testing.T) {
		resp, err := http.Get(ts.URL + "/?src=" + src + "&sig=" + p.signature(src, 0))
		require.NoError(t, err)
		assert.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "max-age=2592000", resp.Header.Get("Cache-Control"))
	})

	t.Run("signed until a time", func(t *testing.T) {
		exp := time.Now().Add(10 * time.Minute).Unix()
		resp, err := http.Get(ts.URL + "/?src=" + src + "&exp=" + strconv.FormatInt(exp, 10) + "&sig=" + p.signature(src, exp))
		require.NoError(t, err)
		assert.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		maxAge := mustInt(t, strings.TrimPrefix(resp.Header.Get("Cache-Control"), "max-age="))
		assert.True(t, maxAge > 0 && maxAge <= 600, "cached no longer than the signature is valid, %d", maxAge)
	})

	t.Run("no secret serves nothing", func(t *testing.T) {
		noSecret := Image{ImageService: p.ImageService, Transport: http.DefaultTransport}
		w := httptest.NewRecorder()
		noSecret.Handler(w, httptest.NewRequest(http.MethodGet, "/?src="+src+"&sig="+Image{}.signature(src, 0), http.NoBody))
		assert.Equal(t, http.StatusForbidden, w.Code)
	})
	assert.Equal(t, int32(2), upstream.Load())
}

func TestImage_checkSignatureExpires(t *testing.T) {
	p := Image{Secret: testSecret}
	src := base64.URLEncoding.EncodeToString([]byte("https://images.example.com/pic.png"))
	synctest.Test(t, func(t *testing.T) {
		exp := time.Now().Add(30 * time.Minute)
		q := url.Values{"src": {src}, expParam: {strconv.FormatInt(exp.Unix(), 10)}, sigParam: {p.signature(src, exp.Unix())}}
		valid, ttl := p.checkSignature(q, time.Now())
		assert.True(t, valid)
		assert.Equal(t, 30*time.Minute, ttl)
		time.Sleep(30*time.Minute - time.Second)
		valid, ttl = p.checkSignature(q, time.Now())
		assert.True(t, valid, "valid until it expires")
		assert.Equal(t, time.Second, ttl)
		time.Sleep(time.Second)
		valid, _ = p.checkSignature(q, time.Now())
		assert.False(t, valid, "invalid once it expired")
	})
}

func mustInt(t *testing.T, s string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(s, 10, 64)
	require.NoError(t, err)
	return n
}
