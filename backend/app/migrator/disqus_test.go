package migrator

import (
	"image/color"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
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

func TestDisqus_ConvertKeepsLineBreaks(t *testing.T) {
	export := `<disqus xmlns="http://disqus.com" xmlns:dsq="http://disqus.com/disqus-internals">
    <thread dsq:id="1"><link>https://example.com/p1</link><title>title</title></thread>
    <post dsq:id="1">
        <message>
            <![CDATA[<p>first` + "\n" + `second</p><pre><code>if x:` + "\n\t" + `y()</code></pre>]]>
        </message>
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
	require.Len(t, res, 1)
	assert.Equal(t, "<p>first\nsecond</p><pre><code>if x:\n\ty()</code></pre>", res[0].Text)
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

// a character XML does not allow costs neither its comment nor the ones after it, and is replaced in the text
func TestDisqus_ImportCharactersXMLDoesNotAllow(t *testing.T) {
	const title, name, text = "Post", "User 2", "<p>text 2</p>"
	tbl := []struct {
		name                         string
		inTitle, inName, inText      string // of the thread and of the second of its three comments
		wantTitle, wantName, wantTxt string
	}{
		{"form feed in a thread title", "Po\fst", name, text, "Po st", name, text},
		{"form feed in an author name", title, "User\f2", text, title, name, text},
		{"control characters in a comment", title, name, "<p>a\x00b\x08c\vd\x0ee\x1ff</p>", title, name, "<p>a b c d e f</p>"},
		{"U+FFFE and U+FFFF in a comment", title, name, "<p>a\uFFFEb\uFFFFc</p>", title, name, "<p>a\uFFFDb\uFFFDc</p>"},
	}
	for _, tt := range tbl {
		post := func(n, name, text string) string {
			return `<post dsq:id="` + n + `"><message><![CDATA[` + text + `]]></message><createdAt>2020-01-01T10:00:0` + n + `Z</createdAt>` +
				`<isDeleted>false</isDeleted><isSpam>false</isSpam><author><name>` + name + `</name><username>user` + n +
				`</username></author><thread dsq:id="t1"/></post>`
		}
		export := `<disqus xmlns="http://disqus.com" xmlns:dsq="http://disqus.com/disqus-internals">` +
			`<thread dsq:id="t1"><link>https://example.com/p1</link><title>` + tt.inTitle + `</title></thread>` +
			post("1", "User 1", "<p>text 1</p>") + post("2", tt.inName, tt.inText) + post("3", "User 3", "<p>text 3</p>") + `</disqus>`

		check := func(t *testing.T, d Disqus, r io.Reader) (last store.Comment) {
			t.Helper()
			ds := newAvatarTestStore(t)
			_, err := ds.Create(store.Comment{ID: "old", Text: "old comment", User: store.User{ID: "old_user", Name: "Old"},
				Locator: store.Locator{SiteID: "test", URL: "https://example.com/old"}})
			require.NoError(t, err)
			d.DataStore = ds
			size, err := d.Import(r, "test")
			require.NoError(t, err)
			assert.Equal(t, 3, size)
			comments, err := ds.Last("test", 10, time.Time{}, adminUser)
			require.NoError(t, err)
			require.Len(t, comments, 3, "every comment of the export, in place of the old one")
			assert.Equal(t, "<p>text 1</p>", comments[2].Text)
			assert.Equal(t, tt.wantTxt, comments[1].Text)
			assert.Equal(t, tt.wantName, comments[1].User.Name)
			assert.Equal(t, tt.wantTitle, comments[1].PostTitle)
			assert.Equal(t, "<p>text 3</p>", comments[0].Text)
			return comments[0]
		}
		t.Run(tt.name, func(t *testing.T) {
			check(t, Disqus{}, iotest.OneByteReader(strings.NewReader(export))) // every character split between reads
		})
		t.Run(tt.name+", with avatars", func(t *testing.T) {
			f := newFakeDisqus(t)
			f.images["user3"] = testPNG(t, color.RGBA{R: 255, A: 255})
			avatars, _, _ := testAvatars(t, f)
			last := check(t, Disqus{avatars: avatars}, strings.NewReader(export))
			assert.NotEmpty(t, last.User.Picture, "the avatars after the character are fetched too")
		})
	}
}
