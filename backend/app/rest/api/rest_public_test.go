package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-pkgz/auth/v2/token"
	cache "github.com/go-pkgz/lcw/v2"
	R "github.com/go-pkgz/rest"
	"github.com/go-pkgz/routegroup"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"

	"github.com/umputun/remark42/backend/app/store"
	adminstore "github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
	"github.com/umputun/remark42/backend/app/store/image"
	"github.com/umputun/remark42/backend/app/store/service"
)

func TestRest_Ping(t *testing.T) {
	ts, _ := startupT(t)

	resp, err := http.Get(ts.URL + "/api/v1/ping")
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.Equal(t, "pong", string(body))
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "remark42", resp.Header.Get("App-Name"))
}

func TestRest_PingNoSignature(t *testing.T) {
	ts, _ := startupT(t, func(srv *Rest) {
		srv.DisableSignature = true
	})

	resp, err := http.Get(ts.URL + "/api/v1/ping")
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.Equal(t, "pong", string(body))
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "", resp.Header.Get("App-Name"))
}

func TestRest_Preview(t *testing.T) {
	ts, srv := startupT(t)

	b, code := call(t, http.MethodPost, ts.URL+"/api/v1/preview",
		`{"text": "test 123", "locator":{"url": "https://radio-t.com/blah1", "site": "radio-t"}}`, adminPasswd)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "<p>test 123</p>\n", b)

	_, code = call(t, http.MethodPost, ts.URL+"/api/v1/preview", "bad", adminPasswd)
	assert.Equal(t, http.StatusBadRequest, code)

	b, code = call(t, http.MethodPost, ts.URL+"/api/v1/preview",
		fmt.Sprintf(`{"text": "![non-existent.jpg](%s/api/v1/picture/dev_user/bad_picture)", "locator":{"url": "https://radio-t.com/blah1", "site": "radio-t"}}`, srv.RemarkURL), adminPasswd)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, `{"code":20,"details":"can't load picture from the comment","error":"image not found"}`+"\n", b)

	// test quotes with and without smartypants
	b, code = call(t, http.MethodPost, ts.URL+"/api/v1/preview",
		`{"text": "\"quoted\" text", "locator":{"url": "https://radio-t.com/blah1", "site": "radio-t"}}`, adminPasswd)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "<p>«quoted» text</p>\n", b)

	srv.privRest.disableFancyTextFormatting = true
	b, code = call(t, http.MethodPost, ts.URL+"/api/v1/preview",
		`{"text": "\"quoted\" text", "locator":{"url": "https://radio-t.com/blah1", "site": "radio-t"}}`, adminPasswd)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "<p>&#34;quoted&#34; text</p>\n", b)
}

func TestRest_PreviewWithWrongImage(t *testing.T) {
	ts, srv := startupT(t)
	logs := captureLog(t)

	body, code := call(t, http.MethodPost, ts.URL+"/api/v1/preview",
		fmt.Sprintf(`{"text": "![non-existent.jpg](%s/api/v1/picture/dev_user/bad_picture)", "locator":{"url": "https://radio-t.com/blah1", "site": "radio-t"}}`, srv.RemarkURL), adminPasswd)
	e := decodeError(t, body)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, errorResponse{Error: "image not found", Details: "can't load picture from the comment", Code: 20}, e,
		"the store error is replaced in the body")
	assert.NotContains(t, body, serverDir(srv), "no server path in the body")
	assert.Contains(t, logs.String(), serverDir(srv)+"/pics-remark42/staging/dev_user/62/bad_picture: no such file or directory",
		"the store error, with the path, is still logged")
}

func TestRest_LoadMissingPicture(t *testing.T) {
	ts, srv := startupT(t)
	logs := captureLog(t)

	resp, err := http.Get(ts.URL + "/api/v1/picture/dev_user/missing_picture")
	require.NoError(t, err)
	body, _ := readErrorResponse(t, resp)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.Equal(t, `{"code":18,"details":"can't get image","error":"image not found"}`+"\n", body)
	assert.NotContains(t, body, serverDir(srv), "no server path in the body")
	assert.Contains(t, logs.String(), serverDir(srv)+"/pics-remark42/staging/dev_user/07/missing_picture: no such file or directory",
		"the store error, with the path, is logged")
}

func TestRest_PreviewWithMD(t *testing.T) {
	ts, _ := startupT(t)

	text := `
# h1

BKT
func TestRest_Preview(t *testing.T) {
srv, ts := prep(t)
  require.NotNil(t, srv)
}
BKT
`
	text = strings.ReplaceAll(text, "BKT", "```")
	j := fmt.Sprintf(`{"text": %q, "locator":{"url": "https://radio-t.com/blah1", "site": "radio-t"}}`, text)
	j = strings.ReplaceAll(j, "\n", "\\n")

	b, code := call(t, http.MethodPost, ts.URL+"/api/v1/preview", j, adminPasswd)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t,
		`<h1>h1</h1>
<pre class="chroma"><code><span class="line"><span class="cl"><span class="k">func</span> <span class="n">TestRest_Preview</span><span class="p">(</span><span class="n">t</span> <span class="o">*</span><span class="n">testing</span><span class="o">.</span><span class="n">T</span><span class="p">)</span> <span class="p">{</span>
</span></span><span class="line"><span class="cl"><span class="n">srv</span><span class="p">,</span> <span class="n">ts</span> <span class="p">:</span><span class="o">=</span> <span class="n">prep</span><span class="p">(</span><span class="n">t</span><span class="p">)</span>
</span></span><span class="line"><span class="cl">  <span class="n">require</span><span class="o">.</span><span class="n">NotNil</span><span class="p">(</span><span class="n">t</span><span class="p">,</span> <span class="n">srv</span><span class="p">)</span>
</span></span><span class="line"><span class="cl"><span class="p">}</span>
</span></span></code></pre>`,
		b)
}

func TestRest_PreviewCode(t *testing.T) {
	ts, _ := startupT(t)

	text := `BKTgo
func main(aa string) int {return 0}
BKT
`
	text = strings.ReplaceAll(text, "BKT", "```")
	j := fmt.Sprintf(`{"text": %q, "locator":{"url": "https://radio-t.com/blah1", "site": "radio-t"}}`, text)
	j = strings.ReplaceAll(j, "\n", "\\n")

	b, code := call(t, http.MethodPost, ts.URL+"/api/v1/preview", j, adminPasswd)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, `<pre class="chroma"><code><span class="line"><span class="cl"><span class="kd">func</span><span class="w"> </span><span class="nf">main</span><span class="p">(</span><span class="nx">aa</span><span class="w"> </span><span class="kt">string</span><span class="p">)</span><span class="w"> </span><span class="kt">int</span><span class="w"> </span><span class="p">{</span><span class="k">return</span><span class="w"> </span><span class="mi">0</span><span class="p">}</span><span class="w">
</span></span></span></code></pre>`, b)
}

func TestRest_Find(t *testing.T) {
	ts, _ := startupT(t)

	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1", "", "")
	assert.Equal(t, 0, len(comments.Comments), "should have 0 comments")

	c1 := store.Comment{Text: "test test #1", ParentID: "",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}}
	id1 := addComment(t, c1, ts)

	c2 := store.Comment{Text: "test test #2", ParentID: id1,
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}}
	id2 := addComment(t, c2, ts)

	assert.NotEqual(t, id1, id2)

	// get sorted by +time
	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1&sort=+time", "", "")
	require.Equal(t, 2, len(comments.Comments), "should have 2 comments")
	assert.Equal(t, id1, comments.Comments[0].ID)
	assert.Equal(t, id2, comments.Comments[1].ID)
	assert.Equal(t, "<p>test test #1</p>\n", comments.Comments[0].Text)
	assert.Equal(t, "<p>test test #2</p>\n", comments.Comments[1].Text)
	assert.Equal(t, "https://radio-t.com/blah1", comments.Info.URL)
	assert.Equal(t, 2, comments.Info.Count)
	assert.Equal(t, false, comments.Info.ReadOnly)
	assert.True(t, comments.Info.FirstTS.Before(comments.Info.LastTS))

	// get sorted by -time
	res, code := get(t, ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1&sort=-time")
	assert.Equal(t, http.StatusOK, code)
	err := json.Unmarshal([]byte(res), &comments)
	assert.NoError(t, err)
	require.Equal(t, 2, len(comments.Comments), "should have 2 comments")
	assert.Equal(t, id1, comments.Comments[1].ID)
	assert.Equal(t, id2, comments.Comments[0].ID)

	// get in tree mode
	tree := treeWithInfo{}
	res, code = get(t, ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1&format=tree")
	assert.Equal(t, http.StatusOK, code)
	err = json.Unmarshal([]byte(res), &tree)
	assert.NoError(t, err)
	require.Equal(t, 1, len(tree.Nodes))
	assert.Equal(t, 1, len(tree.Nodes[0].Replies))
	assert.Equal(t, 2, tree.Info.Count)
	assert.Equal(t, "https://radio-t.com/blah1", tree.Info.URL)
	assert.False(t, tree.Info.ReadOnly, "post is fresh")
}

func TestRest_FindFlushedForURLWithKeySeparator(t *testing.T) {
	lru, err := cache.NewLruCache[[]byte]()
	require.NoError(t, err)
	ts, _ := startupT(t, withCache(t, cache.NewScache(lru)))

	// "@@" separates the parts of a cache key, so the page URL has to be escaped inside the key
	// for a new comment to flush the cached /find response
	const post = "https://radio-t.com/blah@@1"
	findURL := ts.URL + "/api/v1/find?site=remark42&format=plain&url=" + post
	count := func() int {
		comments := callJSON[commentsWithInfo](t, http.MethodGet, findURL, "", "")
		return len(comments.Comments)
	}

	addComment(t, store.Comment{Text: "first", Locator: store.Locator{SiteID: "remark42", URL: post}}, ts)
	require.Equal(t, 1, count())
	addComment(t, store.Comment{Text: "second", Locator: store.Locator{SiteID: "remark42", URL: post}}, ts)
	assert.Equal(t, 2, count(), "the new comment shows up, the cached response is gone")
}

func TestRest_FindAge(t *testing.T) {
	ts, srv := startupT(t)

	c1 := store.Comment{Text: "test test #1", ParentID: "", Timestamp: time.Now().AddDate(0, 0, -5),
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}, User: store.User{ID: "u1"}}
	_, err := srv.DataService.Create(c1)
	require.NoError(t, err)

	c2 := store.Comment{Text: "test test #2", ParentID: "", Timestamp: time.Now().AddDate(0, 0, -15),
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah2"}, User: store.User{ID: "u1"}}
	_, err = srv.DataService.Create(c2)
	require.NoError(t, err)

	tree := treeWithInfo{}

	res, code := get(t, ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1&format=tree")
	assert.Equal(t, http.StatusOK, code)
	err = json.Unmarshal([]byte(res), &tree)
	assert.NoError(t, err)
	assert.Equal(t, "https://radio-t.com/blah1", tree.Info.URL)
	assert.False(t, tree.Info.ReadOnly, "post is fresh")

	res, code = get(t, ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah2&format=tree")
	assert.Equal(t, http.StatusOK, code)
	err = json.Unmarshal([]byte(res), &tree)
	assert.NoError(t, err)
	assert.Equal(t, "https://radio-t.com/blah2", tree.Info.URL)
	assert.True(t, tree.Info.ReadOnly, "post is old")
}

func TestRest_FindReadOnly(t *testing.T) {
	ts, srv := startupT(t)

	c1 := store.Comment{Text: "test test #1", ParentID: "", Timestamp: time.Now().AddDate(0, 0, -1),
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}, User: store.User{ID: "u1"}}
	_, err := srv.DataService.Create(c1)

	require.NoError(t, err)

	c2 := store.Comment{Text: "test test #2", ParentID: "", Timestamp: time.Now().AddDate(0, 0, -2),
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah2"}, User: store.User{ID: "u1"}}
	_, err = srv.DataService.Create(c2)
	require.NoError(t, err)

	// set post to read-only
	call(t, http.MethodPut,
		fmt.Sprintf("%s/api/v1/admin/readonly?site=remark42&url=https://radio-t.com/blah1&ro=1", ts.URL), "", adminPasswd)

	tree := treeWithInfo{}
	res, code := get(t, ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1&format=tree")
	assert.Equal(t, http.StatusOK, code)
	err = json.Unmarshal([]byte(res), &tree)
	require.NoError(t, err)
	assert.Equal(t, "https://radio-t.com/blah1", tree.Info.URL)
	assert.True(t, tree.Info.ReadOnly, "post is ro")

	tree = treeWithInfo{}
	res, code = get(t, ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah2&format=tree")
	assert.Equal(t, http.StatusOK, code)
	err = json.Unmarshal([]byte(res), &tree)
	require.NoError(t, err)
	assert.Equal(t, "https://radio-t.com/blah2", tree.Info.URL)
	assert.False(t, tree.Info.ReadOnly, "post is writable")
}

func TestRest_FindPagesOfImportedComments(t *testing.T) {
	ts, srv := startupT(t)

	// imported comments keep the IDs of the system they came from, which are not UUIDs
	locator := store.Locator{SiteID: "remark42", URL: "https://radio-t.com/imported"}
	start := time.Now().Add(-time.Hour)
	for i, id := range []string{"1001", "1002", "1003"} {
		_, err := srv.DataService.Create(store.Comment{ID: id, Text: "imported " + id, Locator: locator,
			Timestamp: start.Add(time.Duration(i) * time.Minute), User: store.User{ID: "u1"}, Imported: true})
		require.NoError(t, err)
	}

	find := func(params string) treeWithInfo {
		t.Helper()
		res, code := get(t, ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/imported&format=tree&sort=+time&"+params)
		require.Equal(t, http.StatusOK, code, res)
		tree := treeWithInfo{}
		require.NoError(t, json.Unmarshal([]byte(res), &tree))
		return tree
	}

	first := find("limit=1")
	require.Len(t, first.Nodes, 1)
	assert.Equal(t, "1001", first.Nodes[0].Comment.ID)
	assert.Equal(t, "1001", first.Info.LastComment)
	assert.Equal(t, 2, first.Info.CountLeft)

	second := find("limit=1&offset_id=" + first.Info.LastComment)
	require.Len(t, second.Nodes, 1)
	assert.Equal(t, "1002", second.Nodes[0].Comment.ID, "the page after the imported comment")
	assert.Equal(t, 1, second.Info.CountLeft)
}

func TestRest_FindListsPinnedCommentsOnFirstPage(t *testing.T) {
	ts, srv := startupT(t)

	locator := store.Locator{SiteID: "remark42", URL: "https://radio-t.com/pinned"}
	start := time.Now().Add(-time.Hour)
	ids := make([]string, 4)
	for i := range ids {
		id, err := srv.DataService.Create(store.Comment{Text: fmt.Sprintf("comment %d", i), Locator: locator,
			Timestamp: start.Add(time.Duration(i) * time.Minute), User: store.User{ID: "u1"}})
		require.NoError(t, err)
		ids[i] = id
	}
	// a reply pinned on the last page, a top-level comment pinned on the first one, and a pinned
	// comment deleted since, which no page shows
	reply, err := srv.DataService.Create(store.Comment{Text: "reply", ParentID: ids[3], Locator: locator,
		Timestamp: start.Add(10 * time.Minute), User: store.User{ID: "u1"}})
	require.NoError(t, err)
	require.NoError(t, srv.DataService.SetPin(locator, reply, true))
	require.NoError(t, srv.DataService.SetPin(locator, ids[0], true))
	require.NoError(t, srv.DataService.SetPin(locator, ids[1], true))
	require.NoError(t, srv.DataService.Delete(locator, ids[1], store.SoftDelete))

	find := func(params string) (treeWithInfo, string) {
		t.Helper()
		res, code := get(t, ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/pinned&format=tree&sort=+time&"+params)
		require.Equal(t, http.StatusOK, code, res)
		tree := treeWithInfo{}
		require.NoError(t, json.Unmarshal([]byte(res), &tree))
		return tree, res
	}

	first, _ := find("limit=1")
	require.Len(t, first.Nodes, 1)
	assert.Equal(t, ids[0], first.Nodes[0].Comment.ID)
	require.Len(t, first.Pinned, 2, "the pins of the whole post, without the deleted one")
	assert.Equal(t, ids[0], first.Pinned[0].ID)
	assert.Equal(t, reply, first.Pinned[1].ID)

	_, body := find("limit=1&offset_id=" + first.Info.LastComment)
	assert.NotContains(t, body, `"pinned"`, "later pages leave the list out")
	_, body = find("")
	assert.NotContains(t, body, `"pinned"`, "an unlimited tree is unchanged")
	whole, body := find("limit=10")
	assert.Zero(t, whole.Info.CountLeft)
	assert.NotContains(t, body, `"pinned"`, "a first page holding the whole thread has its pins in the tree")
}

func TestRest_FindUserView(t *testing.T) {
	ts, srv := startupT(t)

	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1&view=user", "", "")
	assert.Equal(t, 0, len(comments.Comments), "should have 0 comments")

	c1 := store.Comment{Text: "test test #1", ParentID: "",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}}
	id1 := addComment(t, c1, ts)

	c2 := store.Comment{Text: "test test #2", ParentID: id1,
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}}
	id2 := addComment(t, c2, ts)

	assert.NotEqual(t, id1, id2)

	// get sorted by +time with view=user
	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1&sort=+time&view=user", "", "")
	require.Equal(t, 2, len(comments.Comments), "should have 2 comments")
	assert.Equal(t, id1, comments.Comments[0].ID)
	assert.Equal(t, id2, comments.Comments[1].ID)
	assert.Equal(t, "provider1_dev", comments.Comments[0].User.ID)
	assert.Equal(t, "provider1_dev", comments.Comments[1].User.ID)
	assert.Equal(t, "", comments.Comments[0].Text)
	assert.Equal(t, "", comments.Comments[1].Text)

	err := srv.DataService.Delete(store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}, id1, store.SoftDelete)
	assert.NoError(t, err)
	srv.Cache.Flush(cache.FlusherRequest{})

	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1&sort=+time&view=user", "", "")
	require.Equal(t, 1, len(comments.Comments), "1 comment left")
	assert.Equal(t, id2, comments.Comments[0].ID)
}

// TestRest_LastVoteIsPerUser covers the per-user vote field in the last comments response, which
// is cached, so a response built for one user must not be served to another, and a vote has to
// replace what the voter already has cached
func TestRest_LastVoteIsPerUser(t *testing.T) {
	// startupT's cache stores nothing, which would hide the defect this covers
	lru, err := cache.NewLruCache(cache.NewOpts[[]byte]().MaxKeys(100))
	require.NoError(t, err)
	ts, _ := startupT(t, withCache(t, cache.NewScache(lru)))

	const postURL = "https://radio-t.com/blah-last-vote"
	id := addComment(t, store.Comment{Text: "vote target", Locator: store.Locator{SiteID: "remark42", URL: postURL}}, ts)

	voteSeenBy := func(tkn string) (vote, score int) {
		comments := callJSON[[]store.Comment](t, http.MethodGet, ts.URL+"/api/v1/last/5?site=remark42", "", tkn)
		require.Len(t, comments, 1)
		require.Equal(t, id, comments[0].ID)
		return comments[0].Vote, comments[0].Score
	}

	// the voter has a cached response from before the vote, which the vote has to invalidate
	vote, score := voteSeenBy(dev2Token)
	require.Equal(t, 0, vote)
	require.Equal(t, 0, score)

	// the site feed shows no votes, so a vote must leave it cached
	feed := func() {
		body, code := get(t, ts.URL+"/api/v1/rss/site?site=remark42")
		require.Equal(t, http.StatusOK, code, body)
	}
	feed()
	feedMisses := lru.Stat().Misses

	_, code := call(t, http.MethodPut,
		fmt.Sprintf("%s/api/v1/vote/%s?site=remark42&url=%s&vote=1", ts.URL, id, postURL), "", dev2Token)
	require.Equal(t, http.StatusOK, code)

	vote, score = voteSeenBy(dev2Token)
	assert.Equal(t, 1, vote, "the voter sees their vote right after casting it")
	assert.Equal(t, 1, score, "the score includes the vote right after it is cast")
	vote, score = voteSeenBy("")
	assert.Equal(t, 0, vote, "an anonymous reader sees no vote")
	assert.Equal(t, 1, score)
	vote, _ = voteSeenBy(devToken)
	assert.Equal(t, 0, vote, "another user sees no vote")
	vote, _ = voteSeenBy(dev2Token)
	assert.Equal(t, 1, vote, "the voter still sees their vote")

	misses := lru.Stat().Misses
	feed()
	assert.Equal(t, misses, lru.Stat().Misses, "the site feed is served from the cache after a vote")
	assert.Greater(t, misses, feedMisses, "misses are counted, so the check above is not vacuous")

	// a new comment still refreshes the cached last comments of every user
	addComment(t, store.Comment{Text: "another one", Locator: store.Locator{SiteID: "remark42", URL: postURL + "-2"}}, ts)
	comments := callJSON[[]store.Comment](t, http.MethodGet, ts.URL+"/api/v1/last/5?site=remark42", "", dev2Token)
	assert.Len(t, comments, 2, "a new comment reaches the voter's cached last comments")
}

func TestRest_Last(t *testing.T) {
	ts, srv := startupT(t)

	res, code := get(t, ts.URL+"/api/v1/last/2?site=remark42")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "[]\n", res, "empty last should return empty list")

	c1 := store.Comment{Text: "test test #1",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}}
	c2 := store.Comment{Text: "test test #2",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah2"}}

	// add 3 comments, with the clock pushed past a millisecond boundary in between so the two
	// "since" values below are distinct
	ts1 := time.Now().UnixNano() / 1000000
	addComment(t, c1, ts)
	id1 := addComment(t, c1, ts)
	waitPastMillisecond(time.Now())
	ts2 := time.Now().UnixNano() / 1000000
	id2 := addComment(t, c2, ts)

	comments := callJSON[[]store.Comment](t, http.MethodGet, ts.URL+"/api/v1/last/2?site=remark42", "", "")
	require.Equal(t, 2, len(comments), "should have 2 comments")
	assert.Equal(t, id1, comments[1].ID)
	assert.Equal(t, id2, comments[0].ID)

	comments = callJSON[[]store.Comment](t, http.MethodGet, fmt.Sprintf("%s/api/v1/last/2?site=remark42&since=%d", ts.URL, ts1), "", "")
	require.Equal(t, 2, len(comments), "should have 2 comments")
	assert.Equal(t, id1, comments[1].ID)
	assert.Equal(t, id2, comments[0].ID)

	comments = callJSON[[]store.Comment](t, http.MethodGet, fmt.Sprintf("%s/api/v1/last/2?site=remark42&since=%d", ts.URL, ts2), "", "")
	require.Equal(t, 1, len(comments), "should have 1 comments")
	assert.Equal(t, id2, comments[0].ID)

	res, code = get(t, ts.URL+"/api/v1/last/5?site=remark42")
	assert.Equal(t, http.StatusOK, code)
	err := json.Unmarshal([]byte(res), &comments)
	assert.NoError(t, err)
	assert.Equal(t, 3, len(comments), "should have 3 comments")

	res, code = get(t, ts.URL+"/api/v1/last/X?site=remark42")
	assert.Equal(t, http.StatusOK, code)
	err = json.Unmarshal([]byte(res), &comments)
	assert.NoError(t, err)
	assert.Equal(t, 3, len(comments), "should have 3 comments")

	err = srv.DataService.Delete(store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}, id1, store.SoftDelete)
	assert.NoError(t, err)
	srv.Cache.Flush(cache.FlusherRequest{})
	res, code = get(t, ts.URL+"/api/v1/last/5?site=remark42")
	assert.Equal(t, http.StatusOK, code)
	err = json.Unmarshal([]byte(res), &comments)
	assert.NoError(t, err)
	assert.Equal(t, 2, len(comments), "should have 2 comments")

	_, code = get(t, ts.URL+"/api/v1/last/2?site=remark42-BLAH")
	assert.Equal(t, http.StatusInternalServerError, code)
}

func TestRest_FindUserComments(t *testing.T) {
	ts, srv := startupT(t)

	c1 := store.Comment{Text: "test test #1",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}}
	c2 := store.Comment{Text: "test test #2",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah2"}}
	c3 := store.Comment{Text: "test test #3",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah3"}}

	// add 3 comments
	addComment(t, c1, ts)
	addComment(t, c2, ts)
	addComment(t, c3, ts)

	// add one deleted
	id := addComment(t, c2, ts)
	err := srv.DataService.Delete(c2.Locator, id, store.SoftDelete)
	assert.NoError(t, err)

	comments, code := get(t, ts.URL+"/api/v1/comments?site=remark42&user=blah")
	assert.Equal(t, http.StatusOK, code, "noting for user blah")
	assert.Equal(t, `{"comments":[],"count":0}`+"\n", comments)
	{
		res, code := get(t, ts.URL+"/api/v1/comments?site=remark42&user=provider1_dev")
		assert.Equal(t, http.StatusOK, code)

		resp := struct {
			Comments []store.Comment
			Count    int
		}{}

		err = json.Unmarshal([]byte(res), &resp)
		assert.NoError(t, err)
		require.Equal(t, 3, len(resp.Comments), "should have 3 comments")
		assert.Equal(t, 3, resp.Count, "deleted comment is not counted")

		// user comment sorted with -time
		assert.True(t, resp.Comments[0].Timestamp.After(resp.Comments[1].Timestamp))
		assert.True(t, resp.Comments[1].Timestamp.After(resp.Comments[2].Timestamp))
	}

	{
		res, code := get(t, ts.URL+"/api/v1/comments?site=remark42&user=provider1_dev&skip=1&limit=2")
		assert.Equal(t, http.StatusOK, code)

		resp := struct {
			Comments []store.Comment
			Count    int
		}{}

		err = json.Unmarshal([]byte(res), &resp)
		assert.NoError(t, err)
		require.Equal(t, 2, len(resp.Comments), "should have 2 comments due to the limit")
		assert.Equal(t, 3, resp.Count, "deleted comment is not counted")

		// the deleted comment is the newest and takes no place in the page
		assert.Equal(t, "https://radio-t.com/blah2", resp.Comments[0].Locator.URL)
		assert.Equal(t, "https://radio-t.com/blah1", resp.Comments[1].Locator.URL)
	}
}

func TestRest_FindUserComments_CWE_918(t *testing.T) {
	ts, srv := startupT(t)
	srv.DataService.TitleExtractor = service.NewTitleExtractor(http.Client{Timeout: time.Second}, []string{"radio-t.com"}) // required for extracting the title, bad URL test
	defer srv.DataService.TitleExtractor.Close()

	backendRequestedArbitraryServer := false
	arbitraryServer := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Logf("request received: %+v", r)
		backendRequestedArbitraryServer = true
	}))
	defer arbitraryServer.Close()

	arbitraryURLComment := store.Comment{Text: "arbitrary URL request test",
		Locator: store.Locator{SiteID: "remark42", URL: arbitraryServer.URL}}

	assert.False(t, backendRequestedArbitraryServer)
	addComment(t, arbitraryURLComment, ts)
	assert.False(t, backendRequestedArbitraryServer,
		"no request is expected to the test server as it's not in the list of the allowed domains for the title extractor")

	res, code := get(t, ts.URL+"/api/v1/comments?site=remark42&user=provider1_dev")
	assert.Equal(t, http.StatusOK, code)

	resp := struct {
		Comments []store.Comment
		Count    int
	}{}

	err := json.Unmarshal([]byte(res), &resp)
	assert.NoError(t, err)
	require.Equal(t, 1, len(resp.Comments), "should have 2 comments")

	assert.Equal(t, "", resp.Comments[0].PostTitle, "empty from the first post")
	assert.Equal(t, arbitraryServer.URL, resp.Comments[0].Locator.URL, "arbitrary URL provided by the request")
}

// waitPastMillisecond blocks until the wall clock moves past ts's millisecond, so whatever is
// created next gets a distinct value for the millisecond-precision "since" filter
func waitPastMillisecond(ts time.Time) {
	next := ts.Truncate(time.Millisecond).Add(time.Millisecond)
	time.Sleep(time.Until(next) + time.Microsecond) // a non-positive duration returns at once
}

// sinceAfter returns a value for the millisecond-precision "since" filter that falls between
// something created at ts and whatever is created after the call: the millisecond following
// ts's, which it waits out, so nothing is created in it. "since" keeps only what is strictly
// after it, so the value separates the two even when a stored time sits exactly on a millisecond
func sinceAfter(ts time.Time) string {
	empty := ts.Truncate(time.Millisecond).Add(time.Millisecond)
	waitPastMillisecond(empty)
	return strconv.FormatInt(empty.UnixMilli(), 10)
}

func TestPublic_FindCommentsCtrl_ConsistentCount(t *testing.T) {
	// test that comment counting is consistent between tree and plain formats
	// the open-route limit is lifted so the subtests below can run back to back
	ts, srv := startupT(t, func(srv *Rest) { srv.openRouteLimiter = 100000 })

	commentLocator := store.Locator{URL: "test-url", SiteID: "remark42"}

	// vote for comment multiple times
	setScore := func(locator store.Locator, id string, val int) {
		abs := func(x int) int {
			if x < 0 {
				return -x
			}
			return x
		}
		for i := 0; i < abs(val); i++ {
			_, err := srv.DataService.Vote(service.VoteReq{
				Locator:   locator,
				CommentID: id,
				// unique user ID is needed for correct counting of controversial votes
				UserID: "user" + strconv.Itoa(val) + strconv.Itoa(i),
				Val:    val > 0,
			})
			require.NoError(t, err)
		}
	}

	// adding initial comments (8 to test-url and 1 to another-url) and voting, and delete two of comments to the first post.
	// sinceTS[i] is the "since" value that keeps comment i and drops every comment before it:
	// the empty millisecond sinceAfter leaves between two comments. comment i's own millisecond
	// would not do, since "since" is exclusive and drops comment i whenever its time sits exactly
	// on that millisecond
	ids := make([]string, 9)
	timestamps := make([]time.Time, 9)
	sinceTS := make([]string, 8)
	c1 := store.Comment{Text: "top-level comment 1", Locator: commentLocator}
	ids[0], timestamps[0] = addCommentGetCreatedTime(t, c1, ts)
	sinceTS[0] = strconv.FormatInt(timestamps[0].Truncate(time.Millisecond).Add(-time.Millisecond).UnixMilli(), 10)
	// #3 by score
	setScore(commentLocator, ids[0], 1)
	sinceTS[1] = sinceAfter(timestamps[0])

	c2 := store.Comment{Text: "top-level comment 2", Locator: commentLocator}
	ids[1], timestamps[1] = addCommentGetCreatedTime(t, c2, ts)
	// #2 by score
	setScore(commentLocator, ids[1], 2)
	sinceTS[2] = sinceAfter(timestamps[1])

	c3 := store.Comment{Text: "second-level comment 1", ParentID: ids[0], Locator: commentLocator}
	ids[2], timestamps[2] = addCommentGetCreatedTime(t, c3, ts)
	// #1 by score
	setScore(commentLocator, ids[2], 10)
	sinceTS[3] = sinceAfter(timestamps[2])

	c4 := store.Comment{Text: "third-level comment 1", ParentID: ids[2], Locator: commentLocator}
	ids[3], timestamps[3] = addCommentGetCreatedTime(t, c4, ts)
	// #5 by score, #1 by controversy
	setScore(commentLocator, ids[3], 4)
	setScore(commentLocator, ids[3], -4)
	sinceTS[4] = sinceAfter(timestamps[3])

	c5 := store.Comment{Text: "second-level comment 2", ParentID: ids[1], Locator: commentLocator}
	ids[4], timestamps[4] = addCommentGetCreatedTime(t, c5, ts)
	// #5 by score, #2 by controversy
	setScore(commentLocator, ids[4], 2)
	setScore(commentLocator, ids[4], -3)
	sinceTS[5] = sinceAfter(timestamps[4])

	c6 := store.Comment{Text: "deleted third-level comment 2", ParentID: ids[4], Locator: commentLocator}
	ids[5], timestamps[5] = addCommentGetCreatedTime(t, c6, ts)
	// deleted later so not visible in site-wide requests
	setScore(commentLocator, ids[5], 10)
	setScore(commentLocator, ids[5], -10)
	sinceTS[6] = sinceAfter(timestamps[5])

	c7 := store.Comment{Text: "top-level comment 3", Locator: commentLocator}
	ids[6], timestamps[6] = addCommentGetCreatedTime(t, c7, ts)
	// #6 by score, #4 by controversy
	setScore(commentLocator, ids[6], -3)
	setScore(commentLocator, ids[6], 1)
	sinceTS[7] = sinceAfter(timestamps[6])

	c8 := store.Comment{Text: "deleted second-level comment 3", ParentID: ids[6], Locator: commentLocator}
	ids[7], timestamps[7] = addCommentGetCreatedTime(t, c8, ts)
	// deleted later so not visible in site-wide requests
	setScore(commentLocator, ids[7], -20)

	c9 := store.Comment{Text: "comment to post 2", Locator: store.Locator{URL: "another-url", SiteID: "remark42"}}
	ids[8], timestamps[8] = addCommentGetCreatedTime(t, c9, ts)
	// #7 by score
	setScore(store.Locator{URL: "another-url", SiteID: "remark42"}, ids[8], -25)

	// delete two comments bringing the total from 9 to 6
	err := srv.DataService.Delete(commentLocator, ids[7], store.SoftDelete)
	assert.NoError(t, err)
	err = srv.DataService.Delete(commentLocator, ids[5], store.HardDelete)
	assert.NoError(t, err)
	srv.Cache.Flush(cache.FlusherRequest{})

	commentLocator.URL = "readonly-test"
	// set post without comments to read-only
	assert.NoError(t, srv.DataService.SetReadOnly(commentLocator, true))

	sinceBeforeAll := strconv.FormatInt(timestamps[0].Add(-time.Second*10).UnixMilli(), 10)
	formattedTS := make([]string, 9)
	for i, created := range timestamps {
		formattedTS[i] = created.Format(time.RFC3339Nano)
	}
	t.Logf("last timestamp: %v", timestamps[7])

	testCases := []struct {
		params       string
		expectedBody string
	}{
		// test parameters url, format, since, sort
		{"", fmt.Sprintf(`"info":{"count":7,"count_left":0,"first_time":%q,"last_time":%q}`, formattedTS[0], formattedTS[8])},
		{"url=test-url", fmt.Sprintf(`"info":{"url":"test-url","count":6,"count_left":0,"first_time":%q,"last_time":%q}`, formattedTS[0], formattedTS[7])},
		{"format=plain", fmt.Sprintf(`"info":{"count":7,"count_left":0,"first_time":%q,"last_time":%q}`, formattedTS[0], formattedTS[8])},
		{"format=plain&url=test-url", fmt.Sprintf(`"info":{"url":"test-url","count":6,"count_left":0,"first_time":%q,"last_time":%q}`, formattedTS[0], formattedTS[7])},
		{"since=" + sinceBeforeAll, fmt.Sprintf(`"info":{"count":7,"count_left":0,"first_time":%q,"last_time":%q}`, formattedTS[0], formattedTS[8])},
		{"url=test-url&since=" + sinceBeforeAll, fmt.Sprintf(`"info":{"url":"test-url","count":6,"count_left":0,"first_time":%q,"last_time":%q}`, formattedTS[0], formattedTS[7])},
		{"since=" + sinceTS[0], fmt.Sprintf(`"info":{"count":7,"count_left":0,"first_time":%q,"last_time":%q}`, formattedTS[0], formattedTS[8])},
		{"url=test-url&since=" + sinceTS[0], fmt.Sprintf(`"info":{"url":"test-url","count":6,"count_left":0,"first_time":%q,"last_time":%q}`, formattedTS[0], formattedTS[7])},
		{"since=" + sinceTS[1], fmt.Sprintf(`"info":{"count":6,"count_left":0,"first_time":%q,"last_time":%q}`, formattedTS[0], formattedTS[8])},
		{"url=test-url&since=" + sinceTS[1], fmt.Sprintf(`"info":{"url":"test-url","count":5,"count_left":0,"first_time":%q,"last_time":%q}`, formattedTS[0], formattedTS[7])},
		{"since=" + sinceTS[4], fmt.Sprintf(`"info":{"count":3,"count_left":0,"first_time":%q,"last_time":%q}`, formattedTS[0], formattedTS[8])},
		{"url=test-url&since=" + sinceTS[4], fmt.Sprintf(`"info":{"url":"test-url","count":2,"count_left":0,"first_time":%q,"last_time":%q}`, formattedTS[0], formattedTS[7])},
		{"format=tree", `"info":{"count":7`},
		{"format=tree&url=test-url", `"info":{"url":"test-url","count":6`},
		{"format=tree&sort=+time", `"info":{"count":7`},
		{"format=tree&url=test-url&sort=+time", `"info":{"url":"test-url","count":6`},
		{"format=tree&sort=-score", `"info":{"count":7`},
		{"format=tree&url=test-url&sort=-score", `"info":{"url":"test-url","count":6`},
		{"sort=+time", fmt.Sprintf(`"score":-25,"vote":0,"time":%q,"pendingApproval":false}],"info":{"count":7`, formattedTS[8])},
		{"sort=-time", fmt.Sprintf(`"score":1,"vote":0,"time":%q,"pendingApproval":false}],"info":{"count":7`, formattedTS[0])},
		{"sort=+score", fmt.Sprintf(`"score":10,"vote":0,"time":%q,"pendingApproval":false}],"info":{"count":7`, formattedTS[2])},
		{"sort=+score&url=test-url", fmt.Sprintf(`"score":10,"vote":0,"time":%q,"pendingApproval":false}],"info":{"url":"test-url","count":6`, formattedTS[2])},
		{"sort=-score", fmt.Sprintf(`"score":-25,"vote":0,"time":%q,"pendingApproval":false}],"info":{"count":7`, formattedTS[8])},
		{"sort=-score&url=test-url", fmt.Sprintf(`"score":-2,"vote":0,"controversy":1.5874010519681994,"time":%q,"pendingApproval":false}],"info":{"url":"test-url","count":6`, formattedTS[6])},
		{"sort=-time&since=" + sinceTS[4], fmt.Sprintf(`"score":-1,"vote":0,"controversy":2.924017738212866,"time":%q,"pendingApproval":false}],"info":{"count":3`, formattedTS[4])},
		{"sort=-score&since=" + sinceTS[3], fmt.Sprintf(`"score":-25,"vote":0,"time":%q,"pendingApproval":false}],"info":{"count":4`, formattedTS[8])},
		{"sort=-score&url=test-url&since=" + sinceTS[3], fmt.Sprintf(`"score":-2,"vote":0,"controversy":1.5874010519681994,"time":%q,"pendingApproval":false}],"info":{"url":"test-url","count":3`, formattedTS[6])},
		{"sort=+controversy&url=test-url&since=" + sinceTS[5], fmt.Sprintf(`"score":-2,"vote":0,"controversy":1.5874010519681994,"time":%q,"pendingApproval":false}],"info":{"url":"test-url","count":1`, formattedTS[6])},
		// three comments of which last one deleted and doesn't have controversy so returned last
		{"sort=-controversy&url=test-url&since=" + sinceTS[5], fmt.Sprintf(`"score":0,"vote":0,"time":%q,"delete":true,"pendingApproval":false}],"info":{"url":"test-url","count":1`, formattedTS[7])},
		// test readonly status for the post without comments
		{"url=readonly-test", `"info":{"count":0,"count_left":0,"read_only":true`},
		{"format=tree&url=readonly-test", `"info":{"count":0,"count_left":0,"read_only":true`},

		// test parameters limit, offset_id for format=plain
		{"limit=bad", `{"code":1,"details":"bad limit value","error":"strconv.Atoi: parsing \"bad\": invalid syntax"}`},
		// an ID that names no comment starts from the beginning, whatever its form
		{"offset_id=bad", `"info":{"count":7,"count_left":0,`},
		{"limit=2", `"info":{"count":7,"count_left":5,"last_comment":"` + ids[1]},
		{"limit=6", `"info":{"count":7,"count_left":1,"last_comment":"` + ids[6]},
		{"limit=7", `"info":{"count":7,"count_left":0,"last_comment":"` + ids[8]},
		{"limit=2&url=test-url", `"info":{"url":"test-url","count":6,"count_left":6,"last_comment":"` + ids[1]},
		{"limit=6&url=test-url", `"info":{"url":"test-url","count":6,"count_left":2,"last_comment":"` + ids[5]},
		{"limit=7&url=test-url", `"info":{"url":"test-url","count":6,"count_left":1,"last_comment":"` + ids[6]},
		{fmt.Sprintf("limit=2&offset_id=%s", ids[2]), `"info":{"count":7,"count_left":2,"last_comment":"` + ids[4]},
		{fmt.Sprintf("limit=2&offset_id=%s", ids[3]), `"info":{"count":7,"count_left":1,"last_comment":"` + ids[6]},
		{fmt.Sprintf("limit=2&offset_id=%s", ids[4]), `"info":{"count":7,"count_left":0`},
		{fmt.Sprintf("limit=1&offset_id=%s", ids[6]), `"info":{"count":7,"count_left":0`},
		{fmt.Sprintf("limit=2&offset_id=%s", ids[8]), `"info":{"count":7,"count_left":0`},
		{fmt.Sprintf("limit=2&url=test-url&offset_id=%s", ids[2]), `"info":{"url":"test-url","count":6,"count_left":3,"last_comment":"` + ids[4]},
		{fmt.Sprintf("limit=2&url=test-url&offset_id=%s", ids[3]), `"info":{"url":"test-url","count":6,"count_left":2,"last_comment":"` + ids[5]},
		{fmt.Sprintf("limit=2&url=test-url&offset_id=%s", ids[4]), `"info":{"url":"test-url","count":6,"count_left":1,"last_comment":"` + ids[6]},
		{fmt.Sprintf("limit=1&url=test-url&offset_id=%s", ids[6]), `"info":{"url":"test-url","count":6,"count_left":0,"last_comment":"` + ids[7]},
		{fmt.Sprintf("limit=2&url=test-url&offset_id=%s", ids[8]), `"info":{"url":"test-url","count":6,"count_left":6,`},
		// deleted comment, offset is ignored in site-wide request but not for particular URL
		{fmt.Sprintf("limit=2&offset_id=%s", ids[5]), `"info":{"count":7,"count_left":5,"last_comment":"` + ids[1]},
		{fmt.Sprintf("limit=2&url=test-url&offset_id=%s", ids[5]), `"info":{"url":"test-url","count":6,"count_left":0,"last_comment":"` + ids[7]},
		// non-existing comment, offset is ignored, deleted comments included into request with "url"
		{fmt.Sprintf("limit=1&offset_id=%s", uuid.New().String()), `"info":{"count":7,"count_left":6,"last_comment":"` + ids[0]},
		{fmt.Sprintf("limit=1&url=test-url&offset_id=%s", uuid.New().String()), `"info":{"url":"test-url","count":6,"count_left":7,"last_comment":"` + ids[0]},
		// since is ignored for tree format, so we test it only for plain
		{"limit=6&since=" + sinceBeforeAll, `"info":{"count":7,"count_left":1,"last_comment":"` + ids[6]},
		{"limit=1&since=" + sinceTS[4], `"info":{"count":3,"count_left":2,"last_comment":"` + ids[4]},
		{"limit=6&url=test-url&since=" + sinceBeforeAll, `"info":{"url":"test-url","count":6,"count_left":2,"last_comment":"` + ids[5]},
		{"limit=1&url=test-url&since=" + sinceTS[4], `"info":{"url":"test-url","count":2,"count_left":3,"last_comment":"` + ids[4]},
		// start with deleted comment timestamp
		{"limit=1&since=" + sinceTS[5], `"info":{"count":2,"count_left":1,"last_comment":"` + ids[6]},
		{"limit=1&since=" + sinceTS[6], `"info":{"count":2,"count_left":1,"last_comment":"` + ids[6]},
		{"limit=1&url=test-url&since=" + sinceTS[5], `"info":{"url":"test-url","count":1,"count_left":2,"last_comment":"` + ids[5]},
		{"limit=1&url=test-url&since=" + sinceTS[6], `"info":{"url":"test-url","count":1,"count_left":1,"last_comment":"` + ids[6]},
		// test sort
		{"limit=1&sort=+time&url=test-url", `"info":{"url":"test-url","count":6,"count_left":7,"last_comment":"` + ids[0]},
		{"limit=1&sort=-time&url=test-url", `"info":{"url":"test-url","count":6,"count_left":7,"last_comment":"` + ids[7]},
		{"limit=1&sort=+score&url=test-url", `"info":{"url":"test-url","count":6,"count_left":7,"last_comment":"` + ids[6]},
		{"limit=1&sort=-score&url=test-url", `"info":{"url":"test-url","count":6,"count_left":7,"last_comment":"` + ids[2]},
		{"limit=1&sort=+controversy&url=test-url", `"info":{"url":"test-url","count":6,"count_left":7,"last_comment":"` + ids[0]},
		{"limit=1&sort=-controversy&url=test-url", `"info":{"url":"test-url","count":6,"count_left":7,"last_comment":"` + ids[3]},

		// test parameters limit, offset_id for format=tree
		{"format=tree&limit=bad", `{"code":1,"details":"bad limit value","error":"strconv.Atoi: parsing \"bad\": invalid syntax"}`},
		{"format=tree&offset_id=bad", `"info":{"count":7,"count_left":0,`},
		{"format=tree&limit=2", `"info":{"count":7,"count_left":4,"last_comment":"` + ids[0]},
		{"format=tree&limit=6", `"info":{"count":7,"count_left":1,"last_comment":"` + ids[6]},
		{"format=tree&limit=7", `"info":{"count":7,"count_left":0,"last_comment":"` + ids[8]},
		{"format=tree&url=test-url&limit=2", `"info":{"url":"test-url","count":6,"count_left":3,"last_comment":"` + ids[0]},
		{"format=tree&url=test-url&limit=6", `"info":{"url":"test-url","count":6,"count_left":0,"last_comment":"` + ids[6]},
		{"format=tree&url=test-url&limit=7", `"info":{"url":"test-url","count":6,"count_left":0,"last_comment":"` + ids[6]},
		// start after first top-level comment
		{fmt.Sprintf("format=tree&limit=2&offset_id=%s", ids[0]), `"info":{"count":7,"count_left":2,"last_comment":"` + ids[1]},
		{fmt.Sprintf("format=tree&url=test-url&limit=2&offset_id=%s", ids[0]), `"info":{"url":"test-url","count":6,"count_left":1,"last_comment":"` + ids[1]},
		// start after second top-level comment
		{fmt.Sprintf("format=tree&limit=2&offset_id=%s", ids[1]), `"info":{"count":7,"count_left":0,"last_comment":"` + ids[8]},
		{fmt.Sprintf("format=tree&url=test-url&limit=2&offset_id=%s", ids[1]), `"info":{"url":"test-url","count":6,"count_left":0,"last_comment":"` + ids[6]},
		// start after third top-level comment, so expect comment to post 2, or no comments on post 1 if "url" is set
		{fmt.Sprintf("format=tree&limit=1&offset_id=%s", ids[6]), `"info":{"count":7,"count_left":0,"last_comment":"` + ids[8]},
		{fmt.Sprintf("format=tree&url=test-url&limit=1&offset_id=%s", ids[6]), `"info":{"url":"test-url","count":6,"count_left":0`},
		// non-root comment IDs or non-existing IDs are ignored
		{fmt.Sprintf("format=tree&limit=2&offset_id=%s", ids[2]), `"info":{"count":7,"count_left":4,"last_comment":"` + ids[0]},
		{fmt.Sprintf("format=tree&limit=2&offset_id=%s", ids[3]), `"info":{"count":7,"count_left":4,"last_comment":"` + ids[0]},
		{fmt.Sprintf("format=tree&limit=2&offset_id=%s", ids[4]), `"info":{"count":7,"count_left":4,"last_comment":"` + ids[0]},
		{fmt.Sprintf("format=tree&limit=2&offset_id=%s", ids[7]), `"info":{"count":7,"count_left":4,"last_comment":"` + ids[0]},
		{fmt.Sprintf("format=tree&limit=1&offset_id=%s", uuid.New().String()), `"info":{"count":7,"count_left":4,"last_comment":"` + ids[0]},
		{fmt.Sprintf("format=tree&url=test-url&limit=2&offset_id=%s", ids[2]), `"info":{"url":"test-url","count":6,"count_left":3,"last_comment":"` + ids[0]},
		{fmt.Sprintf("format=tree&url=test-url&limit=2&offset_id=%s", ids[3]), `"info":{"url":"test-url","count":6,"count_left":3,"last_comment":"` + ids[0]},
		{fmt.Sprintf("format=tree&url=test-url&limit=2&offset_id=%s", ids[4]), `"info":{"url":"test-url","count":6,"count_left":3,"last_comment":"` + ids[0]},
		{fmt.Sprintf("format=tree&url=test-url&limit=2&offset_id=%s", ids[7]), `"info":{"url":"test-url","count":6,"count_left":3,"last_comment":"` + ids[0]},
		{fmt.Sprintf("format=tree&url=test-url&limit=1&offset_id=%s", uuid.New().String()), `"info":{"url":"test-url","count":6,"count_left":3,"last_comment":"` + ids[0]},
		// test sort
		{"format=tree&limit=1&sort=+time&url=test-url", `"info":{"url":"test-url","count":6,"count_left":3,"last_comment":"` + ids[0]},
		{"format=tree&limit=1&sort=-time&url=test-url", `"info":{"url":"test-url","count":6,"count_left":5,"last_comment":"` + ids[6]},
		{"format=tree&limit=1&sort=+score&url=test-url", `"info":{"url":"test-url","count":6,"count_left":5,"last_comment":"` + ids[6]},
		{"format=tree&limit=1&sort=-score&url=test-url", `"info":{"url":"test-url","count":6,"count_left":4,"last_comment":"` + ids[1]},
		{"format=tree&limit=1&sort=+controversy&url=test-url", `"info":{"url":"test-url","count":6,"count_left":3,"last_comment":"` + ids[0]},
		{"format=tree&limit=1&sort=-controversy&url=test-url", `"info":{"url":"test-url","count":6,"count_left":5,"last_comment":"` + ids[6]},
	}

	for _, tc := range testCases {
		t.Run(tc.params, func(t *testing.T) {
			url := fmt.Sprintf(ts.URL+"/api/v1/find?site=remark42&%s", tc.params)
			body, code := get(t, url)
			// bad-request cases are identified by their error response body rather than
			// a "=bad" substring of the params: comment IDs are random UUIDs and one
			// starting with "bad" (e.g. offset_id=bad49e60-...) would otherwise be
			// misread as a bad request, making this test flaky.
			expectedStatus := http.StatusOK
			if strings.Contains(tc.expectedBody, `"error":`) {
				expectedStatus = http.StatusBadRequest
			}
			assert.Equal(t, expectedStatus, code)
			assert.Contains(t, body, tc.expectedBody)
			t.Log(body)
		})
	}
}

func TestRest_UserInfo(t *testing.T) {
	ts, _ := startupT(t)

	user := callJSON[store.User](t, http.MethodGet, ts.URL+"/api/v1/user?site=remark42", "", devToken)
	assert.Equal(t, store.User{Name: "developer one", ID: "provider1_dev", Picture: "http://example.com/pic.png",
		IP: "127.0.0.1", SiteID: "remark42"}, user)
}

func TestRest_Count(t *testing.T) {
	ts, _ := startupT(t)

	c1 := store.Comment{Text: "test test #1",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}}
	c2 := store.Comment{Text: "test test #2",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah2"}}

	addComment(t, c1, ts)
	addComment(t, c1, ts)
	addComment(t, c1, ts)
	addComment(t, c2, ts)
	addComment(t, c2, ts)

	j := callJSON[R.JSON](t, http.MethodGet, ts.URL+"/api/v1/count?site=remark42&url=https://radio-t.com/blah1", "", "")
	assert.Equal(t, 3.0, j["count"])

	body, code := get(t, ts.URL+"/api/v1/count?site=remark42&url=https://radio-t.com/blah2")
	assert.Equal(t, http.StatusOK, code)
	err := json.Unmarshal([]byte(body), &j)
	assert.NoError(t, err)
	assert.Equal(t, 2.0, j["count"])

	_, code = get(t, ts.URL+"/api/v1/count?site=remark42-BLAH&url=https://radio-t.com/blah1XXX")
	assert.Equal(t, http.StatusBadRequest, code)
}

func TestRest_Counts(t *testing.T) {
	ts, _ := startupT(t)

	c1 := store.Comment{Text: "test test #1",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}}
	c2 := store.Comment{Text: "test test #2",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah2"}}

	addComment(t, c1, ts)
	addComment(t, c1, ts)
	addComment(t, c1, ts)
	addComment(t, c2, ts)
	addComment(t, c2, ts)

	j := callJSON[[]store.PostInfo](t, http.MethodPost, ts.URL+"/api/v1/counts?site=remark42", `["https://radio-t.com/blah1","https://radio-t.com/blah2"]`, adminPasswd)
	assert.Equal(t, []store.PostInfo{{URL: "https://radio-t.com/blah1", Count: 3},
		{URL: "https://radio-t.com/blah2", Count: 2}}, j)

	_, code := call(t, http.MethodPost, ts.URL+"/api/v1/counts?site=radio-XXX", `{}`, adminPasswd)
	assert.Equal(t, http.StatusBadRequest, code)
}

func TestRest_CountsCachedPerList(t *testing.T) {
	ts, _ := startupT(t, withLRU(t))

	addComment(t, store.Comment{Text: "test", Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}}, ts)

	counts := func(t *testing.T, query, body string) []store.PostInfo {
		t.Helper()
		return callJSON[[]store.PostInfo](t, http.MethodPost, ts.URL+"/api/v1/counts?site=remark42"+query, body, adminPasswd)
	}

	// the same characters split into posts differently, the first request fills the cache
	assert.Equal(t, []store.PostInfo{{URL: "https://radio-t.com/blah1,https://radio-t.com/blah2"}},
		counts(t, "", `["https://radio-t.com/blah1,https://radio-t.com/blah2"]`))
	assert.Equal(t, []store.PostInfo{{URL: "https://radio-t.com/blah1", Count: 1}, {URL: "https://radio-t.com/blah2"}},
		counts(t, "", `["https://radio-t.com/blah1","https://radio-t.com/blah2"]`))

	// the same characters split between the request url and the list
	assert.Equal(t, []store.PostInfo{{URL: "&x=yhttps://radio-t.com/blah1"}}, counts(t, "", `["&x=yhttps://radio-t.com/blah1"]`))
	assert.Equal(t, []store.PostInfo{{URL: "https://radio-t.com/blah1", Count: 1}}, counts(t, "&x=y", `["https://radio-t.com/blah1"]`))
}

type unavailableEngine struct {
	engine.Interface
	down  atomic.Bool
	fails string
}

func (e *unavailableEngine) Find(req engine.FindRequest) ([]store.Comment, error) {
	if e.down.Load() && e.fails == "find" {
		return nil, errors.New("store is down")
	}
	return e.Interface.Find(req)
}

func (e *unavailableEngine) Info(req engine.InfoRequest) ([]store.PostInfo, error) {
	if e.down.Load() && e.fails == "info" {
		return nil, errors.New("store is down")
	}
	return e.Interface.Info(req)
}

func (e *unavailableEngine) Count(req engine.FindRequest) (int, error) {
	if e.down.Load() && e.fails == "count" {
		return 0, errors.New("store is down")
	}
	return e.Interface.Count(req)
}

func TestRest_ResponseWithoutStoreNotCached(t *testing.T) {
	const post = "https://radio-t.com/blah1"
	const plain, tree = "/api/v1/find?site=remark42&format=plain&url=" + post, "/api/v1/find?site=remark42&format=tree&url=" + post
	for _, tt := range []struct{ name, fails, method, path, body, found, missing string }{
		{"plain", "find", http.MethodGet, plain, "", "test text", `"comments":[]`},
		{"tree", "find", http.MethodGet, tree, "", "test text", `"comments":[]`},
		{"plain without info", "info", http.MethodGet, plain, "", `"count":1`, `"count":0`},
		{"since without info", "info", http.MethodGet, plain + "&since=4102444800000", "", `"url":"` + post, `"comments":[],"info":{"count":0`},
		{"tree without info", "info", http.MethodGet, tree, "", `"count":1`, `"count":0`},
		{"counts", "count", http.MethodPost, "/api/v1/counts?site=remark42", `["` + post + `"]`, `"count":1`, `[]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts, srv := startupT(t, withLRU(t))
			addComment(t, store.Comment{Text: "test text", Locator: store.Locator{SiteID: "remark42", URL: post}}, ts)
			eng := &unavailableEngine{Interface: srv.DataService.Engine, fails: tt.fails}
			srv.DataService.Engine = eng

			request := func() string {
				body, code := call(t, tt.method, ts.URL+tt.path, tt.body, "")
				require.Equal(t, http.StatusOK, code)
				return body
			}

			eng.down.Store(true)
			assert.Contains(t, request(), tt.missing)
			eng.down.Store(false)
			assert.Contains(t, request(), tt.found, "the response made without the store is not cached")
			eng.down.Store(true)
			assert.Contains(t, request(), tt.found, "the complete response is cached")
		})
	}
}

func TestRest_List(t *testing.T) {
	ts, _ := startupT(t)

	c1 := store.Comment{Text: "test test #1",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}}
	c2 := store.Comment{Text: "test test #2",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah2"}}

	addComment(t, c1, ts)
	addComment(t, c1, ts)
	addComment(t, c1, ts)
	addComment(t, c2, ts)
	addComment(t, c2, ts)

	pi := callJSON[[]store.PostInfo](t, http.MethodGet, ts.URL+"/api/v1/list?site=remark42", "", "")
	assert.Equal(t, "https://radio-t.com/blah2", pi[0].URL)
	assert.Equal(t, 2, pi[0].Count)
	assert.Equal(t, "https://radio-t.com/blah1", pi[1].URL)
	assert.Equal(t, 3, pi[1].Count)

	_, code := get(t, ts.URL+"/api/v1/list?site=remark42-BLAH")
	assert.Equal(t, http.StatusBadRequest, code)
}

func TestRest_ListWithSkipAndLimit(t *testing.T) {
	ts, _ := startupT(t)

	c1 := store.Comment{Text: "test test #1",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}}
	c2 := store.Comment{Text: "test test #2",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah2"}}
	c3 := store.Comment{Text: "test test #3",
		Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah3"}}

	addComment(t, c1, ts)
	addComment(t, c1, ts)
	addComment(t, c1, ts)
	addComment(t, c2, ts)
	addComment(t, c2, ts)
	addComment(t, c3, ts)
	addComment(t, c3, ts)

	pi := callJSON[[]store.PostInfo](t, http.MethodGet, ts.URL+"/api/v1/list?site=remark42&skip=1&limit=2", "", "")
	require.Equal(t, 2, len(pi))
	assert.Equal(t, "https://radio-t.com/blah2", pi[0].URL)
	assert.Equal(t, 2, pi[0].Count)
	assert.Equal(t, "https://radio-t.com/blah1", pi[1].URL)
	assert.Equal(t, 3, pi[1].Count)
}

func TestRest_Config(t *testing.T) {
	ts, _ := startupT(t)

	j := callJSON[R.JSON](t, http.MethodGet, ts.URL+"/api/v1/config?site=remark42", "", "")
	assert.False(t, j["premoderation"].(bool))
	assert.Equal(t, 300.0, j["edit_duration"])
	assert.EqualValues(t, []any{"a1", "a2"}, j["admins"])
	assert.Equal(t, "admin@remark-42.com", j["admin_email"])
	assert.Equal(t, 4000.0, j["max_comment_size"])
	assert.Equal(t, -5.0, j["low_score"])
	assert.Equal(t, -10.0, j["critical_score"])
	assert.False(t, j["positive_score"].(bool))
	assert.Equal(t, 10.0, j["readonly_age"])
	assert.Equal(t, 10000.0, j["max_image_size"])
	assert.Equal(t, true, j["emoji_enabled"].(bool))
	assert.Equal(t, false, j["admin_edit"].(bool))
	assert.Equal(t, false, j["image_disabled"], "images are enabled by default")
}

func TestRest_ConfigImagesDisabled(t *testing.T) {
	ts, _ := startupT(t, disableImagesHook)

	body, code := get(t, ts.URL+"/api/v1/config?site=remark42")
	assert.Equal(t, http.StatusOK, code)
	j := R.JSON{}
	require.NoError(t, json.Unmarshal([]byte(body), &j))
	assert.Equal(t, true, j["image_disabled"])
}

func TestRest_QR(t *testing.T) {
	ts, _ := startupT(t)

	// missing parameter
	body, code := get(t, ts.URL+"/api/v1/qr/telegram")
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "{\"code\":0,\"details\":\"text parameter is required\",\"error\":\"missing parameter\"}\n", body)

	// too long request to build the qr
	body, code = get(t, ts.URL+"/api/v1/qr/telegram?url=https://t.me/"+strings.Repeat("string", 1000))
	assert.Equal(t, http.StatusInternalServerError, code)
	assert.Equal(t, "{\"code\":0,\"details\":\"can't generate QR\",\"error\":\"content too long to encode\"}\n", body)

	// wrong request
	body, code = get(t, ts.URL+"/api/v1/qr/telegram?url=nonsense")
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "{\"code\":0,\"details\":\"text parameter should start with https://t.me/\",\"error\":\"wrong parameter\"}\n", body)

	// correct request
	r, err := http.Get(ts.URL + "/api/v1/qr/telegram?url=https://t.me/BotFather")
	require.NoError(t, err)
	bdy, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	require.NoError(t, r.Body.Close())
	require.NotEmpty(t, bdy)
	assert.Equal(t, "image/png", r.Header.Get("Content-Type"))
	assert.Equal(t, http.StatusOK, r.StatusCode)

	// compare the decoded image rather than the encoded bytes: the pixels are what the endpoint
	// promises, while the byte stream is whatever the toolchain's png encoder produces, and
	// pinning that fails on a go release that changes it
	fh, err := os.Open("testdata/qr_test.png")
	defer func() { assert.NoError(t, fh.Close()) }()
	require.NoError(t, err)

	want, err := png.Decode(fh)
	require.NoError(t, err)
	got, err := png.Decode(bytes.NewReader(bdy))
	require.NoError(t, err, "the endpoint did not return a decodable png")

	require.Equal(t, want.Bounds(), got.Bounds(), "the qr code is not the size it used to be")
	for y := want.Bounds().Min.Y; y < want.Bounds().Max.Y; y++ {
		for x := want.Bounds().Min.X; x < want.Bounds().Max.X; x++ {
			if want.At(x, y) != got.At(x, y) {
				t.Fatalf("the qr code differs at %d,%d: want %v, got %v", x, y, want.At(x, y), got.At(x, y))
			}
		}
	}
}

func TestRest_Info(t *testing.T) {
	ts, srv := startupT(t)

	srv.pubRest.readOnlyAge = 10000000 // make sure we don't hit read-only

	user := store.User{ID: "user1", Name: "user name 1"}
	c1 := store.Comment{User: user, Text: "test test #1", Locator: store.Locator{SiteID: "remark42",
		URL: "https://radio-t.com/blah1"}, Timestamp: time.Date(2018, 5, 27, 1, 14, 10, 0, time.Local)}
	c2 := store.Comment{User: user, Text: "test test #2", ParentID: "p1", Locator: store.Locator{SiteID: "remark42",
		URL: "https://radio-t.com/blah1"}, Timestamp: time.Date(2018, 5, 27, 1, 14, 20, 0, time.Local)}
	c3 := store.Comment{User: user, Text: "test test #3", ParentID: "p1", Locator: store.Locator{SiteID: "remark42",
		URL: "https://radio-t.com/blah1"}, Timestamp: time.Date(2018, 5, 27, 1, 14, 25, 0, time.Local)}

	_, err := srv.DataService.Create(c1)
	require.NoError(t, err, "%+v", err)
	_, err = srv.DataService.Create(c2)
	require.NoError(t, err)
	_, err = srv.DataService.Create(c3)
	require.NoError(t, err)

	info := callJSON[store.PostInfo](t, http.MethodGet, ts.URL+"/api/v1/info?site=remark42&url=https://radio-t.com/blah1", "", "")
	exp := store.PostInfo{URL: "https://radio-t.com/blah1", Count: 3,
		FirstTS: time.Date(2018, 5, 27, 1, 14, 10, 0, time.Local), LastTS: time.Date(2018, 5, 27, 1, 14, 25, 0, time.Local)}
	assert.Equal(t, exp, info)

	_, code := get(t, ts.URL+"/api/v1/info?site=remark42&url=https://radio-t.com/blah-no")
	assert.Equal(t, http.StatusBadRequest, code)
	_, code = get(t, ts.URL+"/api/v1/info?site=remark42-no&url=https://radio-t.com/blah-no")
	assert.Equal(t, http.StatusBadRequest, code)
}

func TestRest_Robots(t *testing.T) {
	ts, _ := startupT(t)

	body, code := get(t, ts.URL+"/robots.txt")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "User-agent: *\nDisallow: /auth/\nDisallow: /api/\nAllow: /api/v1/find\n"+
		"Allow: /api/v1/last\nAllow: /api/v1/id\nAllow: /api/v1/count\nAllow: /api/v1/counts\n"+
		"Allow: /api/v1/list\nAllow: /api/v1/config\nAllow: /api/v1/user\nAllow: /api/v1/img\n"+
		"Allow: /api/v1/avatar\nAllow: /api/v1/picture\n", body)
}

// TestRest_LoadPictureRejectsPathTraversal reproduces the unauthenticated path-traversal
// vulnerability in GET /api/v1/picture/{user}/{id}. Before the fix, the handler concatenated
// the URL params verbatim into a filesystem path via path.Join, so a request like
// `/api/v1/picture/../remark.db` would resolve to `<base>/../remark.db`, escaping the image
// directory. Even when the file did not exist (default Partitions=100 mitigates direct hits),
// the FS error message leaked the constructed internal path back to the unauthenticated caller.
func TestRest_LoadPictureRejectsPathTraversal(t *testing.T) {
	ts, _ := startupT(t)

	cases := []struct {
		name       string
		path       string
		wantStatus int
	}{
		// A literal ".." is normalized away by net/http.ServeMux before routing: the request
		// is redirected to the cleaned path, which matches no picture route, so it never reaches
		// loadPictureCtrl and resolves to 404. The traversal is neutralized at the router level
		// (the cleaned path can only ever reach defined routes or the webRoot-bounded file server),
		// so nothing is served either way.
		{name: "dotdot in user segment", path: "/api/v1/picture/../remark.db", wantStatus: http.StatusNotFound},
		// Encoded traversal is not cleaned by the router, so the handler's image.SafeIDSegment
		// validation is what rejects it, with 400.
		{name: "dotdot in id segment", path: "/api/v1/picture/dev_user/..%2Fremark.db", wantStatus: http.StatusBadRequest},
		{name: "encoded dotdot in user segment", path: "/api/v1/picture/%2E%2E/remark.db", wantStatus: http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, code := call(t, http.MethodGet, ts.URL+c.path, "", "")
			assert.Equal(t, c.wantStatus, code)
			assert.NotContains(t, s, "..", "error body must not echo traversal marker")
			assert.NotContains(t, s, "remark.db", "error body must not echo attacker-supplied filename")
			assert.NotContains(t, s, "no such file", "error body must not leak filesystem state")
			assert.NotContains(t, s, "/var/", "error body must not leak internal filesystem path")
		})
	}
}

// TestRest_LoadPictureRejectsControlCharsInSegment makes sure a CRLF / tab / NUL
// in the URL segment is rejected by image.SafeIDSegment. Without the rejection
// the [WARN] log line constructed from %q-formatted segments would still be
// safe (Go's %q escapes control chars), but a future log change to %s would
// turn this into log forgery — and no legitimate picture id ever needs control
// characters, so the right place to slam the door is in the validator.
func TestRest_LoadPictureRejectsControlCharsInSegment(t *testing.T) {
	ts, _ := startupT(t)

	cases := []struct {
		name string
		path string
	}{
		{name: "lf in user segment", path: "/api/v1/picture/dev%0Auser/abc.png"},
		{name: "cr in user segment", path: "/api/v1/picture/dev%0Duser/abc.png"},
		{name: "tab in user segment", path: "/api/v1/picture/dev%09user/abc.png"},
		{name: "lf in id segment", path: "/api/v1/picture/dev_user/abc%0A.png"},
		{name: "nul in id segment", path: "/api/v1/picture/dev_user/abc%00.png"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, code := call(t, http.MethodGet, ts.URL+c.path, "", "")
			assert.Equal(t, http.StatusBadRequest, code)
			assert.Contains(t, s, "invalid picture id", "must reject as invalid input, not fall through to storage")
			assert.NotContains(t, s, "no such file", "must not reach the filesystem")
		})
	}
}

// TestRest_LoadPictureDefenseHeaders saves a real PNG via the standard upload handler
// and asserts that GET /api/v1/picture/{user}/{id} carries the layered defense headers
// (strict CSP, nosniff, Content-Disposition with filename) and that the strict ETag
// matcher does not 304 on a substring-of-the-real-etag (the pre-fix matcher would).
func TestRest_LoadPictureDefenseHeaders(t *testing.T) {
	ts, _ := startupT(t)

	id := uploadGopher(t, ts.URL, "picture.png")
	client := http.Client{}
	defer client.CloseIdleConnections()

	// fetch the picture and assert defense headers
	resp, err := http.Get(fmt.Sprintf("%s/api/v1/picture/%s", ts.URL, id))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "default-src 'none'; sandbox; frame-ancestors 'none'",
		resp.Header.Get("Content-Security-Policy"))
	assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	assert.Equal(t, `inline; filename="image"`, resp.Header.Get("Content-Disposition"))
	assert.Equal(t, "image/png", resp.Header.Get("Content-Type"))
	realEtag := resp.Header.Get("Etag")
	require.NotEmpty(t, realEtag)

	// strict matcher: an If-None-Match value that CONTAINS the real etag as a substring
	// but is not equal to it must NOT trigger 304. The pre-fix matcher used
	// strings.Contains(header, etag) and would have returned true here.
	require.True(t, len(realEtag) > 4)
	substringMatch := "prefix-" + realEtag + "-suffix"
	req2, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/v1/picture/%s", ts.URL, id), http.NoBody)
	require.NoError(t, err)
	req2.Header.Set("If-None-Match", substringMatch)
	resp2, err := client.Do(req2)
	require.NoError(t, err)
	defer resp2.Body.Close()
	assert.Equal(t, http.StatusOK, resp2.StatusCode,
		"strict etag matcher must NOT 304 when real etag appears only as a substring of If-None-Match; got %q vs real %q", substringMatch, realEtag)

	// sanity: the exact real etag DOES validate
	req3, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/v1/picture/%s", ts.URL, id), http.NoBody)
	require.NoError(t, err)
	req3.Header.Set("If-None-Match", realEtag)
	resp3, err := client.Do(req3)
	require.NoError(t, err)
	defer resp3.Body.Close()
	assert.Equal(t, http.StatusNotModified, resp3.StatusCode, "exact etag must round-trip as 304")
}

// TestRest_LoadPictureRejectsNonImage proves the /picture/ handler rejects bytes that
// don't sniff as a real image — even when retrieved successfully from the image store.
// Uses a StoreMock so we can return arbitrary attacker bytes for a valid-looking id.
func TestRest_LoadPictureRejectsNonImage(t *testing.T) {
	htmlBody := []byte("<html><body><script>alert(document.domain)</script></body></html>")

	imageStore := image.StoreMock{LoadFunc: func(string) ([]byte, error) {
		return htmlBody, nil
	}}
	// minimal public struct on purpose: the reject path only exercises imageService.Load
	// (other fields like dataService, cache, commentFormatter are not touched here).
	p := &public{imageService: image.NewService(&imageStore, image.ServiceParams{})}

	router := routegroup.New(http.NewServeMux())
	router.HandleFunc("GET /api/v1/picture/{user}/{id}", p.loadPictureCtrl)
	ts := httptest.NewServer(router)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/v1/picture/dev_user/abc.png")
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	assert.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode,
		"non-image bytes must be rejected as 415")
	assert.False(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html"),
		"reject response must not be text/html; got %q", resp.Header.Get("Content-Type"))
	assert.NotContains(t, string(body), "<script>",
		"attacker payload must not be echoed back")
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"),
		"rejection path must not be cacheable")
	// defense headers still present on the reject path
	assert.Equal(t, "default-src 'none'; sandbox; frame-ancestors 'none'",
		resp.Header.Get("Content-Security-Policy"))
	assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	assert.Equal(t, `inline; filename="image"`, resp.Header.Get("Content-Disposition"))
}

// keyRecorder is a LoadingCache recording the string form of every key it is asked for
type keyRecorder struct {
	LoadingCache
	mu   sync.Mutex
	keys []string
}

func (k *keyRecorder) Get(key cache.Key, fn func() ([]byte, error)) ([]byte, error) {
	k.mu.Lock()
	k.keys = append(k.keys, key.String())
	k.mu.Unlock()
	return k.LoadingCache.Get(key, fn)
}

func (k *keyRecorder) take() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	res := k.keys
	k.keys = nil
	return res
}

// TestRest_CacheKeys pins the cache key of every cached read for anonymous, regular and admin users.
// Cached values live in each process; with the redis_pub_sub cache, nodes tell each other which keys to
// drop by these keys, so nodes running versions with different keys don't drop each other's entries
func TestRest_CacheKeys(t *testing.T) {
	rec := &keyRecorder{}
	ts, _ := startupT(t, func(srv *Rest) {
		rec.LoadingCache = srv.Cache
		srv.Cache = rec
	})

	const post = "https://radio-t.com/blah1"
	countsBody := `["https://radio-t.com/blah1","https://radio-t.com/blah2"]`
	reqs := []struct {
		method, path, body string
	}{
		{"GET", "/api/v1/find?site=remark42&url=" + post + "&sort=-time&format=tree", ""},
		{"GET", "/api/v1/info?site=remark42&url=" + post, ""},
		{"GET", "/api/v1/last/5?site=remark42", ""},
		{"GET", "/api/v1/comments?site=remark42&user=provider1_dev&limit=10", ""},
		{"POST", "/api/v1/counts?site=remark42", countsBody},
		{"GET", "/api/v1/list?site=remark42&limit=10", ""},
		{"GET", "/api/v1/rss/post?site=remark42&url=" + post, ""},
		{"GET", "/api/v1/rss/site?site=remark42", ""},
		{"GET", "/api/v1/rss/reply?site=remark42&user=provider1_dev", ""},
	}
	auths := []struct {
		name string
		set  func(r *http.Request)
	}{
		{"anonymous", func(*http.Request) {}},
		{"user", func(r *http.Request) { r.Header.Set("X-JWT", devToken) }},
		{"admin token", func(r *http.Request) { r.Header.Set("X-JWT", adminUmputunToken) }},
		{"admin password", func(r *http.Request) { r.SetBasicAuth("admin", "password") }},
	}
	want := map[string][]string{
		"anonymous": {
			"remark42@@/api/v1/find?site=remark42&url=https://radio-t.com/blah1&sort=-time&format=tree@@remark42$$https://radio-t.com/blah1",
			"remark42@@/api/v1/info?site=remark42&url=https://radio-t.com/blah1@@remark42$$https://radio-t.com/blah1",
			"remark42@@/api/v1/last/5?site=remark42@@remark42$$last$$last-votes",
			"remark42@@/api/v1/comments?site=remark42&user=provider1_dev&limit=10@@provider1_dev$$remark42",
			"remark42@@tHnWa62CsDs9OhoI4Xg28wCdmNM=@@remark42",
			"remark42@@/api/v1/list?site=remark42&limit=10@@remark42",
			"remark42@@/api/v1/rss/post?site=remark42&url=https://radio-t.com/blah1@@remark42$$https://radio-t.com/blah1",
			"remark42@@/api/v1/rss/site?site=remark42@@remark42$$last",
			"remark42@@/api/v1/rss/reply?site=remark42&user=provider1_dev@@remark42$$last",
		},
		"user": {
			"remark42@@provider1_dev!!/api/v1/find?site=remark42&url=https://radio-t.com/blah1&sort=-time&format=tree@@remark42$$https://radio-t.com/blah1",
			"remark42@@/api/v1/info?site=remark42&url=https://radio-t.com/blah1@@remark42$$https://radio-t.com/blah1",
			"remark42@@provider1_dev!!/api/v1/last/5?site=remark42@@remark42$$last$$last-votes",
			"remark42@@provider1_dev!!/api/v1/comments?site=remark42&user=provider1_dev&limit=10@@provider1_dev$$remark42",
			"remark42@@tHnWa62CsDs9OhoI4Xg28wCdmNM=@@remark42",
			"remark42@@/api/v1/list?site=remark42&limit=10@@remark42",
			"remark42@@provider1_dev!!/api/v1/rss/post?site=remark42&url=https://radio-t.com/blah1@@remark42$$https://radio-t.com/blah1",
			"remark42@@provider1_dev!!/api/v1/rss/site?site=remark42@@remark42$$last",
			"remark42@@provider1_dev!!/api/v1/rss/reply?site=remark42&user=provider1_dev@@remark42$$last",
		},
		"admin token": {
			"remark42@@admin!!github_ef0f706a7!!/api/v1/find?site=remark42&url=https://radio-t.com/blah1&sort=-time&format=tree@@remark42$$https://radio-t.com/blah1",
			"remark42@@admin!!/api/v1/info?site=remark42&url=https://radio-t.com/blah1@@remark42$$https://radio-t.com/blah1",
			"remark42@@admin!!github_ef0f706a7!!/api/v1/last/5?site=remark42@@remark42$$last$$last-votes",
			"remark42@@admin!!github_ef0f706a7!!/api/v1/comments?site=remark42&user=provider1_dev&limit=10@@provider1_dev$$remark42",
			"remark42@@-vqJZDV8LFwNY_Y6d_1Ba0Px7sU=@@remark42",
			"remark42@@admin!!/api/v1/list?site=remark42&limit=10@@remark42",
			"remark42@@admin!!github_ef0f706a7!!/api/v1/rss/post?site=remark42&url=https://radio-t.com/blah1@@remark42$$https://radio-t.com/blah1",
			"remark42@@admin!!github_ef0f706a7!!/api/v1/rss/site?site=remark42@@remark42$$last",
			"remark42@@admin!!github_ef0f706a7!!/api/v1/rss/reply?site=remark42&user=provider1_dev@@remark42$$last",
		},
		"admin password": {
			"remark42@@admin!!admin!!/api/v1/find?site=remark42&url=https://radio-t.com/blah1&sort=-time&format=tree@@remark42$$https://radio-t.com/blah1",
			"remark42@@admin!!/api/v1/info?site=remark42&url=https://radio-t.com/blah1@@remark42$$https://radio-t.com/blah1",
			"remark42@@admin!!admin!!/api/v1/last/5?site=remark42@@remark42$$last$$last-votes",
			"remark42@@admin!!admin!!/api/v1/comments?site=remark42&user=provider1_dev&limit=10@@provider1_dev$$remark42",
			"remark42@@-vqJZDV8LFwNY_Y6d_1Ba0Px7sU=@@remark42",
			"remark42@@admin!!/api/v1/list?site=remark42&limit=10@@remark42",
			"remark42@@admin!!admin!!/api/v1/rss/post?site=remark42&url=https://radio-t.com/blah1@@remark42$$https://radio-t.com/blah1",
			"remark42@@admin!!admin!!/api/v1/rss/site?site=remark42@@remark42$$last",
			"remark42@@admin!!admin!!/api/v1/rss/reply?site=remark42&user=provider1_dev@@remark42$$last",
		},
	}

	client := http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	got := map[string][]string{}
	for _, a := range auths {
		for _, rq := range reqs {
			req, err := http.NewRequest(rq.method, ts.URL+rq.path, strings.NewReader(rq.body))
			require.NoError(t, err)
			a.set(req)
			resp, err := client.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			got[a.name] = append(got[a.name], rec.take()...)
		}
	}
	assert.Equal(t, want, got)
}

// every cached read of a site is dropped by a change on any page of it, and a vote drops only the answers that
// can show it
func TestRest_ChangeDropsTheSiteAndVoteOnlyWhatShowsIt(t *testing.T) {
	lru, err := cache.NewLruCache(cache.NewOpts[[]byte]().MaxKeys(100))
	require.NoError(t, err)
	ts, _ := startupT(t, withCache(t, cache.NewScache(lru)))

	const post, otherPost = "https://radio-t.com/blah1", "https://radio-t.com/blah2"
	id := addComment(t, store.Comment{Text: "voted", Locator: store.Locator{SiteID: "remark42", URL: post}}, ts)
	addComment(t, store.Comment{Text: "other", Locator: store.Locator{SiteID: "remark42", URL: otherPost}}, ts)
	showVote := []string{ // the author of the comment is provider1_dev, the user of devToken
		"/api/v1/find?site=remark42&url=" + post,
		"/api/v1/find?site=remark42", // the comments of the whole site
		"/api/v1/info?site=remark42&url=" + post,
		"/api/v1/rss/post?site=remark42&url=" + post,
		"/api/v1/last/5?site=remark42",
		"/api/v1/comments?site=remark42&user=provider1_dev",
	}
	showNoVote := []string{
		"/api/v1/find?site=remark42&url=" + otherPost,
		"/api/v1/comments?site=remark42&user=provider1_other",
		"/api/v1/list?site=remark42",
		"/api/v1/rss/site?site=remark42",
		"/api/v1/rss/reply?site=remark42&user=provider1_dev",
	}
	const counts = "/api/v1/counts?site=remark42"
	read := func() {
		for _, path := range slices.Concat(showVote, showNoVote) {
			body, code := get(t, ts.URL+path)
			require.Equal(t, http.StatusOK, code, "%s: %s", path, body)
		}
		body, code := call(t, http.MethodPost, ts.URL+counts, `["`+post+`"]`, "")
		require.Equal(t, http.StatusOK, code, body)
	}
	cached := func(path string) bool { // the key of an anonymous read is the site, the request and the scopes
		return slices.ContainsFunc(lru.Keys(), func(key string) bool { return strings.HasPrefix(key, "remark42@@"+path+"@@") })
	}

	read()
	require.Len(t, lru.Keys(), len(showVote)+len(showNoVote)+1, "every read is cached")
	body, code := call(t, http.MethodPut, fmt.Sprintf("%s/api/v1/vote/%s?site=remark42&url=%s&vote=1", ts.URL, id, post), "", dev2Token)
	require.Equal(t, http.StatusOK, code, body)
	for _, path := range showVote {
		assert.False(t, cached(path), "%s is read again after a vote", path)
	}
	for _, path := range showNoVote {
		assert.True(t, cached(path), "%s stays cached after a vote", path)
	}
	assert.Len(t, lru.Keys(), len(showNoVote)+1, "the counts stay cached after a vote")

	read()
	addComment(t, store.Comment{Text: "new", Locator: store.Locator{SiteID: "remark42", URL: otherPost}}, ts)
	assert.Empty(t, lru.Keys(), "a change on one page drops every cached answer of the site")
}

// with an admin store that lists admins per site, a user can be admin of one site of the instance and
// not of another. The open routes accept the token issued for the first site on every site, and the
// token's admin flag must not reveal the other site's commenters' ip hashes
func TestRest_AdminFlagAppliesToOwnSite(t *testing.T) {
	ts, srv := startupT(t, func(srv *Rest) {
		tmp := t.TempDir()
		require.NoError(t, srv.DataService.Engine.Close())
		b, err := engine.NewBoltDB(bolt.Options{NoSync: true},
			engine.BoltSite{FileName: filepath.Join(tmp, "remark42.db"), SiteID: "remark42"},
			engine.BoltSite{FileName: filepath.Join(tmp, "site2.db"), SiteID: "site2"})
		require.NoError(t, err)
		srv.DataService.Engine = b
		srv.DataService.AdminStore = &adminstore.StoreMock{
			KeyFunc:     func(string) (string, error) { return "123456", nil },
			EnabledFunc: func(string) (bool, error) { return true, nil },
			OnEventFunc: func(string, adminstore.EventType) error { return nil },
			EmailFunc:   func(string) (string, error) { return "", nil },
			AdminsFunc: func(siteID string) ([]string, error) {
				return map[string][]string{"remark42": {"github_one", "github_both"}, "site2": {"github_two", "github_both"}}[siteID], nil
			},
		}
	})

	siteToken := func(site, userID string) string {
		u := token.User{ID: userID, Name: userID}
		u.SetAdmin(true) // as the server's ClaimsUpd sets it for the token's site
		tkn, err := srv.Authenticator.TokenService().Token(token.Claims{Audience: jwt.ClaimStrings{site},
			Issuer: "remark42", ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)), User: &u})
		require.NoError(t, err)
		return tkn
	}

	postURL := "https://site2.example.com/post"
	id, err := srv.DataService.Create(store.Comment{Text: "on site2", User: store.User{ID: "u1", Name: "u1", IP: "10.0.0.1"},
		Locator: store.Locator{SiteID: "site2", URL: postURL}})
	require.NoError(t, err)

	// fetch reads every open route that returns comments of site2 and collects the ip of each
	fetch := func(t *testing.T, auth string) map[string]string {
		t.Helper()
		res := map[string]string{}
		routes := map[string]string{
			"find":     "/api/v1/find?site=site2&format=plain&url=" + postURL,
			"id":       "/api/v1/id/" + id + "?site=site2&url=" + postURL,
			"last":     "/api/v1/last/10?site=site2",
			"comments": "/api/v1/comments?site=site2&user=u1",
		}
		for name, path := range routes {
			body, code := call(t, http.MethodGet, ts.URL+path, "", auth)
			require.Equal(t, http.StatusOK, code, "%s: %s", name, body)

			var cc []store.Comment
			switch name {
			case "find", "comments":
				var wrapped struct{ Comments []store.Comment }
				require.NoError(t, json.Unmarshal([]byte(body), &wrapped), name)
				cc = wrapped.Comments
			case "id":
				var c store.Comment
				require.NoError(t, json.Unmarshal([]byte(body), &c), name)
				cc = []store.Comment{c}
			case "last":
				require.NoError(t, json.Unmarshal([]byte(body), &cc), name)
			}
			require.Len(t, cc, 1, name)
			require.Equal(t, id, cc[0].ID, name)
			res[name] = cc[0].User.IP
		}
		return res
	}
	allRoutes := func(ip string) map[string]string {
		return map[string]string{"find": ip, "id": ip, "last": ip, "comments": ip}
	}
	ipHash := store.HashValue("10.0.0.1", "123456")

	t.Run("admin of the other site", func(t *testing.T) {
		tkn := siteToken("remark42", "github_one")
		u := callJSON[store.User](t, http.MethodGet, ts.URL+"/api/v1/user?site=remark42", "", tkn)
		require.True(t, u.Admin, "the token is accepted and carries the admin flag")

		assert.Equal(t, allRoutes(""), fetch(t, tkn))
	})

	t.Run("admin of the site", func(t *testing.T) {
		tkn := siteToken("site2", "github_two")
		assert.Equal(t, allRoutes(ipHash), fetch(t, tkn))
	})

	t.Run("admin of both sites, signed in to the other", func(t *testing.T) {
		tkn := siteToken("remark42", "github_both")
		assert.Equal(t, allRoutes(ipHash), fetch(t, tkn), "admin of site2 by the store, though the token is for remark42")
	})

	t.Run("basic-auth admin", func(t *testing.T) {
		assert.Equal(t, allRoutes(ipHash), fetch(t, adminPasswd))
	})

	t.Run("anonymous reader", func(t *testing.T) {
		assert.Equal(t, allRoutes(""), fetch(t, ""))
	})
}

// admin status is per site: an admin of one site of the instance must not see the held comments of another,
// on any open route, and must not have their own comments approved there
func TestRest_PremoderationAdminAppliesToOwnSite(t *testing.T) {
	ts, srv := startupT(t, withPremoderation(t, "all"), func(srv *Rest) {
		tmp := t.TempDir()
		require.NoError(t, srv.DataService.Engine.Close())
		b, err := engine.NewBoltDB(bolt.Options{NoSync: true},
			engine.BoltSite{FileName: filepath.Join(tmp, "remark42.db"), SiteID: "remark42"},
			engine.BoltSite{FileName: filepath.Join(tmp, "site2.db"), SiteID: "site2"})
		require.NoError(t, err)
		srv.DataService.Engine = b
		srv.DataService.AdminStore = &adminstore.StoreMock{
			KeyFunc:     func(string) (string, error) { return "123456", nil },
			EnabledFunc: func(string) (bool, error) { return true, nil },
			OnEventFunc: func(string, adminstore.EventType) error { return nil },
			EmailFunc:   func(string) (string, error) { return "", nil },
			AdminsFunc: func(siteID string) ([]string, error) {
				return map[string][]string{"remark42": {"github_one", "github_both"}, "site2": {"github_two", "github_both"}}[siteID], nil
			},
		}
	})

	siteToken := func(site, userID string) string {
		u := token.User{ID: userID, Name: userID}
		u.SetAdmin(true) // as the server's ClaimsUpd sets it for the token's site
		tkn, err := srv.Authenticator.TokenService().Token(token.Claims{Audience: jwt.ClaimStrings{site},
			Issuer: "remark42", ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)), User: &u})
		require.NoError(t, err)
		return tkn
	}

	postURL := "https://site2.example.com/post"
	locator := store.Locator{SiteID: "site2", URL: postURL}
	id, err := srv.DataService.Create(store.Comment{Text: "held on site2", User: store.User{ID: "u1", Name: "u1"},
		Locator: locator, PendingApproval: true})
	require.NoError(t, err)

	// every open route that returns comments of site2 must hide the held one from an admin of remark42
	routes := map[string]string{
		"find":     "/api/v1/find?site=site2&format=plain&url=" + postURL,
		"tree":     "/api/v1/find?site=site2&format=tree&url=" + postURL,
		"id":       "/api/v1/id/" + id + "?site=site2&url=" + postURL,
		"last":     "/api/v1/last/10?site=site2",
		"comments": "/api/v1/comments?site=site2&user=u1",
		"rss":      "/api/v1/rss/post?site=site2&url=" + postURL,
	}

	// a held comment is answered as a missing one: the same status, details and code, and the error naming
	// the id that was asked for, so the answer does not tell the two apart
	missingBody, missingCode := call(t, http.MethodGet,
		ts.URL+"/api/v1/id/00000000-0000-0000-0000-000000000000?site=site2&url="+postURL, "", "")
	require.Equal(t, http.StatusBadRequest, missingCode)

	t.Run("admin of the other site", func(t *testing.T) {
		tkn := siteToken("remark42", "github_one")
		for name, path := range routes {
			body, code := call(t, http.MethodGet, ts.URL+path, "", tkn)
			assert.NotContains(t, body, "held on site2", name)
			if name == "id" {
				assert.Equal(t, http.StatusBadRequest, code, name)
				assert.Equal(t, strings.Replace(missingBody, "00000000-0000-0000-0000-000000000000", id, 1), body,
					"a held comment is answered as a missing one")
				continue
			}
			assert.Equal(t, http.StatusOK, code, name)
		}
	})

	t.Run("admin of the site", func(t *testing.T) {
		tkn := siteToken("site2", "github_two")
		for name, path := range routes {
			body, code := call(t, http.MethodGet, ts.URL+path, "", tkn)
			assert.Contains(t, body, "held on site2", name)
			assert.Equal(t, http.StatusOK, code, name)
		}
	})

	t.Run("admin of both sites, signed in to the other", func(t *testing.T) {
		tkn := siteToken("remark42", "github_both")
		for name, path := range routes {
			body, code := call(t, http.MethodGet, ts.URL+path, "", tkn)
			assert.Contains(t, body, "held on site2", name)
			assert.Equal(t, http.StatusOK, code, name)
		}
	})

	t.Run("basic-auth admin", func(t *testing.T) {
		for name, path := range routes {
			body, code := call(t, http.MethodGet, ts.URL+path, "", adminPasswd)
			assert.Contains(t, body, "held on site2", name)
			assert.Equal(t, http.StatusOK, code, name)
		}
	})

	t.Run("anonymous reader", func(t *testing.T) {
		for name, path := range routes {
			body, code := call(t, http.MethodGet, ts.URL+path, "", "")
			assert.NotContains(t, body, "held on site2", name)
			if name == "id" {
				assert.Equal(t, http.StatusBadRequest, code, name)
				assert.Equal(t, strings.Replace(missingBody, "00000000-0000-0000-0000-000000000000", id, 1), body,
					"a held comment is answered as a missing one")
				continue
			}
			assert.Equal(t, http.StatusOK, code, name)
		}
	})
}

func TestPremoderation(t *testing.T) {
	tests := []struct {
		name                   string
		premoderation          Premoderation
		expectedBeforeApproval int
		expectedAfterApproval  int
	}{
		{
			name:                   "premoderationNone",
			premoderation:          PremoderationNone,
			expectedBeforeApproval: 2,
			expectedAfterApproval:  2,
		},
		{
			name:                   "premoderationAll",
			premoderation:          PremoderationAll,
			expectedBeforeApproval: 0,
			expectedAfterApproval:  1,
		},
		{
			name:                   "premoderationFirst",
			premoderation:          PremoderationFirst,
			expectedBeforeApproval: 0,
			expectedAfterApproval:  2,
		},
		{
			name:                   "premoderationLinks",
			premoderation:          PremoderationLinks,
			expectedBeforeApproval: 1,
			expectedAfterApproval:  2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {

			// should hide all comments that are not approved
			ts, _ := startupT(t, withPremoderation(t, string(tt.premoderation)))

			user := store.User{ID: "user1", Name: "user name 1"}
			c1 := store.Comment{Text: "[test](https://www.tst.com)", User: user,
				Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah"}}
			id1 := addComment(t, c1, ts)

			c2 := store.Comment{Text: "c2", User: user,
				Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah"}}
			id2 := addComment(t, c2, ts)

			assert.NotEqual(t, id1, id2)

			// get all comments
			res, code := get(t, ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah")
			assert.Equal(t, http.StatusOK, code)
			comments := commentsWithInfo{}
			err := json.Unmarshal([]byte(res), &comments)
			assert.NoError(t, err)
			require.Equal(t, tt.expectedBeforeApproval, len(comments.Comments), fmt.Sprintf("should have %d comments", tt.expectedBeforeApproval))
			assert.Equal(t, tt.expectedBeforeApproval, comments.Info.Count)
			assert.Equal(t, false, comments.Info.ReadOnly)

			// approve first  comment
			client := http.Client{}
			defer client.CloseIdleConnections()
			req, err := http.NewRequest(http.MethodPut,
				fmt.Sprintf("%s/api/v1/admin/comment/"+id1+"/approve?site=remark42&url=https://radio-t.com/blah&approved=1", ts.URL), http.NoBody)
			assert.NoError(t, err)
			req.SetBasicAuth("admin", "password")
			resp, err := client.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			// check returned comments after approval
			res, code = get(t, ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah")
			assert.Equal(t, http.StatusOK, code)
			comments = commentsWithInfo{}
			err = json.Unmarshal([]byte(res), &comments)
			assert.NoError(t, err)
			assert.Equal(t, tt.expectedAfterApproval, comments.Info.Count)
			require.Equal(t, tt.expectedAfterApproval, len(comments.Comments), fmt.Sprintf("should have %d comments", tt.expectedAfterApproval))
		})
	}
}

// held comments are left out of /count, /counts and /list, and approving or un-approving one changes the
// count everywhere
func TestRest_PremoderationCountsAndList(t *testing.T) {
	ts, _ := startupT(t, withPremoderation(t, "all"))

	locator := store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah"}
	// PREMODERATION=all holds both comments as they are posted
	firstID := addComment(t, store.Comment{Text: "first", Locator: locator}, ts)
	secondID := addComment(t, store.Comment{Text: "second", Locator: locator}, ts)
	require.NotEqual(t, firstID, secondID)

	count := func(t *testing.T) int {
		t.Helper()
		return int(callJSON[R.JSON](t, http.MethodGet,
			ts.URL+"/api/v1/count?site=remark42&url="+locator.URL, "", "")["count"].(float64))
	}
	counts := func(t *testing.T) int {
		t.Helper()
		res := callJSON[[]store.PostInfo](t, http.MethodPost, ts.URL+"/api/v1/counts?site=remark42",
			fmt.Sprintf(`[%q]`, locator.URL), "")
		require.Len(t, res, 1)
		require.Equal(t, locator.URL, res[0].URL)
		return res[0].Count
	}
	list := func(t *testing.T) int {
		t.Helper()
		posts := callJSON[[]store.PostInfo](t, http.MethodGet, ts.URL+"/api/v1/list?site=remark42", "", "")
		require.Len(t, posts, 1)
		require.Equal(t, locator.URL, posts[0].URL)
		return posts[0].Count
	}

	assert.Equal(t, 0, count(t), "a held comment is not counted by /count")
	assert.Equal(t, 0, counts(t), "a held comment is not counted by /counts")
	assert.Equal(t, 0, list(t), "a held comment is not counted by /list")

	approve := func(t *testing.T, id string, approved bool) {
		t.Helper()
		approvedFlag := 0
		if approved {
			approvedFlag = 1
		}
		body, code := callAdminOnly(t, http.MethodPut,
			fmt.Sprintf("%s/api/v1/admin/comment/%s/approve?site=remark42&url=%s&approved=%d",
				ts.URL, id, locator.URL, approvedFlag), adminUmputunToken)
		require.Equal(t, http.StatusOK, code, body)
	}

	approve(t, firstID, true)
	assert.Equal(t, 1, count(t), "an approved comment is counted by /count")
	assert.Equal(t, 1, counts(t), "an approved comment is counted by /counts")
	assert.Equal(t, 1, list(t), "an approved comment is counted by /list")

	approve(t, firstID, false)
	assert.Equal(t, 0, count(t), "an un-approved comment is not counted by /count")
	assert.Equal(t, 0, counts(t), "an un-approved comment is not counted by /counts")
	assert.Equal(t, 0, list(t), "an un-approved comment is not counted by /list")
}

// the user view keeps only the id and the user of each comment, so in the tree format every visible comment is a
// top-level node, and info.count with since counts the comments the reader may count, as without the view
func TestRest_FindUserViewWithHeldComments(t *testing.T) {
	ts, srv := startupT(t, withPremoderation(t, "links"))
	post := "https://radio-t.com/user-view"
	q := "site=remark42&url=" + post
	now := time.Now().Add(-time.Hour)
	for _, c := range []store.Comment{
		{ID: "parent", Text: "parent text", User: store.User{ID: "provider1_dev2", Name: "other"}, Timestamp: now},
		{ID: "reply", ParentID: "parent", Text: "reply text", User: store.User{ID: "provider1_dev2", Name: "other"},
			Timestamp: now.Add(time.Second)},
		{ID: "held", ParentID: "parent", Text: "held text", PendingApproval: true,
			User: store.User{ID: "provider1_dev", Name: "developer one"}, Timestamp: now.Add(2 * time.Second)},
	} {
		c.Locator = store.Locator{SiteID: "remark42", URL: post}
		_, err := srv.DataService.Engine.Create(c)
		require.NoError(t, err)
	}

	tree := callJSON[struct {
		Comments []struct {
			Comment store.Comment `json:"comment"`
			Replies []any         `json:"replies"`
		} `json:"comments"`
	}](t, http.MethodGet, ts.URL+"/api/v1/find?format=tree&view=user&"+q, "", "")
	ids := make([]string, 0, len(tree.Comments))
	for _, n := range tree.Comments {
		ids = append(ids, n.Comment.ID)
		assert.Empty(t, n.Comment.Text, "the user view has no text")
		assert.Empty(t, n.Replies, "every comment of the user view is a top-level node")
	}
	assert.ElementsMatch(t, []string{"parent", "reply"}, ids, "a guest's user view has the visible comments only")

	since := fmt.Sprintf("%d", now.Add(-time.Minute).UnixMilli())
	for _, viewer := range []struct{ name, token string }{{"guest", ""}, {"author", devToken}} {
		plain := callJSON[commentsWithInfo](t, http.MethodGet, ts.URL+"/api/v1/find?since="+since+"&"+q, "", viewer.token)
		userView := callJSON[commentsWithInfo](t, http.MethodGet, ts.URL+"/api/v1/find?view=user&since="+since+"&"+q, "",
			viewer.token)
		assert.Equal(t, 2, plain.Info.Count, viewer.name)
		assert.Equal(t, plain.Info.Count, userView.Info.Count, "%s: the user view counts the comments the same way", viewer.name)
	}
}

// a comment held while premoderation was on stays held after the instance is switched to PREMODERATION=none:
// readers other than its author and the admins see it on no route, it stays out of the counts, and an admin can
// still approve it, while a rejection, which would hold a comment, is refused
func TestRest_HeldCommentAfterSwitchToNone(t *testing.T) {
	ts, srv := startupT(t) // startupT runs with premoderation off
	post := "https://radio-t.com/switched"
	q := "site=remark42&url=" + post
	now := time.Now().Add(-time.Hour)
	for _, c := range []store.Comment{
		{ID: "parent", Text: "parent text", User: store.User{ID: "provider1_dev2", Name: "parent author"}, Timestamp: now},
		// held under the earlier mode, a reply to the parent with a reply of its own; everything its author wrote
		// carries the marker
		{ID: "held", ParentID: "parent", Text: "HELD-TEXT", Orig: "HELD-TEXT", PendingApproval: true, PostTitle: "HELD-TEXT title",
			Edit: &store.Edit{Timestamp: now.Add(time.Minute), Summary: "HELD-TEXT summary"},
			User: store.User{ID: "provider1_dev", Name: "developer one"}, Timestamp: now.Add(time.Second)},
		{ID: "reply", ParentID: "held", Text: "reply to the held one", User: store.User{ID: "provider1_dev2", Name: "parent author"},
			Timestamp: now.Add(2 * time.Second)},
	} {
		c.Locator = store.Locator{SiteID: "remark42", URL: post}
		_, err := srv.DataService.Engine.Create(c)
		require.NoError(t, err)
	}

	// what each route shows a guest besides the held comment, so a route that answers nothing fails
	routes := []struct{ name, url, shows string }{
		{"find", "/api/v1/find?" + q, "reply to the held one"},
		{"find tree", "/api/v1/find?format=tree&" + q, "reply to the held one"},
		{"find since", "/api/v1/find?since=1000&" + q, "reply to the held one"},
		{"id", "/api/v1/id/held?" + q, ""},
		{"user comments", "/api/v1/comments?site=remark42&user=provider1_dev", ""},
		{"last", "/api/v1/last/10?site=remark42", "reply to the held one"},
		{"post feed", "/api/v1/rss/post?" + q, "reply to the held one"},
		{"site feed", "/api/v1/rss/site?site=remark42", "reply to the held one"},
		// the replies to the author of the held comment, among them the one quoting it
		{"reply feed", "/api/v1/rss/reply?site=remark42&user=provider1_dev", "reply to the held one"},
	}
	for _, r := range routes {
		t.Run("guest, "+r.name, func(t *testing.T) {
			body, code := call(t, http.MethodGet, ts.URL+r.url, "", "")
			if r.name == "id" {
				assert.Equal(t, http.StatusBadRequest, code, "a guest gets the held comment as one that does not exist")
			} else {
				require.Equal(t, http.StatusOK, code, body)
			}
			assert.Contains(t, body, r.shows)
			assert.NotContains(t, body, "HELD-TEXT", "a guest does not see the held comment")
		})
	}
	for _, viewer := range []struct{ name, token string }{{"author", devToken}, {"admin", adminUmputunToken}} {
		for _, r := range routes[:5] { // the threads, the comment and the author's list of comments
			t.Run(viewer.name+", "+r.name, func(t *testing.T) {
				body, code := call(t, http.MethodGet, ts.URL+r.url, "", viewer.token)
				require.Equal(t, http.StatusOK, code, body)
				assert.Contains(t, body, "HELD-TEXT", "the held comment is shown to its author and the admins")
			})
		}
	}

	count := func(t *testing.T) int {
		return int(callJSON[R.JSON](t, http.MethodGet, ts.URL+"/api/v1/count?"+q, "", "")["count"].(float64))
	}
	findCount := func(t *testing.T) int {
		return callJSON[commentsWithInfo](t, http.MethodGet, ts.URL+"/api/v1/find?"+q, "", "").Info.Count
	}
	assert.Equal(t, 2, count(t), "the held comment is not counted")
	assert.Equal(t, 2, findCount(t), "the held comment is not counted in the post info")

	approveURL := ts.URL + "/api/v1/admin/comment/held/approve?" + q
	body, code := call(t, http.MethodPut, approveURL+"&approved=0", "", "basic:password")
	assert.Equal(t, http.StatusBadRequest, code, "a rejection is refused: "+body)
	body, code = call(t, http.MethodPut, ts.URL+"/api/v1/admin/comment/parent/approve?"+q+"&approved=0", "", "basic:password")
	assert.Equal(t, http.StatusBadRequest, code, "an approved comment is not held again: "+body)
	body, code = call(t, http.MethodPut, approveURL+"&approved=1", "", "basic:password")
	require.Equal(t, http.StatusOK, code, body)

	assert.Equal(t, 3, count(t), "the approved comment is counted")
	assert.Equal(t, 3, findCount(t), "the approved comment is counted in the post info")
	body, _ = call(t, http.MethodGet, ts.URL+"/api/v1/find?"+q, "", "")
	assert.Contains(t, body, "HELD-TEXT", "the approved comment is shown to everyone")
}

// the count of a user's comments matches the list each reader gets: the user and the admins see the held
// comments in the list and in the count, so paging by the count reaches every comment, the oldest included
func TestRest_UserCommentsCountMatchesList(t *testing.T) {
	ts, srv := startupT(t)
	now := time.Now().Add(-time.Hour)
	for i, held := range []bool{false, false, true} { // the held one is the newest
		_, err := srv.DataService.Engine.Create(store.Comment{ID: fmt.Sprintf("c%d", i), Text: "text", PendingApproval: held,
			Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/count"}, Timestamp: now.Add(time.Duration(i) * time.Second),
			User: store.User{ID: "provider1_dev", Name: "developer one"}})
		require.NoError(t, err)
	}

	for _, viewer := range []struct {
		name, token string
		want        []string
	}{
		{"guest", "", []string{"c1", "c0"}},
		{"author", devToken, []string{"c2", "c1", "c0"}},
		{"admin", adminUmputunToken, []string{"c2", "c1", "c0"}},
	} {
		t.Run(viewer.name, func(t *testing.T) {
			ids := []string{}
			count := -1
			for skip := 0; count < 0 || skip < count; skip += 2 { // pages as the profile does, while count says more
				page := callJSON[struct {
					Comments []store.Comment `json:"comments"`
					Count    int             `json:"count"`
				}](t, http.MethodGet,
					fmt.Sprintf("%s/api/v1/comments?site=remark42&user=provider1_dev&limit=2&skip=%d", ts.URL, skip), "", viewer.token)
				count = page.Count
				for _, c := range page.Comments {
					ids = append(ids, c.ID)
				}
			}
			assert.Equal(t, len(viewer.want), count, "the count matches the list")
			assert.Equal(t, viewer.want, ids, "paging by the count reaches every comment")
		})
	}
}

// a deleted comment is not held, so with premoderation on a reader still gets it as the parent of its replies: in
// the plain list of a post, which the widget nests by parent id, and by its id, as a link to it opens
func TestRest_DeletedParentWithPremoderation(t *testing.T) {
	ts, _ := startupT(t, withPremoderation(t, "links"))
	locator := store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah1"}
	parentID := addComment(t, store.Comment{Text: "parent", Locator: locator}, ts)
	replyID := addComment(t, store.Comment{Text: "reply", ParentID: parentID, Locator: locator}, ts)

	_, code := callAdminOnly(t, http.MethodDelete,
		fmt.Sprintf("%s/api/v1/admin/comment/%s?site=remark42&url=%s", ts.URL, parentID, locator.URL), adminUmputunToken)
	require.Equal(t, http.StatusOK, code)

	res := callJSON[commentsWithInfo](t, http.MethodGet, ts.URL+"/api/v1/find?site=remark42&url="+locator.URL, "", "")
	ids := make([]string, 0, len(res.Comments))
	for _, c := range res.Comments {
		ids = append(ids, c.ID)
		if c.ID == parentID {
			assert.True(t, c.Deleted, "the parent is listed as deleted")
		}
	}
	assert.ElementsMatch(t, []string{parentID, replyID}, ids, "the deleted parent is listed with its reply")

	body, code := call(t, http.MethodGet, fmt.Sprintf("%s/api/v1/id/%s?site=remark42&url=%s", ts.URL, parentID, locator.URL), "", "")
	require.Equal(t, http.StatusOK, code, body)
	c := store.Comment{}
	require.NoError(t, json.Unmarshal([]byte(body), &c))
	assert.True(t, c.Deleted, "the deleted parent answers by its id")
}
