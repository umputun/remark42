package migrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
	"github.com/umputun/remark42/backend/app/store/service"
)

func TestDisqus_Import(t *testing.T) {
	b, err := engine.NewBoltDB(bolt.Options{NoSync: true}, engine.BoltSite{FileName: filepath.Join(t.TempDir(), "remark-test.db"), SiteID: "test"})
	require.NoError(t, err, "create store")
	dataStore := service.DataStore{Engine: b, AdminStore: admin.NewStaticStore("12345", nil, []string{}, "")}
	defer dataStore.Close()
	d := Disqus{DataStore: &dataStore}
	fh, err := os.Open("testdata/disqus.xml")
	require.NoError(t, err)
	size, err := d.Import(fh, "test")
	assert.NoError(t, err)
	assert.Equal(t, 4, size)

	last, err := dataStore.Last("test", 10, time.Time{}, adminUser)
	assert.NoError(t, err)
	require.Equal(t, 4, len(last), "4 comments imported")

	c := last[len(last)-1] // last reverses, get first one
	assert.True(t, strings.HasPrefix(c.Text, "<p>The quick brown fox"))
	assert.Equal(t, "299619020", c.ID)
	assert.Equal(t, "", c.ParentID)
	assert.Equal(t, store.Locator{SiteID: "test", URL: "https://radio-t.com/p/2011/03/05/podcast-229/"}, c.Locator)
	assert.Equal(t, "Alexander Blah", c.User.Name)
	assert.Equal(t, "disqus_328c8b68974aef73785f6b38c3d3fedfdf941434", c.User.ID)
	assert.Equal(t, "2ba6b71dbf9750ae3356cce14cac6c1b1962747c", c.User.IP)
	assert.True(t, c.Imported)

	c = last[1] // get comment with empty username
	assert.Equal(t, "No Username", c.User.Name)
	assert.Equal(t, "disqus_62e24ea213756cda0339e1074819f15e25214361", c.User.ID)

	posts, err := dataStore.List("test", 0, 0)
	assert.NoError(t, err)
	assert.Equal(t, 2, len(posts), "2 posts")

	count, err := dataStore.Count(store.Locator{SiteID: "test", URL: "https://radio-t.com/p/2011/03/05/podcast-229/"})
	assert.NoError(t, err)
	assert.Equal(t, 2, count)
}

func TestDisqus_ImportDeletedThread(t *testing.T) {
	b, err := engine.NewBoltDB(bolt.Options{NoSync: true}, engine.BoltSite{FileName: filepath.Join(t.TempDir(), "remark-test.db"), SiteID: "test"})
	require.NoError(t, err, "create store")
	dataStore := service.DataStore{Engine: b, AdminStore: admin.NewStaticStore("12345", nil, []string{}, "")}
	defer dataStore.Close()
	d := Disqus{DataStore: &dataStore}
	fh, err := os.Open("testdata/disqus-deleted-thread.xml")
	require.NoError(t, err)
	size, err := d.Import(fh, "test")
	assert.NoError(t, err)
	assert.Equal(t, 2, size)

	last, err := dataStore.Last("test", 10, time.Time{}, adminUser)
	assert.NoError(t, err)
	require.Equal(t, 2, len(last), "2 comments imported")

	c := last[len(last)-1] // last reverses, get first one
	assert.True(t, strings.HasPrefix(c.Text, "<p>Google App Engine "), c.Text)
	assert.Equal(t, "299986072", c.ID)
	assert.Equal(t, "", c.ParentID)
	assert.Equal(t, store.Locator{SiteID: "test", URL: "http://radio-t.umputun.com/2011/03/229_8880.html"}, c.Locator)
	assert.Equal(t, "No Username", c.User.Name)
	assert.Equal(t, "disqus_62e24ea213756cda0339e1074819f15e25214361", c.User.ID)
	assert.Equal(t, "7001968ea3f6c9013a9f0a3650f200c10c927638", c.User.IP)
	assert.True(t, c.Imported)

	c = last[1] // get comment with empty username
	assert.Equal(t, "No Username", c.User.Name)
	assert.Equal(t, "disqus_62e24ea213756cda0339e1074819f15e25214361", c.User.ID)
}

func TestDisqus_ImportDeletedPost(t *testing.T) {
	b, err := engine.NewBoltDB(bolt.Options{NoSync: true}, engine.BoltSite{FileName: filepath.Join(t.TempDir(), "remark-test.db"), SiteID: "test"})
	require.NoError(t, err, "create store")
	dataStore := service.DataStore{Engine: b, AdminStore: admin.NewStaticStore("12345", nil, []string{}, "")}
	defer dataStore.Close()
	d := Disqus{DataStore: &dataStore}
	fh, err := os.Open("testdata/disqus-deleted-post.xml")
	require.NoError(t, err)
	size, err := d.Import(fh, "test")
	assert.NoError(t, err)
	assert.Equal(t, 3, size, "1 post deleted")

	last, err := dataStore.Last("test", 10, time.Time{}, adminUser)
	assert.NoError(t, err)
	require.Equal(t, 3, len(last), "3 comments imported")

	c := last[len(last)-1] // last reverses, get first one
	assert.True(t, strings.HasPrefix(c.Text, "<p>Microsoft "), c.Text)
	assert.Equal(t, "299744309", c.ID)
	assert.Equal(t, "", c.ParentID)
	assert.Equal(t, store.Locator{SiteID: "test", URL: "https://radio-t.com/p/2011/03/05/podcast-229/"}, c.Locator)
	assert.Equal(t, "mikhail", c.User.Name)
	assert.Equal(t, "disqus_1b6709749c0cab163db9070cc4edf3322b398d8c", c.User.ID)
	assert.Equal(t, "9d3657a95a4e341510404bd8bf1a363faefd4ba4", c.User.IP)
	assert.True(t, c.Imported)
}

func TestDisqus_Convert(t *testing.T) {
	d := Disqus{}
	fh, err := os.Open("testdata/disqus.xml")
	require.NoError(t, err)
	res := make([]store.Comment, 0, 4)
	err = d.convert(fh, "test", nil, func(c store.Comment) error {
		res = append(res, c)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 5, len(res), "4 comments and 1 spam placeholder, 1 bad excluded")
	var spam []store.Comment
	for _, c := range res {
		if c.Deleted {
			spam = append(spam, c)
		}
	}
	require.Len(t, spam, 1, "spam is kept as a deleted placeholder")
	assert.Empty(t, spam[0].Text)
	assert.Equal(t, "deleted", spam[0].User.ID)
	assert.Empty(t, spam[0].User.IP)

	exp0 := store.Comment{
		ID: "299619020",
		Locator: store.Locator{
			SiteID: "test",
			URL:    "https://radio-t.com/p/2011/03/05/podcast-229/",
		},
		Text: `<p>The quick brown fox jumps over the lazy dog.</p><p><a href="https://https://radio-t.com" rel="nofollow noopener" title="radio-t">some link</a></p>`,
		User: store.User{
			Name: "Alexander Blah",
			ID:   "disqus_328c8b68974aef73785f6b38c3d3fedfdf941434",
			IP:   "178.178.178.178",
		},
		PostTitle: "Радио-Т: Радио-Т 229",
		Imported:  true,
	}
	exp0.Timestamp, _ = time.Parse("2006-01-02T15:04:05Z", "2011-08-31T15:16:29Z")
	assert.Equal(t, exp0, res[0])
}

// a thread is read for its id, link, title and deleted mark, so a value that does not parse in one of its
// other fields keeps neither the thread nor its comments out of the import
func TestDisqus_ConvertThreadWithUnreadFields(t *testing.T) {
	tbl := []struct{ name, field string }{
		{name: "creation date in another format", field: `<createdAt>2011-03-07 20:46:25</createdAt>`},
		{name: "closed mark not a boolean", field: `<isClosed>no</isClosed>`},
		{name: "anonymous mark not a boolean", field: `<author><isAnonymous>no</isAnonymous></author>`},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			export := `<?xml version="1.0" encoding="utf-8"?>
<disqus xmlns="http://disqus.com" xmlns:dsq="http://disqus.com/disqus-internals">
    <thread dsq:id="1">
        <link>https://example.com/1</link>
        <title>post 1</title>
        ` + tt.field + `
        <isDeleted>false</isDeleted>
    </thread>
    <post dsq:id="11">
        <message>first</message>
        <createdAt>2011-08-31T15:16:29Z</createdAt>
        <author><name>user</name><username>user</username></author>
        <thread dsq:id="1"/>
        <isDeleted>false</isDeleted>
        <isSpam>false</isSpam>
    </post>
</disqus>`
			var res []store.Comment
			err := (&Disqus{}).convert(strings.NewReader(export), "test", nil, func(c store.Comment) error {
				res = append(res, c)
				return nil
			})
			require.NoError(t, err)
			require.Len(t, res, 1, "the comment of the thread is imported")
			assert.Equal(t, store.Locator{SiteID: "test", URL: "https://example.com/1"}, res[0].Locator)
			assert.Equal(t, "post 1", res[0].PostTitle)
		})
	}
}
