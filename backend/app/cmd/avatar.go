package cmd

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	log "github.com/go-pkgz/lgr"
	bolt "go.etcd.io/bbolt"

	"github.com/go-pkgz/auth/v2/avatar"
)

// AvatarCommand set of flags and command for avatar migration
// it copies all avatars from the src store to the dst store, which must be a different store:
// copying a store onto itself would empty every avatar file.
type AvatarCommand struct {
	AvatarSrc AvatarGroup `group:"src" namespace:"src"`
	AvatarDst AvatarGroup `group:"dst" namespace:"dst"`

	migrate func(dst, src avatar.Store) (int, error) // avatar.Migrate unless a test sets it
	CommonOpts
}

// Execute runs  with AvatarCommand parameters, entry point for "avatar" command
func (ac *AvatarCommand) Execute(_ []string) error {
	log.Printf("[INFO] migrate avatars from %s to %s", ac.AvatarSrc.Type, ac.AvatarDst.Type)

	if sameAvatarStore(ac.AvatarSrc, ac.AvatarDst) {
		_, location := storeLocation(ac.AvatarDst)
		return fmt.Errorf("source and destination are the same avatar store (%s); migrate into a new location, "+
			"then point the server at it", location)
	}

	src, err := ac.makeAvatarStore(ac.AvatarSrc)
	if err != nil {
		return fmt.Errorf("can't make avatart store for %s: %w", ac.AvatarSrc.Type, err)
	}
	defer func() {
		if e := src.Close(); e != nil {
			log.Printf("[WARN] failed to close src store %s", ac.AvatarSrc.Type)
		}
	}()

	dstStore, err := ac.makeAvatarStore(ac.AvatarDst)
	if err != nil {
		return fmt.Errorf("can't make avatart store for %s: %w", ac.AvatarDst.Type, err)
	}
	dst := &countingAvatarStore{Store: dstStore}
	defer func() {
		if e := dst.Close(); e != nil {
			log.Printf("[WARN] failed to close dst store %s", ac.AvatarDst.Type)
		}
	}()

	if ac.migrate == nil {
		ac.migrate = avatar.Migrate
	}

	count, err := ac.migrate(dst, src)
	if err != nil {
		return err
	}

	// avatar.Migrate counts every avatar it tried, and skips the ones it fails to read or write
	if dst.saved < count {
		return fmt.Errorf("migrated %d of %d avatars, the rest failed, see the warnings above", dst.saved, count)
	}
	log.Printf("[INFO] completed, migrated avatars = %d", dst.saved)
	return nil
}

// countingAvatarStore counts the avatars written successfully to the wrapped store
type countingAvatarStore struct {
	avatar.Store
	saved int
}

// Put writes the avatar to the wrapped store and counts it on success
func (c *countingAvatarStore) Put(userID string, reader io.Reader) (string, error) {
	avatarID, err := c.Store.Put(userID, reader)
	if err == nil {
		c.saved++
	}
	return avatarID, err
}

// sameAvatarStore reports whether two avatar groups point at the same storage
func sameAvatarStore(a, b AvatarGroup) bool {
	kindA, locA := storeLocation(a)
	kindB, locB := storeLocation(b)
	if kindA != kindB {
		return false
	}
	if kindA == "uri" {
		return locA == locB
	}
	// the fs store cleans its path lexically before it opens anything, the bolt store opens its path as given
	if kindA == "fs" {
		locA, locB = path.Clean(locA), path.Clean(locB)
	}
	// when both exist, the file system decides: paths spelled differently can name the same file through
	// a symlink, a hard link, a case-insensitive file system, or a relative path the kernel resolves against
	// the physical working directory, which filepath.Abs doesn't use after a cd through a symlink
	infoA, errA := os.Stat(locA)
	infoB, errB := os.Stat(locB)
	switch {
	case errA == nil && errB == nil:
		return os.SameFile(infoA, infoB)
	case errA == nil && errors.Is(errB, fs.ErrNotExist), errB == nil && errors.Is(errA, fs.ErrNotExist):
		return false // one exists and the other doesn't, as with a new destination
	}
	return absPath(locA) == absPath(locB)
}

// storeLocation returns the kind of storage an avatar group uses, "fs" for a directory, "bolt" for a file or "uri"
// for a remote store, and its path or address as configured
func storeLocation(gr AvatarGroup) (kind, location string) {
	switch gr.Type {
	case "fs":
		return "fs", gr.FS.Path
	case "bolt":
		return "bolt", gr.Bolt.File
	case "uri":
		// the same prefixes avatar.NewStore recognizes
		switch {
		case strings.HasPrefix(gr.URI, "file://"):
			return "fs", strings.TrimPrefix(gr.URI, "file://")
		case strings.HasPrefix(gr.URI, "bolt://"):
			return "bolt", strings.TrimPrefix(gr.URI, "bolt://")
		case !strings.Contains(gr.URI, "://"):
			return "fs", gr.URI
		}
		return "uri", gr.URI
	}
	return "uri", gr.Type
}

// absPath returns the cleaned absolute path, which can be compared for paths that don't exist yet
func absPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return filepath.Clean(p)
}

func (ac *AvatarCommand) makeAvatarStore(gr AvatarGroup) (avatar.Store, error) {
	log.Printf("[DEBUG] make avatar store, type=%s", gr.Type)
	return newAvatarStore(gr)
}

// newAvatarStore makes the avatar store of the configured type, shared by the server and the avatar command
func newAvatarStore(gr AvatarGroup) (avatar.Store, error) {
	switch gr.Type {
	case "fs":
		if err := makeDirs(gr.FS.Path); err != nil {
			return nil, fmt.Errorf("failed to create avatar store: %w", err)
		}
		return avatar.NewLocalFS(gr.FS.Path), nil
	case "bolt":
		if err := makeDirs(path.Dir(gr.Bolt.File)); err != nil {
			return nil, fmt.Errorf("failed to create avatar store: %w", err)
		}
		return avatar.NewBoltDB(gr.Bolt.File, bolt.Options{})
	case "uri":
		return avatar.NewStore(gr.URI)
	}
	return nil, fmt.Errorf("unsupported avatar store type %s", gr.Type)
}
