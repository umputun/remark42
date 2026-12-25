package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"reflect"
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

func TestService_Vote(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}

	comment := store.Comment{
		Text:    "text",
		User:    store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
	}
	_, err := b.Create(comment)
	assert.NoError(t, err)

	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	t.Logf("%+v", res[0])
	assert.NoError(t, err)
	require.Equal(t, 3, len(res))
	assert.Equal(t, 0, res[0].Score)
	assert.Equal(t, 0, res[0].Vote)
	assert.Equal(t, map[string]bool(nil), res[0].Votes, "no votes initially")

	// vote +1 as user1
	req := VoteReq{
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		CommentID: res[0].ID,
		UserID:    "user1",
		UserIP:    "123",
		Val:       true,
	}
	c, err := b.Vote(req)
	assert.NoError(t, err)
	assert.Equal(t, 1, c.Score)
	assert.Equal(t, 1, c.Vote)
	assert.Equal(t, map[string]bool{"user1": true}, c.Votes, "user voted +")
	// check result as user1
	c, err = b.Get(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID, store.User{ID: "user1"})
	assert.NoError(t, err)
	assert.Equal(t, 1, c.Score)
	assert.Equal(t, 1, c.Vote, "can see own vote result")
	assert.Nil(t, c.Votes)
	assert.Nil(t, c.VotedIPs)
	// check result as user2
	c, err = b.Get(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID, store.User{ID: "user2"})
	assert.NoError(t, err)
	assert.Equal(t, 1, c.Score)
	assert.Equal(t, 0, c.Vote, "can't see other user vote result")
	assert.Nil(t, c.Votes)
	assert.Nil(t, c.VotedIPs)

	req = VoteReq{
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		CommentID: res[0].ID,
		UserID:    "user",
		UserIP:    "123",
		Val:       true,
	}
	c, err = b.Vote(req)
	assert.Error(t, err, "self-voting not allowed")

	req = VoteReq{
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		CommentID: res[0].ID,
		UserID:    "user1",
		UserIP:    "123",
		Val:       true,
	}
	_, err = b.Vote(req)
	assert.Error(t, err, "double-voting rejected")
	assert.True(t, strings.HasPrefix(err.Error(), "user user1 already voted"))

	// check in last as user1
	res, err = b.Last("radio-t", 0, time.Time{}, store.User{ID: "user1"})
	assert.NoError(t, err)
	t.Logf("%+v", res[0])
	require.Equal(t, 3, len(res))
	assert.Equal(t, 1, res[0].Score)
	assert.Equal(t, 1, res[0].Vote)
	assert.Equal(t, 0.0, res[0].Controversy)

	// check in last as user2
	res, err = b.Last("radio-t", 0, time.Time{}, store.User{ID: "user2"})
	assert.NoError(t, err)
	t.Logf("%+v", res[0])
	require.Equal(t, 3, len(res))
	assert.Equal(t, 1, res[0].Score)
	assert.Equal(t, 0, res[0].Vote)
	assert.Equal(t, 0.0, res[0].Controversy)

	req = VoteReq{
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		CommentID: res[0].ID,
		UserID:    "user1",
		UserIP:    "123",
		Val:       false,
	}
	_, err = b.Vote(req)
	assert.NoError(t, err, "vote reset")
	res, err = b.Last("radio-t", 0, time.Time{}, store.User{})
	assert.NoError(t, err)
	require.Equal(t, 3, len(res))
	assert.Equal(t, 0, res[0].Score)
	assert.Equal(t, 0, res[0].Vote)
	assert.Equal(t, map[string]bool(nil), res[0].Votes, "vote reset ok")
	assert.Equal(t, map[string]store.VotedIPInfo(nil), res[0].VotedIPs, "vote reset ok")
}

func TestService_VoteLimit(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: 2}

	_, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: true})
	assert.NoError(t, err)

	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user3", Val: true})
	assert.NoError(t, err)

	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user4", Val: true})
	assert.Error(t, err, "vote limit reached")
	assert.True(t, strings.HasPrefix(err.Error(), "maximum number of votes exceeded for comment id-1"))

	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user4", Val: true})
	assert.NoError(t, err)

	// a voter at the cap takes the vote back, which frees a place for another one
	c, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: false})
	require.NoError(t, err, "a vote at the cap can be taken back")
	assert.Equal(t, 1, c.Score)
	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user4", Val: true})
	assert.NoError(t, err, "the freed place")
}

func TestService_VotesDisabled(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: 0}

	_, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: true})
	assert.EqualError(t, err, "maximum number of votes exceeded for comment id-1")

	// a vote cast before voting was turned off can't be taken back either
	b.MaxVotes = -1
	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: true})
	require.NoError(t, err)
	b.MaxVotes = 0
	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: false})
	assert.EqualError(t, err, "maximum number of votes exceeded for comment id-1", "taking a vote back")
}

func TestService_VoteAggressive(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}

	comment := store.Comment{
		Text:    "text",
		User:    store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
	}
	_, err := b.Create(comment)
	assert.NoError(t, err)

	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)
	t.Logf("%+v", res[0])
	require.Equal(t, 3, len(res))
	assert.Equal(t, 0, res[0].Score)
	assert.Equal(t, map[string]bool(nil), res[0].Votes, "no votes initially")

	// add a vote as user2
	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: res[0].ID,
		UserID: "user2", Val: true})
	require.NoError(t, err)

	// crazy vote +1 as user1
	var wg sync.WaitGroup
	for range 1000 {
		wg.Go(func() {
			_, _ = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: res[0].ID,
				UserID: "user1", Val: true})
		})
	}
	wg.Wait()
	res, err = b.Last("radio-t", 0, time.Time{}, store.User{ID: "user1"})
	require.NoError(t, err)

	t.Logf("%+v", res[0])
	require.Equal(t, 3, len(res))
	assert.Equal(t, 2, res[0].Score, "add single +1")
	assert.Equal(t, 1, res[0].Vote, "user1 voted +1")
	assert.Equal(t, 0, len(res[0].Votes), "votes hidden")
	assert.Equal(t, 0, len(res[0].VotedIPs), "vote ips hidden")

	// random +1/-1 result should be [0..2]
	for range 100 {
		wg.Go(func() {
			val := rand.Intn(2) > 0
			_, _ = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: res[0].ID,
				UserID: "user1", Val: val})
		})
	}
	wg.Wait()
	res, err = b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)
	require.Equal(t, 3, len(res))
	t.Logf("%+v %d", res[0], res[0].Score)
	assert.True(t, res[0].Score >= 0 && res[0].Score <= 2, "unexpected score %d", res[0].Score)
}

func TestService_VoteConcurrent(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}

	comment := store.Comment{
		Text:    "text",
		User:    store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
	}
	_, err := b.Create(comment)
	assert.NoError(t, err)
	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)

	// concurrent vote +1 as multiple users for the same comment
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			_, _ = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: res[0].ID,
				UserID: fmt.Sprintf("user1-%d", i), Val: true})
		})
	}
	wg.Wait()
	res, err = b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)
	assert.Equal(t, 100, res[0].Score, "should have 100 score")
	assert.Equal(t, 0, len(res[0].Votes), "should hide votes")
	assert.Equal(t, 0, len(res[0].VotedIPs), "should hide vote ips")
	assert.Equal(t, 0.0, res[0].Controversy, "should have 0 controversy")
}

func TestService_VoteReleasesScopedLocks(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}

	_, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: true})
	require.NoError(t, err)
	assert.Empty(t, b.scopedLocks.locks, "lock of the voted post released")

	// concurrent votes for posts which don't exist, each with its own url
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			_, e := b.Vote(VoteReq{Locator: store.Locator{URL: fmt.Sprintf("https://radio-t.com/no-such-post-%d", i),
				SiteID: "radio-t"}, CommentID: "id-1", UserID: "user2", Val: true})
			assert.Error(t, e)
		})
	}
	wg.Wait()
	assert.Empty(t, b.scopedLocks.locks, "no locks kept for unknown posts")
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
			mockStore := &image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())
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
			b := DataStore{Engine: wrapped, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"),
				ImageService: imgSvc}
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
			require.Eventually(t, func() bool { return postLockWaited(&b, locator.URL) || editDone.Load() },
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

func TestService_VotePositive(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"),
		MaxVotes: -1, PositiveScore: true} // allow positive voting only

	_, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: false})
	assert.EqualError(t, err, "minimal score reached for comment id-1")

	c, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user3", Val: true})
	assert.NoError(t, err, "minimal score doesn't affect positive vote")
	assert.Equal(t, 1, c.Score)

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: true})
	assert.NoError(t, err, "vote set to +2")
	assert.Equal(t, 2, c.Score)

	// check +, -, -
	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user5", Val: true})
	assert.NoError(t, err, "user5 +1, score 3")
	assert.Equal(t, 3, c.Score)

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user5", Val: false})
	assert.NoError(t, err, "user5 -1, score reset to 2")
	assert.Equal(t, 2, c.Score)

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user5", Val: false})
	assert.NoError(t, err, "user5 -1, score 1")
	assert.Equal(t, 1, c.Score)

	// allow negative voting
	b.PositiveScore = false
	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: false})
	assert.NoError(t, err, "minimal score ignored")
	assert.Equal(t, 0, c.Score)
	assert.Equal(t, 2.0, c.Controversy)

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user4", Val: false})
	assert.NoError(t, err, "minimal score ignored")
	assert.Equal(t, -1, c.Score)
}

func TestService_VoteControversy(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}

	c, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user2", Val: false})
	assert.NoError(t, err)
	assert.Equal(t, -1, c.Score, "should have -1 score")
	assert.InDelta(t, 0.00, c.Controversy, 0.01)

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user3", Val: true})
	assert.NoError(t, err)
	assert.Equal(t, 0, c.Score, "should have 0 score")
	assert.InDelta(t, 2.00, c.Controversy, 0.01)

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user4", Val: true})
	assert.NoError(t, err)
	assert.Equal(t, 1, c.Score, "should have 1 score")
	assert.InDelta(t, 1.73, c.Controversy, 0.01)

	// check if stored
	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)
	assert.Equal(t, 1, res[0].Score, "should have 1 score")
	assert.InDelta(t, 1.73, res[0].Controversy, 0.01)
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

func TestService_VoteSameIP(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}
	b.RestrictSameIPVotes.Enabled = true

	c, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user2", UserIP: "123", Val: true})
	assert.NoError(t, err)
	assert.Equal(t, 1, c.Score, "should have 1 score")

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user3", UserIP: "123", Val: true})
	assert.EqualError(t, err, "the same ip already voted for id-2")
	assert.Equal(t, 1, c.Score, "still have 1 score, rejected")

	// another user on the same address is refused in the opposite direction too
	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user3", UserIP: "123", Val: false})
	assert.EqualError(t, err, "the same ip already voted for id-2")
	assert.Equal(t, 1, c.Score, "still have 1 score, opposite vote of another user rejected")

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user2", UserIP: "123", Val: false})
	assert.NoError(t, err)
	assert.Equal(t, 0, c.Score, "reset to 0 score, the user's own opposite vote allowed")

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user2", UserIP: "123", Val: false})
	assert.NoError(t, err)
	assert.Equal(t, -1, c.Score, "set to -1 score, correction vote allowed")

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user3", UserIP: "123", Val: true})
	assert.EqualError(t, err, "the same ip already voted for id-2")
	assert.Equal(t, -1, c.Score, "still have -1 score")
}

// an IPv6 visitor holds a whole /64 network, so its addresses count as one for the same-ip check
func TestService_VoteSameIPv6Network(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}
	b.RestrictSameIPVotes.Enabled = true
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	vote := func(user, ip string) (store.Comment, error) {
		return b.Vote(VoteReq{Locator: locator, CommentID: "id-2", UserID: user, UserIP: ip, Val: true})
	}

	_, err := vote("user2", "2001:db8:1:2::1")
	require.NoError(t, err)
	for i, ip := range []string{"2001:db8:1:2::2", "2001:db8:1:2:ffff:ffff:ffff:ffff", "2001:DB8:1:2:0:0:0:5"} {
		_, err = vote(fmt.Sprintf("user%d", i+3), ip)
		assert.EqualError(t, err, "the same ip already voted for id-2", ip)
	}
	c, err := vote("user6", "2001:db8:1:3::1")
	require.NoError(t, err, "the next /64 is another network")
	assert.Equal(t, 2, c.Score)

	// a zone is not part of the network
	_, err = vote("user7", "fe80::2")
	require.NoError(t, err)
	_, err = vote("user8", "fe80::1%eth0")
	assert.EqualError(t, err, "the same ip already voted for id-2")

	// an IPv4 address mapped into IPv6 is that IPv4 address, and IPv4 addresses count one by one
	_, err = vote("user9", "192.0.2.1")
	require.NoError(t, err)
	_, err = vote("user10", "::ffff:192.0.2.1")
	assert.EqualError(t, err, "the same ip already voted for id-2")
	c, err = vote("user11", "192.0.2.2")
	require.NoError(t, err)
	assert.Equal(t, 5, c.Score, "user2, user6, user7, user9 and user11")
}

func TestService_voterNetwork(t *testing.T) {
	for _, tc := range []struct{ ip, want string }{
		{"192.0.2.1", "192.0.2.1"},
		{"::ffff:192.0.2.1", "192.0.2.1"},
		{"2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64"},
		{"2001:db8:1:2::", "2001:db8:1:2::/64"},
		{"fe80::1%eth0", "fe80::/64"},
		{"123", "123"},
		{"", ""},
	} {
		assert.Equal(t, tc.want, voterNetwork(tc.ip), tc.ip)
	}
}

// several users on one address must not add up: each used to vote against the standing vote and then change
// their vote, which freed the address for the next one
func TestService_VoteSameIPManyUsers(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}
	b.RestrictSameIPVotes.Enabled = true
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}

	c, err := b.Vote(VoteReq{Locator: locator, CommentID: "id-2", UserID: "user2", UserIP: "123", Val: true})
	require.NoError(t, err)
	require.Equal(t, 1, c.Score)

	for _, user := range []string{"user3", "user4", "user5"} {
		for _, val := range []bool{false, true, true} {
			_, err = b.Vote(VoteReq{Locator: locator, CommentID: "id-2", UserID: user, UserIP: "123", Val: val})
			assert.EqualError(t, err, "the same ip already voted for id-2", "%s, vote %v", user, val)
		}
	}

	c, err = b.Engine.Get(getReq(locator, "id-2"))
	require.NoError(t, err)
	assert.Equal(t, 1, c.Score, "single vote from the ip")
	assert.Equal(t, map[string]bool{"user2": true}, c.Votes)

	// a user on another address is not affected
	c, err = b.Vote(VoteReq{Locator: locator, CommentID: "id-2", UserID: "user6", UserIP: "456", Val: true})
	require.NoError(t, err)
	assert.Equal(t, 2, c.Score)
}

// the record of an address belongs to the vote it was written for: a user taking their vote back frees the address
// of that vote only, whatever address the change comes from
func TestService_VoteSameIPRecordBelongsToVoter(t *testing.T) {
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	vote := func(b *DataStore, user, ip string, val bool) (store.Comment, error) {
		return b.Vote(VoteReq{Locator: locator, CommentID: "id-2", UserID: user, UserIP: ip, Val: val})
	}
	prep := func(t *testing.T) *DataStore {
		eng := prepStoreEngine(t)
		b := &DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}
		b.RestrictSameIPVotes.Enabled = true
		return b
	}
	const sameIP = "the same ip already voted for id-2"

	t.Run("change from another address", func(t *testing.T) {
		b := prep(t)
		_, err := vote(b, "user2", "456", true)
		require.NoError(t, err)
		_, err = vote(b, "user3", "123", true)
		require.NoError(t, err)

		c, err := vote(b, "user2", "123", false)
		require.NoError(t, err, "user2 takes the vote back from the address user3 voted from")
		assert.Equal(t, 1, c.Score)

		_, err = vote(b, "user4", "123", true)
		assert.EqualError(t, err, sameIP, "the vote of user3 still stands for the address")
		_, err = vote(b, "user2", "123", false)
		assert.EqualError(t, err, sameIP, "user2 can't add a vote there either")

		c, err = vote(b, "user5", "456", true)
		require.NoError(t, err, "the address of the vote taken back is free")
		assert.Equal(t, 2, c.Score)
	})

	t.Run("correction through another address", func(t *testing.T) {
		b := prep(t)
		_, err := vote(b, "user2", "123", true)
		require.NoError(t, err)
		_, err = vote(b, "user2", "456", false)
		require.NoError(t, err)
		c, err := vote(b, "user2", "123", false)
		require.NoError(t, err, "the user's first address is free once the vote is taken back")
		assert.Equal(t, -1, c.Score)
	})

	t.Run("record stored without its voter", func(t *testing.T) {
		b := prep(t)
		_, err := vote(b, "user2", "123", true)
		require.NoError(t, err)
		c, err := b.Engine.Get(getReq(locator, "id-2"))
		require.NoError(t, err)
		require.Len(t, c.VotedIPs, 1)
		for ipHash, rec := range c.VotedIPs { // as records were stored before they named the voter
			require.Equal(t, "user2", rec.UserID)
			rec.UserID = ""
			c.VotedIPs[ipHash] = rec
		}
		require.NoError(t, b.Engine.Update(c))

		_, err = vote(b, "user3", "123", false)
		assert.EqualError(t, err, sameIP)
		c, err = vote(b, "user2", "123", false)
		require.NoError(t, err, "the user takes the vote back")
		assert.Equal(t, 0, c.Score)
		c, err = vote(b, "user2", "123", false)
		require.NoError(t, err, "and votes the other way from the same address")
		assert.Equal(t, -1, c.Score)
	})

	// stripVoters stores the records the way they were stored before they named the voter
	stripVoters := func(t *testing.T, b *DataStore) {
		c, err := b.Engine.Get(getReq(locator, "id-2"))
		require.NoError(t, err)
		for ipHash, rec := range c.VotedIPs {
			rec.UserID = ""
			c.VotedIPs[ipHash] = rec
		}
		require.NoError(t, b.Engine.Update(c))
	}

	t.Run("named record next to one stored without its voter", func(t *testing.T) {
		b := prep(t)
		_, err := vote(b, "user2", "123", true)
		require.NoError(t, err)
		stripVoters(t, b)
		_, err = vote(b, "user3", "456", true)
		require.NoError(t, err)

		c, err := vote(b, "user3", "123", false)
		require.NoError(t, err, "user3 takes the vote back from the address of user2")
		assert.Equal(t, 1, c.Score)
		_, err = vote(b, "user4", "123", true)
		assert.EqualError(t, err, sameIP, "the vote of user2 still stands for its address")
		c, err = vote(b, "user5", "456", true)
		require.NoError(t, err, "the address of the vote taken back is free")
		assert.Equal(t, 2, c.Score)
	})

	t.Run("records without voters, change from the address of another vote", func(t *testing.T) {
		b := prep(t)
		_, err := vote(b, "user2", "456", true)
		require.NoError(t, err)
		_, err = vote(b, "user3", "123", false)
		require.NoError(t, err)
		stripVoters(t, b)

		c, err := vote(b, "user2", "123", false)
		require.NoError(t, err, "user2 takes the vote back from the address user3 voted down from")
		assert.Equal(t, -1, c.Score)
		_, err = vote(b, "user4", "123", false)
		assert.EqualError(t, err, sameIP, "the record there holds a vote the other way, it is not the one of user2")
	})

	t.Run("restriction off, the record names no voter", func(t *testing.T) {
		b := prep(t)
		b.RestrictSameIPVotes.Enabled = false
		_, err := vote(b, "user2", "123", true)
		require.NoError(t, err)
		c, err := b.Engine.Get(getReq(locator, "id-2"))
		require.NoError(t, err)
		require.Len(t, c.VotedIPs, 1, "the address is recorded as before")
		for _, rec := range c.VotedIPs {
			assert.Empty(t, rec.UserID, "no voter next to the address hash")
			assert.True(t, rec.Value)
			assert.False(t, rec.Timestamp.IsZero())
		}

		c, err = vote(b, "user2", "123", false)
		require.NoError(t, err, "the user takes the vote back")
		assert.Equal(t, 0, c.Score)
		c, err = b.Engine.Get(getReq(locator, "id-2"))
		require.NoError(t, err)
		assert.Empty(t, c.VotedIPs, "the record of the vote taken back is gone")
	})

	t.Run("vote cast with the restriction off, taken back from another address after it is on", func(t *testing.T) {
		b := prep(t)
		b.RestrictSameIPVotes.Enabled = false
		_, err := vote(b, "user2", "123", true)
		require.NoError(t, err)
		b.RestrictSameIPVotes.Enabled = true

		_, err = vote(b, "user3", "123", true)
		assert.EqualError(t, err, sameIP, "the earlier vote counts for its address")
		c, err := vote(b, "user2", "456", false)
		require.NoError(t, err, "user2 takes the vote back from another address")
		assert.Equal(t, 0, c.Score)
		_, err = vote(b, "user3", "123", true)
		assert.EqualError(t, err, sameIP, "a record naming no voter keeps its address until the window ends")
	})

	t.Run("window ended for the first vote", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := prep(t)
			b.RestrictSameIPVotes.Duration = 500 * time.Millisecond
			_, err := vote(b, "user2", "123", false)
			require.NoError(t, err)
			time.Sleep(501 * time.Millisecond)
			_, err = vote(b, "user3", "123", true)
			require.NoError(t, err, "a new window, the address may vote again")

			c, err := vote(b, "user2", "123", true)
			require.NoError(t, err, "user2 takes the old vote back")
			assert.Equal(t, 1, c.Score)
			_, err = vote(b, "user2", "123", true)
			assert.EqualError(t, err, sameIP, "the vote of user3 stands for the address in this window")
			_, err = vote(b, "user4", "123", true)
			assert.EqualError(t, err, sameIP)
		})
	})
}

func TestService_VoteSameIPWithDuration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		eng := prepStoreEngine(t)
		b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"),
			MaxVotes: -1}
		b.RestrictSameIPVotes.Enabled = true
		b.RestrictSameIPVotes.Duration = 500 * time.Millisecond

		c, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
			UserID: "user2", UserIP: "123", Val: true})
		assert.NoError(t, err)
		assert.Equal(t, 1, c.Score, "should have 1 score")

		c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
			UserID: "user3", UserIP: "123", Val: true})
		assert.EqualError(t, err, "the same ip already voted for id-2")
		assert.Equal(t, 1, c.Score, "still have 1 score")

		c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
			UserID: "user4", UserIP: "12345", Val: true})
		assert.NoError(t, err)
		assert.Equal(t, 2, c.Score, "have 2 score")

		time.Sleep(501 * time.Millisecond)

		c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
			UserID: "user3", UserIP: "123", Val: true})
		assert.NoError(t, err)
		assert.Equal(t, 3, c.Score, "have 3 score")
	})
}

func TestService_VotePrunesExpiredIPs(t *testing.T) {
	const secret = "secret 123"
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	vote := func(b *DataStore, userID, ip string) error {
		_, err := b.Vote(VoteReq{Locator: locator, CommentID: "id-2", UserID: userID, UserIP: ip, Val: true})
		return err
	}
	// the service hides VotedIPs from its callers, so the stored comment is read from the engine
	storedIPs := func(t *testing.T, eng engine.Interface) map[string]store.VotedIPInfo {
		c, err := eng.Get(getReq(locator, "id-2"))
		require.NoError(t, err)
		return c.VotedIPs
	}
	oldIP, freshIP, lastIP := store.HashValue("10.0.0.1", secret), store.HashValue("10.0.0.2", secret), store.HashValue("10.0.0.3", secret)

	tbl := []struct {
		name     string
		enabled  bool
		duration time.Duration
		pruned   bool
	}{
		{name: "restriction off", enabled: false, duration: 5 * time.Minute, pruned: true},
		{name: "restriction on", enabled: true, duration: 5 * time.Minute, pruned: true},
		{name: "restriction off, unlimited window", enabled: false, duration: 0, pruned: false},
		{name: "restriction on, unlimited window", enabled: true, duration: 0, pruned: false},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				eng := prepStoreEngine(t)
				b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore(secret), MaxVotes: -1}
				b.RestrictSameIPVotes.Enabled = tt.enabled
				b.RestrictSameIPVotes.Duration = tt.duration

				require.NoError(t, vote(&b, "user2", "10.0.0.1"))
				time.Sleep(3 * time.Minute)
				require.NoError(t, vote(&b, "user3", "10.0.0.2"))
				assert.Len(t, storedIPs(t, eng), 2, "both votes are inside the window, nothing to drop")

				time.Sleep(3 * time.Minute) // the first vote is 6 minutes old now, the second one 3 minutes
				require.NoError(t, vote(&b, "user4", "10.0.0.3"))

				ips := storedIPs(t, eng)
				assert.Contains(t, ips, freshIP, "ip of a vote inside the window stays")
				assert.Contains(t, ips, lastIP, "ip of the vote just made is recorded")
				if tt.pruned {
					assert.NotContains(t, ips, oldIP, "ip of a vote older than the window is dropped by the next vote")
				} else {
					assert.Contains(t, ips, oldIP, "zero duration never expires, so nothing is dropped")
				}

				// the same-ip limit keeps working on what is left
				err := vote(&b, "user5", "10.0.0.2")
				if tt.enabled {
					assert.EqualError(t, err, "the same ip already voted for id-2", "ip inside the window is still limited")
				} else {
					assert.NoError(t, err, "no limit with the restriction off")
				}
				err = vote(&b, "user6", "10.0.0.1")
				if tt.enabled && !tt.pruned {
					assert.EqualError(t, err, "the same ip already voted for id-2", "unlimited window still limits the old ip")
				} else {
					assert.NoError(t, err, "ip outside the window can vote again")
				}
			})
		})
	}
}

func TestService_Controversy(t *testing.T) {
	tbl := []struct {
		ups, downs int
		res        float64
	}{
		{0, 0, 0},
		{10, 5, 3.87},
		{20, 5, 2.24},
		{20, 50, 5.47},
		{20, 0, 0},
		{1100, 500, 28.60},
		{1100, 12100, 2.37},
		{100, 100, 200},
		{101, 101, 202},
	}

	b := DataStore{}
	for i, tt := range tbl {
		t.Run(fmt.Sprintf("check-%d-%d:%d", i, tt.ups, tt.downs), func(t *testing.T) {
			assert.InDelta(t, tt.res, b.controversy(tt.ups, tt.downs), 0.01)
		})
	}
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

func TestService_ReadSanitizesStoredSummary(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
	defer b.Close()

	// a summary stored before edits cleaned it
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	const raw = `<script>alert(1)</script><b>why</b> & "how"`
	const clean = `why &amp; "how"`
	c, err := b.Engine.Get(getReq(locator, "id-1"))
	require.NoError(t, err)
	c.Edit = &store.Edit{Timestamp: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Summary: raw}
	require.NoError(t, b.Engine.Update(c))

	summaryOf := func(t *testing.T, cc []store.Comment) string {
		t.Helper()
		for _, c := range cc {
			if c.ID == "id-1" {
				require.NotNil(t, c.Edit)
				return c.Edit.Summary
			}
		}
		require.FailNow(t, "id-1 not in the result")
		return ""
	}

	got, err := b.Get(locator, "id-1", store.User{})
	require.NoError(t, err)
	require.NotNil(t, got.Edit)
	assert.Equal(t, clean, got.Edit.Summary, "Get")

	cc, err := b.Find(locator, "time", store.User{})
	require.NoError(t, err)
	assert.Equal(t, clean, summaryOf(t, cc), "Find")

	cc, err = b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)
	assert.Equal(t, clean, summaryOf(t, cc), "Last")

	cc, err = b.User("radio-t", "user1", 0, 0, store.User{})
	require.NoError(t, err)
	assert.Equal(t, clean, summaryOf(t, cc), "User")

	c, err = b.Engine.Get(getReq(locator, "id-1"))
	require.NoError(t, err)
	assert.Equal(t, raw, c.Edit.Summary, "reading does not rewrite the stored record")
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
}

func TestService_GetMetas(t *testing.T) {
	// two comments for https://radio-t.com
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticKeyStore("secret 123")}

	um, pm, err := b.Metas("radio-t")
	require.NoError(t, err)
	assert.Equal(t, 0, len(um))
	assert.Equal(t, 0, len(pm))

	assert.NoError(t, b.SetVerified("radio-t", "user1", true))
	assert.NoError(t, b.SetBlock("radio-t", "user1", true, time.Hour))
	assert.NoError(t, b.SetBlock("radio-t", "user2", true, time.Hour))
	assert.NoError(t, b.SetReadOnly(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, true))

	// set email for one existing and one non-existing user
	req := engine.UserDetailRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user2", Detail: engine.UserEmail, Update: "test@example.org"}
	value, err := b.Engine.UserDetail(req)
	assert.NoError(t, err)
	assert.Equal(t, []engine.UserDetailEntry{{UserID: "user2", Email: "test@example.org"}}, value)
	req.UserID = "user3"
	value, err = b.Engine.UserDetail(req)
	assert.NoError(t, err)
	assert.Equal(t, []engine.UserDetailEntry{{UserID: "user3", Email: "test@example.org"}}, value)

	um, pm, err = b.Metas("radio-t")
	require.NoError(t, err)

	require.Equal(t, 3, len(um))
	assert.Equal(t, "user1", um[0].ID)
	assert.Equal(t, true, um[0].Verified)
	assert.Equal(t, engine.UserDetailEntry{Email: ""}, um[0].Details)
	assert.Equal(t, true, um[0].Blocked.Status)
	assert.Equal(t, false, um[1].Verified)
	assert.Equal(t, true, um[1].Blocked.Status)
	assert.Equal(t, "test@example.org", um[1].Details.Email)
	assert.Equal(t, "user3", um[2].ID)
	assert.Equal(t, "test@example.org", um[2].Details.Email)

	require.Equal(t, 1, len(pm))
	assert.Equal(t, "https://radio-t.com", pm[0].URL)
	assert.Equal(t, true, pm[0].ReadOnly)
}

func TestService_SetMetas(t *testing.T) {
	// two comments for https://radio-t.com
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticKeyStore("secret 123")}
	umetas := []UserMetaData{}
	pmetas := []PostMetaData{}
	err := b.SetMetas("radio-t", umetas, pmetas)
	assert.NoError(t, err, "empty metas")

	um1 := UserMetaData{ID: "user1", Verified: true, Details: engine.UserDetailEntry{Email: "test@example.org",
		GithubAccount: "github_account", Website: "https://example.org/me"}}
	um2 := UserMetaData{ID: "user2"}
	um2.Blocked.Status = true
	um2.Blocked.Until = time.Now().AddDate(0, 1, 1)
	um3 := UserMetaData{ID: "user3", Details: engine.UserDetailEntry{Website: "https://example.com"}}

	pmetas = []PostMetaData{{URL: "https://radio-t.com", ReadOnly: true}}
	err = b.SetMetas("radio-t", []UserMetaData{um1, um2, um3}, pmetas)
	assert.NoError(t, err)
	website, err := b.GetUserWebsite("radio-t", "user1")
	require.NoError(t, err)
	assert.Equal(t, "https://example.org/me", website)
	website, err = b.GetUserWebsite("radio-t", "user3")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com", website, "website of a user without comments")
	website, err = b.GetUserWebsite("radio-t", "user2")
	require.NoError(t, err)
	assert.Empty(t, website)

	um4 := UserMetaData{ID: "user4", Details: engine.UserDetailEntry{Website: "javascript:alert(1)"}}
	err = b.SetMetas("radio-t", []UserMetaData{um4}, nil)
	require.ErrorIs(t, err, ErrInvalidWebsite, "invalid website is reported, not dropped silently")
	assert.Contains(t, err.Error(), "user4")
	website, err = b.GetUserWebsite("radio-t", "user4")
	require.NoError(t, err)
	assert.Empty(t, website)

	assert.True(t, b.IsReadOnly(store.Locator{SiteID: "radio-t", URL: "https://radio-t.com"}))
	assert.True(t, b.IsVerified("radio-t", "user1"))
	assert.True(t, b.IsBlocked("radio-t", "user2"))
	val, err := b.Engine.UserDetail(engine.UserDetailRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1", Detail: engine.UserEmail})
	assert.NoError(t, err)
	assert.Equal(t, []engine.UserDetailEntry{{UserID: "user1", Email: "test@example.org"}}, val)
	account, err := b.GetUserGithubAccount("radio-t", "user1")
	assert.NoError(t, err)
	assert.Equal(t, "github_account", account, "the github account is restored too")
}

// TestService_MetasKeepEveryUserDetail restores into another store what Metas returned, as a backup does. The entry is
// filled by reflection, so a detail added to it and forgotten in UserDetailEntry.Field or SetMetas fails here
func TestService_MetasKeepEveryUserDetail(t *testing.T) {
	entry := engine.UserDetailEntry{}
	fields := reflect.ValueOf(&entry).Elem()
	for i := range fields.NumField() {
		require.Equal(t, reflect.String, fields.Field(i).Kind(), "set a value for %s here", fields.Type().Field(i).Name)
		fields.Field(i).SetString("https://example.com/" + strings.ToLower(fields.Type().Field(i).Name)) // valid as a website too
	}
	entry.UserID = "user1"
	want := []UserMetaData{{ID: "user1", Details: entry}}

	first := DataStore{Engine: prepStoreEngine(t), AdminStore: admin.NewStaticKeyStore("secret 123")}
	require.NoError(t, first.SetMetas("radio-t", want, nil))
	saved, _, err := first.Metas("radio-t")
	require.NoError(t, err)
	assert.Equal(t, want, saved)

	second := DataStore{Engine: prepStoreEngine(t), AdminStore: admin.NewStaticKeyStore("secret 123")}
	require.NoError(t, second.SetMetas("radio-t", saved, nil))
	restored, _, err := second.Metas("radio-t")
	require.NoError(t, err)
	assert.Equal(t, want, restored)
}

func TestService_SetMetasExpiredBlock(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}

	expired := UserMetaData{ID: "user1"}
	expired.Blocked.Status = true
	expired.Blocked.Until = time.Now().Add(-time.Hour)
	permanent := UserMetaData{ID: "user2"} // no end time, as an export without one carries it
	permanent.Blocked.Status = true

	require.NoError(t, b.SetMetas("radio-t", []UserMetaData{expired, permanent}, nil))
	assert.False(t, b.IsBlocked("radio-t", "user1"), "a block that ran out before the restore stays out")
	assert.True(t, b.IsBlocked("radio-t", "user2"), "a block without an end time stays permanent")
	blocked, err := b.BlockedUsers("radio-t")
	require.NoError(t, err)
	require.Len(t, blocked, 1)
	assert.Equal(t, "user2", blocked[0].ID)
}

func TestService_UserDetailsOperations(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticKeyStore("secret 123")}

	// add single valid entry
	result, err := b.SetUserEmail("radio-t", "u1", "test@example.com")
	assert.NoError(t, err, "No error inserting entry expected")
	assert.Equal(t, "test@example.com", result)
	result, err = b.SetUserTelegram("radio-t", "u1", "test@example.com")
	assert.NoError(t, err, "No error inserting entry expected")
	assert.Equal(t, "test@example.com", result)
	result, err = b.SetUserGithubAccount("radio-t", "u1", "github_account")
	assert.NoError(t, err, "No error inserting entry expected")
	assert.Equal(t, "github_account", result)

	// read valid entry back
	result, err = b.GetUserEmail("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Equal(t, "test@example.com", result)
	result, err = b.GetUserTelegram("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Equal(t, "test@example.com", result)

	result, err = b.GetUserGithubAccount("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Equal(t, "github_account", result)

	// delete existing entry
	err = b.DeleteUserDetail("radio-t", "u1", engine.UserEmail)
	assert.NoError(t, err, "No error deleting entry expected")
	err = b.DeleteUserDetail("radio-t", "u1", engine.UserTelegram)
	assert.NoError(t, err, "No error deleting entry expected")
	result, err = b.GetUserGithubAccount("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Equal(t, "github_account", result, "kept when the other details are deleted")
	_, err = b.SetUserEmail("radio-t", "u1", "test@example.com")
	assert.NoError(t, err)
	err = b.DeleteUserDetail("radio-t", "u1", engine.AllUserDetails)
	assert.NoError(t, err, "No error deleting entry expected")
	result, err = b.GetUserEmail("radio-t", "u1")
	assert.NoError(t, err)
	assert.Empty(t, result, "deleting all details removes the email")
	result, err = b.GetUserGithubAccount("radio-t", "u1")
	assert.NoError(t, err)
	assert.Equal(t, "github_account", result, "and keeps the github account")
	err = b.DeleteUserDetail("radio-t", "u1", engine.UserGithubAccount)
	assert.NoError(t, err, "No error deleting entry expected")
	result, err = b.GetUserGithubAccount("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Empty(t, result)

	// read deleted entry
	result, err = b.GetUserEmail("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Empty(t, result)
	result, err = b.GetUserTelegram("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Empty(t, result)

	// insert entry with invalid site_id
	result, err = b.SetUserEmail("bad-site", "u3", "does_not_matter@example.com")
	assert.Error(t, err, "Site not found")
	assert.Empty(t, result)
	result, err = b.SetUserTelegram("bad-site", "u3", "does_not_matter@example.com")
	assert.Error(t, err, "Site not found")
	assert.Empty(t, result)

	// read entry with invalid site_id
	result, err = b.GetUserEmail("bad-site", "u3")
	assert.Error(t, err, "Site not found")
	assert.Empty(t, result)
	result, err = b.GetUserTelegram("bad-site", "u3")
	assert.Error(t, err, "Site not found")
	assert.Empty(t, result)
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

// comments stored by a release that marked links nofollow only are read back with ugc added
func TestService_ReadMarksStoredLinksUGC(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticStore("secret 123", nil, []string{"user2"}, "user@email.com")}

	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	_, err := b.Engine.Create(store.Comment{ID: "stored", Text: `see <a href="http://radio-t.com" rel="nofollow">link</a>`,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 24, 0, time.UTC), Locator: locator,
		User: store.User{ID: "user1", Name: "user name"}}) // written directly, as an earlier release stored it
	require.NoError(t, err)
	want := `see <a href="http://radio-t.com" rel="nofollow ugc">link</a>`

	res, err := b.Find(locator, "time", store.User{})
	require.NoError(t, err)
	require.Len(t, res, 3)
	assert.Equal(t, want, res[2].Text, "find")

	c, err := b.Get(locator, "stored", store.User{})
	require.NoError(t, err)
	assert.Equal(t, want, c.Text, "get")
}

// signerFunc is an ImageURLSigner made of a func
type signerFunc func(string) string

func (f signerFunc) SignURLs(commentHTML string) string { return f(commentHTML) }

// every read of comments passes their text through ImageURLSigner, and the text stays as stored
func TestService_ReadSignsImageURLs(t *testing.T) {
	eng := prepStoreEngine(t)
	const stored = `<img src="https://remark42.example.com/api/v1/img?src=aHR0cDovL3gueS9wLnBuZw=="/>`
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticStore("secret 123", nil, []string{"user2"}, "user@email.com"),
		ImageURLSigner: signerFunc(func(text string) string { return strings.ReplaceAll(text, `=="`, `==&amp;sig=s"`) })}
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	_, err := b.Engine.Create(store.Comment{ID: "stored", Text: stored, Timestamp: time.Date(2017, 12, 20, 15, 18, 24, 0, time.UTC),
		Locator: locator, User: store.User{ID: "user1", Name: "user name"}})
	require.NoError(t, err)
	want := `<img src="https://remark42.example.com/api/v1/img?src=aHR0cDovL3gueS9wLnBuZw==&amp;sig=s"/>`

	res, err := b.Find(locator, "time", store.User{})
	require.NoError(t, err)
	require.Len(t, res, 3)
	assert.Equal(t, want, res[2].Text, "find")

	res, err = b.FindSince(locator, "time", store.User{}, time.Date(2017, 12, 20, 15, 18, 23, 0, time.UTC))
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Equal(t, want, res[0].Text, "find since")

	c, err := b.Get(locator, "stored", store.User{})
	require.NoError(t, err)
	assert.Equal(t, want, c.Text, "get")

	res, err = b.Last("radio-t", 1, time.Time{}, store.User{})
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Equal(t, want, res[0].Text, "last")

	res, err = b.User("radio-t", "user1", 1, 0, store.User{})
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Equal(t, want, res[0].Text, "user")

	res, err = b.FindRaw(locator)
	require.NoError(t, err)
	require.Len(t, res, 3)
	assert.Equal(t, stored, res[2].Text, "the raw text, which exports read, is not signed")
	raw, err := b.Engine.Get(getReq(locator, "stored"))
	require.NoError(t, err)
	assert.Equal(t, stored, raw.Text, "and the stored text is unchanged")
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

func TestService_deleteImagesOnCommentDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mockStore := image.StoreMock{
			DeleteFunc:            func(string) error { return nil },
			CommitFunc:            func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		imgSvc := image.NewService(&mockStore,
			image.ServiceParams{
				EditDuration: 50 * time.Millisecond,
				ImageAPI:     "/images/dev/",
				ProxyAPI:     "/non_existent",
			})
		defer imgSvc.Close(context.TODO())

		// two comments for https://radio-t.com
		eng := prepStoreEngine(t)
		b := DataStore{Engine: eng, EditDuration: 50 * time.Millisecond,
			AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

		c := store.Comment{
			ID:        "id-22",
			Text:      `some text <img src="/images/dev/pic1.png"/> xx <img src="/images/dev/pic2.png"/>`,
			Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
			Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:      store.User{ID: "dev", Name: "user name"}, // the author of the dev/ uploads
		}
		_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
		assert.NoError(t, err)
		b.submitImages(c)
		// reply to the first comment with one new image and one existing one
		c = store.Comment{
			ID:       "id-23",
			ParentID: "id-22",
			Text:     `some text <img src="/images/dev/pic2.png"/> xx <img src="/images/dev/pic3.png"/>`,
			Locator:  store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:     store.User{ID: "dev", Name: "user name"},
		}
		_, err = b.Engine.Create(c) // create directly with engine, doesn't call submitImages
		assert.NoError(t, err)
		b.submitImages(c)

		// verify that images are in staging store
		assert.Equal(t, 4, len(mockStore.ResetCleanupTimerCalls()))
		assert.Equal(t, "dev/pic1.png", mockStore.ResetCleanupTimerCalls()[0].ID)
		assert.Equal(t, "dev/pic2.png", mockStore.ResetCleanupTimerCalls()[1].ID)
		assert.Equal(t, "dev/pic2.png", mockStore.ResetCleanupTimerCalls()[2].ID)
		assert.Equal(t, "dev/pic3.png", mockStore.ResetCleanupTimerCalls()[3].ID)
		time.Sleep(b.EditDuration + 100*time.Millisecond)
		// verify that they got into the main store
		assert.Equal(t, 4, len(mockStore.CommitCalls()))
		assert.Equal(t, "dev/pic1.png", mockStore.CommitCalls()[0].ID)
		assert.Equal(t, "dev/pic2.png", mockStore.CommitCalls()[1].ID)
		assert.Equal(t, "dev/pic2.png", mockStore.CommitCalls()[2].ID)
		assert.Equal(t, "dev/pic3.png", mockStore.CommitCalls()[3].ID)

		// delete the first comment
		err = b.Delete(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "id-22", store.SoftDelete)
		assert.NoError(t, err)
		// verify that images are deleted from the main store
		assert.Equal(t, 1, len(mockStore.DeleteCalls()))
		assert.Equal(t, "dev/pic1.png", mockStore.DeleteCalls()[0].ID)

		// delete the second comment
		err = b.Delete(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "id-23", store.SoftDelete)
		assert.NoError(t, err)
		// verify that images are deleted from the main store
		assert.Equal(t, 3, len(mockStore.DeleteCalls()))
		assert.Equal(t, "dev/pic2.png", mockStore.DeleteCalls()[1].ID)
		assert.Equal(t, "dev/pic3.png", mockStore.DeleteCalls()[2].ID)
	})
}

// deleting a comment, by an admin or by its author, removes only the pictures its author uploaded
func TestService_DeleteCommentPictures(t *testing.T) {
	proxied := `<img src="/non_existent?src=` + base64.URLEncoding.EncodeToString([]byte("https://example.com/cat.png")) + `"/>`
	prep := func(t *testing.T) (*DataStore, *image.StoreMock) {
		mockStore := &image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil }}
		imgSvc := image.NewService(mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
		t.Cleanup(func() { imgSvc.Close(context.TODO()) })
		eng := prepStoreEngine(t)
		b := &DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}
		for _, c := range []store.Comment{
			// user1 shows their own upload, user2's upload and a cached external image
			{ID: "u1-a", Text: `<img src="/images/user1/own.png"/> <img src="/images/user2/up.png"/> ` + proxied,
				Locator: store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}, User: store.User{ID: "user1"},
				Timestamp: time.Now()},
			{ID: "u2-b", Text: `<img src="/images/user2/up.png"/>`,
				Locator: store.Locator{URL: "https://radio-t.com/b", SiteID: "radio-t"}, User: store.User{ID: "user2"},
				Timestamp: time.Now().Add(time.Second)},
		} {
			_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
			require.NoError(t, err)
		}
		return b, mockStore
	}

	for _, mode := range []store.DeleteMode{store.HardDelete, store.SoftDelete} {
		t.Run(fmt.Sprintf("admin delete, mode %d", mode), func(t *testing.T) {
			b, mockStore := prep(t)
			require.NoError(t, b.Delete(store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}, "u1-a", mode))
			// user2's upload and the cached external image stay although only the deleted comment shows them on page a
			assert.Equal(t, []string{"user1/own.png"}, deletedImages(mockStore))
			c, err := b.Engine.Get(engine.GetRequest{Locator: store.Locator{URL: "https://radio-t.com/b", SiteID: "radio-t"}, CommentID: "u2-b"})
			require.NoError(t, err)
			assert.Contains(t, c.Text, "/images/user2/up.png", "user2's comment untouched")
		})
	}

	t.Run("user's own delete", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}, "u1-a", EditRequest{Delete: true})
		require.NoError(t, err)
		// user2's upload and the cached external image stay, as on an admin delete
		assert.Equal(t, []string{"user1/own.png"}, deletedImages(mockStore))
	})
}

// editing a picture out of a comment removes it only when its author uploaded it and no other comment on the page shows it
func TestService_EditCommentPictures(t *testing.T) {
	pic := func(id string) string { return `<img src="/images/` + id + `"/>` }
	proxied := `<img src="/non_existent?src=` + base64.URLEncoding.EncodeToString([]byte("https://example.com/cat.png")) + `"/>`
	allPics := pic("user1/own.png") + pic("user1/kept.png") + pic("user1/reused.png") + pic("user2/up.png") + proxied
	locator := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
	prep := func(t *testing.T) (*DataStore, *image.StoreMock) {
		mockStore := &image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil }}
		imgSvc := image.NewService(mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
		t.Cleanup(func() { imgSvc.Close(context.TODO()) })
		eng := prepStoreEngine(t)
		b := &DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}
		now := time.Now()
		for _, c := range []store.Comment{
			{ID: "u1-a", Text: allPics, Locator: locator, User: store.User{ID: "user1"}, Timestamp: now},
			// user2 shows user1's upload on the same page
			{ID: "u2-a", Text: pic("user1/reused.png"), Locator: locator, User: store.User{ID: "user2"}, Timestamp: now.Add(time.Second)},
			// past the edit window
			{ID: "u1-old", Text: pic("user1/old.png"), Locator: locator, User: store.User{ID: "user1"}, Timestamp: now.Add(-2 * time.Hour)},
		} {
			_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
			require.NoError(t, err)
		}
		return b, mockStore
	}

	t.Run("pictures edited out", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(locator, "u1-a", EditRequest{Text: pic("user1/kept.png")})
		require.NoError(t, err)
		// user1/reused.png stays as user2 shows it on the page, user2's upload and the cached external image are not user1's
		assert.Equal(t, []string{"user1/own.png"}, deletedImages(mockStore))
	})

	t.Run("edit keeps every picture", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(locator, "u1-a", EditRequest{Text: allPics + " more text"})
		require.NoError(t, err)
		assert.Empty(t, deletedImages(mockStore))
	})

	t.Run("rejected edit", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(locator, "u1-old", EditRequest{Text: "no picture"})
		require.EqualError(t, err, "too late to edit u1-old")
		_, err = b.EditComment(locator, "u1-old", EditRequest{Delete: true})
		require.EqualError(t, err, "too late to edit u1-old")
		assert.Empty(t, deletedImages(mockStore))
	})
}

// the address of an upload can be pasted into another comment: a picture any other comment of its author shows,
// on whatever page, stays when one of the comments showing it is deleted or edited
func TestService_EditCommentPicturesUsedOnAnotherPage(t *testing.T) {
	pic := func(id string) string { return `<img src="/images/` + id + `"/>` }
	pageA := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
	pageB := store.Locator{URL: "https://radio-t.com/b", SiteID: "radio-t"}
	prep := func(t *testing.T) (*DataStore, *image.StoreMock) {
		mockStore := &image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil }}
		imgSvc := image.NewService(mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
		t.Cleanup(func() { imgSvc.Close(context.TODO()) })
		eng := prepStoreEngine(t)
		b := &DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}
		now := time.Now()
		for _, c := range []store.Comment{
			{ID: "u1-a", Text: pic("user1/first.png"), Locator: pageA, User: store.User{ID: "user1"}, Timestamp: now},
			// the same upload shown again in a new comment on another page, next to an upload of its own
			{ID: "u1-b", Text: pic("user1/first.png") + pic("user1/second.png"), Locator: pageB, User: store.User{ID: "user1"},
				Timestamp: now.Add(time.Second)},
		} {
			_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
			require.NoError(t, err)
		}
		return b, mockStore
	}

	t.Run("second comment deleted", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(pageB, "u1-b", EditRequest{Delete: true})
		require.NoError(t, err)
		assert.Equal(t, []string{"user1/second.png"}, deletedImages(mockStore), "the first comment still shows first.png")
	})

	t.Run("pictures edited out of the second comment", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(pageB, "u1-b", EditRequest{Text: "no pictures"})
		require.NoError(t, err)
		assert.Equal(t, []string{"user1/second.png"}, deletedImages(mockStore), "the first comment still shows first.png")
	})

	t.Run("both comments deleted", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(pageB, "u1-b", EditRequest{Delete: true})
		require.NoError(t, err)
		_, err = b.EditComment(pageA, "u1-a", EditRequest{Delete: true})
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"user1/second.png", "user1/first.png"}, deletedImages(mockStore),
			"a deleted comment keeps no picture")
	})
}

// an admin's delete keeps a picture the author's comment on another page shows, as the author's own delete does
func TestService_DeletePicturesUsedOnAnotherPage(t *testing.T) {
	pic := func(id string) string { return `<img src="/images/` + id + `"/>` }
	pageA := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
	pageB := store.Locator{URL: "https://radio-t.com/b", SiteID: "radio-t"}

	for _, mode := range []store.DeleteMode{store.SoftDelete, store.HardDelete} {
		t.Run(fmt.Sprintf("mode %d", mode), func(t *testing.T) {
			mockStore := &image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())
			eng := prepStoreEngine(t)
			b := &DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}
			now := time.Now()
			for _, c := range []store.Comment{
				{ID: "u1-a", Text: pic("user1/first.png"), Locator: pageA, User: store.User{ID: "user1"}, Timestamp: now},
				// the same upload shown again in a new comment on another page, next to an upload of its own
				{ID: "u1-b", Text: pic("user1/first.png") + pic("user1/second.png"), Locator: pageB, User: store.User{ID: "user1"},
					Timestamp: now.Add(time.Second)},
			} {
				_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
				require.NoError(t, err)
			}

			require.NoError(t, b.Delete(pageB, "u1-b", mode))
			assert.Equal(t, []string{"user1/second.png"}, deletedImages(mockStore), "the first comment still shows first.png")

			require.NoError(t, b.Delete(pageA, "u1-a", mode))
			assert.ElementsMatch(t, []string{"user1/second.png", "user1/first.png"}, deletedImages(mockStore),
				"no comment shows first.png any more")
		})
	}
}

// a comment held for approval keeps the pictures it shows like any other comment of the author, and the author's
// deletion takes the pictures of held comments with the rest
func TestService_PicturesOfHeldComments(t *testing.T) {
	pic := func(id string) string { return `<img src="/images/` + id + `"/>` }
	pageA := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
	pageB := store.Locator{URL: "https://radio-t.com/b", SiteID: "radio-t"}

	tbl := []struct {
		name    string
		act     func(b *DataStore) error
		deleted []string
	}{
		{name: "second comment deleted", deleted: []string{"user1/second.png"},
			act: func(b *DataStore) error {
				_, err := b.EditComment(pageB, "u1-b", EditRequest{Delete: true})
				return err
			}},
		{name: "pictures edited out of the second comment", deleted: []string{"user1/second.png"},
			act: func(b *DataStore) error {
				_, err := b.EditComment(pageB, "u1-b", EditRequest{Text: "no pictures"})
				return err
			}},
		{name: "second comment deleted by an admin", deleted: []string{"user1/second.png"},
			act: func(b *DataStore) error { return b.Delete(pageB, "u1-b", store.SoftDelete) }},
		{name: "author deleted", deleted: []string{"user1/first.png", "user1/second.png", "user1/held.png"},
			act: func(b *DataStore) error { return b.DeleteUser("radio-t", "user1", store.HardDelete) }},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := &image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())
			eng := prepStoreEngine(t)
			b := &DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"),
				ImageService: imgSvc}
			now := time.Now()
			for _, c := range []store.Comment{
				// held for approval, the only comment showing first.png once the second one lets it go, and the
				// only one ever showing held.png
				{ID: "u1-a", Text: pic("user1/first.png") + pic("user1/held.png"), Locator: pageA, User: store.User{ID: "user1"},
					Timestamp: now, PendingApproval: true},
				{ID: "u1-b", Text: pic("user1/first.png") + pic("user1/second.png"), Locator: pageB, User: store.User{ID: "user1"},
					Timestamp: now.Add(time.Second)},
			} {
				_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
				require.NoError(t, err)
			}

			require.NoError(t, tt.act(b))
			assert.ElementsMatch(t, tt.deleted, deletedImages(mockStore),
				"the pictures of the held comment go only with its author")
		})
	}
}

// an admin's delete removes pictures only once the engine has deleted the comment, and only when the page could be read
func TestService_DeletePicturesEngineError(t *testing.T) {
	tbl := []struct {
		name               string
		deleteErr, findErr error
		wantErr            bool
		deleted            []string
	}{
		{name: "delete stored", deleted: []string{"user1/own.png"}},
		{name: "delete fails", deleteErr: errors.New("delete failed"), wantErr: true},
		{name: "page lookup fails", findErr: errors.New("find failed")},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())
			locator := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
			eng := engine.InterfaceMock{
				GetFunc: func(engine.GetRequest) (store.Comment, error) {
					return store.Comment{ID: "c1", Text: `<img src="/images/user1/own.png"/>`, Locator: locator,
						User: store.User{ID: "user1"}, Timestamp: time.Now()}, nil
				},
				FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
					if req.UserID != "" { // the author has no other comments on the site
						return []store.Comment{}, nil
					}
					return nil, tt.findErr
				},
				DeleteFunc: func(engine.DeleteRequest) error { return tt.deleteErr },
			}
			b := DataStore{Engine: &eng, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

			err := b.Delete(locator, "c1", store.SoftDelete)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.ElementsMatch(t, tt.deleted, deletedImages(&mockStore))
		})
	}
}

// a picture is removed only once the engine has stored the edit or the delete, and only when the page could be read
func TestService_EditCommentPicturesEngineError(t *testing.T) {
	tbl := []struct {
		name                          string
		req                           EditRequest
		updateErr, deleteErr, findErr error
		userFindErr                   error // for the lookup of the author's comments on the site
		found                         []store.Comment
		wantErr                       bool
		deleted                       []string
	}{
		{name: "edit stored", req: EditRequest{Text: "no picture"}, deleted: []string{"user1/own.png"}},
		{name: "delete stored", req: EditRequest{Delete: true}, deleted: []string{"user1/own.png"}},
		{name: "update fails", req: EditRequest{Text: "no picture"}, updateErr: errors.New("update failed"), wantErr: true},
		{name: "delete fails", req: EditRequest{Delete: true}, deleteErr: errors.New("delete failed"), wantErr: true},
		{name: "page lookup fails", req: EditRequest{Text: "no picture"}, findErr: errors.New("find failed")},
		{name: "author's comments lookup fails", req: EditRequest{Text: "no picture"}, userFindErr: errors.New("find failed")},
		{name: "stored text shows the picture again", req: EditRequest{Text: "no picture"},
			found: []store.Comment{{ID: "c1", Text: `<img src="/images/user1/own.png"/>`}}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())
			locator := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
			eng := engine.InterfaceMock{
				GetFunc: func(engine.GetRequest) (store.Comment, error) {
					return store.Comment{ID: "c1", Text: `<img src="/images/user1/own.png"/>`, Locator: locator,
						User: store.User{ID: "user1"}, Timestamp: time.Now()}, nil
				},
				FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
					if req.UserID != "" { // the author's comments on the site: none, or the error of the case
						return nil, tt.userFindErr
					}
					return tt.found, tt.findErr
				},
				UpdateFunc: func(store.Comment) error { return tt.updateErr },
				DeleteFunc: func(engine.DeleteRequest) error { return tt.deleteErr },
			}
			b := DataStore{Engine: &eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

			_, err := b.EditComment(locator, "c1", tt.req)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.ElementsMatch(t, tt.deleted, deletedImages(&mockStore))
		})
	}
}

// a picture edited out of a comment before the delayed commit is removed from staging at once, and the
// commit, which reads the comment's current text, moves only the pictures the comment still shows
func TestService_EditCommentPicturesStaged(t *testing.T) {
	fs := &image.FileSystem{Location: t.TempDir(), Staging: t.TempDir()}
	imgSvc := image.NewService(fs, image.ServiceParams{EditDuration: time.Hour, ImageAPI: "/images/", ProxyAPI: "/non_existent"})
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

	for _, id := range []string{"user1/gone.png", "user1/kept.png"} {
		require.NoError(t, fs.Save(id, []byte("image data"))) // uploaded, in staging
	}
	locator := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
	id, err := b.Create(store.Comment{Text: `<img src="/images/user1/gone.png"/> <img src="/images/user1/kept.png"/>`,
		Locator: locator, User: store.User{ID: "user1", Name: "user1"}}) // queues the commit for EditDuration
	require.NoError(t, err)

	_, err = b.EditComment(locator, id, EditRequest{Text: `<img src="/images/user1/kept.png"/>`})
	require.NoError(t, err)
	_, err = fs.Load("user1/gone.png")
	require.Error(t, err, "the picture edited out is removed from staging")

	imgSvc.Close(context.Background()) // commits the queued pictures without waiting out EditDuration
	_, err = os.Stat(filepath.Join(fs.Location, "user1", "kept.png"))
	require.NoError(t, err, "the picture the comment still shows is committed")
	_, err = fs.Load("user1/gone.png")
	assert.Error(t, err, "the picture edited out is not committed")
}

// the external images a comment shows through the image proxy are fetched for a stored comment only, and those an
// edit adds to an imported comment, which has no delayed commit, are committed once fetched
func TestService_CommentExternalPictures(t *testing.T) {
	const proxyAPI = "https://remark42.example/api/v1/img"
	pic, err := os.ReadFile("../image/testdata/circles.png")
	require.NoError(t, err)
	proxied := func(imgURL string) string {
		return `<img src="` + proxyAPI + "?src=" + base64.URLEncoding.EncodeToString([]byte(imgURL)) + `"/>`
	}
	prep := func(t *testing.T) (*DataStore, *image.FileSystem, func() []string) {
		fs := &image.FileSystem{Location: t.TempDir(), Staging: t.TempDir()}
		var mu sync.Mutex
		var fetched []string
		imgSvc := image.NewService(fs, image.ServiceParams{EditDuration: time.Hour, ImageAPI: "/images/", ProxyAPI: proxyAPI,
			MaxSize: 1 << 20, FetchExternal: func(_ context.Context, imgURL string) ([]byte, error) {
				mu.Lock()
				defer mu.Unlock()
				fetched = append(fetched, imgURL)
				return pic, nil
			}})
		t.Cleanup(func() { imgSvc.Close(context.Background()) })
		eng := prepStoreEngine(t)
		b := &DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}
		return b, fs, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), fetched...)
		}
	}

	t.Run("a comment the store refuses has nothing fetched", func(t *testing.T) {
		b, _, fetched := prep(t)
		locator := store.Locator{URL: "https://radio-t.com/ro", SiteID: "radio-t"}
		require.NoError(t, b.SetReadOnly(locator, true))
		_, err := b.Create(store.Comment{Text: proxied("https://images.example/ro.png"), Locator: locator,
			User: store.User{ID: "user1", Name: "user1"}})
		require.Error(t, err)
		require.Never(t, func() bool { return len(fetched()) > 0 }, 300*time.Millisecond, 10*time.Millisecond)
	})

	t.Run("an image an edit adds to an imported comment is committed", func(t *testing.T) {
		b, fs, fetched := prep(t)
		locator := store.Locator{URL: "https://radio-t.com/imported", SiteID: "radio-t"}
		id, err := b.Create(store.Comment{Text: "imported", Locator: locator, Imported: true, Timestamp: time.Now(),
			User: store.User{ID: "user1", Name: "user1"}})
		require.NoError(t, err)
		_, err = b.EditComment(locator, id, EditRequest{Text: proxied("https://images.example/added.png")})
		require.NoError(t, err)
		imgID, err := image.CachedImgID("https://images.example/added.png")
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			_, err := os.Stat(filepath.Join(fs.Location, imgID))
			return err == nil
		}, 30*time.Second, 10*time.Millisecond, "the image is committed, fetched %v", fetched())
	})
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

func TestService_DeleteUserPictures(t *testing.T) {
	for _, mode := range []store.DeleteMode{store.HardDelete, store.SoftDelete} {
		t.Run(fmt.Sprintf("mode %d", mode), func(t *testing.T) {
			mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())

			eng := prepStoreEngine(t)
			b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

			ts := time.Date(2018, 12, 20, 15, 18, 22, 0, time.UTC)
			for _, c := range []store.Comment{
				{ID: "u1-a", Text: `<img src="/images/user1/own1.png"/> <img src="/images/user1/shared.png"/>`,
					Locator: store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}, User: store.User{ID: "user1"}},
				{ID: "u1-b", Text: `<img src="/images/user1/own2.png"/> <img src="/images/user1/own1.png"/>`,
					Locator: store.Locator{URL: "https://radio-t.com/b", SiteID: "radio-t"}, User: store.User{ID: "user1"}},
				{ID: "u2-a", Text: `<img src="/images/user2/other.png"/> <img src="/images/user1/shared.png"/>`,
					Locator: store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}, User: store.User{ID: "user2"}},
				{ID: "u2-c", Text: `<img src="/images/user2/other2.png"/>`,
					Locator: store.Locator{URL: "https://radio-t.com/c", SiteID: "radio-t"}, User: store.User{ID: "user2"}},
				// user1 shows user2's upload and a cached external image on a page where nobody else uses them
				{ID: "u1-d", Text: `<img src="/images/user2/other2.png"/> <img src="/non_existent?src=` +
					base64.URLEncoding.EncodeToString([]byte("https://example.com/cat.png")) + `"/>`,
					Locator: store.Locator{URL: "https://radio-t.com/d", SiteID: "radio-t"}, User: store.User{ID: "user1"}},
			} {
				c.Timestamp = ts
				ts = ts.Add(time.Minute)
				_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
				require.NoError(t, err)
			}

			require.NoError(t, b.DeleteUser("radio-t", "user1", mode))

			deleted := deletedImages(&mockStore)
			// only user1's own uploads go: user1/shared.png stays as user2 reuses it on the same page,
			// user2's upload and the cached external image stay although only user1 shows them on page d
			assert.ElementsMatch(t, []string{"user1/own1.png", "user1/own2.png"}, deleted)

			u2, err := b.User("radio-t", "user2", 0, 0, store.User{})
			require.NoError(t, err)
			require.Len(t, u2, 2)
			for _, c := range u2 {
				assert.Contains(t, c.Text, "/images/user2/", "user2's comments untouched")
			}
		})
	}
}

func TestService_DeleteUserPicturesNoComments(t *testing.T) {
	mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
		ResetCleanupTimerFunc: func(string) error { return nil }}
	imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
	defer imgSvc.Close(context.TODO())

	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

	require.NoError(t, b.DeleteUser("radio-t", "no-such-user", store.HardDelete))
	assert.Empty(t, mockStore.DeleteCalls())
}

func TestService_DeleteUserPicturesEngine(t *testing.T) {
	// the user's comments come in pages, each page asked for with a growing skip
	pages := [][]store.Comment{
		{{ID: "c1", Text: `<img src="/images/user1/p1.png"/>`, Locator: store.Locator{SiteID: "s", URL: "u1"}, User: store.User{ID: "user1"}}},
		{{ID: "c2", Text: `<img src="/images/user1/p2.png"/>`, Locator: store.Locator{SiteID: "s", URL: "u2"}, User: store.User{ID: "user1"}}},
	}
	findFn := func(req engine.FindRequest) []store.Comment {
		if req.UserID == "" { // page lookup
			for _, p := range pages {
				if p[0].Locator.URL == req.Locator.URL {
					return p
				}
			}
			return nil
		}
		if req.Skip < len(pages) {
			return pages[req.Skip]
		}
		return []store.Comment{}
	}

	tbl := []struct {
		name      string
		findErr   error
		deleteErr error
		wantErr   bool
		deleted   []string
	}{
		{name: "all pages", deleted: []string{"user1/p1.png", "user1/p2.png"}},
		{name: "engine delete fails", deleteErr: errors.New("delete failed"), wantErr: true, deleted: []string{}},
		{name: "find fails", findErr: errors.New("find failed"), deleted: []string{}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())
			eng := engine.InterfaceMock{
				FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
					if tt.findErr != nil {
						return nil, tt.findErr
					}
					return findFn(req), nil
				},
				DeleteFunc: func(engine.DeleteRequest) error { return tt.deleteErr },
			}
			b := DataStore{Engine: &eng, ImageService: imgSvc}

			err := b.DeleteUser("s", "user1", store.HardDelete)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Len(t, eng.DeleteCalls(), 1, "comments deleted even when the picture lookup fails")
			deleted := deletedImages(&mockStore)
			assert.ElementsMatch(t, tt.deleted, deleted)
		})
	}

	t.Run("engine ignores skip", func(t *testing.T) {
		mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil }}
		imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
		defer imgSvc.Close(context.TODO())
		userFinds := 0
		eng := engine.InterfaceMock{
			FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
				if req.UserID == "" {
					return nil, nil
				}
				userFinds++
				if userFinds > 5 {
					return nil, errors.New("paging never stopped")
				}
				return []store.Comment{pages[0][0], pages[1][0]}, nil // every comment, whatever the skip
			},
			DeleteFunc: func(engine.DeleteRequest) error { return nil },
		}
		b := DataStore{Engine: &eng, ImageService: imgSvc}

		require.NoError(t, b.DeleteUser("s", "user1", store.HardDelete))
		assert.Equal(t, 2, userFinds, "second page brings nothing new and ends the paging")
		deleted := deletedImages(&mockStore)
		assert.ElementsMatch(t, []string{"user1/p1.png", "user1/p2.png"}, deleted)
	})
}

// deletedImages lists the IDs of the pictures removed from the image store
func deletedImages(m *image.StoreMock) []string {
	res := make([]string, 0, len(m.DeleteCalls()))
	for _, call := range m.DeleteCalls() {
		res = append(res, call.ID)
	}
	return res
}

func TestService_submitImages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mockStore := image.StoreMock{
			CommitFunc:            func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		imgSvc := image.NewService(&mockStore,
			image.ServiceParams{
				EditDuration: 50 * time.Millisecond,
				ImageAPI:     "/images/dev/",
				ProxyAPI:     "/non_existent",
			})
		defer imgSvc.Close(context.TODO())

		// two comments for https://radio-t.com
		eng := prepStoreEngine(t)
		b := DataStore{Engine: eng, EditDuration: 50 * time.Millisecond,
			AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

		c := store.Comment{
			ID:        "id-22",
			Text:      `some text <img src="/images/dev/pic1.png"/> xx <img src="/images/dev/pic2.png"/>`,
			Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
			Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:      store.User{ID: "user1", Name: "user name"},
		}
		_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
		assert.NoError(t, err)

		b.submitImages(c)
		assert.Equal(t, 2, len(mockStore.ResetCleanupTimerCalls()))
		assert.Equal(t, "dev/pic1.png", mockStore.ResetCleanupTimerCalls()[0].ID)
		assert.Equal(t, "dev/pic2.png", mockStore.ResetCleanupTimerCalls()[1].ID)
		time.Sleep(b.EditDuration + 100*time.Millisecond)
		assert.Equal(t, 2, len(mockStore.CommitCalls()))
		assert.Equal(t, "dev/pic1.png", mockStore.CommitCalls()[0].ID)
		assert.Equal(t, "dev/pic2.png", mockStore.CommitCalls()[1].ID)
	})
}

// the pictures of a comment that can't be read when they are due are committed as the comment had them when it was
// submitted, except the ones removed from it since; an upload no comment uses is still cleaned up
func TestService_submitImages_CommentUnreadable(t *testing.T) {
	const editDuration = 5 * time.Minute
	const kept, removed, unused = "user1/kept", "user1/removed", "user1/unused"
	img := func(id string) string { return `<img src="/api/v1/picture/` + id + `">` }

	tests := []struct {
		name    string
		change  func(t *testing.T, b *DataStore, locator store.Locator)
		saved   []string
		cleaned []string
	}{
		{name: "unreadable when due",
			saved: []string{kept, removed}, cleaned: []string{unused}},
		{name: "one picture removed by an edit",
			change: func(t *testing.T, b *DataStore, locator store.Locator) {
				_, err := b.EditComment(locator, "id-pics", EditRequest{Text: img(kept), Orig: img(kept)})
				require.NoError(t, err)
			},
			saved: []string{kept}, cleaned: []string{removed, unused}},
		{name: "comment deleted",
			change: func(t *testing.T, b *DataStore, locator store.Locator) {
				require.NoError(t, b.Delete(locator, "id-pics", store.SoftDelete))
			},
			cleaned: []string{kept, removed, unused}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			eng := prepStoreEngine(t)
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				imgStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
				imgSvc := image.NewService(imgStore, image.ServiceParams{EditDuration: editDuration, ImageAPI: "/api/v1/picture/"})
				var failing atomic.Bool
				flaky := &unreadableEngine{Interface: eng, failing: &failing}
				b := &DataStore{Engine: flaky, EditDuration: editDuration, AdminStore: admin.NewStaticKeyStore("secret 123"),
					ImageService: imgSvc}

				for _, id := range []string{kept, removed, unused} {
					require.NoError(t, imgStore.Save(id, []byte("img")))
					staged := filepath.Join(imgStore.Staging, id)
					require.NoError(t, os.Chtimes(staged, time.Now(), time.Now())) // the clock of the test, not the real one
				}
				locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
				_, err := b.Create(store.Comment{ID: "id-pics", Text: img(kept) + img(removed), Locator: locator,
					User: store.User{ID: "user1", Name: "user name"}})
				require.NoError(t, err)
				if tt.change != nil {
					tt.change(t, b, locator)
				}

				failing.Store(true)
				ctx, cancel := context.WithCancel(t.Context())
				var wg sync.WaitGroup
				wg.Go(func() { imgSvc.Cleanup(ctx) })
				time.Sleep(4 * editDuration) // the commit after one, the cleanups after 1.5 and 3
				cancel()
				wg.Wait()
				imgSvc.Close(context.Background())

				for _, id := range tt.saved {
					assert.FileExists(t, filepath.Join(imgStore.Location, id), "saved")
				}
				for _, id := range tt.cleaned {
					_, err := imgStore.Load(id)
					assert.Error(t, err, "%s is removed", id)
				}
			})
		})
	}
}

// unreadableEngine is an engine that can't read a comment while failing is set, as a remote one that is down
type unreadableEngine struct {
	engine.Interface
	failing *atomic.Bool
}

func (e *unreadableEngine) Get(req engine.GetRequest) (store.Comment, error) {
	if e.failing.Load() {
		return store.Comment{}, errors.New("store is down")
	}
	return e.Interface.Get(req)
}

// a comment held for approval keeps its staged pictures over a restart, as any other comment does
func TestService_ResubmitStagingImagesHeldComment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mockStore := image.StoreMock{
			InfoFunc: func() (image.StoreInfo, error) {
				return image.StoreInfo{FirstStagingImageTS: time.Time{}.Add(time.Second)}, nil
			},
			CommitFunc:            func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		imgSvc := image.NewService(&mockStore, image.ServiceParams{EditDuration: 10 * time.Millisecond,
			ImageAPI: "http://127.0.0.1:8080/api/v1/picture/", ProxyAPI: "http://127.0.0.1:8080/api/v1/img"})
		defer imgSvc.Close(context.TODO())

		eng := prepStoreEngine(t)
		b := DataStore{Engine: eng, EditDuration: 10 * time.Millisecond, ImageService: imgSvc}
		_, err := b.Engine.Create(store.Comment{
			ID: "held", PendingApproval: true,
			Text: `<img src="http://127.0.0.1:8080/api/v1/picture/dev_user/bqf122eq9r8ad657n3ng" alt="a.jpg">` +
				`<img src="http://127.0.0.1:8080/api/v1/picture/dev_user/bqf321eq9r8ad657n3ng" alt="b.png">`,
			Timestamp: time.Date(2017, 12, 20, 15, 18, 23, 0, time.UTC),
			Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:      store.User{ID: "user1", Name: "user name"},
		})
		require.NoError(t, err)

		require.NoError(t, resubmitStagingImages(&b, []string{"radio-t"}))
		time.Sleep(b.EditDuration + time.Millisecond*100) // the fake clock of the bubble, see TestService_ResubmitStagingImages

		committed := make([]string, 0, len(mockStore.CommitCalls()))
		for _, c := range mockStore.CommitCalls() {
			committed = append(committed, c.ID)
		}
		assert.Equal(t, []string{
			"dev_user/bqf122eq9r8ad657n3ng", "dev_user/bqf321eq9r8ad657n3ng", // right away
			"dev_user/bqf122eq9r8ad657n3ng", "dev_user/bqf321eq9r8ad657n3ng", // at the end of the edit window
		}, committed, "the pictures of the held comment are committed")
	})
}

func TestService_ResubmitStagingImages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mockStore := image.StoreMock{
			InfoFunc: func() (image.StoreInfo, error) {
				return image.StoreInfo{FirstStagingImageTS: time.Time{}.Add(time.Second)}, nil
			},
			CommitFunc: func(string) error {
				return nil
			},
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		imgSvc := image.NewService(&mockStore,
			image.ServiceParams{
				EditDuration: 10 * time.Millisecond,
				ImageAPI:     "http://127.0.0.1:8080/api/v1/picture/",
				ProxyAPI:     "http://127.0.0.1:8080/api/v1/img",
			})
		defer imgSvc.Close(context.TODO())

		eng := prepStoreEngine(t)
		b := DataStore{Engine: eng, EditDuration: 10 * time.Millisecond, ImageService: imgSvc}

		// create comment with three images without preparing it properly
		comment := store.Comment{
			ID: "id-0",
			Text: `<img src="http://127.0.0.1:8080/api/v1/picture/dev_user/bqf122eq9r8ad657n3ng" alt="startrails_01.jpg"><br/>
               <img src="http://127.0.0.1:8080/api/v1/picture/dev_user/bqf321eq9r8ad657n3ng" alt="cat.png"><br/>
               <img src="http://127.0.0.1:8080/api/v1/img?src=aHR0cHM6Ly9ob21lcGFnZXMuY2FlLndpc2MuZWR1L35lY2U1MzMvaW1hZ2VzL2JvYXQucG5n" alt="cat.png"><br/>
               <img src="https://homepages.cae.wisc.edu/~ece533/images/boat.png" alt="boat.png">`,
			Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
			Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:      store.User{ID: "user1", Name: "user name"},
		}
		_, err := b.Engine.Create(comment)
		require.NoError(t, err)

		// resubmit single comment with three images, of which two are in staging storage
		err = resubmitStagingImages(&b, []string{"radio-t"})
		assert.NoError(t, err)
		assert.Equal(t, 3, len(mockStore.CommitCalls()), "committed right away")

		// wait for Submit goroutine to commit image
		time.Sleep(b.EditDuration + time.Millisecond*100)

		assert.Equal(t, 1, len(mockStore.InfoCalls()))
		assert.Equal(t, 6, len(mockStore.CommitCalls()), "committed again at the end of the edit window")

		// empty answer
		mockStoreEmpty := image.StoreMock{InfoFunc: func() (image.StoreInfo, error) {
			return image.StoreInfo{FirstStagingImageTS: time.Time{}}, nil
		}}
		imgSvcEmpty := image.NewService(&mockStoreEmpty,
			image.ServiceParams{
				EditDuration: 10 * time.Millisecond,
				ImageAPI:     "http://127.0.0.1:8080/api/v1/picture/",
			})
		defer imgSvcEmpty.Close(context.TODO())
		engEmpty := engine.InterfaceMock{
			InfoFunc: func(req engine.InfoRequest) ([]store.PostInfo, error) {
				return []store.PostInfo{{URL: "https://" + req.Locator.SiteID}}, nil
			},
			FindFunc: func(engine.FindRequest) ([]store.Comment, error) { return nil, nil },
		}
		bEmpty := DataStore{Engine: &engEmpty, EditDuration: 10 * time.Millisecond, ImageService: imgSvcEmpty}

		// with nothing staged, resubmit goes through the comments still in their edit window only
		err = resubmitStagingImages(&bEmpty, []string{"radio-t", "non_existent"})
		assert.NoError(t, err)
		require.Len(t, engEmpty.FindCalls(), 2)
		assert.Equal(t, store.Locator{SiteID: "radio-t", URL: "https://radio-t"}, engEmpty.FindCalls()[0].Req.Locator)
		assert.Equal(t, "non_existent", engEmpty.FindCalls()[1].Req.Locator.SiteID)

		assert.Equal(t, 1, len(mockStore.InfoCalls()))

		// error from image storage
		mockStoreError := image.StoreMock{InfoFunc: func() (image.StoreInfo, error) {
			return image.StoreInfo{}, fmt.Errorf("mock_err")
		}}
		imgSvcError := image.NewService(&mockStoreError,
			image.ServiceParams{
				EditDuration: 10 * time.Millisecond,
				ImageAPI:     "http://127.0.0.1:8080/api/v1/picture/",
			})
		defer imgSvcError.Close(context.TODO())
		bError := DataStore{Engine: eng, EditDuration: 10 * time.Millisecond, ImageService: imgSvcError}

		// resubmit will receive error from image storage and should return it
		err = resubmitStagingImages(&bError, []string{"radio-t"})
		assert.EqualError(t, err, "mock_err")

		assert.Equal(t, 1, len(mockStore.InfoCalls()))
		assert.Equal(t, 3, len(mockStore.ResetCleanupTimerCalls()))
		assert.Equal(t, "dev_user/bqf122eq9r8ad657n3ng", mockStore.ResetCleanupTimerCalls()[0].ID)
		assert.Equal(t, "dev_user/bqf321eq9r8ad657n3ng", mockStore.ResetCleanupTimerCalls()[1].ID)
		assert.Equal(t, "cached_images/12318fbd4c55e9d177b8b5ae197bc89c5afd8e07-a41fcb00643f28d700504256ec81cbf2e1aac53e", mockStore.ResetCleanupTimerCalls()[2].ID)
	})
}

// TestService_ResubmitStagingImages_CommitFails restarts twice while the permanent location can't be written, then
// once more with it writable, and checks the image of the comment is kept until it is committed
func TestService_ResubmitStagingImages_CommitFails(t *testing.T) {
	const used, unused = "user1/used", "user1/unused"
	dir := t.TempDir()
	imgStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
	staged := func(id string) string { return filepath.Join(imgStore.Staging, id) }
	posted := time.Now().Add(-time.Hour)
	stage := func(id string) {
		require.NoError(t, imgStore.Save(id, []byte("img")))
		require.NoError(t, os.Chtimes(staged(id), posted, posted))
	}
	// a file in place of the permanent location fails every commit, for any user the tests run as
	require.NoError(t, os.WriteFile(imgStore.Location, nil, 0o600))

	eng := prepStoreEngine(t)
	_, err := eng.Create(store.Comment{
		ID: "id-0", Text: `<img src="/api/v1/picture/` + used + `">`, Timestamp: posted,
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, User: store.User{ID: "user1", Name: "user name"},
	})
	require.NoError(t, err)

	const editDuration = 20 * time.Millisecond
	// restart recovers the staged images and runs the cleanup until check, polled, returns true
	restart := func(check func() bool, msg string) {
		imgSvc := image.NewService(imgStore, image.ServiceParams{EditDuration: editDuration, ImageAPI: "/api/v1/picture/"})
		defer imgSvc.Close(context.Background())
		b := DataStore{Engine: eng, EditDuration: editDuration, ImageService: imgSvc}
		require.NoError(t, resubmitStagingImages(&b, []string{"radio-t"}))
		ctx, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() { imgSvc.Cleanup(ctx) })
		defer wg.Wait()
		defer cancel()
		require.Eventually(t, check, 30*time.Second, 5*time.Millisecond, msg)
	}

	stage(used)
	for range 2 {
		stage(unused)
		restart(func() bool { _, e := os.Stat(staged(unused)); return os.IsNotExist(e) }, "unused image is removed")
		require.FileExists(t, staged(used), "the cleanup that removed the unused image keeps the comment's one")
	}

	require.NoError(t, os.Remove(imgStore.Location))
	restart(func() bool { _, e := os.Stat(filepath.Join(imgStore.Location, used)); return e == nil }, "image is committed")
	data, err := imgStore.Load(used)
	require.NoError(t, err)
	assert.Equal(t, []byte("img"), data)
}

// TestService_ResubmitStagingImages_StagedAfterComment checks the images of a comment are resubmitted
// although their staging time is later than the comment's own, as it always is once the comment's
// submit has reset their cleanup timers
func TestService_ResubmitStagingImages_StagedAfterComment(t *testing.T) {
	const editDuration = 5 * time.Minute
	const imageAPI = "http://127.0.0.1:8080/api/v1/picture/"

	// prep returns a data store with a comment posted age ago, holding one staged picture whose staging
	// time is stagedAfter after the comment's, and a check whether that picture is committed
	prep := func(t *testing.T, age, stagedAfter time.Duration) (b *DataStore, committed func() bool) {
		t.Helper()
		eng := prepStoreEngine(t)
		dir := t.TempDir()
		fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
		imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: editDuration, ImageAPI: imageAPI})
		t.Cleanup(func() { imgSvc.Close(context.Background()) })

		const picID = "dev_user/pic1"
		require.NoError(t, fsStore.Save(picID, []byte("picture")))
		ts := time.Now().Add(-age)
		stagedTS := ts.Add(stagedAfter)
		require.NoError(t, os.Chtimes(filepath.Join(fsStore.Staging, picID), stagedTS, stagedTS))
		_, err := eng.Create(store.Comment{
			ID:        "id-pic",
			Text:      `<img src="` + imageAPI + picID + `">`,
			Timestamp: ts,
			Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:      store.User{ID: "dev_user", Name: "dev user"},
		})
		require.NoError(t, err)

		b = &DataStore{Engine: eng, EditDuration: editDuration, ImageService: imgSvc}
		committed = func() bool {
			_, err := os.Stat(filepath.Join(fsStore.Location, picID))
			return err == nil
		}
		return b, committed
	}

	t.Run("comment in its edit window", func(t *testing.T) {
		b, committed := prep(t, time.Minute, time.Second)
		require.NoError(t, resubmitStagingImages(b, []string{"radio-t"}))
		assert.True(t, committed(), "picture committed right away")
	})

	t.Run("comment past its edit window", func(t *testing.T) {
		b, committed := prep(t, 2*editDuration, time.Second)
		require.NoError(t, resubmitStagingImages(b, []string{"radio-t"}))
		assert.True(t, committed(), "picture committed right away")
	})

	t.Run("picture staged just after its comment's edit window", func(t *testing.T) {
		// a submit after a restart can reset the staging time just as the comment's window ends
		b, committed := prep(t, 3*editDuration, editDuration+time.Second)
		require.NoError(t, resubmitStagingImages(b, []string{"radio-t"}))
		assert.True(t, committed(), "picture committed right away")
	})
}

// stalledImageStore is a file system store whose commits hang until release is closed and fail then
type stalledImageStore struct {
	*image.FileSystem
	stalled chan string // gets the id of each commit that hangs
	release chan struct{}
}

func (s *stalledImageStore) Commit(id string) error {
	s.stalled <- id
	<-s.release
	return errors.New("stalled")
}

// TestService_ResubmitStagingImages_ShownWhileStalled shows a picture once more long after its comment was posted, while
// its commit is stalled, and checks the comment is still found after a restart
func TestService_ResubmitStagingImages_ShownWhileStalled(t *testing.T) {
	const picID, editDuration = "dev_user/pic1", 5 * time.Minute
	ids := func() []string { return []string{picID} }
	tests := []struct {
		name string
		show func(svc *image.Service)
	}{
		{"in a preview", func(svc *image.Service) { assert.NoError(t, svc.ResetCleanupTimer(picID)) }},
		{"in a comment deleted since", func(svc *image.Service) { svc.Submit(ids) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
			posted := time.Now().Add(-2*editDuration - time.Minute)
			eng := prepStoreEngine(t)
			_, err := eng.Create(store.Comment{
				ID: "id-pic", Text: `<img src="/api/v1/picture/` + picID + `">`, Timestamp: posted,
				Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, User: store.User{ID: "dev_user", Name: "dev user"},
			})
			require.NoError(t, err)
			require.NoError(t, fsStore.Save(picID, []byte("picture")))

			stalledStore := &stalledImageStore{FileSystem: fsStore, stalled: make(chan string, 2), release: make(chan struct{})}
			stalledSvc := image.NewService(stalledStore, image.ServiceParams{EditDuration: time.Millisecond})
			defer stalledSvc.Close(context.Background())
			defer close(stalledStore.release)
			stalledSvc.Submit(ids)
			require.Equal(t, picID, <-stalledStore.stalled)
			require.NoError(t, os.Chtimes(filepath.Join(fsStore.Staging, picID), posted, posted))
			tt.show(stalledSvc)

			imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: editDuration, ImageAPI: "/api/v1/picture/"})
			defer imgSvc.Close(context.Background())
			b := DataStore{Engine: eng, EditDuration: editDuration, ImageService: imgSvc}
			require.NoError(t, resubmitStagingImages(&b, []string{"radio-t"}))
			assert.FileExists(t, filepath.Join(fsStore.Location, picID), "the recovery finds the comment and commits its picture")
		})
	}
}

// TestService_ResubmitStagingImages_SharedWithNewerComment restarts while the permanent location can't be written and a
// newer comment, read first, shows the picture of an older one. The newer comment is deleted before the next restart,
// which has to find the older one, also if that one couldn't be read on the first restart
func TestService_ResubmitStagingImages_SharedWithNewerComment(t *testing.T) {
	const picID, editDuration = "dev_user/pic1", 5 * time.Minute
	newer := store.Locator{SiteID: "radio-t", URL: "https://radio-t.com/b"}
	sameSite := store.Locator{SiteID: "radio-t", URL: "https://radio-t.com/a"} // the store lists it after /b
	otherSite := store.Locator{SiteID: "other", URL: "https://other.com/a"}
	tests := []struct {
		name   string
		older  store.Locator
		unread store.Locator // the request for it fails on the first restart
	}{
		{name: "on the same site", older: sameSite},
		{name: "on another site", older: otherSite},
		{name: "in a post not read", older: sameSite, unread: sameSite},
		{name: "on a site not read", older: otherSite, unread: store.Locator{SiteID: "other"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
			// a file in place of the permanent location fails every commit, for any user the tests run as
			require.NoError(t, os.WriteFile(fsStore.Location, nil, 0o600))
			eng, err := engine.NewBoltDB(bolt.Options{NoSync: true},
				engine.BoltSite{FileName: filepath.Join(dir, "radio-t.db"), SiteID: "radio-t"},
				engine.BoltSite{FileName: filepath.Join(dir, "other.db"), SiteID: "other"})
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, eng.Close()) })

			now := time.Now()
			posted := now.Add(-2*editDuration - 2*time.Minute)
			for locator, ts := range map[store.Locator]time.Time{tt.older: posted, newer: now.Add(-time.Minute)} {
				_, err = eng.Create(store.Comment{ID: "id-pic", Text: `<img src="/api/v1/picture/` + picID + `">`, Timestamp: ts,
					Locator: locator, User: store.User{ID: "dev_user", Name: "dev user"}})
				require.NoError(t, err)
			}
			require.NoError(t, fsStore.Save(picID, []byte("picture")))
			require.NoError(t, os.Chtimes(filepath.Join(fsStore.Staging, picID), posted, posted))

			unread := tt.unread
			failing := &engine.InterfaceMock{
				InfoFunc: func(req engine.InfoRequest) ([]store.PostInfo, error) {
					if req.Locator == unread {
						return nil, errors.New("not read")
					}
					return eng.Info(req)
				},
				FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
					if req.Locator == unread {
						return nil, errors.New("not read")
					}
					return eng.Find(req)
				},
				GetFunc: eng.Get,
			}
			restart := func() error {
				imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: editDuration, ImageAPI: "/api/v1/picture/",
					ProxyAPI: "/api/v1/img"})
				// a stop commits what is submitted, so it waits for the end of the test
				t.Cleanup(func() { imgSvc.Close(context.Background()) })
				b := DataStore{Engine: failing, EditDuration: editDuration, ImageService: imgSvc}
				return resubmitStagingImages(&b, []string{"radio-t", "other"})
			}

			err = restart()
			if tt.unread == (store.Locator{}) {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "not read")
			}

			unread = store.Locator{}
			require.NoError(t, eng.Delete(engine.DeleteRequest{Locator: newer, CommentID: "id-pic", DeleteMode: store.HardDelete}))
			require.NoError(t, os.Remove(fsStore.Location))
			require.NoError(t, restart())
			assert.FileExists(t, filepath.Join(fsStore.Location, picID), "the recovery finds the older comment and commits its picture")
		})
	}
}

// TestService_ResubmitStagingImages_WindowEndsMeanwhile checks the external image of a comment is fetched although its edit
// window ends during the commit of the comment before it
func TestService_ResubmitStagingImages_WindowEndsMeanwhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const editDuration, externalURL = 5 * time.Minute, "https://example.com/cat.png"
		mockStore := &image.StoreMock{
			CommitFunc: func(id string) error {
				if id == "dev_user/slow" {
					time.Sleep(editDuration - time.Second)
				}
				return nil
			},
			ResetCleanupTimerFunc: func(string) error { return nil },
			LoadFunc:              func(string) ([]byte, error) { return nil, errors.New("not stored") },
		}
		var fetched []string
		imgSvc := image.NewService(mockStore, image.ServiceParams{EditDuration: editDuration, ImageAPI: "/api/v1/picture/",
			ProxyAPI: "/api/v1/img", FetchExternal: func(_ context.Context, imgURL string) ([]byte, error) {
				fetched = append(fetched, imgURL)
				return nil, errors.New("not found")
			}})
		defer imgSvc.Close(context.Background())
		eng := prepStoreEngine(t)
		for postURL, img := range map[string]string{ // the store lists /b first
			"https://radio-t.com/b": "/api/v1/picture/dev_user/slow",
			"https://radio-t.com/a": "/api/v1/img?src=" + base64.URLEncoding.EncodeToString([]byte(externalURL)),
		} {
			_, err := eng.Create(store.Comment{ID: "id-pic", Text: `<img src="` + img + `">`, Timestamp: time.Now().Add(-time.Minute),
				Locator: store.Locator{SiteID: "radio-t", URL: postURL}, User: store.User{ID: "dev_user", Name: "dev user"}})
			require.NoError(t, err)
		}

		b := DataStore{Engine: eng, EditDuration: editDuration, ImageService: imgSvc}
		require.NoError(t, b.ResubmitStagingImagesSince([]string{"radio-t"}, time.Time{}))
		synctest.Wait()
		assert.Equal(t, []string{externalURL}, fetched)
	})
}

// TestService_ResubmitStagingImages_EditAfterRestart checks a picture added by editing a comment after a
// restart is committed, although nothing was staged when the server started, as after a graceful stop
func TestService_ResubmitStagingImages_EditAfterRestart(t *testing.T) {
	const imageAPI = "http://127.0.0.1:8080/api/v1/picture/"
	eng := prepStoreEngine(t)
	dir := t.TempDir()
	fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
	imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: 5 * time.Minute, ImageAPI: imageAPI})
	defer imgSvc.Close(context.Background())
	b := DataStore{Engine: eng, EditDuration: 5 * time.Minute, ImageService: imgSvc}

	// a comment posted a minute before the restart, whose first picture was committed at the stop
	require.NoError(t, fsStore.Save("dev_user/pic1", []byte("picture 1")))
	require.NoError(t, fsStore.Commit("dev_user/pic1"))
	comment := store.Comment{
		ID:        "id-pic",
		Text:      `<img src="` + imageAPI + `dev_user/pic1">`,
		Timestamp: time.Now().Add(-time.Minute),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "dev_user", Name: "dev user"},
	}
	_, err := eng.Create(comment)
	require.NoError(t, err)

	require.NoError(t, resubmitStagingImages(&b, []string{"radio-t"}))

	// the comment is edited after the restart to add a second picture
	require.NoError(t, fsStore.Save("dev_user/pic2", []byte("picture 2")))
	comment.Text += `<img src="` + imageAPI + `dev_user/pic2">`
	require.NoError(t, eng.Update(comment))

	imgSvc.Close(context.Background()) // commits submitted images without waiting
	for _, id := range []string{"dev_user/pic1", "dev_user/pic2"} {
		_, err = os.Stat(filepath.Join(fsStore.Location, id))
		assert.NoError(t, err, "%s committed", id)
	}
}

func TestService_ResubmitStagingImages_EngineError(t *testing.T) {
	mockStore := image.StoreMock{InfoFunc: func() (image.StoreInfo, error) {
		return image.StoreInfo{FirstStagingImageTS: time.Time{}.Add(time.Second)}, nil
	}}
	imgSvc := image.NewService(&mockStore,
		image.ServiceParams{
			EditDuration: 10 * time.Millisecond,
			ImageAPI:     "http://127.0.0.1:8080/api/v1/picture/",
		})
	defer imgSvc.Close(context.TODO())

	engineMock := engine.InterfaceMock{
		InfoFunc: func(req engine.InfoRequest) ([]store.PostInfo, error) {
			return []store.PostInfo{{URL: "https://" + req.Locator.SiteID + "/post"}}, nil
		},
		FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
			if req.Locator.SiteID == "site1" {
				return nil, nil
			}
			return nil, fmt.Errorf("mockError")
		},
	}
	site1Req := engine.FindRequest{Locator: store.Locator{SiteID: "site1", URL: "https://site1/post"}, AdminRequest: true}
	site2Req := engine.FindRequest{Locator: store.Locator{SiteID: "site2", URL: "https://site2/post"}, AdminRequest: true}
	b := DataStore{Engine: &engineMock, EditDuration: 10 * time.Millisecond, ImageService: imgSvc}

	// one call without error and one with error
	err := resubmitStagingImages(&b, []string{"site1", "site2"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "problem finding comments for site site2: post https://site2/post: mockError")

	assert.Equal(t, 1, len(mockStore.InfoCalls()))
	assert.Equal(t, 2, len(engineMock.FindCalls()))
	assert.Equal(t, site1Req, engineMock.FindCalls()[0].Req)
	assert.Equal(t, site2Req, engineMock.FindCalls()[1].Req)
}

func TestService_alterComment(t *testing.T) {
	engineMock := engine.InterfaceMock{
		FlagFunc: func(engine.FlagRequest) (bool, error) {
			return false, nil
		},
	}
	svc := DataStore{Engine: &engineMock}

	r := svc.alterComment(store.Comment{ID: "123", User: store.User{IP: "127.0.0.1", ID: "devid"},
		Locator: store.Locator{URL: "http://example.com?foo=bar"}},
		store.User{Name: "dev", ID: "devid", Admin: false})
	assert.Equal(t, store.Comment{ID: "123", User: store.User{IP: "", ID: "devid"},
		Locator: store.Locator{URL: "http://example.com?foo=bar"}}, r, "ip cleaned")
	r = svc.alterComment(store.Comment{ID: "123", User: store.User{IP: "127.0.0.1", ID: "devid"}},
		store.User{Name: "dev", ID: "devid", Admin: true})
	assert.Equal(t, store.Comment{ID: "123", User: store.User{IP: "127.0.0.1", ID: "devid"}}, r, "ip not cleaned")
	assert.Equal(t, 4, len(engineMock.FlagCalls()))
	assert.Equal(t, engine.FlagRequest{Flag: engine.Blocked, UserID: "devid"}, engineMock.FlagCalls()[0].Req)
	assert.Equal(t, engine.FlagRequest{Flag: engine.Verified, UserID: "devid"}, engineMock.FlagCalls()[1].Req)
	assert.Equal(t, engine.FlagRequest{Flag: engine.Blocked, UserID: "devid"}, engineMock.FlagCalls()[2].Req)
	assert.Equal(t, engine.FlagRequest{Flag: engine.Verified, UserID: "devid"}, engineMock.FlagCalls()[3].Req)

	first := true
	engineMock = engine.InterfaceMock{
		FlagFunc: func(engine.FlagRequest) (bool, error) {
			if first {
				first = false
				return false, nil
			}
			return true, nil
		},
	}
	svc = DataStore{Engine: &engineMock}
	r = svc.alterComment(store.Comment{ID: "123", User: store.User{IP: "127.0.0.1", ID: "devid", Verified: true}},
		store.User{Name: "dev", ID: "devid", Admin: false})
	assert.Equal(t, store.Comment{ID: "123", User: store.User{IP: "", ID: "devid", Verified: true}}, r, "verified set")
	assert.Equal(t, 2, len(engineMock.FlagCalls()))
	assert.Equal(t, engine.FlagRequest{Flag: engine.Blocked, UserID: "devid"}, engineMock.FlagCalls()[0].Req)
	assert.Equal(t, engine.FlagRequest{Flag: engine.Verified, UserID: "devid"}, engineMock.FlagCalls()[1].Req)

	first = true
	engineMock = engine.InterfaceMock{
		FlagFunc: func(engine.FlagRequest) (bool, error) {
			if first {
				first = false
				return true, nil
			}
			return false, nil
		},
	}
	svc = DataStore{Engine: &engineMock}
	r = svc.alterComment(store.Comment{ID: "123", User: store.User{IP: "127.0.0.1", ID: "devid", Verified: true},
		Locator: store.Locator{URL: "javascript:alert('XSS1')"}},
		store.User{Name: "dev", ID: "devid", Admin: false})
	assert.Equal(t, store.Comment{ID: "123", User: store.User{IP: "", Verified: true, Blocked: true, ID: "devid"},
		Deleted: false}, r, "blocked")
	assert.Equal(t, 1, len(engineMock.FlagCalls()))
	assert.Equal(t, engine.FlagRequest{Flag: engine.Blocked, UserID: "devid"}, engineMock.FlagCalls()[0].Req)
}

// a comment deleted before SetDeleted cleared the title keeps it in the store, readers must not get it
func TestService_alterCommentDeletedTitle(t *testing.T) {
	engineMock := engine.InterfaceMock{
		FlagFunc: func(engine.FlagRequest) (bool, error) { return false, nil },
	}
	svc := DataStore{Engine: &engineMock}

	for _, user := range []store.User{{}, {ID: "devid"}, {ID: "admin", Admin: true}} {
		r := svc.alterComment(store.Comment{ID: "123", PostTitle: "some title", Deleted: true}, user)
		assert.Empty(t, r.PostTitle, "title of a deleted comment is dropped for %+v", user)
		r = svc.alterComment(store.Comment{ID: "123", PostTitle: "some title"}, user)
		assert.Equal(t, "some title", r.PostTitle, "title of a live comment is kept for %+v", user)
	}
}

func TestService_alterCommentsFlagCaching(t *testing.T) {
	t.Run("repeated user looked up once", func(t *testing.T) {
		engineMock := engine.InterfaceMock{
			FlagFunc: func(engine.FlagRequest) (bool, error) { return false, nil },
		}
		svc := DataStore{Engine: &engineMock}

		comments := make([]store.Comment, 0, 5)
		for i := range 5 {
			comments = append(comments, store.Comment{ID: fmt.Sprintf("c%d", i),
				User: store.User{ID: "u1"}, Locator: store.Locator{SiteID: "site1"}})
		}
		svc.alterComments(comments, store.User{ID: "u1"})

		// one Blocked + one Verified lookup for the single user, not two per comment
		assert.Equal(t, 2, len(engineMock.FlagCalls()), "5 comments by one user -> 2 flag lookups")
	})

	t.Run("distinct users looked up per user", func(t *testing.T) {
		engineMock := engine.InterfaceMock{
			FlagFunc: func(req engine.FlagRequest) (bool, error) {
				return req.Flag == engine.Blocked && req.UserID == "blocked", nil // "blocked" user is blocked
			},
		}
		svc := DataStore{Engine: &engineMock}

		comments := []store.Comment{
			{ID: "c1", User: store.User{ID: "u1"}, Locator: store.Locator{SiteID: "site1"}},
			{ID: "c2", User: store.User{ID: "u1"}, Locator: store.Locator{SiteID: "site1"}},
			{ID: "c3", User: store.User{ID: "blocked"}, Locator: store.Locator{SiteID: "site1"}},
			{ID: "c4", User: store.User{ID: "blocked"}, Locator: store.Locator{SiteID: "site1"}},
		}
		res := svc.alterComments(comments, store.User{ID: "admin", Admin: true})

		// u1: Blocked+Verified (2); blocked user: Blocked only, Verified skipped (1) = 3 total
		assert.Equal(t, 3, len(engineMock.FlagCalls()), "two distinct users -> 3 flag lookups")
		assert.True(t, res[2].User.Blocked && res[3].User.Blocked, "blocked user marked blocked")
		assert.False(t, res[0].User.Blocked, "u1 not blocked")
	})

	t.Run("flag read error is not cached", func(t *testing.T) {
		var blockedCalls int
		engineMock := engine.InterfaceMock{
			FlagFunc: func(req engine.FlagRequest) (bool, error) {
				if req.Flag == engine.Blocked {
					blockedCalls++
					if blockedCalls == 1 {
						return false, fmt.Errorf("transient flag read error")
					}
					return true, nil
				}
				return false, nil
			},
		}
		svc := DataStore{Engine: &engineMock}

		comments := []store.Comment{
			{ID: "c0", User: store.User{ID: "u1"}, Locator: store.Locator{SiteID: "site1"}},
			{ID: "c1", User: store.User{ID: "u1"}, Locator: store.Locator{SiteID: "site1"}},
			{ID: "c2", User: store.User{ID: "u1"}, Locator: store.Locator{SiteID: "site1"}},
		}
		res := svc.alterComments(comments, store.User{ID: "admin", Admin: true})

		// the errored first lookup must not be cached, so the next comment retries and
		// picks up the real blocked state; once it succeeds the result is cached
		assert.False(t, res[0].User.Blocked, "errored lookup treated as not blocked")
		assert.True(t, res[1].User.Blocked, "retry after error picks up blocked state")
		assert.True(t, res[2].User.Blocked, "successful read is cached")
		assert.Equal(t, 2, blockedCalls, "blocked retried once after the error, then cached")
	})
}

// a token's admin flag is set for the site it was issued for, and the open routes accept the token
// for every site of the instance, so on another site the viewer counts as admin only if the admin
// store says so for that site
func TestService_alterCommentAdminPerSite(t *testing.T) {
	engineMock := &engine.InterfaceMock{FlagFunc: func(engine.FlagRequest) (bool, error) { return false, nil }}
	comments := func() []store.Comment {
		return []store.Comment{
			{ID: "a1", User: store.User{ID: "u1", IP: "ip-a1"}, Locator: store.Locator{SiteID: "site-a"}},
			{ID: "b1", User: store.User{ID: "u1", IP: "ip-b1"}, Locator: store.Locator{SiteID: "site-b"}},
			{ID: "b2", User: store.User{ID: "u2", IP: "ip-b2"}, Locator: store.Locator{SiteID: "site-b"}},
		}
	}
	ips := func(cc []store.Comment) []string {
		res := make([]string, len(cc))
		for i, c := range cc {
			res[i] = c.User.IP
		}
		return res
	}
	adminOfA := store.User{ID: "adm", Name: "adm", Admin: true, SiteID: "site-a"}

	t.Run("admin of one site only", func(t *testing.T) {
		as := &admin.StoreMock{AdminsFunc: func(siteID string) ([]string, error) {
			if siteID == "site-a" {
				return []string{"adm"}, nil
			}
			return []string{"other"}, nil
		}}
		svc := DataStore{Engine: engineMock, AdminStore: as}

		res := svc.alterComments(comments(), adminOfA)
		assert.Equal(t, []string{"ip-a1", "", ""}, ips(res), "ip kept on the token's site only")
		require.Len(t, as.AdminsCalls(), 1, "other site's admins read once per listing")
		assert.Equal(t, "site-b", as.AdminsCalls()[0].SiteID)

		c := svc.alterComment(comments()[1], adminOfA)
		assert.Empty(t, c.User.IP, "single comment of the other site")
	})

	t.Run("shared admins see every site as today", func(t *testing.T) {
		as := &admin.StoreMock{AdminsFunc: func(string) ([]string, error) { return []string{"adm"}, nil }}
		svc := DataStore{Engine: engineMock, AdminStore: as}
		res := svc.alterComments(comments(), adminOfA)
		assert.Equal(t, []string{"ip-a1", "ip-b1", "ip-b2"}, ips(res))
	})

	t.Run("admin store error hides ip", func(t *testing.T) {
		as := &admin.StoreMock{AdminsFunc: func(string) ([]string, error) { return nil, errors.New("rpc failed") }}
		svc := DataStore{Engine: engineMock, AdminStore: as}
		res := svc.alterComments(comments(), adminOfA)
		assert.Equal(t, []string{"ip-a1", "", ""}, ips(res))
	})

	t.Run("basic-auth admin sees every site", func(t *testing.T) {
		as := &admin.StoreMock{AdminsFunc: func(string) ([]string, error) { return []string{"other"}, nil }}
		svc := DataStore{Engine: engineMock, AdminStore: as}
		res := svc.alterComments(comments(), store.User{ID: "admin", Name: "admin", Admin: true})
		assert.Equal(t, []string{"ip-a1", "ip-b1", "ip-b2"}, ips(res))
		assert.Empty(t, as.AdminsCalls(), "no lookup for a user without a site")
	})

	t.Run("non-admin sees no ip anywhere", func(t *testing.T) {
		as := &admin.StoreMock{AdminsFunc: func(string) ([]string, error) { return []string{"adm"}, nil }}
		svc := DataStore{Engine: engineMock, AdminStore: as}
		res := svc.alterComments(comments(), store.User{ID: "adm", SiteID: "site-a"})
		assert.Equal(t, []string{"", "", ""}, ips(res))
		assert.Empty(t, as.AdminsCalls(), "the token's flag is not widened by the store")
	})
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

func TestService_VoteHiddenComment(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}
	defer b.Close()

	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	id, err := b.Create(store.Comment{Text: "held", Locator: locator, PendingApproval: true,
		User: store.User{ID: "author", Name: "author"}})
	require.NoError(t, err)

	hidden := func(c store.Comment) bool { return !c.PendingApproval }
	_, err = b.Vote(VoteReq{Locator: locator, CommentID: id, UserID: "voter", UserIP: "1", Val: true, Visible: hidden})
	require.ErrorIs(t, err, ErrCommentNotFound)
	c, err := b.Engine.Get(getReq(locator, id))
	require.NoError(t, err)
	assert.Equal(t, 0, c.Score, "the refused vote is not stored")

	visible := func(store.Comment) bool { return true }
	c, err = b.Vote(VoteReq{Locator: locator, CommentID: id, UserID: "voter", UserIP: "1", Val: true, Visible: visible})
	require.NoError(t, err)
	assert.Equal(t, 1, c.Score)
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

func TestService_ReleasedHiddenFromReaders(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
	defer b.Close()

	locator := store.Locator{URL: "https://radio-t.com/p", SiteID: "radio-t"}
	id, err := b.Create(store.Comment{Text: "text", Locator: locator, Released: true, User: store.User{ID: "user1", Name: "user1"}})
	require.NoError(t, err)

	c, err := b.Get(locator, id, store.User{ID: "user2"})
	require.NoError(t, err)
	assert.False(t, c.Released)
	cc, err := b.Find(locator, "time", store.User{ID: "user2"})
	require.NoError(t, err)
	require.Len(t, cc, 1)
	assert.False(t, cc[0].Released)
	stored, err := b.Engine.Get(getReq(locator, id))
	require.NoError(t, err)
	assert.True(t, stored.Released, "the store keeps it")
}

// the site's last comments are capped at 1000, and the recovery after a restart has to see every comment
// posted in the window, or the cleanup deletes the pictures of the comments it missed
func TestService_ResubmitStagingImagesManyNewerComments(t *testing.T) {
	const imageAPI = "http://127.0.0.1:8080/api/v1/picture/"
	for _, newer := range []int{999, 1000, 1500} {
		t.Run(fmt.Sprintf("%d newer comments", newer), func(t *testing.T) {
			eng := prepStoreEngine(t)
			dir := t.TempDir()
			fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
			imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: 5 * time.Minute, ImageAPI: imageAPI})
			defer imgSvc.Close(context.Background())
			b := DataStore{Engine: eng, EditDuration: 5 * time.Minute, ImageService: imgSvc}

			// a comment posted before the stop, past its edit window, whose picture is still in staging
			require.NoError(t, fsStore.Save("dev_user/pic1", []byte("picture 1")))
			posted := time.Now().Add(-8 * time.Minute)
			_, err := eng.Create(store.Comment{ID: "with-picture", Text: `<img src="` + imageAPI + `dev_user/pic1">`, Timestamp: posted,
				Locator: store.Locator{URL: "https://radio-t.com/pictures", SiteID: "radio-t"}, User: store.User{ID: "dev_user"}})
			require.NoError(t, err)
			for i := range newer {
				_, err = eng.Create(store.Comment{ID: fmt.Sprintf("newer-%d", i), Text: "text",
					Timestamp: posted.Add(time.Duration(i+1) * time.Millisecond),
					Locator:   store.Locator{URL: fmt.Sprintf("https://radio-t.com/%d", i%7), SiteID: "radio-t"}, User: store.User{ID: "user2"}})
				require.NoError(t, err)
			}

			require.NoError(t, resubmitStagingImages(&b, []string{"radio-t"}))
			_, err = os.Stat(filepath.Join(fsStore.Location, "dev_user", "pic1"))
			assert.NoError(t, err, "the picture of the older comment is committed")
		})
	}
}

// an administrator can edit a comment after its edit window, when its delayed commit has run long ago
func TestService_EditCommentCommitsUploadAfterEditWindow(t *testing.T) {
	const imageAPI = "http://127.0.0.1:8080/api/v1/picture/"
	eng := prepStoreEngine(t)
	dir := t.TempDir()
	fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
	imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: 5 * time.Minute, ImageAPI: imageAPI})
	defer imgSvc.Close(context.Background())
	b := DataStore{Engine: eng, EditDuration: 5 * time.Minute, AdminEdits: true, ImageService: imgSvc,
		AdminStore: admin.NewStaticKeyStore("secret 123")}

	_, err := eng.Create(store.Comment{ID: "old", Text: "old text", Timestamp: time.Now().Add(-time.Hour),
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, User: store.User{ID: "dev_user"}})
	require.NoError(t, err)
	require.NoError(t, fsStore.Save("dev_user/pic2", []byte("picture 2")))

	_, err = b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "old",
		EditRequest{Text: `old text <img src="` + imageAPI + `dev_user/pic2">`, Admin: true})
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(fsStore.Location, "dev_user", "pic2"))
	assert.NoError(t, err, "the picture the edit added is committed")
}

// an administrator can edit a comment long after it was posted; the recovery after a restart finds it by the
// time of the edit, as the commit at the end of the edit can be cut off by the stop
func TestService_ResubmitStagingImagesLateEdit(t *testing.T) {
	const imageAPI = "http://127.0.0.1:8080/api/v1/picture/"
	eng := prepStoreEngine(t)
	dir := t.TempDir()
	fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
	imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: 5 * time.Minute, ImageAPI: imageAPI})
	defer imgSvc.Close(context.Background())
	b := DataStore{Engine: eng, EditDuration: 5 * time.Minute, ImageService: imgSvc}

	require.NoError(t, fsStore.Save("dev_user/pic3", []byte("picture 3")))
	_, err := eng.Create(store.Comment{ID: "old-edited", Text: `<img src="` + imageAPI + `dev_user/pic3">`,
		Timestamp: time.Now().Add(-time.Hour), Edit: &store.Edit{Timestamp: time.Now().Add(-time.Minute)},
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, User: store.User{ID: "dev_user"}})
	require.NoError(t, err)

	require.NoError(t, resubmitStagingImages(&b, []string{"radio-t"}))
	_, err = os.Stat(filepath.Join(fsStore.Location, "dev_user", "pic3"))
	assert.NoError(t, err, "the picture of the comment edited before the stop is committed")
}

// the uploads of an edit get a full cleanup period before the edit is stored, and they are committed
// before the pictures the edit removes are deleted: a delete that hangs must not leave them to the cleanup
func TestService_EditCommentResetsCleanupTimerOfUploads(t *testing.T) {
	var events []string
	mockStore := &image.StoreMock{
		ResetCleanupTimerFunc: func(id string) error { events = append(events, "reset "+id); return nil },
		CommitFunc:            func(id string) error { events = append(events, "commit "+id); return nil },
		DeleteFunc:            func(id string) error { events = append(events, "delete "+id); return nil },
	}
	imgSvc := image.NewService(mockStore, image.ServiceParams{EditDuration: 5 * time.Minute, ImageAPI: "/images/"})
	defer imgSvc.Close(context.Background())
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 5 * time.Minute, AdminEdits: true, ImageService: imgSvc,
		AdminStore: admin.NewStaticKeyStore("secret 123")}
	_, err := eng.Create(store.Comment{ID: "old", Text: `old text <img src="/images/dev_user/pic3"/>`, Timestamp: time.Now().Add(-time.Hour),
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, User: store.User{ID: "dev_user"}})
	require.NoError(t, err)

	_, err = b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "old",
		EditRequest{Text: `old text <img src="/images/dev_user/pic4"/>`, Admin: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"reset dev_user/pic4", "commit dev_user/pic4", "delete dev_user/pic3"}, events)
}

// resubmitStagingImages runs the recovery of staged images as the server does after a restart
func resubmitStagingImages(s *DataStore, sites []string) error {
	since, err := s.StagingImagesSince()
	if err != nil {
		return err
	}
	return s.ResubmitStagingImagesSince(sites, since)
}

func TestService_MetasKeepsReadOnlyPostWithoutComments(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
	empty := store.Locator{SiteID: "radio-t", URL: "https://radio-t.com/closed-before-comments"}
	require.NoError(t, b.SetReadOnly(empty, true))
	require.NoError(t, b.SetReadOnly(store.Locator{SiteID: "radio-t", URL: "https://radio-t.com"}, true))

	_, pmetas, err := b.Metas("radio-t")
	require.NoError(t, err)
	assert.ElementsMatch(t, []PostMetaData{{URL: "https://radio-t.com", ReadOnly: true}, {URL: empty.URL, ReadOnly: true}}, pmetas,
		"both read-only posts, each once, the one without comments too")
}

func TestService_ListedFlagsOfAnotherType(t *testing.T) {
	eng := &engine.InterfaceMock{
		ListFlagsFunc: func(req engine.FlagRequest) ([]any, error) {
			if req.Flag == engine.Blocked {
				return []any{"user1"}, nil // a remote store answering with ids
			}
			return []any{store.BlockedUser{ID: "user1"}}, nil
		},
		InfoFunc: func(engine.InfoRequest) ([]store.PostInfo, error) { return nil, nil },
	}
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
	require.NotPanics(t, func() {
		_, err := b.BlockedUsers("radio-t")
		require.Error(t, err, "an entry of the wrong type is an error")
	})

	eng.ListFlagsFunc = func(req engine.FlagRequest) ([]any, error) {
		if req.Flag == engine.Blocked {
			return []any{}, nil
		}
		return []any{store.BlockedUser{ID: "user1"}}, nil // records for verified users
	}
	require.NotPanics(t, func() {
		_, _, err := b.Metas("radio-t")
		require.Error(t, err, "an entry of the wrong type is an error")
	})
}
