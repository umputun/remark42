package api

import (
	"bytes"
	"context"
	"crypto/tls"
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
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stallServer runs handler in the server Run starts, with the given write timeout, on Go's in-memory network. In a
// synctest bubble its clock is fake and moves only while everything waits, so a slow machine never uses up a timeout.
// A write blocks once the client has socketBuffer bytes to read, as on a full socket. wrap, when set, gets each
// connection of the client below TLS. It returns the client and the URL to send its requests to
func stallServer(t *testing.T, timeout time.Duration, h2 bool, handler http.Handler,
	wrap func(net.Conn) net.Conn) (client *http.Client, url string) {
	t.Helper()
	ts := httptest.NewTestServer(t, nil)
	ts.Config = (&Rest{writeStallTimeout: timeout}).makeHTTPServer("127.0.0.1", 0, handler)
	ts.EnableHTTP2 = h2
	client = ts.Client()
	tr := client.Transport.(*http.Transport)
	limit := func(c net.Conn) net.Conn {
		c.(interface{ SetReadBufferSize(size int) }).SetReadBufferSize(socketBuffer)
		if wrap != nil {
			return wrap(c)
		}
		return c
	}
	dial, dialTLS := tr.DialContext, tr.DialTLSContext
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return limit(c), nil
	}
	tr.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dialTLS(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return tls.Client(limit(c.(*tls.Conn).NetConn()), tr.TLSClientConfig), nil
	}
	if h2 {
		return client, "https://example.com"
	}
	return client, "http://example.com"
}

// socketBuffer is how much a connection of stallServer holds unread, far below an HTTP/2 client's stream window
const socketBuffer = 64 * 1024

func TestStalledWriteLimit_CutsStalledClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const timeout = 100 * time.Millisecond
		written, start := make(chan error, 1), time.Now()
		handler := stalledWriteLimit(timeout, timeout)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			chunk := make([]byte, 1024*1024)
			for {
				if _, err := w.Write(chunk); err != nil {
					written <- err
					return
				}
			}
		}))
		client, url := stallServer(t, timeout, false, handler, nil)

		resp, err := client.Get(url)
		require.NoError(t, err)
		defer resp.Body.Close() // its body is never read; closed ahead of the server, so a blocked handler gets out

		select {
		case err := <-written:
			assert.ErrorIs(t, err, os.ErrDeadlineExceeded)
			assert.Equal(t, timeout, time.Since(start), "a write gets the whole timeout and no more")
		case <-time.After(waitTimeout):
			t.Fatal("the response to a client that reads nothing was never cut")
		}
	})
}

func TestStalledWriteLimit_KeepsMovingResponse(t *testing.T) {
	t.Run("http/1.1", func(t *testing.T) { synctest.Test(t, func(t *testing.T) { testKeepsMovingResponse(t, false) }) })
	t.Run("http/2", func(t *testing.T) { synctest.Test(t, func(t *testing.T) { testKeepsMovingResponse(t, true) }) })
}

func testKeepsMovingResponse(t *testing.T, h2 bool) {
	const timeout = 300 * time.Millisecond
	big := bytes.Repeat([]byte("x"), 32*1024*1024)
	written := make(chan error, 1)
	// the same timeout for an HTTP/2 stream, so the pauses below outlast it, and for the server, whose HTTP/2 write
	// timeout must not cut a moving response either
	handler := stalledWriteLimit(timeout, timeout)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		_, err := w.Write(big) // one write that takes the slow reader below many timeouts
		written <- err
	}))
	client, url := stallServer(t, timeout, h2, handler, nil)

	resp, err := client.Get(url)
	require.NoError(t, err)
	defer resp.Body.Close()
	total, buf := 0, make([]byte, 64*1024)
	for {
		n, err := resp.Body.Read(buf)
		total += n
		if err != nil {
			require.ErrorIs(t, err, io.EOF, "the response ends cleanly")
			break
		}
		time.Sleep(time.Duration(n) * time.Second / (1024 * 1024)) // 1 MB/s, so each 300 KB of the write take a timeout
	}
	require.NoError(t, <-written)
	assert.Equal(t, 2*len("chunk")+len(big), total)
}

// a request with a body gets a read deadline with each chunk of its response; one left behind would fire in the pause
// between chunks, in the server's read of the connection that follows the body, and cancel the request's context
func TestStalledWriteLimit_KeepsContextOfRequestWithBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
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
		client, url := stallServer(t, timeout, false, handler, nil)

		resp, err := client.Post(url, "text/plain", strings.NewReader("body"))
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, "chunkchunk", string(body))
		require.NoError(t, <-done, "the request is not canceled while its response is written")
	})
}

// a client reading slowly but steadily keeps its response only if a write blocked on it returns as it reads. Without
// limitUnsent the kernel takes megabytes ahead of the client, and a blocked write waits for a large part of them to
// drain, longer than the timeout. With it the server is never far ahead, so a write returns before the client has read
// that much. limitUnsent is Linux only and acts in the kernel, so this test needs a real connection
func TestStalledWriteLimit_KeepsSlowReader(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("limitUnsent is Linux only")
	}
	const size, read, ahead = 16 * 1024 * 1024, 1024 * 1024, 512 * 1024 // about twice what limitUnsent allows
	var sent atomic.Int64
	written := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, writeStallChunk) // as stalledWriteLimit writes a response
		for sent.Load() < size {
			n, err := w.Write(chunk)
			sent.Add(int64(n))
			if err != nil {
				written <- err
				return
			}
		}
		written <- nil
	})
	ts := httptest.NewUnstartedServer(handler)
	ts.Config = (&Rest{}).makeHTTPServer("127.0.0.1", 0, handler)
	ts.Start()
	defer ts.Close()
	tr := ts.Client().Transport.(*http.Transport)
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		// set explicitly, the kernel does not grow it, so what the client has not read stays with the server
		return c, c.(*net.TCPConn).SetReadBuffer(socketBuffer)
	}

	resp, err := ts.Client().Get(ts.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	_, err = io.CopyN(io.Discard, resp.Body, read)
	require.NoError(t, err)
	require.Never(t, func() bool { return sent.Load() > read+ahead }, time.Second, pollInterval,
		"the server got more than %d KiB ahead of the client", ahead/1024)
	rest, err := io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	assert.Equal(t, int64(size-read), rest)
	require.NoError(t, <-written)
}

// over HTTP/2 the stream deadline alone can't free a handler whose client stops reading the connection, as the
// reset frame waits behind the blocked connection write; the server built by makeHTTPServer closes the connection
func TestStalledWriteLimit_CutsStalledHTTP2Client(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const timeout = 200 * time.Millisecond
		written := make(chan error, 1)
		stop, clientDone := make(chan struct{}), make(chan struct{})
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
		client, url := stallServer(t, timeout, true, handler, func(c net.Conn) net.Conn {
			return &stopReadingConn{Conn: c, left: 64 * 1024, stop: stop}
		})
		defer func() { // ahead of the server's close: lets the client out and waits for it
			close(stop)
			<-clientDone
			client.CloseIdleConnections()
		}()
		go func() {
			defer close(clientDone)
			resp, err := client.Get(url)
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
	})
}

// the streams of one HTTP/2 connection take turns on it, a frame of each in a turn, so over a slow link a chunk of
// one waits behind the others for longer than the timeout while the connection keeps moving; none of them is cut.
// A download sends most of its body from the handler, a small response all of it after the handler returns, flushed
// by stalledWriteLimit on the stream's clock
func TestStalledWriteLimit_KeepsSharedHTTP2Connection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const timeout, rate = 200 * time.Millisecond, 1024 * 1024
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
		var dials atomic.Int32
		client, url := stallServer(t, timeout, true, handler, func(c net.Conn) net.Conn {
			dials.Add(1)
			return &pacedConn{Conn: c, rate: rate}
		})
		defer func() {
			client.CloseIdleConnections()
			time.Sleep(time.Second) // the paced read of the closed connection returns
		}()
		get := func(path string, size int, started *sync.WaitGroup) error {
			resp, err := client.Get(url + path)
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
			assert.NoError(t, <-read, "the response arrives whole")
		}
		for range downloads + small {
			assert.NoError(t, <-written)
		}
		assert.Equal(t, int32(1), dials.Load(), "the requests share one connection")
	})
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
	synctest.Test(t, func(t *testing.T) {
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
		client, url := stallServer(t, timeout, true, handler, nil)

		stalled, err := client.Get(url + "/stalled") // its body is never read, so its stream window runs out
		require.NoError(t, err)
		require.Equal(t, 2, stalled.ProtoMajor)
		defer stalled.Body.Close()
		stop, readerDone := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(readerDone)
			resp, err := client.Get(url + "/moving") // the same connection, read all the time
			if err != nil {
				return
			}
			defer resp.Body.Close()
			buf := make([]byte, 64*1024)
			for {
				select {
				case <-stop:
					return
				case <-time.After(timeout / 100):
				}
				if _, err := resp.Body.Read(buf); err != nil {
					return
				}
			}
		}()
		defer func() {
			close(stop)
			<-readerDone
			client.CloseIdleConnections()
		}()

		select {
		case res := <-results:
			require.Equal(t, "/stalled", res.path, "the stream the client reads keeps going: %v", res.err)
			require.Error(t, res.err)
			assert.ErrorIs(t, res.err, os.ErrDeadlineExceeded, "the stream is reset by its deadline, not the connection lost")
			assert.Equal(t, streamTimeout, res.took, "the stream gets the stream timeout")
		case <-time.After(waitTimeout):
			t.Fatal("the stream the client stopped reading was never cut")
		}
	})
}

// a stream the client resets while its handler still writes must not keep the connection in memory once the client
// has closed it, as a timer of Go's server does for a deadline set on a stream that has already closed
func TestStalledWriteLimit_ReleasesResetHTTP2Stream(t *testing.T) {
	const timeout = time.Hour // none runs out here; a timer left behind would hold the connection for as long
	parked, wrote := make(chan struct{}), make(chan error, 1)
	handler := stalledWriteLimit(timeout, timeout)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

// what a handler leaves buffered is written after it returns, and a client that reads nothing by then loses the
// connection too
func TestStalledWriteLimit_CutsStalledTail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const timeout = 100 * time.Millisecond
		inner := stalledWriteLimit(timeout, timeout)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("tail")) // stays in the server's buffer
		}))
		returned := make(chan time.Duration, 1)
		start := time.Now()
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			inner.ServeHTTP(w, r)
			returned <- time.Since(start)
		})
		client, url := stallServer(t, timeout, false, handler, func(c net.Conn) net.Conn {
			c.(interface{ SetReadBufferSize(size int) }).SetReadBufferSize(0) // as with a full socket, every write blocks
			return c
		})
		client.Timeout = waitTimeout

		resp, err := client.Get(url)
		if err == nil {
			_ = resp.Body.Close()
		}
		require.ErrorIs(t, err, io.EOF, "the server closes the connection")
		assert.Equal(t, timeout, time.Since(start), "the rest gets the whole timeout and no more")
		assert.Zero(t, <-returned, "the handler was not held by the client")
	})
}

// what a handler leaves buffered is flushed on the stream's clock, so a stream whose window the client never opens is
// reset even after its handler has returned
func TestStalledWriteLimit_CutsStalledHTTP2Tail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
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
		client, url := stallServer(t, timeout, true, handler, nil)
		client.Transport.(*http.Transport).HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: window}
		defer client.CloseIdleConnections()
		resp, err := client.Get(url) // its body is not read until the stream is reset
		require.NoError(t, err)
		require.Equal(t, 2, resp.ProtoMajor)
		defer resp.Body.Close()

		select {
		case d := <-took:
			assert.Equal(t, streamTimeout, d, "the final flush runs on the stream's clock")
		case <-time.After(waitTimeout):
			t.Fatal("the stream whose window never opened was not reset")
		}
		body, err := io.ReadAll(resp.Body)
		require.Error(t, err, "the stream was reset, so the body is cut")
		assert.Len(t, body, window)
	})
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
