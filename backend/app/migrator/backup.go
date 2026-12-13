package migrator

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	log "github.com/go-pkgz/lgr"
)

// AutoBackup struct handles daily backups params for siteID
type AutoBackup struct {
	Exporter       Exporter
	BackupLocation string
	SiteID         string
	KeepMax        int // backups of the site to keep; a negative value keeps all of them
	Duration       time.Duration
	Guard          SiteGuard // optional, keeps a backup from reading the site while an import replaces it
}

// guardWait is how long a backup waits for an import or remap of its site to end before it gives up
const guardWait = time.Hour

// SiteGuard keeps an export of a site from running while an import or a remap replaces the site's comments
type SiteGuard interface {
	// StartExport waits until no import or remap of the site runs and keeps one from starting until done is called.
	// It returns ctx's error if ctx ends first.
	StartExport(ctx context.Context, siteID string) (done func(), err error)
}

// Do writes a backup at start when the site has none for the current day, then one every Duration, and
// keeps up to KeepMax backups of the site. It returns once ctx is done; an export in progress stops at
// its next write
func (ab AutoBackup) Do(ctx context.Context) {
	log.Printf("[INFO] activate auto-backup for %s under %s, duration %s", ab.SiteID, ab.BackupLocation, ab.Duration)
	tick := time.NewTicker(ab.Duration)
	defer tick.Stop()

	// the ticker alone never fires on an instance restarted more often than every Duration; the check
	// for the file of the day keeps the second and later starts of a day from writing it again
	if now := time.Now(); ctx.Err() == nil && !ab.hasBackup(now) {
		ab.backup(ctx, now, true)
	}
	log.Printf("[DEBUG] next backup for %s at %s", ab.SiteID, time.Now().Add(ab.Duration))

	for {
		select {
		case <-tick.C:
			ab.backup(ctx, time.Now(), false)
			log.Printf("[DEBUG] next backup for %s at %s", ab.SiteID, time.Now().Add(ab.Duration))
		case <-ctx.Done():
			log.Printf("[WARN] terminated autobackup for %s", ab.SiteID)
			return
		}
	}
}

// backup writes the backup of the day of now and, if it succeeds, removes the backups over KeepMax
func (ab AutoBackup) backup(ctx context.Context, now time.Time, atStart bool) {
	if _, err := ab.makeBackup(ctx, now, atStart); err != nil {
		log.Printf("[WARN] auto-backup for %s failed, %s", ab.SiteID, err)
	}
}

// makeBackup writes the backup of the day of now, removes the backups over KeepMax and returns the backup's name.
// At start, an export with no comments is thrown away when keeping it would push an existing backup out: a server
// started on an empty store, as it is before a restore, must not replace its recovery points with empty archives
func (ab AutoBackup) makeBackup(ctx context.Context, now time.Time, atStart bool) (string, error) {
	if ab.Guard != nil {
		// an import clears the site before it writes the comments, and an export of that moment would replace
		// a good backup with an empty or partial one
		// the wait is bounded, as an upload that stalls holds the site as long as its connection lives; the
		// backup is tried again at its next time
		waitCtx, cancel := context.WithTimeout(ctx, guardWait)
		done, err := ab.Guard.StartExport(waitCtx, ab.SiteID)
		cancel()
		if err != nil {
			return "", fmt.Errorf("backup of %s not started, an import or remap of the site is in progress: %w", ab.SiteID, err)
		}
		defer done()
	}
	tmpFile, comments, err := ab.exportToTemp(ctx, now)
	if err != nil {
		return "", err
	}
	if atStart && comments == 0 && len(ab.backupFiles()) >= ab.KeepMax {
		log.Printf("[WARN] backup of %s at start has no comments and would replace an existing backup, skipped", ab.SiteID)
		if e := os.Remove(tmpFile); e != nil {
			log.Printf("[WARN] can't remove %s, %s", tmpFile, e)
		}
		return "", nil
	}
	backupFile := ab.backupFile(now)
	if err := ab.publish(tmpFile, backupFile); err != nil {
		return "", err
	}
	ab.removeOldBackupFiles()
	return backupFile, nil
}

// hasBackup reports whether the backup of the site for the day of now exists
func (ab AutoBackup) hasBackup(now time.Time) bool {
	_, err := os.Stat(ab.backupFile(now))
	return err == nil
}

// backupFile is the name of the backup of the site for the day of now in the local time zone
func (ab AutoBackup) backupFile(now time.Time) string {
	return fmt.Sprintf("%s/backup-%s-%s.gz", ab.BackupLocation, ab.SiteID, now.Format("20060102"))
}

// exportToTemp writes the export of the site to the temporary file of the backup of the day of now and
// returns its name with the number of comments exported. The export goes to a temporary file first, so a
// failed one leaves an earlier backup of the day in place
func (ab AutoBackup) exportToTemp(ctx context.Context, now time.Time) (tmpFile string, comments int, err error) {
	log.Printf("[DEBUG] make backup for %s", ab.SiteID)
	tmpFile = ab.backupFile(now) + ".tmp"
	if comments, err = ab.writeBackup(ctx, tmpFile); err != nil {
		if e := os.Remove(tmpFile); e != nil && !errors.Is(e, fs.ErrNotExist) {
			log.Printf("[WARN] can't remove %s, %s", tmpFile, e)
		}
		return "", 0, err
	}
	return tmpFile, comments, nil
}

// publish gives the finished temporary export its backup name
func (ab AutoBackup) publish(tmpFile, backupFile string) error {
	if err := os.Rename(tmpFile, backupFile); err != nil {
		return fmt.Errorf("can't rename %s to %s: %w", tmpFile, backupFile, err)
	}
	log.Printf("[DEBUG] created backup file %s", backupFile)
	return nil
}

// writeBackup writes the gzipped export of the site to fname, failing once ctx is done, and returns the
// number of comments exported
func (ab AutoBackup) writeBackup(ctx context.Context, fname string) (comments int, err error) {
	fh, err := os.Create(fname) //nolint:gosec // harmless
	if err != nil {
		return 0, fmt.Errorf("can't create backup file %s: %w", fname, err)
	}
	gz := gzip.NewWriter(fh)

	if comments, err = ab.Exporter.Export(ctxWriter{ctx: ctx, w: gz}, ab.SiteID); err != nil {
		_ = fh.Close()
		return 0, fmt.Errorf("export failed for %s: %w", ab.SiteID, err)
	}
	if err = gz.Close(); err != nil {
		_ = fh.Close()
		return 0, fmt.Errorf("can't close gz for %s: %w", fname, err)
	}
	if err = fh.Close(); err != nil {
		return 0, fmt.Errorf("can't close file handler for %s: %w", fname, err)
	}
	return comments, nil
}

// backupFiles returns the names of the backups of the site, oldest first
func (ab AutoBackup) backupFiles() []string {
	files, err := os.ReadDir(ab.BackupLocation)
	if err != nil {
		log.Printf("[WARN] can't read files in backup directory %s, %s", ab.BackupLocation, err)
		return nil
	}
	var backFiles []string // ReadDir sorts by name, and the date in the name sorts the same way
	for _, file := range files {
		if ab.isBackupFile(file.Name()) {
			backFiles = append(backFiles, file.Name())
		}
	}
	return backFiles
}

// removeOldBackupFiles keeps the newest KeepMax backups of the site and removes the rest. A negative KeepMax,
// which the server refuses at start, removes nothing
func (ab AutoBackup) removeOldBackupFiles() {
	if ab.KeepMax < 0 {
		return
	}
	backFiles := ab.backupFiles()
	for i := 0; i < len(backFiles)-ab.KeepMax; i++ {
		fpath := ab.BackupLocation + "/" + backFiles[i]
		if e := os.Remove(fpath); e != nil {
			log.Printf("[WARN] can't delete %s, %s", fpath, e)
			continue
		}
		log.Printf("[DEBUG] removed %s", fpath)
	}
}

// isBackupFile reports whether name is an auto-backup of this site, backup-<site>-<yyyymmdd>.gz.
// A prefix alone is not enough: backup-radio- is also the start of the backups of site radio-t
func (ab AutoBackup) isBackupFile(name string) bool {
	date, ok := strings.CutPrefix(name, "backup-"+ab.SiteID+"-")
	if !ok {
		return false
	}
	date, ok = strings.CutSuffix(date, ".gz")
	if !ok || len(date) != len("20060102") {
		return false
	}
	for _, c := range date {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// ctxWriter fails every write once ctx is done, which stops an export the Exporter can't cancel
type ctxWriter struct {
	ctx context.Context
	w   io.Writer
}

func (cw ctxWriter) Write(p []byte) (int, error) {
	if err := cw.ctx.Err(); err != nil {
		return 0, err
	}
	return cw.w.Write(p)
}
