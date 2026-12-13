//go:build !windows

package cmd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// a pipe as the backup file, as a process substitution gives, gets the backup written into it
func TestBackup_ExecuteWritesIntoPipe(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "new backup")
	}))
	defer ts.Close()

	tmp := t.TempDir()
	fifo := filepath.Join(tmp, "remark-test.export")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	// a reader opened without blocking, so the backup can open the pipe for writing, and the test reads what it
	// wrote, or finds nothing, without waiting on a pipe the backup may have replaced
	reader, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reader.Close() })

	cmd := BackupCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--path="+tmp, "--file={{.SITE}}-test.export", "--admin-passwd=secret")
	require.NoError(t, cmd.Execute(nil))

	info, err := os.Lstat(fifo)
	require.NoError(t, err)
	require.Equal(t, os.ModeNamedPipe, info.Mode()&os.ModeNamedPipe, "the pipe stays a pipe")
	buf := make([]byte, 64)
	n, _ := reader.Read(buf)
	assert.Equal(t, "new backup", string(buf[:n]), "the reader of the pipe gets the backup")
}
