package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/go-pkgz/auth/v2"
	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/provider"
	"github.com/go-pkgz/auth/v2/token"
	cache "github.com/go-pkgz/lcw/v2"
	log "github.com/go-pkgz/lgr"
	R "github.com/go-pkgz/rest"
	"github.com/go-pkgz/routegroup"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"
	"go.uber.org/goleak"

	"github.com/umputun/remark42/backend/app/internal/testserver"
	"github.com/umputun/remark42/backend/app/migrator"
	"github.com/umputun/remark42/backend/app/notify"
	"github.com/umputun/remark42/backend/app/rest"
	"github.com/umputun/remark42/backend/app/rest/proxy"
	"github.com/umputun/remark42/backend/app/store"
	adminstore "github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
	"github.com/umputun/remark42/backend/app/store/image"
	"github.com/umputun/remark42/backend/app/store/service"
	"github.com/umputun/remark42/backend/app/webassets"
)

// To generate a token, enter one of the tokens here into https://jwt.io, change the secret to one you're using in your test
// ("secret" in case of startupT), and alter the fields you want to be changed.

var devToken = `eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJhdWQiOiJyZW1hcms0MiIsImV4cCI6Mzc4OTE5MTgyMiwianRpIjoicmFuZG9tIGlkIiwiaXNzIjoicmVtYXJrNDIiLCJuYmYiOjE1MjE4ODQyMjIsInVzZXIiOnsibmFtZSI6ImRldmVsb3BlciBvbmUiLCJpZCI6InByb3ZpZGVyMV9kZXYiLCJwaWN0dXJlIjoiaHR0cDovL2V4YW1wbGUuY29tL3BpYy5wbmciLCJpcCI6IjEyNy4wLjAuMSIsImVtYWlsIjoibWVAZXhhbXBsZS5jb20ifX0.dirTS_ahSF6375sdO2iodm2K2UmRTzQNQMFiHuTQCVs`

var dev2Token = `eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJhdWQiOiJyZW1hcms0MiIsImV4cCI6Mzc4OTE5MTgyMiwianRpIjoicmFuZG9tIGlkIiwiaXNzIjoicmVtYXJrNDIiLCJuYmYiOjE1MjE4ODQyMjIsInVzZXIiOnsibmFtZSI6ImRldmVsb3BlciBvbmUiLCJpZCI6InByb3ZpZGVyMV9kZXYyIiwicGljdHVyZSI6Imh0dHA6Ly9leGFtcGxlLmNvbS9waWMucG5nIiwiaXAiOiIxMjcuMC4wLjEiLCJlbWFpbCI6Im1lQGV4YW1wbGUuY29tIn19.qsR_PupfjIq7uw0eAuyGV8nsUoMx9v541c9olnRInRQ`

var anonToken = `eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJhdWQiOiJyZW1hcms0MiIsImV4cCI6Mzc4OTE5MTgyMiwianRpIjoicmFuZG9tIGlkIiwiaXNzIjoicmVtYXJrNDIiLCJuYmYiOjE1MjE4ODQyMjIsInVzZXIiOnsibmFtZSI6ImFub255bW91cyB0ZXN0IHVzZXIiLCJpZCI6ImFub255bW91c190ZXN0X3VzZXIiLCJwaWN0dXJlIjoiaHR0cDovL2V4YW1wbGUuY29tL3BpYy5wbmciLCJpcCI6IjEyNy4wLjAuMSIsImVtYWlsIjoiYW5vbkBleGFtcGxlLmNvbSJ9fQ.gAae2WMxZNZE5ebVboptPEyQ7Nk6EQxciNnGJ_mPOuU`

var emailUserToken = `eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJhdWQiOiJyZW1hcms0MiIsImV4cCI6Mzc4OTE5MTgyMiwianRpIjoicmFuZG9tIGlkIiwiaXNzIjoicmVtYXJrNDIiLCJuYmYiOjE1MjE4ODQyMjIsInVzZXIiOnsibmFtZSI6Imdvb2RAZXhhbXBsZS5jb20gdGVzdCB1c2VyIiwiaWQiOiJlbWFpbF9mNWRmZTlkMmU2YmQ3NWZjNzRlYTVmYWJmMjczYjQ1YjViYWViMTk1IiwicGljdHVyZSI6Imh0dHA6Ly9leGFtcGxlLmNvbS9waWMucG5nIiwiaXAiOiIxMjcuMC4wLjEiLCJlbWFpbCI6Imdvb2RAZXhhbXBsZS5jb20ifX0.vH2HN1JpuXL8okTJq1A-zGHQ-l2ILcwxvDDEmu2zwks`

var devTokenBadAud = `eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJhdWQiOiJyZW1hcms0Ml9iYWQiLCJleHAiOjM3ODkxOTE4MjIsImp0aSI6InJhbmRvbSBpZCIsImlzcyI6InJlbWFyazQyIiwibmJmIjoxNTIxODg0MjIyLCJ1c2VyIjp7Im5hbWUiOiJkZXZlbG9wZXIgb25lIiwiaWQiOiJwcm92aWRlcjFfZGV2IiwicGljdHVyZSI6Imh0dHA6Ly9leGFtcGxlLmNvbS9waWMucG5nIiwiaXAiOiIxMjcuMC4wLjEiLCJlbWFpbCI6Im1lQGV4YW1wbGUuY29tIn19.X-lvnHvBz6VfEbVV4f-bjcZuLY5pYtvEansk_TQMrX8`

var adminUmputunToken = `eyJhbGciOiJIUzI1NiJ9.eyJhdWQiOiJyZW1hcms0MiIsImV4cCI6MTk1NDU5Nzk4MCwianRpIjoiOTdhMmUwYWM0ZGM3ZDVmNjkyNmQ1ZTg2MjBhY2VmOWE0MGMwIiwiaWF0IjoxNDU0NTk3NjgwLCJpc3MiOiJyZW1hcms0MiIsInVzZXIiOnsibmFtZSI6IlVtcHV0dW4iLCJpZCI6ImdpdGh1Yl9lZjBmNzA2YTciLCJwaWN0dXJlIjoiaHR0cHM6Ly9yZW1hcms0Mi5yYWRpby10LmNvbS9hcGkvdjEvYXZhdGFyL2NiNDJmZjQ5M2FkZTY5NmQ4OGEzYTU5MGYxMzZhZTllMzRkZTdjMWIuaW1hZ2UiLCJhdHRycyI6eyJhZG1pbiI6dHJ1ZSwiYmxvY2tlZCI6ZmFsc2V9fX0.dZiOjWHguo9f42XCMooMcv4EmYFzifl_-LEvPZHCtks`

func TestRest_FileServer(t *testing.T) {
	ts, srv := startupT(t)

	testHTMLName := "test-remark.html"
	err := os.WriteFile(filepath.Join(srv.WebRoot, testHTMLName), []byte("some html"), 0o600)
	assert.NoError(t, err)

	body, code := get(t, ts.URL+"/web/"+testHTMLName)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "some html", body)
}

// TestRest_FileServerStaticAssets covers the static file server behaviors that are
// sensitive to the router: the bare /web -> /web/ redirect, cache headers applied to
// served assets, 404 for missing files, and the directory-listing block.
func TestRest_FileServerStaticAssets(t *testing.T) {
	ts, srv := startupT(t)

	require.NoError(t, os.WriteFile(srv.WebRoot+"/asset-test.html", []byte("static body"), 0o600))
	require.NoError(t, os.MkdirAll(srv.WebRoot+"/subdir-test", 0o700))
	defer func() {
		_ = os.Remove(srv.WebRoot + "/asset-test.html")
		_ = os.RemoveAll(srv.WebRoot + "/subdir-test")
	}()

	noRedirect := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer noRedirect.CloseIdleConnections()

	t.Run("bare /web redirects to /web/", func(t *testing.T) {
		resp, err := noRedirect.Get(ts.URL + "/web")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusMovedPermanently, resp.StatusCode)
		assert.Equal(t, "/web/", resp.Header.Get("Location"))
	})

	t.Run("serves an existing asset with cache headers", func(t *testing.T) {
		resp, err := noRedirect.Get(ts.URL + "/web/asset-test.html")
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "static body", string(body))
		assert.NotEmpty(t, resp.Header.Get("Etag"), "cacheControl must set an Etag on served assets")
		assert.Contains(t, resp.Header.Get("Cache-Control"), "max-age", "cacheControl must set max-age on served assets")
	})

	t.Run("missing asset returns 404", func(t *testing.T) {
		_, code := get(t, ts.URL+"/web/does-not-exist.html")
		assert.Equal(t, http.StatusNotFound, code)
	})

	t.Run("directory listing is blocked", func(t *testing.T) {
		resp, err := noRedirect.Get(ts.URL + "/web/subdir-test/")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, "directory listings must be blocked")
	})
}

// TestRest_FileServerBackendAssets covers the assets embedded in the binary and the rule that a
// name the frontend build provides is served from there instead. WebRoot is a fresh empty
// directory so the frontend side is known, rather than the shared temp dir startupT defaults to.
func TestRest_FileServerBackendAssets(t *testing.T) {
	ts, srv := startupT(t, func(srv *Rest) { srv.WebRoot = t.TempDir() })

	t.Run("serves every embedded asset byte for byte", func(t *testing.T) {
		for _, name := range []string{"privacy.html", "markdown-help.html", "400x400.jpeg"} {
			t.Run(name, func(t *testing.T) {
				want, err := fs.ReadFile(webassets.FS, name)
				require.NoError(t, err)

				body, code := get(t, ts.URL+"/web/"+name)
				assert.Equal(t, http.StatusOK, code)
				assert.Equal(t, string(want), body, "the bytes must come from the embedded assets")
			})
		}
	})

	t.Run("serves the image with its own content type", func(t *testing.T) {
		resp, err := http.Get(ts.URL + "/web/400x400.jpeg")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "image/jpeg", resp.Header.Get("Content-Type"))
	})

	t.Run("head is served", func(t *testing.T) {
		resp, err := http.Head(ts.URL + "/web/privacy.html")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})

	t.Run("frontend output wins over the embedded copy", func(t *testing.T) {
		require.NoError(t, os.WriteFile(srv.WebRoot+"/privacy.html", []byte("operator's own policy"), 0o600))
		t.Cleanup(func() { _ = os.Remove(srv.WebRoot + "/privacy.html") })

		body, code := get(t, ts.URL+"/web/privacy.html")
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, "operator's own policy", body)
	})

	t.Run("traversal out of the asset root is refused", func(t *testing.T) {
		for _, p := range []string{"/web/../../etc/passwd", "/web/..%2f..%2fetc%2fpasswd", "/web/%2e%2e/%2e%2e/etc/passwd"} {
			t.Run(p, func(t *testing.T) {
				body, code := get(t, ts.URL+p)
				assert.NotContains(t, body, "root:", "must never serve a file outside the served roots")
				assert.NotEqual(t, http.StatusInternalServerError, code, "a rejected name must not surface as 500")
			})
		}
	})

	t.Run("missing in both still returns 404", func(t *testing.T) {
		_, code := get(t, ts.URL+"/web/neither-source-has-this.html")
		assert.Equal(t, http.StatusNotFound, code)
	})
}

// TestRest_FileServerEmbeddedFrontend covers the branch taken when no web root exists on disk,
// which is how the released binary runs. The frontend stands in for the copy embedded at
// app/cmd/web, so a name it provides and a name only the assets provide are both exercised.
func TestRest_FileServerEmbeddedFrontend(t *testing.T) {
	frontend := fstest.MapFS{"index.html": {Data: []byte("embedded frontend index")}}
	router := routegroup.New(http.NewServeMux())
	addFileServer(router, frontend, filepath.Join(t.TempDir(), "absent"), "test-version", "https://remark.example.com", "")

	ts := httptest.NewServer(router)
	defer ts.Close()

	t.Run("serves the embedded frontend", func(t *testing.T) {
		body, code := get(t, ts.URL+"/web/index.html")
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, "embedded frontend index", body)
	})

	for _, name := range []string{"privacy.html", "markdown-help.html", "400x400.jpeg", "emoji.json"} {
		t.Run("falls back to "+name, func(t *testing.T) {
			want, err := fs.ReadFile(webassets.FS, name)
			require.NoError(t, err)

			body, code := get(t, ts.URL+"/web/"+name)
			assert.Equal(t, http.StatusOK, code)
			assert.Equal(t, string(want), body)
		})
	}

	t.Run("a name neither source has is missing", func(t *testing.T) {
		_, code := get(t, ts.URL+"/web/nothing-here.html")
		assert.Equal(t, http.StatusNotFound, code)
	})

	t.Run("a name the operating system rejects is missing, not an error", func(t *testing.T) {
		_, code := get(t, ts.URL+"/web/a%00b.html")
		assert.Equal(t, http.StatusNotFound, code)
	})
}

// TestRest_FileServerDemoPageFromAssets covers a frontend build with no index.html, which is what
// the bundler emits now that the demo page is a plain file among the assets: /web and /web/ have
// to answer with that page, from a web root on disk and from the embedded frontend alike.
func TestRest_FileServerDemoPageFromAssets(t *testing.T) {
	want, err := fs.ReadFile(webassets.FS, "index.html")
	require.NoError(t, err)
	require.Contains(t, string(want), `id="remark42"`)

	onDisk := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(onDisk, "iframe.html"), []byte("widget document"), 0o600))

	tbl := []struct {
		name     string
		frontend fs.FS
		webRoot  string
	}{
		{"embedded frontend", fstest.MapFS{"iframe.html": {Data: []byte("widget document")}}, filepath.Join(t.TempDir(), "absent")},
		{"web root on disk", fstest.MapFS{}, onDisk},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			router := routegroup.New(http.NewServeMux())
			addFileServer(router, tt.frontend, tt.webRoot, "test-version", "https://remark.example.com", "")
			ts := httptest.NewServer(router)
			defer ts.Close()

			for _, path := range []string{"/web", "/web/", "/web/index.html"} {
				body, code := get(t, ts.URL+path)
				assert.Equal(t, http.StatusOK, code, path)
				assert.Equal(t, string(want), body, path)
			}

			body, code := get(t, ts.URL+"/web/iframe.html")
			assert.Equal(t, http.StatusOK, code)
			assert.Equal(t, "widget document", body, "a frontend file of an embedded name still comes first")
		})
	}
}

// TestRest_FileServerRoutesEmbedded drives the whole router the released binary runs: no web root
// on disk, and the frontend read from WebFS. It is what pins the web/ prefix routes() strips, which
// a test calling addFileServer directly cannot see.
func TestRest_FileServerRoutesEmbedded(t *testing.T) {
	frontend := fstest.MapFS{
		"web/index.html":  {Data: []byte("embedded index")},
		"web/iframe.html": {Data: []byte("embedded iframe")},
		"web/remark.mjs":  {Data: []byte("embedded bundle")},
	}
	ts, _ := startupT(t, func(srv *Rest) {
		srv.WebRoot = filepath.Join(t.TempDir(), "absent")
		srv.WebFS = frontend
	})

	t.Run("serves the frontend from under the web prefix", func(t *testing.T) {
		for name, want := range map[string]string{
			"index.html":  "embedded index",
			"iframe.html": "embedded iframe",
			"remark.mjs":  "embedded bundle",
		} {
			t.Run(name, func(t *testing.T) {
				body, code := get(t, ts.URL+"/web/"+name)
				assert.Equal(t, http.StatusOK, code)
				assert.Equal(t, want, body)
			})
		}
	})

	t.Run("the prefix is stripped rather than exposed", func(t *testing.T) {
		_, code := get(t, ts.URL+"/web/web/index.html")
		assert.Equal(t, http.StatusNotFound, code, "the web/ prefix must not be reachable as a path")
	})

	t.Run("the embedded assets still answer alongside it", func(t *testing.T) {
		want, err := fs.ReadFile(webassets.FS, "privacy.html")
		require.NoError(t, err)

		body, code := get(t, ts.URL+"/web/privacy.html")
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, string(want), body)
	})
}

// refusingSubFS is an fs.FS whose Sub refuses, which is the only way fs.Sub returns a nil
// filesystem. routes() has to survive it, since a nil frontend would panic on the first request.
type refusingSubFS struct{}

func (refusingSubFS) Open(name string) (fs.File, error) {
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}
func (refusingSubFS) Sub(string) (fs.FS, error) { return nil, errors.New("refused") }

// TestRest_FileServerFrontendSourceRefused covers the branch where the frontend source cannot be
// sub-rooted: /web must keep serving the embedded assets rather than panicking.
func TestRest_FileServerFrontendSourceRefused(t *testing.T) {
	ts, _ := startupT(t, func(srv *Rest) {
		srv.WebRoot = filepath.Join(t.TempDir(), "absent")
		srv.WebFS = refusingSubFS{}
	})

	t.Run("the embedded assets still serve", func(t *testing.T) {
		want, err := fs.ReadFile(webassets.FS, "privacy.html")
		require.NoError(t, err)

		body, code := get(t, ts.URL+"/web/privacy.html")
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, string(want), body)
	})

	t.Run("a frontend name is missing rather than fatal", func(t *testing.T) {
		// a bundle: only the frontend build supplies it, so with that source refused nothing answers
		_, code := get(t, ts.URL+"/web/remark.mjs")
		assert.Equal(t, http.StatusNotFound, code)
	})
}

// TestRest_RejectHeadOnDestructiveGET verifies that HEAD is blocked on the state-mutating
// GET routes (which stdlib http.ServeMux would otherwise route to the GET handler) while
// still being served for safe, read-only routes.
func TestRest_RejectHeadOnDestructiveGET(t *testing.T) {
	ts, _ := startupT(t)

	client := http.Client{}
	defer client.CloseIdleConnections()

	t.Run("HEAD is rejected on a destructive GET route", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodHead, ts.URL+"/api/v1/admin/deleteme?site=remark42", http.NoBody)
		require.NoError(t, err)
		req.SetBasicAuth("admin", "password")
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode, "HEAD must not reach a state-mutating GET handler")
		assert.Equal(t, "GET", resp.Header.Get("Allow"), "405 must carry an Allow header")
	})

	t.Run("HEAD is rejected on the email unsubscribe route", func(t *testing.T) {
		// emailUnsubscribeCtrl deletes the user's email subscription on GET, so HEAD (which
		// ServeMux would route to the GET handler) must be rejected before it runs
		resp, err := client.Head(ts.URL + "/email/unsubscribe.html?site=remark42")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode, "HEAD must not reach the email-unsubscribe handler")
		assert.Equal(t, "GET, POST", resp.Header.Get("Allow"), "Allow must list every method the resource supports")
	})

	t.Run("HEAD still works on a safe read-only route", func(t *testing.T) {
		resp, err := client.Head(ts.URL + "/api/v1/config?site=remark42")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode, "HEAD must still be served for safe read-only routes")
	})

	t.Run("wrong method on a known route returns 405 with Allow", func(t *testing.T) {
		// method-in-pattern is new under ServeMux; a wrong method on a known route must
		// still yield 405 with the allowed methods advertised
		resp, err := client.Post(ts.URL+"/api/v1/config?site=remark42", "application/json", http.NoBody)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
		assert.Contains(t, resp.Header.Get("Allow"), "GET", "405 must advertise the allowed methods")
	})
}

// TestRest_AuthEndpointsHaveOnePath checks that the auth handler answers each of its endpoints
// under one path only, sign-out also under each registered provider's. The limiter of the auth routes and validEmailAuth both go by the path
func TestRest_AuthEndpointsHaveOnePath(t *testing.T) {
	ts, _ := startupT(t)

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	get := func(path string) int {
		t.Helper()
		resp, err := client.Get(ts.URL + path)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}

	// startupT registers "email" as a provider that signs in anyone with a user name and a password
	const login = "/email/login?user=someone&passwd=password&aud=remark42"
	assert.Equal(t, http.StatusOK, get("/auth"+login), "the sign-in under its own path")
	assert.Equal(t, http.StatusOK, get("/auth/status"))

	for _, path := range []string{
		"/auth/x" + login, "/auth/1/2" + login, "/auth/x%2Femail/login?user=someone&passwd=password&aud=remark42",
		"/auth/email/login/?user=someone&passwd=password&aud=remark42", "/auth/nobody" + strings.TrimPrefix(login, "/email"),
		"/auth/x/status", "/auth/x/user", "/auth/x/list", "/auth/x/logout",
		"/auth/email/status", "/auth/email/user", "/auth/email/list",
	} {
		assert.Equal(t, http.StatusNotFound, get(path), path)
	}
}

// TestRest_AuthStatusTakesAWidgetPerRequest checks the limits of the auth routes from one reader:
// the session probe, which every comment widget on a page makes as it loads, takes 20 requests at
// once, while a sign-in is still refused past its 2. The probes come first and the sign-ins after,
// so the probes must not use up what the sign-ins are allowed either
func TestRest_AuthStatusTakesAWidgetPerRequest(t *testing.T) {
	ts, _ := startupT(t)

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	// the limiter announces its rate on every answer it lets through
	limits := map[string]string{}
	get := func(path string) int {
		t.Helper()
		resp, err := client.Get(ts.URL + path)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		limits[strings.SplitN(path, "?", 2)[0]] = resp.Header.Get("X-Rate-Limit-Limit")
		return resp.StatusCode
	}

	// a full bucket takes its whole burst at once, however long the requests take
	for i := range 20 {
		require.Equal(t, http.StatusOK, get("/auth/status"), "status request %d of 20", i+1)
	}
	assert.Equal(t, "20.00", limits["/auth/status"], "the status probe is not limited to 20 a second")

	// the sign-in bucket holds two and refills twice a second, so the first two pass. The next five
	// are sent together, so they reach the limiter at once however long each sign-in takes; all of
	// them would pass only if their arrivals spread over a second and a half
	const login = "/auth/email/login?user=someone&passwd=password&aud=remark42"
	assert.Equal(t, http.StatusOK, get(login), "the first sign-in, after the status requests")
	assert.Equal(t, http.StatusOK, get(login), "the second sign-in")
	codes := make([]int, 5)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			resp, err := client.Get(ts.URL + login)
			if !assert.NoError(t, err) {
				return
			}
			assert.NoError(t, resp.Body.Close())
			codes[i] = resp.StatusCode
		})
	}
	wg.Wait()
	refused := 0
	for _, code := range codes {
		if code == http.StatusTooManyRequests {
			refused++
		}
	}
	assert.Positive(t, refused, "sign-in past its allowance of 2 a second was not refused: %v", codes)
	assert.Equal(t, "2.00", limits["/auth/email/login"], "sign-in is not limited to 2 a second")
}

// TestRest_WidgetLoadRoutesTakeTwentyAtOnce checks the limits of the routes every comment widget
// calls as it loads, at the open routes' production limit of 10: the configuration, the thread
// and, for a signed-in reader, the reader each take 20 requests from one client at once, while
// the other routes in their groups keep their limit of 10
func TestRest_WidgetLoadRoutesTakeTwentyAtOnce(t *testing.T) {
	ts, _ := startupT(t, func(srv *Rest) { srv.openRouteLimiter = openRouteLimiter })

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	// the limiter announces its rate on every answer it lets through
	get := func(path string) (status int, limit string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, ts.URL+path, http.NoBody)
		require.NoError(t, err)
		req.Header.Set("X-JWT", devToken)
		resp, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, resp.Header.Get("X-Rate-Limit-Limit")
	}

	// a full bucket takes its whole burst at once, however long the requests take
	for _, path := range []string{
		"/api/v1/config?site=remark42", "/api/v1/find?site=remark42&url=https://radio-t.com/blah", "/api/v1/user?site=remark42",
	} {
		for i := range 20 {
			status, limit := get(path)
			require.Equal(t, http.StatusOK, status, "%s request %d of 20", path, i+1)
			require.Equal(t, "20.00", limit, path)
		}
	}

	// the other routes of both groups keep their limit, which the header names whatever the timing
	for _, path := range []string{"/api/v1/count?site=remark42&url=https://radio-t.com/blah", "/api/v1/email?site=remark42"} {
		_, limit := get(path)
		assert.Equal(t, "10.00", limit, path)
	}
}

// regression: a browser holding cached admin basic credentials replayed them for a cross-site page
func TestRest_CrossSiteBasicAuthRejected(t *testing.T) {
	ts, _ := startupT(t)

	client := http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()

	comment := `{"text": "test", "locator": {"url": "https://radio-t.com/blah1", "site": "remark42"}}`
	cases := []struct {
		name      string
		method    string
		path      string
		body      string
		fetchSite string
		origin    string
		want      int
	}{
		{name: "admin read without browser signals", method: "GET", path: "/api/v1/admin/blocked?site=remark42", want: http.StatusOK},
		{name: "admin read from own origin", method: "GET", path: "/api/v1/admin/blocked?site=remark42", origin: "https://demo.remark42.com", want: http.StatusOK},
		{name: "admin read from foreign origin", method: "GET", path: "/api/v1/admin/blocked?site=remark42", origin: "https://evil.example", want: http.StatusForbidden},
		{name: "comment post without browser signals", method: "POST", path: "/api/v1/comment", body: comment, want: http.StatusCreated},
		{name: "comment post marked cross-site", method: "POST", path: "/api/v1/comment", body: comment, fetchSite: "cross-site", want: http.StatusForbidden},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req, err := http.NewRequest(c.method, ts.URL+c.path, strings.NewReader(c.body))
			require.NoError(t, err)
			req.SetBasicAuth("admin", "password")
			if c.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", c.fetchSite)
			}
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			resp, err := client.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, c.want, resp.StatusCode)
		})
	}
}

// regression: the request log wrote the email address of every email login and subscription in plain text
func TestRest_RequestLogHidesEmail(t *testing.T) {
	logs := captureLog(t)
	ts, _ := startupT(t) // routes() picks up the logger set above

	client := http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()

	const address, addressEscaped = "secret.person+tag@example.com", "secret.person%2Btag%40example.com"
	jwtPrefix := devToken[:40] // the payload of devToken holds an email address too
	cases := []struct {
		name, method, path, body string
		status                   int
		want                     string // what the request's log line must show in place of the hidden value
	}{
		{name: "email login", method: "GET", path: "/auth/email/login?site=remark42&user=someone&address=" + addressEscaped,
			status: http.StatusOK, want: "address=********"},
		{name: "mistyped email login rejected", method: "GET",
			path:   "/auth/email/login?site=remark42&user=someone&address=secret.person%40%40example.com",
			status: http.StatusForbidden, want: "address=********"},
		{name: "email subscribe", method: "POST", path: "/api/v1/email/subscribe?site=remark42",
			body: `{"site":"remark42","address":"` + address + `"}`, status: http.StatusOK, want: `"address":"********"`},
		{name: "email subscribe, old query param", method: "POST",
			path: "/api/v1/email/subscribe?site=remark42&address=" + addressEscaped, status: http.StatusOK, want: "address=********"},
		{name: "email confirm, token in body", method: "POST", path: "/api/v1/email/confirm?site=remark42",
			body: `{"site":"remark42","token":"` + devToken + `"}`, status: http.StatusBadRequest, want: `"token":"********"`},
		{name: "email confirm, token in query", method: "POST", path: "/api/v1/email/confirm?site=remark42&tkn=" + devToken,
			status: http.StatusBadRequest, want: "tkn=********"},
		// the auth library does not read a token from the query, and the log masks it there
		{name: "session token in query", method: "GET", path: "/api/v1/config?site=remark42&jwt=" + devToken,
			status: http.StatusOK, want: "/api/v1/config?site=remark42&jwt=******** - "},
		{name: "session token in query, broken escape", method: "GET",
			path:   "/api/v1/config?site=remark42&jwt=" + strings.ReplaceAll(devToken, ".", "%2E") + "&x=%",
			status: http.StatusOK, want: "/api/v1/config?site=remark42&jwt=********&x=% - "},
		{name: "comment keeps mentions and urls", method: "POST", path: "/api/v1/comment?site=remark42",
			body:   `{"text":"thanks @umputun","locator":{"url":"https://radio-t.com/@handle/blah1","site":"remark42"}}`,
			status: http.StatusCreated,
			want:   `{"text":"thanks @umputun","locator":{"url":"https://radio-t.com/@handle/blah1","site":"remark42"}}`},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req, err := http.NewRequest(c.method, ts.URL+c.path, strings.NewReader(c.body))
			require.NoError(t, err)
			req.Header.Set("X-JWT", devToken)
			req.Header.Set("X-Request-ID", c.name) // the logger appends it, so the line can be told apart
			resp, err := client.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, c.status, resp.StatusCode) // a rate-limited request would skip the handlers that log

			// the line is written after the response is sent
			require.EventuallyWithT(t, func(ct *assert.CollectT) {
				var line string
				for l := range strings.Lines(logs.String()) {
					if strings.Contains(l, " - "+c.name) {
						line = l
					}
				}
				assert.Contains(ct, line, c.want)
			}, waitTimeout, pollInterval)
		})
	}

	// error lines (SendErrorJSON) print the url too, so the whole log is checked, not only the request lines
	assert.NotContains(t, logs.String(), "secret.person")
	assert.NotContains(t, logs.String(), jwtPrefix)
}

// lockedBuffer is a log destination safe for the handlers writing to it concurrently
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestRest_AvatarMounts verifies both avatar mounts (root /avatar/ and /api/v1/avatar/)
// still route to the avatar handler after the chi Mount -> ServeMux Handle rewiring,
// rather than falling through to a router 404.
func TestRest_AvatarMounts(t *testing.T) {
	ts, _ := startupT(t)

	for _, path := range []string{"/api/v1/avatar/nonexistent.image", "/avatar/nonexistent.image"} {
		t.Run(path, func(t *testing.T) {
			body, code := get(t, ts.URL+path)
			// the avatar handler responds (403 "can't load avatar"), not a router 404
			assert.Equal(t, http.StatusForbidden, code, "avatar mount must reach the avatar handler")
			assert.Contains(t, body, "can't load avatar", "request must reach the avatar handler, not a routing 404")
		})
	}
}

func TestRest_StalledClientCut(t *testing.T) {
	const timeout = 100 * time.Millisecond
	ts, srv := startupT(t, func(srv *Rest) { srv.writeStallTimeout = timeout })
	// larger than the socket buffers on both ends, so the server blocks on a client that reads nothing
	size := 32 * 1024 * 1024
	require.NoError(t, os.WriteFile(filepath.Join(srv.WebRoot, "big.bin"), make([]byte, size), 0o600))

	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.Write([]byte("GET /web/big.bin HTTP/1.1\r\nHost: test\r\nConnection: close\r\n\r\n"))
	require.NoError(t, err)

	// once the response starts, the server fills the socket buffers within milliseconds and blocks; stay silent ten
	// timeouts long from there, then take what it sent before it gave up. There is no condition to wait on: nothing
	// shows the cut on this end before reading, and reading is what the server is waiting for
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(waitTimeout)))
	br := bufio.NewReader(conn)
	_, err = br.Peek(1)
	require.NoError(t, err, "the response starts")
	time.Sleep(10 * timeout)
	resp, err := http.ReadResponse(br, nil)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, int64(size), resp.ContentLength, "the file is sent")
	n, _ := io.Copy(io.Discard, resp.Body)
	assert.Less(t, n, int64(size), "the server cut the response instead of waiting for the client")
}

// a handler that leaves the body of its request unread, and a client that never sends it: the server reads the rest of
// the body before the headers leave, which counts as a stalled response
func TestRest_WithheldBodyCut(t *testing.T) {
	const size = 64 * 1024 // past the 2 KB the server buffers, so the headers leave while the handler still runs
	const post = "POST / HTTP/1.1\r\nHost: test\r\n"
	handler := (&Rest{}).stallLimit()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, size))
	}))

	// a body is declared and never sent, on a connection the client keeps open
	for name, req := range map[string]string{
		"content length": post + "Content-Length: 10\r\n\r\n",
		"chunked":        post + "Transfer-Encoding: chunked\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				_, err := io.ReadAll(sendRaw(t, handler, req))
				assert.NoError(t, err, "the server closes the connection instead of waiting for the body")
				assert.Equal(t, writeStallTimeout, time.Since(start))
			})
		})
	}

	t.Run("body sent", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			br := bufio.NewReader(sendRaw(t, handler, post+"Content-Length: 10\r\n\r\n0123456789"+post+"Content-Length: 0\r\n\r\n"))
			for i := range 2 {
				resp, err := http.ReadResponse(br, nil)
				require.NoError(t, err, "response %d", i)
				require.Equal(t, http.StatusOK, resp.StatusCode)
				n, err := io.Copy(io.Discard, resp.Body)
				require.NoError(t, err)
				assert.Equal(t, int64(size), n, "the response is sent in full, response %d", i)
				assert.False(t, resp.Close, "the connection is kept, response %d", i)
				resp.Body.Close()
			}
		})
	})
}

// sendRaw sends req as it is written to a server of its own with the handler, over Go's in-memory network, and returns
// the connection. For a synctest bubble, where a wait takes no time and lasts exactly as long as the server lets it
func sendRaw(t *testing.T, handler http.Handler, req string) net.Conn {
	t.Helper()
	ts := httptest.NewTestServer(t, handler)
	conn, err := ts.Client().Transport.(*http.Transport).DialContext(t.Context(), "tcp", "example.com:80")
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(time.Hour))) // a server that never answers fails the test
	_, err = conn.Write([]byte(req))
	require.NoError(t, err)
	return conn
}

func TestRest_Shutdown(t *testing.T) {
	srv := Rest{Authenticator: &auth.Service{}, ImageProxy: &proxy.Image{}}
	port := testserver.UnusedPort(t)
	done := make(chan bool)

	// without waiting for channel close at the end goroutine will stay alive after test finish
	// which would create data race with next test
	go func() {
		srv.Run("127.0.0.1", port)
		close(done)
	}()

	defer srv.Shutdown() // a failed readiness wait must not leave srv.Run behind for goleak
	waitForServerStart(t, port)
	srv.Shutdown()

	select {
	case <-done:
	case <-time.After(serverStopTimeout):
		t.Fatal("rest server did not stop after Shutdown")
	}
}

// a handler still running when the servers report a clean drain is waited for: an http/2 handler can outlive
// its connection. Here no server runs at all, which drains at once, and the handler is tracked directly
func TestRest_ShutdownWaitsAfterCleanDrain(t *testing.T) {
	srv := &Rest{requestStopWait: time.Hour}
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	h := srv.requests.track(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	}))
	go func() {
		defer close(finished)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", http.NoBody))
	}()
	<-started

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		srv.Shutdown()
	}()
	require.Eventually(t, func() bool {
		buf := make([]byte, 8<<20)
		return strings.Contains(string(buf[:runtime.Stack(buf, true)]), "(*inflight).wait")
	}, waitTimeout, pollInterval, "Shutdown does not wait for the handler after a clean drain")
	select {
	case <-shutdownDone:
		t.Fatal("Shutdown returned while the handler was still running")
	default:
	}
	close(release)
	<-finished
	select {
	case <-shutdownDone:
	case <-time.After(serverStopTimeout):
		t.Fatal("Shutdown did not return after the handler ended")
	}
}

// a handler behind R.Timeout keeps running on its own goroutine after its request is canceled, while the
// middleware returns at once; Shutdown waits for that handler too, as it may be writing to a store
func TestRest_ShutdownWaitsForHandlerBehindTimeout(t *testing.T) {
	srv := &Rest{requestStopWait: time.Hour}
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	h := srv.requests.track(srv.timeout(time.Hour)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release // a store call that does not check the request's context
	})))
	ctx, cancel := context.WithCancel(t.Context())
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	go func() {
		defer close(finished)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody))
	}()
	<-started
	cancel()
	<-finished // the middleware returned; the handler behind it still runs

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		srv.Shutdown()
	}()
	require.Eventually(t, func() bool {
		buf := make([]byte, 8<<20)
		return strings.Contains(string(buf[:runtime.Stack(buf, true)]), "(*inflight).wait")
	}, waitTimeout, pollInterval, "Shutdown does not wait for the handler behind R.Timeout")
	close(release)
	select {
	case <-shutdownDone:
	case <-time.After(serverStopTimeout):
		t.Fatal("Shutdown did not return after the handler ended")
	}
}

// a request that reaches the handler after Shutdown has waited for the others is refused, so it cannot use a
// store that is being closed
func TestRest_ShutdownRefusesLateRequests(t *testing.T) {
	srv := &Rest{requestStopWait: time.Millisecond}
	called := false
	h := srv.requests.track(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	srv.Shutdown()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", http.NoBody))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.False(t, called, "a request after Shutdown reached the handler")
}

// an http/1 request whose body the handler leaves unread is not canceled by closing its connection, as the
// server does not read from it; Shutdown cancels it through the base context of its requests
func TestRest_ShutdownCancelsRequestWithUnreadBody(t *testing.T) {
	started, canceled := make(chan struct{}), make(chan struct{})
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-time.After(serverStopTimeout):
		}
	})
	srv := &Rest{requestStopWait: time.Hour}
	srv.httpServer = srv.makeHTTPServer("127.0.0.1", 0, handler)
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.httpServer.Serve(ln)
	}()
	defer func() { <-served }()
	defer srv.httpServer.Close()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", ln.Addr().String())
	require.NoError(t, err)
	defer conn.Close()
	body := strings.Repeat("x", 1<<20)
	_, err = fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\n\r\n%s", len(body), body[:1<<10])
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(waitTimeout):
		t.Fatal("the request did not start")
	}

	srv.Shutdown()
	select {
	case <-canceled:
	default:
		t.Fatal("Shutdown returned and the request with an unread body was not canceled")
	}
}

// TestRest_ShutdownWaitsForCanceledRequests checks that a request still running when the drain deadline passes
// has its context canceled, and that Shutdown returns once the request ends, or after requestStopWait for one
// that keeps running
func TestRest_ShutdownWaitsForCanceledRequests(t *testing.T) {
	for _, tc := range []struct {
		name string
		ends bool // the request ends once released after its cancel; otherwise only after Shutdown returns
	}{{name: "request ends after its cancel", ends: true}, {name: "request keeps running", ends: false}} {
		t.Run(tc.name, func(t *testing.T) {
			started, canceled, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(finished)
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				close(started)
				<-r.Context().Done()
				close(canceled)
				<-release
			})
			srv := &Rest{requestStopWait: time.Hour}
			if !tc.ends {
				srv.requestStopWait = time.Millisecond
			}
			srv.httpServer = srv.makeHTTPServer("127.0.0.1", 0, handler)
			lc := net.ListenConfig{}
			ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(t, err)
			served := make(chan struct{})
			go func() {
				defer close(served)
				_ = srv.httpServer.Serve(ln)
			}()
			clientDone := make(chan struct{})
			go func() {
				defer close(clientDone)
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ln.Addr().String(), http.NoBody)
				if err != nil {
					return
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body) // until Shutdown closes the connection
				_ = resp.Body.Close()
			}()
			defer func() {
				<-served
				<-clientDone
			}()
			defer srv.httpServer.Close() // a failed wait below must not leave the server behind for goleak
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			select {
			case <-started:
			case <-time.After(waitTimeout):
				t.Fatal("the request did not start")
			}

			shutdownDone := make(chan struct{})
			go func() {
				defer close(shutdownDone)
				srv.Shutdown()
			}()
			select {
			case <-canceled:
			case <-time.After(waitTimeout):
				t.Fatal("the request was not canceled after the drain deadline")
			}

			if tc.ends {
				require.Eventually(t, func() bool {
					buf := make([]byte, 8<<20)
					return strings.Contains(string(buf[:runtime.Stack(buf, true)]), "(*inflight).wait")
				}, waitTimeout, pollInterval, "Shutdown does not wait for the canceled request")
				close(release)
			}
			select {
			case <-shutdownDone:
			case <-time.After(serverStopTimeout):
				t.Fatal("Shutdown did not return")
			}
			select {
			case <-finished:
				assert.True(t, tc.ends, "Shutdown waits for the request only up to requestStopWait")
			default:
				assert.False(t, tc.ends, "Shutdown returned before the canceled request ended")
			}
		})
	}
}

func TestRest_filterComments(t *testing.T) {
	user := store.User{ID: "user1", Name: "user name 1"}
	c1 := store.Comment{User: user, Text: "test test #1", Locator: store.Locator{SiteID: "radio-t",
		URL: "https://radio-t.com/blah1"}, Timestamp: time.Date(2018, 5, 27, 1, 14, 10, 0, time.Local)}
	c2 := store.Comment{User: user, Text: "test test #2", ParentID: "p1", Locator: store.Locator{SiteID: "radio-t",
		URL: "https://radio-t.com/blah1"}, Timestamp: time.Date(2018, 5, 27, 1, 14, 20, 0, time.Local)}
	c3 := store.Comment{User: user, Text: "test test #3", ParentID: "p1", Locator: store.Locator{SiteID: "radio-t",
		URL: "https://radio-t.com/blah1"}, Timestamp: time.Date(2018, 5, 27, 1, 14, 25, 0, time.Local)}

	r := filterComments([]store.Comment{c1, c2, c3}, func(c store.Comment) bool {
		return c.Text == "test test #1" || c.Text == "test test #3"
	})
	assert.Equal(t, 2, len(r), "one comment filtered")
}

func TestRest_RunStaticSSLMode(t *testing.T) {
	sslPort := testserver.UnusedPort(t)
	srv := Rest{
		Authenticator: auth.NewService(auth.Opts{
			AvatarStore:       avatar.NewLocalFS(t.TempDir()),
			AvatarResizeLimit: 300,
		}),

		ImageProxy: &proxy.Image{},
		SSLConfig: SSLConfig{
			SSLMode: Static,
			Port:    sslPort,
			Key:     "../../cmd/testdata/key.pem",
			Cert:    "../../cmd/testdata/cert.pem",
		},
		RemarkURL: fmt.Sprintf("https://localhost:%d", sslPort),
	}

	port := testserver.UnusedPort(t)
	var server sync.WaitGroup
	server.Go(func() { srv.Run("", port) })
	defer server.Wait()
	defer srv.Shutdown()
	waitForServerStart(t, sslPort, port)

	client := http.Client{
		// prevent http redirect
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},

		// allow self-signed certificate
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	defer client.CloseIdleConnections()

	resp, err := client.Get(fmt.Sprintf("http://localhost:%d/blah?param=1", port))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)
	assert.Equal(t, fmt.Sprintf("https://localhost:%d/blah?param=1", sslPort), resp.Header.Get("Location"))

	resp, err = client.Get(fmt.Sprintf("https://localhost:%d/ping", sslPort))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "pong", string(body))
}

func TestRest_RunAutocertModeHTTPOnly(t *testing.T) {
	sslPort := testserver.UnusedPort(t)
	srv := Rest{
		Authenticator: &auth.Service{},
		ImageProxy:    &proxy.Image{},
		SSLConfig: SSLConfig{
			SSLMode: Auto,
			Port:    sslPort,
		},
		RemarkURL: fmt.Sprintf("https://localhost:%d", sslPort),
	}

	port := testserver.UnusedPort(t)
	var server sync.WaitGroup
	server.Go(func() { srv.Run("", port) })
	defer server.Wait()
	defer srv.Shutdown()
	waitForServerStart(t, sslPort, port)

	client := http.Client{
		// prevent http redirect
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer client.CloseIdleConnections()

	resp, err := client.Get(fmt.Sprintf("http://localhost:%d/blah?param=1", port))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)
	assert.Equal(t, fmt.Sprintf("https://localhost:%d/blah?param=1", sslPort), resp.Header.Get("Location"))
}

func Test_urlKey(t *testing.T) {
	tbl := []struct {
		url     string
		user    store.User
		key     string
		userKey string
	}{
		{"http://example.com/1", store.User{}, "http://example.com/1", "http://example.com/1"},
		{"http://example.com/1", store.User{ID: "user"}, "http://example.com/1", "user!!http://example.com/1"},
		{"http://example.com/2", store.User{ID: "user2"}, "http://example.com/2", "user2!!http://example.com/2"},
		{"http://example.com/1", store.User{ID: "user", Admin: true}, "admin!!http://example.com/1", "admin!!user!!http://example.com/1"},
	}

	for i, tt := range tbl {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			r, err := http.NewRequest("GET", tt.url, http.NoBody)
			require.NoError(t, err)
			if tt.user.ID != "" {
				u := token.User{ID: tt.user.ID}
				u.SetAdmin(tt.user.Admin)
				r = token.SetUserInfo(r, u)
			}
			assert.Equal(t, tt.key, urlKey(r, false))
			assert.Equal(t, tt.userKey, urlKey(r, true))
		})
	}
}

func TestRest_parseError(t *testing.T) {
	tbl := []struct {
		err error
		res int
	}{
		{fmt.Errorf("can not vote for his own comment"), rest.ErrVoteSelf},
		{fmt.Errorf("already voted for"), rest.ErrVoteDbl},
		{fmt.Errorf("the same ip already voted for id-2"), rest.ErrActionRejected},
		{fmt.Errorf("maximum number of votes exceeded for comment"), rest.ErrVoteMax},
		{fmt.Errorf("minimal score reached for comment"), rest.ErrVoteMinScore},
		{fmt.Errorf("too late to edit"), rest.ErrCommentEditExpired},
		{fmt.Errorf("parent comment with reply can't be edited"), rest.ErrCommentEditChanged},
		{fmt.Errorf("blah blah"), rest.ErrInternal},
	}

	for n, tt := range tbl {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			res := parseError(tt.err, rest.ErrInternal)
			assert.Equal(t, tt.res, res)
		})
	}
}

func TestRest_frameAncestors(t *testing.T) {
	ts, _ := startupT(t, func(o *Rest) {
		o.AllowedAncestors = []string{"'self'", "https://example.com"}
	})

	// test case with frame-ancestors
	client := http.Client{}
	resp, err := client.Get(ts.URL + "/web/index.html")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'self' https://example.com;")
	// httptest.Server.Close waits on connections still in use, and the cleanup of startupT does not
	// run until the test ends, so the body has to be released before the server is closed here
	require.NoError(t, resp.Body.Close())
	client.CloseIdleConnections()
	ts.Close() // stop the first server here, its cleanup closing it again does nothing

	// test case without frame-ancestors
	ts, _ = startupT(t, func(srv *Rest) {
		srv.AllowedAncestors = []string{}
	})
	resp, err = client.Get(ts.URL + "/web/index.html")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Security-Policy"), "frame-ancestors *;")
}

// startupT runs fully configured testing server
// srvHook is an optional func to set some Rest param after the creation but prior to Run
func startupT(t *testing.T, srvHook ...func(srv *Rest)) (ts *httptest.Server, srv *Rest) {
	// every directory the server writes to is the test's own, so a run in another checkout can't remove it
	tmp := t.TempDir()
	testDB := filepath.Join(tmp, "test-remark.db")
	webRoot := filepath.Join(tmp, "web")
	require.NoError(t, os.Mkdir(webRoot, 0o700))

	b, err := engine.NewBoltDB(bolt.Options{NoSync: true}, engine.BoltSite{FileName: testDB, SiteID: "remark42"})
	require.NoError(t, err)

	memCache := cache.NewScache[[]byte](cache.NewNopCache[[]byte]())

	astore := adminstore.NewStaticStore("123456", []string{"remark42"}, []string{"a1", "a2"}, "admin@remark-42.com")
	restrictedWordsMatcher := service.NewRestrictedWordsMatcher(service.StaticRestrictedWordsLister{Words: []string{"duck"}})

	dataStore := &service.DataStore{
		Engine:                 b,
		EditDuration:           5 * time.Minute,
		MaxCommentSize:         4000,
		AdminStore:             astore,
		MaxVotes:               service.UnlimitedVotes,
		RestrictedWordsMatcher: restrictedWordsMatcher,
	}

	remarkURL := "https://demo.remark42.com"
	srv = &Rest{
		DataService: dataStore,
		Authenticator: auth.NewService(auth.Opts{
			AdminPasswd:     "password",
			SecretReader:    token.SecretFunc(func(string) (string, error) { return "secret", nil }),
			AvatarStore:     avatar.NewLocalFS(avatarDir(tmp)),
			JWTQuery:        "jwt",   // as in the server, "token" carries the delete-me token
			DisableJWTQuery: true,    // as in the server
			AuthRoutePath:   "/auth", // as in the server
			// as in the server, which reads the email from the store for every token it makes
			ClaimsUpd: token.ClaimsUpdFunc(func(c token.Claims) token.Claims {
				if c.User != nil && len(c.Audience) == 1 {
					c.User.Email, _ = dataStore.GetUserEmail(c.Audience[0], c.User.ID)
				}
				return c
			}),
		}),
		Cache:     memCache,
		WebRoot:   webRoot,
		RemarkURL: remarkURL,
		ImageService: image.NewService(&image.FileSystem{
			Location:   tmp + "/pics-remark42",
			Partitions: 100,
			Staging:    tmp + "/pics-remark42/staging",
		}, image.ServiceParams{
			EditDuration: 100 * time.Millisecond,
			ImageAPI:     remarkURL + "/api/v1/picture/",
			ProxyAPI:     remarkURL + "/api/v1/img",
			MaxSize:      10000,
		}),
		ImageProxy:       &proxy.Image{},
		ReadOnlyAge:      10,
		CommentFormatter: store.NewCommentFormatter(&proxy.Image{}),
		Migrator: &Migrator{
			DisqusImporter:    &migrator.Disqus{DataStore: dataStore},
			WordPressImporter: &migrator.WordPress{DataStore: dataStore},
			CommentoImporter:  &migrator.Commento{DataStore: dataStore},
			NativeImporter:    &migrator.Native{DataStore: dataStore},
			NativeExporter:    &migrator.Native{DataStore: dataStore},
			URLMapperMaker:    migrator.NewURLMapper,
			Cache:             memCache,
		},
		NotifyService:    notify.NopService,
		EmojiEnabled:     true,
		openRouteLimiter: 100,
	}
	premod, err := NewPremoderator("none", dataStore)
	require.NoError(t, err)
	srv.Premoderator = premod
	srv.ScoreThresholds.Low, srv.ScoreThresholds.Critical = -5, -10

	// add some providers. Needed because we don't allow users with unlisted providers to authenticate
	providers := []string{"provider1", "anonymous", "github", "email"}
	for _, p := range providers {
		srv.Authenticator.AddDirectProvider(p, provider.CredCheckerFunc(func(_, _ string) (ok bool, err error) {
			return true, nil
		}))
	}

	for _, h := range srvHook {
		h(srv)
	}

	routes := srv.routes()
	ts = httptest.NewServer(routes)

	// registered after t.TempDir, so the server stops before its directory is removed
	t.Cleanup(func() {
		ts.Close()
		require.NoError(t, srv.DataService.Close())
	})

	return ts, srv
}

// withLRU gives startupT a cache that keeps responses between requests.
func withLRU(t *testing.T) func(*Rest) {
	t.Helper()
	lru, err := cache.NewLruCache(cache.NewOpts[[]byte]().MaxKeys(100))
	require.NoError(t, err)
	return withCache(t, cache.NewScache(lru))
}

// withCache shares c with the migrator and closes it after startupT stops the server.
func withCache(t *testing.T, c LoadingCache) func(*Rest) {
	t.Helper()
	t.Cleanup(func() { assert.NoError(t, c.Close()) })
	return func(srv *Rest) {
		srv.Cache = c
		srv.Migrator.Cache = c
	}
}

func TestWithLRU(t *testing.T) {
	_, srv := startupT(t, withLRU(t))
	read := func(t *testing.T, value string) string {
		t.Helper()
		key := cache.NewKey("remark42").ID(t.Name()).Scopes("remark42")
		data, err := srv.pubRest.cache.Get(key, func() ([]byte, error) { return []byte(value), nil })
		require.NoError(t, err)
		return string(data)
	}
	t.Run("cache hit", func(t *testing.T) {
		require.Equal(t, "first", read(t, "first"))
		assert.Equal(t, "first", read(t, "second"))
	})
	t.Run("migrator flush", func(t *testing.T) {
		require.Equal(t, "first", read(t, "first"))
		flushSite(srv.Migrator.Cache, "remark42")
		assert.Equal(t, "second", read(t, "second"))
	})
}

// withPremoderation is a hook for startupT that turns premoderation on with the strategy
func withPremoderation(t *testing.T, strategy string) func(srv *Rest) {
	return func(srv *Rest) {
		p, err := NewPremoderator(strategy, srv.DataService)
		require.NoError(t, err)
		srv.Premoderator = p
	}
}

// avatarDir is where the server started by startupT keeps avatars, given its temporary directory
func avatarDir(tmp string) string { return filepath.Join(tmp, "ava-remark42") }

// testAvatarDir returns the avatar directory of a server started by startupT
func testAvatarDir(srv *Rest) string { return avatarDir(filepath.Dir(srv.WebRoot)) }

const (
	// outer bound before a wait is called a hang, generous enough for a loaded CI runner
	waitTimeout  = 30 * time.Second
	pollInterval = 10 * time.Millisecond

	// budget for a server to stop once asked, tight enough to catch a shutdown that hangs
	serverStopTimeout = 10 * time.Second

	// connect budget for a single probe, kept off the poll interval so a slow loopback connect
	// on a loaded runner does not look like a server that is not listening
	probeDialTimeout = time.Second

	// window to prove something did not happen
	notifySettle = 300 * time.Millisecond

	// poll interval for waits that issue an HTTP request. the admin routes allow 10 req/s and
	// the open ones 100 in tests, so this stays below the tighter of the two and the poll
	// cannot manufacture the 429s it would then have to interpret
	httpPoll = 150 * time.Millisecond
)

// waitForCount blocks until got reaches want, failing the test with the last value it saw.
// for work that is delivered asynchronously, such as notifications reaching a mock destination
func waitForCount(t *testing.T, want int, got func() int, msgAndArgs ...any) {
	t.Helper()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Equal(c, want, got(), msgAndArgs...)
	}, waitTimeout, pollInterval)
}

// waitForCountSettled waits for got to reach want and then holds it there, so a delivery
// arriving late is caught rather than passing because the count was read the instant it matched
func waitForCountSettled(t *testing.T, want int, got func() int, msgAndArgs ...any) {
	t.Helper()
	waitForCount(t, want, got, msgAndArgs...)
	require.Never(t, func() bool { return got() != want }, notifySettle, pollInterval, msgAndArgs...)
}

// fake auth middleware make user authenticated and uses query's fake_id for ID and fake_name for Name
func fakeAuth(next http.Handler) http.Handler {
	fn := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("fake_id") != "" {
			r = token.SetUserInfo(r, token.User{
				ID:   r.URL.Query().Get("fake_id"),
				Name: r.URL.Query().Get("fake_name"),
			})
		}
		next.ServeHTTP(w, r)
	}
	return http.HandlerFunc(fn)
}

// adminPasswd as the credentials of call sends the admin password as basic auth, instead of a token
const adminPasswd = "basic:password"

// call sends a request with body, empty for none, and returns the body and status of the answer.
// cred is empty for an anonymous request, adminPasswd for the admin password, and a JWT otherwise
func call(t *testing.T, method, url, body, cred string) (respBody string, code int) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	require.NoError(t, err)
	if passwd, ok := strings.CutPrefix(cred, "basic:"); ok {
		req.SetBasicAuth("admin", passwd)
	} else if cred != "" {
		req.Header.Set("X-JWT", cred)
	}
	// the outer bound of a wait: some calls import or export a site, which takes a while on a loaded runner
	client := http.Client{Timeout: waitTimeout}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return string(b), resp.StatusCode
}

// callJSON is call for a request that has to answer 200, with the JSON of the answer decoded
func callJSON[T any](t *testing.T, method, url, body, cred string) (res T) {
	t.Helper()
	respBody, code := call(t, method, url, body, cred)
	require.Equal(t, http.StatusOK, code, respBody)
	require.NoError(t, json.Unmarshal([]byte(respBody), &res), respBody)
	return res
}

// callAdminOnly checks that the route refuses an anonymous and a regular user, then calls it with cred
func callAdminOnly(t *testing.T, method, url, cred string) (respBody string, code int) {
	t.Helper()
	_, code = call(t, method, url, "", "")
	assert.Equal(t, http.StatusUnauthorized, code, "anonymous user refused")
	_, code = call(t, method, url, "", devToken)
	assert.Equal(t, http.StatusForbidden, code, "regular user refused")
	return call(t, method, url, "", cred)
}

func get(t *testing.T, url string) (response string, statusCode int) {
	r, err := http.Get(url)
	require.NoError(t, err)
	body, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	require.NoError(t, r.Body.Close())
	return string(body), r.StatusCode
}

// multipartFile builds a form with content as its "file" field under the file name name, and returns
// the body and its Content-Type
func multipartFile(t *testing.T, name string, content io.Reader) (body *bytes.Buffer, contentType string) {
	t.Helper()
	body = &bytes.Buffer{}
	w := multipart.NewWriter(body)
	fw, err := w.CreateFormFile("file", name)
	require.NoError(t, err)
	_, err = io.Copy(fw, content)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	return body, w.FormDataContentType()
}

// uploadPicture posts img as the "file" field of POST /picture, signed in as the dev user
func uploadPicture(t *testing.T, url string, img io.Reader) *http.Response {
	t.Helper()
	return uploadPictureAs(t, url, devToken, "picture.png", img)
}

// uploadPictureAs is uploadPicture with the session token tkn and the file name name
func uploadPictureAs(t *testing.T, url, tkn, name string, img io.Reader) *http.Response {
	t.Helper()
	bodyBuf, contentType := multipartFile(t, name, img)
	req, err := http.NewRequest(http.MethodPost, url+"/api/v1/picture?site=remark42", bodyBuf)
	require.NoError(t, err)
	req.Header.Add("Content-Type", contentType)
	resp, err := sendReq(req, tkn)
	require.NoError(t, err)
	return resp
}

// uploadGopher uploads gopherPNG under the file name name, signed in as the dev user, and returns the id of the picture
func uploadGopher(t *testing.T, url, name string) (id string) {
	t.Helper()
	resp := uploadPictureAs(t, url, devToken, name, gopherPNG())
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	m := map[string]string{}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&m))
	require.NotEmpty(t, m["id"])
	return m["id"]
}

// sendReq sends r with tkn, if any, as the X-JWT header. It is for a request with headers of its own
// or an answer whose headers are checked; call covers the rest
func sendReq(r *http.Request, tkn string) (*http.Response, error) {
	client := http.Client{Timeout: waitTimeout}
	defer client.CloseIdleConnections()
	if tkn != "" {
		r.Header.Set("X-JWT", tkn)
	}
	return client.Do(r)
}

func addCommentGetCreatedTime(t *testing.T, c store.Comment, ts *httptest.Server) (id string, created time.Time) {
	b, err := json.Marshal(c)
	require.NoError(t, err, "can't marshal comment %+v", c)

	postURL := ts.URL + "/api/v1/comment"
	if c.Locator.SiteID != "" {
		postURL += "?site=" + c.Locator.SiteID
	}
	body, code := call(t, http.MethodPost, postURL, string(b), devToken)
	require.Equal(t, http.StatusCreated, code)

	crResp := R.JSON{}
	err = json.Unmarshal([]byte(body), &crResp)
	require.NoError(t, err)
	created, err = time.Parse(time.RFC3339, crResp["time"].(string))
	require.NoError(t, err)
	return crResp["id"].(string), created
}

func addComment(t *testing.T, c store.Comment, ts *httptest.Server) string {
	id, _ := addCommentGetCreatedTime(t, c, ts)
	return id
}

// waitForServerStart blocks until something accepts on every listed port, failing the test
// naming the port that never came up
func waitForServerStart(t *testing.T, ports ...int) {
	t.Helper()
	for _, port := range ports {
		require.Eventually(t, func() bool {
			conn, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", port), probeDialTimeout)
			if err != nil {
				return false
			}
			_ = conn.Close()
			return true
		}, waitTimeout, pollInterval, "server on port %d didn't start", port)
	}
}

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(
		m,
		// this will be fixed in https://github.com/hashicorp/golang-lru/issues/159
		goleak.IgnoreTopFunction("github.com/hashicorp/golang-lru/v2/expirable.NewLRU[...].func1"),
		// regexp2, pulled in by chroma for syntax highlighting, keeps one shared clock goroutine
		// alive for up to a second after the last match with a timeout, sleeping in 100ms ticks.
		// it ends on its own, but a binary that finishes inside that window is reported as leaking
		goleak.IgnoreAnyFunction("github.com/dlclark/regexp2/v2.runClock"),
	)
}

// panickingEngine panics on the search every list of comments starts with, and on the details of a user
type panickingEngine struct{ engine.Interface }

func (panickingEngine) Find(engine.FindRequest) ([]store.Comment, error) { panic("oops") }

func (panickingEngine) UserDetail(engine.UserDetailRequest) ([]engine.UserDetailEntry, error) {
	panic("oops")
}

// a handler that panics is answered with 500, and the log has that status and a stack trace that names the handler
func TestRest_PanicInTheRequestLog(t *testing.T) {
	// the timeout is inside the request log on some routes and outside it on others
	for _, tt := range []struct{ name, path, cred, handler string }{
		{"open route", "/api/v1/find?site=remark42&url=https://radio-t.com/blah", "", "findCommentsCtrl"},
		{"reader route", "/api/v1/email?site=remark42", devToken, "getEmailCtrl"},
		{"admin route", "/api/v1/admin/user/user1?site=remark42", adminUmputunToken, "getUserInfoCtrl"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logs := &lockedBuffer{}
			log.Setup(log.Out(logs), log.Err(logs))
			t.Cleanup(func() { log.Setup() })
			ts, srv := startupT(t)
			srv.DataService.Engine = panickingEngine{srv.DataService.Engine}

			_, code := call(t, http.MethodGet, ts.URL+tt.path, "", tt.cred)
			require.Equal(t, http.StatusInternalServerError, code)

			path, _, _ := strings.Cut(tt.path, "?")
			assert.Regexp(t, `GET - `+path+`\S* - .+ - 500 `, logs.String())
			assert.Contains(t, logs.String(), tt.handler, "the stack trace names the handler")
			assert.Equal(t, 1, strings.Count(logs.String(), "request panic"), "the panic is reported once")
		})
	}
}

// the widget cuts the text to the limit it is sent, so it has to be the one comments are checked against
func TestRest_ConfigCommentSizeLimit(t *testing.T) {
	for size, want := range map[int]float64{4000: 4000, 0: 2048, -1: 2048} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			ts, _ := startupT(t, func(srv *Rest) { srv.DataService.MaxCommentSize = size })
			j := callJSON[R.JSON](t, http.MethodGet, ts.URL+"/api/v1/config?site=remark42", "", "")
			assert.InDelta(t, want, j["max_comment_size"], 0)
		})
	}
}
