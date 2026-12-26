package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/umputun/remark42/backend/app/internal/testserver"
)

func Test_Main(t *testing.T) {
	port := runMain(t, "--notify.type=none")
	resp, err := http.Get(fmt.Sprintf("http://localhost:%d/api/v1/ping", port))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "pong", string(body))
}

func TestMain_WithWebhook(t *testing.T) {
	var webhookSent atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		webhookSent.Store(1)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))

		b, e := io.ReadAll(r.Body)
		defer r.Body.Close()

		assert.Nil(t, e)
		assert.Equal(t, "Comment: env test", string(b))
	}))
	t.Cleanup(ts.Close) // registered before runMain, so it closes after main has stopped

	t.Setenv("NOTIFY_WEBHOOK_URL", ts.URL)
	t.Setenv("NOTIFY_WEBHOOK_TEMPLATE", "Comment: {{.Orig}}")
	t.Setenv("NOTIFY_WEBHOOK_HEADERS", "Content-Type:application/json")
	port := runMain(t, "--admin-passwd=password", "--site=remark", "--notify.admins=webhook")

	resp, err := http.Post(fmt.Sprintf("http://admin:password@localhost:%d/api/v1/comment", port), "",
		strings.NewReader(`{"text": "env test", "locator":{"url": "https://radio-t.com", "site": "remark"}}`))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusCreated, resp.StatusCode)

	// wait for webhook to be sent before shutting down
	assert.Eventually(t, func() bool {
		return webhookSent.Load() == int32(1)
	}, 30*time.Second, 10*time.Millisecond, "webhook was not sent")
}

// runMain runs the server command through main with its storage in a temporary directory and on
// a free port, which it returns once the server answers. main is stopped with SIGTERM, and waited
// for, when the test ends
func runMain(t *testing.T, args ...string) (port int) {
	t.Helper()
	dir, err := os.MkdirTemp(os.TempDir(), "remark42")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	port = testserver.UnusedPort(t)
	os.Args = append([]string{"test", "server", "--secret=123456", "--store.bolt.path=" + dir, "--backup=" + dir,
		"--avatar.fs.path=" + dir, "--image.fs.path=" + dir, "--port=" + strconv.Itoa(port),
		"--url=https://demo.remark42.com", "--dbg"}, args...)

	finished := make(chan struct{})
	go func() {
		main()
		close(finished)
	}()
	t.Cleanup(func() {
		http.DefaultClient.CloseIdleConnections()
		assert.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		<-finished
	})

	testserver.WaitHTTP(t, port)
	return port
}

func TestGetDump(t *testing.T) {
	dump := getDump()
	assert.Contains(t, dump, "goroutine")
	assert.Contains(t, dump, "[running]")
	assert.Contains(t, dump, "backend/app/main.go")
	t.Logf("\n dump: %s", dump)
}

func TestMain(m *testing.M) {
	// both ignores are for leaks which are detected locally
	goleak.VerifyTestMain(
		m,
		goleak.IgnoreTopFunction("github.com/umputun/remark42/backend/app.init.0.func1"),
		// this will be fixed in https://github.com/hashicorp/golang-lru/issues/159
		goleak.IgnoreTopFunction("github.com/hashicorp/golang-lru/v2/expirable.NewLRU[...].func1"),
		// regexp2, pulled in by chroma for syntax highlighting, keeps one shared clock goroutine
		// alive for up to a second after the last match with a timeout, sleeping in 100ms ticks.
		// it ends on its own, but a binary that finishes inside that window is reported as leaking
		goleak.IgnoreAnyFunction("github.com/dlclark/regexp2/v2.runClock"),
	)
}
