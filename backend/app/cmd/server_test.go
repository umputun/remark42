package cmd

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	stdimage "image"
	"image/png"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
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
	"github.com/go-pkgz/auth/v2/token"
	"github.com/jessevdk/go-flags"
	bolt "go.etcd.io/bbolt"
	"go.uber.org/goleak"

	cache "github.com/go-pkgz/lcw/v2"
	log "github.com/go-pkgz/lgr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/migrator"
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

	email, err := app.restSrv.DataService.AdminStore.Email("")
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

func TestServerApp_ImportersStoreAvatars(t *testing.T) {
	app := startServerApp(t, nil)
	proxy := app.restSrv.Authenticator.AvatarProxy()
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
			"--avatar.fs.path=" + tmp, "--cache.type=redis_pub_sub", "--cache.redis_addr=wrong_address"},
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

// chooseUnusedPort asks the kernel for a free port from the ephemeral range, which makes a
// collision between concurrently running package test binaries very unlikely
func chooseUnusedPort(t *testing.T) int {
	t.Helper()
	var err error
	for range 10 {
		// probe on the loopback address the tests dial: on macOS a wildcard bind succeeds on a port
		// another process holds on 127.0.0.1 only, and requests to that address then reach the other
		// process instead of the server under test
		ln, loopbackErr := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, loopbackErr, "no free port available")
		port := ln.Addr().(*net.TCPAddr).Port
		require.NoError(t, ln.Close())
		// also check the wildcard bind: on macOS, an outgoing connection from another local
		// address can prevent it even when the port is free on 127.0.0.1
		if ln, err = net.Listen("tcp", fmt.Sprintf(":%d", port)); err == nil {
			require.NoError(t, ln.Close())
			return port
		}
	}
	require.NoError(t, err, "no port free on all addresses")
	return 0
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

// closerFunc is a Close
type closerFunc func() error

func (f closerFunc) Close() error { return f() }

// everything opened during the setup is closed on shutdown, once, in this order, also after one fails to close
func TestServerApp_ShutdownClosesWhatSetupOpened(t *testing.T) {
	orig := newRedisBus
	newRedisBus = func(string, string) (redisBus, error) { return &fakeRedisBus{}, nil }
	t.Cleanup(func() { newRedisBus = orig })
	app, ctx, cancel := prepServerApp(t, func(o ServerCommand) ServerCommand {
		o.Cache.Type = "redis_pub_sub" // with it the email confirmations have a redis connection too
		o.Image.Type, o.Image.Bolt.File = "bolt", filepath.Join(t.TempDir(), "pictures.db")
		return o
	})

	var closed []string
	for i, r := range app.opened {
		app.opened[i].Closer = closerFunc(func() error {
			closed = append(closed, r.name)
			return errors.Join(r.Close(), errors.New("failed"))
		})
	}
	cancel()
	require.NoError(t, app.run(ctx), "a resource that fails to close is logged")
	assert.Equal(t, []string{"data store", "pictures store", "avatar store", "rest server cache", "auth authRefreshCache",
		"the email confirmations store"}, closed)
}

// a setup that fails after the stores are open closes them
func TestServerApp_FailedSetupClosesWhatItOpened(t *testing.T) {
	bus := &fakeRedisBus{}
	orig := newRedisBus
	newRedisBus = func(string, string) (redisBus, error) { return bus, nil }
	t.Cleanup(func() { newRedisBus = orig })

	tmp := t.TempDir()
	opts := ServerCommand{}
	parseCmd(t, &opts, "https://demo.remark42.com", "--store.bolt.path="+tmp, "--backup="+tmp,
		"--image.type=bolt", "--image.bolt.file="+filepath.Join(tmp, "pictures.db"),
		"--avatar.type=bolt", "--avatar.bolt.file="+filepath.Join(tmp, "avatars.db"), "--cache.type=redis_pub_sub",
		"--auth.apple.cid=123", "--auth.apple.tid=123", "--auth.apple.kid=123",
		"--auth.apple.private-key-filepath=testdata/apple-bad.p8")
	_, err := opts.newServerApp(t.Context())
	require.ErrorContains(t, err, "failed to make authenticator")

	assert.True(t, bus.closed, "the cache is closed, and the redis bus with it")
	for _, name := range []string{"remark.db", "pictures.db", "avatars.db"} { // bolt keeps a file locked while it is open
		db, err := bolt.Open(filepath.Join(tmp, name), 0o600, &bolt.Options{Timeout: time.Second})
		require.NoError(t, err, "%s is closed", name)
		require.NoError(t, db.Close())
	}
}

// the data store is opened first, so whatever fails after it has to close it, the other stores included
func TestServerApp_FailedStoreClosesTheDataStore(t *testing.T) {
	tbl := []struct {
		name, err string
		breakOpts func(opts *ServerCommand)
	}{
		{"admin store", "failed to make admin store", func(opts *ServerCommand) { opts.Admin.Type = "unknown" }},
		{"pictures store", "failed to make pictures store", func(opts *ServerCommand) { opts.Image.Type = "unknown" }},
		{"avatar store", "failed to make avatar store", func(opts *ServerCommand) { opts.Avatar.Type = "unknown" }},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			opts := ServerCommand{}
			parseCmd(t, &opts, "https://demo.remark42.com", "--store.bolt.path="+tmp, "--backup="+tmp, "--image.fs.path="+tmp)
			tt.breakOpts(&opts)
			_, err := opts.newServerApp(t.Context())
			require.ErrorContains(t, err, tt.err)

			db, err := bolt.Open(filepath.Join(tmp, "remark.db"), 0o600, &bolt.Options{Timeout: time.Second})
			require.NoError(t, err, "the data store is closed")
			require.NoError(t, db.Close())
		})
	}
}

// the notifier runs until the server stops it, and a setup that failed has no server to do that
func TestServerApp_FailedSetupLeavesNoNotifier(t *testing.T) {
	tmp := t.TempDir()
	opts := ServerCommand{}
	parseCmd(t, &opts, "https://demo.remark42.com", "--store.bolt.path="+tmp, "--backup="+tmp, "--image.fs.path="+tmp,
		"--avatar.fs.path="+tmp, "--notify.users=email", "--smtp.host=127.0.0.1", "--notify.email.from_address=from@example.org",
		"--ssl.type=static")
	logs := &bytes.Buffer{}
	log.Setup(log.Out(logs), log.Err(logs))
	t.Cleanup(func() { log.Setup() })

	_, err := opts.newServerApp(t.Context())
	require.ErrorContains(t, err, "failed to make config of ssl server params")
	assert.NotContains(t, logs.String(), "create notifier service", "a notifier nobody stops was started")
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

func TestServerApp_MakeCacheLimitsKeySize(t *testing.T) {
	orig := newRedisBus
	newRedisBus = func(string, string) (redisBus, error) { return &fakeRedisBus{}, nil }
	t.Cleanup(func() { newRedisBus = orig })

	for _, cacheType := range []string{"mem", "redis_pub_sub"} {
		t.Run(cacheType, func(t *testing.T) {
			opts := ServerCommand{}
			parseCmd(t, &opts, "https://demo.remark42.com", "--cache.type="+cacheType)
			c, err := opts.makeCache()
			require.NoError(t, err)
			defer c.Close()

			// the number of times the answer is made for two requests with a key of the given size
			loads := func(size int) (res int) {
				key := cache.NewKey("remark").Scopes("remark")
				key = key.ID(strings.Repeat("x", size-len(key.String())))
				require.Len(t, key.String(), size)
				for range 2 {
					data, err := c.Get(key, func() ([]byte, error) { res++; return []byte("answer"), nil })
					require.NoError(t, err)
					assert.Equal(t, "answer", string(data))
				}
				return res
			}
			assert.Equal(t, 1, loads(maxCacheKey), "the longest key is cached")
			assert.Equal(t, 2, loads(maxCacheKey+1), "an answer with a longer key is served, not cached")
		})
	}
}

func TestServerApp_ExpireCache(t *testing.T) {
	orig := newRedisBus
	newRedisBus = func(string, string) (redisBus, error) { return &fakeRedisBus{}, nil }
	t.Cleanup(func() { newRedisBus = orig })

	for _, cacheType := range []string{"mem", "redis_pub_sub"} {
		t.Run(cacheType, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opts := ServerCommand{}
				parseCmd(t, &opts, "https://demo.remark42.com", "--cache.type="+cacheType, "--site=first", "--site=second")
				c, err := opts.makeCache()
				require.NoError(t, err)
				go opts.expireCache(t.Context(), c)

				blockedUntil := time.Now().Add(cachedFor + time.Minute)
				blocked := func(site string) string {
					data, err := c.Get(cache.NewKey(site).ID("find").Scopes(site), func() ([]byte, error) {
						return fmt.Append(nil, time.Now().Before(blockedUntil)), nil
					})
					require.NoError(t, err)
					return string(data)
				}

				time.Sleep(cachedFor + time.Second) // past the first time the cache is emptied
				for _, site := range opts.Sites {
					assert.Equal(t, "true", blocked(site))
				}
				time.Sleep(cachedFor - 2*time.Second)
				for _, site := range opts.Sites {
					assert.Equal(t, "true", blocked(site), "a value stays in the cache until then")
				}
				time.Sleep(2 * time.Second)
				for _, site := range opts.Sites {
					assert.Equal(t, "false", blocked(site), "a block that ran out is still shown")
				}
			})
		})
	}
}

// TestServerApp_PictureShownOnAnotherSite checks that the server tells its data store about all of its sites: they
// share the image store, so a picture has to stay until the last site showing it lets it go
func TestServerApp_PictureShownOnAnotherSite(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Sites = []string{"first", "second"}
		return o
	})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, stdimage.NewRGBA(stdimage.Rect(0, 0, 4, 4))))
	picture, err := app.restSrv.ImageService.Save("user1", &buf)
	require.NoError(t, err)

	ids := map[string]string{}
	locator := func(site string) store.Locator {
		return store.Locator{SiteID: site, URL: "https://" + site + ".example.com/post"}
	}
	for _, site := range app.Sites {
		ids[site], err = app.restSrv.DataService.Create(store.Comment{Locator: locator(site), User: store.User{ID: "user1", Name: "user 1"},
			PostTitle: "post", Text: `<img src="` + app.restSrv.ImageService.ImageAPI + picture + `"/>`})
		require.NoError(t, err)
	}

	require.NoError(t, app.restSrv.DataService.Delete(locator("first"), ids["first"], store.SoftDelete))
	_, err = app.restSrv.ImageService.Load(picture)
	require.NoError(t, err, "the second site still shows the picture")

	require.NoError(t, app.restSrv.DataService.Delete(locator("second"), ids["second"], store.SoftDelete))
	_, err = app.restSrv.ImageService.Load(picture)
	require.Error(t, err, "no site shows the picture any more")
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

	pictures, _, err := cmd.makePicturesStore()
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
		_, _, err := opts.makePicturesStore()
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
