package image

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"io"
	"io/fs"
	"math/big"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"
)

func TestService_SaveAndLoad(t *testing.T) {
	store := StoreMock{
		SaveFunc: func(string, []byte) error {
			return nil
		},
		LoadFunc: func(string) ([]byte, error) {
			return nil, nil
		},
	}
	svc := NewService(&store, ServiceParams{MaxSize: 1500, MaxWidth: 32, MaxHeight: 32})

	err := svc.SaveWithID("test_id", gopherPNG())
	assert.NoError(t, err)
	assert.Equal(t, 1, len(store.SaveCalls()))
	assert.Equal(t, "test_id", store.SaveCalls()[0].ID)

	img, err := svc.Load("test_id")
	assert.NoError(t, err)
	assert.Nil(t, img)
	assert.Equal(t, 1, len(store.LoadCalls()))
	assert.Equal(t, "test_id", store.LoadCalls()[0].ID)
}

func TestService_SaveTooLarge(t *testing.T) {
	svc := Service{ImageAPI: "/blah/", MaxSize: 2000}
	_, err := svc.Save("user2", io.MultiReader(gopherPNG(), gopherPNG()))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "is too large")
	err = svc.SaveWithID("test_id", io.MultiReader(gopherPNG(), gopherPNG()))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "is too large")
}

func TestService_WrongFormat(t *testing.T) {
	svc := Service{ImageAPI: "/blah/"}

	_, err := svc.Save("user1", strings.NewReader("blah blah bad image"))
	assert.Error(t, err)
}

func TestService_ExtractPictures(t *testing.T) {
	svc := Service{ImageAPI: "/blah/", ProxyAPI: "/non_existent"}
	html := `blah <img src="/blah/user1/pic1.png"/> foo
<img src="/blah/user2/pic3.png"/> xyz <p>123</p> <img src="/pic3.png"/> <img src="https://i.ibb.co/0cqqqnD/ezgif-5-3b07b6b97610.png" alt="">`
	ids := svc.ExtractPictures(html)
	require.Equal(t, 2, len(ids), "two images")
	assert.Equal(t, "user1/pic1.png", ids[0])
	assert.Equal(t, "user2/pic3.png", ids[1])

	svc = Service{ImageAPI: "https://remark42.radio-t.com/api/v1/picture/", ProxyAPI: "https://remark42.radio-t.com/api/v1/img"}
	html = `<p>TLDR: такое в go пока правильно посчитать трудно. То, что они считают это общее количество go packages в коде.
</p>\n\n<p>Пакеты в го это средство организации кода, они могут быть связанны друг с другом в рамках одной библиотеки (модуля).
Например одна из моих вот так выглядит на libraries.io:</p>\n\n
<p><img src="https://remark42.radio-t.com/api/v1/picture/github_ef0f706a79cc24b17bbbb374cd234a691d034128/bjttt8ahajfmrhsula10.png" alt="bjtr0-201906-08110846-i324c.png"/></p>\n\n<p>
По форме все верно, это все packages, но по сути это все одна библиотека организованная таким образом. При ее импорте, например посредством go mod, она выглядит как один модуль, т.е.
<code>github.com/go-pkgz/auth v0.5.2</code>.</p>\n`
	ids = svc.ExtractPictures(html)
	require.Equal(t, 1, len(ids), "one image in")
	assert.Equal(t, "github_ef0f706a79cc24b17bbbb374cd234a691d034128/bjttt8ahajfmrhsula10.png", ids[0])

	// proxied image
	html = `<img src="https://remark42.radio-t.com/api/v1/img?src=aHR0cHM6Ly9ob21lcGFnZXMuY2FlLndpc2MuZWR1L35lY2U1MzMvaW1hZ2VzL2JvYXQucG5n" alt="cat.png">`
	ids = svc.ExtractPictures(html)
	require.Equal(t, 1, len(ids), "one image in")
	assert.Equal(t, "cached_images/12318fbd4c55e9d177b8b5ae197bc89c5afd8e07-a41fcb00643f28d700504256ec81cbf2e1aac53e", ids[0])
	require.Empty(t, svc.ExtractNonProxiedPictures(html), "no non-proxied images expected to be found")

	// bad url
	html = `<img src=" https://remark42.radio-t.com/api/v1/img">`
	ids = svc.ExtractPictures(html)
	require.Empty(t, ids)

	// bad src
	html = `<img src="https://remark42.radio-t.com/api/v1/img?src=bad">`
	ids = svc.ExtractPictures(html)
	require.Empty(t, ids)

	// good src with bad content
	badURL := base64.URLEncoding.EncodeToString([]byte(" http://foo.bar"))
	html = fmt.Sprintf(`<img src="https://remark42.radio-t.com/api/v1/img?src=%s">`, badURL)
	ids = svc.ExtractPictures(html)
	require.Empty(t, ids)

	// traversal segments in a comment img src reached the fs store as an image id
	html = `<img src="https://remark42.radio-t.com/api/v1/picture/../remark.db">
<img src="https://remark42.radio-t.com/api/v1/picture/../..">
<img src="https://remark42.radio-t.com/api/v1/picture/user1/..">
<img src="https://remark42.radio-t.com/api/v1/picture/./pic.png">
<img src="https://remark42.radio-t.com/api/v1/picture/user1/">
<img src="https://remark42.radio-t.com/api/v1/picture/user1/pic` + "\x01" + `.png">
<img src="https://remark42.radio-t.com/api/v1/picture/user1/pic1.png">`
	assert.Equal(t, []string{"user1/pic1.png"}, svc.ExtractPictures(html))
	assert.Equal(t, []string{"user1/pic1.png"}, svc.ExtractNonProxiedPictures(html))
}

func TestService_ExtractUploads(t *testing.T) {
	svc := Service{ImageAPI: "https://remark42.example.com/api/v1/picture/", ProxyAPI: "https://remark42.example.com/api/v1/img"}
	proxied := func(addr string) string {
		return "https://remark42.example.com/api/v1/img?src=" + base64.URLEncoding.EncodeToString([]byte(addr))
	}
	tbl := []struct {
		name, src string
		ids       []string
	}{
		{"present address", "https://remark42.example.com/api/v1/picture/user1/pic.png", []string{"user1/pic.png"}},
		{"another scheme", "http://remark42.example.com/api/v1/picture/user1/pic.png", []string{"user1/pic.png"}},
		{"another host", "https://old.example.org:8080/api/v1/picture/user1/pic.png", []string{"user1/pic.png"}},
		{"another base path", "https://example.org/comments/api/v1/picture/user1/pic.png", []string{"user1/pic.png"}},
		{"with a query", "https://old.example.org/api/v1/picture/user1/pic.png?v=1", []string{"user1/pic.png"}},
		{"through the proxy", proxied("http://old.example.org/api/v1/picture/user1/pic.png"), []string{"user1/pic.png"}},
		{"external picture through the proxy", proxied("http://example.org/pic.png"), nil},
		{"external picture", "https://example.org/user1/pic.png", nil},
		{"upload path in a query", "https://example.org/pic.png?next=/api/v1/picture/user1/pic.png", nil},
		{"upload address in a query", "https://example.org/pic.png?next=https://remark42.example.com/api/v1/picture/user1/pic.png", nil},
		{"upload path in a fragment", "https://example.org/pic.png#/api/v1/picture/user1/pic.png", nil},
		{"longer path", "https://old.example.org/api/v1/picture/user1/more/pic.png", nil},
		{"unsafe id", "https://old.example.org/api/v1/picture/../pic.png", nil},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.ids, svc.ExtractUploads(`<p><img src="`+tt.src+`"/></p>`))
		})
	}
}

func TestSafeIDSegment(t *testing.T) {
	tbl := []struct {
		seg  string
		safe bool
	}{
		{"user1", true},
		{"bjttt8ahajfmrhsula10.png", true},
		{"github_ef0f706a79cc24b17bbbb374cd234a691d034128", true},
		{"pic%00.png", true},
		{"", false},
		{".", false},
		{"..", false},
		{"..remark.db", false},
		{"a/b", false},
		{`a\b`, false},
		{"pic\x00.png", false},
		{"pic\n.png", false},
		{"pic\t.png", false},
	}
	for _, tt := range tbl {
		t.Run(strconv.Quote(tt.seg), func(t *testing.T) {
			assert.Equal(t, tt.safe, SafeIDSegment(tt.seg))
		})
	}
}

// a picture id must not let anyone work out the id of another upload: each is 128 random bits in hex,
// with no timestamp, per-process constant or counter in it
func TestService_SaveMakesRandomID(t *testing.T) {
	store := StoreMock{SaveFunc: func(string, []byte) error { return nil }}
	svc := NewService(&store, ServiceParams{MaxSize: 1500})

	const n = 64
	ids := make([]string, n)
	for i := range ids {
		id, err := svc.Save("user1", gopherPNG())
		require.NoError(t, err)
		require.Regexp(t, `^user1/[0-9a-f]{32}$`, id)
		assert.Equal(t, id, store.SaveCalls()[i].ID)
		ids[i] = strings.TrimPrefix(id, "user1/")
	}

	// a counter shows as consecutive ids a small step apart; two random ones come within 2^64 of each
	// other with a chance of about 2^-63
	near := new(big.Int).Lsh(big.NewInt(1), 64)
	for i := 1; i < n; i++ {
		prev, ok := new(big.Int).SetString(ids[i-1], 16)
		require.True(t, ok)
		curr, ok := new(big.Int).SetString(ids[i], 16)
		require.True(t, ok)
		assert.Positive(t, new(big.Int).Sub(curr, prev).CmpAbs(near),
			"consecutive ids %s and %s are less than 2^64 apart", ids[i-1], ids[i])
	}

	// a byte fixed per process or per second would show as a position that never changes
	for pos := range len(ids[0]) {
		fixed := true
		for _, id := range ids[1:] {
			if id[pos] != ids[0][pos] {
				fixed = false
				break
			}
		}
		assert.False(t, fixed, "position %d holds %q in all %d ids", pos, ids[0][pos], n)
	}
}

func TestService_Cleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := StoreMock{
			CleanupFunc: func(context.Context, time.Duration) error {
				return nil
			},
		}

		svc := NewService(&store, ServiceParams{EditDuration: 20 * time.Millisecond})
		// cancel context after 2.1 cleanup TTLs
		ctx, cancel := context.WithTimeout(context.Background(), svc.EditDuration/100*15*21)
		defer cancel()
		svc.Cleanup(ctx)
		assert.Equal(t, 2, len(store.CleanupCalls()))
	})
}

func TestService_CleanupKeepsUnsaved(t *testing.T) {
	st := prepareImageTest(t)
	svc := NewService(st, ServiceParams{EditDuration: time.Hour})
	const used, unused, missing = "user1/used", "user1/unused", "user1/missing"
	old := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	for _, id := range []string{used, unused} {
		require.NoError(t, st.Save(id, gopherPNGBytes()))
		require.NoError(t, os.Chtimes(st.location(st.Staging, id), old, old))
	}

	// a file in place of the permanent location fails every commit, for any user the tests run as
	require.NoError(t, os.Remove(st.Location))
	require.NoError(t, os.WriteFile(st.Location, nil, 0o600))
	require.Error(t, svc.Commit(func() []string { return []string{used, missing} }))

	require.NoError(t, svc.ResetCleanupTimer(used))
	require.NoError(t, svc.cleanup(t.Context(), time.Hour))
	assert.NoFileExists(t, st.location(st.Staging, unused), "no comment uses it")
	info, err := os.Stat(st.location(st.Staging, used))
	require.NoError(t, err, "the only copy of a comment's image is kept")
	assert.True(t, info.ModTime().Equal(old), "staging time is what finds the comment after a restart, got %v", info.ModTime())
	assert.Equal(t, []string{used}, svc.unsavedIDs(), "an image that is nowhere is not tried again")

	require.NoError(t, os.Remove(st.Location))
	require.NoError(t, svc.cleanup(t.Context(), time.Hour))
	assert.FileExists(t, st.location(st.Location, used), "committed once the location is writable")
	assert.NoFileExists(t, st.location(st.Staging, used))
	assert.Empty(t, svc.unsavedIDs())
}

func TestService_CleanupKeepsUnsavedAfterSubmit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex // guards the variables below
		var commitErr, resetErr error
		var calls []string  // resets and cleanups, in order
		store := StoreMock{ // like a remote store, it has no CleanupExcept
			CommitFunc: func(string) error {
				mu.Lock()
				defer mu.Unlock()
				return commitErr
			},
			LoadFunc: func(id string) ([]byte, error) {
				if id == "missing" {
					return nil, errors.New("not found")
				}
				return []byte("img"), nil
			},
			InfoFunc: func() (StoreInfo, error) {
				mu.Lock()
				defer mu.Unlock()
				return StoreInfo{}, resetErr
			},
			ResetCleanupTimerFunc: func(id string) error {
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, "reset "+id)
				return resetErr
			},
			CleanupFunc: func(context.Context, time.Duration) error {
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, "cleanup")
				return nil
			},
		}
		// callsWith makes commits and resets return the given errors for d and returns the calls made meanwhile
		callsWith := func(commit, reset error, d time.Duration) []string {
			mu.Lock()
			calls, commitErr, resetErr = nil, commit, reset
			mu.Unlock()
			time.Sleep(d)
			mu.Lock()
			defer mu.Unlock()
			return calls
		}

		svc := NewService(&store, ServiceParams{EditDuration: 10 * time.Minute}) // cleanup runs every 15 minutes
		ctx, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() { svc.Cleanup(ctx) })
		svc.Submit(func() []string { return []string{"id1", "missing"} })

		diskFull := errors.New("disk full")
		assert.Equal(t, []string{"reset id1", "cleanup"}, callsWith(diskFull, nil, 16*time.Minute))
		assert.Equal(t, []string{"reset id1"}, callsWith(diskFull, errors.New("store is down"), 15*time.Minute),
			"no cleanup when the image can't be kept from it")
		assert.Equal(t, []string{"cleanup"}, callsWith(nil, nil, 15*time.Minute), "committed, nothing to keep")

		cancel()
		wg.Wait()
		svc.Close(context.Background())
	})
}

// unreadableStore is a file system store that fails to read any image while failing is set, as with a disk error
type unreadableStore struct {
	*FileSystem
	failing bool
}

func (s *unreadableStore) Load(id string) ([]byte, error) {
	if s.failing {
		return nil, syscall.EIO
	}
	return s.FileSystem.Load(id)
}

// a staged image that can be neither committed nor read is there all the same, so the cleanup keeps it, while an id
// with no image is not tried again, one too long for a file name included
func TestService_CleanupKeepsUnreadable(t *testing.T) {
	st := &unreadableStore{FileSystem: prepareImageTest(t), failing: true}
	st.rename = func(string, string) error { return syscall.EIO }
	svc := NewService(st, ServiceParams{EditDuration: time.Hour})
	used, missing, tooLong := "user1/used", "user1/missing", "user1/"+strings.Repeat("x", 300)
	staged := st.location(st.Staging, used)
	old := time.Now().Add(-24 * time.Hour)
	require.NoError(t, st.Save(used, gopherPNGBytes()))
	require.NoError(t, os.Chtimes(staged, old, old))

	require.Error(t, svc.Commit(func() []string { return []string{used, missing, tooLong} }))
	assert.Equal(t, []string{used}, svc.unsavedIDs())
	require.NoError(t, svc.cleanup(t.Context(), time.Hour))
	require.FileExists(t, staged, "the only copy of a comment's image is kept")

	st.failing, st.rename = false, nil
	require.NoError(t, svc.cleanup(t.Context(), time.Hour))
	assert.FileExists(t, st.location(st.Location, used), "committed once the disk works")
	assert.Empty(t, svc.unsavedIDs())
}

// cleanupHookStore is a store with CleanupExcept that calls onCleanup with the time it is given
type cleanupHookStore struct {
	keepingStore
	Store
	onCleanup func(before time.Time)
}

func (s *cleanupHookStore) CleanupExcept(ctx context.Context, before time.Time, keep func() []string) error {
	s.onCleanup(before)
	return s.keepingStore.CleanupExcept(ctx, before, keep)
}

// stalledCommitStore is a file system store whose commits hang until release is closed and fail then
type stalledCommitStore struct {
	*FileSystem
	stalled chan string // gets the id of each commit that hangs
	release chan struct{}
}

func (s *stalledCommitStore) Commit(id string) error {
	s.stalled <- id
	<-s.release
	return syscall.EIO
}

// TestService_CleanupDuringStalledCommit runs a cleanup while a commit hangs, with its image and the one submitted
// after it past the ttl, and checks both images are kept, also after the commits fail
func TestService_CleanupDuringStalledCommit(t *testing.T) {
	ids := []string{"user1/stalled", "user1/queued"}
	st := &stalledCommitStore{FileSystem: prepareImageTest(t), stalled: make(chan string, len(ids)), release: make(chan struct{})}
	svc := NewService(st, ServiceParams{EditDuration: 10 * time.Millisecond})
	for _, id := range ids {
		require.NoError(t, st.Save(id, gopherPNGBytes()))
		svc.Submit(func() []string { return []string{id} })
	}
	require.Equal(t, ids[0], <-st.stalled)
	old := time.Now().Add(-24 * time.Hour)
	for _, id := range ids {
		require.NoError(t, os.Chtimes(st.location(st.Staging, id), old, old))
	}

	err := svc.cleanup(t.Context(), time.Hour)
	close(st.release)
	require.NoError(t, err)
	svc.Close(t.Context())
	for _, id := range ids {
		assert.FileExists(t, st.location(st.Staging, id), "the only copy of a comment's image is kept")
	}
	assert.ElementsMatch(t, ids, svc.unsavedIDs())
	assert.Empty(t, svc.pending, "nothing is pending after the commits")
}

// TestService_CleanupAgeFromStart makes the retry of an unsaved image hang and checks that the age of the other images
// still counts at the start of the cleanup, so the ones staged during the retry are not taken for old
func TestService_CleanupAgeFromStart(t *testing.T) {
	const ttl, stall = 15 * time.Minute, time.Hour
	prepare := func() *StoreMock {
		return &StoreMock{
			CommitFunc: func(string) error {
				time.Sleep(stall)
				return errors.New("disk full")
			},
			LoadFunc:              func(string) ([]byte, error) { return []byte("img"), nil },
			ResetCleanupTimerFunc: func(string) error { return nil },
			CleanupFunc:           func(context.Context, time.Duration) error { return nil },
		}
	}

	t.Run("store with CleanupExcept", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var before time.Time
			st := &cleanupHookStore{keepingStore: prepareImageTest(t), Store: prepare(),
				onCleanup: func(tm time.Time) { before = tm }}
			svc := NewService(st, ServiceParams{EditDuration: 10 * time.Minute})
			require.Error(t, svc.Commit(func() []string { return []string{"id1"} }))
			started := time.Now()
			require.NoError(t, svc.cleanup(t.Context(), ttl))
			assert.Equal(t, started.Add(-ttl), before)
		})
	})

	t.Run("other store", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := prepare()
			svc := NewService(st, ServiceParams{EditDuration: 10 * time.Minute})
			require.Error(t, svc.Commit(func() []string { return []string{"id1"} }))
			require.NoError(t, svc.cleanup(t.Context(), ttl))
			require.Len(t, st.CleanupCalls(), 1)
			assert.Equal(t, ttl+stall, st.CleanupCalls()[0].TTL)
		})
	})
}

// TestService_CleanupWaitsForCommit covers a store without CleanupExcept: nothing is removed during a commit
func TestService_CleanupWaitsForCommit(t *testing.T) {
	stalled, release := make(chan struct{}), make(chan struct{})
	store := StoreMock{
		CommitFunc: func(string) error {
			close(stalled)
			<-release
			return nil
		},
		CleanupFunc: func(context.Context, time.Duration) error { return nil },
	}
	svc := NewService(&store, ServiceParams{EditDuration: time.Hour})
	committed := make(chan error)
	go func() { committed <- svc.Commit(func() []string { return []string{"id1"} }) }()
	<-stalled
	require.NoError(t, svc.cleanup(t.Context(), time.Hour))
	assert.Empty(t, store.CleanupCalls(), "the image may be past the ttl")

	close(release)
	require.NoError(t, <-committed)
	require.NoError(t, svc.cleanup(t.Context(), time.Hour))
	assert.Len(t, store.CleanupCalls(), 1)
}

// TestService_ResetCleanupTimerOfPending shows images whose commits are not over yet in a preview and in one more comment.
// The staging time stays only for an image with an overdue commit in a store with CleanupExcept, which keeps it anyway: it
// tells the recovery after a restart how far back to look for its comment
func TestService_ResetCleanupTimerOfPending(t *testing.T) {
	const overdue, unsaved, waiting, missing = "user1/overdue", "user1/unsaved", "user1/waiting", "user1/missing"
	old, due := time.Now().Add(-24*time.Hour).Truncate(time.Second), time.Now().Add(-time.Minute)
	submit := func(svc *Service, ids ...string) { svc.Submit(func() []string { return ids }) }

	// check shows the images in a preview and in one more comment, with their staging times set back before each
	check := func(t *testing.T, svc *Service, setBack func(id string), stagedAt func(id string) time.Time) {
		t.Helper()
		submit(svc, waiting)
		svc.addPending([]string{overdue}, due)
		show := map[string]func(){
			"preview": func() {
				for _, id := range []string{overdue, unsaved, waiting} {
					require.NoError(t, svc.ResetCleanupTimer(id))
				}
			},
			"one more comment": func() { submit(svc, overdue, unsaved, waiting) },
		}
		for name, fn := range show {
			for _, id := range []string{overdue, unsaved, waiting} {
				setBack(id)
			}
			fn()
			assert.True(t, stagedAt(overdue).Equal(old), "%s, overdue, got %v", name, stagedAt(overdue))
			assert.True(t, stagedAt(unsaved).Equal(old), "%s, unsaved, got %v", name, stagedAt(unsaved))
			assert.True(t, stagedAt(waiting).After(old), "%s, another server goes by this time alone", name)
		}

		svc.removePending([]string{overdue}, due)
		require.NoError(t, svc.ResetCleanupTimer(overdue))
		assert.True(t, stagedAt(overdue).After(old), "only the commit that is not due yet is left")
	}

	t.Run("file system", func(t *testing.T) {
		st := prepareImageTest(t)
		svc := NewService(st, ServiceParams{EditDuration: time.Hour})
		defer svc.Close(context.Background())
		for _, id := range []string{overdue, unsaved, waiting} {
			require.NoError(t, st.Save(id, gopherPNGBytes()))
		}
		st.rename = func(string, string) error { return syscall.EIO }
		require.Error(t, svc.Commit(func() []string { return []string{unsaved} }))
		st.rename = nil
		check(t, svc,
			func(id string) { require.NoError(t, os.Chtimes(st.location(st.Staging, id), old, old)) },
			func(id string) time.Time {
				info, err := os.Stat(st.location(st.Staging, id))
				require.NoError(t, err)
				return info.ModTime()
			})

		svc.addPending([]string{overdue, missing}, due)
		require.Error(t, svc.ResetCleanupTimer(missing), "a preview rejects an image that is nowhere")
		require.NoError(t, st.Commit(overdue))
		assert.NoError(t, svc.ResetCleanupTimer(overdue), "a preview accepts an image committed already")
	})

	t.Run("bolt", func(t *testing.T) {
		st := prepareBoltImageStorageTest(t)
		svc := NewService(st, ServiceParams{EditDuration: time.Hour})
		defer svc.Close(context.Background())
		for _, id := range []string{overdue, unsaved, waiting} {
			require.NoError(t, st.Save(id, gopherPNGBytes()))
		}
		svc.unsaved = map[string]struct{}{unsaved: {}}
		check(t, svc,
			func(id string) {
				require.NoError(t, st.db.Update(func(tx *bolt.Tx) error { return putTS(tx, id, old) }))
			},
			func(id string) (ts time.Time) {
				require.NoError(t, st.db.View(func(tx *bolt.Tx) (err error) {
					ts, err = readTS([]byte(id), tx.Bucket([]byte(insertTimeBktName)).Get([]byte(id)))
					return err
				}))
				return ts
			})
	})

	t.Run("store without CleanupExcept", func(t *testing.T) {
		st := &StoreMock{ResetCleanupTimerFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil }}
		svc := NewService(st, ServiceParams{EditDuration: time.Hour})
		defer svc.Close(context.Background())
		svc.addPending([]string{overdue}, due)
		require.NoError(t, svc.ResetCleanupTimer(overdue))
		submit(svc, overdue)
		assert.Len(t, st.ResetCleanupTimerCalls(), 2, "only the timer keeps an image there")
	})
}

// TestService_ResetCleanupTimerOfStalled follows the images of two submits and of a direct commit while the commits
// hang: a preview moves the staging time of a submitted image up to the end of EditDuration only
func TestService_ResetCleanupTimerOfStalled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const first, queued, direct = "user1/first", "user1/queued", "user1/direct"
		st := &stalledCommitStore{FileSystem: prepareImageTest(t), stalled: make(chan string, 3), release: make(chan struct{})}
		svc := NewService(st, ServiceParams{EditDuration: 5 * time.Minute})
		posted := time.Now()
		// moved reports whether a preview moves the staging time of the image
		moved := func(id string) bool {
			require.NoError(t, os.Chtimes(st.location(st.Staging, id), posted, posted))
			require.NoError(t, svc.ResetCleanupTimer(id))
			info, err := os.Stat(st.location(st.Staging, id))
			require.NoError(t, err)
			return !info.ModTime().Equal(posted)
		}
		for _, id := range []string{first, queued, direct} {
			require.NoError(t, st.Save(id, gopherPNGBytes()))
		}
		for _, id := range []string{first, queued} {
			svc.Submit(func() []string { return []string{id} })
		}

		time.Sleep(4 * time.Minute) // the fake clock of the bubble
		assert.True(t, moved(first), "its commit is not due yet")
		assert.True(t, moved(queued), "its commit is not due yet")

		time.Sleep(2 * time.Minute)
		var wg sync.WaitGroup
		wg.Go(func() { assert.Error(t, svc.Commit(func() []string { return []string{direct} })) })
		synctest.Wait()
		require.Len(t, st.stalled, 2, "the first submit and the direct commit hang")
		assert.False(t, moved(first))
		assert.False(t, moved(queued))
		assert.False(t, moved(direct))

		close(st.release)
		wg.Wait()
		svc.Close(t.Context())
	})
}

// slowResetStore is a file system store that takes a while to answer after it reset the timer of an image
type slowResetStore struct {
	*FileSystem
	delay time.Duration
}

func (s *slowResetStore) ResetCleanupTimer(id string) error {
	defer time.Sleep(s.delay)
	return s.FileSystem.ResetCleanupTimer(id)
}

// TestService_SubmitSlowReset submits two images to a store that hangs on the reset of the first one until the commit is
// overdue, and checks the staging time of the second one stays
func TestService_SubmitSlowReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := &slowResetStore{FileSystem: prepareImageTest(t), delay: time.Hour}
		st.rename = func(string, string) error { return syscall.EIO } // the images stay in staging
		svc := NewService(st, ServiceParams{EditDuration: 5 * time.Minute})
		ids, posted := []string{"user1/pic1", "user1/pic2"}, time.Now()
		for _, id := range ids {
			require.NoError(t, st.Save(id, gopherPNGBytes()))
			require.NoError(t, os.Chtimes(st.location(st.Staging, id), posted, posted))
		}
		svc.Submit(func() []string { return ids })
		svc.Close(t.Context())
		for _, id := range ids {
			info, err := os.Stat(st.location(st.Staging, id))
			require.NoError(t, err)
			assert.True(t, info.ModTime().Equal(posted), "%s got %v, posted %v", id, info.ModTime(), posted)
		}
	})
}

// TestService_SubmitDueFromStart checks the time idsFn takes to read the comment doesn't put off the commit
func TestService_SubmitDueFromStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, committed := time.Now(), make(chan time.Duration, 1)
		store := StoreMock{
			ResetCleanupTimerFunc: func(string) error { return nil },
			CommitFunc:            func(string) error { committed <- time.Since(started); return nil },
		}
		svc := NewService(&store, ServiceParams{EditDuration: 5 * time.Minute})
		reading := time.Minute
		svc.Submit(func() []string {
			time.Sleep(reading)
			reading = 0
			return []string{"id1"}
		})
		assert.Equal(t, 5*time.Minute, <-committed)
		svc.Close(t.Context())
	})
}

// TestService_CleanupAfterCommitOfCommitted covers a store that fails the commit of an image it has committed
// already, as the memory store of the example does: the image is safe, and the cleanup goes on
func TestService_CleanupAfterCommitOfCommitted(t *testing.T) {
	notStaged := errors.New("not found in staging")
	store := StoreMock{
		CommitFunc:            func(string) error { return notStaged },
		LoadFunc:              func(string) ([]byte, error) { return []byte("img"), nil },
		InfoFunc:              func() (StoreInfo, error) { return StoreInfo{}, nil },
		ResetCleanupTimerFunc: func(string) error { return notStaged },
		CleanupFunc:           func(context.Context, time.Duration) error { return nil },
	}
	svc := NewService(&store, ServiceParams{EditDuration: time.Hour})
	require.Error(t, svc.Commit(func() []string { return []string{"id1"} }))
	require.NoError(t, svc.cleanup(t.Context(), time.Hour))
	assert.Len(t, store.CleanupCalls(), 1)
}

// TestService_CleanupKeepsUnsavedInFlakyStore breaks a store without CleanupExcept for some of its calls and checks the
// only copy of an image outlives that and is committed by the next run
func TestService_CleanupKeepsUnsavedInFlakyStore(t *testing.T) {
	writes := map[string]bool{"commit": true, "reset": true, "cleanup": true}
	tests := []struct {
		name string
		down func(n int, call string) bool // whether the n-th call of the first cleanup run fails, from 1
	}{
		{name: "writes refused", down: func(_ int, call string) bool { return writes[call] }},
		{name: "back after 1 call", down: func(n int, _ string) bool { return n <= 1 }},
		{name: "back after 2 calls", down: func(n int, _ string) bool { return n <= 2 }},
		{name: "back after 3 calls", down: func(n int, _ string) bool { return n <= 3 }},
		{name: "down", down: func(int, string) bool { return true }},
		{name: "first reset fails", down: func(n int, call string) bool { return call == "commit" || (call == "reset" && n == 3) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errDown := errors.New("store is down")
			staged, committed, fresh := true, false, false // fresh is set by a reset of the cleanup timer
			n, down := 0, func(int, string) bool { return true }
			fails := func(call string) error {
				n++
				if down(n, call) {
					return errDown
				}
				return nil
			}
			store := StoreMock{
				CommitFunc: func(string) error {
					if err := fails("commit"); err != nil {
						return err
					}
					if !staged {
						return errors.New("not found")
					}
					staged, committed = false, true
					return nil
				},
				LoadFunc: func(string) ([]byte, error) {
					if err := fails("load"); err != nil {
						return nil, err
					}
					if !staged && !committed {
						return nil, errors.New("not found")
					}
					return []byte("img"), nil
				},
				InfoFunc: func() (StoreInfo, error) { return StoreInfo{}, fails("info") },
				ResetCleanupTimerFunc: func(string) error {
					err := fails("reset")
					fresh = fresh || err == nil
					return err
				},
				CleanupFunc: func(context.Context, time.Duration) error {
					if err := fails("cleanup"); err != nil {
						return err
					}
					staged = staged && fresh
					return nil
				},
			}
			svc := NewService(&store, ServiceParams{EditDuration: time.Hour})
			require.Error(t, svc.Commit(func() []string { return []string{"id1"} }))

			n, down = 0, tt.down
			_ = svc.cleanup(t.Context(), time.Hour)
			require.True(t, staged || committed, "the only copy is deleted")

			down = func(int, string) bool { return false }
			require.NoError(t, svc.cleanup(t.Context(), time.Hour))
			assert.True(t, committed, "committed once the store works")
		})
	}
}

func TestService_UnsavedImages(t *testing.T) {
	ok := func() (StoreInfo, error) { return StoreInfo{}, nil }
	down := func() (StoreInfo, error) { return StoreInfo{}, errors.New("store is down") }
	tests := []struct {
		name         string
		loadErr      error
		info         func() (StoreInfo, error)
		editDuration time.Duration
		unsaved      bool
	}{
		{name: "staged", info: ok, editDuration: time.Hour, unsaved: true},
		{name: "missing", loadErr: errors.New("not found"), info: ok, editDuration: time.Hour},
		{name: "store down", loadErr: errors.New("no answer"), info: down, editDuration: time.Hour, unsaved: true},
		{name: "access denied", loadErr: fs.ErrPermission, info: ok, editDuration: time.Hour, unsaved: true},
		{name: "cleanup disabled", info: ok},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := StoreMock{
				CommitFunc: func(string) error { return errors.New("disk full") },
				LoadFunc:   func(string) ([]byte, error) { return nil, tt.loadErr },
				InfoFunc:   tt.info,
				DeleteFunc: func(string) error { return nil },
			}
			svc := NewService(&store, ServiceParams{EditDuration: tt.editDuration})
			require.Error(t, svc.Commit(func() []string { return []string{"id1"} }))
			if !tt.unsaved {
				assert.Empty(t, svc.unsavedIDs())
				return
			}
			assert.Equal(t, []string{"id1"}, svc.unsavedIDs())
			require.NoError(t, svc.Delete("id1"))
			assert.Empty(t, svc.unsavedIDs(), "a deleted image is not kept")
		})
	}
}

func TestService_Submit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := StoreMock{
			CommitFunc:            func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		svc := NewService(&store, ServiceParams{ImageAPI: "/blah/", EditDuration: time.Millisecond * 100})
		svc.Submit(func() []string { return []string{"id1", "id2", "id3"} })
		assert.Equal(t, 3, len(store.ResetCleanupTimerCalls()))
		err := svc.Commit(func() []string { return []string{"id4", "id5"} })
		assert.NoError(t, err)
		svc.Submit(func() []string { return []string{"id6", "id7"} })
		assert.Equal(t, 5, len(store.ResetCleanupTimerCalls()))
		svc.Submit(nil)
		assert.Equal(t, 2, len(store.CommitCalls()))
		time.Sleep(time.Millisecond * 175)
		assert.Equal(t, 7, len(store.CommitCalls()))
		svc.Close(context.TODO())
	})
}

func TestService_Close(t *testing.T) {
	store := StoreMock{
		CommitFunc:            func(string) error { return nil },
		ResetCleanupTimerFunc: func(string) error { return nil },
	}
	svc := NewService(&store, ServiceParams{ImageAPI: "/blah/", EditDuration: time.Hour * 24})
	svc.Submit(func() []string { return []string{"id1", "id2", "id3"} })
	svc.Submit(func() []string { return []string{"id4", "id5"} })
	svc.Submit(nil)
	assert.Equal(t, 5, len(store.ResetCleanupTimerCalls()))
	svc.Close(context.TODO())
	assert.Equal(t, 5, len(store.CommitCalls()))
}

func TestService_SubmitDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := StoreMock{
			CommitFunc: func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error {
				return nil
			},
		}
		svc := NewService(&store, ServiceParams{EditDuration: 20 * time.Millisecond})
		svc.Submit(func() []string { return []string{"id1", "id2", "id3"} })
		time.Sleep(150 * time.Millisecond) // let first batch to pass TTL
		svc.Submit(func() []string { return []string{"id4", "id5"} })
		svc.Submit(nil)
		assert.Equal(t, 5, len(store.ResetCleanupTimerCalls()))
		assert.Equal(t, 3, len(store.CommitCalls()))
		svc.Close(context.TODO())
		assert.Equal(t, 5, len(store.CommitCalls()))
	})
}

func TestService_SubmitNeverBlocks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := StoreMock{
			CommitFunc:            func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		svc := NewService(&store, ServiceParams{EditDuration: time.Hour})
		const submits = 10000 // all inside one edit window, so none of them is committed while the loop runs
		start := time.Now()
		for i := range submits {
			svc.Submit(func() []string { return []string{strconv.Itoa(i)} })
		}
		assert.Zero(t, time.Since(start), "Submit does not wait for earlier submits to pass EditDuration")
		committed := len(store.CommitCalls())
		assert.Zero(t, committed, "nothing is committed before EditDuration")
		svc.Close(context.TODO())
		commits := store.CommitCalls()
		require.Len(t, commits, submits, "Close commits every queued submit")
		for i, c := range commits {
			require.Equal(t, strconv.Itoa(i), c.ID, "commits keep the order of submits")
		}
	})
}

func TestService_SubmitWakesIdleSubmitter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := StoreMock{
			CommitFunc:            func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		svc := NewService(&store, ServiceParams{EditDuration: time.Hour})
		svc.Submit(func() []string { return []string{"id1"} })
		time.Sleep(2 * time.Hour) // id1 is committed and the submitter waits for the next submit
		require.Len(t, store.CommitCalls(), 1)
		svc.Submit(func() []string { return []string{"id2"} })
		time.Sleep(2 * time.Hour)
		assert.Len(t, store.CommitCalls(), 2, "a submit made while the submitter is idle is committed after EditDuration, not at Close")
		svc.Close(context.TODO())
		assert.Len(t, store.CommitCalls(), 2)
	})
}

func TestService_Info(t *testing.T) {
	store := StoreMock{InfoFunc: func() (StoreInfo, error) {
		return StoreInfo{}, nil
	}}

	svc := Service{store: &store, ServiceParams: ServiceParams{}}
	info, err := svc.Info()
	assert.NoError(t, err)
	assert.True(t, info.FirstStagingImageTS.IsZero())
	assert.Equal(t, 1, len(store.InfoCalls()))
}

// TestService_SaveWithIDShortPayload guards readAndValidateImage from panicking
// on a body shorter than 512 bytes — historically it sliced data[:512] without
// a bounds check, which would panic before any decode-bomb defense could fire.
func TestService_SaveWithIDShortPayload(t *testing.T) {
	short := []byte("not an image")

	svc := Service{ImageAPI: "/blah/", MaxSize: 1500, MaxWidth: 32, MaxHeight: 32}
	err := svc.SaveWithID("test_id", bytes.NewReader(short))
	require.Error(t, err, "short non-image body must return an error, not panic")
	assert.Contains(t, err.Error(), "file format not allowed")
}

// TestService_SaveWithIDWebP confirms that WebP — listed as an allowed format
// in readAndValidateImage — still round-trips through prepareImage now that
// resize() runs image.DecodeConfig. Without registering the WebP decoder, a
// legitimate WebP upload would fail DecodeConfig and prepareImage would error.
func TestService_SaveWithIDWebP(t *testing.T) {
	webp, err := os.ReadFile("testdata/pixel.webp")
	require.NoError(t, err)

	// sanity: the fixture must be a well-formed 1x1 WebP that DecodeConfig accepts.
	cfg, format, err := image.DecodeConfig(bytes.NewReader(webp))
	require.NoError(t, err)
	require.Equal(t, "webp", format)
	require.Equal(t, 1, cfg.Width)
	require.Equal(t, 1, cfg.Height)

	store := StoreMock{SaveFunc: func(string, []byte) error { return nil }}
	svc := Service{store: &store, MaxSize: 1500}

	err = svc.SaveWithID("webp_id", bytes.NewReader(webp))
	require.NoError(t, err, "valid WebP must round-trip through SaveWithID")
	assert.Equal(t, 1, len(store.SaveCalls()))
	assert.Equal(t, webp, store.SaveCalls()[0].Img, "no-resize path must return bytes verbatim")
}

func TestCachedImgID(t *testing.T) {
	img, err := CachedImgID(" http://foo.com")
	assert.Error(t, err)
	assert.Empty(t, img)
	imgURL := "http://example.org/img/1.png"
	img, err = CachedImgID(imgURL)
	assert.NoError(t, err)
	assert.Equal(t, "cached_images/"+Sha1Str("example.org")+"-"+Sha1Str(imgURL), img)
}

func TestService_DoubleClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := StoreMock{
			CommitFunc:            func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		svc := NewService(&store, ServiceParams{EditDuration: time.Hour})
		svc.Submit(func() []string { return []string{"id1"} }) // starts the submitter, so Close has one to stop
		svc.Close(context.TODO())
		assert.NotPanics(t, func() { svc.Close(context.TODO()) }, "second Close")
		assert.Len(t, store.CommitCalls(), 1)
	})
}

func TestService_SubmitAfterClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := StoreMock{
			CommitFunc:            func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		svc := NewService(&store, ServiceParams{EditDuration: time.Hour})
		svc.Submit(func() []string { return []string{"id1"} })
		svc.Close(context.TODO())
		start := time.Now()
		require.NotPanics(t, func() { svc.Submit(func() []string { return []string{"id2", "id3"} }) }, "Submit after Close")
		require.Len(t, store.CommitCalls(), 3, "Submit after Close commits at once")
		assert.Equal(t, "id2", store.CommitCalls()[1].ID)
		assert.Zero(t, time.Since(start), "Submit after Close does not wait for EditDuration")
	})
}

func TestService_CloseHonoursContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		store := StoreMock{
			CommitFunc:            func(string) error { <-release; return nil }, // a commit that stalls until released
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		svc := NewService(&store, ServiceParams{EditDuration: time.Hour})
		svc.Submit(func() []string { return []string{"id1"} })
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		start := time.Now()
		svc.Close(ctx)
		assert.Equal(t, time.Minute, time.Since(start), "Close returns at the context deadline while a commit stalls")
		close(release)
		svc.Close(context.Background()) // waits for the released commit, so nothing outlives the bubble
		assert.Len(t, store.CommitCalls(), 1)
	})
}

func TestService_SubmitRacingClose(t *testing.T) {
	store := StoreMock{
		CommitFunc:            func(string) error { return nil },
		ResetCleanupTimerFunc: func(string) error { return nil },
	}
	svc := NewService(&store, ServiceParams{EditDuration: time.Hour})
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() { svc.Submit(func() []string { return []string{strconv.Itoa(i)} }) })
	}
	svc.Close(context.TODO())
	wg.Wait()
	assert.Len(t, store.CommitCalls(), 100, "every submit is committed, whether it lands before or after Close")
}

// TestSafeImgContentType now lives in the rest package alongside the SafeImgContentType
// helper itself (see backend/app/rest/image_headers_test.go).
