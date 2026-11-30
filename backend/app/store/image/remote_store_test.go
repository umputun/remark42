package image

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-pkgz/jrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/umputun/remark42/backend/app/store/internal/rpccall"
)

func TestRemote_SaveWithID(t *testing.T) {
	ts := testServer(t, fmt.Sprintf(`{"method":"image.save_with_id","params":["54321",%q],"id":1}`, gopher),
		`{"id":1}`)
	defer ts.Close()
	c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}

	var a Store = &c
	_ = a

	err := c.Save("54321", gopherPNGBytes())
	assert.NoError(t, err)
}

func TestRemote_LoadHidesStoreAddress(t *testing.T) {
	c := RPC{Client: jrpc.Client{API: "http://image-store.internal:9191/rpc", Client: refusingClient()}}
	_, err := c.Load("54321")
	assert.EqualError(t, err, "remote call failed for image.load")
	err = c.Save("54321", gopherPNGBytes())
	assert.EqualError(t, err, "remote call failed for image.save_with_id")
}

// refusingClient returns a client whose every connection fails as a refused one would, with the address it dialed
func refusingClient() http.Client {
	return http.Client{Transport: &http.Transport{DialContext: func(_ context.Context, network, _ string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: network, Addr: &net.TCPAddr{IP: net.IPv4(10, 1, 2, 3), Port: 9191},
			Err: errors.New("connect: connection refused")}
	}}}
}

func TestRemote_Load(t *testing.T) {
	ts := testServer(t, `{"method":"image.load","params":"54321","id":1}`,
		fmt.Sprintf(`{"result":"%v","id":1}`, gopher))
	defer ts.Close()
	c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}

	var a Store = &c
	_ = a

	res, err := c.Load("54321")
	assert.NoError(t, err)
	assert.Equal(t, gopherPNGBytes(), res)
}

// a remote that answers null or nothing to a call that has to return a value gives an error, not a panic
func TestRemote_NoResult(t *testing.T) {
	for _, resp := range []string{`{"result":null,"id":1}`, `{"id":1}`} {
		t.Run(resp, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, resp)
			}))
			defer ts.Close()
			c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}

			img, err := c.Load("54321")
			require.ErrorIs(t, err, rpccall.ErrNoResult)
			assert.EqualError(t, err, "remote store returned no result for image.load", "the error names the call")
			assert.Nil(t, img)
			info, err := c.Info()
			require.ErrorIs(t, err, rpccall.ErrNoResult)
			assert.EqualError(t, err, "remote store returned no result for image.info")
			assert.Equal(t, StoreInfo{}, info)
		})
	}
}

// a result that fails to decode gives no part of it: the first member is decoded before the second fails
func TestRemote_InfoBadResult(t *testing.T) {
	ts := testServer(t, `{"method":"image.info","id":1}`,
		`{"result":{"FirstStagingImageTS":"2026-01-01T00:00:00Z","FirstStagingImageTS":42},"id":1}`)
	defer ts.Close()
	c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}

	info, err := c.Info()
	require.Error(t, err)
	assert.Equal(t, StoreInfo{}, info)
}

func TestRemote_Delete(t *testing.T) {
	ts := testServer(t, `{"method":"image.delete","params":"54321","id":1}`, `{}`)
	defer ts.Close()
	c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}

	var a Store = &c
	_ = a

	err := c.Delete("54321")
	assert.NoError(t, err)
}

func TestRemote_Commit(t *testing.T) {
	ts := testServer(t, `{"method":"image.commit","params":"gopher_id","id":1}`, `{"id":1}`)
	defer ts.Close()
	c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}

	var a Store = &c
	_ = a

	err := c.Commit("gopher_id")
	assert.NoError(t, err)
}

func TestRemote_ResetCleanupTimer(t *testing.T) {
	ts := testServer(t, `{"method":"image.reset_cleanup_timer","params":"gopher_id","id":1}`, `{"id":1}`)
	defer ts.Close()
	c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}

	var a Store = &c
	_ = a

	err := c.ResetCleanupTimer("gopher_id")
	assert.NoError(t, err)
}

func TestRemote_Cleanup(t *testing.T) {
	ts := testServer(t, `{"method":"image.cleanup","params":60000000000,"id":1}`, `{"id":1}`)
	defer ts.Close()
	c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}

	var a Store = &c
	_ = a

	err := c.Cleanup(context.TODO(), time.Minute)
	assert.NoError(t, err)
}

func TestRemote_Info(t *testing.T) {
	ts := testServer(t, `{"method":"image.info","id":1}`,
		`{"result":{"FirstStagingImageTS":"0001-01-01T00:00:01Z"},"id":1}`)
	defer ts.Close()
	c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}

	var a Store = &c
	_ = a

	info, err := c.Info()
	assert.NoError(t, err)
	assert.False(t, info.FirstStagingImageTS.IsZero())
}

func testServer(t *testing.T, req, resp string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		assert.Equal(t, req, string(body))
		_, _ = fmt.Fprint(w, resp)
	}))
}
