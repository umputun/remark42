package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
