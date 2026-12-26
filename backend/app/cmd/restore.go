package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	log "github.com/go-pkgz/lgr"
)

// RestoreCommand set of flags and command for restore from backup
type RestoreCommand struct {
	ImportPath string `short:"p" long:"path" env:"BACKUP_PATH" default:"./var/backup" description:"export path"`
	ImportFile string `short:"f" long:"file" default:"userbackup-{{.SITE}}-{{.YYYYMMDD}}.gz" description:"file name" required:"true"`

	SupportCmdOpts
	CommonOpts
}

// defaultImportFile is the default of ImportFile, the name of a day's backup without its time
const defaultImportFile = "userbackup-{{.SITE}}-{{.YYYYMMDD}}.gz"

// Execute runs import with RestoreCommand parameters, entry point for "restore" command
// uses ImportCommand with constructed full file name
func (rc *RestoreCommand) Execute(args []string) error {
	log.Printf("[INFO] restore %s, site %s", rc.ImportFile, rc.Site)
	resetEnv("SECRET", "ADMIN_PASSWD")

	fp := fileParser{site: rc.Site, path: rc.ImportPath, file: rc.ImportFile}
	fname, err := fp.parse(time.Now())
	if err != nil {
		return err
	}
	if rc.ImportFile == defaultImportFile {
		if fname, err = newestBackup(fname); err != nil {
			return err
		}
		log.Printf("[INFO] restore from %s", fname)
	}
	importer := ImportCommand{
		InputFile:      fname,
		Provider:       "native",
		SupportCmdOpts: rc.SupportCmdOpts,
		CommonOpts:     rc.CommonOpts,
	}
	return importer.Execute(args)
}

// newestBackup returns the day's backup to restore when no file is given: fname if it exists, as "backup -f" can write
// such a name, or else the newest of the files "backup" writes that day, which have the time after the date. Other names
// "backup -f" can write don't tell when they were made
func newestBackup(fname string) (string, error) {
	if _, err := os.Stat(fname); err == nil {
		return fname, nil
	}
	dir, prefix := filepath.Dir(fname), strings.TrimSuffix(filepath.Base(fname), ".gz")+"T"
	files, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("can't look for a backup in %s: %w", dir, err)
	}
	for i := len(files) - 1; i >= 0; i-- { // sorted by name, so by time
		name := files[i].Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".gz") {
			continue
		}
		if _, err := time.Parse("150405", strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".gz")); err == nil {
			return filepath.Join(dir, name), nil
		}
	}
	return "", fmt.Errorf("no backup made today in %s, name the file with -f", dir)
}
