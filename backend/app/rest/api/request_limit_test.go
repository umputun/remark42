package api

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// the port of the api and the one that redirects to it give the body of a GET or HEAD the same time to arrive
func TestRest_GetBodyTimeout(t *testing.T) {
	_, srv := startupT(t)
	ports := []struct {
		name, path string
		handler    http.Handler
		status     int
	}{
		{"api", "/api/v1/config?site=remark42", srv.routes(), http.StatusOK},
		{"redirect to https", "/web/", srv.httpRouter(nil), http.StatusTemporaryRedirect},
	}
	bodies := []struct {
		name, method, header string
		sent, later          string // later comes a second before the time is up
		status               int    // the status of the port when 0
		took                 time.Duration
	}{
		{name: "no body", method: "GET"},
		{name: "whole", method: "GET", header: "Content-Length: 4\r\n", sent: "body"},
		{name: "whole, chunked", method: "GET", header: "Transfer-Encoding: chunked\r\n", sent: "4\r\nbody\r\n0\r\n\r\n"},
		{name: "whole in time", method: "GET", header: "Content-Length: 4\r\n", sent: "bo", later: "dy", took: getBodyTimeout - time.Second},
		{name: "missing", method: "GET", header: "Content-Length: 4\r\n", status: http.StatusRequestTimeout, took: getBodyTimeout},
		{name: "missing, HEAD", method: "HEAD", header: "Content-Length: 4\r\n", status: http.StatusRequestTimeout, took: getBodyTimeout},
		{name: "in part", method: "GET", header: "Content-Length: 4\r\n", sent: "b", later: "o", status: http.StatusRequestTimeout,
			took: getBodyTimeout},
		{name: "in part, chunked", method: "GET", header: "Transfer-Encoding: chunked\r\n", sent: "4\r\nbody\r\n",
			status: http.StatusRequestTimeout, took: getBodyTimeout},
		{name: "without the end, chunked", method: "GET", header: "Transfer-Encoding: chunked\r\n", sent: "4\r\nbody\r\n0\r\n",
			status: http.StatusRequestTimeout, took: getBodyTimeout},
		{name: "malformed", method: "GET", header: "Transfer-Encoding: chunked\r\n", sent: "body\r\n\r\n", status: http.StatusBadRequest},
	}
	for _, port := range ports {
		for _, body := range bodies {
			t.Run(port.name+"/"+body.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					conn := sendRaw(t, port.handler, body.method+" "+port.path+" HTTP/1.1\r\nHost: test\r\n"+body.header+"\r\n"+body.sent)
					if body.later != "" {
						time.Sleep(getBodyTimeout - time.Second)
						_, err := conn.Write([]byte(body.later))
						require.NoError(t, err)
					}
					br := bufio.NewReader(conn)
					resp, err := http.ReadResponse(br, &http.Request{Method: body.method})
					require.NoError(t, err)
					_, err = io.Copy(io.Discard, resp.Body)
					require.NoError(t, err)
					require.NoError(t, resp.Body.Close())
					assert.Equal(t, body.took, time.Since(start))
					if body.status != 0 {
						assert.Equal(t, body.status, resp.StatusCode)
						assert.True(t, resp.Close)
						_, err = br.ReadByte()
						require.ErrorIs(t, err, io.EOF, "the connection is closed")
						return
					}
					assert.Equal(t, port.status, resp.StatusCode)
					assert.False(t, resp.Close, "the connection is kept")

					time.Sleep(getBodyTimeout) // the time for the body does not run on into the next request
					_, err = conn.Write([]byte("GET " + port.path + " HTTP/1.1\r\nHost: test\r\n\r\n"))
					require.NoError(t, err)
					resp, err = http.ReadResponse(br, nil)
					require.NoError(t, err)
					require.NoError(t, resp.Body.Close())
					assert.Equal(t, port.status, resp.StatusCode)
				})
			})
		}
	}

	t.Run("a post has the time of its route", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			conn := sendRaw(t, srv.routes(), "POST /api/v1/counts?site=remark42 HTTP/1.1\r\nHost: test\r\nContent-Length: 2\r\n\r\n[")
			time.Sleep(2 * getBodyTimeout)
			_, err := conn.Write([]byte("]"))
			require.NoError(t, err)
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, http.StatusOK, resp.StatusCode)
		})
	})
}

// the port that redirects to https cuts a stalled response as the port of the api does
func TestRest_RedirectPortStalledResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// the address makes the response longer than the server buffers, so it leaves while the request is handled
		path := "/" + strings.Repeat("a", 5000)
		conn := sendRaw(t, (&Rest{RemarkURL: "https://demo.remark42.com"}).httpRouter(nil), "")
		conn.(interface{ SetReadBufferSize(int) }).SetReadBufferSize(1)
		_, err := conn.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: test\r\n\r\n"))
		require.NoError(t, err)
		time.Sleep(writeStallTimeout + time.Second)
		resp, err := io.ReadAll(conn)
		require.NoError(t, err, "the server has closed the connection")
		assert.Less(t, len(resp), len(path), "the response is cut")
	})
}

// a client that asks for "100 Continue" and does not read it has the same time as for the body
func TestRest_GetBodyTimeoutUnreadContinue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn := sendRaw(t, (&Rest{RemarkURL: "https://demo.remark42.com"}).httpRouter(nil), "")
		conn.(interface{ SetReadBufferSize(int) }).SetReadBufferSize(1)
		_, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: test\r\nExpect: 100-continue\r\nContent-Length: 4\r\n\r\n"))
		require.NoError(t, err)
		time.Sleep(getBodyTimeout + time.Second)
		resp, err := io.ReadAll(conn)
		require.NoError(t, err, "the server has closed the connection")
		assert.Less(t, len(resp), len("HTTP/1.1 100 Continue"))
	})
}

func TestLimitRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		limit := limitRequests(1)
		mux := http.NewServeMux()
		mux.Handle("/", limit(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
		mux.Handle("/slow", limit(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			close(started)
			<-release
			assert.NoError(t, r.Context().Err())
		})))
		ts := httptest.NewTestServer(t, mux)
		status := func(path string) int {
			resp, err := ts.Client().Get("http://example.com" + path)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			return resp.StatusCode
		}

		// a request is counted from the moment it has arrived in full
		arriving, send := io.Pipe()
		req, err := http.NewRequest(http.MethodGet, "http://example.com/slow", arriving)
		require.NoError(t, err)
		req.ContentLength = 4
		slow := make(chan int, 1)
		go func() {
			resp, e := ts.Client().Do(req)
			if e != nil {
				slow <- 0
				return
			}
			_ = resp.Body.Close()
			slow <- resp.StatusCode
		}()
		synctest.Wait()
		assert.Equal(t, http.StatusOK, status("/"), "the first request has not arrived yet")
		_, err = send.Write([]byte("body"))
		require.NoError(t, err)
		require.NoError(t, send.Close())
		<-started
		assert.Equal(t, http.StatusServiceUnavailable, status("/"), "it has, and the limit is reached")
		time.Sleep(2 * getBodyTimeout) // the time for the body does not run on while the request is handled
		close(release)
		assert.Equal(t, http.StatusOK, <-slow)
		assert.Equal(t, http.StatusOK, status("/"))
	})
}

// a request can say that its body has 0 bytes and still leave it open, as HTTP/2 allows
func TestLimitRequests_OpenBodyOfNoLength(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handled := false
		h := limitRequests(1)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { handled = true }))
		arriving, send := io.Pipe()
		r := httptest.NewRequest(http.MethodGet, "/", arriving)
		r.ContentLength = 0
		go h.ServeHTTP(httptest.NewRecorder(), r)
		synctest.Wait()
		assert.False(t, handled, "the body is still open")
		require.NoError(t, send.Close())
		synctest.Wait()
		assert.True(t, handled)
	})
}

// over HTTP/2 only the stream of the request ends, and the connection goes on serving the others
func TestLimitRequests_GetBodyTimeoutHTTP2(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ts := httptest.NewTestServer(t, limitRequests(1)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
		ts.EnableHTTP2 = true
		arriving, send := io.Pipe()
		defer send.Close()
		start := time.Now()
		req, err := http.NewRequest(http.MethodGet, "https://example.com/", arriving)
		require.NoError(t, err)
		req.ContentLength = 4
		resp, err := ts.Client().Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, 2, resp.ProtoMajor)
		assert.Equal(t, http.StatusRequestTimeout, resp.StatusCode)
		assert.Equal(t, getBodyTimeout, time.Since(start))

		var conn httptrace.GotConnInfo
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { conn = i }})
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://example.com/", strings.NewReader("body"))
		require.NoError(t, err)
		resp, err = ts.Client().Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.True(t, conn.Reused, "the connection of the first request")
	})
}
