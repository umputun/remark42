package engine

import (
	"fmt"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"

	"github.com/umputun/remark42/backend/app/store"
)

// What the engine does is checked by the shared set in enginetest, run by TestBoltDB_Engine.
// The tests here cover what is particular to bolt: its error texts, its errors for an unknown site,
// which the memory engine serves like any other site, the non-nil empty list for a user with no
// comments, and its storage format.

func TestBoltDB_ErrorTexts(t *testing.T) {
	b := prep(t)

	_, err := b.Create(store.Comment{ID: "id-1", Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}})
	assert.EqualError(t, err, "key id-1 already in store")

	err = b.Update(store.Comment{ID: "id-1", Locator: store.Locator{URL: "https://radio-t.com-bad", SiteID: "radio-t"}})
	assert.EqualError(t, err, `no bucket https://radio-t.com-bad in store`)

	err = b.Delete(DeleteRequest{Locator: store.Locator{URL: "https://radio-t.com/bad", SiteID: "radio-t"}, CommentID: "id-1"})
	assert.EqualError(t, err, `no bucket https://radio-t.com/bad in store`)
}

// TestBoltDB_UnknownSite checks that every request for a site the engine was not opened with fails,
// and that a failed delete leaves the known site alone
func TestBoltDB_UnknownSite(t *testing.T) {
	b := prep(t)

	_, err := b.UserDetail(UserDetailRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1", Detail: UserEmail, Update: "value1"})
	require.NoError(t, err)

	bad := store.Locator{URL: "https://radio-t.com", SiteID: "bad"}
	badSite := store.Locator{SiteID: "bad"}
	tbl := []struct {
		name string
		call func() error
	}{
		{"find post", func() error { _, e := b.Find(FindRequest{Locator: bad, Sort: "time"}); return e }},
		{"find last", func() error { _, e := b.Find(FindRequest{Locator: badSite, Sort: "-time"}); return e }},
		{"find for user", func() error {
			_, e := b.Find(FindRequest{Locator: badSite, Sort: "-time", UserID: "user1", Limit: 1, Skip: 1})
			return e
		}},
		{"get", func() error { _, e := b.Get(getReq(bad, "id-1")); return e }},
		{"update", func() error { return b.Update(store.Comment{ID: "id-1", Locator: bad}) }},
		{"count post", func() error { _, e := b.Count(FindRequest{Locator: bad}); return e }},
		{"count user", func() error { _, e := b.Count(FindRequest{Locator: badSite, UserID: "user1"}); return e }},
		{"info list", func() error { _, e := b.Info(InfoRequest{Locator: badSite, Limit: 1, Skip: 1}); return e }},
		{"block", func() error {
			_, e := b.Flag(FlagRequest{Flag: Blocked, Locator: badSite, UserID: "user1", Update: FlagTrue})
			return e
		}},
		{"read-only", func() error {
			_, e := b.Flag(FlagRequest{Flag: ReadOnly, Locator: store.Locator{SiteID: "bad", URL: "url-1"}, Update: FlagFalse})
			return e
		}},
		{"verify", func() error {
			_, e := b.Flag(FlagRequest{Flag: Verified, Locator: badSite, UserID: "u1", Update: FlagTrue})
			return e
		}},
		{"list verified", func() error { _, e := b.ListFlags(FlagRequest{Flag: Verified, Locator: badSite}); return e }},
		{"list blocked", func() error { _, e := b.ListFlags(FlagRequest{Flag: Blocked, Locator: badSite}); return e }},
		{"user detail", func() error {
			res, e := b.UserDetail(UserDetailRequest{Locator: badSite, UserID: "u1", Detail: UserEmail})
			assert.Nil(t, res)
			return e
		}},
		{"all user details", func() error {
			res, e := b.UserDetail(UserDetailRequest{Locator: badSite, Detail: AllUserDetails})
			assert.Nil(t, res)
			return e
		}},
		{"delete comment", func() error {
			return b.Delete(DeleteRequest{Locator: bad, CommentID: "id-1", DeleteMode: store.SoftDelete})
		}},
		{"delete user detail", func() error {
			return b.Delete(DeleteRequest{Locator: badSite, UserID: "user1", UserDetail: UserEmail})
		}},
		{"delete user", func() error { return b.Delete(DeleteRequest{Locator: badSite, UserID: "user1"}) }},
		{"delete site", func() error { return b.Delete(DeleteRequest{Locator: badSite}) }},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			assert.EqualError(t, tt.call(), `site "bad" not found`)
		})
	}

	val, err := b.UserDetail(UserDetailRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1", Detail: UserEmail})
	require.NoError(t, err)
	assert.Equal(t, []UserDetailEntry{{UserID: "user1", Email: "value1"}}, val, "the known site's detail is kept")
}

// TestBoltDB_UnknownUser checks that a user with no comment reference in the site gets an empty list and zero
// from a user's find and count; TestBoltDB_UnknownSite has the same requests failing for an unknown site
func TestBoltDB_UnknownUser(t *testing.T) {
	b := prep(t)

	comments, err := b.Find(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, Sort: "-time", UserID: "userZ", Limit: 1, Skip: 1})
	require.NoError(t, err)
	assert.Equal(t, []store.Comment{}, comments, "an empty list, not nil")

	count, err := b.Count(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "userZ"})
	require.NoError(t, err)
	assert.Zero(t, count)

	// a hard delete drops the user's references
	require.NoError(t, b.Delete(DeleteRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1", DeleteMode: store.HardDelete}))
	comments, err = b.Find(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1", Limit: 5})
	require.NoError(t, err)
	assert.Equal(t, []store.Comment{}, comments)
	count, err = b.Count(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1"})
	require.NoError(t, err)
	assert.Zero(t, count)
}

// TestBoltDB_UserBrokenRefs checks that a reference that leads to no readable comment is passed over: a user's list
// and count agree on the comments that are left, a page is filled past it, and a blocked user keeps their name
func TestBoltDB_UserBrokenRefs(t *testing.T) {
	putRef := func(ref string) func(t *testing.T, b *BoltDB, tx *bolt.Tx) {
		return func(t *testing.T, b *BoltDB, tx *bolt.Tx) {
			t.Helper()
			userBkt, err := b.getUserBucket(tx, "user1")
			require.NoError(t, err)
			key := []byte(time.Date(2017, 12, 20, 15, 18, 25, 0, time.UTC).Format(tsNano)) // the newest one
			require.NoError(t, userBkt.Put(key, []byte(ref)))
		}
	}
	tbl := []struct {
		name string
		harm func(t *testing.T, b *BoltDB, tx *bolt.Tx)
		left []string
	}{
		{name: "no separator", harm: putRef("https://radio-t.com/no-separator"), left: []string{"id-2", "id-1"}},
		{name: "post gone", harm: putRef("https://radio-t.com/gone!!id-9"), left: []string{"id-2", "id-1"}},
		{name: "comment missing", harm: putRef("https://radio-t.com!!id-9"), left: []string{"id-2", "id-1"}},
		{name: "comment can't be decoded", left: []string{"id-1"}, harm: func(t *testing.T, b *BoltDB, tx *bolt.Tx) {
			t.Helper()
			postBkt, err := b.getPostBucket(tx, "https://radio-t.com")
			require.NoError(t, err)
			require.NoError(t, postBkt.Put([]byte("id-2"), []byte("{not json")))
		}},
	}
	site := store.Locator{SiteID: "radio-t"}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			b := prep(t)
			_, err := b.Flag(FlagRequest{Flag: Blocked, Locator: site, UserID: "user1", Update: FlagTrue})
			require.NoError(t, err)
			require.NoError(t, b.dbs["radio-t"].Update(func(tx *bolt.Tx) error {
				tt.harm(t, b, tx)
				return nil
			}))

			comments, err := b.Find(FindRequest{Locator: site, UserID: "user1", Sort: "-time"})
			require.NoError(t, err)
			assert.Equal(t, tt.left, commentIDs(comments))
			count, err := b.Count(FindRequest{Locator: site, UserID: "user1"})
			require.NoError(t, err)
			assert.Equal(t, len(tt.left), count)

			comments, err = b.Find(FindRequest{Locator: site, UserID: "user1", Sort: "-time", Limit: 1})
			require.NoError(t, err)
			assert.Equal(t, tt.left[:1], commentIDs(comments), "the page is filled")

			blocked, err := b.ListFlags(FlagRequest{Flag: Blocked, Locator: site})
			require.NoError(t, err)
			require.Len(t, blocked, 1)
			assert.Equal(t, "user name", blocked[0].(store.BlockedUser).Name)
		})
	}
}

// TestBoltDB_UserUnreadableField checks that a comment with a field that can't be decoded keeps its place in the pages
// of the user's list, so no page repeats a comment of another one
func TestBoltDB_UserUnreadableField(t *testing.T) {
	b := prep(t)
	require.NoError(t, b.dbs["radio-t"].Update(func(tx *bolt.Tx) error {
		postBkt, err := b.getPostBucket(tx, "https://radio-t.com")
		require.NoError(t, err)
		return postBkt.Put([]byte("id-2"), []byte(`{"id":"id-2","time":"not a time"}`))
	}))
	page := func(skip int) []string {
		comments, err := b.Find(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1", Sort: "-time", Limit: 1, Skip: skip})
		require.NoError(t, err)
		return commentIDs(comments)
	}
	assert.Empty(t, page(0))
	assert.Equal(t, []string{"id-1"}, page(1))
	assert.Empty(t, page(2))
}

// TestBoltDB_CountUserHeld checks that a held comment is counted for an admin request only
func TestBoltDB_CountUserHeld(t *testing.T) {
	b := prep(t)
	c, err := b.Get(GetRequest{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1"})
	require.NoError(t, err)
	c.PendingApproval = true
	require.NoError(t, b.Update(c))

	req := FindRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1"}
	count, err := b.Count(req)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "reader")
	req.AdminRequest = true
	count, err = b.Count(req)
	require.NoError(t, err)
	assert.Equal(t, 2, count, "admin")
}

// TestBoltDB_FlagListBlockedExpires checks that a block ends once its TTL has passed. It stays per engine
// because it moves the clock, which a synctest bubble can do here and the shared set can't do for an engine
// behind a network.
func TestBoltDB_FlagListBlockedExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := prep(t)

		for user, ttl := range map[string]time.Duration{"user1": 0, "user2": 150 * time.Millisecond} {
			_, err := b.Flag(FlagRequest{Flag: Blocked, Locator: store.Locator{SiteID: "radio-t"}, UserID: user, Update: FlagTrue, TTL: ttl})
			require.NoError(t, err)
		}
		blocked := func() []any {
			res, err := b.ListFlags(FlagRequest{Flag: Blocked, Locator: store.Locator{SiteID: "radio-t"}})
			require.NoError(t, err)
			return res
		}
		require.Len(t, blocked(), 2)

		time.Sleep(150 * time.Millisecond)
		res := blocked()
		require.Len(t, res, 1)
		assert.Equal(t, "user1", res[0].(store.BlockedUser).ID)

		stillBlocked, err := b.Flag(FlagRequest{Flag: Blocked, Locator: store.Locator{SiteID: "radio-t"}, UserID: "user2"})
		require.NoError(t, err)
		assert.False(t, stillBlocked, "a block that ran out does not block")
	})
}

func commentIDs(comments []store.Comment) []string {
	ids := make([]string, 0, len(comments))
	for _, c := range comments {
		ids = append(ids, c.ID)
	}
	return ids
}

func TestBoltDB_ref(t *testing.T) {
	b := BoltDB{}
	comment := store.Comment{
		ID:        "12345",
		Text:      `some text, <a href="http://radio-t.com">link</a>`,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com/2", SiteID: "radio-t"},
		User:      store.User{ID: "user1", Name: "user name"},
	}
	res := b.makeRef(comment)
	assert.Equal(t, "https://radio-t.com/2!!12345", string(res))

	url, id, err := b.parseRef([]byte("https://radio-t.com/2!!12345"))
	assert.NoError(t, err)
	assert.Equal(t, "https://radio-t.com/2", url)
	assert.Equal(t, "12345", id)

	_, _, err = b.parseRef([]byte("https://radio-t.com/2"))
	assert.Error(t, err)

	// the url may contain the separator or end with "!"; the id after the last separator is the comment's
	for _, postURL := range []string{"https://radio-t.com/wow!!", "https://radio-t.com/a!!b", "https://radio-t.com/hello!",
		"https://radio-t.com/hello!!!"} {
		comment.Locator.URL = postURL
		url, id, err = b.parseRef(b.makeRef(comment))
		assert.NoError(t, err, postURL)
		assert.Equal(t, postURL, url)
		assert.Equal(t, "12345", id, postURL)
	}
}

// a last-comments entry that cannot be parsed, or that points to a post which is not there, is passed over
// and the other comments are still listed
func TestBoltDB_LastSkipsUnreadableRef(t *testing.T) {
	b := prep(t)

	// an entry without the separator, newer than every comment
	require.NoError(t, b.dbs["radio-t"].Update(func(tx *bolt.Tx) error {
		key := []byte(time.Date(2017, 12, 20, 15, 18, 30, 0, time.UTC).Format(tsNano))
		return tx.Bucket([]byte(lastBucketName)).Put(key, []byte("https://radio-t.com/no-separator"))
	}))
	res, err := b.Find(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, Sort: "-time"})
	require.NoError(t, err, "unparsable entry")
	assert.Equal(t, []string{"id-2", "id-1"}, commentIDs(res), "unparsable entry")

	// an id kept as given, as an import does, with the separator in it: its entry reads back as a post that does
	// not exist
	_, err = b.Create(store.Comment{ID: "a!!b", Text: "some text", Timestamp: time.Date(2017, 12, 20, 15, 18, 25, 0, time.UTC),
		Locator: store.Locator{URL: "https://radio-t.com/sep-in-id", SiteID: "radio-t"}, User: store.User{ID: "user1", Name: "user name"}})
	require.NoError(t, err)
	res, err = b.Find(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, Sort: "-time"})
	require.NoError(t, err, "entry for a missing post")
	assert.Equal(t, []string{"id-2", "id-1"}, commentIDs(res), "entry for a missing post")
}

func TestBoltDB_NewFailed(t *testing.T) {
	file := filepath.Join(t.TempDir(), "no-such-place", "tmp.db")
	_, err := NewBoltDB(bolt.Options{NoSync: true}, BoltSite{FileName: file, SiteID: "radio-t"})
	assert.EqualError(t, err, fmt.Sprintf("failed to make boltdb for %s: open %s: no such file or directory", file, file))
}

// makes new boltdb, put two records
func prep(t *testing.T) (b *BoltDB) {
	boltStore, err := NewBoltDB(bolt.Options{NoSync: true}, BoltSite{FileName: filepath.Join(t.TempDir(), "test-remark.db"), SiteID: "radio-t"})
	assert.NoError(t, err)
	b = boltStore

	comment := store.Comment{
		ID:        "id-1",
		Text:      `some text, <a href="http://radio-t.com">link</a>`,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "user1", Name: "user name"},
	}
	_, err = b.Create(comment)
	assert.NoError(t, err)

	comment = store.Comment{
		ID:        "id-2",
		Text:      "some text2",
		Timestamp: time.Date(2017, 12, 20, 15, 18, 23, 0, time.UTC),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "user1", Name: "user name"},
	}
	_, err = b.Create(comment)
	assert.NoError(t, err)

	t.Cleanup(func() { require.NoError(t, b.Close()) })
	return b
}

func getReq(locator store.Locator, commentID string) GetRequest {
	return GetRequest{
		Locator:   locator,
		CommentID: commentID,
	}
}

// comments sharing a timestamp, as an import of data with one-second resolution makes them, each keep
// their place in the site's last comments and in their author's list and count
func TestBoltDB_SameTimestamp(t *testing.T) {
	b, err := NewBoltDB(bolt.Options{NoSync: true}, BoltSite{FileName: filepath.Join(t.TempDir(), "test-remark.db"), SiteID: "radio-t"})
	require.NoError(t, err)
	defer func() { require.NoError(t, b.Close()) }()

	ts := time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC)
	for _, c := range []struct {
		id, url, user string
		ts            time.Time
	}{
		{id: "id-1", url: "https://radio-t.com/1", user: "user1", ts: ts},
		{id: "id-2", url: "https://radio-t.com/2", user: "user1", ts: ts},
		{id: "id-3", url: "https://radio-t.com/1", user: "user2", ts: ts},
		{id: "id-4", url: "https://radio-t.com/2", user: "user1", ts: ts.Add(time.Second)},
	} {
		_, err = b.Create(store.Comment{ID: c.id, Text: "text " + c.id, Timestamp: c.ts,
			Locator: store.Locator{URL: c.url, SiteID: "radio-t"}, User: store.User{ID: c.user, Name: c.user}})
		require.NoError(t, err)
	}

	last, err := b.Find(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, Sort: "-time"})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"id-1", "id-2", "id-3", "id-4"}, commentIDs(last), "last comments")

	user1, err := b.Find(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1", Sort: "-time"})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"id-1", "id-2", "id-4"}, commentIDs(user1), "user1 comments")
	if len(user1) > 0 {
		assert.Equal(t, "id-4", user1[0].ID, "newest first")
	}

	count, err := b.Count(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1"})
	require.NoError(t, err)
	assert.Equal(t, 3, count, "user1 count")

	// since is exclusive: comments at exactly the since time stay out, as they do with one comment per timestamp
	last, err = b.Find(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, Since: ts})
	require.NoError(t, err)
	assert.Equal(t, []string{"id-4"}, commentIDs(last), "last comments since ts")
	last, err = b.Find(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, Since: ts.Add(-time.Nanosecond)})
	require.NoError(t, err)
	assert.Len(t, last, 4, "last comments since just before ts")

	// the keys stay timestamps in the format older versions write; a taken one moves forward a nanosecond
	keys := func(path ...string) (res []string) {
		require.NoError(t, b.dbs["radio-t"].View(func(tx *bolt.Tx) error {
			bkt := tx.Bucket([]byte(path[0]))
			for _, p := range path[1:] {
				bkt = bkt.Bucket([]byte(p))
			}
			return bkt.ForEach(func(k, _ []byte) error { res = append(res, string(k)); return nil })
		}))
		return res
	}
	assert.Equal(t, []string{"2017-12-20T15:18:22.000000000Z", "2017-12-20T15:18:22.000000001Z",
		"2017-12-20T15:18:22.000000002Z", "2017-12-20T15:18:23.000000000Z"}, keys(lastBucketName))
	assert.Equal(t, []string{"2017-12-20T15:18:22.000000000Z", "2017-12-20T15:18:22.000000001Z",
		"2017-12-20T15:18:23.000000000Z"}, keys(userBucketName, "user1"))
}

// an index written by an earlier version, where a comment sharing another's timestamp overwrote its entry,
// reads as before, and a comment created on top of it gets an entry of its own
func TestBoltDB_SameTimestampOldIndex(t *testing.T) {
	b, err := NewBoltDB(bolt.Options{NoSync: true}, BoltSite{FileName: filepath.Join(t.TempDir(), "test-remark.db"), SiteID: "radio-t"})
	require.NoError(t, err)
	defer func() { require.NoError(t, b.Close()) }()

	ts := time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC)
	comment := func(id, url string) store.Comment {
		return store.Comment{ID: id, Text: "text " + id, Timestamp: ts, Locator: store.Locator{URL: url, SiteID: "radio-t"},
			User: store.User{ID: "user1", Name: "user1"}}
	}
	// what an earlier version stores for two comments with one timestamp: both comments, one index entry each
	// in "last" and in the user's bucket, keyed by the timestamp and pointing to the comment saved second
	require.NoError(t, b.dbs["radio-t"].Update(func(tx *bolt.Tx) error {
		for _, c := range []store.Comment{comment("id-1", "https://radio-t.com/1"), comment("id-2", "https://radio-t.com/2")} {
			postBkt, e := b.makePostBucket(tx, c.Locator.URL)
			require.NoError(t, e)
			require.NoError(t, b.save(postBkt, c.ID, c))
		}
		key, ref := []byte(ts.Format(tsNano)), []byte("https://radio-t.com/2!!id-2")
		require.NoError(t, tx.Bucket([]byte(lastBucketName)).Put(key, ref))
		userBkt, e := b.getUserBucket(tx, "user1")
		require.NoError(t, e)
		return userBkt.Put(key, ref)
	}))

	userReq := FindRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1", Sort: "-time"}
	lastReq := FindRequest{Locator: store.Locator{SiteID: "radio-t"}, Sort: "-time"}
	user1, err := b.Find(userReq)
	require.NoError(t, err)
	assert.Equal(t, []string{"id-2"}, commentIDs(user1), "the entry overwritten earlier stays lost")
	last, err := b.Find(lastReq)
	require.NoError(t, err)
	assert.Equal(t, []string{"id-2"}, commentIDs(last))

	_, err = b.Create(comment("id-3", "https://radio-t.com/1"))
	require.NoError(t, err)
	user1, err = b.Find(userReq)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"id-2", "id-3"}, commentIDs(user1))
	last, err = b.Find(lastReq)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"id-2", "id-3"}, commentIDs(last))
	count, err := b.Count(FindRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1"})
	require.NoError(t, err)
	assert.Equal(t, 2, count)
}

func TestBoltDB_UserWebsite(t *testing.T) {
	b := prep(t)
	loc := store.Locator{SiteID: "radio-t"}

	_, err := b.UserDetail(UserDetailRequest{Locator: loc, UserID: "u1", Detail: UserEmail, Update: "u1@example.com"})
	require.NoError(t, err)
	res, err := b.UserDetail(UserDetailRequest{Locator: loc, UserID: "u1", Detail: UserWebsite, Update: "https://u1.example.com"})
	require.NoError(t, err)
	assert.Equal(t, []UserDetailEntry{{UserID: "u1", Email: "u1@example.com", Website: "https://u1.example.com"}}, res)

	res, err = b.UserDetail(UserDetailRequest{Locator: loc, UserID: "u1", Detail: UserWebsite})
	require.NoError(t, err)
	assert.Equal(t, []UserDetailEntry{{UserID: "u1", Website: "https://u1.example.com"}}, res)

	require.NoError(t, b.Delete(DeleteRequest{Locator: loc, UserID: "u1", UserDetail: UserWebsite}))
	res, err = b.UserDetail(UserDetailRequest{Locator: loc, UserID: "u1", Detail: UserWebsite})
	require.NoError(t, err)
	assert.Equal(t, []UserDetailEntry{{UserID: "u1"}}, res, "website removed")
	res, err = b.UserDetail(UserDetailRequest{Locator: loc, UserID: "u1", Detail: UserEmail})
	require.NoError(t, err)
	assert.Equal(t, []UserDetailEntry{{UserID: "u1", Email: "u1@example.com"}}, res, "other details kept")

	// removing all details removes the website too
	_, err = b.UserDetail(UserDetailRequest{Locator: loc, UserID: "u1", Detail: UserWebsite, Update: "https://u1.example.com"})
	require.NoError(t, err)
	require.NoError(t, b.Delete(DeleteRequest{Locator: loc, UserID: "u1", UserDetail: AllUserDetails}))
	res, err = b.UserDetail(UserDetailRequest{Locator: loc, Detail: AllUserDetails})
	require.NoError(t, err)
	assert.Empty(t, res)
}
