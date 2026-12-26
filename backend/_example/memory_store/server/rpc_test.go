/*
 * Copyright 2020 Umputun. All rights reserved.
 * Use of this source code is governed by a MIT-style
 * license that can be found in the LICENSE file.
 */

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/go-pkgz/jrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store/engine"
	"github.com/umputun/remark42/memory_store/accessor"
)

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
	}, 30*time.Second, 10*time.Millisecond, "http server on port %d didn't start", port)
}

func prepTestStore(t *testing.T) jrpc.Client {
	t.Helper()
	mg := accessor.NewMemData()
	adm := accessor.NewMemAdminStore("secret")
	img := accessor.NewMemImageStore()
	s := NewRPC(mg, adm, img, jrpc.NewServer("/test"))

	admRec := accessor.AdminRec{
		SiteID:  "test-site",
		IDs:     []string{"id1", "id2"},
		Email:   "admin@example.com",
		Enabled: true,
	}
	adm.Set("test-site", admRec)

	admRecDisabled := admRec
	admRecDisabled.Enabled = false
	adm.Set("test-site-disabled", admRecDisabled)

	return serve(t, s)
}

// serve runs s on a free port, waits until it answers and returns a client for it; the server
// shuts down when the test ends
func serve(t *testing.T, s *RPC) jrpc.Client {
	t.Helper()
	port := chooseUnusedPort(t)
	go func() {
		_ = s.Run(port)
	}()
	t.Cleanup(func() {
		// every test client here uses http.DefaultTransport, so their keep-alive connections
		// sit in one shared pool; Shutdown waits on them and hits its own 5s deadline otherwise
		http.DefaultTransport.(*http.Transport).CloseIdleConnections()
		require.NoError(t, s.Shutdown())
	})

	waitForHTTPServerStart(t, port)
	return jrpc.Client{API: fmt.Sprintf("http://localhost:%d/test", port), Client: http.Client{Timeout: 30 * time.Second}}
}

// a plugin serving only some of the stores passes nil for the others
func TestRPC_NewWithoutAdminAndImageStores(t *testing.T) {
	require.NotPanics(t, func() { NewRPC(accessor.NewMemData(), nil, nil, jrpc.NewServer("/test")) })
}

func TestHandle2(t *testing.T) {
	type call struct {
		a string
		b int
	}
	var calls []call
	fn := handle2("store", func(st, a string, b int) error {
		require.Equal(t, "store", st)
		calls = append(calls, call{a: a, b: b})
		if a == "fail" {
			return errors.New("method failed")
		}
		return nil
	})

	resp := fn(5, json.RawMessage(`["site",3]`))
	assert.Empty(t, resp.Error)
	assert.Equal(t, uint64(5), resp.ID, "the response carries the request id")
	require.NotNil(t, resp.Result)
	assert.JSONEq(t, "null", string(*resp.Result))
	assert.Equal(t, []call{{a: "site", b: 3}}, calls, "the first param goes to the first argument")

	resp = fn(6, json.RawMessage(`["fail",1]`))
	assert.Equal(t, "method failed", resp.Error, "the method's error is the response's error")
	assert.Equal(t, uint64(6), resp.ID)

	calls = nil
	for _, params := range []string{`[1,2]`, `["site","x"]`, `["site"]`, `[]`, `"site"`} {
		resp = fn(7, json.RawMessage(params))
		assert.NotEmpty(t, resp.Error, "params %s", params)
	}
	assert.Empty(t, calls, "the method isn't called with params it can't take")
}

func TestHandle0(t *testing.T) {
	type info struct{ N int }
	var called int
	var err error
	fn := handle0("store", func(st string) (info, error) {
		require.Equal(t, "store", st)
		called++
		return info{N: called}, err
	})

	resp := fn(9, json.RawMessage(`["ignored"]`))
	assert.Empty(t, resp.Error)
	assert.Equal(t, uint64(9), resp.ID, "the response carries the request id")
	require.NotNil(t, resp.Result)
	assert.JSONEq(t, `{"N":1}`, string(*resp.Result))

	err = errors.New("method failed")
	resp = fn(10, nil)
	assert.Equal(t, "method failed", resp.Error, "the method's error is the response's error")
	assert.Equal(t, uint64(10), resp.ID)
	assert.Equal(t, 2, called)
}

// closeFailEngine is an engine whose Close fails, to see the error reach the caller
type closeFailEngine struct{ engine.Interface }

func (closeFailEngine) Close() error { return errors.New("close failed") }

func TestRPC_closeHndlError(t *testing.T) {
	re := engine.RPC{Client: serve(t, NewRPC(closeFailEngine{}, nil, nil, jrpc.NewServer("/test")))}
	assert.EqualError(t, re.Close(), "close failed")
}
