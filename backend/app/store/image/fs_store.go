package image

import (
	"context"
	"errors"
	"fmt"
	"hash/crc64"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	log "github.com/go-pkgz/lgr"
)

// FileSystem provides image Store for local files. Saves and loads files from Location, restricts max size.
type FileSystem struct {
	Location   string
	Staging    string
	Partitions int

	moveLock sync.Mutex // needed only for deleting images or moving them from staging to permanent storage
	crc      struct {
		*crc64.Table
		sync.Once
		mask    string
		divider uint64
	}
}

// Save saves image with given id to local FS, staging directory.
// Files partitioned across multiple subdirectories, and the final path includes part, i.e. /location/user1/03/123-4567
func (f *FileSystem) Save(id string, img []byte) error {
	if err := f.checkID(id); err != nil {
		return err
	}
	dst := f.location(f.Staging, id)

	if err := os.MkdirAll(path.Dir(dst), 0o700); err != nil { //nolint:gosec // id is server-generated hash via image.Service (Save / SaveWithID); dst computed via f.location
		return fmt.Errorf("can't make image directory: %w", err)
	}

	// the image is written to a temporary file and renamed into place, so a Load running at the same time reads
	// the whole image or none of it. A temporary file left by a crash is removed by Cleanup after the ttl.
	tmp, err := os.CreateTemp(path.Dir(dst), ".save-*")
	if err != nil {
		return fmt.Errorf("can't create image file with id %s: %w", id, err)
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone after a successful rename
	_, err = tmp.Write(img)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), dst) //nolint:gosec // same as MkdirAll above
	}
	if err != nil {
		return fmt.Errorf("can't write image file with id %s: %w", id, err)
	}

	log.Printf("[DEBUG] file %s saved for image %s, size=%d", dst, id, len(img))
	return nil
}

// Commit file stored in staging location by moving it to permanent location. An image already committed and
// no longer in staging is left as it is, as a comment's images are submitted again after a restart.
func (f *FileSystem) Commit(id string) error {
	if err := f.checkID(id); err != nil {
		return err
	}
	f.moveLock.Lock()
	defer f.moveLock.Unlock()
	log.Printf("[DEBUG] Commit image %s", id)
	stagingImage, permImage := f.location(f.Staging, id), f.location(f.Location, id)

	if err := os.MkdirAll(path.Dir(permImage), 0o700); err != nil {
		return fmt.Errorf("can't make image directory: %w", err)
	}

	if err := os.Rename(stagingImage, permImage); err != nil {
		if _, stagingErr := os.Stat(stagingImage); errors.Is(stagingErr, fs.ErrNotExist) {
			if _, permErr := os.Stat(permImage); permErr == nil {
				return nil
			}
		}
		return fmt.Errorf("failed to commit image %s: %w", id, err)
	}
	return nil
}

// ResetCleanupTimer resets cleanup timer for the image. An image already committed has no timer, so it is
// left as it is: a graceful stop commits the images of comments that can still be edited after the restart.
func (f *FileSystem) ResetCleanupTimer(id string) error {
	if err := f.checkID(id); err != nil {
		return err
	}
	file := f.location(f.Staging, id)
	_, err := os.Stat(file)
	if err != nil {
		if _, permErr := os.Stat(f.location(f.Location, id)); errors.Is(err, fs.ErrNotExist) && permErr == nil {
			return nil
		}
		return fmt.Errorf("can't get image stats for %s: %w", id, err)
	}
	// we don't need to update access time (second arg),
	// but reading it is platform-dependent and looks different on darwin and linux,
	// so it's easier to update it as well
	if err = os.Chtimes(file, time.Now(), time.Now()); err != nil {
		return fmt.Errorf("problem updating %s modification time: %w", file, err)
	}
	return nil
}

// Load image from FS. Uses id to get partition subdirectory.
func (f *FileSystem) Load(id string) ([]byte, error) {
	if err := f.checkID(id); err != nil {
		return nil, err
	}
	// the permanent location is read first, then staging. Commit moves the file from staging to the permanent
	// location and can do it between the two reads, so the permanent location is read once more.
	permanent, staging := f.location(f.Location, id), f.location(f.Staging, id)
	data, err := os.ReadFile(permanent) //nolint:gosec // we open file from known location
	if err == nil {
		return data, nil
	}
	data, stagingErr := os.ReadFile(staging) //nolint:gosec // we open file from known location
	if stagingErr == nil {
		return data, nil
	}
	if data, err = os.ReadFile(permanent); err == nil { //nolint:gosec // we open file from known location
		return data, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("can't load image %s: %w", id, err) // the permanent file is there and can't be read
	}
	return nil, fmt.Errorf("can't load image %s: %w", id, stagingErr)
}

// Delete image from storage
func (f *FileSystem) Delete(id string) error {
	if err := f.checkID(id); err != nil {
		return err
	}
	f.moveLock.Lock()
	defer f.moveLock.Unlock()
	// delete from staging, or from permanent location if it is not on staging
	file := f.location(f.Staging, id)
	err := os.Remove(file)
	if errors.Is(err, fs.ErrNotExist) {
		file = f.location(f.Location, id)
		err = os.Remove(file)
	}
	_ = os.Remove(path.Dir(file)) // try to remove directory
	return err
}

// Cleanup runs scan of staging and removes old files based on ttl
func (f *FileSystem) Cleanup(_ context.Context, ttl time.Duration) error {
	if _, err := os.Stat(f.Staging); os.IsNotExist(err) {
		return nil
	}
	f.moveLock.Lock()
	defer f.moveLock.Unlock()

	// we can ignore context as on local FS remove is relatively fast operation
	err := filepath.Walk(f.Staging, func(fpath string, info os.FileInfo, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // renamed or removed after the directory was read, as Save does with its temporary file
		}
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		age := time.Since(info.ModTime())
		if age > (ttl + 100*time.Millisecond) { // delay cleanup triggering to allow commit
			log.Printf("[INFO] remove staging image %s, age %v", fpath, age)
			rmErr := os.Remove(fpath)      //nolint:gosec // staging dir is server-only, no untrusted symlinks land here
			_ = os.Remove(path.Dir(fpath)) //nolint:gosec // same staging dir
			return rmErr
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("failed to cleanup images: %w", err)
	}
	return nil
}

// Info returns meta information about storage
func (f *FileSystem) Info() (StoreInfo, error) {
	if _, err := os.Stat(f.Staging); os.IsNotExist(err) {
		return StoreInfo{}, nil
	}

	var ts time.Time
	err := filepath.Walk(f.Staging, func(_ string, info os.FileInfo, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // renamed or removed after the directory was read
		}
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}

		created := info.ModTime()
		if ts.IsZero() || created.Before(ts) {
			ts = created
		}
		return nil
	})
	if err != nil {
		return StoreInfo{}, fmt.Errorf("problem retrieving first timestamp from staging images on fs: %w", err)
	}
	return StoreInfo{FirstStagingImageTS: ts}, nil
}

// checkID rejects an id that location could resolve outside base: it must be one or two
// segments, each passing SafeIDSegment.
func (f *FileSystem) checkID(id string) error {
	elems := strings.Split(id, "/")
	if len(elems) > 2 || !SafeIDSegment(elems[0]) || !SafeIDSegment(elems[len(elems)-1]) {
		return fmt.Errorf("invalid image id %q", id)
	}
	return nil
}

// location gets full path for id by adding partition to the final path in order to keep files in different subdirectories
// and avoid too many files in a single place.
// the end result is a full path like this - /tmp/images/user1/92/xxx-yyy.png.
// Number of partitions defined by FileSystem.Partitions
func (f *FileSystem) location(base, id string) string {
	partition := func(id string) string {
		f.crc.Do(func() {
			f.crc.Table = crc64.MakeTable(crc64.ECMA)
			p := int(math.Round(math.Log10(float64(f.Partitions))))
			f.crc.mask = "%0" + strconv.Itoa(p) + "d"
			f.crc.divider = uint64(math.Pow(10, float64(p)))
		})
		checksum64 := crc64.Checksum([]byte(id), f.crc.Table)
		partition := checksum64 % f.crc.divider
		return fmt.Sprintf(f.crc.mask, partition)
	}

	user, file := "unknown", id // default if no user in id
	if elems := strings.Split(id, "/"); len(elems) == 2 {
		user, file = elems[0], elems[1] // user in id
	}

	if f.Partitions == 0 {
		return path.Join(base, user, file) // avoid partition directory if 0 Partitions
	}

	return path.Join(base, user, partition(id), file)
}
