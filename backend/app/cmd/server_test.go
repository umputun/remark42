package cmd

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha1" //nolint:gosec // reproduces the unsalted anonymous ID the server must no longer issue
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image/png"
	"io"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-pkgz/auth/v2"
	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/provider"
	"github.com/go-pkgz/auth/v2/provider/sender"
	"github.com/go-pkgz/auth/v2/token"
	log "github.com/go-pkgz/lgr"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jessevdk/go-flags"
	"go.uber.org/goleak"

	cache "github.com/go-pkgz/lcw/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/migrator"
	"github.com/umputun/remark42/backend/app/notify"
	"github.com/umputun/remark42/backend/app/rest"
	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/service"
)

const (
	// budget for a server to bind and answer, generous enough for a loaded CI runner
	serverStartTimeout = 30 * time.Second
	serverStartPoll    = 10 * time.Millisecond

	// budget for a server to stop once asked. tight enough to catch a shutdown that hangs,
	// loose enough not to depend on how loaded the runner is
	serverStopTimeout = 10 * time.Second

	// connect budget for a single probe. kept off the poll interval so a slow loopback connect
	// on a loaded runner does not look like a server that is not listening
	probeDialTimeout = time.Second

	// the /auth/ group is limited to 2 req/s, so retries sit at its refill interval rather than
	// above it, which would only manufacture more 429s
	authRetryPoll = 500 * time.Millisecond
)

func TestServerApp(t *testing.T) {
	app := startServerApp(t, nil)
	port := app.Port

	// send ping
	resp, err := http.Get(fmt.Sprintf("http://localhost:%d/api/v1/ping", port))
	defer http.DefaultClient.CloseIdleConnections()
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "pong", string(body))

	// add comment
	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	req, err := http.NewRequest("POST", fmt.Sprintf("http://localhost:%d/api/v1/comment?site=remark", port),
		strings.NewReader(`{"text": "test 123", "locator":{"url": "https://radio-t.com/blah1", "site": "remark"}}`))
	require.NoError(t, err)
	req.SetBasicAuth("admin", "password")
	resp, err = client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusCreated, resp.StatusCode)
	body, _ = io.ReadAll(resp.Body)
	t.Log(string(body))

	email, err := app.dataService.AdminStore.Email("")
	assert.NoError(t, err)
	assert.Equal(t, "admin@demo.remark42.com", email, "default admin email")
}

func TestServerApp_DevMode(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.AdminPasswd = "password"
		o.Auth.Dev = true
		return o
	})
	port := app.Port

	providers := app.restSrv.Authenticator.Providers()
	require.Equal(t, 10+1, len(providers), "extra auth provider")
	assert.Equal(t, "dev", providers[len(providers)-2].Name(), "dev auth provider")
	// send ping
	resp, err := http.Get(fmt.Sprintf("http://localhost:%d/api/v1/ping", port))
	defer http.DefaultClient.CloseIdleConnections()
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.NoError(t, resp.Body.Close())
	assert.Equal(t, "pong", string(body))
}

func TestServerApp_CustomOAuthProvider(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Auth.Custom.Name = "oidc"
		o.Auth.Custom.CID = "cid"
		o.Auth.Custom.CSEC = "csec"
		o.Auth.Custom.AuthURL = "https://example.com/oauth2/authorize"
		o.Auth.Custom.TokenURL = "https://example.com/oauth2/token"
		o.Auth.Custom.InfoURL = "https://example.com/oauth2/userinfo"
		return o
	})

	providers := app.restSrv.Authenticator.Providers()
	require.Equal(t, 10+1, len(providers), "extra auth provider")
	assert.Equal(t, "oidc", providers[len(providers)-2].Name(), "custom auth provider")
}

func TestServerApp_ImportersStoreAvatars(t *testing.T) {
	app := startServerApp(t, nil)
	proxy := app.authenticator.AvatarProxy()
	require.NotNil(t, proxy)
	disqus, ok := app.restSrv.Migrator.DisqusImporter.(*migrator.Disqus)
	require.True(t, ok)
	assert.Same(t, proxy, disqus.Avatars, "disqus avatars are stored by the avatar proxy")
	commento, ok := app.restSrv.Migrator.CommentoImporter.(*migrator.Commento)
	require.True(t, ok)
	assert.Same(t, proxy, commento.Avatars, "commento photos are stored by the avatar proxy")
	wordpress, ok := app.restSrv.Migrator.WordPressImporter.(*migrator.WordPress)
	require.True(t, ok)
	assert.Same(t, proxy, wordpress.Avatars, "gravatar pictures of wordpress commenters are stored by the avatar proxy")
}

// comments with links are held unless PREMODERATION says otherwise, and none turns premoderation off
func TestServerApp_PremoderationLinksByDefault(t *testing.T) {
	t.Setenv("PREMODERATION", "none") // restored after the test
	require.NoError(t, os.Unsetenv("PREMODERATION"))
	app := startServerApp(t, nil)
	assert.Equal(t, "links", app.Premoderation)
	assert.True(t, app.restSrv.Premoderator.Active(), "premoderation is off without PREMODERATION set")

	t.Setenv("PREMODERATION", "")
	app = startServerApp(t, nil)
	assert.True(t, app.restSrv.Premoderator.Active(), "premoderation is off with PREMODERATION empty")

	app = startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Premoderation = "none"
		return o
	})
	assert.False(t, app.restSrv.Premoderator.Active(), "PREMODERATION=none leaves premoderation on")
}

func TestServerApp_AnonMode(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Auth.Anonymous = true
		return o
	})
	port := app.Port

	providers := app.restSrv.Authenticator.Providers()
	require.Equal(t, 10+1, len(providers), "extra auth provider for anon")
	assert.Equal(t, "anonymous", providers[len(providers)-1].Name(), "anon auth provider")

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	// send ping
	resp, err := client.Get(fmt.Sprintf("http://localhost:%d/api/v1/ping", port))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "pong", string(body))

	// try to login with good name
	resp = getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/anonymous/login?user=blah123&aud=remark", port))
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// try to add a comment as good anonymous
	req, err := http.NewRequest("POST", fmt.Sprintf("http://localhost:%d/api/v1/comment?site=remark", port),
		strings.NewReader(`{"text": "test 123", "locator":{"url": "https://radio-t.com/blah1", "site": "remark"}}`))
	require.NoError(t, err)

	tkn, claims := getAuthFromCookie(t, app, resp)
	require.NotEmpty(t, tkn)
	assert.False(t, claims.User.BoolAttr("blocked"), "should not be blocked")
	req.Header.Add("X-JWT", tkn)
	resp, err = client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusCreated, resp.StatusCode)

	// a name the user name rule refuses; the rule itself is checked by TestCheckUserName
	resp = getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/anonymous/login?user=**blah123&aud=remark", port))
	defer resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	// try to login with admin name
	resp = getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/anonymous/login?user=umpUtun&aud=remark", port))
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// try to add a comment as anonymous with admin name
	req, err = http.NewRequest("POST", fmt.Sprintf("http://localhost:%d/api/v1/comment?site=remark", port),
		strings.NewReader(`{"text": "test 123", "locator":{"url": "https://radio-t.com/blah1", "site": "remark"}}`))
	require.NoError(t, err)

	tkn, claims = getAuthFromCookie(t, app, resp)
	require.NotEmpty(t, tkn)
	assert.True(t, claims.User.BoolAttr("blocked"), "should be blocked")
	req.Header.Add("X-JWT", tkn)
	resp, err = client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// checkAnonymousName accepts what store.CheckUserName accepts and refuses the rest; the rule itself is checked by
// TestCheckUserName
func TestCheckAnonymousName(t *testing.T) {
	tbl := []struct {
		name string
		ok   bool
	}{
		{strings.Repeat("Я", 33), true},
		{"Ян", false},
		{" abc", false}, // the name is checked as sent, not trimmed
		{"abc ", false},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			ok, err := checkAnonymousName(tt.name, "")
			require.NoError(t, err)
			assert.Equal(t, tt.ok, ok)
		})
	}
}

// TestServerCommand_AnonymousUserID signs in through the anonymous provider and reads the user ID out
// of the issued token. The ID is shown with every comment, and so is the name, so the ID must not be
// computable from the name and the client address without the shared secret.
func TestServerCommand_AnonymousUserID(t *testing.T) {
	login := func(t *testing.T, secret, name, addr string) string {
		t.Helper()
		s := ServerCommand{}
		s.SetCommon(CommonOpts{RemarkURL: "https://demo.remark42.com", SharedSecret: secret})
		_, err := flags.NewParser(&s, flags.Default).ParseArgs([]string{"--auth.anon"})
		require.NoError(t, err)
		authenticator := auth.NewService(auth.Opts{
			URL:          "https://demo.remark42.com",
			SecretReader: token.SecretFunc(func(string) (string, error) { return "jwt-secret", nil }),
		})
		_, err = s.addAuthProviders(authenticator)
		require.NoError(t, err)
		authHandler, _ := authenticator.Handlers()

		req := httptest.NewRequest(http.MethodGet, "/auth/anonymous/login?aud=remark&user="+url.QueryEscape(name), http.NoBody)
		req.RemoteAddr = addr // as realIPMiddleware leaves it: the bare client IP
		rr := httptest.NewRecorder()
		authHandler.ServeHTTP(rr, req)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		for _, c := range rr.Result().Cookies() {
			if c.Name == "JWT" {
				claims, err := authenticator.TokenService().Parse(c.Value)
				require.NoError(t, err)
				require.NotNil(t, claims.User)
				return claims.User.ID
			}
		}
		t.Fatalf("no JWT cookie after anonymous login of %q from %s", name, addr)
		return ""
	}

	id := login(t, "secret", "blah123", "203.0.113.5")
	assert.Regexp(t, `^anonymous_[0-9a-f]{40}$`, id)

	unsalted := "anonymous_" + fmt.Sprintf("%x", sha1.Sum([]byte("blah123203.0.113.5"))) //nolint:gosec // the old scheme
	assert.NotEqual(t, unsalted, id, "ID must not be the plain SHA-1 of name and address")
	assert.NotEqual(t, id, login(t, "another secret", "blah123", "203.0.113.5"),
		"ID must depend on the shared secret")

	assert.Equal(t, id, login(t, "secret", "blah123", "203.0.113.5"), "same name and address keep the ID")
	assert.NotEqual(t, id, login(t, "secret", "blah123", "203.0.113.6"), "another address gets another ID")
	assert.NotEqual(t, login(t, "secret", "abc1", "2.3.4.5"), login(t, "secret", "abc", "12.3.4.5"),
		"name and address must not run together")
}

// TestServerCommand_AddAuthProvidersCount checks the count that decides the "no auth providers defined"
// warning. Email and anonymous sign-in need no OAuth2 provider, so a setup with only them must not warn.
func TestServerCommand_AddAuthProvidersCount(t *testing.T) {
	tbl := []struct {
		name string
		args []string
		want int
	}{
		{name: "nothing enabled", args: nil, want: 0},
		{name: "email only", args: []string{"--auth.email.enable", "--auth.email.from=from@example.org"}, want: 1},
		{name: "email without a sender", args: []string{"--auth.email.enable"}, want: 0},
		{name: "anonymous only", args: []string{"--auth.anon"}, want: 1},
		{name: "email and anonymous", args: []string{"--auth.email.enable", "--auth.email.from=from@example.org", "--auth.anon"}, want: 2},
		{name: "oauth2 and anonymous", args: []string{"--auth.github.cid=cid", "--auth.github.csec=csec", "--auth.anon"}, want: 2},
		{name: "telegram only", args: []string{"--auth.telegram", "--telegram.token=token"}, want: 1},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			s := ServerCommand{}
			s.SetCommon(CommonOpts{RemarkURL: "https://demo.remark42.com", SharedSecret: "secret"})
			_, err := flags.NewParser(&s, flags.Default).ParseArgs(tt.args)
			require.NoError(t, err)
			authenticator := auth.NewService(auth.Opts{
				URL:          "https://demo.remark42.com",
				SecretReader: token.SecretFunc(func(string) (string, error) { return "jwt-secret", nil }),
			})
			_, err = s.makeTelegramAuth(authenticator) // registered before the others, as newServerApp does
			require.NoError(t, err)
			got, err := s.addAuthProviders(authenticator)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got, "providers counted for %v", tt.args)
		})
	}
}

func getAuthFromCookie(t *testing.T, app *serverApp, resp *http.Response) (tkn string, claims token.Claims) {
	var err error
	for _, c := range resp.Cookies() {
		if c.Name == "JWT" {
			tkn = c.Value
			claims, err = app.restSrv.Authenticator.TokenService().Parse(c.Value)
			require.NoError(t, err)
		}
	}
	return tkn, claims
}

func TestServerApp_WithSSL(t *testing.T) {
	tmp := t.TempDir()
	opts := ServerCommand{}
	sslPort := chooseUnusedPort(t)
	port := chooseUnusedPort(t)
	parseCmd(t, &opts, fmt.Sprintf("https://localhost:%d", sslPort), "--admin-passwd=password", "--port="+strconv.Itoa(port),
		"--store.bolt.path="+tmp+"/xyz", "--backup="+tmp, "--avatar.type=bolt", "--avatar.bolt.file="+tmp+"/ava-test.db",
		"--ssl.type=static", "--ssl.cert=testdata/cert.pem", "--ssl.key=testdata/key.pem",
		"--ssl.port="+strconv.Itoa(sslPort), "--image.fs.path="+tmp)

	// create app
	app, err := opts.newServerApp(context.Background())
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel() // this context is not the one createAppFromCmd registers for cleanup
	go func() { _ = app.run(ctx) }()
	waitForServerStart(t, sslPort, port) // the redirect check below uses the plain http port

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

	// check http to https redirect response
	resp, err := client.Get(fmt.Sprintf("http://localhost:%d/blah?param=1", port))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)
	assert.Equal(t, fmt.Sprintf("https://localhost:%d/blah?param=1", sslPort), resp.Header.Get("Location"))

	// check https server
	resp, err = client.Get(fmt.Sprintf("https://localhost:%d/ping", sslPort))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "pong", string(body))

	cancel()
	app.Wait()
}

func TestServerApp_WithRemote(t *testing.T) {
	tmp := t.TempDir()
	opts := ServerCommand{}
	port := chooseUnusedPort(t)
	parseCmd(t, &opts, "https://demo.remark42.com", "--admin-passwd=password", "--cache.type=none",
		"--store.type=rpc", "--store.rpc.api=http://127.0.0.1",
		"--port="+strconv.Itoa(port), "--avatar.fs.path="+tmp,
		"--admin.type=rpc", "--admin.rpc.secret_per_site", "--admin.rpc.api=http://127.0.0.1")
	opts.Auth.Github.CSEC, opts.Auth.Github.CID = "csec", "cid"
	opts.BackupLocation, opts.Image.FS.Path = tmp, tmp

	// create app
	app, err := opts.newServerApp(context.Background())
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel() // this context is not the one createAppFromCmd registers for cleanup
	go func() { _ = app.run(ctx) }()
	waitForHTTPServerStart(t, port)

	// send ping
	resp, err := http.Get(fmt.Sprintf("http://localhost:%d/api/v1/ping", port))
	defer http.DefaultClient.CloseIdleConnections()
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "pong", string(body))

	cancel()
	app.Wait()
}

func TestServerApp_Failed(t *testing.T) {
	tmp := t.TempDir()
	tbl := []struct {
		name, url string
		args      []string
		storeType string // set after parsing, for a value the parser refuses
		err       string
	}{
		{name: "RO bolt location", args: []string{"--backup=" + tmp, "--store.bolt.path=/dev/null", "--image.fs.path=" + tmp},
			err: "failed to make data store engine: failed to create bolt store: can't make directory /dev/null: mkdir /dev/null: not a directory"},
		{name: "RO backup location", args: []string{"--store.bolt.path=" + tmp, "--backup=/dev/null/not-writable"},
			err: "failed to create backup store: can't make directory /dev/null/not-writable: mkdir /dev/null: not a directory"},
		{name: "invalid url", url: "demo.remark42.com", args: []string{"--backup=" + tmp, "--store.bolt.path=" + tmp},
			err: "invalid remark42 url demo.remark42.com"},
		{name: "negative number of backups to keep", args: []string{"--backup=" + tmp, "--max-back=-1"},
			err: "invalid --max-back (MAX_BACKUP_FILES) -1, set the number of automatic backups to keep, 0 or more"},
		{name: "invalid trusted proxy fails before any resource is created", args: []string{"--backup=" + tmp, "--trusted-proxy=nonsense"},
			err: `invalid --trusted-proxy: invalid trusted proxy "nonsense"`},
		{name: "wrong store type", args: []string{"--backup=" + tmp}, storeType: "blah",
			err: "failed to make data store engine: unsupported store type blah"},
		{name: "wrong redis location", args: []string{"--store.bolt.path=" + tmp, "--backup=" + tmp, "--image.fs.path=" + tmp,
			"--cache.type=redis_pub_sub", "--cache.redis_addr=wrong_address"},
			err: "failed to make cache: cache backend initialization, redis PubSub initialisation: " +
				"problem subscribing to channel remark42-cache on address wrong_address: " +
				"dial tcp: address wrong_address: missing port in address"},
		{name: "wrong apple private key type", args: []string{"--store.bolt.path=" + tmp, "--backup=" + tmp, "--image.fs.path=" + tmp,
			"--avatar.fs.path=" + tmp, "--auth.apple.cid=123", "--auth.apple.tid=123", "--auth.apple.kid=123",
			"--auth.apple.private-key-filepath=testdata/apple-bad.p8"},
			err: "failed to make authenticator: an AppleProvider creating failed: provided private key is not ECDSA"},
		{name: "incomplete custom oauth config", args: []string{"--store.bolt.path=" + tmp, "--backup=" + tmp, "--image.fs.path=" + tmp,
			"--avatar.fs.path=" + tmp, "--auth.custom.name=oidc", "--auth.custom.cid=123"},
			err: "failed to make authenticator: custom oauth provider configuration is incomplete, missing: " +
				"AUTH_CUSTOM_CSEC, AUTH_CUSTOM_AUTH_URL, AUTH_CUSTOM_TOKEN_URL, AUTH_CUSTOM_INFO_URL"},
		{name: "custom oauth gravatar set without the provider", args: []string{"--store.bolt.path=" + tmp, "--backup=" + tmp,
			"--image.fs.path=" + tmp, "--avatar.fs.path=" + tmp, "--auth.custom.gravatar"},
			err: "failed to make authenticator: custom oauth provider configuration is incomplete, missing: " +
				"AUTH_CUSTOM_NAME, AUTH_CUSTOM_CID, AUTH_CUSTOM_CSEC, AUTH_CUSTOM_AUTH_URL, AUTH_CUSTOM_TOKEN_URL, AUTH_CUSTOM_INFO_URL"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			opts := ServerCommand{}
			parseCmd(t, &opts, cmp.Or(tt.url, "https://demo.remark42.com"), tt.args...)
			opts.Store.Type = cmp.Or(tt.storeType, opts.Store.Type)
			_, err := opts.newServerApp(context.Background())
			assert.EqualError(t, err, tt.err)
		})
	}

	// unreadable restricted words file fails fast, before any resource is created
	t.Run("unreadable restricted words file", func(t *testing.T) {
		opts := ServerCommand{}
		parseCmd(t, &opts, "https://demo.remark42.com", "--backup="+tmp, "--restricted-words-file="+filepath.Join(tmp, "missing.txt"))
		_, err := opts.newServerApp(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid --restricted-words-file: failed to stat")
	})

	// the parser itself refuses a store type outside the choices
	opts := ServerCommand{}
	_, err := flags.NewParser(&opts, flags.Default).ParseArgs([]string{"--store.type=blah"})
	assert.Error(t, err, "blah is invalid type")
}

func TestIsReservedCustomProviderName(t *testing.T) {
	reserved := []string{
		"email", "anonymous", "google", "github", "facebook", "yandex", "twitter",
		"microsoft", "patreon", "discord", "telegram", "dev", "apple",
	}

	for _, name := range reserved {
		t.Run(name, func(t *testing.T) {
			assert.True(t, slices.Contains(reservedCustomProviderNames, name))
		})
	}

	assert.False(t, slices.Contains(reservedCustomProviderNames, "oidc"))
}

func TestIsValidCustomProviderName(t *testing.T) {
	valid := []string{"oidc", "codeberg", "provider_1", "provider-1", "a1"}
	for _, name := range valid {
		t.Run("valid_"+name, func(t *testing.T) {
			assert.True(t, validCustomProviderName.MatchString(name))
		})
	}

	invalid := []string{"", " has-space", "has space", "Uppercase", "provider!", "-provider", "_provider"}
	for _, name := range invalid {
		t.Run("invalid_"+strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			assert.False(t, validCustomProviderName.MatchString(name))
		})
	}
}

func TestCustomProviderSourceID(t *testing.T) {
	cfg := CustomAuthGroup{IDField: "sub", EmailField: "email", NameField: "name", PictureField: "picture"}

	assert.Equal(t, "user-1", customProviderSourceID(provider.UserData{"sub": "user-1", "email": "a@example.com"}, nil, cfg))
	assert.Equal(t, "0", customProviderSourceID(provider.UserData{"sub": float64(0)}, nil, cfg))

	// the email stands in for a missing id, and nothing else does
	assert.Equal(t, "a@example.com", customProviderSourceID(provider.UserData{"email": "a@example.com", "name": "alice",
		"picture": "https://example.com/avatar.png", "id": float64(1), "login": "alice"}, nil, cfg))
	assert.Equal(t, "a@example.com", customProviderSourceID(provider.UserData{"sub": "", "email": "a@example.com"}, nil, cfg))
	assert.Equal(t, " a@example.com ", customProviderSourceID(provider.UserData{"email": " a@example.com "}, nil, cfg), "as sent")
	assert.Empty(t, customProviderSourceID(provider.UserData{"name": "alice", "picture": "https://example.com/avatar.png",
		"id": float64(1), "login": "alice"}, nil, cfg))
	assert.Empty(t, customProviderSourceID(provider.UserData{"sub": nil, "name": "alice"}, nil, cfg))
	assert.Empty(t, customProviderSourceID(provider.UserData{"sub": "", "email": "", "name": "alice"}, nil, cfg))
	for _, notEmail := range []any{nil, " ", false, float64(0), []any{}, map[string]any{}} {
		assert.Empty(t, customProviderSourceID(provider.UserData{"email": notEmail, "name": "alice"}, nil, cfg), "email %#v", notEmail)
	}
	assert.Empty(t, customProviderSourceID(provider.UserData{}, nil, cfg))

	cfg.IDField = "id"
	assert.Equal(t, "1", customProviderSourceID(provider.UserData{"sub": "user-1", "id": float64(1)}, nil, cfg))
	assert.Empty(t, customProviderSourceID(provider.UserData{"sub": "user-1", "name": "alice"}, nil, cfg))

	cfg.EmailField = "mail"
	assert.Equal(t, "a@example.com", customProviderSourceID(provider.UserData{"mail": "a@example.com", "email": "b@example.com"}, nil, cfg))
	assert.Empty(t, customProviderSourceID(provider.UserData{"email": "b@example.com"}, nil, cfg))
}

func TestCustomProviderUser_Gravatar(t *testing.T) {
	cfg := CustomAuthGroup{IDField: "sub", EmailField: "email", NameField: "name", PictureField: "picture"}
	// md5 of "a@example.com", the hash Gravatar finds the picture by
	const gravatar = "https://www.gravatar.com/avatar/b418773a2c51fb9777a1648346fa7394?d=404&s=80"

	tbl := []struct {
		name     string
		data     provider.UserData
		disabled bool
		picture  string
	}{
		{name: "picture of the email", data: provider.UserData{"sub": "user-1", "email": "a@example.com"}, picture: gravatar},
		{name: "email trimmed and lower-cased", data: provider.UserData{"sub": "user-1", "email": " A@Example.COM "}, picture: gravatar},
		{name: "provider picture wins", data: provider.UserData{"sub": "user-1", "email": "a@example.com",
			"picture": "https://example.com/avatar.png"}, picture: "https://example.com/avatar.png"},
		{name: "option off", data: provider.UserData{"sub": "user-1", "email": "a@example.com"}, disabled: true},
		{name: "no email", data: provider.UserData{"sub": "user-1"}},
		{name: "not an email", data: provider.UserData{"sub": "user-1", "email": "not-an-email"}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			c := cfg
			c.Gravatar = !tt.disabled
			user := customProviderUser("oidc", tt.data, nil, c)
			assert.Equal(t, tt.picture, user.Picture)
		})
	}
}

func TestServerApp_InvalidCustomOAuthProviderName(t *testing.T) {
	tmp := t.TempDir()
	baseArgs := []string{
		"--store.bolt.path=" + tmp,
		"--backup=" + tmp,
		"--image.fs.path=" + tmp,
		"--avatar.fs.path=" + tmp,
		"--auth.custom.cid=123",
		"--auth.custom.csec=456",
		"--auth.custom.auth-url=https://example.com/oauth2/authorize",
		"--auth.custom.token-url=https://example.com/oauth2/token",
		"--auth.custom.info-url=https://example.com/oauth2/userinfo",
	}

	t.Run("reserved", func(t *testing.T) {
		opts := ServerCommand{}
		parseCmd(t, &opts, "https://demo.remark42.com", append(baseArgs, "--auth.custom.name=twitter")...)
		_, err := opts.newServerApp(context.Background())
		assert.EqualError(t, err, `failed to make authenticator: custom oauth provider name "twitter" is reserved`)
	})

	t.Run("not_url_safe", func(t *testing.T) {
		opts := ServerCommand{}
		parseCmd(t, &opts, "https://demo.remark42.com", append(baseArgs, "--auth.custom.name=bad name")...)
		_, err := opts.newServerApp(context.Background())
		assert.EqualError(t, err, `failed to make authenticator: custom oauth provider name "bad name" is invalid, expected pattern "^[a-z0-9][a-z0-9_-]*$"`)
	})
}

// go-pkgz/email refuses a mail without a sender, and an unset from address gave no warning at startup
func TestServerCommand_checkEmailSenders(t *testing.T) {
	const authErr = "--auth.email.from (AUTH_EMAIL_FROM) is not set, so email login is off: it can't send a mail without a sender"
	const notifyErr = "--notify.email.from_address (NOTIFY_EMAIL_FROM) is not set, so email notifications are off: " +
		"they can't be sent without a sender"
	tbl := []struct {
		name string
		args []string
		errs []string
	}{
		{"no email", nil, nil},
		{"email login with sender", []string{"--auth.email.enable", "--auth.email.from=from@example.org"}, nil},
		{"email login", []string{"--auth.email.enable"}, []string{authErr}},
		{"user email notifications", []string{"--notify.users=email"}, []string{notifyErr}},
		{"admin email notifications", []string{"--notify.admins=email"}, []string{notifyErr}},
		{"notifications with sender", []string{"--notify.users=email", "--notify.email.from_address=from@example.org"}, nil},
		{"blank senders", []string{"--auth.email.enable", "--auth.email.from= ", "--notify.admins=email", "--notify.email.from_address= "},
			[]string{authErr, notifyErr}},
		{"both", []string{"--auth.email.enable", "--notify.users=email"}, []string{authErr, notifyErr}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			opts := ServerCommand{}
			parseCmd(t, &opts, "https://demo.remark42.com", tt.args...)
			err := opts.checkEmailSenders()
			if tt.errs == nil {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, strings.Join(tt.errs, "\n"))
		})
	}
}

func TestServerApp_Shutdown(t *testing.T) {
	app, ctx, cancel := prepServerApp(t, nil)

	// cancel once the server actually answers, so the test measures shutdown and not startup.
	// the deferred cancel also covers a failed wait, keeping app.run from racing the next test
	errCh := make(chan error, 1)
	go func() { errCh <- app.run(ctx) }()
	defer cancel()
	waitForHTTPServerStart(t, app.Port)
	cancel()

	select {
	case err := <-errCh:
		assert.NoError(t, err)
	case <-time.After(serverStopTimeout):
		t.Fatal("server app did not stop after context cancel")
	}
	app.Wait()
}

// TestServerApp_RunWaitsForHTTPShutdown checks run returns only after the http server's shutdown has ended.
// A connection that has sent nothing keeps the shutdown waiting for its deadline, while the server's
// Run returns as soon as the shutdown starts
func TestServerApp_RunWaitsForHTTPShutdown(t *testing.T) {
	app, ctx, cancel := prepServerApp(t, nil)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- app.run(ctx) }()
	waitForHTTPServerStart(t, app.Port)

	d := net.Dialer{}
	conn, err := d.DialContext(t.Context(), "tcp", fmt.Sprintf("127.0.0.1:%d", app.Port))
	require.NoError(t, err)
	defer conn.Close()
	waitForHTTPServerStart(t, app.Port) // the server accepts in order, so once a later request is answered it holds conn
	cancel()

	select {
	case err := <-errCh:
		require.NoError(t, err)
	case <-time.After(serverStopTimeout):
		t.Fatal("server app did not stop after context cancel")
	}
	buf := make([]byte, 8<<20)
	stacks := string(buf[:runtime.Stack(buf, true)])
	assert.NotContains(t, stacks, "(*Rest).Shutdown", "run returned while the http server was still shutting down")
}

// loopingExporter exports the site again and again, as an export of a large site reads one topic after another,
// until an export fails. It closes started on the first call and sends the error the loop ended with to done
type loopingExporter struct {
	migrator.Exporter
	started chan struct{}
	done    chan error
}

func (l loopingExporter) Export(w io.Writer, siteID string) (int, error) {
	close(l.started)
	for {
		if _, err := l.Exporter.Export(w, siteID); err != nil {
			l.done <- err
			return 0, err
		}
	}
}

// TestServerApp_ShutdownStopsExportBeforeStoresClose checks that an export still running when the http drain
// deadline passes is stopped at its next write, and that run waits for it before closing the stores it reads.
// A streamed export writes to the connection, a file export to a buffer in memory
func TestServerApp_ShutdownStopsExportBeforeStoresClose(t *testing.T) {
	for _, mode := range []string{"stream", "file"} {
		t.Run(mode, func(t *testing.T) {
			app, ctx, cancel := prepServerApp(t, nil)
			defer cancel()
			exporter := loopingExporter{Exporter: app.restSrv.Migrator.NativeExporter, started: make(chan struct{}), done: make(chan error, 1)}
			app.restSrv.Migrator.NativeExporter = exporter
			errCh := make(chan error, 1)
			go func() { errCh <- app.run(ctx) }()
			waitForHTTPServerStart(t, app.Port)

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
				fmt.Sprintf("http://localhost:%d/api/v1/admin/export?site=remark&mode=%s", app.Port, mode), http.NoBody)
			require.NoError(t, err)
			req.SetBasicAuth("admin", "password")
			clientDone := make(chan struct{})
			defer func() { <-clientDone }()
			go func() {
				defer close(clientDone)
				resp, doErr := http.DefaultClient.Do(req)
				if doErr != nil {
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body) // reads until the server ends the response or drops the connection
				_ = resp.Body.Close()
			}()
			select {
			case <-exporter.started:
			case <-time.After(serverStopTimeout):
				t.Fatal("the export did not start")
			}
			cancel()

			select {
			case err = <-errCh:
				require.NoError(t, err)
			case <-time.After(serverStopTimeout):
				t.Fatal("server app did not stop after context cancel")
			}
			select {
			case err = <-exporter.done:
				// a streamed export can lose the race between its context check and the closed connection
				stopped := errors.Is(err, context.Canceled) || mode == "stream" && errors.Is(err, net.ErrClosed)
				assert.True(t, stopped, "the export is stopped by its canceled request, not by a closed store: %v", err)
			default:
				assert.Fail(t, "the export was still running when run returned and its stores were closed")
				<-exporter.done // the closed store ends it
			}
		})
	}
}

// TestServerApp_RunStopsHTTPWhenHTTPSCannotStart checks that with ssl, when the https server fails to start
// while the plain http one serves, run shuts that one down too
func TestServerApp_RunStopsHTTPWhenHTTPSCannotStart(t *testing.T) {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(context.Background(), "tcp", ":0") // held for the whole test, on all interfaces as the https server binds
	require.NoError(t, err)
	defer ln.Close()
	sslPort := ln.Addr().(*net.TCPAddr).Port
	app, ctx, cancel := prepServerApp(t, func(o ServerCommand) ServerCommand {
		o.SSL.Type, o.SSL.Port, o.SSL.Cert, o.SSL.Key = "static", sslPort, "testdata/cert.pem", "testdata/key.pem"
		return o
	})
	defer cancel()

	errCh := make(chan error, 1)
	go func() { errCh <- app.run(ctx) }()
	select {
	case err := <-errCh:
		assert.ErrorContains(t, err, "rest server failed", "the failed https listener is returned")
	case <-time.After(serverStopTimeout):
		t.Fatal("server app did not return after its https server failed to start")
	}
	app.Wait()

	// the http redirect server must be gone: its port can be bound again once its listener is closed
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		l, err := lc.Listen(context.Background(), "tcp", fmt.Sprintf(":%d", app.Port))
		if !assert.NoError(c, err, "the http port is still held after run returned") {
			return
		}
		_ = l.Close()
	}, serverStopTimeout, serverStartPoll)
}

// TestServerApp_RunReturnsWhenServerCannotStart checks run returns the error when the http server stops on its
// own, here because the port is taken, while the context is still live
func TestServerApp_RunReturnsWhenServerCannotStart(t *testing.T) {
	app, ctx, cancel := prepServerApp(t, nil)
	defer cancel()
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", fmt.Sprintf(":%d", app.Port)) // the address run binds, all interfaces
	require.NoError(t, err)
	defer ln.Close()

	errCh := make(chan error, 1)
	go func() { errCh <- app.run(ctx) }()
	select {
	case err := <-errCh:
		assert.ErrorContains(t, err, "rest server failed", "the failed http listener is returned")
	case <-time.After(serverStopTimeout):
		t.Fatal("server app did not return after its http server failed to start")
	}
	app.Wait()
}

// TestServerApp_ShutdownCommitsPictures checks a picture of a comment still in its edit window is
// committed when the server stops, before the data store the commit reads the comment from is closed
func TestServerApp_ShutdownCommitsPictures(t *testing.T) {
	dir := t.TempDir()
	images, staging := filepath.Join(dir, "images"), filepath.Join(dir, "staging")
	app, ctx, cancel := prepServerApp(t, func(o ServerCommand) ServerCommand {
		o.Image.FS.Path, o.Image.FS.Staging, o.Image.FS.Partitions = images, staging, 0 // pictures at <dir>/<user>/<id>
		o.EditDuration = time.Hour                                                      // the edit window outlasts the test, so only the shutdown commits
		return o
	})
	errCh := make(chan error, 1)
	go func() { errCh <- app.run(ctx) }()
	defer cancel()
	waitForHTTPServerStart(t, app.Port)
	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	pic, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
	require.NoError(t, err)
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	fw, err := mw.CreateFormFile("file", "pic.png")
	require.NoError(t, err)
	_, err = fw.Write(pic)
	require.NoError(t, err)
	require.NoError(t, mw.Close())
	req, err := http.NewRequest("POST", fmt.Sprintf("http://localhost:%d/api/v1/picture", app.Port), body)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.SetBasicAuth("admin", "password")
	resp, err := client.Do(req)
	require.NoError(t, err)
	var uploaded struct{ ID string }
	err = json.NewDecoder(resp.Body).Decode(&uploaded)
	_ = resp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NotEmpty(t, uploaded.ID)

	text := fmt.Sprintf("![pic](%s/api/v1/picture/%s)", app.RemarkURL, uploaded.ID)
	commentJSON, err := json.Marshal(map[string]any{"text": text, "locator": map[string]string{"url": "https://radio-t.com/blah1", "site": "remark"}})
	require.NoError(t, err)
	req, err = http.NewRequest("POST", fmt.Sprintf("http://localhost:%d/api/v1/comment?site=remark", app.Port), bytes.NewReader(commentJSON))
	require.NoError(t, err)
	req.SetBasicAuth("admin", "password")
	resp, err = client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	cancel()
	select {
	case err = <-errCh:
		require.NoError(t, err)
	case <-time.After(serverStopTimeout):
		t.Fatal("server app did not stop after context cancel")
	}
	app.Wait()

	_, err = os.Stat(filepath.Join(images, uploaded.ID))
	assert.NoError(t, err, "picture committed")
	_, err = os.Stat(filepath.Join(staging, uploaded.ID))
	assert.True(t, os.IsNotExist(err), "picture moved out of staging, %v", err)
}

// TestServerApp_ImageProxySignedURLs posts a comment with an image the proxy serves and requests the url it
// came back with: the proxy accepts its signature, and refuses the url without it. The image's address is
// private, so the proxy refuses to fetch it and answers 404 once the signature is accepted
func TestServerApp_ImageProxySignedURLs(t *testing.T) {
	app, ctx, cancel := prepServerApp(t, func(o ServerCommand) ServerCommand {
		o.ImageProxy.HTTP2HTTPS = true
		return o
	})
	errCh := make(chan error, 1)
	go func() { errCh <- app.run(ctx) }()
	defer func() {
		cancel()
		<-errCh
		app.Wait()
	}()
	waitForHTTPServerStart(t, app.Port)
	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	req, err := http.NewRequest("POST", fmt.Sprintf("http://localhost:%d/api/v1/comment?site=remark", app.Port),
		strings.NewReader(`{"text": "![](http://10.0.0.1/pic.png)", "locator":{"url": "https://radio-t.com/blah1", "site": "remark"}}`))
	require.NoError(t, err)
	req.SetBasicAuth("admin", "password")
	resp, err := client.Do(req)
	require.NoError(t, err)
	var comment struct{ Text string }
	err = json.NewDecoder(resp.Body).Decode(&comment)
	_ = resp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	m := regexp.MustCompile(`src="([^"]+)"`).FindStringSubmatch(comment.Text)
	require.Len(t, m, 2, comment.Text)
	signed, err := url.Parse(html.UnescapeString(m[1]))
	require.NoError(t, err)
	require.Equal(t, "/api/v1/img", signed.Path, comment.Text)
	require.NotEmpty(t, signed.Query().Get("sig"), comment.Text)

	status := func(query string) int {
		r, e := client.Get(fmt.Sprintf("http://localhost:%d/api/v1/img?%s", app.Port, query))
		require.NoError(t, e)
		_ = r.Body.Close()
		return r.StatusCode
	}
	assert.Equal(t, http.StatusNotFound, status(signed.RawQuery), "the signed url passes the signature check")
	assert.Equal(t, http.StatusForbidden, status("src="+signed.Query().Get("src")), "the url without the signature is refused")
}

func TestServerApp_ActivateBackupStopWaitsForExport(t *testing.T) {
	loc := t.TempDir()
	exp := &endlessExporter{started: make(chan struct{})}
	app := &serverApp{ServerCommand: &ServerCommand{Sites: []string{"site1"}, BackupLocation: loc, MaxBackupFiles: 3},
		exporter: exp}
	stop := app.activateBackup(t.Context())
	defer stop()

	select {
	case <-exp.started: // the backup at start is running
	case <-time.After(serverStartTimeout):
		t.Fatal("the backup at start did not begin")
	}
	stop()
	assert.True(t, exp.stopped.Load(), "stop returns only after the export in progress has ended")
	ff, err := os.ReadDir(loc)
	require.NoError(t, err)
	assert.Empty(t, ff, "the stopped export leaves no file behind")
}

func TestWaitGroupTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wg sync.WaitGroup
		release := make(chan struct{})
		wg.Go(func() { <-release })

		start := time.Now()
		assert.False(t, waitGroupTimeout(&wg, backupStopWait), "gives up on a group that does not finish")
		assert.Equal(t, backupStopWait, time.Since(start), "after the whole wait")

		close(release)
		assert.True(t, waitGroupTimeout(&wg, backupStopWait), "a finished group is reported at once")
	})
}

// endlessExporter writes until a write fails, the way an export of a large site outlasts a shutdown
type endlessExporter struct {
	started chan struct{}
	stopped atomic.Bool
}

func (e *endlessExporter) Export(w io.Writer, _ string) (int, error) {
	close(e.started)
	for {
		if _, err := w.Write([]byte("comment\n")); err != nil {
			e.stopped.Store(true)
			return 0, err
		}
		time.Sleep(time.Millisecond) // keeps the gzip stream small while the test stops the backup
	}
}

// TestServerApp_ClaimsUpd covers the hook the authenticator runs on every token mint, refresh
// included: it stamps admin, blocked and email onto the claims and blocks impersonation of a
// restricted name. Calling the updater directly keeps it independent of when a token expires.
func TestServerApp_ClaimsUpd(t *testing.T) {
	// the app owns stores and services that only run closes, so it goes through the usual
	// lifecycle here rather than being built and abandoned
	app := startServerApp(t, nil)

	upd := app.restSrv.Authenticator.TokenService().ClaimsUpd
	require.NotNil(t, upd, "claims updater wired into the token service")

	claimsFor := func(id, name string) token.Claims {
		return token.Claims{
			Audience: jwt.ClaimStrings{"remark"},
			User:     &token.User{ID: id, Name: name},
		}
	}

	t.Run("plain user gets no attributes", func(t *testing.T) {
		res := upd.Update(claimsFor("provider1_dev", "developer"))
		assert.False(t, res.User.IsAdmin(), "not an admin")
		assert.False(t, res.User.BoolAttr("blocked"), "not blocked")
		assert.Empty(t, res.User.Email, "no email on file")
	})

	t.Run("admin from the admin store", func(t *testing.T) {
		res := upd.Update(claimsFor("id1", "admin one"))
		assert.True(t, res.User.IsAdmin(), "id1 is listed as admin")
	})

	t.Run("blocked user carries the blocked attribute", func(t *testing.T) {
		require.NoError(t, app.restSrv.DataService.SetBlock("remark", "blocked_user", true, time.Hour))
		res := upd.Update(claimsFor("blocked_user", "blocked"))
		assert.True(t, res.User.BoolAttr("blocked"), "block is reflected on refresh")
	})

	t.Run("email is read from the store", func(t *testing.T) {
		_, err := app.restSrv.DataService.SetUserEmail("remark", "with_email", "user@example.com")
		require.NoError(t, err)
		res := upd.Update(claimsFor("with_email", "someone"))
		assert.Equal(t, "user@example.com", res.User.Email)
	})

	t.Run("anonymous impersonating a restricted name is blocked", func(t *testing.T) {
		res := upd.Update(claimsFor("anonymous_x", " UmpUtun "))
		assert.True(t, res.User.BoolAttr("blocked"), "restricted name matched case and space insensitively")
	})

	t.Run("email user impersonating a restricted name is blocked", func(t *testing.T) {
		res := upd.Update(claimsFor("email_x", "bobuk"))
		assert.True(t, res.User.BoolAttr("blocked"))
	})

	// regression: the block was logged with the whole user, notification email included. The line is
	// checked through impersonationLogLine and not by capturing the log: the app's backup goroutine
	// logs on its own schedule, so replacing the global logger while the app runs is a data race.
	t.Run("impersonation is logged without the email", func(t *testing.T) {
		_, err := app.restSrv.DataService.SetUserEmail("remark", "email_y", "secret.person@example.com")
		require.NoError(t, err)
		res := upd.Update(claimsFor("email_y", "bobuk"))
		require.True(t, res.User.BoolAttr("blocked"))
		require.Equal(t, "secret.person@example.com", res.User.Email, "the blocked user carries the email")
		assert.Equal(t, "[INFO] blocked email_y (bobuk), attempt to impersonate (restricted names)",
			impersonationLogLine(res.User))
	})

	t.Run("regular user may carry a restricted name", func(t *testing.T) {
		res := upd.Update(claimsFor("provider1_someone", "umputun"))
		assert.False(t, res.User.BoolAttr("blocked"), "only anonymous and email logins are checked")
	})

	t.Run("claims without a user pass through", func(t *testing.T) {
		res := upd.Update(token.Claims{Audience: jwt.ClaimStrings{"remark"}})
		assert.Nil(t, res.User)
	})

	t.Run("claims without exactly one audience pass through", func(t *testing.T) {
		c := claimsFor("id1", "admin one")
		c.Audience = jwt.ClaimStrings{"remark", "second"}
		res := upd.Update(c)
		assert.False(t, res.User.IsAdmin(), "attributes need a single audience to resolve the site")
	})
}

func TestServerApp_MainSignal(t *testing.T) {
	sigErr := make(chan error, 1)

	s := ServerCommand{}
	port := chooseUnusedPort(t)
	tmp := t.TempDir()
	args := []string{"test", "--store.bolt.path=" + tmp + "/xyz", "--backup=" + tmp, "--avatar.type=bolt",
		"--avatar.bolt.file=" + tmp + "/ava-test.db", "--port=" + strconv.Itoa(port), "--image.fs.path=" + tmp}
	parseCmd(t, &s, "https://demo.remark42.com", args...)
	// the signal goes out only once the server answers: SIGTERM landing before the handler is
	// installed kills the test process, so a wait that timed out reports instead of sending it
	go func() {
		started := waitForServerPort(port, serverStartTimeout)
		// signal either way: Execute blocks until it gets one, so bailing out here would hang
		// the test until the package timeout instead of failing with the reason
		killErr := syscall.Kill(syscall.Getpid(), syscall.SIGTERM)
		if !started {
			killErr = fmt.Errorf("server on port %d didn't start", port)
		}
		sigErr <- killErr
	}()

	err := s.Execute(args)
	assert.NoError(t, err, "execute should be without errors")
	require.NoError(t, <-sigErr, "SIGTERM not delivered")
}

func TestServerApp_RunCanceledBeforeRESTStart(t *testing.T) {
	app, ctx, cancel := prepServerApp(t, nil)
	cancel()

	errCh := make(chan error, 1)
	go func() { errCh <- app.run(ctx) }()

	// the budget is generous on purpose: the assertion is that run exits rather than hangs, and
	// store construction can take a while on a loaded runner
	select {
	case err := <-errCh:
		require.NoError(t, err)
		app.Wait()
	case <-time.After(serverStartTimeout):
		waitForHTTPServerStart(t, app.Port)
		app.restSrv.Shutdown()
		select {
		case <-errCh:
			app.Wait()
		case <-time.After(serverStartTimeout):
			t.Fatal("server app did not stop after forced REST shutdown")
		}
		t.Fatal("server app should exit when context is canceled before REST server starts")
	}
}

func TestServerApp_DeprecatedArgs(t *testing.T) {
	s := ServerCommand{}
	args := []string{
		"test",
		"--notify.type=email",
		"--notify.type=telegram",
		"--notify.users=none",
		"--notify.admins=none",
		"--img-proxy",
		"--notify.email.notify_admin",
		"--auth.email.host=smtp.example.org",
		"--auth.email.port=666",
		"--auth.email.tls",
		"--auth.email.user=test_user",
		"--auth.email.passwd=test_password",
		"--auth.email.timeout=15s",
		"--auth.email.template=file.tmpl",
		"--notify.telegram.token=abcd",
		"--notify.telegram.timeout=3m",
		"--notify.telegram.api=http://example.org/bot",
		"--auth.twitter.cid=123",
		"--auth.twitter.csec=456",
	}
	assert.Empty(t, s.SMTP.Host)
	assert.Empty(t, s.SMTP.Port)
	assert.Empty(t, s.SMTP.TLS)
	assert.Empty(t, s.SMTP.Username)
	assert.Empty(t, s.SMTP.Password)
	assert.Empty(t, s.SMTP.TimeOut)
	parseCmd(t, &s, "https://demo.remark42.com", args...)
	deprecatedFlags := s.HandleDeprecatedFlags()
	assert.ElementsMatch(t,
		[]DeprecatedFlag{
			{Old: "auth.email.host", New: "smtp.host", Version: "1.5"},
			{Old: "auth.email.port", New: "smtp.port", Version: "1.5"},
			{Old: "auth.email.tls", New: "smtp.tls", Version: "1.5"},
			{Old: "auth.email.user", New: "smtp.username", Version: "1.5"},
			{Old: "auth.email.passwd", New: "smtp.password", Version: "1.5"},
			{Old: "auth.email.timeout", New: "smtp.timeout", Version: "1.5"},
			{Old: "auth.email.template", Version: "1.5"},
			{Old: "img-proxy", New: "image-proxy.http2https", Version: "1.5"},
			{Old: "notify.email.notify_admin", New: "notify.admins=email", Version: "1.9"},
			{Old: "notify.type", New: "notify.(users|admins)", Version: "1.9"},
			{Old: "notify.telegram.token", New: "telegram.token", Version: "1.9"},
			{Old: "notify.telegram.timeout", New: "telegram.timeout", Version: "1.9"},
			{Old: "notify.telegram.api", New: "telegram.api-url", Version: "1.9"},
		},
		deprecatedFlags)
	assert.Equal(t, "smtp.example.org", s.SMTP.Host)
	assert.Equal(t, 666, s.SMTP.Port)
	assert.Equal(t, true, s.SMTP.TLS)
	assert.Equal(t, "test_user", s.SMTP.Username)
	assert.Equal(t, "test_password", s.SMTP.Password)
	assert.Equal(t, 15*time.Second, s.SMTP.TimeOut)
	assert.Equal(t, "http://example.org", s.Telegram.APIURL)
}

// findDeprecatedFlagsCollisions returns the entries of HandleDeprecatedFlags reported as collisions
func (s *ServerCommand) findDeprecatedFlagsCollisions() []DeprecatedFlag {
	var res []DeprecatedFlag
	for _, f := range s.HandleDeprecatedFlags() {
		if f.Collision {
			res = append(res, f)
		}
	}
	return res
}

func TestServerApp_DeprecatedArgsCollisions(t *testing.T) {
	s := ServerCommand{}
	args := []string{
		"test",
		"--auth.email.host=smtp-old.example.org",
		"--smtp.host=smtp-new.example.org",
		"--auth.email.port=666",
		"--smtp.port=999",
		"--auth.email.user=test_user",
		"--smtp.username=new_test_user",
		"--auth.email.passwd=test_password",
		"--smtp.password=new_test_password",
		"--auth.email.timeout=15s",
		"--smtp.timeout=20s",
		"--notify.type=telegram",
		"--notify.users=telegram",
		"--notify.admins=none",
		"--notify.telegram.token=abcd",
		"--telegram.token=dcba",
		"--notify.telegram.timeout=3m",
		"--telegram.timeout=5m",
		"--notify.telegram.api=http://old.example.org/bot",
		"--telegram.api-url=http://new.example.org",
	}
	parseCmd(t, &s, "https://demo.remark42.com", args...)
	deprecatedFlagsCollisions := s.findDeprecatedFlagsCollisions()
	assert.ElementsMatch(t,
		[]DeprecatedFlag{
			{Old: "notify.type", New: "notify.(users|admins)", Collision: true},
			{Old: "auth.email.host", New: "smtp.host", Collision: true},
			{Old: "auth.email.port", New: "smtp.port", Collision: true},
			{Old: "auth.email.user", New: "smtp.username", Collision: true},
			{Old: "auth.email.passwd", New: "smtp.password", Collision: true},
			{Old: "auth.email.timeout", New: "smtp.timeout", Collision: true},
			{Old: "notify.telegram.token", New: "telegram.token", Collision: true},
			{Old: "notify.telegram.timeout", New: "telegram.timeout", Collision: true},
			{Old: "notify.telegram.api", New: "telegram.api-url", Collision: true},
		},
		deprecatedFlagsCollisions)

	// an old flag next to an empty new one is no collision; without a shell, "--smtp.host=''"
	// would set the host to the two quote characters
	s = ServerCommand{}
	parseCmd(t, &s, "https://demo.remark42.com", "test", "--auth.email.host=smtp-old.example.org", "--smtp.host=")
	deprecatedFlagsCollisions = s.findDeprecatedFlagsCollisions()
	assert.Empty(t, deprecatedFlagsCollisions)
}

func Test_ACMEEmail(t *testing.T) {
	tbl := []struct {
		name, url string
		args      []string
		want      string
	}{
		{name: "from remark url", url: "https://remark.com:443", want: "admin@remark.com"},
		{name: "acme email set", url: "https://remark.com", args: []string{"--ssl.acme-email=adminname@adminhost.com"},
			want: "adminname@adminhost.com"},
		{name: "shared admin email", url: "https://remark.com", args: []string{"--admin.type=shared", "--admin.shared.email=superadmin@admin.com"},
			want: "superadmin@admin.com"},
		{name: "shared admin without email", url: "https://remark.com:443", args: []string{"--admin.type=shared"},
			want: "admin@remark.com"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			cmd := ServerCommand{}
			parseCmd(t, &cmd, tt.url, append([]string{"--ssl.type=auto"}, tt.args...)...)
			cfg, err := cmd.makeSSLConfig()
			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.ACMEEmail)
		})
	}
}

func TestServerAuthHooks(t *testing.T) {
	app := startServerApp(t, nil)

	// make a token for user dev. nothing here checks expiry, so the lifetime only has to
	// outlast the whole test
	tkService := app.restSrv.Authenticator.TokenService()
	tkService.TokenDuration = time.Hour

	claims := token.Claims{
		Audience:  jwt.ClaimStrings{"remark"},
		Issuer:    "remark",
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		NotBefore: jwt.NewNumericDate(time.Now().Add(-1 * time.Minute)),
		User: &token.User{
			ID:   "github_dev",
			Name: "developer one",
		},
	}
	tk, err := tkService.Token(claims)
	require.NoError(t, err)

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	// do sends one request with the token, or with the admin's basic auth for tkn "admin", and
	// returns the status and the body
	do := func(method, path, body, tkn string) (int, string) {
		t.Helper()
		req, e := http.NewRequest(method, fmt.Sprintf("http://localhost:%d%s", app.Port, path), strings.NewReader(body))
		require.NoError(t, e)
		if tkn == "admin" {
			req.SetBasicAuth("admin", "password")
		} else {
			req.Header.Set("X-JWT", tkn)
		}
		resp, e := client.Do(req)
		require.NoError(t, e)
		b, e := io.ReadAll(resp.Body)
		require.NoError(t, e)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, string(b)
	}
	comment := func(postURL string) string {
		return `{"text": "test 123", "locator":{"url": "` + postURL + `", "site": "remark"}}`
	}
	const addComment = "/api/v1/comment?site=remark"

	status, body := do(http.MethodPost, addComment, comment("https://radio-t.com/p/2018/12/29/podcast-630/"), tk)
	assert.Equal(t, http.StatusCreated, status, "non-blocked user able to post, %s", body)

	// try to add comment with no-aud claim
	// the token service refuses to issue it, so sign it the way a holder of the secret could
	badClaimsNoAud := claims
	badClaimsNoAud.Audience = jwt.ClaimStrings{""}
	_, err = tkService.Token(badClaimsNoAud)
	require.Error(t, err, "token service must not issue a token with an empty audience")
	status, body = do(http.MethodPost, addComment, comment("https://radio-t.com/p/2018/12/29/podcast-631/"), signRawToken(t, badClaimsNoAud))
	assert.Equal(t, http.StatusUnauthorized, status, "user without aud claim rejected, %s", body)

	// a token for a site this instance does not serve is neither issued nor accepted
	badClaimsOtherSite := claims
	badClaimsOtherSite.Audience = jwt.ClaimStrings{"<b>other</b>"}
	_, err = tkService.Token(badClaimsOtherSite)
	require.Error(t, err, "token service must not issue a token for a site it does not serve")
	status, body = do(http.MethodGet, "/api/v1/user?site="+url.QueryEscape("<b>other</b>"), "", signRawToken(t, badClaimsOtherSite))
	assert.Equal(t, http.StatusUnauthorized, status, "token for a site not served rejected, %s", body)

	// the auth package matches audiences ignoring case, so it issues this token, but the bolt store
	// keys sites by the exact name and the session must not be accepted
	tkOtherCase, err := tkService.Token(func() token.Claims { c := claims; c.Audience = jwt.ClaimStrings{"REMARK"}; return c }())
	require.NoError(t, err)
	status, body = do(http.MethodGet, "/api/v1/user?site=REMARK", "", tkOtherCase)
	assert.Equal(t, http.StatusUnauthorized, status, "token for a differently cased site rejected, %s", body)

	// try to add comment with multiple auds
	badClaimsMultipleAud := claims
	badClaimsMultipleAud.Audience = jwt.ClaimStrings{"remark", "second_aud"}
	tkMultipleAuds, err := tkService.Token(badClaimsMultipleAud)
	require.NoError(t, err)
	status, body = do(http.MethodPost, addComment, comment("https://radio-t.com/p/2018/12/29/podcast-631/"), tkMultipleAuds)
	assert.Equal(t, http.StatusUnauthorized, status, "user with multiple auds claim rejected, %s", body)

	// try to add comment without user set
	badClaimsNoUser := claims
	badClaimsNoUser.User = nil
	tkNoUser, err := tkService.Token(badClaimsNoUser)
	require.NoError(t, err)
	status, body = do(http.MethodPost, addComment, comment("https://radio-t.com/p/2018/12/29/podcast-631/"), tkNoUser)
	assert.Equal(t, http.StatusUnauthorized, status, "user without user information rejected, %s", body)

	// a delete-me token, as the endpoint issues it, is a deletion request for the admin and not a session
	status, body = do(http.MethodPost, "/api/v1/deleteme?site=remark", "", tk)
	require.Equal(t, http.StatusOK, status, body)
	deleteMe := struct {
		Token string `json:"token"`
	}{}
	require.NoError(t, json.Unmarshal([]byte(body), &deleteMe))
	require.NotEmpty(t, deleteMe.Token)
	for _, probe := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/user?site=remark", ""},
		{http.MethodPost, addComment, comment("https://radio-t.com/p/2018/12/29/podcast-632/")},
	} {
		status, body = do(probe.method, probe.path, probe.body, deleteMe.Token)
		assert.Equal(t, http.StatusUnauthorized, status, "delete-me token rejected on %s %s, %s", probe.method, probe.path, body)
	}

	// block user github_dev as admin
	status, body = do(http.MethodPut, "/api/v1/admin/user/github_dev?site=remark&block=1&ttl=240h", "", "admin")
	assert.Equal(t, http.StatusOK, status, "user github_dev blocked, %s", body)

	// try add a comment with blocked user
	status, body = do(http.MethodPost, addComment, comment("https://radio-t.com/blah1"), tk)
	assert.Equal(t, http.StatusForbidden, status, "blocked user can't post, %s", body)
}

// TestServerApp_BlockEndsSessionWithExpiredToken covers a session cookie kept from before a block.
// The token in a cookie is refreshed when it has expired, and the block shows up only in the
// refreshed claims, so a request with the old cookie has to be refused on those
func TestServerApp_BlockEndsSessionWithExpiredToken(t *testing.T) {
	app := startServerApp(t, nil)

	// expiredToken signs a session token of the user that expired a minute ago, with id as its xsrf
	// token. It is signed as it is: the token service would bring the claims up to date first, and
	// the token has to say what one issued before the block or the restriction says
	expiredToken := func(id string, user token.User) string {
		t.Helper()
		return signRawToken(t, token.Claims{
			ID:        id,
			Audience:  jwt.ClaimStrings{"remark"},
			Issuer:    "remark42",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute)),
			NotBefore: jwt.NewNumericDate(time.Now().Add(-time.Hour)),
			User:      &user,
		})
	}

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	// getUser asks who the cookie's user is, as a client that never stores the refreshed cookie
	getUser := func(id, tkn string) (status int, body string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://localhost:%d/api/v1/user?site=remark", app.Port), http.NoBody)
		require.NoError(t, err)
		req.AddCookie(&http.Cookie{Name: "JWT", Value: tkn})
		req.Header.Set("X-XSRF-TOKEN", id)
		resp, err := client.Do(req)
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, string(b)
	}

	dev := token.User{ID: "github_dev", Name: "developer one"}
	refreshedBefore, neverRefreshed := expiredToken("id-1", dev), expiredToken("id-2", dev)

	status, body := getUser("id-1", refreshedBefore)
	require.Equal(t, http.StatusOK, status, "expired token of a user who is not blocked is refreshed, %s", body)
	status, body = getUser("id-1", refreshedBefore)
	require.Equal(t, http.StatusOK, status, "and once more, from the refresh cache, %s", body)
	_, cached := app.authRefreshCache.Get(refreshedBefore)
	require.True(t, cached, "the refresh of the first cookie is cached")
	_, cached = app.authRefreshCache.Get(neverRefreshed)
	require.False(t, cached, "the second cookie has not been refreshed")

	req, err := http.NewRequest(http.MethodPut,
		fmt.Sprintf("http://localhost:%d/api/v1/admin/user/github_dev?site=remark&block=1&ttl=240h", app.Port), http.NoBody)
	require.NoError(t, err)
	req.SetBasicAuth("admin", "password")
	resp, err := client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, "user github_dev blocked")

	status, body = getUser("id-1", refreshedBefore)
	assert.Equal(t, http.StatusUnauthorized, status, "cookie refreshed before the block, its refresh still cached, %s", body)
	status, body = getUser("id-2", neverRefreshed)
	assert.Equal(t, http.StatusUnauthorized, status, "cookie not seen since before the block, %s", body)
	status, body = getUser("id-2", neverRefreshed)
	assert.Equal(t, http.StatusUnauthorized, status, "the same cookie sent again, %s", body)

	// a token that says blocked stays refused, whatever the store says now, as it is before it expires
	wasBlocked := token.User{ID: "github_other", Name: "developer two"}
	wasBlocked.SetBoolAttr("blocked", true)
	status, body = getUser("id-5", expiredToken("id-5", wasBlocked))
	assert.Equal(t, http.StatusUnauthorized, status, "expired token issued during a block, the user not blocked any more, %s", body)

	// a name restricted after the cookie was issued is marked as blocked at the refresh only
	status, body = getUser("id-3", expiredToken("id-3", token.User{ID: "email_1234", Name: "Umputun"}))
	assert.Equal(t, http.StatusUnauthorized, status, "email user under a restricted name, %s", body)
	status, body = getUser("id-4", expiredToken("id-4", token.User{ID: "email_5678", Name: "somebody"}))
	assert.Equal(t, http.StatusOK, status, "email user under another name, %s", body)
}

func TestUpdatePaidSub(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	// user returns a Patreon user as the claims updater gets it: without the "blocked" attribute straight
	// from the provider at a sign-in, with it on a refresh
	user := func(paid, refresh bool, until time.Time) *token.User {
		u := &token.User{ID: "patreon_1234", Name: "subscriber"}
		u.SetPaidSub(paid)
		if refresh {
			u.SetBoolAttr("blocked", false)
		}
		if !until.IsZero() {
			rest.SetPaidSubUntil(u, until)
		}
		return u
	}

	tbl := []struct {
		name     string
		user     *token.User
		paid     bool
		paidTill time.Time // zero for no paid status
	}{
		{name: "sign-in as a subscriber", user: user(true, false, time.Time{}), paid: true, paidTill: now.Add(14 * 24 * time.Hour)},
		{name: "sign-in again restarts the period", user: user(true, false, now.Add(-time.Hour)), paid: true,
			paidTill: now.Add(14 * 24 * time.Hour)},
		{name: "sign-in without a subscription", user: user(false, false, time.Time{})},
		{name: "refresh within the period keeps its end", user: user(true, true, now.Add(time.Hour)), paid: true, paidTill: now.Add(time.Hour)},
		{name: "refresh at the end", user: user(true, true, now)},
		{name: "refresh after the end", user: user(true, true, now.Add(-time.Hour))},
		{name: "refresh of a token without an end", user: user(true, true, time.Time{})},
		{name: "refresh without a subscription", user: user(false, true, time.Time{})},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			updatePaidSub(tt.user, now)
			assert.Equal(t, tt.paid, tt.user.IsPaidSub(), "paid status")
			if tt.paidTill.IsZero() {
				assert.False(t, rest.PaidSubActive(*tt.user, now), "no paid status running")
				return
			}
			assert.True(t, rest.PaidSubActive(*tt.user, tt.paidTill.Add(-time.Second)), "paid status runs until its end")
			assert.False(t, rest.PaidSubActive(*tt.user, tt.paidTill), "and stops there")
		})
	}
}

// TestServerApp_PatreonPaidStatusPeriod covers the paid status in subscribers-only mode, which Patreon
// reports at the sign-in only: it counts for two weeks from then, also for a client that keeps sending a
// session cookie from before and never stores the refreshed one
func TestServerApp_PatreonPaidStatusPeriod(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.SubscribersOnly = true
		o.UpdateLimit = 100
		return o
	})

	// paidToken signs a Patreon subscriber's session token, issued and refreshed by remark42 before, so
	// with the "blocked" attribute; until is the end of the paid status, none when zero
	paidToken := func(id string, expires, until time.Time) string {
		t.Helper()
		u := token.User{ID: "patreon_" + id, Name: "subscriber " + id}
		u.SetPaidSub(true)
		u.SetBoolAttr("blocked", false)
		if !until.IsZero() {
			rest.SetPaidSubUntil(&u, until)
		}
		return signRawToken(t, token.Claims{
			ID: id, Audience: jwt.ClaimStrings{"remark"}, Issuer: "remark42",
			ExpiresAt: jwt.NewNumericDate(expires), NotBefore: jwt.NewNumericDate(time.Now().Add(-time.Hour)),
			User: &u,
		})
	}

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	// preview asks for a comment preview, which subscribers-only mode keeps for subscribers, as a client
	// that never stores the refreshed cookie, and returns the session token the response sets, if any
	preview := func(id, tkn string) (status int, refreshed string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://localhost:%d/api/v1/preview?site=remark", app.Port),
			strings.NewReader(`{"text": "test 123", "locator":{"url": "https://radio-t.com/p/1/", "site": "remark"}}`))
		require.NoError(t, err)
		req.AddCookie(&http.Cookie{Name: "JWT", Value: tkn})
		req.Header.Set("X-XSRF-TOKEN", id)
		resp, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		for _, c := range resp.Cookies() {
			if c.Name == "JWT" {
				refreshed = c.Value
			}
		}
		return resp.StatusCode, refreshed
	}

	expired, valid := time.Now().Add(-time.Minute), time.Now().Add(5*time.Minute)
	day := 24 * time.Hour

	// refreshedUnpaid checks that the response refreshed the cookie into one without a paid status
	refreshedUnpaid := func(refreshed, msg string) {
		t.Helper()
		require.NotEmpty(t, refreshed, "%s: the expired cookie is refreshed", msg)
		claims, err := app.restSrv.Authenticator.TokenService().Parse(refreshed)
		require.NoError(t, err)
		assert.False(t, claims.User.IsPaidSub(), "%s: the refreshed cookie has no paid status", msg)
	}

	// a subscriber's cookie from before the limit names no end and is refreshed as unpaid, however often it
	// comes: the first request refreshes the cookie, the others get the refresh from the cache and no new cookie
	beforeLimit := paidToken("1", expired, time.Time{})
	status, refreshed := preview("1", beforeLimit)
	assert.Equal(t, http.StatusForbidden, status, "cookie from before the limit")
	refreshedUnpaid(refreshed, "cookie from before the limit")
	for i := range 2 {
		status, _ = preview("1", beforeLimit)
		assert.Equal(t, http.StatusForbidden, status, "cookie from before the limit sent again, request %d", i+2)
	}

	status, refreshed = preview("2", paidToken("2", expired, time.Now().Add(-day)))
	assert.Equal(t, http.StatusForbidden, status, "expired cookie whose paid status ended a day ago")
	refreshedUnpaid(refreshed, "expired cookie whose paid status ended a day ago")

	running := time.Now().Add(day).Truncate(time.Second)
	status, refreshed = preview("3", paidToken("3", expired, running))
	require.Equal(t, http.StatusOK, status, "expired cookie whose paid status runs for another day")
	require.NotEmpty(t, refreshed, "the expired cookie is refreshed")
	claims, err := app.restSrv.Authenticator.TokenService().Parse(refreshed)
	require.NoError(t, err)
	assert.True(t, rest.PaidSubActive(*claims.User, running.Add(-time.Second)), "the refresh keeps the end it found")
	assert.False(t, rest.PaidSubActive(*claims.User, running), "and does not move it")

	// an unexpired token is not refreshed, the end of its paid status is checked against the clock
	status, _ = preview("4", paidToken("4", valid, time.Now().Add(-time.Second)))
	assert.Equal(t, http.StatusForbidden, status, "token whose paid status ended while it was valid")
	status, _ = preview("5", paidToken("5", valid, time.Now().Add(day)))
	assert.Equal(t, http.StatusOK, status, "token whose paid status runs")

	// a sign-in: the token service gets the user as the provider made it, without remark42's attributes
	signIn := token.User{ID: "patreon_6", Name: "subscriber 6"}
	signIn.SetPaidSub(true)
	tkn, err := app.restSrv.Authenticator.TokenService().Token(token.Claims{
		Audience: jwt.ClaimStrings{"remark"}, ExpiresAt: jwt.NewNumericDate(valid),
		User: &signIn,
	})
	require.NoError(t, err)
	claims, err = app.restSrv.Authenticator.TokenService().Parse(tkn)
	require.NoError(t, err)
	assert.True(t, rest.PaidSubActive(*claims.User, time.Now().Add(14*day-time.Minute)), "paid status for two weeks from the sign-in")
	assert.False(t, rest.PaidSubActive(*claims.User, time.Now().Add(14*day+time.Minute)), "and no longer")
}

// TestServerApp_PatreonPaidStatusWithoutSubscribersOnly covers an instance without subscribers-only mode,
// which sets no end to the paid status and leaves it as Patreon reported it
func TestServerApp_PatreonPaidStatusWithoutSubscribersOnly(t *testing.T) {
	app := startServerApp(t, nil)
	u := token.User{ID: "patreon_1", Name: "subscriber"}
	u.SetPaidSub(true)
	u.SetBoolAttr("blocked", false)
	tkn, err := app.restSrv.Authenticator.TokenService().Token(token.Claims{
		Audience: jwt.ClaimStrings{"remark"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
		User: &u,
	})
	require.NoError(t, err)
	claims, err := app.restSrv.Authenticator.TokenService().Parse(tkn)
	require.NoError(t, err)
	assert.True(t, claims.User.IsPaidSub(), "paid status kept on a refresh")
	assert.False(t, rest.PaidSubActive(*claims.User, time.Now()), "with no end set")
}

func TestTokenExpired(t *testing.T) {
	claims := func(exp *jwt.NumericDate) token.Claims {
		return token.Claims{ExpiresAt: exp, User: &token.User{ID: "user"}}
	}
	svc := token.NewService(token.Opts{SecretReader: token.SecretFunc(func(string) (string, error) { return "secret", nil })})

	for name, c := range map[string]token.Claims{
		"expired":   claims(jwt.NewNumericDate(time.Now().Add(-time.Minute))),
		"valid":     claims(jwt.NewNumericDate(time.Now().Add(time.Minute))),
		"no expiry": claims(nil),
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, svc.IsExpired(c), tokenExpired(c), "the same answer as the token service gives")
		})
	}
	assert.True(t, tokenExpired(claims(jwt.NewNumericDate(time.Now().Add(-time.Minute)))))
	assert.False(t, tokenExpired(claims(jwt.NewNumericDate(time.Now().Add(time.Minute)))))
	assert.False(t, tokenExpired(claims(nil)))
}

// a token in the query is not read at all, so a URL that carries one, requested by a reader's
// browser with that reader's cookies, can neither sign the reader out nor stand in for a session
func TestServerApp_QueryTokenIgnored(t *testing.T) {
	app := startServerApp(t, nil)

	tkService := app.restSrv.Authenticator.TokenService()
	tkService.TokenDuration = time.Hour
	sessionToken := func(id, tokenID string) string {
		tk, err := tkService.Token(token.Claims{
			ID:        tokenID,
			Audience:  jwt.ClaimStrings{"remark"},
			Issuer:    "remark",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
			NotBefore: jwt.NewNumericDate(time.Now().Add(-1 * time.Minute)),
			User:      &token.User{ID: id, Name: id},
		})
		require.NoError(t, err)
		return tk
	}
	reader, commenter := sessionToken("github_reader", "reader-token-id"), sessionToken("github_commenter", "commenter-token-id")

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	// do sends a request with the given headers and returns the status, the Set-Cookie lines and the body
	do := func(method, path string, headers map[string]string) (int, []string, string) {
		t.Helper()
		req, err := http.NewRequest(method, fmt.Sprintf("http://localhost:%d%s", app.Port, path), http.NoBody)
		require.NoError(t, err)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, resp.Header.Values("Set-Cookie"), string(b)
	}

	// the commenter's delete-me token is signed like a session and rejected by the validator
	status, _, body := do(http.MethodPost, "/api/v1/deleteme?site=remark", map[string]string{"X-JWT": commenter})
	require.Equal(t, http.StatusOK, status, body)
	deleteMe := struct {
		Token string `json:"token"`
	}{}
	require.NoError(t, json.Unmarshal([]byte(body), &deleteMe))
	require.NotEmpty(t, deleteMe.Token)

	// the reader's browser, asked for a URL that somebody else wrote
	asReader := map[string]string{"Cookie": "JWT=" + reader + "; XSRF-TOKEN=reader-token-id", "X-XSRF-TOKEN": "reader-token-id"}

	status, cookies, body := do(http.MethodGet, "/api/v1/user?site=remark", asReader)
	require.Equal(t, http.StatusOK, status, body)
	require.Contains(t, body, "github_reader")
	require.Empty(t, cookies)

	for _, path := range []string{"/api/v1/config?site=remark", "/api/v1/user?site=remark"} {
		status, cookies, body = do(http.MethodGet, path+"&jwt="+deleteMe.Token, asReader)
		assert.Equal(t, http.StatusOK, status, "%s: %s", path, body)
		assert.Empty(t, cookies, "%s: a rejected token in the query must not expire the reader's cookies", path)
	}

	status, _, body = do(http.MethodGet, "/api/v1/user?site=remark&jwt="+commenter, asReader)
	assert.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "github_reader", "the reader stays the reader, whatever token the URL carries")

	status, _, body = do(http.MethodGet, "/api/v1/user?site=remark&jwt="+commenter, nil)
	assert.Equal(t, http.StatusUnauthorized, status, "a token in the query is not a session, %s", body)

	// the sign-out of an OAuth provider wants the session it ends, and a token in the URL is not one
	status, cookies, body = do(http.MethodGet, "/auth/logout?jwt="+commenter, map[string]string{"Cookie": asReader["Cookie"]})
	assert.Equal(t, http.StatusForbidden, status, body)
	assert.Empty(t, cookies, "a sign-out request without the reader's XSRF header must not end the session")
}

// the auth handler takes the provider and the action from the end of the path unless it is told where it is
// mounted, and the auth routes' rate limiter and email checks go by the path, so each endpoint must answer at
// one path only
func TestServerApp_AuthEndpointsAtOnePath(t *testing.T) {
	app := startServerApp(t, nil)

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	get := func(path string) int {
		t.Helper()
		resp, err := client.Get(fmt.Sprintf("http://localhost:%d%s", app.Port, path))
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}

	assert.Equal(t, http.StatusOK, get("/auth/status"))
	for _, path := range []string{"/auth/x/status", "/auth/x/github/login?site=remark", "/auth/nosuch/login?site=remark",
		"/auth/nosuch/logout"} {
		assert.Equal(t, http.StatusNotFound, get(path), path)
	}
}

func TestServerCommand_parseSameSite(t *testing.T) {
	tbl := []struct {
		inp string
		res http.SameSite
	}{
		{"", http.SameSiteDefaultMode},
		{"default", http.SameSiteDefaultMode},
		{"blah", http.SameSiteDefaultMode},
		{"none", http.SameSiteNoneMode},
		{"lax", http.SameSiteLaxMode},
		{"strict", http.SameSiteStrictMode},
	}

	cmd := ServerCommand{}
	for i, tt := range tbl {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			assert.Equal(t, tt.res, cmd.parseSameSite(tt.inp))
		})
	}
}

func TestServerCommand_TelegramAuthAcceptsLoginBeforeFirstSharedPoll(t *testing.T) {
	telegramAPI := newTelegramAPITestServer(t)

	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	authAPI, err := provider.NewTelegramAPIWithBaseURL("stub-token", client, telegramAPI.URL)
	require.NoError(t, err)
	authHandler := &provider.TelegramHandler{ProviderName: "telegram", Telegram: authAPI, L: log.Default()}

	cmd := ServerCommand{}
	cmd.Telegram.Token = "stub-token"
	cmd.Telegram.Timeout = time.Second
	cmd.Telegram.APIURL = telegramAPI.URL

	ctx := t.Context()
	tg, err := cmd.startTelegramAuthAndNotify(ctx, authHandler)
	require.NoError(t, err)
	require.NotNil(t, tg, "telegram auth needs the shared update source even when notifications are off")

	recorder := httptest.NewRecorder()
	authHandler.LoginHandler(recorder, httptest.NewRequest(http.MethodGet, "/auth/telegram/login?site=remark", http.NoBody))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Token string `json:"token"`
		Bot   string `json:"bot"`
	}
	require.NoError(t, json.NewDecoder(recorder.Body).Decode(&response))
	assert.NotEmpty(t, response.Token)
	assert.Equal(t, "remark42_test_bot", response.Bot)
}

func TestServerApp_TelegramAuthAloneDoesNotOfferNotifications(t *testing.T) {
	telegramAPI := newTelegramAPITestServer(t)
	app := startServerApp(t, func(cmd ServerCommand) ServerCommand {
		cmd.Auth.Telegram = true
		cmd.Telegram.Token = "stub-token"
		cmd.Telegram.Timeout = time.Second
		cmd.Telegram.APIURL = telegramAPI.URL
		return cmd
	})

	require.Nil(t, app.restSrv.TelegramService,
		"telegram auth alone must not put a typed nil or an update-only client behind the subscription endpoint")
}

func TestServerCommand_TelegramCustomAPIErrorStopsRequestedFeature(t *testing.T) {
	t.Run("auth", func(t *testing.T) {
		cmd := ServerCommand{}
		cmd.Auth.Telegram = true
		cmd.Telegram.APIURL = "://bad"

		_, err := cmd.makeTelegramAuth(&auth.Service{})
		require.ErrorContains(t, err, "failed to make telegram auth")
	})

	t.Run("notifications", func(t *testing.T) {
		cmd := ServerCommand{}
		cmd.Notify.Users = []string{"telegram"}
		cmd.Telegram.APIURL = "://bad"

		_, err := cmd.startTelegramAuthAndNotify(context.Background(), nil)
		require.ErrorContains(t, err, "failed to make telegram update source")
	})
}

func newTelegramAPITestServer(t *testing.T) *httptest.Server {
	t.Helper()
	telegramAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getUpdates") {
			_, _ = io.WriteString(w, `{"ok":true,"result":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"username":"remark42_test_bot"}}`)
	}))
	t.Cleanup(telegramAPI.Close)
	return telegramAPI
}

func Test_splitAtCommas(t *testing.T) {
	tbl := []struct {
		inp string
		res []string
	}{
		{"a string", []string{"a string"}},
		{"vv1, vv2, vv3", []string{"vv1", "vv2", "vv3"}},
		{`"vv1, blah", vv2, vv3`, []string{"vv1, blah", "vv2", "vv3"}},
		{
			`Access-Control-Allow-Headers:"DNT,X-CustomHeader,Keep-Alive,User-Agent,X-Requested-With,If-Modified-Since,Cache-Control,Content-Type",header123:val, foo:"bar1,bar2"`,
			[]string{"Access-Control-Allow-Headers:\"DNT,X-CustomHeader,Keep-Alive,User-Agent,X-Requested-With,If-Modified-Since,Cache-Control,Content-Type\"", "header123:val", "foo:\"bar1,bar2\""},
		},
		{"", []string{}},
		{"   ", []string{}},
		{"vv1, ,vv2", []string{"vv1", "", "vv2"}},
	}

	for i, tt := range tbl {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			assert.Equal(t, tt.res, splitAtCommas(tt.inp))
		})
	}
}

func Test_getAllowedDomains(t *testing.T) {
	tbl := []struct {
		s              ServerCommand
		allowedDomains []string
	}{
		// correct example, parsed and returned as allowed domain
		{ServerCommand{AllowedHosts: []string{}, RemarkURL: "https://remark42.example.org"}, []string{"example.org"}},
		{ServerCommand{AllowedHosts: []string{}, RemarkURL: "http://remark42.example.org"}, []string{"example.org"}},
		{ServerCommand{AllowedHosts: []string{}, RemarkURL: "http://localhost"}, []string{"localhost"}},
		// incorrect URLs, so Hostname is empty but returned list doesn't include empty string as it would allow any domain
		{ServerCommand{AllowedHosts: []string{}, RemarkURL: "bad hostname"}, []string{}},
		{ServerCommand{AllowedHosts: []string{}, RemarkURL: "not_a_hostname"}, []string{}},
		// test removal of 'self', multiple AllowedHosts. No deduplication is expected
		{ServerCommand{AllowedHosts: []string{"'self'", "example.org", "test.example.org", "remark42.com"}, RemarkURL: "https://example.org"}, []string{"example.org", "test.example.org", "remark42.com", "example.org"}},
		// a list with spaces after the commas, a CSP wildcard and a port; single-label names stay out
		{ServerCommand{AllowedHosts: []string{"'self'", " example.org", "*.example.net", "example.com:*", "intranet"}, RemarkURL: "http://10.0.0.1:8080"}, []string{"example.org", "*.example.net", "example.com", "10.0.0.1"}},
		{ServerCommand{AllowedHosts: []string{"*", "*.", "*.com", "", " "}, RemarkURL: "https://remark42.example.org"}, []string{"example.org"}},
	}
	for i, tt := range tbl {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			assert.Equal(t, tt.allowedDomains, tt.s.getAllowedDomains())
		})
	}
}

// TestServerCommand_TitlesFromAllowedHosts fetches titles for a remark42 on another domain than the sites it serves,
// where ALLOWED_HOSTS alone says which pages it may ask for a title
func TestServerCommand_TitlesFromAllowedHosts(t *testing.T) {
	tbl := []struct {
		env     string
		allowed []string
		refused []string
	}{
		{env: "'self',example.com", allowed: []string{"example.com", "blog.example.com"}, refused: []string{"example.net", "notexample.com"}},
		{env: "'self', example.com", allowed: []string{"example.com", "blog.example.com"}, refused: []string{"example.net", "notexample.com"}},
		{env: "'self', *.example.com", allowed: []string{"blog.example.com", "a.blog.example.com"}, refused: []string{"example.com", "notexample.com"}},
		{env: "https://*.example.com:*", allowed: []string{"blog.example.com"}, refused: []string{"example.com"}},
		{env: "*.example.com, example.com", allowed: []string{"example.com", "blog.example.com"}, refused: []string{"example.net"}},
		{env: "*", refused: []string{"example.com"}},
	}
	for _, tt := range tbl {
		t.Run(tt.env, func(t *testing.T) {
			t.Setenv("ALLOWED_HOSTS", tt.env)
			s := ServerCommand{RemarkURL: "https://comments.example.org"}
			_, err := flags.NewParser(&s, flags.Default).ParseArgs([]string{"--auth.anon"})
			require.NoError(t, err)

			var asked []string
			pages := http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				asked = append(asked, r.URL.Host)
				rec := httptest.NewRecorder()
				_, e := rec.WriteString("<title>post on " + r.URL.Host + "</title>")
				return rec.Result(), e
			})}
			extractor := service.NewTitleExtractor(pages, s.getAllowedDomains())
			defer extractor.Close()

			for _, host := range append(tt.allowed, "example.org", "www.example.org") {
				title, err := extractor.Get("https://" + host + "/post")
				require.NoError(t, err, host)
				assert.Equal(t, "post on "+host, title)
			}
			asked = nil
			for _, host := range tt.refused {
				_, err := extractor.Get("https://" + host + "/post")
				require.ErrorContains(t, err, "is not allowed", host)
			}
			assert.Empty(t, asked, "a page on another domain is not requested")
		})
	}
}

func Test_getAllowedRedirectHosts(t *testing.T) {
	tbl := []struct {
		name  string
		hosts []string
		want  []string
	}{
		{name: "empty", hosts: nil, want: []string{}},
		{name: "bare hostnames pass through", hosts: []string{"example.com", "admin.example.com"}, want: []string{"example.com", "admin.example.com"}},
		{name: "https scheme stripped", hosts: []string{"https://example.com"}, want: []string{"example.com"}},
		{name: "http scheme stripped", hosts: []string{"http://example.com"}, want: []string{"example.com"}},
		{name: "scheme with path strips path", hosts: []string{"https://example.com/embed"}, want: []string{"example.com"}},
		{name: "explicit port preserved as host:port", hosts: []string{"example.com:8080"}, want: []string{"example.com:8080"}},
		{name: "scheme with explicit port preserved", hosts: []string{"https://example.com:8443"}, want: []string{"example.com:8443"}},
		{name: "scheme without port stays bare host", hosts: []string{"https://example.com"}, want: []string{"example.com"}},
		{name: "self sentinel filtered", hosts: []string{"'self'", "self", `"self"`, "example.com"}, want: []string{"example.com"}},
		{name: "wildcards filtered", hosts: []string{"*", "*.example.com", "https://*.example.com", "example.com"}, want: []string{"example.com"}},
		{name: "any port and any path filtered", hosts: []string{"example.com:*", "https://example.com/*", "[2001:db8::1]:8080"}, want: []string{"[2001:db8::1]:8080"}},
		{name: "empty entries filtered", hosts: []string{"", "  ", "example.com"}, want: []string{"example.com"}},
		{name: "mixed real-world", hosts: []string{"'self'", "https://blog.example.com", "admin.example.com:8443", "*.cdn.example.com"},
			want: []string{"blog.example.com", "admin.example.com:8443"}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			s := ServerCommand{AllowedHosts: tt.hosts}
			assert.Equal(t, tt.want, s.getAllowedRedirectHosts())
		})
	}
}

// chooseUnusedPort asks the kernel for a free port from the ephemeral range, which makes a
// collision between concurrently running package test binaries very unlikely
func chooseUnusedPort(t *testing.T) int {
	t.Helper()
	// probe on the loopback address the tests dial: on macOS a wildcard bind succeeds on a port
	// another process holds on 127.0.0.1 only, and requests to that address then reach the other
	// process instead of the server under test
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err, "no free port available")
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	return port
}

// waitForHTTPServerStart blocks until the server on port answers, failing the test naming the
// port if it never does
func waitForHTTPServerStart(t *testing.T, port int) {
	t.Helper()
	client := http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	require.Eventually(t, func() bool {
		resp, err := client.Get(fmt.Sprintf("http://localhost:%d", port))
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return true
	}, serverStartTimeout, serverStartPoll, "http server on port %d didn't start", port)
}

// waitForServerStart blocks until something accepts on every listed port, failing the test
// naming the port that never came up
func waitForServerStart(t *testing.T, ports ...int) {
	t.Helper()
	for _, port := range ports {
		require.True(t, waitForServerPort(port, serverStartTimeout), "server on port %d didn't start", port)
	}
}

// getRetryThrottled issues a GET and retries while the auth routes answer 429, since the /auth/
// group is limited to 2 req/s and this test logs in more often than that. a transport error is
// retried a couple of times and then reported as itself, so a dead server is not read as throttling
func getRetryThrottled(t *testing.T, client *http.Client, reqURL string) *http.Response {
	t.Helper()
	const transportRetries = 2
	errCount := 0
	for deadline := time.Now().Add(serverStartTimeout); time.Now().Before(deadline); time.Sleep(authRetryPoll) {
		r, err := client.Get(reqURL)
		if err != nil {
			errCount++
			require.LessOrEqual(t, errCount, transportRetries, "request to %s failed: %v", reqURL, err)
			continue
		}
		if r.StatusCode == http.StatusTooManyRequests {
			_ = r.Body.Close()
			continue
		}
		return r
	}
	t.Fatalf("request to %s kept being rate limited", reqURL)
	return nil
}

// waitForServerPort blocks until something accepts on port, reporting whether it came up.
// unlike the require-based helpers it is safe to call off the test goroutine.
func waitForServerPort(port int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", port), probeDialTimeout)
		if err == nil {
			_ = conn.Close()
			return true
		}
		time.Sleep(serverStartPoll)
	}
	return false
}

// signRawToken signs claims with the shared secret prepServerApp configures, bypassing the token
// service and the checks it makes before issuing
func signRawToken(t *testing.T, claims token.Claims) string {
	t.Helper()
	tkn, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(testSharedSecret))
	require.NoError(t, err)
	return tkn
}

// TestServerApp_LoginRejectsUnknownSite covers the audience a user names at login: it ends up in
// the session token and is echoed back in responses, so a site the instance does not serve gets
// no session at all.
func TestServerApp_LoginRejectsUnknownSite(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Auth.Anonymous = true
		return o
	})
	port := app.Port

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	resp := getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/anonymous/login?user=blah123&aud=%s",
		port, url.QueryEscape("<b>other</b>")))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.NotEqual(t, http.StatusOK, resp.StatusCode, "login to a site not served must fail, %s", body)
	for _, c := range resp.Cookies() {
		assert.NotEqual(t, "JWT", c.Name, "no session cookie for a site not served")
	}

	// the configured site still signs in
	resp = getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/anonymous/login?user=blah123&aud=remark", port))
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

// startServerApp builds the app with prepServerApp, runs it and waits until it answers on app.Port.
// the app is stopped, and waited for, when the test ends
func startServerApp(t *testing.T, fn func(o ServerCommand) ServerCommand) *serverApp {
	t.Helper()
	app, ctx, cancel := prepServerApp(t, fn)
	go func() { _ = app.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-app.terminated:
		case <-time.After(serverStopTimeout):
			t.Errorf("server app on port %d did not stop after context cancel", app.Port)
		}
	})
	waitForHTTPServerStart(t, app.Port)
	return app
}

// prepServerApp builds the app on a free port with the options the server tests share; fn, if
// not nil, changes them
func prepServerApp(t *testing.T, fn func(o ServerCommand) ServerCommand) (*serverApp, context.Context, context.CancelFunc) {
	cmd := ServerCommand{}
	parseCmd(t, &cmd, "https://demo.remark42.com", "--admin-passwd=password", "--site=remark")
	cmd.Port = chooseUnusedPort(t)
	tmp := t.TempDir()
	cmd.Avatar.FS.Path, cmd.Avatar.Type, cmd.Image.FS.Path = filepath.Join(tmp, "avatars"), "fs", filepath.Join(tmp, "images")
	cmd.Store.Bolt.Timeout = 10 * time.Second
	cmd.Auth.Apple.CID, cmd.Auth.Apple.KID, cmd.Auth.Apple.TID = "cid", "kid", "tid"
	cmd.Auth.Apple.PrivateKeyFilePath = "testdata/apple.p8"
	cmd.Auth.Github.CSEC, cmd.Auth.Github.CID = "csec", "cid"
	cmd.Auth.Google.CSEC, cmd.Auth.Google.CID = "csec", "cid"
	cmd.Auth.Facebook.CSEC, cmd.Auth.Facebook.CID = "csec", "cid"
	cmd.Auth.Yandex.CSEC, cmd.Auth.Yandex.CID = "csec", "cid"
	cmd.Auth.Microsoft.CSEC, cmd.Auth.Microsoft.CID = "csec", "cid"
	cmd.Auth.Twitter.CSEC, cmd.Auth.Twitter.CID = "csec", "cid"
	cmd.Auth.Patreon.CSEC, cmd.Auth.Patreon.CID = "csec", "cid"
	cmd.Auth.Discord.CSEC, cmd.Auth.Discord.CID = "csec", "cid"
	cmd.Auth.Email.Enable = true
	cmd.Auth.Email.From = "auth@example.org"
	cmd.Auth.Email.MsgTemplate = "testdata/email.tmpl"
	cmd.BackupLocation = tmp
	cmd.Notify.Users = []string{"email"}
	cmd.Notify.Admins = []string{"email"}
	cmd.Notify.Email.From = "from@example.org"
	cmd.Notify.Email.VerificationSubject = "test verification email subject"
	cmd.SMTP.Host = "127.0.0.1"
	cmd.SMTP.Port = 25
	cmd.SMTP.Username = "test_user"
	cmd.SMTP.Password = "test_password"
	cmd.SMTP.TimeOut = time.Second
	cmd.UpdateLimit = 10
	cmd.Admin.Type = "shared"
	cmd.Admin.Shared.Admins = []string{"id1", "id2"}
	cmd.RestrictedNames = []string{"umputun", "bobuk"}

	if fn != nil {
		cmd = fn(cmd)
	}
	// the test's own directory, also when fn set another bolt path
	cmd.Store.Bolt.Path = filepath.Join(tmp, "db")

	return createAppFromCmd(t, cmd)
}

func createAppFromCmd(t *testing.T, cmd ServerCommand) (*serverApp, context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	// a require in a readiness wait exits the test goroutine, so without this an app started in
	// a goroutine would never be stopped and goleak would report it instead of the failure
	t.Cleanup(cancel)
	app, err := cmd.newServerApp(ctx)
	require.NoError(t, err)
	return app, ctx, cancel
}

func TestServerApp_ImageDisable(t *testing.T) {
	tbl := []struct {
		name     string
		disable  bool
		wantImgs bool
	}{
		{"images enabled by default", false, true},
		{"images disabled", true, false},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			port := chooseUnusedPort(t)
			app, ctx, cancel := prepServerApp(t, func(o ServerCommand) ServerCommand {
				o.Port = port
				o.Image.Disable = tt.disable
				return o
			})
			go func() { _ = app.run(ctx) }()
			waitForHTTPServerStart(t, port)
			defer func() {
				cancel()
				app.Wait()
			}()

			client := &http.Client{Timeout: 5 * time.Second}
			defer client.CloseIdleConnections()
			baseURL := fmt.Sprintf("http://localhost:%d/api/v1", port)

			resp, err := client.Get(baseURL + "/config?site=remark")
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			cnf := map[string]any{}
			require.NoError(t, json.Unmarshal(body, &cnf), string(body))
			assert.Equal(t, tt.disable, cnf["image_disabled"])

			req, err := http.NewRequest(http.MethodPost, baseURL+"/comment", strings.NewReader(
				`{"text": "hello ![](https://example.com/a.png) world",`+
					`"locator":{"url": "https://radio-t.com/blah1", "site": "remark"}}`))
			require.NoError(t, err)
			req.SetBasicAuth("admin", "password")
			resp, err = client.Do(req)
			require.NoError(t, err)
			body, err = io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, http.StatusCreated, resp.StatusCode, string(body))
			// decode the comment, as json encoding escapes "<" in the raw body
			created := store.Comment{}
			require.NoError(t, json.Unmarshal(body, &created), string(body))
			assert.Equal(t, tt.wantImgs, strings.Contains(created.Text, "<img"), created.Text)
			assert.Contains(t, created.Text, "hello")
		})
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

func TestServerApp_ClearSecretEnv(t *testing.T) {
	s := ServerCommand{}
	s.SetCommon(CommonOpts{RemarkURL: "https://demo.remark42.com", SharedSecret: "123456"})
	p := flags.NewParser(&s, flags.Default)

	// every option whose variable holds a credential, found from the flag definitions, so a new one
	// is checked without being added here. the webhook headers have no env tag, they are read in code
	isSecret := func(name string) bool {
		for _, suffix := range []string{"_CSEC", "_KID", "_TOKEN", "_PASSWD", "_PASSWORD"} {
			if strings.HasSuffix(name, suffix) {
				return true
			}
		}
		return name == "SECRET"
	}
	secrets := []string{"SECRET", "NOTIFY_WEBHOOK_HEADERS"}
	var walk func(g *flags.Group)
	walk = func(g *flags.Group) {
		for _, opt := range g.Options() {
			if name := opt.EnvKeyWithNamespace(); isSecret(name) {
				secrets = append(secrets, name)
			}
		}
		for _, sub := range g.Groups() {
			walk(sub)
		}
	}
	walk(p.Group)
	require.Contains(t, secrets, "STORE_RPC_AUTH_PASSWD", "the walk reaches nested groups")

	for _, name := range secrets {
		t.Setenv(name, "x")
	}
	t.Setenv("NOTIFY_WEBHOOK_HEADERS", `Authorization:Bearer abc,X-List:"a,b"`)
	_, err := p.ParseArgs([]string{"--notify.admins=webhook"})
	require.NoError(t, err)

	s.clearSecretEnv()
	for _, name := range secrets {
		_, ok := os.LookupEnv(name)
		assert.False(t, ok, "%s is cleared from the environment", name)
	}
	assert.Equal(t, []string{"Authorization:Bearer abc", `X-List:"a,b"`}, s.Notify.Webhook.Headers,
		"the webhook headers are kept in the options")

	// the headers are parsed whether or not the webhook is enabled, so a blank value must not stop the start
	blank := ServerCommand{}
	t.Setenv("NOTIFY_WEBHOOK_HEADERS", " ")
	require.NotPanics(t, blank.clearSecretEnv)
	assert.Empty(t, blank.Notify.Webhook.Headers)
}

// the redis_pub_sub cache owns its event bus: closing the cache closes the bus, and so does a failed cache setup
func TestServerApp_MakeCacheClosesRedisBus(t *testing.T) {
	var buses []*fakeRedisBus
	orig := newRedisBus
	newRedisBus = func(string, string) (redisBus, error) {
		bus := &fakeRedisBus{}
		buses = append(buses, bus)
		return bus, nil
	}
	t.Cleanup(func() { newRedisBus = orig })

	opts := ServerCommand{}
	parseCmd(t, &opts, "https://demo.remark42.com", "--cache.type=redis_pub_sub")
	c, err := opts.makeCache()
	require.NoError(t, err)
	require.Len(t, buses, 1)
	assert.False(t, buses[0].closed)
	require.NoError(t, c.Close())
	assert.True(t, buses[0].closed, "closing the cache closes its bus")

	opts.Cache.Max.Items = -1 // refused by the cache
	_, err = opts.makeCache()
	require.Error(t, err)
	require.Len(t, buses, 2)
	assert.True(t, buses[1].closed, "a failed setup closes the bus it opened")
}

type fakeRedisBus struct{ closed bool }

func (b *fakeRedisBus) Publish(string, string) error         { return nil }
func (b *fakeRedisBus) Subscribe(func(string, string)) error { return nil }
func (b *fakeRedisBus) Close() error                         { b.closed = true; return nil }

func TestServerApp_MakeCacheKeepsLargeValuesByDefault(t *testing.T) {
	// the test is about the defaults, so the caller's environment must not supply cache options
	for _, name := range []string{"CACHE_TYPE", "CACHE_MAX_ITEMS", "CACHE_MAX_VALUE", "CACHE_MAX_SIZE"} {
		if val, ok := os.LookupEnv(name); ok {
			require.NoError(t, os.Unsetenv(name))
			t.Cleanup(func() { _ = os.Setenv(name, val) })
		}
	}

	opts := ServerCommand{}
	parseCmd(t, &opts, "https://demo.remark42.com")

	c, err := opts.makeCache()
	require.NoError(t, err)

	// a rendered tree for a busy page is far larger than 64 KiB
	val := bytes.Repeat([]byte("x"), 300_000)
	key := cache.NewKey("remark").ID("find").Scopes("remark", "https://example.com/post")
	loads := 0
	for range 3 {
		data, err := c.Get(key, func() ([]byte, error) { loads++; return val, nil })
		require.NoError(t, err)
		assert.Len(t, data, len(val))
	}
	assert.Equal(t, 1, loads, "a 300 KB value must be served from cache with default limits")
}

func TestNewEmailSender_MasksRecipientInLog(t *testing.T) {
	var lines []string
	l := log.Func(func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })
	sndr := newEmailSender(sender.EmailParams{Host: "127.0.0.1", Port: 1, TimeOut: time.Second}, l)

	// the debug line is written before the connection is tried, so the send itself may fail
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.Error(t, sndr.SendContext(ctx, "user@example.com", "sign-in link"))

	require.NotEmpty(t, lines, "the sender logs the send")
	logged := strings.Join(lines, "\n")
	assert.NotContains(t, logged, "user@example.com", "the recipient's address stays out of the log")
	assert.Contains(t, logged, "message to ********", "the send is still logged, with the address masked")
}

func TestServerCommand_identiconSize(t *testing.T) {
	tbl := []struct {
		name string
		args []string
		want int
	}{
		{name: "default", want: 48},
		{name: "resize limit below it", args: []string{"--avatar.rsz-lmt=24"}, want: 24},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			cmd := ServerCommand{}
			_, err := flags.NewParser(&cmd, flags.Default).ParseArgs(append([]string{"--admin-passwd=password", "--site=remark"}, tt.args...))
			require.NoError(t, err)

			avatars := avatar.NewLocalFS(t.TempDir())
			authenticator := cmd.getAuthenticator(nil, avatars, nil, nil, nil)
			avatarURL, err := authenticator.AvatarProxy().Put(token.User{ID: "anonymous_1", Name: "anon"}, nil)
			require.NoError(t, err)

			r, _, err := avatars.Get(path.Base(avatarURL))
			require.NoError(t, err)
			defer r.Close()
			cfg, err := png.DecodeConfig(r)
			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.Width, "the identicon of a user without a picture is drawn at the configured size")
			assert.Equal(t, tt.want, cfg.Height)
		})
	}
}

func TestServerCommand_tokenAudiences(t *testing.T) {
	cmd := ServerCommand{Sites: []string{"remark", "other"}}
	cmd.Store.Type = "bolt"
	auds := cmd.tokenAudiences()
	require.NotNil(t, auds, "the bolt store knows its sites, so the audience is limited to them")
	got, err := auds.Get()
	require.NoError(t, err)
	assert.Equal(t, []string{"remark", "other"}, got)

	cmd.Sites[0] = "changed"
	got, err = auds.Get()
	require.NoError(t, err)
	assert.Equal(t, []string{"remark", "other"}, got, "the list is fixed when the authenticator is built")

	cmd.Store.Type = "rpc"
	assert.Nil(t, cmd.tokenAudiences(), "a remote store decides which sites exist, so any audience passes")
}

func TestServerCommand_servesAudience(t *testing.T) {
	cmd := ServerCommand{Sites: []string{"remark", "other"}}
	cmd.Store.Type = "bolt"
	assert.True(t, cmd.servesAudience([]string{"remark"}))
	assert.True(t, cmd.servesAudience([]string{"remark", "other"}))
	assert.False(t, cmd.servesAudience([]string{"Remark"}), "sites are compared exactly")
	assert.False(t, cmd.servesAudience([]string{"remark", "third"}), "every audience must be served")

	cmd.Store.Type = "rpc"
	assert.True(t, cmd.servesAudience([]string{"Remark"}), "a remote store decides which sites exist")
}

func TestServerCommand_RPCClients(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, passwd, ok := r.BasicAuth()
		assert.True(t, ok)
		assert.Equal(t, "user:passwd", user+":"+passwd)
		assert.Equal(t, "/rpc", r.URL.Path)
		_, _ = w.Write([]byte(`{"error":"rpc called"}`))
	}))
	defer ts.Close()
	defer http.DefaultClient.CloseIdleConnections()

	rpc := RPCGroup{API: ts.URL + "/rpc", TimeOut: time.Second, AuthUser: "user", AuthPassword: "passwd"}
	cmd := ServerCommand{}
	cmd.Store.Type, cmd.Store.RPC = "rpc", rpc
	cmd.Image.Type, cmd.Image.RPC = "rpc", rpc
	cmd.Admin.Type, cmd.Admin.RPC.RPCGroup = "rpc", rpc

	dataStore, err := cmd.makeDataStore()
	require.NoError(t, err)
	err = dataStore.Close()
	assert.ErrorContains(t, err, "rpc called", "data store")

	pictures, err := cmd.makePicturesStore()
	require.NoError(t, err)
	_, err = pictures.Info()
	assert.ErrorContains(t, err, "rpc called", "pictures store")

	admins, err := cmd.makeAdminStore()
	require.NoError(t, err)
	_, err = admins.Key("remark")
	assert.ErrorContains(t, err, "rpc called", "admin store")
}

func TestServerCommand_demoSiteID(t *testing.T) {
	tbl := []struct {
		sites []string
		want  string
	}{
		{[]string{"remark"}, "remark"},
		{[]string{"myblog", "other"}, "myblog"},
		// the stores register a site exactly as given, so the demo pages must name it the same way
		{[]string{" myblog "}, " myblog "},
		{[]string{"  ", "second"}, "second"},
		{[]string{"", "second"}, "second"},
		{nil, ""},
	}
	for _, tt := range tbl {
		assert.Equal(t, tt.want, (&ServerCommand{Sites: tt.sites}).demoSiteID(), "sites %q", tt.sites)
	}
}

func TestServerApp_WebhookUsesConfiguredTimeout(t *testing.T) {
	cmd := ServerCommand{}
	cmd.Notify.Admins = []string{"webhook"}
	cmd.Notify.Webhook.URL = "http://127.0.0.1/hook"
	cmd.Notify.Webhook.Timeout = 17 * time.Second

	destinations, err := cmd.makeNotifyDestinations(nil)
	require.NoError(t, err)
	require.Len(t, destinations, 1)
	wh, ok := destinations[0].(*notify.Webhook)
	require.True(t, ok, "webhook destination, got %T", destinations[0])
	assert.Equal(t, 17*time.Second, wh.Timeout, "NOTIFY_WEBHOOK_TIMEOUT reaches the webhook")
}

// TestServerCommand_makeNotifyDestinationsBrokenWebhookKeepsOthers covers a webhook that cannot be built:
// it is reported, and Slack and email, including users' reply notifications, are still set up
func TestServerCommand_makeNotifyDestinationsBrokenWebhookKeepsOthers(t *testing.T) {
	tbl := []struct {
		name, url, template, wantErr string
	}{
		{name: "no url", wantErr: "webhook URL is required"},
		{name: "bad template", url: "http://127.0.0.1/hook", template: "{{.Text", wantErr: "unable to parse webhook template"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			cmd := ServerCommand{}
			cmd.Notify.Admins = []string{"webhook", "slack", "email"}
			cmd.Notify.Users = []string{"email"}
			cmd.Notify.Email.From = "notify@example.com"
			cmd.Admin.Shared.Email = []string{"admin@example.com"}
			cmd.Notify.Webhook.URL = tt.url
			cmd.Notify.Webhook.Template = tt.template

			destinations, err := cmd.makeNotifyDestinations(nil)
			require.ErrorContains(t, err, tt.wantErr)
			var slack, email int
			for _, d := range destinations {
				switch d.(type) {
				case *notify.Slack:
					slack++
				case *notify.Email:
					email++
				default:
					t.Errorf("unexpected destination %T", d)
				}
			}
			assert.Equal(t, 1, slack, "slack is set up despite the webhook error")
			assert.Equal(t, 1, email, "email is set up despite the webhook error")
		})
	}
}

// TestServerCommand_makeNotifyDestinationsAdminEmailMissing covers NOTIFY_ADMINS=email with no address to
// send to: the default admin@ address of ADMIN_SHARED_EMAIL is not used for notifications, so the start-up
// reports it, and the email destination is still built for users' reply notifications
func TestServerCommand_makeNotifyDestinationsAdminEmailMissing(t *testing.T) {
	tbl := []struct {
		name       string
		emails     []string
		wantAdmins []string
		wantErr    bool
	}{
		{name: "not set", emails: nil, wantErr: true},
		{name: "empty env value", emails: []string{""}, wantErr: true},
		{name: "blank values", emails: []string{" ", ""}, wantErr: true},
		{name: "set", emails: []string{"a@example.com", "b@example.com"}, wantAdmins: []string{"a@example.com", "b@example.com"}},
		{name: "set with a blank", emails: []string{"a@example.com", " "}, wantAdmins: []string{"a@example.com"}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			cmd := ServerCommand{
				RemarkURL: "https://remark42.example.com"}
			cmd.Notify.Admins = []string{"email"}
			cmd.Notify.Email.From = "notify@example.com"
			cmd.Admin.Shared.Email = tt.emails

			destinations, err := cmd.makeNotifyDestinations(nil)
			if tt.wantErr {
				require.EqualError(t, err, "admin email notifications are on, but --admin.shared.email (ADMIN_SHARED_EMAIL) "+
					"has no address, so no admin is notified by email")
			} else {
				require.NoError(t, err)
			}
			require.Len(t, destinations, 1)
			e, ok := destinations[0].(*notify.Email)
			require.True(t, ok, "email destination, got %T", destinations[0])
			assert.Equal(t, tt.wantAdmins, e.AdminEmails, "admin copies go to the configured addresses only")
		})
	}

	t.Run("user notifications only", func(t *testing.T) {
		cmd := ServerCommand{}
		cmd.Notify.Users = []string{"email"}
		cmd.Notify.Email.From = "notify@example.com"
		_, err := cmd.makeNotifyDestinations(nil)
		require.NoError(t, err, "no admin address is needed without admin email notifications")
	})
}

// TestServerCommand_makeNotifyDestinationsAvatarURLs covers the pictures in notification emails: the email
// shows only avatars of this instance, so it must know the prefix the avatar proxy makes pictures with and
// the root route that pictures stored by older versions point to
func TestServerCommand_makeNotifyDestinationsAvatarURLs(t *testing.T) {
	cmd := ServerCommand{RemarkURL: "https://remark42.example.com/"} // a picture URL has no double slash
	cmd.Notify.Users = []string{"email"}
	cmd.Notify.Email.From = "notify@example.com"
	authenticator := cmd.getAuthenticator(nil, avatar.NewLocalFS(t.TempDir()), nil, nil, nil)

	destinations, err := cmd.makeNotifyDestinations(authenticator)
	require.NoError(t, err)
	require.Len(t, destinations, 1)
	e, ok := destinations[0].(*notify.Email)
	require.True(t, ok, "email destination, got %T", destinations[0])

	picture, err := authenticator.AvatarProxy().Put(token.User{ID: "anonymous_1", Name: "anon"}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{
		strings.TrimSuffix(picture, path.Base(picture)), // where the avatar proxy makes pictures
		"https://remark42.example.com/avatar/",          // where pictures stored by older versions point
	}, e.AvatarURLs)

	// a host name that is not ASCII: the picture is stored through the URL sanitizer, which escapes the name
	cmd = ServerCommand{RemarkURL: "https://комменты.example.com"}
	cmd.Notify.Users = []string{"email"}
	cmd.Notify.Email.From = "notify@example.com"
	authenticator = cmd.getAuthenticator(nil, avatar.NewLocalFS(t.TempDir()), nil, nil, nil)
	destinations, err = cmd.makeNotifyDestinations(authenticator)
	require.NoError(t, err)
	require.Len(t, destinations, 1)
	e, ok = destinations[0].(*notify.Email)
	require.True(t, ok)
	picture, err = authenticator.AvatarProxy().Put(token.User{ID: "anonymous_1", Name: "anon"}, nil)
	require.NoError(t, err)
	c := store.Comment{User: store.User{ID: "anonymous_1", Name: "anon", Picture: picture}}
	c.Sanitize()
	require.NotEqual(t, picture, c.User.Picture, "the stored picture has the host name escaped")
	assert.Contains(t, e.AvatarURLs, strings.TrimSuffix(picture, path.Base(picture)), "the picture as the proxy makes it")
	assert.Contains(t, e.AvatarURLs, strings.TrimSuffix(c.User.Picture, path.Base(c.User.Picture)), "the picture as stored")
}

// TestServerCommand_makeNotifyDestinationsFromMissing covers email notifications without a sender: the
// mail library refuses to send a mail without one, so no email destination is set up, while the others are
func TestServerCommand_makeNotifyDestinationsFromMissing(t *testing.T) {
	for _, from := range []string{"", " "} {
		t.Run(fmt.Sprintf("from %q", from), func(t *testing.T) {
			cmd := ServerCommand{}
			cmd.Notify.Admins = []string{"slack", "email"}
			cmd.Notify.Users = []string{"email"}
			cmd.Admin.Shared.Email = []string{"admin@example.com"}
			cmd.Notify.Email.From = from

			destinations, err := cmd.makeNotifyDestinations(nil)
			require.NoError(t, err, "the missing sender is reported by checkEmailSenders")
			require.Len(t, destinations, 1)
			assert.IsType(t, &notify.Slack{}, destinations[0], "slack is set up without the email destination")
			assert.False(t, hasEmailDestination(destinations))
		})
	}

	t.Run("no sender and no admin address", func(t *testing.T) {
		cmd := ServerCommand{}
		cmd.Notify.Admins = []string{"email"}
		destinations, err := cmd.makeNotifyDestinations(nil)
		require.EqualError(t, err, "admin email notifications are on, but --admin.shared.email (ADMIN_SHARED_EMAIL) "+
			"has no address, so no admin is notified by email", "the missing address is reported along with the sender")
		assert.Empty(t, destinations)
	})

	t.Run("from set", func(t *testing.T) {
		cmd := ServerCommand{}
		cmd.Notify.Users = []string{"email"}
		cmd.Notify.Email.From = `"Remark42" <notify@example.com>`
		destinations, err := cmd.makeNotifyDestinations(nil)
		require.NoError(t, err)
		assert.True(t, hasEmailDestination(destinations))
	})
}

// TestServerApp_EmailLoginNeedsSender covers email login without a sender: its confirmation mail would
// fail on every send, so the provider is not offered
func TestServerApp_EmailLoginNeedsSender(t *testing.T) {
	hasEmail := func(app *serverApp) bool {
		for _, p := range app.authenticator.Providers() {
			if p.Name() == "email" {
				return true
			}
		}
		return false
	}
	app := startServerApp(t, nil)
	assert.True(t, hasEmail(app), "a sender is set in the shared setup")

	app = startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Auth.Email.From = " "
		return o
	})
	assert.False(t, hasEmail(app), "no email login without a sender")
}

// TestServerApp_EmailSubscriptionNeedsSender covers what the widget is told: it offers readers an email
// subscription only when email notifications are set up, as the verification mail can't go out otherwise
func TestServerApp_EmailSubscriptionNeedsSender(t *testing.T) {
	app := startServerApp(t, nil)
	assert.True(t, app.restSrv.EmailNotifications, "a sender is set in the shared setup")

	app = startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Notify.Email.From = ""
		return o
	})
	assert.False(t, app.restSrv.EmailNotifications, "no subscription without a sender")
}

// TestServerApp_MailReachesStoredAddress sends a reply notification through the notify library to an SMTP
// server and checks the address each mail goes to. The library percent-decodes the recipients of a mailto
// destination, so an address stored with a % in it reaches that address only when it is escaped for it.
func TestServerApp_MailReachesStoredAddress(t *testing.T) {
	smtpSrv := startSMTPCapture(t) // before the app, so it is closed after the app stops
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.SMTP.Host, o.SMTP.Port = "127.0.0.1", smtpSrv.port()
		o.SMTP.Username, o.SMTP.Password = "", "" // the capture server offers no AUTH
		o.Notify.Admins = nil
		return o
	})

	// thread a <- b <- c <- d <- e <- f, the authors of a to e subscribed, f's reply is the one notified about
	locator := store.Locator{SiteID: "remark", URL: "https://example.org/post"}
	parentID := ""
	var last store.Comment
	for _, userID := range []string{"email_a", "email_b", "email_c", "email_d", "email_e", "email_f"} {
		id, err := app.dataService.Create(store.Comment{Locator: locator, ParentID: parentID, PostTitle: "post",
			Text: "comment of " + userID, User: store.User{ID: userID, Name: userID}})
		require.NoError(t, err)
		last, err = app.dataService.Get(locator, id, store.User{})
		require.NoError(t, err)
		parentID = id
	}
	addresses := map[string]string{"email_a": "a%2Btag@example.org", "email_b": "b+tag@example.org", "email_c": "c&co=x%20@example.org",
		"email_d": "d@[IPv6:2001:db8::1]", "email_e": "/e@example.org"}
	for user, address := range addresses {
		_, err := app.dataService.SetUserEmail("remark", user, address)
		require.NoError(t, err)
	}

	app.notifyService.Submit(notify.Request{Comment: last})
	require.Eventually(t, func() bool { return len(smtpSrv.messages()) == len(addresses) }, serverStartTimeout, serverStartPoll,
		"mail to a, b, c, d and e")
	var to []string
	for _, m := range smtpSrv.messages() {
		to = append(to, m.to...)
	}
	assert.ElementsMatch(t, []string{"a%2Btag@example.org", "b+tag@example.org", "c&co=x%20@example.org", "d@[IPv6:2001:db8::1]",
		"/e@example.org"}, to,
		"each mail goes to the address as stored")
}

func TestServerCommand_makeTelegramNotifyNoChannel(t *testing.T) {
	cmd := ServerCommand{}
	cmd.Notify.Admins = []string{"telegram"}
	cmd.Telegram.Token = "token"
	_, err := cmd.makeTelegramNotify()
	require.EqualError(t, err, "--notify.telegram.chan (NOTIFY_TELEGRAM_CHAN) must be set for admin notifications to work",
		"the error names a flag that exists")
}

// TestServerApp_UnsubscribeTokenIsNotALogin covers the token in unsubscribe links: it names the user
// and their email, is signed with the shared secret and is valid for a century, so the email login
// must not accept it in place of a confirmation token it issued itself.
func TestServerApp_UnsubscribeTokenIsNotALogin(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Admin.Shared.Email = []string{"admin@example.org"} // admin email notifications are on in the shared setup
		return o
	})
	port := app.Port

	destinations, err := app.makeNotifyDestinations(app.authenticator)
	require.NoError(t, err)
	var tkn string
	for _, d := range destinations {
		if e, ok := d.(*notify.Email); ok {
			tkn, err = e.TokenGenFn("email_user1", "user1@example.org", "remark")
			require.NoError(t, err)
		}
	}
	require.NotEmpty(t, tkn, "email notifications are configured, so unsubscribe links carry a token")

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	resp := getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/email/login?token=%s", port, tkn))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "an unsubscribe token is not a login, %s", body)
	for _, c := range resp.Cookies() {
		assert.NotEqual(t, "JWT", c.Name, "no session from an unsubscribe token")
	}
}

// TestServerApp_UnsubscribeLinkPerRecipient follows a reply notification from the notifier through the
// mail sent to every subscriber up the thread to the unsubscribe link in it. A reply reaches the authors
// of all the comments above it, so each mail's link must name its own recipient, or the handler finds
// another user's address in it and refuses to unsubscribe anyone.
func TestServerApp_UnsubscribeLinkPerRecipient(t *testing.T) {
	smtpSrv := startSMTPCapture(t) // before the app, so it is closed after the app stops
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.SMTP.Host, o.SMTP.Port = "127.0.0.1", smtpSrv.port()
		o.SMTP.Username, o.SMTP.Password = "", "" // the capture server offers no AUTH
		o.Admin.Shared.Email = []string{"admin@example.org"}
		return o
	})

	// thread a <- b <- c, the authors of a and b subscribed, c's reply is the one notified about
	locator := store.Locator{SiteID: "remark", URL: "https://example.org/post"}
	create := func(userID, parentID string) store.Comment {
		id, err := app.dataService.Create(store.Comment{Locator: locator, ParentID: parentID, PostTitle: "post",
			Text: "comment of " + userID, User: store.User{ID: userID, Name: userID}})
		require.NoError(t, err)
		c, err := app.dataService.Get(locator, id, store.User{})
		require.NoError(t, err)
		return c
	}
	a := create("email_a", "")
	b := create("email_b", a.ID)
	c := create("email_c", b.ID)
	for user, address := range map[string]string{"email_a": "a@example.org", "email_b": "b@example.org"} {
		_, err := app.dataService.SetUserEmail("remark", user, address)
		require.NoError(t, err)
	}

	app.notifyService.Submit(notify.Request{Comment: c})
	require.Eventually(t, func() bool { return len(smtpSrv.messages()) == 3 }, serverStartTimeout, serverStartPoll,
		"mail to a, b and the admin")

	links := map[string]string{}
	for _, m := range smtpSrv.messages() {
		require.Len(t, m.to, 1, "one recipient per mail")
		header, body := readMail(t, m.data)
		if m.to[0] == "admin@example.org" {
			assert.Empty(t, header.Get("List-Unsubscribe"), "no unsubscribe header in the admin's mail")
			assert.NotContains(t, body, "unsubscribe.html", "no unsubscribe link in the admin's mail")
			continue
		}
		link := strings.TrimSuffix(strings.TrimPrefix(header.Get("List-Unsubscribe"), "<"), ">")
		require.NotEmpty(t, link, "unsubscribe header in the mail to %s", m.to[0])
		assert.Contains(t, body, `href="`+link+`"`, "the link in the text of the mail to %s is the one in its header", m.to[0])
		links[m.to[0]] = link
	}
	require.Len(t, links, 2, "mail to a and b, none to c, who wrote the reply")

	// each link names its own recipient
	handshake := func(link string) string {
		u, err := url.Parse(link)
		require.NoError(t, err)
		claims, err := app.authenticator.TokenService().Parse(u.Query().Get("tkn"))
		require.NoError(t, err)
		require.NotNil(t, claims.Handshake)
		return claims.Handshake.ID
	}
	assert.Equal(t, "email_a::a@example.org", handshake(links["a@example.org"]), "a's link names a")
	assert.Equal(t, "email_b::b@example.org", handshake(links["b@example.org"]), "b's link names b")

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	local := func(link string) string { // the links point at the configured remark URL, the test server is local
		u, err := url.Parse(link)
		require.NoError(t, err)
		return fmt.Sprintf("http://localhost:%d%s", app.Port, u.RequestURI())
	}
	email := func(user string) string {
		address, err := app.dataService.GetUserEmail("remark", user)
		require.NoError(t, err)
		return address
	}

	// a, who wrote the root comment, follows the link from the mail and is unsubscribed, b is not
	resp, err := client.Get(local(links["a@example.org"]))
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode, "a's link unsubscribes a: %s", body)
	assert.Empty(t, email("email_a"), "a unsubscribed")
	assert.Equal(t, "b@example.org", email("email_b"), "b still subscribed")

	// b, the direct parent, unsubscribes the way a mail client does it from the header, with a one-click POST
	resp, err = client.Post(local(links["b@example.org"]), "application/x-www-form-urlencoded",
		strings.NewReader("List-Unsubscribe=One-Click"))
	require.NoError(t, err)
	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode, "b's link unsubscribes b: %s", body)
	assert.Empty(t, email("email_b"), "b unsubscribed")
}

// readMail returns the headers of a mail as sent and its text, decoded from quoted-printable and HTML
func readMail(t *testing.T, data []byte) (header mail.Header, text string) {
	t.Helper()
	m, err := mail.ReadMessage(bytes.NewReader(data))
	require.NoError(t, err)
	body, err := io.ReadAll(quotedprintable.NewReader(m.Body))
	require.NoError(t, err)
	return m.Header, html.UnescapeString(string(body))
}

// smtpCapture is an SMTP server on a loopback port which accepts every mail and keeps it
type smtpCapture struct {
	ln    net.Listener
	wg    sync.WaitGroup
	mu    sync.Mutex
	conns map[net.Conn]struct{}
	mails []capturedMail
}

type capturedMail struct {
	to   []string
	data []byte
}

// startSMTPCapture starts an smtpCapture, stopped when the test ends
func startSMTPCapture(t *testing.T) *smtpCapture {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := &smtpCapture{ln: ln, conns: map[net.Conn]struct{}{}}
	s.wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns[conn] = struct{}{}
			s.mu.Unlock()
			s.wg.Go(func() { s.serve(conn) })
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		s.mu.Lock()
		for conn := range s.conns {
			_ = conn.Close()
		}
		s.mu.Unlock()
		s.wg.Wait()
	})
	return s
}

func (s *smtpCapture) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *smtpCapture) messages() []capturedMail {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.mails)
}

// serve answers one SMTP session with the replies net/smtp needs to deliver a mail without AUTH or TLS
func (s *smtpCapture) serve(conn net.Conn) {
	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		_ = conn.Close()
	}()
	tp := textproto.NewConn(conn)
	if tp.PrintfLine("220 localhost ESMTP") != nil {
		return
	}
	var m capturedMail
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		reply := "250 ok"
		switch strings.ToUpper(verb) {
		case "MAIL":
			m = capturedMail{}
		case "RCPT":
			_, addr, _ := strings.Cut(arg, ":")
			m.to = append(m.to, strings.Trim(addr, "<> "))
		case "DATA":
			if tp.PrintfLine("354 go ahead") != nil {
				return
			}
			if m.data, err = tp.ReadDotBytes(); err != nil {
				return
			}
			s.mu.Lock()
			s.mails = append(s.mails, m)
			s.mu.Unlock()
		case "QUIT":
			_ = tp.PrintfLine("221 bye")
			return
		}
		if tp.PrintfLine("%s", reply) != nil {
			return
		}
	}
}

func TestServerCommand_ExecuteReturnsSetupError(t *testing.T) {
	s := ServerCommand{}
	tmp := t.TempDir()
	args := []string{"--store.bolt.path=/dev/null", "--backup=" + tmp, "--image.fs.path=" + tmp,
		"--avatar.fs.path=" + filepath.Join(tmp, "avatars")}
	parseCmd(t, &s, "https://demo.remark42.com", args...)

	// a misconfiguration comes back as an error for main to report, without a stack dump and exit
	err := s.Execute(args)
	require.ErrorContains(t, err, "failed to setup application: failed to make data store engine")
}

func TestAuthRefreshCache_SetReplaces(t *testing.T) {
	c := newAuthRefreshCache()
	defer c.Close()

	c.Set("tkn", token.Claims{User: &token.User{ID: "first"}})
	c.Set("tkn", token.Claims{User: &token.User{ID: "second"}})
	got, ok := c.Get("tkn")
	require.True(t, ok)
	assert.Equal(t, "second", got.User.ID, "a later refresh of the same token replaces the cached one")
}

func TestCheckPicturesDirs(t *testing.T) {
	tmp := t.TempDir()
	staging := filepath.Join(tmp, "pictures.staging")
	require.NoError(t, os.MkdirAll(staging, 0o750))
	link := filepath.Join(tmp, "link")
	require.NoError(t, os.Symlink(staging, link))

	tbl := []struct {
		name, location, staging string
		refused                 bool
	}{
		{name: "separate directories, as by default", location: filepath.Join(tmp, "pictures"), staging: staging},
		{name: "staging inside the pictures", location: tmp, staging: staging},
		{name: "same directory", location: staging, staging: staging, refused: true},
		{name: "same directory spelled with a trailing slash", location: staging + "/", staging: staging, refused: true},
		{name: "pictures inside staging", location: filepath.Join(staging, "permanent"), staging: staging, refused: true},
		{name: "pictures through a symlink to staging", location: link, staging: staging, refused: true},
		{name: "sibling with a common prefix", location: staging + "-permanent", staging: staging},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			err := checkPicturesDirs(tt.location, tt.staging)
			if tt.refused {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "set two separate directories")
				return
			}
			require.NoError(t, err)
		})
	}

	t.Run("server refuses to start", func(t *testing.T) {
		opts := ServerCommand{}
		parseCmd(t, &opts, "https://demo.remark42.com", "--backup="+tmp, "--store.bolt.path="+tmp,
			"--image.fs.path="+staging, "--image.fs.staging="+staging)
		_, err := opts.newServerApp(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "set two separate directories")
	})

	t.Run("one directory is fine with no edit time, which turns the cleanup off", func(t *testing.T) {
		opts := ServerCommand{}
		parseCmd(t, &opts, "https://demo.remark42.com", "--edit-time=0", "--image.fs.path="+staging, "--image.fs.staging="+staging)
		_, err := opts.makePicturesStore()
		require.NoError(t, err)
	})
}

func TestRunPicturesCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts, cleanups atomic.Int32
		resubmit := func() error {
			if attempts.Add(1) < 3 {
				return errors.New("store not ready")
			}
			return nil
		}
		cleanup := func(ctx context.Context) {
			cleanups.Add(1)
			<-ctx.Done()
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			runPicturesCleanup(ctx, resubmit, cleanup, time.Minute)
		}()

		synctest.Wait()
		assert.Equal(t, int32(1), attempts.Load())
		assert.Equal(t, int32(0), cleanups.Load(), "no cleanup while the resubmit fails")
		time.Sleep(time.Minute)
		synctest.Wait()
		assert.Equal(t, int32(2), attempts.Load(), "the resubmit runs again after the retry interval")
		assert.Equal(t, int32(0), cleanups.Load())
		time.Sleep(time.Minute)
		synctest.Wait()
		assert.Equal(t, int32(3), attempts.Load())
		assert.Equal(t, int32(1), cleanups.Load(), "the cleanup starts once the resubmit succeeds")
		cancel()
		<-done
	})

	t.Run("stopped before the resubmit succeeds", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			var cleanups atomic.Int32
			done := make(chan struct{})
			go func() {
				defer close(done)
				runPicturesCleanup(ctx, func() error { return errors.New("failed") },
					func(context.Context) { cleanups.Add(1) }, time.Minute)
			}()
			synctest.Wait()
			cancel()
			<-done
			assert.Equal(t, int32(0), cleanups.Load())
		})
	})
}

func TestStagingRecoveryStart(t *testing.T) {
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	assert.Equal(t, at, stagingRecoveryStart(&fakeStagingSince{since: at}))
	assert.Equal(t, time.Time{}, stagingRecoveryStart(&fakeStagingSince{since: at, err: errors.New("staging can't be read")}),
		"when staging can't be read, the recovery goes through all comments")
}

func TestStartPicturesRecoveryReadsStagingBeforeReturning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
		ds := &fakeStagingSince{since: at, release: make(chan struct{}), resubmitted: make(chan time.Time, 1)}
		cleaned := make(chan struct{})
		returned := make(chan struct{})
		go func() {
			startPicturesRecovery(t.Context(), ds, []string{"site1"}, func(context.Context) { close(cleaned) })
			close(returned)
		}()

		synctest.Wait()
		select {
		case <-returned:
			t.Error("returned before staging was read, so the server, started next, could answer a preview first")
		default:
		}
		close(ds.release)
		<-returned
		assert.Equal(t, at, <-ds.resubmitted, "the recovery goes through the comments from the time read then")
		<-cleaned
	})
}

// fakeStagingSince answers since and err, after release is closed when it is set
type fakeStagingSince struct {
	since       time.Time
	err         error
	release     chan struct{}
	resubmitted chan time.Time
}

func (f *fakeStagingSince) ResubmitStagingImagesSince(_ []string, since time.Time) error {
	f.resubmitted <- since
	return nil
}

func (f *fakeStagingSince) StagingImagesSince() (time.Time, error) {
	if f.release != nil {
		<-f.release
	}
	return f.since, f.err
}

func TestServerApp_HotlinkProtection(t *testing.T) {
	app := startServerApp(t, nil)
	assert.False(t, app.restSrv.HotlinkProtection, "off by default")
	app = startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Image.HotlinkProtection = true
		return o
	})
	assert.True(t, app.restSrv.HotlinkProtection)
}
