package migrator

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
	"github.com/umputun/remark42/backend/app/store/service"
)

func TestNative_Export(t *testing.T) {
	b := prep(t) // write 2 comments
	assert.NoError(t, b.SetReadOnly(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, true))
	assert.NoError(t, b.SetVerified("radio-t", "user1", true))
	assert.NoError(t, b.SetBlock("radio-t", "user2", true, time.Hour))
	r := Native{DataStore: b}

	buf := &bytes.Buffer{}
	size, err := r.Export(buf, "radio-t")
	assert.NoError(t, err)
	assert.Equal(t, 2, size)

	c1 := buf.String()
	t.Log(c1)

	dec := json.NewDecoder(strings.NewReader(c1))

	m := struct {
		Version int                    `json:"version"`
		Site    string                 `json:"site"`
		Users   []service.UserMetaData `json:"users"`
		Posts   []service.PostMetaData `json:"posts"`
	}{}

	require.NoError(t, dec.Decode(&m), "decode meta")
	assert.Equal(t, 1, m.Version)
	assert.Equal(t, "radio-t", m.Site, "the header names the site the backup was made from")

	require.Equal(t, 2, len(m.Users))
	assert.Equal(t, "user1", m.Users[0].ID)
	assert.Equal(t, false, m.Users[0].Blocked.Status)
	assert.Equal(t, true, m.Users[0].Verified)
	assert.Equal(t, "user2", m.Users[1].ID)
	assert.Equal(t, true, m.Users[1].Blocked.Status)
	assert.Equal(t, false, m.Users[1].Verified)

	require.Equal(t, 1, len(m.Posts))
	assert.Equal(t, "https://radio-t.com", m.Posts[0].URL)
	assert.Equal(t, true, m.Posts[0].ReadOnly)

	comments := [3]store.Comment{}

	assert.NoError(t, dec.Decode(&comments[0]), "decode comment 0")
	assert.NoError(t, dec.Decode(&comments[1]), "decode comment 0")
	assert.Error(t, dec.Decode(&comments[2]), "EOF")

	assert.Equal(t, "some text, <a href=\"http://radio-t.com\" rel=\"nofollow ugc\">link</a>", comments[0].Text)
}

func TestNative_Import(t *testing.T) {
	b := prep(t) // write 2 comments

	inp := `{"version":1,"users":[{"id":"user1","blocked":{"status":false,"until":"0001-01-01T00:00:00Z"},"verified":true},{"id":"user2","blocked":{"status":true,"until":"2100-01-01T00:00:00Z"},"verified":false}],"posts":[{"url":"https://radio-t.com","read_only":true}]}
	{"id":"efbc17f177ee1a1c0ee6e1e025749966ec071adc","pid":"","text":"some text, <a href=\"http://radio-t.com\" rel=\"nofollow\">link</a>","user":{"name":"user name","id":"user1","picture":"","ip":"293ec5b0cf154855258824ec7fac5dc63d176915","admin":false},"locator":{"site":"radio-t","url":"https://radio-t.com"},"score":0,"votes":{},"time":"2017-12-20T15:18:22-06:00"}
	{"id":"f863bd79-fec6-4a75-b308-61fe5dd02aa1","pid":"1234","text":"some text2","user":{"name":"user name","id":"user2","picture":"","ip":"293ec5b0cf154855258824ec7fac5dc63d176915","admin":false},"locator":{"site":"radio-t","url":"https://radio-t.com/2"},"score":0,"votes":{},"time":"2017-12-20T15:18:23-06:00","imported":false}`

	b.AdminStore = admin.NewStaticStore("12345", nil, []string{}, "")
	r := Native{DataStore: b}
	size, err := r.Import(strings.NewReader(inp), "radio-t")
	assert.NoError(t, err)
	assert.Equal(t, 2, size)

	comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
	assert.NoError(t, err)
	require.Equal(t, 2, len(comments))
	assert.Equal(t, "f863bd79-fec6-4a75-b308-61fe5dd02aa1", comments[0].ID)
	assert.Equal(t, "1234", comments[0].ParentID)
	assert.Equal(t, false, b.IsReadOnly(comments[0].Locator))
	assert.True(t, comments[0].Imported)

	assert.Equal(t, "efbc17f177ee1a1c0ee6e1e025749966ec071adc", comments[1].ID)
	assert.Equal(t, "https://radio-t.com", comments[1].Locator.URL)
	assert.Equal(t, true, b.IsReadOnly(comments[1].Locator))
	assert.True(t, comments[1].Imported)

	assert.Equal(t, false, b.IsBlocked("radio-t", "user1"))
	assert.Equal(t, true, b.IsVerified("radio-t", "user1"))

	assert.Equal(t, true, b.IsBlocked("radio-t", "user2"))
	assert.Equal(t, false, b.IsVerified("radio-t", "user2"))

	website, err := b.GetUserWebsite("radio-t", "user1") // backup made before websites existed
	require.NoError(t, err)
	assert.Empty(t, website)
}

func TestNative_ExportImportWebsites(t *testing.T) {
	src := prep(t) // user1 and user2 have comments
	_, err := src.SetUserWebsite("radio-t", "user1", "https://example.org/me")
	require.NoError(t, err)
	_, err = src.SetUserWebsite("radio-t", "user3", "example.com") // no comments
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	_, err = (&Native{DataStore: src}).Export(buf, "radio-t")
	require.NoError(t, err)

	dst := prep(t)
	require.NoError(t, dst.DeleteAll("radio-t"))
	size, err := (&Native{DataStore: dst}).Import(buf, "radio-t")
	require.NoError(t, err)
	assert.Equal(t, 2, size)

	website, err := dst.GetUserWebsite("radio-t", "user1")
	require.NoError(t, err)
	assert.Equal(t, "https://example.org/me", website)
	website, err = dst.GetUserWebsite("radio-t", "user3")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com", website)
}

func TestNative_ImportSkipsCommentsOfAnotherSite(t *testing.T) {
	// a backup restored under the wrong site ID: the site given is cleared, and a comment recorded
	// for another site must not be written there, into a site the import did not clear
	boltStore, err := engine.NewBoltDB(bolt.Options{NoSync: true},
		engine.BoltSite{SiteID: "radio-t", FileName: filepath.Join(t.TempDir(), "radio-t.db")},
		engine.BoltSite{SiteID: "other", FileName: filepath.Join(t.TempDir(), "other.db")})
	require.NoError(t, err)
	b := &service.DataStore{Engine: boltStore, AdminStore: admin.NewStaticStore("12345", nil, []string{}, "")}
	defer func() { require.NoError(t, b.Close()) }()

	inp := `{"version":1,"users":[],"posts":[]}
	{"id":"c1","text":"own site","user":{"name":"user name","id":"user1"},"locator":{"site":"radio-t","url":"https://radio-t.com"},"time":"2017-12-20T15:18:22-06:00"}
	{"id":"c2","text":"another site","user":{"name":"user name","id":"user1"},"locator":{"site":"other","url":"https://other.com"},"time":"2017-12-20T15:18:23-06:00"}`

	size, err := (&Native{DataStore: b}).Import(strings.NewReader(inp), "radio-t")
	require.EqualError(t, err, "failed to save 1 comments")
	assert.Equal(t, 1, size)

	comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
	require.NoError(t, err)
	require.Len(t, comments, 1)
	assert.Equal(t, "c1", comments[0].ID)

	comments, err = b.Last("other", 10, time.Time{}, store.User{})
	require.NoError(t, err)
	assert.Empty(t, comments, "nothing is written into the site the import did not clear")
}

func TestNative_ImportRefusesBackupOfAnotherSite(t *testing.T) {
	// the backup's metadata differs from the destination's in every field, so a restore that applied it shows
	const users = `"users":[{"id":"user1","blocked":{"status":false},"verified":false},` +
		`{"id":"user3","blocked":{"status":true,"until":"2100-01-01T00:00:00Z"}}],` +
		`"posts":[{"url":"https://radio-t.com/2","read_only":true}]`
	const otherComment = `{"id":"c1","text":"another site","user":{"name":"user name","id":"user1"},` +
		`"locator":{"site":"other","url":"https://other.com"},"time":"2017-12-20T15:18:22-06:00"}`
	const ownComment = `{"id":"c2","text":"own site","user":{"name":"user name","id":"user1"},` +
		`"locator":{"site":"radio-t","url":"https://radio-t.com"},"time":"2017-12-20T15:18:23-06:00"}`
	tbl := []struct{ name, inp string }{
		{"site in the header", `{"version":1,"site":"other",` + users + "}\n" + otherComment},
		{"header names the site, comments don't", `{"version":1,"site":"other",` + users + "}\n" + ownComment},
		{"older backup, site of the first comment", `{"version":1,` + users + "}\n" + otherComment + "\n" + ownComment},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			b := prep(t) // write 2 comments
			readOnly := store.Locator{SiteID: "radio-t", URL: "https://radio-t.com"}
			other := store.Locator{SiteID: "radio-t", URL: "https://radio-t.com/2"}
			require.NoError(t, b.SetReadOnly(readOnly, true))
			require.NoError(t, b.SetVerified("radio-t", "user1", true))
			require.NoError(t, b.SetBlock("radio-t", "user2", true, time.Hour))

			size, err := (&Native{DataStore: b}).Import(strings.NewReader(tt.inp), "radio-t")
			require.ErrorIs(t, err, ErrSiteMismatch)
			assert.EqualError(t, err, `site mismatch: the backup is of site "other", not "radio-t"`)
			assert.Equal(t, 0, size)

			comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
			require.NoError(t, err)
			assert.Len(t, comments, 2, "the comments of the site stay")
			assert.True(t, b.IsVerified("radio-t", "user1"), "the verified mark stays")
			assert.True(t, b.IsBlocked("radio-t", "user2"), "the block stays")
			assert.False(t, b.IsBlocked("radio-t", "user3"), "no block from the backup")
			assert.True(t, b.IsReadOnly(readOnly), "the read-only post stays")
			assert.False(t, b.IsReadOnly(other), "no read-only post from the backup")
		})
	}
}

func TestNative_ImportOlderBackups(t *testing.T) {
	t.Run("site of the first comment", func(t *testing.T) {
		b := prep(t)
		inp := `{"version":1,"users":[{"id":"user3","blocked":{"status":true,"until":"2100-01-01T00:00:00Z"}}],"posts":[]}` + "\n" +
			`{"id":"c1","text":"own site","user":{"name":"user name","id":"user1"},` +
			`"locator":{"site":"radio-t","url":"https://radio-t.com/3"},"time":"2017-12-20T15:18:22-06:00"}`
		size, err := (&Native{DataStore: b}).Import(strings.NewReader(inp), "radio-t")
		require.NoError(t, err)
		assert.Equal(t, 1, size)
		comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
		require.NoError(t, err)
		require.Len(t, comments, 1, "the site holds the backup's comment only")
		assert.Equal(t, "c1", comments[0].ID)
		assert.True(t, b.IsBlocked("radio-t", "user3"), "metadata restored")
	})

	t.Run("metadata only, no site to compare", func(t *testing.T) {
		b := prep(t)
		inp := `{"version":1,"users":[{"id":"user3","blocked":{"status":true,"until":"2100-01-01T00:00:00Z"}}],` +
			`"posts":[{"url":"https://radio-t.com/2","read_only":true}]}`
		size, err := (&Native{DataStore: b}).Import(strings.NewReader(inp), "radio-t")
		require.NoError(t, err)
		assert.Equal(t, 0, size)
		comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
		require.NoError(t, err)
		assert.Empty(t, comments, "the site is cleared as before")
		assert.True(t, b.IsBlocked("radio-t", "user3"), "metadata restored")
		assert.True(t, b.IsReadOnly(store.Locator{SiteID: "radio-t", URL: "https://radio-t.com/2"}), "read-only post restored")
	})

	t.Run("site of a first comment with a wrong value elsewhere", func(t *testing.T) {
		b := prep(t)
		inp := `{"version":1,"users":[],"posts":[]}
	{"id":"c1","locator":{"site":"other","url":42}}`
		_, err := (&Native{DataStore: b}).Import(strings.NewReader(inp), "radio-t")
		require.ErrorIs(t, err, ErrSiteMismatch, "the site is read from the locator alone")
		comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
		require.NoError(t, err)
		assert.Len(t, comments, 2, "the site keeps its comments")
	})

	// the header names no site and the first comment can't be read for one: refused, as the site can't be checked
	head := `{"version":1,"users":[{"id":"user3","blocked":{"status":true,"until":"2100-01-01T00:00:00Z"}}],"posts":[]}` + "\n"
	unknown := []struct{ name, first string }{
		{"cut off", `{"id":"c1","text":"some te`},
		{"invalid json", `{"id":"c1", text}`},
		{"locator not an object", `{"id":"c1","locator":"not a locator"}`},
		{"no site in the locator", `{"id":"c1","locator":{"url":"https://radio-t.com"}}`},
	}
	for _, tt := range unknown {
		t.Run("first comment unreadable, "+tt.name, func(t *testing.T) {
			b := prep(t)
			_, err := (&Native{DataStore: b}).Import(strings.NewReader(head+tt.first), "radio-t")
			require.ErrorIs(t, err, ErrSiteUnknown)
			comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
			require.NoError(t, err)
			assert.Len(t, comments, 2, "the site keeps its comments")
			assert.False(t, b.IsBlocked("radio-t", "user3"), "no metadata from the backup")
		})
	}
}

func TestNative_ExportImportKeepsSiteThroughMapper(t *testing.T) {
	b := prep(t)
	buf := &bytes.Buffer{}
	_, err := (&Native{DataStore: b}).Export(buf, "radio-t")
	require.NoError(t, err)
	mapper, err := NewURLMapper(strings.NewReader("https://radio-t.com* https://rdt.c*"))
	require.NoError(t, err)

	mapped, err := io.ReadAll(WithMapper(bytes.NewReader(buf.Bytes()), mapper))
	require.NoError(t, err)
	var m meta
	require.NoError(t, json.NewDecoder(bytes.NewReader(mapped)).Decode(&m))
	assert.Equal(t, "radio-t", m.Site, "the remapped header still names the site")

	size, err := (&Native{DataStore: b}).Import(bytes.NewReader(mapped), "radio-t")
	require.NoError(t, err, "a remap restores into the site it exported")
	assert.Equal(t, 2, size)
}

func TestNative_ImportWithMapperBadRecord(t *testing.T) {
	mapper, err := NewURLMapper(strings.NewReader("https://radio-t.com* https://rdt.c*"))
	require.NoError(t, err)
	good := `{"id":"c1","pid":"","text":"text","user":{"name":"user name","id":"user1"},"locator":{"site":"radio-t","url":"https://radio-t.com"},"time":"2017-12-20T15:18:22-06:00"}`
	tbl := []struct{ name, bad string }{
		{"bad value", `{"id":"c2","text":"text","time":"not a time"}`},
		{"truncated", `{"id":"c2","text":"te`},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			b := prep(t)
			inp := `{"version":1}` + "\n" + good + "\n" + tt.bad + "\n" + strings.ReplaceAll(good, `"c1"`, `"c3"`) + "\n"
			size, err := (&Native{DataStore: b}).Import(WithMapper(strings.NewReader(inp), mapper), "radio-t")
			require.Error(t, err, "a record the mapper can't read fails the import")
			assert.Equal(t, 0, size)
			comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
			require.NoError(t, err)
			assert.Len(t, comments, 2, "the site keeps its comments")
		})
	}
}

func TestNative_ImportWithMapper(t *testing.T) {
	b := prep(t) // write 2 comments

	// want to remap comments to https://rdt.c
	rules := `https://radio-t.com* https://rdt.c*`
	mapper, err := NewURLMapper(strings.NewReader(rules))
	assert.NoError(t, err)

	inp := `{"version":1,"users":[{"id":"user1","blocked":{"status":false,"until":"0001-01-01T00:00:00Z"},"verified":true},{"id":"user2","blocked":{"status":true,"until":"2100-01-01T00:00:00Z"},"verified":false}],"posts":[{"url":"https://radio-t.com","read_only":true}]}
	{"id":"efbc17f177ee1a1c0ee6e1e025749966ec071adc","pid":"","text":"some text, <a href=\"http://radio-t.com\" rel=\"nofollow\">link</a>","user":{"name":"user name","id":"user1","picture":"","ip":"293ec5b0cf154855258824ec7fac5dc63d176915","admin":false},"locator":{"site":"radio-t","url":"https://radio-t.com"},"score":0,"votes":{},"time":"2017-12-20T15:18:22-06:00"}
	{"id":"f863bd79-fec6-4a75-b308-61fe5dd02aa1","pid":"1234","text":"some text2","user":{"name":"user name","id":"user2","picture":"","ip":"293ec5b0cf154855258824ec7fac5dc63d176915","admin":false},"locator":{"site":"radio-t","url":"https://radio-t.com/2"},"score":0,"votes":{},"time":"2017-12-20T15:18:23-06:00"}`
	mappedReader := WithMapper(strings.NewReader(inp), mapper)

	b.AdminStore = admin.NewStaticStore("12345", nil, []string{}, "")
	r := Native{DataStore: b}
	size, err := r.Import(mappedReader, "radio-t")
	assert.NoError(t, err)
	assert.Equal(t, 2, size)

	comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
	assert.NoError(t, err)
	require.Equal(t, 2, len(comments))
	assert.Equal(t, "f863bd79-fec6-4a75-b308-61fe5dd02aa1", comments[0].ID)
	assert.Equal(t, "1234", comments[0].ParentID)
	assert.Equal(t, false, b.IsReadOnly(comments[0].Locator))
	assert.Equal(t, "https://rdt.c/2", comments[0].Locator.URL)

	assert.Equal(t, "efbc17f177ee1a1c0ee6e1e025749966ec071adc", comments[1].ID)
	assert.Equal(t, true, b.IsReadOnly(comments[1].Locator))
	assert.Equal(t, "https://rdt.c", comments[1].Locator.URL)

	assert.Equal(t, false, b.IsBlocked("radio-t", "user1"))
	assert.Equal(t, true, b.IsVerified("radio-t", "user1"))

	assert.Equal(t, true, b.IsBlocked("radio-t", "user2"))
	assert.Equal(t, false, b.IsVerified("radio-t", "user2"))
}

func TestNative_ImportWrongVersion(t *testing.T) {
	b := prep(t) // write 2 comments

	inp := `{"version":2,"users":[{"id":"user1","blocked":{"status":false,"until":"0001-01-01T00:00:00Z"},"verified":true},{"id":"user2","blocked":{"status":true,"until":"2018-12-23T02:55:22.472041-06:00"},"verified":false}],"posts":[{"url":"https://radio-t.com","read_only":true}]}
	{"id":"efbc17f177ee1a1c0ee6e1e025749966ec071adc","pid":"","text":"some text, <a href=\"http://radio-t.com\" rel=\"nofollow\">link</a>","user":{"name":"user name","id":"user1","picture":"","ip":"293ec5b0cf154855258824ec7fac5dc63d176915","admin":false},"locator":{"site":"radio-t","url":"https://radio-t.com"},"score":0,"votes":{},"time":"2017-12-20T15:18:22-06:00"}
	{"id":"f863bd79-fec6-4a75-b308-61fe5dd02aa1","pid":"1234","text":"some text2","user":{"name":"user name","id":"user2","picture":"","ip":"293ec5b0cf154855258824ec7fac5dc63d176915","admin":false},"locator":{"site":"radio-t","url":"https://radio-t.com/2"},"score":0,"votes":{},"time":"2017-12-20T15:18:23-06:00"}`

	b.AdminStore = admin.NewStaticStore("12345", nil, []string{}, "")
	r := Native{DataStore: b}
	size, err := r.Import(strings.NewReader(inp), "radio-t")
	assert.EqualError(t, err, "unexpected import file version 2")
	assert.Equal(t, 0, size)
}
func TestNative_ImportManyWithError(t *testing.T) {
	b := prep(t) // write 2 comments

	goodRec := `{"id":"%d","pid":"","text":"some text, <a href=\"http://radio-t.com\" rel=\"nofollow\">link</a>","user":{"name":"user name","id":"user1","picture":"","profile":"","admin":false},"locator":{"site":"radio-t","url":"https://radio-t.com"},"score":0,"votes":{},"time":"2017-12-20T15:18:22-06:00"}` + "\n"

	buf := &bytes.Buffer{}
	buf.WriteString(`{"version":1, "users":[], "posts":[]}` + "\n")
	for i := range 100 {
		fmt.Fprintf(buf, goodRec, i)
	}
	buf.WriteString("{}\n")
	buf.WriteString("{}\n")

	b.AdminStore = admin.NewStaticStore("12345", nil, []string{}, "")
	r := Native{DataStore: b}
	n, err := r.Import(buf, "radio-t")
	assert.EqualError(t, err, "failed to save 2 comments")
	assert.Equal(t, 100, n)
	comments, err := b.Find(store.Locator{SiteID: "radio-t", URL: "https://radio-t.com"}, "time", store.User{})
	assert.NoError(t, err)
	assert.Equal(t, 100, len(comments))
}

// makes new boltdb, put two records
func prep(t *testing.T) *service.DataStore {
	testDB := filepath.Join(t.TempDir(), "migrator.db")

	boltStore, err := engine.NewBoltDB(bolt.Options{NoSync: true}, engine.BoltSite{SiteID: "radio-t", FileName: testDB})
	assert.NoError(t, err)

	b := &service.DataStore{Engine: boltStore, AdminStore: admin.NewStaticStore("12345", nil, []string{}, "")}

	comment := store.Comment{
		ID:        "efbc17f177ee1a1c0ee6e1e025749966ec071adc",
		Text:      `some text, <a href="http://radio-t.com">link</a>`,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.Local),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "user1", Name: "user name"},
	}
	_, err = b.Create(comment)
	assert.NoError(t, err)

	comment = store.Comment{
		Text: "some text2", Timestamp: time.Date(2017, 12, 20, 15, 18, 23, 0, time.Local),
		Locator: store.Locator{URL: "https://radio-t.com/2", SiteID: "radio-t"},
		User:    store.User{ID: "user2", Name: "user name"},
	}
	_, err = b.Create(comment)
	assert.NoError(t, err)

	t.Cleanup(func() { require.NoError(t, b.Close()) })
	return b
}

func TestNative_ImportMalformedStream(t *testing.T) {
	tbl := []struct {
		name, tail string
	}{
		{"truncated", `{"id":"c2","text":"some te`},
		{"invalid json", `{"id":"c2", text}` + "\n" + `{"id":"c3","text":"x","locator":{"site":"radio-t","url":"https://radio-t.com"}}`},
	}
	for _, tt := range tbl {
		inp := `{"version":1,"users":[{"id":"user3","blocked":{"status":false},"verified":true}],"posts":[]}
	{"id":"c1","text":"some text","user":{"name":"user name","id":"user1"},"locator":{"site":"radio-t","url":"https://radio-t.com"},"time":"2017-12-20T15:18:22-06:00"}
	` + tt.tail
		readers := []struct {
			name string
			make func() io.Reader
		}{
			{"seekable", func() io.Reader { return strings.NewReader(inp) }},
			{"stream", func() io.Reader { return io.MultiReader(strings.NewReader(inp)) }},
		}
		for _, rd := range readers {
			t.Run(tt.name+", "+rd.name, func(t *testing.T) {
				b := prep(t)
				size, err := (&Native{DataStore: b}).Import(rd.make(), "radio-t")
				require.ErrorIs(t, err, ErrBackupDamaged)
				assert.Contains(t, err.Error(), "can't decode comment after 1 records")
				assert.Equal(t, 0, size)

				comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
				require.NoError(t, err)
				assert.Len(t, comments, 2, "the site keeps its comments")
				assert.False(t, b.IsVerified("radio-t", "user3"), "no metadata from the damaged backup")
				require.ErrorIs(t, CheckNativeBackup(strings.NewReader(inp), "radio-t"), ErrBackupDamaged)
			})
		}
	}
}

// only the header and the first comment are read, so a caller with a stream doesn't wait for its end
func TestCheckNativeSite(t *testing.T) {
	const comment = `{"id":"c1","locator":{"site":"radio-t","url":"https://radio-t.com"}}` + "\n"
	const header = `{"version":1,"site":"radio-t","users":[],"posts":[]}` + "\n"
	tbl := []struct {
		name, inp string
		err       error
	}{
		{name: "site in the header", inp: header + comment},
		{name: "site in the first comment", inp: `{"version":1,"users":[],"posts":[]}` + "\n" + comment},
		{name: "another site", inp: `{"version":1,"site":"other","users":[],"posts":[]}` + "\n" + comment, err: ErrSiteMismatch},
		{name: "no site", inp: `{"version":1,"users":[],"posts":[]}` + "\n" + `{"id":"c1"}` + "\n", err: ErrSiteUnknown},
		{name: "another format", inp: `{"version":1,"comments":[]}` + "\n", err: ErrNotNativeBackup},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckNativeSite(strings.NewReader(tt.inp), "radio-t")
			if tt.err != nil {
				require.ErrorIs(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			rest := iotest.ErrReader(errors.New("read past the first comment"))
			require.NoError(t, CheckNativeSite(io.MultiReader(strings.NewReader(tt.inp), rest), "radio-t"))
		})
	}
}

func TestNative_ImportRefusesDamagedFirstRecord(t *testing.T) {
	// the header names the site, so the site check passes without reading the first comment
	inp := `{"version":1,"site":"radio-t","users":[],"posts":[]}` + "\n" + `{"id":"c1","text":"some te`
	b := prep(t)
	_, err := readNativeHead(json.NewDecoder(strings.NewReader(inp)), "radio-t")
	require.NoError(t, err, "the start of the backup is fine")
	require.ErrorIs(t, CheckNativeBackup(strings.NewReader(inp), "radio-t"), ErrBackupDamaged)

	size, err := (&Native{DataStore: b}).Import(strings.NewReader(inp), "radio-t")
	require.ErrorIs(t, err, ErrBackupDamaged)
	assert.Equal(t, 0, size)
	comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
	require.NoError(t, err)
	assert.Len(t, comments, 2, "the site keeps its comments")
}

func TestNative_ImportRefusesFailedExport(t *testing.T) {
	// a streamed export that fails part way ends with the error of the response, as it had started already
	head := `{"version":1,"site":"radio-t","users":[],"posts":[]}` + "\n"
	comment := `{"id":"c1","locator":{"site":"radio-t","url":"https://radio-t.com"}}` + "\n"
	failure := `{"code":0,"details":"export failed","error":"can't get list of posts"}` + "\n"
	for name, inp := range map[string]string{"after the header": head + failure, "after a comment": head + comment + failure} {
		t.Run(name, func(t *testing.T) {
			b := prep(t)
			require.ErrorIs(t, CheckNativeBackup(strings.NewReader(inp), "radio-t"), ErrBackupDamaged)
			_, err := (&Native{DataStore: b}).Import(strings.NewReader(inp), "radio-t")
			require.ErrorIs(t, err, ErrBackupDamaged)
			assert.Contains(t, err.Error(), "the export that wrote it failed part way")
			comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
			require.NoError(t, err)
			assert.Len(t, comments, 2, "the site keeps its comments")
		})
	}
}

func TestNative_ImportRefusesForeignFormat(t *testing.T) {
	commento, err := os.ReadFile("testdata/commento.json")
	require.NoError(t, err)
	tbl := []struct{ name, inp string }{
		{"commento export", string(commento)},
		{"first native layout, comments inside the header", `{"version":1, "comments":[` + "\n" +
			`{"id":"c1","locator":{"site":"radio-t","url":"https://radio-t.com"}}` + "\n" + `],` + "\n" + `"meta":{"users":[],"posts":[]}}`},
		{"version only", `{"version":1}`},
		{"empty object", `{}`},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			b := prep(t)
			require.ErrorIs(t, CheckNativeBackup(strings.NewReader(tt.inp), "radio-t"), ErrNotNativeBackup)

			size, err := (&Native{DataStore: b}).Import(strings.NewReader(tt.inp), "radio-t")
			require.ErrorIs(t, err, ErrNotNativeBackup)
			assert.Equal(t, 0, size)
			comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
			require.NoError(t, err)
			assert.Len(t, comments, 2, "the site keeps its comments")
		})
	}
}

func TestNative_ImportVersionZero(t *testing.T) {
	// the backups written before the metadata line was added hold the comments alone
	b := prep(t)
	inp := `{"id":"c1","text":"text","user":{"name":"user name","id":"user1"},` +
		`"locator":{"site":"radio-t","url":"https://radio-t.com/3"},"time":"2017-12-20T15:18:22-06:00"}` + "\n" +
		`{"id":"c2","text":"text","user":{"name":"user name","id":"user1"},` +
		`"locator":{"site":"radio-t","url":"https://radio-t.com/3"},"time":"2017-12-20T15:18:23-06:00"}`
	size, err := (&Native{DataStore: b}).Import(strings.NewReader(inp), "radio-t")
	require.NoError(t, err)
	assert.Equal(t, 2, size, "the first comment is restored too")
	comments, err := b.Last("radio-t", 10, time.Time{}, store.User{})
	require.NoError(t, err)
	assert.Len(t, comments, 2, "the backup's comments replace the site's")

	_, err = (&Native{DataStore: prep(t)}).Import(strings.NewReader(strings.ReplaceAll(inp, `"radio-t"`, `"other"`)), "radio-t")
	require.ErrorIs(t, err, ErrSiteMismatch, "the site of its first comment is checked")
}

func TestNative_ImportHeaderWithoutVersion(t *testing.T) {
	b := prep(t)
	inp := `{"users":[{"id":"user3","blocked":{"status":true,"until":"2100-01-01T00:00:00Z"}}],"posts":[]}` + "\n" +
		`{"id":"c1","text":"text","user":{"name":"user name","id":"user1"},` +
		`"locator":{"site":"radio-t","url":"https://radio-t.com/3"},"time":"2017-12-20T15:18:22-06:00"}`
	size, err := (&Native{DataStore: b}).Import(strings.NewReader(inp), "radio-t")
	require.NoError(t, err, "a metadata line without a version is read as version 0")
	assert.Equal(t, 1, size)
	assert.True(t, b.IsBlocked("radio-t", "user3"), "metadata restored")
}

func TestNative_ImportReadsSeekableInputFromItsPosition(t *testing.T) {
	b := prep(t)
	inp := "junk before the backup" + `{"version":1,"users":[],"posts":[]}` + "\n" +
		`{"id":"c1","text":"text","user":{"name":"user name","id":"user1"},` +
		`"locator":{"site":"radio-t","url":"https://radio-t.com/3"},"time":"2017-12-20T15:18:22-06:00"}`
	rd := strings.NewReader(inp)
	_, err := rd.Seek(int64(len("junk before the backup")), io.SeekStart)
	require.NoError(t, err)
	size, err := (&Native{DataStore: b}).Import(rd, "radio-t")
	require.NoError(t, err)
	assert.Equal(t, 1, size, "the second read starts where the first one did")
}

func TestNative_ImportRestoresMetasWhenCommentRejected(t *testing.T) {
	b := prep(t)

	inp := `{"version":1,"users":[{"id":"user1","blocked":{"status":false},"verified":true},{"id":"user2","blocked":{"status":true,"until":"2100-01-01T00:00:00Z"}}],"posts":[{"url":"https://radio-t.com","read_only":true}]}
	{"id":"c1","text":"some text","user":{"name":"user name","id":"user1"},"locator":{"site":"radio-t","url":"https://radio-t.com"},"time":"2017-12-20T15:18:22-06:00"}
	{}`

	r := Native{DataStore: b}
	size, err := r.Import(strings.NewReader(inp), "radio-t")
	require.EqualError(t, err, "failed to save 1 comments")
	assert.Equal(t, 1, size)
	assert.True(t, b.IsVerified("radio-t", "user1"), "verified flag restored")
	assert.True(t, b.IsBlocked("radio-t", "user2"), "block restored")
	assert.True(t, b.IsReadOnly(store.Locator{SiteID: "radio-t", URL: "https://radio-t.com"}), "read-only post restored")
}

func TestNative_ImportKeepsCommentsOfReadOnlyPost(t *testing.T) {
	b := prep(t)

	closed := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	require.NoError(t, b.SetReadOnly(closed, true))

	// a restore into the same store, as the remap does: the site is cleared and the post stays read-only
	buf := &bytes.Buffer{}
	_, err := (&Native{DataStore: b}).Export(buf, "radio-t")
	require.NoError(t, err)
	size, err := (&Native{DataStore: b}).Import(buf, "radio-t")
	require.NoError(t, err)
	assert.Equal(t, 2, size)

	comments, err := b.Engine.Find(engine.FindRequest{Locator: closed})
	require.NoError(t, err)
	require.Len(t, comments, 1, "the comment of the read-only post is back")
	assert.Equal(t, "efbc17f177ee1a1c0ee6e1e025749966ec071adc", comments[0].ID)
	assert.True(t, b.IsReadOnly(closed), "the post is still read-only")
}

func TestNative_ImportKeepsCommentsWithRestrictedWords(t *testing.T) {
	b := prep(t)

	buf := &bytes.Buffer{}
	_, err := (&Native{DataStore: b}).Export(buf, "radio-t")
	require.NoError(t, err)

	// both stored comments hold a word restricted after they were written
	b.RestrictedWordsMatcher = service.NewRestrictedWordsMatcher(service.StaticRestrictedWordsLister{Words: []string{"text*"}})
	size, err := (&Native{DataStore: b}).Import(buf, "radio-t")
	require.NoError(t, err)
	assert.Equal(t, 2, size)
}

func TestNative_ImportSkipsRecordWithWrongValue(t *testing.T) {
	b := prep(t)

	inp := `{"version":1,"users":[{"id":"user1","blocked":{"status":false},"verified":true}],"posts":[]}
	{"id":"c1","text":"text 1","user":{"name":"user name","id":"user1"},"locator":{"site":"radio-t","url":"https://radio-t.com"},"time":"2017-12-20T15:18:22-06:00"}
	{"id":"c2","text":"text 2","user":{"name":"user name","id":"user1"},"locator":{"site":"radio-t","url":"https://radio-t.com"},"score":"x","time":"2017-12-20T15:18:23-06:00"}
	{"id":"c3","text":"text 3","user":{"name":"user name","id":"user1"},"locator":{"site":"radio-t","url":"https://radio-t.com"},"time":"not a time"}
	{"id":"c4","text":"text 4","user":{"name":"user name","id":"user1"},"locator":{"site":"radio-t","url":"https://radio-t.com"},"time":"2017-12-20T15:18:25-06:00"}`

	r := Native{DataStore: b}
	size, err := r.Import(strings.NewReader(inp), "radio-t")
	require.EqualError(t, err, "failed to save 2 comments")
	assert.Equal(t, 2, size)

	comments, err := b.Find(store.Locator{SiteID: "radio-t", URL: "https://radio-t.com"}, "time", store.User{})
	require.NoError(t, err)
	ids := make([]string, 0, len(comments))
	for _, c := range comments {
		ids = append(ids, c.ID)
	}
	assert.Equal(t, []string{"c1", "c4"}, ids, "records after a wrong value are restored")
	assert.True(t, b.IsVerified("radio-t", "user1"))
}

func TestNative_ExportKeepsStoredComments(t *testing.T) {
	b := prep(t) // write 2 comments
	b.MaxVotes = service.UnlimitedVotes
	_, err := b.Vote(service.VoteReq{Locator: store.Locator{SiteID: "radio-t", URL: "https://radio-t.com"},
		CommentID: "efbc17f177ee1a1c0ee6e1e025749966ec071adc", UserID: "user3", UserIP: "1.2.3.4", Val: true})
	require.NoError(t, err)
	require.NoError(t, b.SetBlock("radio-t", "user1", true, time.Hour))

	buf := &bytes.Buffer{}
	r := Native{DataStore: b}
	size, err := r.Export(buf, "radio-t")
	require.NoError(t, err)
	assert.Equal(t, 2, size)

	dec := json.NewDecoder(buf)
	require.NoError(t, dec.Decode(&meta{}))
	c := store.Comment{}
	require.NoError(t, dec.Decode(&c))
	require.Equal(t, "efbc17f177ee1a1c0ee6e1e025749966ec071adc", c.ID)
	assert.Equal(t, map[string]bool{"user3": true}, c.Votes, "votes are exported")
	assert.Equal(t, 1, c.Score)
	assert.Empty(t, c.VotedIPs, "voters' IP hashes are not exported")
	assert.False(t, c.User.Blocked, "blocked status lives in the users meta, not in the comment")
}

func TestNative_ExportDropsTitleOfDeletedComment(t *testing.T) {
	b := prep(t) // write 2 comments
	const deletedID = "efbc17f177ee1a1c0ee6e1e025749966ec071adc"

	// both comments get a title, and the first is stored the way a delete used to leave it: no text, the title kept
	for _, post := range []string{"https://radio-t.com", "https://radio-t.com/2"} {
		comments, err := b.Engine.Find(engine.FindRequest{Locator: store.Locator{SiteID: "radio-t", URL: post}})
		require.NoError(t, err)
		require.Len(t, comments, 1)
		c := comments[0]
		c.PostTitle = "title sent with the comment"
		if c.ID == deletedID {
			c.Text, c.Orig, c.Deleted = "", "", true
		}
		require.NoError(t, b.Engine.Update(c))
	}

	buf := &bytes.Buffer{}
	size, err := (&Native{DataStore: b}).Export(buf, "radio-t")
	require.NoError(t, err)
	require.Equal(t, 2, size)

	dec := json.NewDecoder(buf)
	require.NoError(t, dec.Decode(&meta{}))
	titles := map[bool]string{}
	for range size {
		c := store.Comment{}
		require.NoError(t, dec.Decode(&c))
		require.Equal(t, c.ID == deletedID, c.Deleted)
		titles[c.Deleted] = c.PostTitle
	}
	assert.Equal(t, map[bool]string{true: "", false: "title sent with the comment"}, titles,
		"the title of a deleted comment is not exported, the title of another comment is")
}

func TestNative_ImportClearsBlockedMarkInComments(t *testing.T) {
	b := prep(t)

	// backups made by earlier versions carry "block":true inside comments of a user blocked at export time
	inp := `{"version":1,"users":[],"posts":[]}
	{"id":"c1","text":"some text","user":{"name":"user name","id":"user1","block":true},"locator":{"site":"radio-t","url":"https://radio-t.com"},"votes":{"user3":true},"score":1,"time":"2017-12-20T15:18:22-06:00"}`

	r := Native{DataStore: b}
	size, err := r.Import(strings.NewReader(inp), "radio-t")
	require.NoError(t, err)
	assert.Equal(t, 1, size)

	comments, err := b.Find(store.Locator{SiteID: "radio-t", URL: "https://radio-t.com"}, "time", store.User{})
	require.NoError(t, err)
	require.Len(t, comments, 1)
	assert.False(t, comments[0].User.Blocked, "user is not blocked after restore")
	assert.Equal(t, 1, comments[0].Score)
}

func TestNative_ImportRestoresUserDetails(t *testing.T) {
	b := prep(t)

	inp := `{"version":1,"users":[{"id":"user1","details":{"user_id":"user1","email":"user1@example.com"}},{"id":"user2","details":{"user_id":"user2","telegram":"user2_tg"}}],"posts":[]}
	{"id":"c1","text":"some text","user":{"name":"user name","id":"user1"},"locator":{"site":"radio-t","url":"https://radio-t.com"},"time":"2017-12-20T15:18:22-06:00"}`

	r := Native{DataStore: b}
	_, err := r.Import(strings.NewReader(inp), "radio-t")
	require.NoError(t, err)

	email, err := b.GetUserEmail("radio-t", "user1")
	require.NoError(t, err)
	assert.Equal(t, "user1@example.com", email)
	tg, err := b.GetUserTelegram("radio-t", "user2")
	require.NoError(t, err)
	assert.Equal(t, "user2_tg", tg, "telegram restored")
}

func TestNative_ExportImportKeepsEachUsersDetails(t *testing.T) {
	b := prep(t)

	// user1 sorts before user2 in the details bucket, so a value left over from user1's record would reach user2's
	_, err := b.SetUserTelegram("radio-t", "user1", "user1_tg")
	require.NoError(t, err)
	_, err = b.SetUserEmail("radio-t", "user2", "user2@example.com")
	require.NoError(t, err)
	_, err = b.SetUserGithubAccount("radio-t", "github_login", "github_account")
	require.NoError(t, err)

	r := Native{DataStore: b}
	buf := &bytes.Buffer{}
	_, err = r.Export(buf, "radio-t")
	require.NoError(t, err)
	assert.Contains(t, buf.String(), `"github_account":"github_account"`, "the github account goes into the export")
	// the restore has to bring the record back, not find it left in the store
	require.NoError(t, b.DeleteUserDetail("radio-t", "github_login", engine.UserGithubAccount))
	_, err = r.Import(buf, "radio-t")
	require.NoError(t, err)

	account, err := b.GetUserGithubAccount("radio-t", "github_login")
	require.NoError(t, err)
	assert.Equal(t, "github_account", account, "github account restored")

	tg, err := b.GetUserTelegram("radio-t", "user1")
	require.NoError(t, err)
	assert.Equal(t, "user1_tg", tg)
	email, err := b.GetUserEmail("radio-t", "user1")
	require.NoError(t, err)
	assert.Empty(t, email, "telegram-only user has no email after restore")

	email, err = b.GetUserEmail("radio-t", "user2")
	require.NoError(t, err)
	assert.Equal(t, "user2@example.com", email)
	tg, err = b.GetUserTelegram("radio-t", "user2")
	require.NoError(t, err)
	assert.Empty(t, tg, "email-only user has no telegram after restore")
}

// import reads a record only when a writer is free for it, so a slow store holds back the reading
// of the export instead of piling decoded records up in memory
func TestNative_ImportWaitsForFreeWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := &blockingStore{release: make(chan struct{})}
		pr, pw := io.Pipe()
		var sent atomic.Int32 // records the import has read from the pipe
		go func() {
			_, _ = io.WriteString(pw, `{"version":1}`+"\n")
			for i := range 10 {
				rec := fmt.Sprintf(`{"id":"%d","locator":{"site":"radio-t","url":"https://radio-t.com"}}`+"\n", i)
				if _, err := io.WriteString(pw, rec); err != nil {
					return
				}
				sent.Add(1)
			}
			_ = pw.Close()
		}()

		// Import reads the whole backup before it writes anything, so the writing stage is driven directly
		var size int
		var err error
		done := make(chan struct{})
		go func() {
			defer close(done)
			dec := json.NewDecoder(pr)
			head, e := readNativeHead(dec, "radio-t")
			if e != nil {
				err = e
				return
			}
			size, err = (&Native{DataStore: st, Concurrent: 2}).restore(dec, head, "radio-t")
		}()

		synctest.Wait()
		assert.Equal(t, int32(2), st.started.Load(), "two writes run")
		assert.Equal(t, int32(3), sent.Load(), "one more record is read, then reading waits for a free writer")

		close(st.release)
		<-done
		require.NoError(t, err)
		assert.Equal(t, 10, size)
		assert.Equal(t, int32(10), st.started.Load())
	})
}

// blockingStore is a nativeStore whose Create waits until release is closed
type blockingStore struct {
	release chan struct{}
	started atomic.Int32
}

func (s *blockingStore) Create(c store.Comment) (string, error) {
	s.started.Add(1)
	<-s.release
	return c.ID, nil
}

func (*blockingStore) FindRaw(store.Locator) ([]store.Comment, error)  { return nil, nil }
func (*blockingStore) List(string, int, int) ([]store.PostInfo, error) { return nil, nil }
func (*blockingStore) DeleteAll(string) error                          { return nil }
func (*blockingStore) Metas(string) ([]service.UserMetaData, []service.PostMetaData, error) {
	return nil, nil, nil
}

func (*blockingStore) SetMetas(string, []service.UserMetaData, []service.PostMetaData) error {
	return nil
}

func TestNative_ExportImportKeepsReadOnlyPostWithoutComments(t *testing.T) {
	src := prep(t)
	closed := store.Locator{SiteID: "radio-t", URL: "https://radio-t.com/closed-before-comments"}
	require.NoError(t, src.SetReadOnly(closed, true))
	buf := &bytes.Buffer{}
	_, err := (&Native{DataStore: src}).Export(buf, "radio-t")
	require.NoError(t, err)

	dst := prep(t) // a separate database, as on a new server
	require.False(t, dst.IsReadOnly(closed))
	_, err = (&Native{DataStore: dst}).Import(buf, "radio-t")
	require.NoError(t, err)
	assert.True(t, dst.IsReadOnly(closed), "the post stays closed after a restore")
}
