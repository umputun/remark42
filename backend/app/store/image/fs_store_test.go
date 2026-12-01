package image

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"math/rand"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gopher png for test, from https://golang.org/src/image/png/example_test.go
const gopher = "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"

func gopherPNG() io.Reader { return base64.NewDecoder(base64.StdEncoding, strings.NewReader(gopher)) }
func gopherPNGBytes() []byte {
	img, _ := io.ReadAll(gopherPNG())
	return img
}

func TestFsStore_Save(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	id := "test_img"
	err := svc.Save(id, gopherPNGBytes())
	assert.NoError(t, err)

	img := svc.location(svc.Staging, id)
	data, err := os.ReadFile(img)
	assert.NoError(t, err)
	assert.Equal(t, 1462, len(data))
}

func TestFsStore_SaveNoResizeJpeg(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	fh, err := os.Open("testdata/circles.jpg")
	defer func() { assert.NoError(t, fh.Close()) }()
	assert.NoError(t, err)
	img, err := io.ReadAll(fh)
	assert.NoError(t, err)
	id := "test_img"
	err = svc.Save(id, img)
	assert.NoError(t, err)

	imgPath := svc.location(svc.Staging, id)
	t.Log(imgPath)
	data, err := os.ReadFile(imgPath)
	assert.NoError(t, err)
	assert.Equal(t, 16756, len(data))
}

func TestFsStore_ResetCleanupTimerCommitted(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	id := "user1/test_img"
	require.NoError(t, svc.Save(id, gopherPNGBytes()))
	require.NoError(t, svc.Commit(id))
	assert.NoError(t, svc.ResetCleanupTimer(id), "cleanup timer of a committed image")
	assert.Error(t, svc.ResetCleanupTimer("user1/missing_img"), "image in neither location")
}

func TestFsStore_SaveAndCommit(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	id := "test_img"
	err := svc.Save(id, gopherPNGBytes())
	require.NoError(t, err)
	err = svc.Commit(id)
	require.NoError(t, err)

	imgStaging := svc.location(svc.Staging, id)
	_, err = os.Stat(imgStaging)
	assert.Error(t, err, "no file on staging anymore")

	img := svc.location(svc.Location, id)
	t.Log(img)
	data, err := os.ReadFile(img)
	assert.NoError(t, err)
	assert.Equal(t, 1462, len(data))
}

func TestFsStore_LoadAfterSave(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	id := "test_img"
	err := svc.Save(id, gopherPNGBytes())
	assert.NoError(t, err)

	data, err := svc.Load(id)
	assert.NoError(t, err)
	assert.Equal(t, 1462, len(data))
	assert.Equal(t, gopherPNGBytes(), data)
	_, err = svc.Load("abcd")
	assert.Error(t, err)
}

func TestFsStore_CommitCommitted(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	id := "user1/test_img"
	require.NoError(t, svc.Save(id, gopherPNGBytes()))
	require.NoError(t, svc.Commit(id))
	assert.NoError(t, svc.Commit(id), "committed image committed again")
	assert.Error(t, svc.Commit("user1/missing_img"), "image in neither location")
}

func TestFsStore_LoadAfterCommit(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	id := "test_img"
	err := svc.Save(id, gopherPNGBytes())
	assert.NoError(t, err)
	err = svc.Commit(id)
	require.NoError(t, err)

	data, err := svc.Load(id)
	assert.NoError(t, err)
	assert.Equal(t, 1462, len(data))
	_, err = svc.Load("abcd")
	assert.Error(t, err)
}

// an image being committed is in staging or in the permanent location at every moment, so a load running
// at the same time finds it
func TestFsStore_LoadDuringCommit(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	for i := range 200 {
		id := "user1/img" + strconv.Itoa(i)
		require.NoError(t, svc.Save(id, gopherPNGBytes()))
		committed := make(chan error, 1)
		go func() { committed <- svc.Commit(id) }()
		for done := false; !done; {
			select {
			case err := <-committed:
				require.NoError(t, err)
				done = true
			default:
			}
			data, err := svc.Load(id)
			require.NoError(t, err, "load of %s while it is committed", id)
			require.Equal(t, gopherPNGBytes(), data)
		}
	}
}

// a load running alongside a save of the same image gets the whole image or none of it, and the save leaves
// nothing but the image in staging
func TestFsStore_LoadDuringSave(t *testing.T) {
	tmp := t.TempDir()
	svc := FileSystem{Location: filepath.Join(tmp, "loc"), Staging: filepath.Join(tmp, "staging"), Partitions: 10}
	img := bytes.Repeat([]byte("x"), 4<<20)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 50 {
			assert.NoError(t, svc.Save("user1/pic", img))
		}
	}()
	short := 0
	for loop := true; loop; {
		select {
		case <-done:
			loop = false
		default:
		}
		if data, err := svc.Load("user1/pic"); err == nil && len(data) != len(img) {
			short++
		}
	}
	assert.Zero(t, short, "loads that returned part of the image")

	files, err := os.ReadDir(path.Dir(svc.location(svc.Staging, "user1/pic")))
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "pic", files[0].Name())
}

// a staging walk running alongside saves skips a temporary file renamed away after the directory was read
func TestFsStore_CleanupAndInfoDuringSave(t *testing.T) {
	tmp := t.TempDir()
	svc := FileSystem{Location: filepath.Join(tmp, "loc"), Staging: filepath.Join(tmp, "staging"), Partitions: 10}
	require.NoError(t, svc.Save("user1/pic", []byte("x")))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 2000 {
			assert.NoError(t, svc.Save("user1/pic", []byte("x")))
		}
	}()
	for loop := true; loop; {
		select {
		case <-done:
			loop = false
		default:
		}
		require.NoError(t, svc.Cleanup(context.Background(), time.Hour))
		_, err := svc.Info()
		require.NoError(t, err)
	}
}

// a committed image loads when the staging location can't be read
func TestFsStore_LoadCommittedWithBrokenStaging(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	require.NoError(t, svc.Save("user1/test_img", gopherPNGBytes()))
	require.NoError(t, svc.Commit("user1/test_img"))
	// a file where the staging directory belongs
	require.NoError(t, os.RemoveAll(svc.Staging))
	require.NoError(t, os.WriteFile(svc.Staging, []byte("x"), 0o600))

	data, err := svc.Load("user1/test_img")
	require.NoError(t, err)
	assert.Equal(t, gopherPNGBytes(), data)
}

// a staged image that can't be read is reported with its own error, not as a file missing from the permanent location
func TestFsStore_LoadReportsStagingError(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	// a directory where the staged file belongs
	require.NoError(t, os.MkdirAll(svc.location(svc.Staging, "user1/test_img"), 0o700))

	_, err := svc.Load("user1/test_img")
	require.Error(t, err)
	assert.NotErrorIs(t, err, os.ErrNotExist)
}

// pictures saved under the 20-character ids of earlier versions load, commit and delete like new ones
func TestFsStore_OldAndNewIDs(t *testing.T) {
	for _, id := range []string{"user1/dc0ctt0j3vck07oc07s0", "user1/" + guid()} {
		t.Run(id, func(t *testing.T) {
			svc, teardown := prepareImageTest(t)
			defer teardown()

			require.NoError(t, svc.Save(id, gopherPNGBytes()))
			data, err := svc.Load(id)
			require.NoError(t, err, "staged")
			assert.Equal(t, gopherPNGBytes(), data)

			require.NoError(t, svc.Commit(id))
			data, err = svc.Load(id)
			require.NoError(t, err, "committed")
			assert.Equal(t, gopherPNGBytes(), data)

			require.NoError(t, svc.Delete(id))
			_, err = svc.Load(id)
			assert.Error(t, err, "deleted")
		})
	}
}

func TestFsStore_LoadAfterDelete(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	id := "test_img"
	err := svc.Save(id, gopherPNGBytes())
	assert.NoError(t, err)
	err = svc.Commit(id)
	require.NoError(t, err)
	err = svc.Delete(id)
	require.NoError(t, err)

	_, err = svc.Load(id)
	assert.Error(t, err)

	// create file on staging
	err = svc.Save(id, gopherPNGBytes())
	assert.NoError(t, err)
	err = svc.Delete(id)
	require.NoError(t, err)

	_, err = svc.Load(id)
	assert.Error(t, err)
}

func TestFsStore_LoadClosesFile(t *testing.T) {
	if _, err := os.Stat("/dev/fd"); err != nil {
		t.Skip("no /dev/fd to count open files")
	}
	svc, teardown := prepareImageTest(t)
	defer teardown()
	require.NoError(t, svc.Save("user1/test_img", gopherPNGBytes()))

	// gc stays off so the os.File finalizer can't close a handle Load leaked
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	openFiles := func() int {
		entries, err := os.ReadDir("/dev/fd")
		require.NoError(t, err)
		return len(entries)
	}
	before := openFiles()
	for range 50 {
		_, err := svc.Load("user1/test_img")
		require.NoError(t, err)
	}
	assert.Less(t, openFiles()-before, 5)
}

func TestFsStore_RejectsUnsafeID(t *testing.T) {
	ids := []string{"../remark.db", "../..", "user/..", "./remark.db", "/remark.db", "user/", "", "a/b/c",
		"../a/remark.db", `..\remark.db`, "user/pic\x00.png"}
	for _, partitions := range []int{0, 100} {
		t.Run(strconv.Itoa(partitions), func(t *testing.T) {
			root := t.TempDir()
			svc := &FileSystem{Location: filepath.Join(root, "pictures"), Staging: filepath.Join(root, "pictures.staging"),
				Partitions: partitions}
			db := filepath.Join(root, "remark.db")
			require.NoError(t, os.WriteFile(db, []byte("db"), 0o600))

			for _, id := range ids {
				assert.Error(t, svc.Save(id, gopherPNGBytes()), "save %q", id)
				_, err := svc.Load(id)
				assert.Error(t, err, "load %q", id)
				assert.Error(t, svc.ResetCleanupTimer(id), "reset cleanup timer %q", id)
				assert.Error(t, svc.Commit(id), "commit %q", id)
				assert.Error(t, svc.Delete(id), "delete %q", id)
			}

			data, err := os.ReadFile(db)
			require.NoError(t, err)
			assert.Equal(t, "db", string(data))
			entries, err := os.ReadDir(root)
			require.NoError(t, err)
			require.Len(t, entries, 1, "nothing created next to the image directories")
			assert.Equal(t, "remark.db", entries[0].Name())
		})
	}
}

func TestFsStore_location(t *testing.T) {
	tbl := []struct {
		partitions int
		id, res    string
	}{
		{10, "u1/abcdefg.png", "/tmp/u1/4/abcdefg.png"},
		{10, "u2/abcdefe", "/tmp/u2/0/abcdefe"},
		{10, "u3/12345", "/tmp/u3/4/12345"},
		{100, "12345", "/tmp/unknown/69/12345"},
		{100, "xyzz", "/tmp/unknown/58/xyzz"},
		{100, "u4/6851dcde6024e03258a66705f29e14b506048c74.png", "/tmp/u4/07/6851dcde6024e03258a66705f29e14b506048c74.png"},
		{5, "user/6851dcde6024e03258a66705f29e14b506048c74.png", "/tmp/user/1/6851dcde6024e03258a66705f29e14b506048c74.png"},
		{5, "aa-xxxyz.png", "/tmp/unknown/3/aa-xxxyz.png"},
		{3, "u1/abcdefg.png", "/tmp/u1/0/abcdefg.png"},
		{0, "12345", "/tmp/unknown/12345"},
		{0, "user/12345", "/tmp/user/12345"},
	}
	for n, tt := range tbl {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			svc := FileSystem{Location: "/tmp", Partitions: tt.partitions}
			assert.Equal(t, tt.res, svc.location("/tmp", tt.id))
		})
	}

	// generate random names and make sure partition never runs out of allowed
	letterRunes := []rune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
	randomID := func(n int) string {
		b := make([]rune, n)
		for i := range b {
			b[i] = letterRunes[rand.Intn(len(letterRunes))]
		}
		return "user1" + "/" + string(b)
	}

	svc := FileSystem{Location: "/tmp", Partitions: 10}
	for range 1000 {
		v := randomID(rand.Intn(64))
		location := svc.location("/tmp", v)
		elems := strings.Split(location, "/")
		p, err := strconv.Atoi(elems[3])
		require.NoError(t, err, location)
		assert.True(t, p >= 0 && p < 10)
	}
}

func TestFsStore_Cleanup(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	save := func(file, user string) (filePath string) {
		id := path.Join(user, file)
		err := svc.Save(id, gopherPNGBytes())
		require.NoError(t, err)
		img := svc.location(svc.Staging, id)
		data, err := os.ReadFile(img)
		require.NoError(t, err)
		assert.Equal(t, 1462, len(data))
		return img
	}

	// age is read from the file's modification time, so every file gets its mtime stamped right
	// before each call: far past the ttl for the ones meant to go, at now for the ones meant to
	// survive, leaving no window for a stalled runner to age a survivor into the wrong bucket
	const ttl = 300 * time.Millisecond
	age := func(file string, d time.Duration) {
		mtime := time.Now().Add(-d)
		require.NoError(t, os.Chtimes(file, mtime, mtime))
	}

	// save 3 images to staging
	img1 := save("blah_ff1.png", "user1")
	img2 := save("blah_ff2.png", "user1")
	img3 := save("blah_ff3.png", "user2")

	age(img1, time.Hour) // past the ttl, collected
	age(img2, 0)         // fresh, survives
	age(img3, 0)
	err := svc.Cleanup(context.Background(), ttl)
	assert.NoError(t, err)

	_, err = os.Stat(img1)
	assert.Error(t, err, "no file on staging anymore")
	// sometimes two images for user1 are put into same directory, which means that
	// after first image Cleanup it's not empty and won't be deleted
	_, err = os.Stat(path.Dir(img1))
	if path.Dir(img1) != path.Dir(img2) {
		assert.Error(t, err, "no dir %s on staging anymore", path.Dir(img1))
	} else {
		assert.NoError(t, err, "dir %s still on staging", path.Dir(img1))
	}

	_, err = os.Stat(img2)
	assert.NoError(t, err, "file on staging")
	_, err = os.Stat(img3)
	assert.NoError(t, err, "file on staging")

	age(img2, time.Hour)
	age(img3, time.Hour)
	err = svc.ResetCleanupTimer("user2/blah_ff3.png") // reset the time to cleanup for third image
	assert.NoError(t, err)
	err = svc.Cleanup(context.Background(), ttl)
	assert.NoError(t, err)

	_, err = os.Stat(img2)
	assert.Error(t, err, "no file on staging anymore")
	_, err = os.Stat(img3)
	assert.NoError(t, err, "third image is still on staging because its cleanup timer was reset")

	err = svc.ResetCleanupTimer("unknown_image.png")
	assert.Error(t, err)
}

func TestFsStore_Info(t *testing.T) {
	svc, teardown := prepareImageTest(t)
	defer teardown()

	// get ts on empty storage, should be zero
	ts, err := svc.Info()
	assert.NoError(t, err)
	assert.True(t, ts.FirstStagingImageTS.IsZero())

	// save image
	err = svc.Save("test_img", gopherPNGBytes())
	assert.NoError(t, err)

	// get ts after saving, should be non-zero
	ts, err = svc.Info()
	assert.NoError(t, err)
	assert.False(t, ts.FirstStagingImageTS.IsZero())
}

func prepareImageTest(t *testing.T) (svc *FileSystem, teardown func()) {
	loc, err := os.MkdirTemp("", "test_image_r42")
	require.NoError(t, err, "failed to make temp dir")

	staging, err := os.MkdirTemp("", "test_image_r42.staging")
	require.NoError(t, err, "failed to make temp staging dir")

	svc = &FileSystem{
		Location:   loc,
		Staging:    staging,
		Partitions: 100,
	}

	teardown = func() {
		defer func() {
			assert.NoError(t, os.RemoveAll(loc))
			assert.NoError(t, os.RemoveAll(staging))
		}()
	}

	return svc, teardown
}
