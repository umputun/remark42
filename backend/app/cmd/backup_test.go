package cmd

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBackup_Execute(t *testing.T) {
	tmp := t.TempDir()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, r.URL.Path, "/api/v1/admin/export")
		assert.Equal(t, "GET", r.Method)
		user, passwd, ok := r.BasicAuth()
		assert.True(t, ok, "request carries basic auth")
		assert.Equal(t, "admin:secret", user+":"+passwd)
		fmt.Fprint(w, "blah\nblah2\n12345678\n")
	}))
	defer ts.Close()

	cmd := BackupCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--path="+tmp, "--file={{.SITE}}-test.export", "--admin-passwd=secret")
	err := cmd.Execute(nil)
	assert.NoError(t, err)
	data, err := os.ReadFile(tmp + "/remark-test.export")
	require.NoError(t, err)
	assert.Equal(t, "blah\nblah2\n12345678\n", string(data))
}

func TestBackup_ExecuteNoPassword(t *testing.T) {
	tmp := t.TempDir()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, r.URL.Path, "/api/v1/admin/export")
		assert.Equal(t, "GET", r.Method)
		user, passwd, ok := r.BasicAuth()
		assert.True(t, ok, "request carries basic auth")
		assert.Equal(t, "admin:", user+":"+passwd)
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, "Unauthorized")
	}))
	defer ts.Close()

	cmd := BackupCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--path="+tmp, "--file={{.SITE}}-test.export")
	err := cmd.Execute(nil)
	assert.EqualError(t, err, "error response \"401 Unauthorized\", ensure you have set ADMIN_PASSWD and provided it to the command you're running: Unauthorized")
}

func TestBackup_ExecuteFailedStatus(t *testing.T) {
	tmp := t.TempDir()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, r.URL.Path, "/api/v1/admin/export")
		assert.Equal(t, "GET", r.Method)
		w.WriteHeader(400)
		fmt.Fprint(w, "some error")
	}))
	defer ts.Close()

	cmd := BackupCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--path="+tmp, "--file={{.SITE}}-test.export", "--admin-passwd=secret")
	err := cmd.Execute(nil)
	assert.EqualError(t, err, `error response "400 Bad Request", some error`)
}

func TestBackup_ExecuteFailedWrite(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, r.URL.Path, "/api/v1/admin/export")
		assert.Equal(t, "GET", r.Method)
		fmt.Fprint(w, "blah\nblah2\n12345678\n")
	}))
	defer ts.Close()

	cmd := BackupCommand{}
	tmp := t.TempDir()
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--path="+tmp,
		"--file="+tmp+"/no-such-dir/{{.SITE}}-test.export", "--admin-passwd=secret")
	err := cmd.Execute(nil)
	fname := tmp + "/no-such-dir/remark-test.export"
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.Contains(t, err.Error(), "can't create backup file "+fname+": ")
}

func TestBackup_ExecuteBrokenTransferKeepsEarlierFile(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000") // the transfer breaks off after a part of the body
		_, _ = fmt.Fprint(w, "partial")
	}))
	defer ts.Close()

	tmp := t.TempDir()
	fname := filepath.Join(tmp, "remark-test.export")
	require.NoError(t, os.WriteFile(fname, []byte("earlier backup"), 0o600))
	cmd := BackupCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--path="+tmp, "--file={{.SITE}}-test.export", "--admin-passwd=secret")
	err := cmd.Execute(nil)
	require.Error(t, err, "a broken transfer is an error")

	data, err := os.ReadFile(fname) //nolint:gosec // test file
	require.NoError(t, err)
	assert.Equal(t, "earlier backup", string(data), "the earlier backup of the same name is left in place")
	entries, err := os.ReadDir(tmp)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file is left behind")
}

func TestBackup_ExecuteKeepsModeOfReplacedFile(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "new backup")
	}))
	defer ts.Close()

	tmp := t.TempDir()
	fname := filepath.Join(tmp, "remark-test.export")
	require.NoError(t, os.WriteFile(fname, []byte("earlier backup"), 0o600))
	require.NoError(t, os.Chmod(fname, 0o600))
	stale := fname + "." + strconv.Itoa(os.Getpid()) + ".tmp" // left by an earlier run killed before its cleanup
	require.NoError(t, os.WriteFile(stale, []byte("stale"), 0o600))

	cmd := BackupCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--path="+tmp, "--file={{.SITE}}-test.export", "--admin-passwd=secret")
	require.NoError(t, cmd.Execute(nil))

	data, err := os.ReadFile(fname) //nolint:gosec // test file
	require.NoError(t, err)
	assert.Equal(t, "new backup", string(data))
	info, err := os.Stat(fname)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "the replaced file keeps its permissions")
}

func TestBackup_ExecuteWritesThroughSymlink(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "new backup")
	}))
	defer ts.Close()

	for _, targetExists := range []bool{true, false} {
		t.Run(fmt.Sprintf("target exists %v", targetExists), func(t *testing.T) {
			tmp := t.TempDir()
			target := filepath.Join(t.TempDir(), "elsewhere.export") // as on another volume
			if targetExists {
				require.NoError(t, os.WriteFile(target, []byte("earlier backup"), 0o600))
			}
			link := filepath.Join(tmp, "remark-test.export")
			require.NoError(t, os.Symlink(target, link))

			cmd := BackupCommand{}
			parseCmd(t, &cmd, ts.URL, "--site=remark", "--path="+tmp, "--file={{.SITE}}-test.export", "--admin-passwd=secret")
			require.NoError(t, cmd.Execute(nil))

			data, err := os.ReadFile(target) //nolint:gosec // test file
			require.NoError(t, err)
			assert.Equal(t, "new backup", string(data), "the file the link points to gets the backup")
			info, err := os.Lstat(link)
			require.NoError(t, err)
			assert.Equal(t, os.ModeSymlink, info.Mode()&os.ModeSymlink, "the link stays a link")
		})
	}
}

func TestBackup_ExecuteBrokenTransferLeavesNarrowTemporaryFile(t *testing.T) {
	tmpMode := make(chan os.FileMode, 1)
	tmp := t.TempDir()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = fmt.Fprint(w, "partial")
		w.(http.Flusher).Flush()
		// the temporary file exists while the body is read; its mode is what a kill now would leave behind
		assert.Eventually(t, func() bool {
			matches, _ := filepath.Glob(filepath.Join(tmp, "remark-test.export.*.tmp"))
			if len(matches) != 1 {
				return false
			}
			info, err := os.Stat(matches[0])
			if err != nil {
				return false
			}
			tmpMode <- info.Mode().Perm()
			return true
		}, 5*time.Second, 10*time.Millisecond)
	}))
	defer ts.Close()

	fname := filepath.Join(tmp, "remark-test.export")
	require.NoError(t, os.WriteFile(fname, []byte("earlier backup"), 0o600))
	require.NoError(t, os.Chmod(fname, 0o600))
	cmd := BackupCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--path="+tmp, "--file={{.SITE}}-test.export", "--admin-passwd=secret")
	require.Error(t, cmd.Execute(nil))
	select { // the handler has returned by the time the transfer breaks off
	case mode := <-tmpMode:
		assert.Equal(t, os.FileMode(0o600), mode, "the partial copy is no wider than the file it replaces")
	default:
		t.Fatal("the temporary file was not seen while the backup was read")
	}
}
