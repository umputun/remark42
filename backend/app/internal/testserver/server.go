package testserver

import (
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// UnusedPort returns a kernel-selected port free on loopback and on all addresses.
func UnusedPort(t *testing.T) int {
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

// WaitHTTP waits for any HTTP response on port and fails the test if the server never answers.
func WaitHTTP(t *testing.T, port int) {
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
