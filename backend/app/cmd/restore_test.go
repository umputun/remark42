package cmd

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRestore_Execute(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, r.URL.Path, "/api/v1/admin/import")
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "native", r.URL.Query().Get("provider"))
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, "blah\nblah2\n12345678\n", string(body))

		fmt.Fprintln(w, "some response")
		fmt.Fprintln(w, string(body))
	}))
	defer ts.Close()

	cmd := RestoreCommand{}
	parseCmd(t, &cmd, ts.URL, "--site=remark", "--path=testdata", "--file=import.txt", "--admin-passwd=secret")
	err := cmd.Execute(nil)
	assert.NoError(t, err)
}

// without a file name restore takes the newest backup of the day under the name the backup command gives it, or the one
// named by the date alone if there is one
func TestRestore_ExecuteWithoutFile(t *testing.T) {
	today := time.Now().Format("20060102")
	tbl := []struct {
		name  string
		files []string
		want  string
	}{
		{name: "newest of the day", want: "userbackup-remark-" + today + "T101500.gz", files: []string{
			"userbackup-remark-" + today + "T090000.gz", "userbackup-remark-" + today + "T101500.gz",
			"userbackup-remark-20200101T235959.gz", "userbackup-remark2-" + today + "T230000.gz",
			"userbackup-remark-" + today + "T230000.gz.1-abc.tmp"}},
		{name: "a name given by hand is not a time", want: "userbackup-remark-" + today + "T154500.gz", files: []string{
			"userbackup-remark-" + today + "Tmorning.gz", "userbackup-remark-" + today + "T154500.gz",
			"userbackup-remark-" + today + "T235959-old.gz"}},
		{name: "only a name given by hand", files: []string{"userbackup-remark-" + today + "Tmorning.gz"}},
		{name: "named by the date", want: "userbackup-remark-" + today + ".gz", files: []string{
			"userbackup-remark-" + today + ".gz", "userbackup-remark-" + today + "T101500.gz"}},
		{name: "none of the day", files: []string{"userbackup-remark-20200101T235959.gz"}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			var restored []string
			ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				restored = append(restored, string(body))
			}))
			defer ts.Close()
			dir := t.TempDir()
			for _, name := range tt.files { // each backup holds its own name
				fh, err := os.Create(filepath.Join(dir, name)) //nolint:gosec // a file of the test
				require.NoError(t, err)
				gz := gzip.NewWriter(fh)
				_, err = gz.Write([]byte(name))
				require.NoError(t, err)
				require.NoError(t, gz.Close())
				require.NoError(t, fh.Close())
			}

			cmd := RestoreCommand{}
			parseCmd(t, &cmd, ts.URL, "--site=remark", "--path="+dir, "--admin-passwd=secret")
			err := cmd.Execute(nil)
			if tt.want == "" {
				require.ErrorContains(t, err, "no backup made today")
				assert.Empty(t, restored)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []string{tt.want}, restored)
		})
	}
}
