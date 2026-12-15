package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	log "github.com/go-pkgz/lgr"
)

// BackupCommand set of flags and command for export
// ExportPath used as a separate element to leverage BACKUP_PATH. If ExportFile has a path (i.e. with /) BACKUP_PATH ignored.
type BackupCommand struct {
	ExportPath string `short:"p" long:"path" env:"BACKUP_PATH" default:"./var/backup" description:"export path"`
	ExportFile string `short:"f" long:"file" default:"userbackup-{{.SITE}}-{{.TS}}.gz" description:"file name"`

	SupportCmdOpts
	CommonOpts
}

// Execute runs export with ExportCommand parameters, entry point for "export" command
func (ec *BackupCommand) Execute(_ []string) error {
	log.Printf("[INFO] export to %s, site %s", ec.ExportPath, ec.Site)
	resetEnv("SECRET", "ADMIN_PASSWD")

	fp := fileParser{site: ec.Site, path: ec.ExportPath, file: ec.ExportFile}
	fname, err := fp.parse(time.Now())
	if err != nil {
		return err
	}

	log.Printf("[DEBUG] export file %s", fname)

	ctx, cancel := context.WithTimeout(context.Background(), ec.Timeout)
	defer cancel()
	query := url.Values{"mode": {"file"}, "site": {ec.Site}}
	endpoint := ec.RemarkURL + "/api/v1/admin/export"
	return ec.adminRequest(ctx, http.MethodGet, endpoint, query, http.NoBody, func(resp *http.Response) error {
		return saveBackup(fname, resp.Body)
	})
}

// saveBackup writes the backup read from r to fname. It writes a temporary file beside fname first and renames it
// once complete, so a transfer that breaks off leaves an earlier backup of the same name in place
func saveBackup(fname string, r io.Reader) (err error) {
	if info, statErr := os.Lstat(fname); statErr == nil && !info.Mode().IsRegular() {
		// a symlink, a pipe, as with a process substitution, or a device is written to in place: renaming over it
		// would replace it
		return writeBackupInPlace(fname, r)
	}
	// the mode os.Create gives, which the umask narrows, as os.CreateTemp would make the file 0600, or the
	// permissions of the file replaced, which may be narrower; set before anything is written
	perm := os.FileMode(0o666)
	existing, statErr := os.Stat(fname)
	if statErr == nil {
		perm = existing.Mode().Perm()
	}
	// a name no earlier run left behind, as one killed before its cleanup keeps its temporary file
	tmpName := fname + "." + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36) + ".tmp"
	fh, err := os.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, perm) //nolint:gosec // operator's path
	if err != nil {
		return fmt.Errorf("can't create backup file %s: %w", fname, err)
	}
	defer func() {
		if err != nil {
			_ = fh.Close()
			if e := os.Remove(fh.Name()); e != nil && !errors.Is(e, fs.ErrNotExist) {
				log.Printf("[WARN] failed to remove %s, %s", fh.Name(), e)
			}
		}
	}()
	if statErr == nil {
		if err = fh.Chmod(perm); err != nil { // the umask narrows the mode given at creation
			return fmt.Errorf("can't create backup file %s: %w", fname, err)
		}
	}

	if _, err = io.Copy(fh, r); err != nil {
		return fmt.Errorf("failed to write backup file %s: %w", fname, err)
	}
	if err = fh.Close(); err != nil {
		return fmt.Errorf("failed to write backup file %s: %w", fname, err)
	}
	if err = os.Rename(fh.Name(), fname); err != nil {
		return fmt.Errorf("failed to write backup file %s: %w", fname, err)
	}
	log.Printf("[INFO] export completed, file %s", fname)
	return nil
}

// writeBackupInPlace writes the backup read from r into fname as it is, following a symlink to its target and
// creating that when it doesn't exist
func writeBackupInPlace(fname string, r io.Reader) error {
	fh, err := os.Create(fname) //nolint:gosec // operator's path
	if err != nil {
		return fmt.Errorf("can't create backup file %s: %w", fname, err)
	}
	if _, err = io.Copy(fh, r); err != nil {
		_ = fh.Close()
		return fmt.Errorf("failed to write backup file %s: %w", fname, err)
	}
	if err = fh.Close(); err != nil {
		return fmt.Errorf("failed to write backup file %s: %w", fname, err)
	}
	log.Printf("[INFO] export completed, file %s", fname)
	return nil
}
