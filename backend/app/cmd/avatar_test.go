package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAvatar_Execute(t *testing.T) {
	tmp := t.TempDir()

	// from fs to bolt
	cmd := AvatarCommand{migrate: (&avatarMigratorMock{retCount: 100}).Migrate}
	parseCmd(t, &cmd, "", "--src.type=fs", "--src.fs.path="+tmp+"/ava-test", "--dst.type=bolt",
		"--dst.bolt.file="+tmp+"/ava-test.db")
	err := cmd.Execute(nil)
	assert.NoError(t, err)

	// failed
	cmd = AvatarCommand{migrate: (&avatarMigratorMock{retCount: 0, retError: fmt.Errorf("failed blah")}).Migrate}
	parseCmd(t, &cmd, "", "--src.type=fs", "--src.fs.path="+tmp+"/ava-test", "--dst.type=bolt",
		"--dst.bolt.file="+tmp+"/ava-test2.db")
	err = cmd.Execute(nil)
	assert.Error(t, err, "failed blah")
}

type avatarMigratorMock struct {
	called   int
	retError error
	retCount int
}

// Migrate writes retCount avatars into dst, as avatar.Migrate does on success, and returns retCount and retError
func (a *avatarMigratorMock) Migrate(dst, _ avatar.Store) (int, error) {
	a.called++
	for i := range a.retCount {
		if _, err := dst.Put(fmt.Sprintf("user%d", i), strings.NewReader("avatar")); err != nil {
			return 0, err
		}
	}
	return a.retCount, a.retError
}

func TestAvatar_ExecuteURIStore(t *testing.T) {
	tmp := t.TempDir()
	mock := &avatarMigratorMock{retCount: 1}
	cmd := AvatarCommand{migrate: mock.Migrate}
	parseCmd(t, &cmd, "", "--src.type=uri", "--src.uri="+filepath.Join(tmp, "src"),
		"--dst.type=uri", "--dst.uri=bolt://"+filepath.Join(tmp, "dst.db"))
	require.NoError(t, cmd.Execute(nil), "the uri store type offered by --src.type and --dst.type is accepted")
	assert.Equal(t, 1, mock.called)
}

func TestAvatar_ExecuteRefusesSameStore(t *testing.T) {
	putAvatar := func(t *testing.T, dir string) string {
		t.Helper()
		id, err := avatar.NewLocalFS(dir).Put("user1", strings.NewReader("0123456789"))
		require.NoError(t, err)
		return id
	}
	readAvatar := func(t *testing.T, dir, id string) string {
		t.Helper()
		rd, _, err := avatar.NewLocalFS(dir).Get(id)
		require.NoError(t, err)
		defer rd.Close()
		data, err := io.ReadAll(rd)
		require.NoError(t, err)
		return string(data)
	}

	tbl := []struct {
		name string
		args func(t *testing.T, dir string) []string
	}{
		{name: "defaults", args: func(*testing.T, string) []string { return nil }},
		{name: "same fs path", args: func(_ *testing.T, dir string) []string {
			return []string{"--src.fs.path=" + dir, "--dst.fs.path=" + dir + "/"}
		}},
		{name: "fs and plain uri", args: func(_ *testing.T, dir string) []string {
			return []string{"--src.fs.path=" + dir, "--dst.type=uri", "--dst.uri=" + dir}
		}},
		{name: "fs and file uri", args: func(_ *testing.T, dir string) []string {
			return []string{"--src.type=uri", "--src.uri=file://" + dir, "--dst.fs.path=" + dir}
		}},
		{name: "relative and absolute path", args: func(_ *testing.T, dir string) []string {
			return []string{"--src.fs.path=./var/avatars", "--dst.fs.path=" + dir}
		}},
		{name: "relative path from a directory reached through a symlink", args: func(t *testing.T, dir string) []string {
			// the shell's working directory /srv/current is a symlink to /data/release, so ../avatars is /data/avatars
			// to the kernel, while filepath.Abs joins it to the logical path
			root := filepath.Dir(filepath.Dir(dir))
			release, current := filepath.Join(filepath.Dir(dir), "release"), filepath.Join(root, "srv", "current")
			require.NoError(t, os.MkdirAll(release, 0o750))
			require.NoError(t, os.MkdirAll(filepath.Dir(current), 0o750))
			require.NoError(t, os.Symlink(release, current))
			t.Chdir(current)
			t.Setenv("PWD", current)
			return []string{"--src.fs.path=../avatars", "--dst.fs.path=" + dir}
		}},
		{name: "symlink followed by .. in the path", args: func(t *testing.T, dir string) []string {
			// srv/current is a symlink to opt/releases/v1 and srv/avatars a symlink to the store. The fs store cleans
			// srv/current/../avatars to srv/avatars, the store itself, while the kernel resolves it to opt/releases/avatars
			root := filepath.Dir(filepath.Dir(dir))
			release := filepath.Join(root, "opt", "releases", "v1")
			require.NoError(t, os.MkdirAll(release, 0o750))
			require.NoError(t, os.MkdirAll(filepath.Join(root, "srv"), 0o750))
			require.NoError(t, os.Symlink(release, filepath.Join(root, "srv", "current")))
			require.NoError(t, os.Symlink(dir, filepath.Join(root, "srv", "avatars")))
			return []string{"--src.fs.path=" + dir, "--dst.fs.path=" + filepath.Join(root, "srv", "current") + "/../avatars"}
		}},
		{name: "symlink to the same directory", args: func(t *testing.T, dir string) []string {
			link := filepath.Join(filepath.Dir(dir), "link")
			require.NoError(t, os.Symlink(dir, link))
			return []string{"--src.fs.path=" + dir, "--dst.fs.path=" + link}
		}},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			dir, err := filepath.Abs("var/avatars")
			require.NoError(t, err)
			id := putAvatar(t, dir)

			cmd := AvatarCommand{}
			parseCmd(t, &cmd, "", tt.args(t, dir)...)
			err = cmd.Execute(nil)
			require.Error(t, err, "migrating a store onto itself is refused")
			assert.Contains(t, err.Error(), "same")
			assert.Equal(t, "0123456789", readAvatar(t, dir, id), "the avatar is left intact")
		})
	}
}

func TestAvatar_SameStore(t *testing.T) {
	tmp := t.TempDir()
	group := func(args ...string) AvatarGroup {
		t.Helper()
		cmd := AvatarCommand{}
		parseCmd(t, &cmd, "", args...)
		return cmd.AvatarSrc
	}
	db := filepath.Join(tmp, "avatars.db")

	assert.True(t, sameAvatarStore(group("--src.type=bolt", "--src.bolt.file="+db),
		group("--src.type=uri", "--src.uri=bolt://"+db)), "bolt file and bolt uri")
	assert.True(t, sameAvatarStore(group("--src.type=uri", "--src.uri=mongodb://host/db?ava_db=a&ava_coll=b"),
		group("--src.type=uri", "--src.uri=mongodb://host/db?ava_db=a&ava_coll=b")), "identical remote uri")
	require.NoError(t, os.WriteFile(db, []byte("db"), 0o600))
	linked := filepath.Join(tmp, "linked.db")
	require.NoError(t, os.Link(db, linked))
	assert.True(t, sameAvatarStore(group("--src.type=bolt", "--src.bolt.file="+db),
		group("--src.type=bolt", "--src.bolt.file="+linked)), "hard link to the same bolt file")
	assert.False(t, sameAvatarStore(group("--src.type=bolt", "--src.bolt.file="+db),
		group("--src.type=fs", "--src.fs.path="+db)), "a bolt file and a directory are different stores")
	assert.False(t, sameAvatarStore(group("--src.type=fs", "--src.fs.path="+filepath.Join(tmp, "a")),
		group("--src.type=fs", "--src.fs.path="+filepath.Join(tmp, "b"))), "different directories")
	assert.False(t, sameAvatarStore(group("--src.type=uri", "--src.uri=mongodb://host/db?ava_db=a&ava_coll=b"),
		group("--src.type=uri", "--src.uri=mongodb://host/db?ava_db=a&ava_coll=c")), "different remote uri")
}

func TestAvatar_ExecuteDistinctStoresThroughSymlinkedDirectory(t *testing.T) {
	// the shell's working directory srv/current is a symlink to data/release, so ../avatars is data/avatars to the
	// kernel, a different directory from srv/avatars, which the logical path would give
	for _, dstExists := range []bool{true, false} {
		t.Run(fmt.Sprintf("destination exists %v", dstExists), func(t *testing.T) {
			root := t.TempDir()
			release, current := filepath.Join(root, "data", "release"), filepath.Join(root, "srv", "current")
			src, dst := filepath.Join(root, "data", "avatars"), filepath.Join(root, "srv", "avatars")
			dirs := []string{release, src, filepath.Dir(current)}
			if dstExists {
				dirs = append(dirs, dst)
			}
			for _, dir := range dirs {
				require.NoError(t, os.MkdirAll(dir, 0o750))
			}
			require.NoError(t, os.Symlink(release, current))
			id, err := avatar.NewLocalFS(src).Put("user1", strings.NewReader("0123456789"))
			require.NoError(t, err)
			t.Chdir(current)
			t.Setenv("PWD", current)

			cmd := AvatarCommand{}
			parseCmd(t, &cmd, "", "--src.fs.path=../avatars", "--dst.fs.path="+dst)
			require.NoError(t, cmd.Execute(nil), "two different directories are two stores")
			rd, _, err := avatar.NewLocalFS(dst).Get(id)
			require.NoError(t, err)
			defer rd.Close()
			data, err := io.ReadAll(rd)
			require.NoError(t, err)
			assert.Equal(t, "0123456789", string(data), "the avatar is copied")
		})
	}
}

func TestAvatar_ExecuteFailsOnSkippedAvatars(t *testing.T) {
	tmp := t.TempDir()
	cmd := AvatarCommand{migrate: func(dst, _ avatar.Store) (int, error) {
		_, err := dst.Put("user1", strings.NewReader("0123456789"))
		require.NoError(t, err)
		_, err = dst.Put("user2", iotest.ErrReader(errors.New("read failed")))
		require.Error(t, err)
		return 2, nil // avatar.Migrate counts every avatar it tried
	}}
	parseCmd(t, &cmd, "", "--src.fs.path="+filepath.Join(tmp, "src"), "--dst.fs.path="+filepath.Join(tmp, "dst"))
	err := cmd.Execute(nil)
	require.Error(t, err, "a migration that skipped an avatar does not report success")
	assert.Contains(t, err.Error(), "1 of 2")
}
