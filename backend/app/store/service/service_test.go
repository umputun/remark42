package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-pkgz/lgr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
	"github.com/umputun/remark42/backend/app/store/image"
)

func TestService_ReplyDepth(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
	loc := store.Locator{URL: "https://radio-t.com/depth", SiteID: "radio-t"}

	// a top-level comment and five replies, each answering the one before
	chain := make([]store.Comment, 0, 6)
	pid := ""
	for i := range 6 {
		c := store.Comment{ID: fmt.Sprintf("depth-%d", i), ParentID: pid, Text: "chain", Locator: loc,
			User: store.User{ID: "user1", Name: "user name"}, Timestamp: time.Now()}
		_, err := eng.Create(c)
		require.NoError(t, err)
		chain = append(chain, c)
		pid = c.ID
	}

	for i, c := range chain {
		depth, err := b.ReplyDepth(loc, c, 100)
		require.NoError(t, err)
		assert.Equal(t, i, depth, "depth of %s", c.ID)
	}

	// the count stops at the limit, having read one stored comment a step and nothing else
	counted := engine.InterfaceMock{GetFunc: eng.Get}
	b.Engine = &counted
	depth, err := b.ReplyDepth(loc, chain[5], 3)
	require.NoError(t, err)
	assert.Equal(t, 3, depth)
	assert.Len(t, counted.GetCalls(), 3)
	assert.Empty(t, counted.FlagCalls())
	b.Engine = eng

	// a comment above that can't be read leaves the depth unknown
	orphan := store.Comment{ID: "orphan", ParentID: "missing", Locator: loc}
	_, err = b.ReplyDepth(loc, orphan, 100)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "can't read comment missing above orphan")
}

func TestService_CreateFromEmpty(t *testing.T) {
	ks := admin.NewStaticKeyStore("secret 123")
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: ks}
	comment := store.Comment{
		Text:    "text",
		User:    store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
	}
	beforeCreate := time.Now()
	id, err := b.Create(comment)
	assert.NoError(t, err)
	assert.True(t, id != "", id)

	res, err := b.Engine.Get(getReq(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, id))
	assert.NoError(t, err)
	t.Logf("%+v", res)
	assert.Equal(t, "text", res.Text)
	assert.WithinRange(t, res.Timestamp, beforeCreate, time.Now(), "timestamp set during create")
	assert.Equal(t, "user", res.User.ID)
	assert.Equal(t, "name", res.User.Name)
	assert.Equal(t, "23f97cf4d5c29ef788ca2bdd1c9e75656c0e4149", res.User.IP)
	assert.Equal(t, map[string]bool(nil), res.Votes)
	assert.Equal(t, map[string]store.VotedIPInfo(nil), res.VotedIPs)
}

func TestService_CreateSiteDisabled(t *testing.T) {
	ks := admin.NewStaticStore("secret 123", []string{"xxx"}, nil, "email")
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: ks}
	comment := store.Comment{
		Text:    "text",
		User:    store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
	}
	_, err := b.Create(comment)
	assert.EqualError(t, err, "failed to prepare comment: can't get secret for site radio-t: site radio-t disabled")
}

func TestService_CreateFromPartial(t *testing.T) {
	ks := admin.NewStaticKeyStore("secret 123")
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: ks}
	comment := store.Comment{
		Text:      "text",
		Timestamp: time.Date(2018, 3, 25, 16, 34, 33, 0, time.UTC),
		Votes:     map[string]bool{"u1": true, "u2": false},
		VotedIPs: map[string]store.VotedIPInfo{"xxx": {Value: true, Timestamp: time.Now()},
			"yyy": {Value: false, Timestamp: time.Now()}},
		User:    store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
	}
	id, err := b.Create(comment)
	assert.NoError(t, err)
	assert.True(t, id != "", id)

	res, err := b.Engine.Get(getReq(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, id))
	assert.NoError(t, err)
	t.Logf("%+v", res)
	assert.Equal(t, "text", res.Text)
	assert.Equal(t, comment.Timestamp, res.Timestamp)
	assert.Equal(t, "user", res.User.ID)
	assert.Equal(t, "name", res.User.Name)
	assert.Equal(t, "23f97cf4d5c29ef788ca2bdd1c9e75656c0e4149", res.User.IP)
	assert.Equal(t, "", res.PostTitle)
	assert.Equal(t, comment.Votes, res.Votes)
}

func TestService_CreateWithQuotesInTitle(t *testing.T) {
	ks := admin.NewStaticKeyStore("secret 123")
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: ks}
	comment := store.Comment{
		Text:      "text",
		PostTitle: "some example \"in quotes\"",
		Timestamp: time.Date(2018, 3, 25, 16, 34, 33, 0, time.UTC),
		Votes:     map[string]bool{"u1": true, "u2": false},
		VotedIPs: map[string]store.VotedIPInfo{"xxx": {Value: true, Timestamp: time.Now()},
			"yyy": {Value: false, Timestamp: time.Now()}},
		User:    store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
	}
	id, err := b.Create(comment)
	assert.NoError(t, err)
	assert.True(t, id != "", id)

	res, err := b.Engine.Get(getReq(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, id))
	assert.NoError(t, err)
	t.Logf("%+v", res)
	assert.Equal(t, "text", res.Text)
	assert.Equal(t, comment.Timestamp, res.Timestamp)
	assert.Equal(t, "user", res.User.ID)
	assert.Equal(t, "name", res.User.Name)
	assert.Equal(t, "23f97cf4d5c29ef788ca2bdd1c9e75656c0e4149", res.User.IP)
	assert.Equal(t, "some example \"in quotes\"", res.PostTitle)
}

func TestService_CreateFromPartialWithTitle(t *testing.T) {
	ks := admin.NewStaticKeyStore("secret 123")
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: ks,
		TitleExtractor: NewTitleExtractor(http.Client{Timeout: 5 * time.Second}, []string{"127.0.0.1"})}
	defer b.Close()

	postPath := "/post/42"
	postTitle := "Post Title 42"
	var deletedPageReads atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() == postPath {
			_, err := fmt.Fprintf(w, "<html><title>%s</title><body>...</body></html>", postTitle)
			assert.NoError(t, err)
			return
		}
		if r.URL.String() == "/post/of-deleted" {
			deletedPageReads.Add(1)
			_, _ = w.Write([]byte("<html><title>title of the page</title></html>"))
			return
		}
		w.WriteHeader(404)
	}))
	defer ts.Close()

	comment := store.Comment{
		Text:      "text",
		Timestamp: time.Date(2018, 3, 25, 16, 34, 33, 0, time.UTC),
		Votes:     map[string]bool{"u1": true, "u2": false},
		User:      store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator:   store.Locator{URL: ts.URL + postPath, SiteID: "radio-t"},
	}
	id, err := b.Create(comment)
	assert.NoError(t, err)
	assert.True(t, id != "", id)

	res, err := b.Engine.Get(getReq(store.Locator{URL: ts.URL + postPath, SiteID: "radio-t"}, id))
	assert.NoError(t, err)
	t.Logf("%+v", res)
	assert.Equal(t, postTitle, res.PostTitle)

	// a deleted comment, which an import can bring, gets no title and its page is not read
	deleted := comment
	deleted.Deleted, deleted.Imported, deleted.Text = true, true, ""
	deleted.Locator.URL = ts.URL + "/post/of-deleted"
	id, err = b.Create(deleted)
	require.NoError(t, err)
	res, err = b.Engine.Get(getReq(deleted.Locator, id))
	require.NoError(t, err)
	assert.Empty(t, res.PostTitle)
	assert.Equal(t, int32(0), deletedPageReads.Load(), "the page of a deleted comment is not read")

	// a backup can hold a comment deleted before a delete cleared the title; a restore drops that title
	deleted.PostTitle = "title kept by an old delete"
	id, err = b.Create(deleted)
	require.NoError(t, err)
	res, err = b.Engine.Get(getReq(deleted.Locator, id))
	require.NoError(t, err)
	assert.Empty(t, res.PostTitle, "a deleted comment is stored without the title it came with")
	assert.Equal(t, int32(0), deletedPageReads.Load())

	comment.PostTitle = "post blah"
	id, err = b.Create(comment)
	assert.NoError(t, err)
	res, err = b.Engine.Get(getReq(store.Locator{URL: ts.URL + postPath, SiteID: "radio-t"}, id))
	assert.NoError(t, err)
	t.Logf("%+v", res)
	assert.Equal(t, "post blah", res.PostTitle, "keep comment title")
}

func TestService_CreateBlockedDuringTitleFetch(t *testing.T) {
	// the engine mock doesn't refuse blocked users itself, the block is set by the page while its title is fetched
	var blocked atomic.Bool
	engineMock := engine.InterfaceMock{
		FlagFunc: func(req engine.FlagRequest) (bool, error) {
			return req.Flag == engine.Blocked && req.UserID == "user" && blocked.Load(), nil
		},
		CreateFunc: func(comment store.Comment) (string, error) { return comment.ID, nil },
		GetFunc: func(req engine.GetRequest) (store.Comment, error) {
			return store.Comment{ID: req.CommentID, Text: `<img src="/images/user/pic.png"/>`}, nil
		},
		CloseFunc: func() error { return nil },
	}
	adminMock := admin.StoreMock{
		KeyFunc:     func(string) (string, error) { return "secret 123", nil },
		EnabledFunc: func(string) (bool, error) { return true, nil },
		OnEventFunc: func(string, admin.EventType) error { return nil },
	}
	imgStore := image.StoreMock{
		ResetCleanupTimerFunc: func(string) error { return nil },
		CommitFunc:            func(string) error { return nil },
	}
	imgSvc := image.NewService(&imgStore, image.ServiceParams{EditDuration: time.Hour, ImageAPI: "/images/", ProxyAPI: "/non_existent"})
	defer imgSvc.Close(context.Background())

	var pageReads atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		pageReads.Add(1)
		blocked.Store(true)
		_, err := w.Write([]byte("<html><title>post title</title><body>...</body></html>"))
		assert.NoError(t, err)
	}))
	defer ts.Close()

	b := DataStore{Engine: &engineMock, AdminStore: &adminMock, ImageService: imgSvc,
		TitleExtractor: NewTitleExtractor(http.Client{Timeout: 5 * time.Second}, []string{"127.0.0.1"})}
	defer b.Close()

	comment := store.Comment{
		Text:    `text <img src="/images/user/pic.png"/>`,
		User:    store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator: store.Locator{URL: ts.URL + "/post/1", SiteID: "radio-t"},
	}
	_, err := b.Create(comment)
	require.ErrorIs(t, err, ErrUserBlocked)
	assert.Equal(t, int32(1), pageReads.Load(), "the block was set during the title fetch")
	assert.Empty(t, engineMock.CreateCalls(), "the comment is not stored")
	assert.Empty(t, imgStore.ResetCleanupTimerCalls(), "pictures of the comment are not submitted")
	assert.Empty(t, adminMock.OnEventCalls(), "no create event")

	// another user's comment on the same page is stored, with its pictures and event
	other := comment
	other.User.ID = "user2"
	_, err = b.Create(other)
	require.NoError(t, err)
	assert.Len(t, engineMock.CreateCalls(), 1)
	assert.Len(t, imgStore.ResetCleanupTimerCalls(), 1)
	assert.Len(t, adminMock.OnEventCalls(), 1)

	// an import brings back comments of a blocked user
	comment.Imported = true
	_, err = b.Create(comment)
	require.NoError(t, err)
	assert.Len(t, engineMock.CreateCalls(), 2)
}

func TestService_Put(t *testing.T) {
	ks := admin.NewStaticKeyStore("secret 123")
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: ks}

	comment := store.Comment{
		ID:        "c-1",
		ParentID:  "id-1",
		Text:      "test text",
		User:      store.User{ID: "user2", Name: "user name 2"},
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
	}
	_, err := b.Create(comment)
	require.NoError(t, err)

	// create new comment with everything different to replace the first one with fields below
	updatedComment := store.Comment{
		ID:        "c-1",
		ParentID:  "id-new",
		Text:      "new text",
		User:      store.User{ID: "user3", Name: "user name 3"},
		Locator:   store.Locator{URL: "https://example.com", SiteID: "example"},
		Timestamp: time.Date(2018, 12, 20, 15, 18, 22, 0, time.UTC),
	}

	err = b.Put(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, updatedComment)
	require.NoError(t, err)

	// request with wrong user, should not affect the comment user
	got, err := b.Get(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "c-1", store.User{ID: "user1", Name: "user name 1"})
	require.NoError(t, err)
	assert.Equal(t, "c-1", got.ID)
	assert.Equal(t, "new text", got.Text)
	assert.Equal(t, "id-1", got.ParentID, "should be unaltered")
	assert.Equal(t, "user2", got.User.ID, "should be unaltered")
	assert.Equal(t, "user name 2", got.User.Name, "should be unaltered")
	assert.Equal(t, "https://radio-t.com", got.Locator.URL, "should be unaltered")
	assert.Equal(t, "radio-t", got.Locator.SiteID, "should be unaltered")
	assert.Equal(t, time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC), got.Timestamp, "should be unaltered")

}

func TestService_SetTitle(t *testing.T) {
	var titleEnable atomic.Int32
	tss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if titleEnable.Load() == 0 {
			w.WriteHeader(404)
		}
		if r.URL.String() == "/post1" {
			_, err := w.Write([]byte("<html><title>post1 blah 123</title><body> 2222</body></html>"))
			assert.NoError(t, err)
			return
		}
		if r.URL.String() == "/post2" {
			_, err := w.Write([]byte("<html><title>post2 blah 123</title><body> 2222</body></html>"))
			assert.NoError(t, err)
			return
		}
		w.WriteHeader(404)
	}))
	defer tss.Close()

	ks := admin.NewStaticKeyStore("secret 123")
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: ks,
		TitleExtractor: NewTitleExtractor(http.Client{Timeout: 5 * time.Second}, []string{"127.0.0.1"})}
	defer b.Close()
	comment := store.Comment{
		Text:      "text",
		Timestamp: time.Date(2018, 3, 25, 16, 34, 33, 0, time.UTC),
		Votes:     map[string]bool{"u1": true, "u2": false},
		User:      store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator:   store.Locator{URL: tss.URL + "/post1", SiteID: "radio-t"},
	}

	id, err := b.Create(comment)
	assert.NoError(t, err)
	assert.True(t, id != "", id)

	res, err := b.Engine.Get(getReq(store.Locator{URL: tss.URL + "/post1", SiteID: "radio-t"}, id))
	assert.NoError(t, err)
	t.Logf("%+v", res)
	assert.Equal(t, "", res.PostTitle)

	b.TitleExtractor.cache.Purge()

	titleEnable.Store(1)
	c, err := b.SetTitle(store.Locator{URL: tss.URL + "/post1", SiteID: "radio-t"}, id)
	require.NoError(t, err)
	assert.Equal(t, "post1 blah 123", c.PostTitle)

	bErr := DataStore{Engine: eng, AdminStore: ks}
	defer bErr.Close()
	_, err = bErr.SetTitle(store.Locator{URL: tss.URL + "/post1", SiteID: "radio-t"}, id)
	require.EqualError(t, err, "no title extractor")
}

func TestService_CreateOnUnreadablePage(t *testing.T) {
	var hits atomic.Int32
	tss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer tss.Close()

	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"),
		TitleExtractor: NewTitleExtractor(http.Client{Timeout: 5 * time.Second}, []string{"127.0.0.1"})}
	defer b.Close()

	locator := store.Locator{URL: tss.URL + "/post1", SiteID: "radio-t"}
	for i := range 3 {
		id, err := b.Create(store.Comment{Text: fmt.Sprintf("text %d", i), Locator: locator,
			User: store.User{IP: "192.168.1.1", ID: "user", Name: "name"}})
		require.NoError(t, err, "comment %d stored although the page can't be read", i)
		res, err := b.Engine.Get(getReq(locator, id))
		require.NoError(t, err)
		assert.Empty(t, res.PostTitle)
	}
	assert.Equal(t, int32(1), hits.Load(), "page requested once, the failure is cached")
}

func TestService_lockScope(t *testing.T) {
	b := DataStore{}
	refs := func(id string) int {
		b.scopedLocks.Lock()
		defer b.scopedLocks.Unlock()
		if lock, ok := b.scopedLocks.locks[id]; ok {
			return lock.refs
		}
		return 0
	}

	unlock := b.lockScope("id1")
	unlockOther := b.lockScope("id2") // another scope is not blocked
	assert.Equal(t, 1, refs("id1"))
	assert.Equal(t, 1, refs("id2"))

	var acquired atomic.Bool
	release, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		unlockWaiter := b.lockScope("id1")
		acquired.Store(true)
		<-release
		unlockWaiter()
	}()
	require.Eventually(t, func() bool { return refs("id1") == 2 }, 30*time.Second, time.Millisecond,
		"second caller waits for id1")
	assert.False(t, acquired.Load(), "id1 is locked by the first caller")

	unlockOther()
	assert.Equal(t, 0, refs("id2"), "unused lock removed")
	assert.Equal(t, 2, refs("id1"), "lock in use kept")

	unlock()
	require.Eventually(t, acquired.Load, 30*time.Second, time.Millisecond,
		"second caller gets id1 after the first released it")
	assert.Equal(t, 1, refs("id1"), "lock held by the second caller kept")

	close(release)
	<-done
	assert.Empty(t, b.scopedLocks.locks, "all locks removed")
}

// heldGetEngine keeps the caller of one Get waiting after the comment is read, so a test can put another call
// between the read and the write of the one that made it
type heldGetEngine struct {
	engine.Interface
	holdCall int32         // which Get to hold, the first one if not set
	calls    atomic.Int32  // Gets made so far
	reading  chan struct{} // closed when the held Get has read the comment
	release  chan struct{} // the held Get returns after this is closed
}

func (h *heldGetEngine) Get(req engine.GetRequest) (store.Comment, error) {
	c, err := h.Interface.Get(req)
	if h.calls.Add(1) == max(h.holdCall, 1) {
		close(h.reading)
		<-h.release
	}
	return c, err
}

// waitHeld waits for the held call to reach its hold, and fails the test when that call returns first or never
// gets there
func waitHeld(t *testing.T, reached <-chan struct{}, returned <-chan error, what string) {
	t.Helper()
	select {
	case <-reached:
	case err := <-returned:
		require.FailNowf(t, what+": returned before it got there", "error: %v", err)
	case <-time.After(30 * time.Second):
		require.FailNow(t, what+": never got there")
	}
}

// waitReturn waits for a call to return its error, and fails the test when it does not return
func waitReturn(t *testing.T, returned <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-returned:
		return err
	case <-time.After(30 * time.Second):
		require.FailNow(t, what+": did not return")
		return nil
	}
}

// postLockWaited reports whether somebody waits for the lock of the post while another holds it
func postLockWaited(b *DataStore, postURL string) bool {
	b.scopedLocks.Lock()
	defer b.scopedLocks.Unlock()
	lock, ok := b.scopedLocks.locks[postURL]
	return ok && lock.refs == 2
}

// TestService_PostLockKeepsConcurrentChanges holds one change of a comment between its read and its write, makes
// another change of the same comment meanwhile, and expects both to be stored. Each of them writes the whole
// comment back, so the one that read first would undo the other if the lock of the post did not make it wait.
func TestService_PostLockKeepsConcurrentChanges(t *testing.T) {
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	edit := func(b *DataStore) error {
		_, err := b.EditComment(locator, "id-1", EditRequest{Text: "edited", Orig: "edited", Summary: "fix"})
		return err
	}
	vote := func(b *DataStore) error {
		_, err := b.Vote(VoteReq{Locator: locator, CommentID: "id-1", UserID: "voter", Val: true})
		return err
	}
	pin := func(b *DataStore) error { return b.SetPin(locator, "id-1", true) }
	del := func(b *DataStore) error { // the author's delete
		_, err := b.EditComment(locator, "id-1", EditRequest{Delete: true})
		return err
	}

	edited := func(t *testing.T, c store.Comment) { assert.Equal(t, "edited", c.Text, "the edit is stored") }
	voted := func(t *testing.T, c store.Comment) {
		assert.Equal(t, map[string]bool{"voter": true}, c.Votes, "the vote is stored")
		assert.Equal(t, 1, c.Score)
	}
	pinned := func(t *testing.T, c store.Comment) { assert.True(t, c.Pin, "the pin is stored") }
	deleted := func(t *testing.T, c store.Comment) {
		assert.True(t, c.Deleted, "the delete is stored")
		assert.Empty(t, c.Text, "a deleted comment keeps no text")
	}

	tbl := []struct {
		name          string
		first, second func(b *DataStore) error
		checks        []func(t *testing.T, c store.Comment)
	}{
		{"vote during an edit", edit, vote, []func(*testing.T, store.Comment){edited, voted}},
		{"pin during an edit", edit, pin, []func(*testing.T, store.Comment){edited, pinned}},
		{"edit during a vote", vote, edit, []func(*testing.T, store.Comment){edited, voted}},
		{"edit during a pin", pin, edit, []func(*testing.T, store.Comment){edited, pinned}},
		{"vote during a pin", pin, vote, []func(*testing.T, store.Comment){voted, pinned}},
		{"author's delete during a vote", vote, del, []func(*testing.T, store.Comment){deleted}},
		{"author's delete during a pin", pin, del, []func(*testing.T, store.Comment){deleted}},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			eng := prepStoreEngine(t)
			held := &heldGetEngine{Interface: eng, reading: make(chan struct{}), release: make(chan struct{})}
			b := DataStore{Engine: held, EditDuration: fixtureEditWindow, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}
			defer b.Close()

			var secondDone atomic.Bool
			firstErr, secondErr := make(chan error, 1), make(chan error, 1)
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(held.release) }) }
			defer release() // a failed wait must not leave the first call held

			go func() { firstErr <- tt.first(&b) }()
			// the first change has read the comment and has not written it yet
			waitHeld(t, held.reading, firstErr, "first change reading the comment")
			go func() {
				secondErr <- tt.second(&b)
				secondDone.Store(true)
			}()

			// with the lock the second change waits for the first one; without it the second one is stored
			// right away and the first then writes over it
			require.Eventually(t, func() bool { return postLockWaited(&b, locator.URL) || secondDone.Load() },
				30*time.Second, time.Millisecond, "second change neither waits for the lock nor completes")
			release()
			require.NoError(t, waitReturn(t, firstErr, "first change"))
			require.NoError(t, waitReturn(t, secondErr, "second change"))

			c, err := eng.Get(getReq(locator, "id-1"))
			require.NoError(t, err)
			for _, check := range tt.checks {
				check(t, c)
			}
			assert.Empty(t, b.scopedLocks.locks, "the lock of the post is released")
		})
	}
}

// eventAdminStore reports the events sent to the admin store
type eventAdminStore struct {
	admin.Store
	onEvent func(et admin.EventType)
}

func (a eventAdminStore) OnEvent(_ string, et admin.EventType) error {
	a.onEvent(et)
	return nil
}

// TestService_EditCommentEventSentUnlocked checks that an edit and a delete tell the admin store, which may be a
// remote one, with the post unlocked, and that they still tell it when the write fails.
func TestService_EditCommentEventSentUnlocked(t *testing.T) {
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	tbl := []struct {
		name     string
		req      EditRequest
		writeErr error
		events   []admin.EventType
	}{
		{name: "edit", req: EditRequest{Text: "edited"}, events: []admin.EventType{admin.EvUpdate}},
		{name: "delete", req: EditRequest{Delete: true}, events: []admin.EventType{admin.EvDelete}},
		{name: "edit not stored", req: EditRequest{Text: "edited"}, writeErr: errors.New("write failed"),
			events: []admin.EventType{admin.EvUpdate}},
		{name: "delete not stored", req: EditRequest{Delete: true}, writeErr: errors.New("write failed"),
			events: []admin.EventType{admin.EvDelete}},
		{name: "deleted comment refused", req: EditRequest{Text: "edited"}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			stored := store.Comment{ID: "c1", Text: "text", Locator: locator, User: store.User{ID: "user1"},
				Timestamp: time.Now(), Deleted: tt.name == "deleted comment refused"}
			eng := engine.InterfaceMock{
				GetFunc:    func(engine.GetRequest) (store.Comment, error) { return stored, nil },
				FindFunc:   func(engine.FindRequest) ([]store.Comment, error) { return nil, nil },
				UpdateFunc: func(store.Comment) error { return tt.writeErr },
				DeleteFunc: func(engine.DeleteRequest) error { return tt.writeErr },
			}
			b := DataStore{Engine: &eng, EditDuration: time.Hour}
			var events []admin.EventType
			b.AdminStore = eventAdminStore{Store: admin.NewStaticKeyStore("secret 123"), onEvent: func(et admin.EventType) {
				events = append(events, et)
				b.scopedLocks.Lock()
				defer b.scopedLocks.Unlock()
				assert.Empty(t, b.scopedLocks.locks, "the post is unlocked when the admin store is told")
			}}

			_, err := b.EditComment(locator, "c1", tt.req)
			if tt.writeErr != nil || stored.Deleted {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.events, events)
		})
	}
}

// TestService_SetTitleKeepsConcurrentVote checks that a title update fetches the page with the post unlocked and
// then writes the title into the comment as it is by then, not as it was before the fetch.
func TestService_SetTitleKeepsConcurrentVote(t *testing.T) {
	fetching, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseFetch := func() { releaseOnce.Do(func() { close(release) }) }
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(fetching)
		<-release
		_, _ = w.Write([]byte("<html><title>post title</title><body>text</body></html>"))
	}))
	defer ts.Close()
	defer releaseFetch() // a failed wait must not leave the handler, and with it ts.Close, waiting

	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1,
		TitleExtractor: NewTitleExtractor(http.Client{Timeout: 30 * time.Second}, []string{"127.0.0.1"})}
	defer b.Close()
	locator := store.Locator{URL: ts.URL + "/post", SiteID: "radio-t"}
	id, err := b.Engine.Create(store.Comment{ID: "id-title", Text: "text", Locator: locator,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 24, 0, time.UTC), User: store.User{ID: "user1", Name: "user name"}})
	require.NoError(t, err)

	titleErr := make(chan error, 1)
	go func() {
		_, e := b.SetTitle(locator, id)
		titleErr <- e
	}()
	// the comment is read and the page is being fetched
	waitHeld(t, fetching, titleErr, "title update fetching the page")

	voteErr := make(chan error, 1)
	go func() {
		_, e := b.Vote(VoteReq{Locator: locator, CommentID: id, UserID: "voter", Val: true})
		voteErr <- e
	}()
	require.NoError(t, waitReturn(t, voteErr, "vote during the title fetch, the post must not be locked while the page is fetched"))

	releaseFetch()
	require.NoError(t, waitReturn(t, titleErr, "title update"))

	c, err := eng.Get(getReq(locator, id))
	require.NoError(t, err)
	assert.Equal(t, "post title", c.PostTitle)
	assert.Equal(t, map[string]bool{"voter": true}, c.Votes, "the vote made during the fetch is stored")
	assert.Equal(t, 1, c.Score)
}

// TestService_SetTitleWriteWaitsForPostLock holds a title update between its second read, made after the page is
// fetched, and its write: a vote made then has to wait and be stored.
func TestService_SetTitleWriteWaitsForPostLock(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><title>post title</title><body>text</body></html>"))
	}))
	defer ts.Close()

	eng := prepStoreEngine(t)
	held := &heldGetEngine{Interface: eng, holdCall: 2, reading: make(chan struct{}), release: make(chan struct{})}
	b := DataStore{Engine: held, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1,
		TitleExtractor: NewTitleExtractor(http.Client{Timeout: 30 * time.Second}, []string{"127.0.0.1"})}
	defer b.Close()
	locator := store.Locator{URL: ts.URL + "/post", SiteID: "radio-t"}
	id, err := eng.Create(store.Comment{ID: "id-title", Text: "text", Locator: locator,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 24, 0, time.UTC), User: store.User{ID: "user1", Name: "user name"}})
	require.NoError(t, err)

	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(held.release) }) }
	defer release() // a failed wait must not leave the title update held

	titleErr, voteErr := make(chan error, 1), make(chan error, 1)
	var voteDone atomic.Bool
	go func() {
		_, e := b.SetTitle(locator, id)
		titleErr <- e
	}()
	// the page is fetched and the comment is read again, not written yet
	waitHeld(t, held.reading, titleErr, "title update reading the comment again after the fetch")
	go func() {
		_, e := b.Vote(VoteReq{Locator: locator, CommentID: id, UserID: "voter", Val: true})
		voteErr <- e
		voteDone.Store(true)
	}()
	require.Eventually(t, func() bool { return postLockWaited(&b, locator.URL) || voteDone.Load() },
		30*time.Second, time.Millisecond, "vote neither waits for the lock nor completes")
	release()
	require.NoError(t, waitReturn(t, titleErr, "title update"))
	require.NoError(t, waitReturn(t, voteErr, "vote"))

	c, err := eng.Get(getReq(locator, id))
	require.NoError(t, err)
	assert.Equal(t, "post title", c.PostTitle)
	assert.Equal(t, map[string]bool{"voter": true}, c.Votes, "the vote is stored")
	assert.Equal(t, 1, c.Score)
}

// TestService_SetTitleSkipsCommentDeletedDuringFetch deletes the comment while its page is fetched: the title update
// leaves it deleted and reports no error, as it does for a comment deleted before the fetch
func TestService_SetTitleSkipsCommentDeletedDuringFetch(t *testing.T) {
	eng := prepStoreEngine(t)
	var locator store.Locator
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		assert.NoError(t, eng.Delete(engine.DeleteRequest{Locator: locator, CommentID: "id-title", DeleteMode: store.SoftDelete}))
		_, _ = w.Write([]byte("<html><title>post title</title><body>text</body></html>"))
	}))
	defer ts.Close()
	locator = store.Locator{URL: ts.URL + "/post", SiteID: "radio-t"}

	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"),
		TitleExtractor: NewTitleExtractor(http.Client{Timeout: 30 * time.Second}, []string{"127.0.0.1"})}
	defer b.Close()
	_, err := eng.Create(store.Comment{ID: "id-title", Text: "text", Locator: locator,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 24, 0, time.UTC), User: store.User{ID: "user1", Name: "user name"}})
	require.NoError(t, err)

	_, err = b.SetTitle(locator, "id-title")
	require.NoError(t, err, "a comment deleted during the fetch is skipped")

	c, err := eng.Get(getReq(locator, "id-title"))
	require.NoError(t, err)
	assert.True(t, c.Deleted, "the comment stays deleted")
	assert.Empty(t, c.PostTitle)
}

// deleteBeforeUpdate deletes the comment in the engine right before the first update of it goes through, the way a
// user deletion, which takes no post lock, can land between a read and an update
type deleteBeforeUpdate struct {
	engine.Interface
	done atomic.Bool
}

func (d *deleteBeforeUpdate) Update(c store.Comment) error {
	if d.done.CompareAndSwap(false, true) {
		if err := d.Delete(engine.DeleteRequest{Locator: c.Locator, CommentID: c.ID, DeleteMode: store.SoftDelete}); err != nil {
			return err
		}
	}
	return d.Interface.Update(c)
}

// TestService_SetTitleSkipsCommentDeletedBeforeUpdate has the comment deleted between the title update's read after
// the fetch and its write, as a user deletion can do: the update is refused and the title run sees no error
func TestService_SetTitleSkipsCommentDeletedBeforeUpdate(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><title>post title</title><body>text</body></html>"))
	}))
	defer ts.Close()
	eng := prepStoreEngine(t)
	b := DataStore{Engine: &deleteBeforeUpdate{Interface: eng}, AdminStore: admin.NewStaticKeyStore("secret 123"),
		TitleExtractor: NewTitleExtractor(http.Client{Timeout: 30 * time.Second}, []string{"127.0.0.1"})}
	defer b.Close()
	locator := store.Locator{URL: ts.URL + "/post", SiteID: "radio-t"}
	_, err := eng.Create(store.Comment{ID: "id-title", Text: "text", Locator: locator,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 24, 0, time.UTC), User: store.User{ID: "user1", Name: "user name"}})
	require.NoError(t, err)

	c, err := b.SetTitle(locator, "id-title")
	require.NoError(t, err, "a comment deleted before the update is skipped")
	assert.True(t, c.Deleted)

	stored, err := eng.Get(getReq(locator, "id-title"))
	require.NoError(t, err)
	assert.True(t, stored.Deleted, "the comment stays deleted")
	assert.Empty(t, stored.PostTitle)
}

// failingUpdate refuses every update of a comment with the same error, the way a failed write of the engine does
type failingUpdate struct{ engine.Interface }

func (failingUpdate) Update(store.Comment) error { return errors.New("update failed") }

// TestService_SetTitleReturnsUpdateError checks that a refused write of a comment that is not deleted is still
// reported, so a title run counts it as a failure
func TestService_SetTitleReturnsUpdateError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><title>post title</title><body>text</body></html>"))
	}))
	defer ts.Close()
	eng := prepStoreEngine(t)
	b := DataStore{Engine: failingUpdate{Interface: eng}, AdminStore: admin.NewStaticKeyStore("secret 123"),
		TitleExtractor: NewTitleExtractor(http.Client{Timeout: 30 * time.Second}, []string{"127.0.0.1"})}
	defer b.Close()
	locator := store.Locator{URL: ts.URL + "/post", SiteID: "radio-t"}
	_, err := eng.Create(store.Comment{ID: "id-title", Text: "text", Locator: locator,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 24, 0, time.UTC), User: store.User{ID: "user1", Name: "user name"}})
	require.NoError(t, err)

	_, err = b.SetTitle(locator, "id-title")
	require.EqualError(t, err, "update failed")
}

// heldDeleteEngine keeps the caller of Delete waiting before the engine deletes anything
type heldDeleteEngine struct {
	engine.Interface
	deleting chan struct{} // closed when Delete is called
	release  chan struct{} // Delete goes on after this is closed
}

func (h *heldDeleteEngine) Delete(req engine.DeleteRequest) error {
	close(h.deleting)
	<-h.release
	return h.Interface.Delete(req)
}

// TestService_DeleteHoldsPostLock holds an admin's delete between reading the comment and deleting it while its
// author edits a picture into it. The edit has to wait and then find the comment deleted; were it stored in
// between, the delete would remove the pictures of the text it read and leave the new one behind.
func TestService_DeleteHoldsPostLock(t *testing.T) {
	for _, hold := range []string{"read", "engine delete"} {
		t.Run("held at "+hold, func(t *testing.T) {
			eng := prepStoreEngine(t)
			locator := store.Locator{URL: "https://radio-t.com/post", SiteID: "radio-t"}
			_, err := eng.Create(store.Comment{ID: "c1", Text: "text", Locator: locator, Timestamp: time.Now(),
				User: store.User{ID: "user1", Name: "user name"}})
			require.NoError(t, err)

			// the delete is held at the read of the comment or right before the engine deletes it
			reached, releaseCh := make(chan struct{}), make(chan struct{})
			var wrapped engine.Interface = &heldGetEngine{Interface: eng, reading: reached, release: releaseCh}
			if hold == "engine delete" {
				wrapped = &heldDeleteEngine{Interface: eng, deleting: reached, release: releaseCh}
			}
			b, mockStore := pictureStore(t, wrapped, time.Hour)
			defer b.Close()

			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
			defer release() // a failed wait must not leave the delete held

			deleteErr, editErr := make(chan error, 1), make(chan error, 1)
			var editDone atomic.Bool
			go func() { deleteErr <- b.Delete(locator, "c1", store.SoftDelete) }()
			waitHeld(t, reached, deleteErr, "delete reaching its hold")
			go func() {
				_, e := b.EditComment(locator, "c1", EditRequest{Text: `text <img src="/images/user1/new.png"/>`})
				editErr <- e
				editDone.Store(true)
			}()
			require.Eventually(t, func() bool { return postLockWaited(b, locator.URL) || editDone.Load() },
				30*time.Second, time.Millisecond, "edit neither waits for the lock nor completes")
			assert.False(t, editDone.Load(), "the edit waits for the delete")
			release()
			require.NoError(t, waitReturn(t, deleteErr, "delete"))
			require.Error(t, waitReturn(t, editErr, "edit"), "the edit finds the comment deleted")

			c, err := eng.Get(getReq(locator, "c1"))
			require.NoError(t, err)
			assert.True(t, c.Deleted)
			assert.Empty(t, c.Text)
			assert.Empty(t, deletedImages(mockStore), "no picture was ever stored in the comment")
		})
	}
}

func TestService_RestrictedWords(t *testing.T) {
	ks := admin.NewStaticKeyStore("secret 123")
	eng := prepStoreEngine(t)
	restictedWordLister := StaticRestrictedWordsLister{Words: []string{"restricted"}}
	b := DataStore{Engine: eng, AdminStore: ks, RestrictedWordsMatcher: NewRestrictedWordsMatcher(restictedWordLister)}

	// test creating a comment with restricted words which should fail with appropriate error
	reply := store.Comment{
		ID:        "c-1",
		ParentID:  "id-1",
		Text:      "restricted word",
		Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "user2", Name: "user name 2"},
	}
	id, err := b.Create(reply)
	assert.EqualError(t, err, ErrRestrictedWordsFound.Error(), "should fail with RestrictedWordError")
	assert.Empty(t, id)

	// an import brings back comments the site already had, whatever words are restricted now
	reply.Imported = true
	id, err = b.Create(reply)
	require.NoError(t, err)
	assert.Equal(t, "c-1", id)
}

func TestService_EditCommentRestrictedWords(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: fixtureEditWindow, AdminStore: admin.NewStaticKeyStore("secret 123"),
		RestrictedWordsMatcher: NewRestrictedWordsMatcher(StaticRestrictedWordsLister{Words: []string{"restricted"}})}
	defer b.Close()
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}

	// the sanitizer removes the markup of the last two, so the stored text would have the word as is
	for _, text := range []string{"restricted word", "restr<b></b>icted word", "restr<!-- -->icted word",
		"restr<script></script>icted word"} {
		_, err := b.EditComment(locator, "id-2", EditRequest{Orig: "yyy", Text: text, Summary: "my edit"})
		assert.EqualError(t, err, ErrRestrictedWordsFound.Error(), "should fail with RestrictedWordError for %q", text)

		c, err := b.Engine.Get(getReq(locator, "id-2"))
		require.NoError(t, err)
		assert.Equal(t, "some text2", c.Text, "comment should not be changed by %q", text)
		assert.Nil(t, c.Edit)
	}

	// the word only in what the sanitizer drops is not stored or shown, and a new comment with it is accepted
	const dropped = `allowed <span data-x="restricted">word</span><script>restricted</script>`
	_, err := b.Create(store.Comment{ID: "c-1", Text: dropped, Locator: locator, User: store.User{ID: "user2", Name: "user name 2"}})
	require.NoError(t, err, "a new comment with the word only in dropped markup")
	_, err = b.EditComment(locator, "id-2", EditRequest{Orig: "yyy", Text: dropped, Summary: "my edit"})
	require.NoError(t, err, "an edit is matched on the text it stores, as a new comment is")
	c, err := b.Engine.Get(getReq(locator, "id-2"))
	require.NoError(t, err)
	assert.Equal(t, "allowed <span>word</span>", c.Text)
}

func TestDataStore_AdminStoreErrors(t *testing.T) {
	badKey := true
	badEnabled := true
	as := admin.StoreMock{
		OnEventFunc: func(string, admin.EventType) error { return errors.New("err") },
		KeyFunc: func(string) (string, error) {
			if badKey {
				return "", errors.New("mock key err")
			}
			return "secret", nil
		},
		EnabledFunc: func(string) (bool, error) {
			if badEnabled {
				return false, errors.New("mock enabled err")
			}
			return true, nil
		},
		AdminsFunc: func(string) ([]string, error) { return nil, errors.New("mock admins err") },
	}
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: fixtureEditWindow, AdminStore: &as, MaxVotes: -1}
	comment := store.Comment{
		ID:        "c-1",
		ParentID:  "id-1",
		Text:      "restricted word",
		Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "user2", Name: "user name 2"},
	}

	// key call error
	id, err := b.Create(comment)
	assert.ErrorContainsf(t, err, "mock key err", "should fail with mock error")
	assert.Empty(t, id)
	assert.Equal(t, len(as.KeyCalls()), 1)
	assert.Equal(t, len(as.EnabledCalls()), 0)
	assert.Equal(t, len(as.OnEventCalls()), 0)

	// enabled call error
	badKey = false
	id, err = b.Create(comment)
	assert.ErrorContains(t, err, "mock enabled err", "should fail with mock error")
	assert.Empty(t, id)
	assert.Equal(t, len(as.KeyCalls()), 2)
	assert.Equal(t, len(as.EnabledCalls()), 1)
	assert.Equal(t, len(as.OnEventCalls()), 0)

	// only OnEvent error
	badEnabled = false
	id, err = b.Create(comment)
	assert.NoError(t, err, "OnEvent error should be just logged")
	assert.Equal(t, id, "c-1")
	assert.Equal(t, len(as.KeyCalls()), 3)
	assert.Equal(t, len(as.EnabledCalls()), 2)
	assert.Equal(t, len(as.OnEventCalls()), 1)

	// OnEvent error on Vote call
	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "c-1",
		UserID: "user4", Val: true})
	assert.NoError(t, err, "OnEvent error should be just logged")
	assert.Equal(t, len(as.KeyCalls()), 4)
	assert.Equal(t, len(as.EnabledCalls()), 3)
	assert.Equal(t, len(as.OnEventCalls()), 2)

	// admins error
	isAdmin := b.IsAdmin("radio-t", "user2")
	assert.False(t, isAdmin)
	assert.Equal(t, len(as.AdminsCalls()), 1)
	assert.Equal(t, len(as.OnEventCalls()), 2)

	// OnEvent error on EditComment call
	_, err = b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "c-1", EditRequest{Text: "new text"})
	assert.NoError(t, err, "OnEvent error should be just logged")

	// OnEvent error on Delete call
	err = b.Delete(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "c-1", store.SoftDelete)
	assert.NoError(t, err, "OnEvent error should be just logged")

	// OnEvent error on EditComment Delete call
	_, err = b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "c-1", EditRequest{Delete: true})
	assert.NoError(t, err, "OnEvent error should be just logged")
}

func TestService_Pin(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}

	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	t.Logf("%+v", res[0])
	assert.NoError(t, err)
	require.Equal(t, 2, len(res))
	assert.Equal(t, false, res[0].Pin)

	err = b.SetPin(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID, true)
	assert.NoError(t, err)

	c, err := b.Engine.Get(getReq(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID))
	assert.NoError(t, err)
	assert.Equal(t, true, c.Pin)

	err = b.SetPin(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID, false)
	assert.NoError(t, err)
	c, err = b.Engine.Get(getReq(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID))
	assert.NoError(t, err)
	assert.Equal(t, false, c.Pin)
}

func TestService_EditComment(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: fixtureEditWindow, AdminStore: admin.NewStaticKeyStore("secret 123")}
	defer b.Close()

	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	t.Logf("%+v", res[0])
	assert.NoError(t, err)
	require.Equal(t, 2, len(res))
	assert.Nil(t, res[0].Edit)

	comment, err := b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID,
		EditRequest{Orig: "yyy", Text: "xxx", Summary: "my edit"})
	assert.NoError(t, err)
	assert.Equal(t, "my edit", comment.Edit.Summary)
	assert.Equal(t, "xxx", comment.Text)
	assert.Equal(t, "yyy", comment.Orig)

	c, err := b.Engine.Get(getReq(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID))
	assert.NoError(t, err)
	assert.Equal(t, "my edit", c.Edit.Summary)
	assert.Equal(t, "xxx", c.Text)

	_, err = b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID,
		EditRequest{Orig: "yyy", Text: "xxx", Summary: "my edit"})
	assert.NoError(t, err, "allow second edit")
}

func TestService_EditCommentKeepsStoredPostURL(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: fixtureEditWindow, AdminStore: admin.NewStaticKeyStore("secret 123")}
	defer b.Close()

	// comments imported or stored by older versions can sit under a url that sanitizing changes
	stored := store.Locator{URL: "https://radio-t.com/a|b", SiteID: "radio-t"}
	id, err := eng.Create(store.Comment{ID: "c1", Locator: stored, Text: "old text", Timestamp: time.Now(),
		User: store.User{ID: "u1", Name: "u1"}})
	require.NoError(t, err)

	comment, err := b.EditComment(stored, id, EditRequest{Orig: "new text", Text: "new text"})
	require.NoError(t, err)
	assert.Equal(t, stored, comment.Locator)

	c, err := eng.Get(getReq(stored, id))
	require.NoError(t, err)
	assert.Equal(t, "new text", c.Text, "the comment is edited in place")
	_, err = eng.Get(getReq(store.Locator{URL: "https://radio-t.com/a%7Cb", SiteID: "radio-t"}, id))
	assert.Error(t, err, "no copy under the sanitized url")
}

func TestService_EditCommentSanitizesSummary(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: fixtureEditWindow, AdminStore: admin.NewStaticKeyStore("secret 123")}
	defer b.Close()

	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	comment, err := b.EditComment(locator, "id-1",
		EditRequest{Orig: "yyy", Text: "xxx", Summary: `<script>alert(1)</script><b>why</b> & "how"`})
	require.NoError(t, err)
	require.NotNil(t, comment.Edit)
	assert.Equal(t, `why &amp; "how"`, comment.Edit.Summary, "returned by the edit")

	c, err := b.Engine.Get(getReq(locator, "id-1"))
	require.NoError(t, err)
	require.NotNil(t, c.Edit)
	assert.Equal(t, `why &amp; "how"`, c.Edit.Summary, "stored by the edit")

	// a delete sent through an edit keeps no summary
	_, err = b.EditComment(locator, "id-2", EditRequest{Delete: true, Summary: "<b>gone</b>"})
	require.NoError(t, err)
	c, err = b.Engine.Get(getReq(locator, "id-2"))
	require.NoError(t, err)
	assert.True(t, c.Deleted)
	assert.Nil(t, c.Edit, "no edit record stored on delete")
}

func TestService_DeleteComment(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: fixtureEditWindow, AdminStore: admin.NewStaticKeyStore("secret 123")}
	defer b.Close()

	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	t.Logf("%+v", res[0])
	assert.NoError(t, err)
	require.Equal(t, 2, len(res))
	assert.Nil(t, res[0].Edit)

	_, err = b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID, EditRequest{Delete: true})
	assert.NoError(t, err)

	c, err := b.Engine.Get(getReq(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID))
	assert.NoError(t, err)
	assert.True(t, c.Deleted)
	t.Logf("%+v", c)
}

func TestService_EditCommentDurationFailed(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticKeyStore("secret 123")}

	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	t.Logf("%+v", res[0])
	assert.NoError(t, err)
	require.Equal(t, 2, len(res))
	assert.Nil(t, res[0].Edit)

	_, err = b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID,
		EditRequest{Orig: "yyy", Text: "xxx", Summary: "my edit"})
	assert.Error(t, err)
}

// with a zero edit window the author can neither edit nor delete a comment posted a moment ago, and an admin
// edits one only with AdminEdits
func TestService_EditCommentZeroEditWindow(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
	defer b.Close()
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	_, err := eng.Create(store.Comment{ID: "fresh", Text: "text", Locator: locator, User: store.User{ID: "user1"},
		Timestamp: time.Now()})
	require.NoError(t, err)

	_, err = b.EditComment(locator, "fresh", EditRequest{Orig: "new", Text: "new"})
	require.EqualError(t, err, "too late to edit fresh, editing is disabled")
	_, err = b.EditComment(locator, "fresh", EditRequest{Delete: true})
	require.EqualError(t, err, "too late to edit fresh, editing is disabled", "the author's delete is refused as well")
	_, err = b.EditComment(locator, "fresh", EditRequest{Orig: "new", Text: "new", Admin: true})
	require.EqualError(t, err, "too late to edit fresh, editing is disabled", "an admin needs AdminEdits")

	b.AdminEdits = true
	c, err := b.EditComment(locator, "fresh", EditRequest{Orig: "by admin", Text: "by admin", Admin: true})
	require.NoError(t, err, "an admin edits with AdminEdits")
	assert.Equal(t, "by admin", c.Text)
	_, err = b.EditComment(locator, "fresh", EditRequest{Orig: "new", Text: "new"})
	require.EqualError(t, err, "too late to edit fresh, editing is disabled", "AdminEdits does not open editing to others")

	c, err = b.Engine.Get(getReq(locator, "fresh"))
	require.NoError(t, err)
	assert.Equal(t, "by admin", c.Text, "only the admin's edit is stored")
	assert.False(t, c.Deleted)
}

func TestService_EditCommentReplyFailed(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: fixtureEditWindow, AdminStore: admin.NewStaticKeyStore("secret 123")}
	defer b.Close()

	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	t.Logf("%+v", res[1])
	assert.NoError(t, err)
	require.Equal(t, 2, len(res))
	assert.Nil(t, res[1].Edit)

	reply := store.Comment{
		ID:        "123456",
		ParentID:  "id-1",
		Text:      "some text",
		Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "user2", Name: "user name 2"},
	}
	_, err = b.Create(reply)
	assert.NoError(t, err)

	_, err = b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[1].ID,
		EditRequest{Orig: "yyy", Text: "xxx", Summary: "my edit"})
	assert.EqualError(t, err, "parent comment with reply can't be edited, id-1")
}

func TestService_EditCommentAdmin(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticKeyStore("secret 123"), AdminEdits: true}

	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	t.Logf("%+v", res[0])
	assert.NoError(t, err)
	require.Equal(t, 2, len(res))
	assert.Nil(t, res[0].Edit)

	_, err = b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID,
		EditRequest{Orig: "yyy", Text: "xxx", Summary: "my edit", Admin: true})
	assert.NoError(t, err)

	_, err = b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID,
		EditRequest{Orig: "yyy", Text: "xxx", Summary: "my edit", Admin: false})
	assert.Error(t, err)
}

func TestService_EditCommentDeleted(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: fixtureEditWindow, AdminStore: admin.NewStaticKeyStore("secret 123"), AdminEdits: true}
	defer b.Close()

	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)
	require.Len(t, res, 2)
	id := res[0].ID
	require.NoError(t, b.Delete(locator, id, store.SoftDelete))

	// admin edits skip the edit window and the replies check, but not this one
	for _, isAdmin := range []bool{false, true} {
		_, err = b.EditComment(locator, id, EditRequest{Orig: "yyy", Text: "xxx", Summary: "my edit", Admin: isAdmin})
		assert.EqualError(t, err, "deleted comment can't be edited, "+id, "admin %v", isAdmin)
	}

	c, err := b.Engine.Get(getReq(locator, id))
	require.NoError(t, err)
	assert.True(t, c.Deleted)
	assert.Empty(t, c.Text, "stored text stays empty")
	assert.Empty(t, c.Orig, "stored original text stays empty")
	assert.Nil(t, c.Edit, "no edit record stored")

	c, err = b.EditComment(locator, id, EditRequest{Delete: true})
	require.NoError(t, err, "a repeated delete is accepted")
	assert.True(t, c.Deleted)
	assert.Empty(t, c.Text)
}

func TestService_SetTitleDeleted(t *testing.T) {
	var fetched atomic.Int32
	tss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetched.Add(1)
		_, _ = w.Write([]byte("<html><title>post title</title></html>"))
	}))
	defer tss.Close()

	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"),
		TitleExtractor: NewTitleExtractor(http.Client{Timeout: 5 * time.Second}, []string{"127.0.0.1"})}
	defer b.Close()
	locator := store.Locator{URL: tss.URL + "/post1", SiteID: "radio-t"}
	id, err := b.Create(store.Comment{Text: "text", Locator: locator, User: store.User{ID: "user", Name: "name"},
		PostTitle: "old title"})
	require.NoError(t, err)
	require.NoError(t, b.Delete(locator, id, store.SoftDelete))

	c, err := b.SetTitle(locator, id)
	require.NoError(t, err, "a deleted comment is skipped, so a title run over a post with one does not fail")
	assert.True(t, c.Deleted)
	assert.Zero(t, fetched.Load(), "no title is fetched for a deleted comment")
	res, err := b.Engine.Get(getReq(locator, id))
	require.NoError(t, err)
	assert.Equal(t, c, res, "the deleted comment is left as it was")
}

// deleteAfterGet deletes a comment in the engine right after the first read of any comment, the way a delete made
// by somebody else lands between the read and the write of a change
type deleteAfterGet struct {
	engine.Interface
	req     engine.DeleteRequest
	deletes int
}

func (d *deleteAfterGet) Get(req engine.GetRequest) (store.Comment, error) {
	c, err := d.Interface.Get(req)
	if err == nil && d.deletes == 0 {
		d.deletes++
		err = d.Delete(d.req)
	}
	return c, err
}

// a delete that lands after a change has read the comment and before it writes it back has to hold
func TestService_ChangeDoesNotUndoDelete(t *testing.T) {
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	tbl := []struct {
		name   string
		change func(b *DataStore) error
	}{
		{"edit", func(b *DataStore) error {
			_, err := b.EditComment(locator, "id-1", EditRequest{Orig: "edited", Text: "edited", Summary: "my edit"})
			return err
		}},
		{"vote", func(b *DataStore) error {
			_, err := b.Vote(VoteReq{Locator: locator, CommentID: "id-1", UserID: "user2", Val: true})
			return err
		}},
	}
	for _, tt := range tbl {
		for _, mode := range []store.DeleteMode{store.SoftDelete, store.HardDelete} {
			t.Run(fmt.Sprintf("%s, delete mode %v", tt.name, mode), func(t *testing.T) {
				eng := prepStoreEngine(t)
				// the delete lands right after the change has read the comment, before it writes it back
				hooked := &deleteAfterGet{Interface: eng,
					req: engine.DeleteRequest{Locator: locator, CommentID: "id-1", DeleteMode: mode}}
				b := DataStore{Engine: hooked, EditDuration: fixtureEditWindow, AdminStore: admin.NewStaticKeyStore("secret 123"),
					MaxVotes: -1}
				defer b.Close()

				assert.Error(t, tt.change(&b), "the change is refused")
				require.Equal(t, 1, hooked.deletes, "the delete ran in the middle of the change")

				res, err := eng.Get(getReq(locator, "id-1"))
				require.NoError(t, err)
				assert.True(t, res.Deleted, "the comment stays deleted")
				assert.Empty(t, res.Text)
				assert.Empty(t, res.Votes)
				comments, err := eng.Find(engine.FindRequest{Locator: locator})
				require.NoError(t, err)
				live := []string{}
				for _, c := range comments {
					if !c.Deleted {
						live = append(live, c.ID)
					}
				}
				assert.Equal(t, []string{"id-2"}, live, "the other comment of the post is the only one not deleted")
			})
		}
	}
}

func TestService_ValidateComment(t *testing.T) {
	b := DataStore{MinCommentSize: 6, MaxCommentSize: 2000, AdminStore: admin.NewStaticKeyStore("secret 123")}
	longText := fmt.Sprintf("%4000s", "X")

	tbl := []struct {
		inp store.Comment
		err string
	}{
		{inp: store.Comment{}, err: "empty comment text"},
		{inp: store.Comment{Orig: "something blah", User: store.User{ID: "myid", Name: "name"}}, err: ""},
		{inp: store.Comment{Orig: "something blah", User: store.User{ID: "myid"}}, err: "empty user info"},
		{inp: store.Comment{Orig: "short", User: store.User{ID: "myid", Name: "name"}}, err: "comment text is smaller than min allowed size 6 (5)"},
		{inp: store.Comment{Orig: longText, User: store.User{ID: "myid", Name: "name"}}, err: "comment text exceeded max allowed size 2000 (4000)"},
		{inp: store.Comment{Orig: "here is a link with relative URL: [google.com](url)", User: store.User{ID: "myid", Name: "name"}}, err: "links should start with mailto:, http:// or https://"},
		{inp: store.Comment{Orig: "here is a link with relative URL: [google.com](url)", User: store.User{ID: "myid", Name: "name"}}, err: "links should start with mailto:, http:// or https://"},
		{inp: store.Comment{Orig: "multiple links, one is bad: [test](http://test) [test2](bad_url) [test3](https://test3)", User: store.User{ID: "myid", Name: "name"}}, err: "links should start with mailto:, http:// or https://"},
		{inp: store.Comment{Orig: "a bare address ftp://example.com/file", User: store.User{ID: "myid", Name: "name"}}, err: "links should start with mailto:, http:// or https://"},
		{inp: store.Comment{Orig: "some text\n[0]:<", User: store.User{ID: "myid", Name: "name"}}, err: "can't parse comment text"}, // the parser panics on it
	}

	for n, tt := range tbl {
		var err error
		require.NotPanics(t, func() { err = b.ValidateComment(&tt.inp) }, "check #%d", n)
		if tt.err == "" {
			assert.NoError(t, err, "check #%d", n)
			continue
		}
		require.Error(t, err)
		assert.EqualError(t, err, tt.err, "check #%d", n)
	}
}

func TestService_CommentSizeLimit(t *testing.T) {
	for size, want := range map[int]int{2000: 2000, 0: 2048, -1: 2048} {
		b := DataStore{MaxCommentSize: size, AdminStore: admin.NewStaticKeyStore("secret 123")}
		assert.Equal(t, want, b.CommentSizeLimit())
		c := store.Comment{Orig: strings.Repeat("x", want), User: store.User{ID: "myid", Name: "name"}}
		require.NoError(t, b.ValidateComment(&c), "size %d", size)
		c.Orig += "x"
		require.ErrorContains(t, b.ValidateComment(&c), "exceeded max allowed size", "size %d", size)
	}
}

func TestService_Counts(t *testing.T) {
	b := prepStoreEngine(t) // two comments for https://radio-t.com

	// add one more for https://radio-t.com/2
	comment := store.Comment{
		ID:        "123456",
		Text:      `some text, <a href="http://radio-t.com">link</a>`,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com/2", SiteID: "radio-t"},
		User:      store.User{ID: "user1", Name: "user name"},
	}
	_, err := b.Create(comment)
	assert.NoError(t, err)

	svc := DataStore{Engine: b}
	res, err := svc.Counts("radio-t", []string{"https://radio-t.com/2"})
	assert.NoError(t, err)
	assert.Equal(t, []store.PostInfo{{URL: "https://radio-t.com/2", Count: 1}}, res)

	res, err = svc.Counts("radio-t", []string{"https://radio-t.com", "https://radio-t.com/2", "blah"})
	assert.NoError(t, err)
	assert.Equal(t, []store.PostInfo{
		{URL: "https://radio-t.com", Count: 2},
		{URL: "https://radio-t.com/2", Count: 1},
		{URL: "blah", Count: 0},
	}, res)

	svc.Engine = &engine.InterfaceMock{CountFunc: func(req engine.FindRequest) (int, error) {
		if req.Locator.URL == "https://radio-t.com" {
			return 0, errors.New("store is down")
		}
		return b.Count(req)
	}}
	res, err = svc.Counts("radio-t", []string{"https://radio-t.com", "https://radio-t.com/2"})
	assert.EqualError(t, err, "can't count comments of https://radio-t.com: store is down")
	assert.Equal(t, []store.PostInfo{{URL: "https://radio-t.com/2", Count: 1}}, res)

	unknownSite := &engine.InterfaceMock{CountFunc: b.Count}
	svc.Engine = unknownSite
	res, err = svc.Counts("no-such-site", []string{"https://radio-t.com", "https://radio-t.com/2"})
	require.ErrorIs(t, err, engine.ErrSiteNotFound)
	assert.Equal(t, []store.PostInfo{}, res)
	assert.Len(t, unknownSite.CountCalls(), 1, "the other posts of an unknown site are not looked up")
}

func TestService_IsAdmin(t *testing.T) {
	// two comments for https://radio-t.com
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticStore("secret 123", []string{"radio-t"}, []string{"user2"}, "user@email.com")}

	assert.False(t, b.IsAdmin("radio-t", "user1"))
	assert.True(t, b.IsAdmin("radio-t", "user2"))
	assert.False(t, b.IsAdmin("radio-t-bad", "user1"))
}

func TestService_AdminForSite(t *testing.T) {
	// admins differ per site, so the token's site alone does not decide
	as := &admin.StoreMock{AdminsFunc: func(siteID string) ([]string, error) {
		if siteID == "site-a" {
			return []string{"adm-a"}, nil
		}
		return []string{"adm-b"}, nil
	}}
	b := DataStore{AdminStore: as}

	t.Run("non-admin is never an admin", func(t *testing.T) {
		assert.False(t, b.AdminForSite("site-a", store.User{ID: "adm-a"}))
		assert.False(t, b.AdminForSite("site-a", store.User{ID: "adm-a", SiteID: "site-a"}))
		assert.Empty(t, as.AdminsCalls(), "the token's flag is not widened by the store")
	})

	t.Run("basic-auth admin is admin of every site", func(t *testing.T) {
		user := store.User{ID: "admin", Admin: true}
		assert.True(t, b.AdminForSite("site-a", user))
		assert.True(t, b.AdminForSite("site-b", user))
		assert.Empty(t, as.AdminsCalls(), "no lookup for a user without a site")
	})

	t.Run("admin of the token's site", func(t *testing.T) {
		user := store.User{ID: "adm-a", Admin: true, SiteID: "site-a"}
		assert.True(t, b.AdminForSite("site-a", user))
		assert.Empty(t, as.AdminsCalls(), "the token's own site needs no lookup")
	})

	t.Run("cross-site admin is decided by the admin store", func(t *testing.T) {
		user := store.User{ID: "adm-a", Admin: true, SiteID: "site-a"}
		assert.False(t, b.AdminForSite("site-b", user), "listed for site-a only")
		assert.True(t, b.AdminForSite("site-a", user))
		require.Len(t, as.AdminsCalls(), 1)
		assert.Equal(t, "site-b", as.AdminsCalls()[0].SiteID)
	})

	t.Run("admin store error is not an admin", func(t *testing.T) {
		failing := DataStore{AdminStore: &admin.StoreMock{
			AdminsFunc: func(string) ([]string, error) { return nil, errors.New("rpc failed") },
		}}
		assert.False(t, failing.AdminForSite("site-b", store.User{ID: "adm-a", Admin: true, SiteID: "site-a"}))
	})
}

func TestService_HasReplies(t *testing.T) {
	// two comments for https://radio-t.com, no reply
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: fixtureEditWindow,
		AdminStore: admin.NewStaticStore("secret 123", []string{"radio-t"}, []string{"user2"}, "user@email.com")}
	defer b.Close()

	comment := store.Comment{
		ID:        "id-1",
		Text:      `some text, <a href="http://radio-t.com">link</a>`,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "user1", Name: "user name"},
	}
	assert.False(t, b.HasReplies(comment))

	reply := store.Comment{
		ID:        "c-1",
		ParentID:  "id-1",
		Text:      "some text",
		Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "user2", Name: "user name 2"},
	}
	_, err := b.Create(reply)
	assert.NoError(t, err)
	assert.True(t, b.HasReplies(comment))

	// deletion of the parent comment shouldn't work as the comment has replies
	_, err = b.EditComment(reply.Locator, comment.ID, EditRequest{Orig: comment.ID, Delete: true, Summary: "user deletes the comment"})
	assert.EqualError(t, err, "parent comment with reply can't be edited, "+comment.ID)

	// should not report replies after deletion of the child
	err = b.Delete(reply.Locator, reply.ID, store.HardDelete)
	assert.NoError(t, err)
	assert.False(t, b.HasReplies(comment))

	// recreate reply with the new ID
	reply.ID = "c-2"
	_, err = b.Create(reply)
	assert.NoError(t, err)
	assert.True(t, b.HasReplies(comment))

	// should not report replies after deletion of the child using Edit mechanism
	_, err = b.EditComment(reply.Locator, reply.ID, EditRequest{Orig: reply.ID, Delete: true, Summary: "user deletes the comment"})
	assert.NoError(t, err)
	assert.False(t, b.HasReplies(comment))
}

func TestService_HasRepliesAfterManyLaterComments(t *testing.T) {
	// the reply check must see a reply however many comments the site got after it on other posts
	eng, err := engine.NewBoltDB(bolt.Options{NoSync: true}, engine.BoltSite{FileName: path.Join(t.TempDir(), "test.db"), SiteID: "radio-t"})
	require.NoError(t, err)
	b := DataStore{Engine: eng, EditDuration: fixtureEditWindow,
		AdminStore: admin.NewStaticStore("secret 123", []string{"radio-t"}, []string{"user2"}, "user@email.com")}
	defer func() { assert.NoError(t, b.Close()) }()

	ts := time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC)
	post := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	_, err = eng.Create(store.Comment{ID: "id-1", Text: `some text, <a href="http://radio-t.com">link</a>`, Timestamp: ts,
		Locator: post, User: store.User{ID: "user1", Name: "user name"}})
	require.NoError(t, err)
	_, err = eng.Create(store.Comment{ID: "reply-1", ParentID: "id-1", Text: "reply", Timestamp: ts.Add(time.Minute),
		Locator: post, User: store.User{ID: "user2", Name: "user name 2"}})
	require.NoError(t, err)

	// more later comments on another post than the engine returns as the site's last comments
	other := store.Locator{URL: "https://radio-t.com/other", SiteID: "radio-t"}
	for i := range 1001 {
		c := store.Comment{ID: fmt.Sprintf("other-%d", i), Text: "text", Timestamp: ts.Add(time.Hour + time.Duration(i)*time.Second),
			Locator: other, User: store.User{ID: "user3", Name: "user name 3"}}
		_, err = eng.Create(c)
		require.NoError(t, err)
	}

	parent, err := eng.Get(engine.GetRequest{Locator: post, CommentID: "id-1"})
	require.NoError(t, err)
	assert.True(t, b.HasReplies(parent), "the reply to id-1 is on its post")

	// the author of id-1 can neither delete nor edit it while it has a reply
	_, err = b.EditComment(post, "id-1", EditRequest{Delete: true})
	require.EqualError(t, err, "parent comment with reply can't be edited, id-1")
	_, err = b.EditComment(post, "id-1", EditRequest{Text: "new text", Orig: "new text"})
	require.EqualError(t, err, "parent comment with reply can't be edited, id-1")
	parent, err = eng.Get(engine.GetRequest{Locator: post, CommentID: "id-1"})
	require.NoError(t, err)
	assert.False(t, parent.Deleted)
	assert.Equal(t, `some text, <a href="http://radio-t.com">link</a>`, parent.Text)
}

func TestService_HasRepliesAfterUserDelete(t *testing.T) {
	// deleting the author of the only reply leaves the parent without replies straight away
	for name, mode := range map[string]store.DeleteMode{"soft": store.SoftDelete, "hard": store.HardDelete} {
		t.Run(name, func(t *testing.T) {
			eng := prepStoreEngine(t)
			b := DataStore{Engine: eng, EditDuration: fixtureEditWindow,
				AdminStore: admin.NewStaticStore("secret 123", []string{"radio-t"}, []string{"user2"}, "user@email.com")}
			defer b.Close()

			post := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
			_, err := b.Create(store.Comment{ID: "reply-1", ParentID: "id-1", Text: "reply", Locator: post,
				User: store.User{ID: "user2", Name: "user name 2"}})
			require.NoError(t, err)
			parent, err := eng.Get(engine.GetRequest{Locator: post, CommentID: "id-1"})
			require.NoError(t, err)
			require.True(t, b.HasReplies(parent))

			require.NoError(t, b.DeleteUser("radio-t", "user2", mode))
			assert.False(t, b.HasReplies(parent), "the only reply is deleted with its author")
			_, err = b.EditComment(post, "id-1", EditRequest{Delete: true})
			require.NoError(t, err, "the author can delete a comment that has no replies left")
		})
	}
}

func TestService_UserReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// two comments for https://radio-t.com, no reply
		eng := prepStoreEngine(t)
		b := DataStore{Engine: eng,
			AdminStore: admin.NewStaticStore("secret 123", nil, []string{"user2"}, "user@email.com")}

		c1 := store.Comment{
			ID:      "comment-id-1",
			Text:    "test 123",
			Locator: store.Locator{URL: "https://radio-t.com/blah10", SiteID: "radio-t"},
			User:    store.User{ID: "u1", Name: "developer one u1"},
		}
		c2 := store.Comment{
			ID:       "comment-id-2",
			ParentID: "comment-id-1",
			Text:     "xyz test",
			Locator:  store.Locator{URL: "https://radio-t.com/blah10", SiteID: "radio-t"},
			User:     store.User{ID: "u2", Name: "developer one u2"},
		}
		c3 := store.Comment{
			ID:       "comment-id-3",
			ParentID: "comment-id-1",
			Text:     "xyz test",
			Locator:  store.Locator{URL: "https://radio-t.com/blah10", SiteID: "radio-t"},
			User:     store.User{ID: "u2", Name: "developer one u3"},
		}
		c4 := store.Comment{
			ID:       "comment-id-4",
			ParentID: "",
			Text:     "xyz test",
			Locator:  store.Locator{URL: "https://radio-t.com/blah10", SiteID: "radio-t"},
			User:     store.User{ID: "u4", Name: "developer one u4"},
		}
		c5 := store.Comment{
			ID:       "comment-id-5",
			ParentID: "comment-id-1",
			Text:     "xyz test",
			Locator:  store.Locator{URL: "https://radio-t.com/blah10", SiteID: "radio-t"},
			User:     store.User{ID: "u2", Name: "developer one u2"},
		}

		// small sleeps give each Create a unique nanosecond timestamp under synctest's fake clock,
		// since Bolt keys the "last" bucket by comment timestamp
		_, err := b.Create(c1)
		require.NoError(t, err)
		time.Sleep(time.Nanosecond)
		_, err = b.Create(c2)
		require.NoError(t, err)
		time.Sleep(time.Nanosecond)
		_, err = b.Create(c3)
		require.NoError(t, err)
		time.Sleep(time.Nanosecond)
		_, err = b.Create(c4)
		require.NoError(t, err)

		time.Sleep(100 * time.Millisecond)
		_, err = b.Create(c5)
		require.NoError(t, err)

		cc, u, err := b.UserReplies("radio-t", "u1", 10, time.Hour)
		assert.NoError(t, err)
		require.Equal(t, 3, len(cc), "3 replies to u1")
		assert.Equal(t, "developer one u1", u)

		// advance fake clock so c2 and c3 (created 100ms before c5) age past the 299ms window,
		// leaving only c5 as a recent reply
		time.Sleep(200 * time.Millisecond)
		cc, u, err = b.UserReplies("radio-t", "u1", 10, time.Millisecond*299)
		require.NoError(t, err)
		require.Equal(t, "developer one u1", u)
		require.Equal(t, 1, len(cc), "1 reply to u1 in the last 299ms")

		cc, u, err = b.UserReplies("radio-t", "u2", 10, time.Hour)
		assert.NoError(t, err)
		assert.Equal(t, 0, len(cc), "0 replies to u2")
		assert.Equal(t, "developer one u2", u)

		cc, u, err = b.UserReplies("radio-t", "uxxx", 10, time.Hour)
		assert.NoError(t, err)
		assert.Equal(t, 0, len(cc), "0 replies to uxxx")
		assert.Equal(t, "", u)

		// with u1's only comment deleted, the name comes from the replied-to comment, which keeps it
		require.NoError(t, b.Delete(c1.Locator, c1.ID, store.SoftDelete))
		cc, u, err = b.UserReplies("radio-t", "u1", 10, time.Hour)
		require.NoError(t, err)
		assert.Equal(t, 3, len(cc), "replies to a deleted comment are still listed")
		assert.Equal(t, "developer one u1", u)
	})
}

func TestService_UserRepliesLimit(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticStore("secret 123", nil, []string{}, "user@email.com")}

	loc := store.Locator{URL: "https://radio-t.com/limit", SiteID: "radio-t"}
	base := time.Now().Add(-time.Hour)
	_, err := eng.Create(store.Comment{ID: "parent", Locator: loc, Timestamp: base, User: store.User{ID: "u1", Name: "user one"}})
	require.NoError(t, err)
	for i := 1; i <= 3; i++ {
		_, err = eng.Create(store.Comment{ID: fmt.Sprintf("reply-%d", i), ParentID: "parent", Locator: loc,
			Timestamp: base.Add(time.Duration(i) * time.Second), User: store.User{ID: "u2", Name: "user two"}})
		require.NoError(t, err)
	}

	cc, _, err := b.UserReplies("radio-t", "u1", 2, 24*time.Hour)
	require.NoError(t, err)
	require.Len(t, cc, 2, "no more replies than the limit")
	assert.Equal(t, "reply-3", cc[0].ID, "newest first")
	assert.Equal(t, "reply-2", cc[1].ID)
}

func TestService_UserRepliesSkipsOrphanReply(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticStore("secret 123", nil, []string{}, "user@email.com")}

	loc := store.Locator{URL: "https://radio-t.com/orphan", SiteID: "radio-t"}
	base := time.Now().Add(-time.Hour)
	_, err := eng.Create(store.Comment{ID: "parent", Locator: loc, Timestamp: base, User: store.User{ID: "u1", Name: "user one"}})
	require.NoError(t, err)
	_, err = eng.Create(store.Comment{ID: "reply", ParentID: "parent", Locator: loc, Timestamp: base.Add(time.Second),
		User: store.User{ID: "u2", Name: "user two"}})
	require.NoError(t, err)
	// a later reply by another user to a comment that is not in the store
	_, err = eng.Create(store.Comment{ID: "orphan", ParentID: "missing", Locator: loc, Timestamp: base.Add(2 * time.Second),
		User: store.User{ID: "u3", Name: "user three"}})
	require.NoError(t, err)

	cc, u, err := b.UserReplies("radio-t", "u1", 10, 24*time.Hour)
	require.NoError(t, err, "a reply to a missing comment does not fail the replies of another user")
	assert.Equal(t, "user one", u)
	require.Len(t, cc, 1)
	assert.Equal(t, "reply", cc[0].ID)

	// more replies to missing comments on the same post cost one read of the post, not one each
	for i := range 3 {
		_, err = eng.Create(store.Comment{ID: "orphan" + strconv.Itoa(i), ParentID: "missing" + strconv.Itoa(i), Locator: loc,
			Timestamp: base.Add(time.Duration(3+i) * time.Second), User: store.User{ID: "u3", Name: "user three"}})
		require.NoError(t, err)
	}
	counted := &failingReads{Interface: eng}
	b.Engine = counted
	cc, _, err = b.UserReplies("radio-t", "u1", 10, 24*time.Hour)
	require.NoError(t, err)
	require.Len(t, cc, 1)
	assert.Equal(t, 1, counted.postReads, "the post is read once for all its replies to missing comments")

	// a parent that can't be told missing because the post can't be read still fails the call
	b.Engine = &failingReads{Interface: eng, post: true}
	_, _, err = b.UserReplies("radio-t", "u1", 10, 24*time.Hour)
	require.Error(t, err, "a store error while checking the parent is returned")
	assert.Contains(t, err.Error(), "can't get parent comment")

	// a parent that is in the post but can't be read fails the call too
	b.Engine = &failingReads{Interface: eng, get: true}
	_, _, err = b.UserReplies("radio-t", "u1", 10, 24*time.Hour)
	require.Error(t, err, "a store error while reading an existing parent is returned")
	assert.Contains(t, err.Error(), "can't get parent comment")
}

// failingReads fails reads of single comments (get) or of a post's comments (post), and counts the latter
type failingReads struct {
	engine.Interface
	get, post bool
	postReads int // reads of a post's comments
}

func (f *failingReads) Get(req engine.GetRequest) (store.Comment, error) {
	if f.get {
		return store.Comment{}, errors.New("read failed")
	}
	return f.Interface.Get(req)
}

func (f *failingReads) Find(req engine.FindRequest) ([]store.Comment, error) {
	if req.Locator.URL != "" {
		f.postReads++
		if f.post {
			return nil, errors.New("read failed")
		}
	}
	return f.Interface.Find(req)
}

func TestService_UserRepliesBackslashInURL(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticStore("secret 123", nil, []string{}, "user@email.com")}

	// the url is sanitized on create and again on every read, both passes give the same url
	loc := store.Locator{URL: `https://radio-t.com/backslash?ref=\`, SiteID: "radio-t"}
	base := time.Now().Add(-time.Hour)
	_, err := b.Create(store.Comment{ID: "parent", Text: "test 123", Locator: loc, Timestamp: base,
		User: store.User{ID: "u1", Name: "user one"}})
	require.NoError(t, err)
	_, err = b.Create(store.Comment{ID: "reply", ParentID: "parent", Text: "xyz test", Locator: loc,
		Timestamp: base.Add(time.Second), User: store.User{ID: "u2", Name: "user two"}})
	require.NoError(t, err)

	last, err := b.Last("radio-t", 1, time.Time{}, store.User{})
	require.NoError(t, err)
	require.Len(t, last, 1)
	assert.Equal(t, loc, last[0].Locator, "the reported locator is the stored one")
	_, err = b.Get(last[0].Locator, last[0].ID, store.User{})
	require.NoError(t, err, "the comment is found by its reported locator")

	cc, u, err := b.UserReplies("radio-t", "u1", 10, 24*time.Hour)
	require.NoError(t, err)
	require.Len(t, cc, 1)
	assert.Equal(t, "reply", cc[0].ID)
	assert.Equal(t, "user one", u)

	cc, _, err = b.UserReplies("radio-t", "uxxx", 10, 24*time.Hour)
	require.NoError(t, err, "the reply does not fail the replies of another user")
	assert.Empty(t, cc)
}

func TestService_UserRepliesBackslashInStoredURL(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticStore("secret 123", nil, []string{}, "user@email.com")}

	// older versions stored a url with a single backslash in the query with the backslash doubled, and a reply
	// sent with that url was stored with it doubled again, in another post than its parent
	stored := store.Locator{URL: `https://radio-t.com/backslash?ref=\\`, SiteID: "radio-t"}
	other := store.Locator{URL: `https://radio-t.com/backslash?ref=\\\\`, SiteID: "radio-t"}
	base := time.Now().Add(-time.Hour)
	_, err := eng.Create(store.Comment{ID: "parent", Locator: stored, Timestamp: base, User: store.User{ID: "u1", Name: "user one"}})
	require.NoError(t, err)
	_, err = eng.Create(store.Comment{ID: "reply", ParentID: "parent", Locator: stored, Timestamp: base.Add(time.Second),
		User: store.User{ID: "u2", Name: "user two"}})
	require.NoError(t, err)
	_, err = eng.Create(store.Comment{ID: "elsewhere", ParentID: "parent", Locator: other, Timestamp: base.Add(2 * time.Second),
		User: store.User{ID: "u3", Name: "user three"}})
	require.NoError(t, err)

	last, err := b.Last("radio-t", 2, time.Time{}, store.User{})
	require.NoError(t, err)
	require.Len(t, last, 2)
	assert.Equal(t, other, last[0].Locator, "a stored url is reported as stored")
	assert.Equal(t, stored, last[1].Locator, "a stored url is reported as stored")

	cc, u, err := b.UserReplies("radio-t", "u1", 10, 24*time.Hour)
	require.NoError(t, err, "a reply stored apart from its parent does not fail the feed")
	assert.Equal(t, "user one", u)
	require.Len(t, cc, 1, "the reply stored apart from its parent is skipped")
	assert.Equal(t, "reply", cc[0].ID)
}

func TestService_Find(t *testing.T) {
	// two comments for https://radio-t.com, no reply
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticStore("secret 123", nil, []string{"user2"}, "user@email.com")}

	res, err := b.Find(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "time", store.User{})
	require.NoError(t, err)
	assert.Equal(t, 2, len(res))

	// add one more for https://radio-t.com/2
	comment := store.Comment{
		ID:        "123456",
		Text:      `some text, <a href="http://radio-t.com">link</a>`,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "user1", Name: "user name"},
		Score:     1,
		Votes:     map[string]bool{"id-1": true, "id-2": true, "123456": false},
		PostTitle: `some title, <a href="http://radio-t.com">link</a>`,
	}
	_, err = b.Engine.Create(comment) // create directly with engine, doesn't set Controversy
	assert.NoError(t, err)

	// make sure Controversy altered
	res, err = b.Find(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "-controversy", store.User{})
	require.NoError(t, err)
	require.Equal(t, 3, len(res))
	assert.Equal(t, "123456", res[0].ID)
	assert.InDelta(t, 1.73, res[0].Controversy, 0.01)
	assert.Equal(t, "id-1", res[1].ID)
	assert.InDelta(t, 0, res[1].Controversy, 0.01)

	// make sure title sanitized
	assert.Equal(t, "some title, link", res[0].PostTitle)
}

func TestService_FindSince(t *testing.T) {
	// two comments for https://radio-t.com, no reply
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticStore("secret 123", nil, []string{"user2"}, "user@email.com")}

	res, err := b.FindSince(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "time", store.User{}, time.Time{})
	require.NoError(t, err)
	require.Equal(t, 2, len(res))
	assert.Equal(t, "id-1", res[0].ID)

	res, err = b.FindSince(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "time", store.User{},
		time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC))
	require.NoError(t, err)
	require.Equal(t, 1, len(res))
	assert.Equal(t, "id-2", res[0].ID)
}

func TestService_Info(t *testing.T) {
	// two comments for https://radio-t.com, no reply
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticStore("secret 123", nil, []string{"user2"}, "user@email.com")}

	// add one more comment for another URL to test site-wide Info request
	comment := store.Comment{
		ID:        "123456xyz",
		Text:      `some text, <a href="http://radio-t.com">link</a>`,
		Timestamp: time.Date(2018, 12, 20, 15, 18, 22, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com/another", SiteID: "radio-t"},
		User:      store.User{ID: "user2", Name: "user name"},
	}
	_, err := b.Create(comment)
	require.NoError(t, err)

	// get non-existing URL info
	info, err := b.Info(store.Locator{URL: "bad", SiteID: "radio-t"}, 0)
	assert.Error(t, err)
	assert.Empty(t, info)

	// get non-existing site info
	info, err = b.Info(store.Locator{SiteID: "bad"}, 0)
	assert.Error(t, err)
	assert.Empty(t, info)

	// test two initially created comments and store first comment FirstTS
	info, err = b.Info(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, 0)
	require.NoError(t, err)
	assert.Equal(t, "https://radio-t.com", info.URL)
	assert.Equal(t, 2, info.Count)
	assert.False(t, info.ReadOnly)
	assert.True(t, info.LastTS.After(info.FirstTS))
	firstTS := info.FirstTS

	info, err = b.Info(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, 1)
	require.NoError(t, err)
	assert.Equal(t, "https://radio-t.com", info.URL)
	assert.True(t, info.ReadOnly)

	// get last created comment LastTS
	info, err = b.Info(store.Locator{URL: "https://radio-t.com/another", SiteID: "radio-t"}, 0)
	require.NoError(t, err)
	lastTS := info.LastTS

	// site-level request
	info, err = b.Info(store.Locator{SiteID: "radio-t"}, 1)
	require.NoError(t, err)
	assert.Equal(t, 3, info.Count)
	assert.Empty(t, info.URL, "site-level request should not set URL")
	assert.False(t, info.ReadOnly, "site-level request should not set ReadOnly")
	assert.Equal(t, firstTS, info.FirstTS, "site-level request should have FirstTS from the first post")
	assert.Equal(t, lastTS, info.LastTS, "site-level request should have LastTS from the last post")
}

func TestService_InfoSiteSkipsPostsWithoutTimes(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
	defer b.Close()

	siteInfo, err := b.Info(store.Locator{SiteID: "radio-t"}, 0)
	require.NoError(t, err)
	_, err = b.Create(store.Comment{Text: "held", PendingApproval: true, Timestamp: time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC),
		Locator: store.Locator{URL: "https://radio-a.com/held-only", SiteID: "radio-t"}, User: store.User{ID: "u1", Name: "u1"}})
	require.NoError(t, err)

	info, err := b.Info(store.Locator{SiteID: "radio-t"}, 0)
	require.NoError(t, err)
	assert.Equal(t, siteInfo.FirstTS, info.FirstTS)
	assert.Equal(t, siteInfo.LastTS, info.LastTS)
}

func TestService_Delete(t *testing.T) {
	// two comments for https://radio-t.com, no reply
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticStore("secret 123", nil, []string{"user2"}, "user@email.com")}

	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	require.Equal(t, 2, len(res))
	assert.NoError(t, err)

	err = b.Delete(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID, store.SoftDelete)
	assert.NoError(t, err)

	res, err = b.Last("radio-t", 0, time.Time{}, store.User{})
	assert.Equal(t, 1, len(res), "one left")
	assert.NoError(t, err)
}

// DeleteUser removes all comments from user
func TestService_DeleteUser(t *testing.T) {
	// two comments for https://radio-t.com, no reply
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticStore("secret 123", nil, []string{"user2"}, "user@email.com")}

	// add one more for user2
	comment := store.Comment{
		ID:        "123456xyz",
		Text:      `some text, <a href="http://radio-t.com">link</a>`,
		Timestamp: time.Date(2018, 12, 20, 15, 18, 22, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com/2", SiteID: "radio-t"},
		User:      store.User{ID: "user2", Name: "user name"},
	}
	_, err := b.Create(comment)
	assert.NoError(t, err)

	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	assert.Equal(t, 3, len(res), "3 comments initially, for 2 diff users and 2 posts")
	assert.NoError(t, err)

	err = b.DeleteUser("radio-t", "user1", store.HardDelete)
	assert.NoError(t, err)

	res, err = b.Last("radio-t", 0, time.Time{}, store.User{})
	require.Equal(t, 1, len(res), "only one comment left for user2")
	assert.NoError(t, err)
	assert.Equal(t, "user2", res[0].User.ID)
}

func Benchmark_ServiceCreate(b *testing.B) {
	dbFile := path.Join(b.TempDir(), "test-remark42.db")

	boltStore, err := engine.NewBoltDB(bolt.Options{NoSync: true}, engine.BoltSite{FileName: dbFile, SiteID: "radio-t"})
	svc := DataStore{Engine: boltStore, EditDuration: 50 * time.Millisecond, AdminStore: admin.NewStaticKeyStore("secret 123")}
	require.NoError(b, err)
	defer func() { assert.NoError(b, svc.Close()) }()

	for i := 0; i < b.N; i++ {
		comment := store.Comment{
			ID:        "id-" + strconv.Itoa(i),
			Text:      `some text, <a href="http://radio-t.com">link</a>`,
			Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
			Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:      store.User{ID: "user1", Name: "user name"},
		}
		_, err = svc.Create(comment)
		require.NoError(b, err)
	}
}

func TestService_DoubleClose_Bolt(t *testing.T) {
	dbFile := path.Join(t.TempDir(), "test-remark42.db")

	boltStore, err := engine.NewBoltDB(bolt.Options{NoSync: true}, engine.BoltSite{FileName: dbFile, SiteID: "radio-t"})
	svc := DataStore{Engine: boltStore, EditDuration: 50 * time.Millisecond, AdminStore: admin.NewStaticKeyStore("secret 123")}
	require.NoError(t, err)
	assert.NoError(t, boltStore.Close())
	assert.NoError(t, boltStore.Close(), "second call should not result in panic or errors")
	assert.NoError(t, svc.Close())
	assert.NoError(t, svc.Close(), "second call should not result in panic or errors")
}

func TestService_DoubleClose_Static(t *testing.T) {
	ks := admin.NewStaticKeyStore("secret 123")
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: ks,
		TitleExtractor: NewTitleExtractor(http.Client{Timeout: 5 * time.Second}, []string{})}
	assert.NoError(t, b.Close())
	// second call should not result in panic or errors
	assert.NoError(t, b.Close())
}

func TestService_ApproveComments(t *testing.T) {
	c1 := store.Comment{
		ID:              "id-1",
		Text:            `some text, <a href="http://radio-t.com">link</a>`,
		Timestamp:       time.Date(2017, 12, 20, 15, 18, 22, 0, time.Local),
		Locator:         store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:            store.User{ID: "user1", Name: "user name"},
		PendingApproval: false,
	}
	c2 := store.Comment{
		ID:              "id-2",
		Text:            `some text, <a href="http://radio-t.com">link</a>`,
		Timestamp:       time.Date(2017, 12, 20, 15, 25, 22, 0, time.Local),
		Locator:         store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:            store.User{ID: "user1", Name: "user name"},
		PendingApproval: false,
	}
	c3 := store.Comment{
		ID:              "id-3",
		Text:            `some text, <a href="http://radio-t.com">link</a>`,
		Timestamp:       time.Date(2017, 12, 20, 15, 28, 22, 0, time.Local),
		Locator:         store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:            store.User{ID: "user1", Name: "user name"},
		PendingApproval: false,
	}
	engineMock := engine.InterfaceMock{
		// Get single comment by id so that I can grab the user
		GetFunc: func(engine.GetRequest) (store.Comment, error) {
			return c1, nil
		},
		// Grab all user messages
		FindFunc: func(engine.FindRequest) ([]store.Comment, error) {
			return []store.Comment{c1, c2, c3}, nil
		},
		// update those comments
		UpdateFunc: func(_ store.Comment) error {
			return nil
		},
		FlagFunc: func(engine.FlagRequest) (bool, error) {
			return false, nil
		},
	}
	svc := DataStore{Engine: &engineMock}
	c, released, err := svc.ApproveComments(store.Locator{URL: "myURl", SiteID: "myId"}, "id-1", true, true)
	assert.NoError(t, err)
	assert.Equal(t, true, !c.PendingApproval)
	assert.Empty(t, released, "the comment was approved already, so nobody is released")
}

// fixtureEditWindow is an edit window long enough for the comments prepStoreEngine stores, posted in 2017
const fixtureEditWindow = 100 * 365 * 24 * time.Hour

// makes new boltdb, put two records
func prepStoreEngine(t *testing.T) engine.Interface {
	testDB := path.Join(t.TempDir(), "test.db")

	st := time.Now()
	boltStore, err := engine.NewBoltDB(bolt.Options{NoSync: true}, engine.BoltSite{FileName: testDB, SiteID: "radio-t"})
	assert.NoError(t, err)

	comment := store.Comment{
		ID:        "id-1",
		Text:      `some text, <a href="http://radio-t.com">link</a>`,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "user1", Name: "user name"},
	}
	_, err = boltStore.Create(comment)
	assert.NoError(t, err)

	comment = store.Comment{
		ID:        "id-2",
		Text:      "some text2",
		Timestamp: time.Date(2017, 12, 20, 15, 18, 23, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "user1", Name: "user name"},
	}
	_, err = boltStore.Create(comment)
	assert.NoError(t, err)
	t.Logf("prepared store engine in %v", time.Since(st))
	t.Cleanup(func() { assert.NoError(t, boltStore.Close()) })
	return boltStore
}

func getReq(locator store.Locator, commentID string) engine.GetRequest {
	return engine.GetRequest{
		Locator:   locator,
		CommentID: commentID,
	}
}

// an approval or a rejection leaves a deleted comment as it is, whether it was held or published when deleted
func TestService_ApproveCommentsDeleted(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(fmt.Sprintf("held before the delete %v", held), func(t *testing.T) {
			eng := prepStoreEngine(t)
			svc := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
			locator := store.Locator{URL: "https://radio-t.com/deleted", SiteID: "radio-t"}
			id, err := svc.Create(store.Comment{Text: "text", Locator: locator, PendingApproval: held,
				User: store.User{ID: "user1", Name: "user name"}})
			require.NoError(t, err)
			require.NoError(t, svc.Delete(locator, id, store.SoftDelete))
			deleted, err := eng.Get(getReq(locator, id))
			require.NoError(t, err)

			for _, approve := range []bool{false, true} {
				c, released, e := svc.ApproveComments(locator, id, approve, true)
				require.NoError(t, e, "approve %v", approve)
				assert.True(t, c.Deleted)
				assert.Empty(t, released, "approve %v releases nothing", approve)
				res, e := eng.Get(getReq(locator, id))
				require.NoError(t, e)
				assert.Equal(t, deleted, res, "approve %v leaves the deleted comment as it was", approve)
			}
		})
	}
}

func TestService_ApproveCommentsReleased(t *testing.T) {
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	user := store.User{ID: "user1", Name: "user name"}
	stored := map[string]store.Comment{
		"id-1": {ID: "id-1", Locator: locator, User: user, PendingApproval: true},
		"id-2": {ID: "id-2", Locator: locator, User: user, PendingApproval: true},
		"id-3": {ID: "id-3", Locator: locator, User: user},
	}
	order := []string{"id-1", "id-2", "id-3"}

	eng := &engine.InterfaceMock{
		GetFunc: func(req engine.GetRequest) (store.Comment, error) { return stored[req.CommentID], nil },
		FindFunc: func(engine.FindRequest) ([]store.Comment, error) {
			res := make([]store.Comment, 0, len(order))
			for _, id := range order {
				res = append(res, stored[id])
			}
			return res, nil
		},
		UpdateFunc: func(c store.Comment) error {
			stored[c.ID] = c
			return nil
		},
		FlagFunc: func(engine.FlagRequest) (bool, error) { return false, nil },
	}
	svc := DataStore{Engine: eng}

	// a repeated approval of an already approved comment releases nothing and so sends nothing
	_, released, err := svc.ApproveComments(locator, "id-3", true, false)
	require.NoError(t, err)
	assert.Empty(t, released)

	comment, released, err := svc.ApproveComments(locator, "id-1", true, false)
	require.NoError(t, err)
	assert.False(t, comment.PendingApproval)
	require.Len(t, released, 1, "the comment that changed is released")
	assert.Equal(t, "id-1", released[0].ID)

	// "first" mode releases every other held comment of the user, so each one is announced
	stored["id-1"] = store.Comment{ID: "id-1", Locator: locator, User: user, PendingApproval: true}
	_, released, err = svc.ApproveComments(locator, "id-1", true, true)
	require.NoError(t, err)
	require.Len(t, released, 2)
	assert.Equal(t, []string{"id-1", "id-2"}, []string{released[0].ID, released[1].ID},
		"an approved comment is not released again")

	// a repeated approval in "first" mode releases nothing, so it does not undo the rejection of another comment
	stored["id-2"] = store.Comment{ID: "id-2", Locator: locator, User: user, PendingApproval: true}
	_, released, err = svc.ApproveComments(locator, "id-1", true, true)
	require.NoError(t, err)
	assert.Empty(t, released)
	assert.True(t, stored["id-2"].PendingApproval, "the rejected comment stays held")

	// a rejection releases nothing
	stored["id-2"] = store.Comment{ID: "id-2", Locator: locator, User: user, PendingApproval: true}
	_, released, err = svc.ApproveComments(locator, "id-2", false, false)
	require.NoError(t, err)
	assert.Empty(t, released)
}

// a release in "first" mode goes through the author's whole history, past the 500 newest comments a single read
// of a user's comments returns
func TestService_ApproveCommentsReleasesWholeHistory(t *testing.T) {
	eng := prepStoreEngine(t)
	svc := DataStore{Engine: eng}
	locator := store.Locator{URL: "https://radio-t.com/history", SiteID: "radio-t"}
	user := store.User{ID: "prolific", Name: "prolific user"}
	start := time.Now().Add(-time.Hour)
	_, err := eng.Create(store.Comment{ID: "oldest-held", Text: "held long ago", Timestamp: start, Locator: locator,
		User: user, PendingApproval: true})
	require.NoError(t, err)
	for i := 1; i <= 500; i++ {
		_, err = eng.Create(store.Comment{ID: fmt.Sprintf("approved-%d", i), Text: "approved", Locator: locator, User: user,
			Timestamp: start.Add(time.Duration(i) * time.Second)})
		require.NoError(t, err)
	}
	_, err = eng.Create(store.Comment{ID: "newest-held", Text: "held now", Timestamp: start.Add(time.Hour), Locator: locator,
		User: user, PendingApproval: true})
	require.NoError(t, err)

	_, released, err := svc.ApproveComments(locator, "newest-held", true, true)
	require.NoError(t, err)
	ids := make([]string, 0, len(released))
	for _, c := range released {
		ids = append(ids, c.ID)
	}
	assert.Equal(t, []string{"newest-held", "oldest-held"}, ids, "the held comment older than 500 others is released")
}

// a release in "first" mode that fails part-way returns the comments it released before the failure, as they stay
// released and their readers have to be told
func TestService_ApproveCommentsFailedReleaseReturnsReleased(t *testing.T) {
	boltEng := prepStoreEngine(t)
	eng := &failingUpdateEngine{Interface: boltEng, failID: "held-b"}
	svc := DataStore{Engine: eng}
	locator := store.Locator{URL: "https://radio-t.com/partial", SiteID: "radio-t"}
	user := store.User{ID: "user2", Name: "user two"}
	now := time.Now()
	for i, id := range []string{"held-a", "held-b", "target"} { // oldest first, the order the release goes in
		_, err := boltEng.Create(store.Comment{ID: id, Text: id, Timestamp: now.Add(time.Duration(i) * time.Second),
			Locator: locator, User: user, PendingApproval: true})
		require.NoError(t, err)
	}

	_, released, err := svc.ApproveComments(locator, "target", true, true)
	require.Error(t, err)
	ids := make([]string, 0, len(released))
	for _, c := range released {
		ids = append(ids, c.ID)
	}
	assert.Equal(t, []string{"target", "held-a"}, ids, "the comments released before the failure are returned")
}

// failingUpdateEngine fails every Update of the comment failID
type failingUpdateEngine struct {
	engine.Interface
	failID string
}

func (e *failingUpdateEngine) Update(c store.Comment) error {
	if c.ID == e.failID {
		return errors.New("update failed")
	}
	return e.Interface.Update(c)
}

// TestService_ApprovalKeepsConcurrentChanges is TestService_PostLockKeepsConcurrentChanges for approvals, which
// write the whole comment back as well: one change is held between its read and its write, the other is made
// meanwhile, and both have to be stored. In "first" mode the comments an approval releases on other posts are
// written under the locks of their own posts
func TestService_ApprovalKeepsConcurrentChanges(t *testing.T) {
	first := store.Locator{URL: "https://radio-t.com/approve-a", SiteID: "radio-t"}
	second := store.Locator{URL: "https://radio-t.com/approve-b", SiteID: "radio-t"}

	vote := func(loc store.Locator, id string) func(b *DataStore) error {
		return func(b *DataStore) error {
			_, err := b.Vote(VoteReq{Locator: loc, CommentID: id, UserID: "voter", Val: true})
			return err
		}
	}
	edit := func(b *DataStore) error {
		_, err := b.EditComment(first, "held", EditRequest{Text: "edited", Orig: "edited"})
		return err
	}
	pin := func(b *DataStore) error { return b.SetPin(first, "held", true) }
	approve := func(b *DataStore) error { _, _, err := b.ApproveComments(first, "held", true, false); return err }
	approveFirst := func(b *DataStore) error { _, _, err := b.ApproveComments(first, "held", true, true); return err }
	reject := func(b *DataStore) error { _, _, err := b.ApproveComments(first, "approved", false, false); return err }

	approved := func(t *testing.T, c store.Comment) { assert.False(t, c.PendingApproval, "the approval is stored") }
	rejected := func(t *testing.T, c store.Comment) { assert.True(t, c.PendingApproval, "the rejection is stored") }
	voted := func(t *testing.T, c store.Comment) {
		assert.Equal(t, map[string]bool{"voter": true}, c.Votes, "the vote is stored")
		assert.Equal(t, 1, c.Score)
	}
	edited := func(t *testing.T, c store.Comment) { assert.Equal(t, "edited", c.Text, "the edit is stored") }
	pinned := func(t *testing.T, c store.Comment) { assert.True(t, c.Pin, "the pin is stored") }

	tbl := []struct {
		name          string
		first, second func(b *DataStore) error
		holdCall      int32         // the Get to hold, the first one if not set
		post          store.Locator // the post of the comment both change
		id            string
		checks        []func(t *testing.T, c store.Comment)
	}{
		{name: "approval during a vote", first: vote(first, "held"), second: approve, post: first, id: "held",
			checks: []func(*testing.T, store.Comment){approved, voted}},
		{name: "approval during an edit", first: edit, second: approve, post: first, id: "held",
			checks: []func(*testing.T, store.Comment){approved, edited}},
		{name: "approval during a pin", first: pin, second: approve, post: first, id: "held",
			checks: []func(*testing.T, store.Comment){approved, pinned}},
		{name: "rejection during a vote", first: vote(first, "approved"), second: reject, post: first, id: "approved",
			checks: []func(*testing.T, store.Comment){rejected, voted}},
		{name: "vote during an approval", first: approve, second: vote(first, "held"), post: first, id: "held",
			checks: []func(*testing.T, store.Comment){approved, voted}},
		{name: "release in first mode during a vote on another post", first: vote(second, "held-elsewhere"),
			second: approveFirst, post: second, id: "held-elsewhere", checks: []func(*testing.T, store.Comment){approved, voted}},
		{name: "vote on another post during a release in first mode", first: approveFirst, holdCall: 2,
			second: vote(second, "held-elsewhere"), post: second, id: "held-elsewhere",
			checks: []func(*testing.T, store.Comment){approved, voted}},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			eng := prepStoreEngine(t)
			user := store.User{ID: "user1", Name: "user name"}
			now := time.Now()
			for _, c := range []store.Comment{
				{ID: "held", Text: "held", Timestamp: now, Locator: first, User: user, PendingApproval: true},
				{ID: "approved", Text: "approved", Timestamp: now.Add(time.Second), Locator: first, User: user},
				{ID: "held-elsewhere", Text: "held on another post", Timestamp: now.Add(2 * time.Second), Locator: second,
					User: user, PendingApproval: true},
			} {
				_, err := eng.Create(c)
				require.NoError(t, err)
			}
			held := &heldGetEngine{Interface: eng, holdCall: tt.holdCall, reading: make(chan struct{}), release: make(chan struct{})}
			b := DataStore{Engine: held, EditDuration: fixtureEditWindow, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}
			defer b.Close()

			var secondDone atomic.Bool
			firstErr, secondErr := make(chan error, 1), make(chan error, 1)
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(held.release) }) }
			defer release() // a failed wait must not leave the first call held

			go func() { firstErr <- tt.first(&b) }()
			waitHeld(t, held.reading, firstErr, "first change reading the comment")
			go func() {
				secondErr <- tt.second(&b)
				secondDone.Store(true)
			}()

			// with the lock the second change waits for the first one; without it the second one is stored
			// right away and the first then writes over it
			require.Eventually(t, func() bool { return postLockWaited(&b, tt.post.URL) || secondDone.Load() },
				30*time.Second, time.Millisecond, "second change neither waits for the lock nor completes")
			release()
			require.NoError(t, waitReturn(t, firstErr, "first change"))
			require.NoError(t, waitReturn(t, secondErr, "second change"))

			c, err := eng.Get(getReq(tt.post, tt.id))
			require.NoError(t, err)
			for _, check := range tt.checks {
				check(t, c)
			}
			assert.Empty(t, b.scopedLocks.locks, "the locks of the posts are released")
		})
	}
}

// a comment is announced at its first release only: approved, rejected and approved again, it is released again
// without being returned for an announcement, also when a release under first takes it along
func TestService_ApproveCommentsReleasedOnce(t *testing.T) {
	eng := prepStoreEngine(t)
	svc := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
	locator := store.Locator{URL: "https://radio-t.com/once", SiteID: "radio-t"}
	user := store.User{ID: "user-once", Name: "user name"}
	create := func(text string) string {
		id, err := svc.Create(store.Comment{Text: text, Locator: locator, User: user, PendingApproval: true})
		require.NoError(t, err)
		return id
	}
	ids := func(cc []store.Comment) []string {
		res := make([]string, 0, len(cc))
		for _, c := range cc {
			res = append(res, c.ID)
		}
		return res
	}
	approve := func(id string, status, previous bool) []string {
		_, released, err := svc.ApproveComments(locator, id, status, previous)
		require.NoError(t, err)
		return ids(released)
	}

	a := create("a")
	assert.Equal(t, []string{a}, approve(a, true, false), "the first release is announced")
	stored, err := eng.Get(getReq(locator, a))
	require.NoError(t, err)
	assert.True(t, stored.Released, "and recorded")
	assert.Empty(t, approve(a, false, false), "a rejection announces nothing")
	assert.Empty(t, approve(a, true, false), "a second release is not announced")
	stored, err = eng.Get(getReq(locator, a))
	require.NoError(t, err)
	assert.False(t, stored.PendingApproval, "although the comment is released again")

	// under first, a release takes along the author's other held comments, the one released before among them
	assert.Empty(t, approve(a, false, false))
	b := create("b")
	assert.Equal(t, []string{b}, approve(b, true, true), "only the comment never released before is announced")
	stored, err = eng.Get(getReq(locator, a))
	require.NoError(t, err)
	assert.False(t, stored.PendingApproval, "the other one is released along")
}

// a release in "first" mode lists the held comments of the author on every post, which a plain listing
// leaves out, and leaves the held comments of other authors as they are
func TestService_ApproveCommentsReleasedFirst(t *testing.T) {
	eng := prepStoreEngine(t)
	svc := DataStore{Engine: eng}

	first := store.Locator{URL: "https://radio-t.com/blah", SiteID: "radio-t"}
	second := store.Locator{URL: "https://radio-t.com/blah2", SiteID: "radio-t"}
	user := store.User{ID: "user2", Name: "other user"}
	now := time.Now()
	held := store.Comment{ID: "held", Text: "held comment", Timestamp: now, Locator: first,
		User: user, PendingApproval: true}
	heldElsewhere := store.Comment{ID: "held-elsewhere", Text: "held on another post", Timestamp: now.Add(time.Second),
		Locator: second, User: user, PendingApproval: true}
	heldOtherUser := store.Comment{ID: "held-other-user", Text: "held comment of someone else", Timestamp: now.Add(2 * time.Second),
		Locator: second, User: store.User{ID: "user3", Name: "another user"}, PendingApproval: true}
	for _, c := range []store.Comment{held, heldElsewhere, heldOtherUser} {
		_, err := eng.Create(c)
		require.NoError(t, err)
	}

	// another reader's listing of the author's comments leaves the held ones out, wherever they are, while the
	// author's own listing has them
	listed, err := svc.User(first.SiteID, user.ID, 10, 0, store.User{ID: "someone-else"})
	require.NoError(t, err)
	assert.Empty(t, listed, "another reader's listing leaves the held comments out")
	listed, err = svc.User(first.SiteID, user.ID, 10, 0, user)
	require.NoError(t, err)
	assert.Len(t, listed, 2, "the author's own listing has the held comments")

	comment, released, err := svc.ApproveComments(first, held.ID, true, true)
	require.NoError(t, err)
	assert.False(t, comment.PendingApproval)

	releasedIDs := make([]string, 0, len(released))
	for _, c := range released {
		releasedIDs = append(releasedIDs, c.ID)
	}
	assert.ElementsMatch(t, []string{held.ID, heldElsewhere.ID}, releasedIDs,
		"the author's held comments are released across posts")
	for _, c := range released {
		assert.False(t, c.PendingApproval)
		stored, e := eng.Get(engine.GetRequest{Locator: c.Locator, CommentID: c.ID})
		require.NoError(t, e)
		assert.False(t, stored.PendingApproval, "the released comment is approved in the store")
	}

	// another author's held comment is not this author's to release
	other, err := eng.Get(engine.GetRequest{Locator: heldOtherUser.Locator, CommentID: heldOtherUser.ID})
	require.NoError(t, err)
	assert.True(t, other.PendingApproval, "another author's held comment stays held")

	// the author's comments are visible on both posts now
	listed, err = svc.User(first.SiteID, user.ID, 10, 0, user)
	require.NoError(t, err)
	assert.Len(t, listed, 2, "both released comments are listed")

	// an id is unique within a post only, and an import keeps the ids it is given: a held comment with the id of
	// the approved one, on another post, is released too
	for _, loc := range []store.Locator{first, second} {
		_, err = eng.Create(store.Comment{ID: "same-id", Text: "held, same id on two posts", Timestamp: now.Add(3 * time.Second),
			Locator: loc, User: user, PendingApproval: true})
		require.NoError(t, err)
	}
	_, released, err = svc.ApproveComments(first, "same-id", true, true)
	require.NoError(t, err)
	require.Len(t, released, 2)
	assert.Equal(t, second, released[1].Locator, "the comment with the same id on the other post is released")
	stored, err := eng.Get(engine.GetRequest{Locator: second, CommentID: "same-id"})
	require.NoError(t, err)
	assert.False(t, stored.PendingApproval, "the comment with the same id on the other post is approved")
}

// the reads that hand a request to the engine and return what it gives: post list, counts, a user's comments, and
// deleting a site; the fixture is prepStoreEngine's two comments for user1 and one more for user2 on another post
func TestService_EngineReads(t *testing.T) {
	b := DataStore{Engine: prepStoreEngine(t), EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticStore("secret 123", nil, []string{"user2"}, "user@email.com")}
	_, err := b.Create(store.Comment{ID: "id-3", Timestamp: time.Date(2018, 12, 20, 15, 18, 22, 0, time.UTC),
		Text:    `some text, <a href="http://radio-t.com">link</a>`,
		Locator: store.Locator{URL: "https://radio-t.com/2", SiteID: "radio-t"}, User: store.User{ID: "user2", Name: "user name"}})
	require.NoError(t, err)

	res, err := b.List("radio-t", 0, 0)
	require.NoError(t, err)
	assert.Equal(t, []store.PostInfo{
		{URL: "https://radio-t.com/2", Count: 1, FirstTS: time.Date(2018, 12, 20, 15, 18, 22, 0, time.UTC),
			LastTS: time.Date(2018, 12, 20, 15, 18, 22, 0, time.UTC)},
		{URL: "https://radio-t.com", Count: 2, FirstTS: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
			LastTS: time.Date(2017, 12, 20, 15, 18, 23, 0, time.UTC)},
	}, res)

	for url, want := range map[string]int{"https://radio-t.com": 2, "https://radio-t.com/2": 1, "https://radio-t.com/3": 0} {
		c, cErr := b.Count(store.Locator{URL: url, SiteID: "radio-t"})
		require.NoError(t, cErr)
		assert.Equal(t, want, c, url)
	}

	cc, err := b.User("radio-t", "user1", 0, 0, store.User{})
	require.NoError(t, err)
	require.Len(t, cc, 2, "two comments of user1")
	assert.Equal(t, "id-2", cc[0].ID, "newest first")
	assert.Equal(t, "id-1", cc[1].ID)

	for user, want := range map[string]int{"user1": 2, "user2": 1, "userBad": 0} {
		c, cErr := b.UserCount("radio-t", user, store.User{})
		require.NoError(t, cErr)
		assert.Equal(t, want, c, user)
	}

	require.NoError(t, b.DeleteAll("radio-t"))
	last, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)
	assert.Empty(t, last)
}

func TestService_HasRepliesIgnoresHeld(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: fixtureEditWindow, AdminStore: admin.NewStaticKeyStore("secret 123")}
	defer b.Close()

	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	parent := store.Comment{ID: "p-1", Text: "parent", Locator: locator, User: store.User{ID: "user1", Name: "user1"}}
	_, err := b.Create(parent)
	require.NoError(t, err)
	_, err = b.Create(store.Comment{ID: "r-1", ParentID: "p-1", Text: "held reply", Locator: locator, PendingApproval: true,
		User: store.User{ID: "user2", Name: "user2"}})
	require.NoError(t, err)
	assert.False(t, b.HasReplies(parent))

	_, _, err = b.ApproveComments(locator, "r-1", true, false)
	require.NoError(t, err)
	assert.True(t, b.HasReplies(parent))
}

func TestService_ReleasedOnHoldAgain(t *testing.T) {
	tbl := []struct {
		name     string
		held     bool
		edit     bool
		reject   bool
		released bool
	}{
		{name: "held at creation and rejected", held: true, reject: true, released: false},
		{name: "published and rejected", reject: true, released: true},
		{name: "published and held by an edit", edit: true, released: true},
		{name: "published and kept published by an edit", released: false},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			eng := prepStoreEngine(t)
			b := DataStore{Engine: eng, EditDuration: fixtureEditWindow, AdminStore: admin.NewStaticKeyStore("secret 123")}
			defer b.Close()

			locator := store.Locator{URL: "https://radio-t.com/p", SiteID: "radio-t"}
			id, err := b.Create(store.Comment{Text: "text", Locator: locator, PendingApproval: tt.held,
				User: store.User{ID: "user1", Name: "user1"}})
			require.NoError(t, err)
			if tt.reject {
				_, _, err = b.ApproveComments(locator, id, false, false)
				require.NoError(t, err)
			}
			if !tt.reject {
				_, err = b.EditComment(locator, id, EditRequest{Orig: "new", Text: "new",
					NeedApproval: func(store.Comment) (bool, error) { return tt.edit, nil }})
				require.NoError(t, err)
			}
			c, err := b.Engine.Get(getReq(locator, id))
			require.NoError(t, err)
			assert.Equal(t, tt.released, c.Released)

			if !c.PendingApproval {
				return
			}
			_, released, err := b.ApproveComments(locator, id, true, false)
			require.NoError(t, err)
			assert.Equal(t, !tt.released, len(released) == 1, "an approval announces a comment never published before")
		})
	}
}

type dropHoldOnCreate struct {
	engine.Interface
	approve bool
}

func (e dropHoldOnCreate) Create(c store.Comment) (string, error) {
	c.PendingApproval = false
	c.Released = e.approve
	return e.Interface.Create(c)
}

func TestService_CreateChecksHold(t *testing.T) {
	tbl := []struct {
		name     string
		approve  bool
		imported bool
		logged   bool
	}{
		{name: "hold dropped", logged: true},
		{name: "approved meanwhile", approve: true},
		{name: "imported", imported: true},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			logs := &bytes.Buffer{}
			lgr.Setup(lgr.Out(logs), lgr.Err(logs))
			t.Cleanup(func() { lgr.Setup() })
			eng := dropHoldOnCreate{Interface: prepStoreEngine(t), approve: tt.approve}
			b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
			defer b.Close()

			_, err := b.Create(store.Comment{Text: "held", PendingApproval: true, Imported: tt.imported,
				Locator: store.Locator{URL: "https://radio-t.com/p", SiteID: "radio-t"}, User: store.User{ID: "u1", Name: "u1"}})
			require.NoError(t, err)
			assert.Equal(t, tt.logged, strings.Contains(logs.String(), "dropped the premoderation hold"), logs.String())
		})
	}
}
