package cmd

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	log "github.com/go-pkgz/lgr"
	"github.com/stretchr/testify/assert"
)

func TestImport_Execute(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, r.URL.Path, "/api/v1/admin/import")
		assert.Equal(t, "POST", r.Method)
		user, passwd, ok := r.BasicAuth()
		assert.True(t, ok, "request carries basic auth")
		assert.Equal(t, "admin:secret", user+":"+passwd)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, "blah\nblah2\n12345678\n", string(body))

		fmt.Fprintln(w, "some response")
		fmt.Fprintln(w, string(body))
	}))
	defer ts.Close()

	cmd := ImportCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--file=testdata/import.txt", "--admin-passwd=secret")
	err := cmd.Execute(nil)
	assert.NoError(t, err)

	cmd = ImportCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--file=testdata/import.txt.gz", "--admin-passwd=secret")
	err = cmd.Execute(nil)
	assert.NoError(t, err)
}

func TestImport_ExecuteNoPassword(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, r.URL.Path, "/api/v1/admin/import")
		assert.Equal(t, "POST", r.Method)
		user, passwd, ok := r.BasicAuth()
		assert.True(t, ok, "request carries basic auth")
		assert.Equal(t, "admin:", user+":"+passwd)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, "blah\nblah2\n12345678\n", string(body))

		w.WriteHeader(401)
		fmt.Fprint(w, "Unauthorized")
	}))
	defer ts.Close()

	cmd := ImportCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--file=testdata/import.txt")
	err := cmd.Execute(nil)
	assert.EqualError(t, err, "error response \"401 Unauthorized\", ensure you have set ADMIN_PASSWD and provided it to the command you're running: Unauthorized")

	cmd = ImportCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--file=testdata/import.txt.gz")
	err = cmd.Execute(nil)
	assert.EqualError(t, err, "error response \"401 Unauthorized\", ensure you have set ADMIN_PASSWD and provided it to the command you're running: Unauthorized")
}

func TestImport_ExecuteRedirected(t *testing.T) {
	tbl := []struct {
		name     string
		location string // value of the Location header, none when empty
		target   string // address the error names, a path is on the test server
	}{
		{
			name:     "to another scheme and host",
			location: "https://remark42.example.com/api/v1/admin/import?provider=disqus&site=remark",
			target:   "https://remark42.example.com/api/v1/admin/import?provider=disqus&site=remark",
		},
		{name: "to a path on the same host", location: "/comments/api/v1/admin/import", target: "/comments/api/v1/admin/import"},
		{name: "without location"},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/v1/admin/import", r.URL.Path)
				assert.Equal(t, "provider=disqus&site=remark", r.URL.RawQuery)
				if tt.location != "" {
					w.Header().Set("Location", tt.location)
				}
				w.WriteHeader(http.StatusTemporaryRedirect)
				fmt.Fprint(w, "moved")
			}))
			defer ts.Close()

			cmd := ImportCommand{}
			parseCmd(t, &cmd, ts.URL, "--site=remark", "--file=testdata/import.txt", "--admin-passwd=secret")
			err := cmd.Execute(nil)

			if tt.target == "" {
				assert.EqualError(t, err, `error response "307 Temporary Redirect", moved`)
				return
			}
			target := tt.target
			if strings.HasPrefix(target, "/") {
				target = ts.URL + target
			}
			assert.EqualError(t, err, `error response "307 Temporary Redirect", the server redirected the request to "`+target+
				`"; set REMARK_URL or --url to the address Remark42 is served on`)
		})
	}
}

func TestImport_ExecuteFailed(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, r.URL.Path, "/api/v1/admin/import")
		assert.Equal(t, "POST", r.Method)
		fmt.Fprintln(w, "some response")
	}))
	defer ts.Close()

	cmd := ImportCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--file=testdata/import-no.txt", "--admin-passwd=secret")
	err := cmd.Execute(nil)
	t.Log(err)
	assert.Error(t, err, "fail on no such file")
	assert.Contains(t, err.Error(), "no such file or directory")

	// the kernel chose the closed server's port and nothing listens on it now, so a connection to it is refused
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	cmd = ImportCommand{}
	parseCmd(t, &cmd, closed.URL, "--site=remark", "--file=testdata/import.txt", "--admin-passwd=secret")
	err = cmd.Execute(nil)
	t.Log(err)
	assert.Error(t, err, "fail on connection refused")
	assert.Contains(t, err.Error(), "connection refused")

	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("%+v", r)
		w.WriteHeader(400)
		fmt.Fprintln(w, "some response with 400")
	}))
	defer ts2.Close()
	cmd = ImportCommand{}
	parseCmd(t, &cmd, ts2.URL, "--site=remark", "--file=testdata/import.txt", "--admin-passwd=secret")
	err = cmd.Execute(nil)
	t.Log(err)
	assert.Error(t, err)
}

func TestImport_ExecuteTimeout(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		assert.Equal(t, r.URL.Path, "/api/v1/admin/import")
		assert.Equal(t, "POST", r.Method)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, "blah\nblah2\n12345678\n", string(body))
		// hold the response until the client gives up on its own timeout
		<-r.Context().Done()
	}))
	defer ts.Close()

	cmd := ImportCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--file=testdata/import.txt", "--timeout=300ms", "--admin-passwd=secret")
	err := cmd.Execute(nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "deadline exceeded")
}
