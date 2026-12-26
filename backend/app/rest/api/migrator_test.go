package api

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	cache "github.com/go-pkgz/lcw/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/migrator"
	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/service"
)

type gatedReadError struct {
	started chan struct{}
	release chan struct{}
}

func (r *gatedReadError) Read([]byte) (int, error) {
	close(r.started)
	<-r.release
	return 0, io.ErrUnexpectedEOF
}

type immediateReadError struct{}

func (immediateReadError) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestMigrator_ImportClaimsSiteWhileReadingBody(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)
	m := Migrator{}
	firstBody := &gatedReadError{started: make(chan struct{}), release: make(chan struct{})}
	firstDone := make(chan struct{})

	go func() {
		defer close(firstDone)
		m.importCtrl(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/?site=remark42", firstBody))
	}()

	select {
	case <-firstBody.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the first import did not start reading its body")
	}

	competing := httptest.NewRecorder()
	m.importCtrl(competing, httptest.NewRequest(http.MethodPost, "/?site=remark42", immediateReadError{}))

	close(firstBody.release)
	select {
	case <-firstDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the first import did not return after its body failed")
	}
	require.Equal(t, http.StatusConflict, competing.Code, "a concurrent import acquired the same site")
	require.False(t, isBusy(&m, "remark42"), "a failed upload kept the migration slot")
	entries, err := os.ReadDir(tempDir)
	require.NoError(t, err)
	require.Empty(t, entries, "a failed upload left its temporary file behind")
}

func TestMigrator_ImportFormClaimsSiteWhileReadingBody(t *testing.T) {
	m := Migrator{}
	firstBody := &gatedReadError{started: make(chan struct{}), release: make(chan struct{})}
	firstDone := make(chan struct{})
	firstRequest := httptest.NewRequest(http.MethodPost, "/?site=remark42", firstBody)
	firstRequest.Header.Set("Content-Type", "multipart/form-data; boundary=test-boundary")

	go func() {
		defer close(firstDone)
		m.importFormCtrl(httptest.NewRecorder(), firstRequest)
	}()

	select {
	case <-firstBody.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the first form import did not start reading its body")
	}

	competing := httptest.NewRecorder()
	m.importCtrl(competing, httptest.NewRequest(http.MethodPost, "/?site=remark42", immediateReadError{}))

	close(firstBody.release)
	select {
	case <-firstDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the first form import did not return after its body failed")
	}
	require.Equal(t, http.StatusConflict, competing.Code, "a concurrent import acquired the same site")
	require.False(t, isBusy(&m, "remark42"), "a rejected form upload kept the migration slot")
}

func TestMigrator_Import(t *testing.T) {
	ts, _ := startupT(t)

	r := `{"version":1} {"id":"2aa0478c-df1b-46b1-b561-03d507cf482c","pid":"","text":"<p>test test #1</p>",
"user":{"name":"developer one","id":"dev","picture":"/api/v1/avatar/remark.image","profile":"https://remark42.com",
"admin":true,"ip":"ae12fe3b5f129b5cc4cdd2b136b7b7947c4d2741"},"locator":{"site":"remark42","url":"https://radio-t.com/blah1"},
"score":0,"votes":{},"time":"2018-04-30T01:37:00.849053725-05:00"}
	{"id":"83fd97fd-ff64-48d1-9fb7-ca7769c77037","pid":"p1","text":"<p>test test #2</p>","user":{"name":"developer one",
"id":"dev","picture":"/api/v1/avatar/remark.image","profile":"https://remark42.com","admin":true,
"ip":"ae12fe3b5f129b5cc4cdd2b136b7b7947c4d2741"},"locator":{"site":"remark42","url":"https://radio-t.com/blah2"},"score":0,
"votes":{},"time":"2018-04-30T01:37:00.861387771-05:00"}`

	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir) // os.CreateTemp, which writes the upload, reads it on each call
	b, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42&provider=native", r, adminPasswd)
	assert.Equal(t, http.StatusAccepted, code)
	assert.Equal(t, "{\"status\":\"import request accepted\"}\n", b)

	waitForMigrationCompletion(t, ts)
	entries, err := os.ReadDir(tempDir)
	require.NoError(t, err)
	assert.Empty(t, entries, "the upload's temporary file is removed")

	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1", "", "")
	require.Equal(t, 1, comments.Info.Count)
	require.Equal(t, 1, len(comments.Comments))

	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&format=tree&url=https://radio-t.com/blah1", "", "")
	require.Equal(t, 1, comments.Info.Count)
	require.Equal(t, 1, len(comments.Comments))
}

// a new comment must answer a comment on its post, an import keeps the parent ids it brings
func TestMigrator_ImportKeepsParentIDs(t *testing.T) {
	ts, _ := startupT(t)

	rec := `{"id":%q,"pid":%q,"text":"<p>text</p>","user":{"name":"developer one","id":"dev"},` +
		`"locator":{"site":"remark42","url":"https://radio-t.com/blah1"},"time":"2018-04-30T01:37:00-05:00"}` + "\n"
	pids := map[string]string{"c1": "", "c2": "c1", "c3": "missing-parent", "c4": "wp:13/a b"}
	backup := `{"version":1}` + "\n"
	for _, id := range []string{"c1", "c2", "c3", "c4"} {
		backup += fmt.Sprintf(rec, id, pids[id])
	}

	_, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42&provider=native", backup, adminPasswd)
	require.Equal(t, http.StatusAccepted, code)
	waitForMigrationCompletion(t, ts)

	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1", "", "")
	got := map[string]string{}
	for _, c := range comments.Comments {
		got[c.ID] = c.ParentID
	}
	assert.Equal(t, pids, got)
}

func TestMigrator_ImportForm(t *testing.T) {
	ts, _ := startupT(t)

	r := strings.NewReader(`{"version":1} {"id":"2aa0478c-df1b-46b1-b561-03d507cf482c","pid":"","text":"<p>test test #1</p>",
"user":{"name":"developer one","id":"dev","picture":"/api/v1/avatar/remark.image","profile":"https://remark42.com",
"admin":true,"ip":"ae12fe3b5f129b5cc4cdd2b136b7b7947c4d2741"},"locator":{"site":"remark42","url":"https://radio-t.com/blah1"},
"score":0,"votes":{},"time":"2018-04-30T01:37:00.849053725-05:00"}
	{"id":"83fd97fd-ff64-48d1-9fb7-ca7769c77037","pid":"p1","text":"<p>test test #2</p>","user":{"name":"developer one",
"id":"dev","picture":"/api/v1/avatar/remark.image","profile":"https://remark42.com","admin":true,
"ip":"ae12fe3b5f129b5cc4cdd2b136b7b7947c4d2741"},"locator":{"site":"remark42","url":"https://radio-t.com/blah2"},"score":0,
"votes":{},"time":"2018-04-30T01:37:00.861387771-05:00"}`)

	bodyBuf, contentType := multipartFile(t, "import.json", r)

	authts := strings.Replace(ts.URL, "http://", "http://admin:password@", 1)
	resp, err := http.Post(authts+"/api/v1/admin/import/form?site=remark42&provider=native", contentType, bodyBuf)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode)

	b, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "{\"status\":\"import request accepted\"}\n", string(b))
	assert.NoError(t, resp.Body.Close())

	waitForMigrationCompletion(t, ts)

	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1", "", "")
	require.Equal(t, 1, comments.Info.Count)
	require.Equal(t, 1, len(comments.Comments))

	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&format=tree&url=https://radio-t.com/blah1", "", "")
	require.Equal(t, 1, comments.Info.Count)
	require.Equal(t, 1, len(comments.Comments))
}

func TestMigrator_ImportFromWP(t *testing.T) {
	ts, _ := startupT(t)

	r := strings.NewReader(strings.ReplaceAll(xmlTestWP, "'", "`"))

	client := &http.Client{Timeout: waitTimeout}
	defer client.CloseIdleConnections()
	req, err := http.NewRequest("POST", ts.URL+"/api/v1/admin/import?site=remark42&provider=wordpress", r)
	assert.NoError(t, err)
	req.Header.Add("Content-Type", "application/xml; charset=utf-8")
	req.SetBasicAuth("admin", "password")
	resp, err := client.Do(req)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode)

	b, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "{\"status\":\"import request accepted\"}\n", string(b))
	assert.NoError(t, resp.Body.Close())

	waitForMigrationCompletion(t, ts)

	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://realmenweardress.es/2010/07/do-you-rp/", "", "")
	require.Equal(t, 2, comments.Info.Count, "the pingback is skipped")
	require.Equal(t, 2, len(comments.Comments))

	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&format=tree&url=https://realmenweardress.es/2010/07/do-you-rp/", "", "")
	require.Equal(t, 2, comments.Info.Count)
	require.Equal(t, 2, len(comments.Comments), "the reply to the skipped pingback is a top-level comment")
}

func TestMigrator_ImportFailureFlushesCache(t *testing.T) {
	ts, _ := startupT(t, func(srv *Rest) { // a real cache, the default test one keeps nothing
		lru, err := cache.NewLruCache(cache.NewOpts[[]byte]().MaxKeys(100))
		require.NoError(t, err)
		srv.Cache = cache.NewScache(lru)
		srv.Migrator.Cache = srv.Cache
	})

	const postURL = "https://radio-t.com/blah-before-import"
	addComment(t, store.Comment{Text: "existing comment", Locator: store.Locator{SiteID: "remark42", URL: postURL}}, ts)
	res, code := get(t, ts.URL+"/api/v1/find?site=remark42&url="+postURL)
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, res, "existing comment", "the comment is listed, and the listing is cached")
	res, code = get(t, ts.URL+"/api/v1/last/10?site=remark42")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, res, "existing comment", "the comment is in the last comments, and they are cached")

	// both items read, so the site is replaced, then the input breaks off
	wp := strings.ReplaceAll(xmlTestWP, "'", "`")
	truncated := wp[:strings.LastIndex(wp, "</item>")+len("</item>")] + "\n<item><title>cut"

	_, code = call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42&provider=wordpress", truncated, adminPasswd)
	require.Equal(t, http.StatusAccepted, code)
	waitForMigrationCompletion(t, ts)

	res, _ = get(t, ts.URL+"/api/v1/find?site=remark42&url="+postURL)
	assert.NotContains(t, res, "existing comment", "the cached listing is dropped after a failed import")
	res, _ = get(t, ts.URL+"/api/v1/last/10?site=remark42")
	assert.NotContains(t, res, "existing comment", "the cached last comments are dropped after a failed import")
	res, code = get(t, ts.URL+"/api/v1/find?site=remark42&url=https://realmenweardress.es/2010/07/do-you-rp/")
	require.Equal(t, http.StatusOK, code)
	assert.Contains(t, res, `"count":2`, "comments read before the input broke off are imported")
}

func TestMigrator_ImportFromCommento(t *testing.T) {
	ts, _ := startupT(t)

	r := strings.NewReader(`{"version":1,"comments":[{"commentHex":"7d77e39fcd813241d6281478cc8f21ab5f807d043c750bc1a936bc23b34fb854",
"domain":"example.com","url":"/blog/post/1","commenterHex":"a1ac58ed1146bd7fe3feff6a7276f73955c3bfd23cacee00e2e0a7a89b1a8c10",
"markdown":"Example content","html":"","parentHex":"root","score":0,"state":"approved","creationDate":"2021-03-17T12:09:47.722181Z",
"direction":0,"deleted":false}],"commenters":[{"commenterHex":"a1ac58ed1146bd7fe3feff6a7276f73955c3bfd23cacee00e2e0a7a89b1a8c10",
"email":"somegreatmail@gmail.com","name":"User5276","link":"https://example.com/profile/257","photo":"https://secure.gravatar.com/avatar/8f279626d26175134b0d5c88648172f7",
"provider":"sso:example.com","joinDate":"2021-03-19T19:27:25.954285Z","isModerator":false}]}`)

	client := &http.Client{Timeout: waitTimeout}
	defer client.CloseIdleConnections()
	req, err := http.NewRequest("POST", ts.URL+"/api/v1/admin/import?site=remark42&provider=commento", r)
	assert.NoError(t, err)
	req.Header.Add("Content-Type", "application/json; charset=utf-8")
	req.SetBasicAuth("admin", "password")
	resp, err := client.Do(req)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode)

	b, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "{\"status\":\"import request accepted\"}\n", string(b))
	assert.NoError(t, resp.Body.Close())

	waitForMigrationCompletion(t, ts)

	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://example.com/blog/post/1", "", "")
	require.Equal(t, 1, comments.Info.Count)
	require.Equal(t, 1, len(comments.Comments))

	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&format=tree&url=https://example.com/blog/post/1", "", "")
	require.Equal(t, 1, comments.Info.Count)
	require.Equal(t, 1, len(comments.Comments))
}

func TestMigrator_ImportFromCommentoJSON(t *testing.T) {
	ts, _ := startupT(t)

	r, err := os.Open("testdata/commento.json")
	require.NoError(t, err)

	client := &http.Client{Timeout: waitTimeout}
	defer client.CloseIdleConnections()
	req, err := http.NewRequest("POST", ts.URL+"/api/v1/admin/import?site=remark42&provider=commento", r)
	assert.NoError(t, err)
	req.Header.Add("Content-Type", "application/json; charset=utf-8")
	req.SetBasicAuth("admin", "password")
	resp, err := client.Do(req)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode)

	b, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "{\"status\":\"import request accepted\"}\n", string(b))
	assert.NoError(t, resp.Body.Close())

	waitForMigrationCompletion(t, ts)

	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://example.com/example", "", "")
	require.Equal(t, 7, comments.Info.Count)
	require.Equal(t, 7, len(comments.Comments))

	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&format=tree&url=https://example.com/example", "", "")
	require.Equal(t, 7, comments.Info.Count)
	require.Equal(t, 5, len(comments.Comments), "five comments with two replies")
}

func TestMigrator_ImportProvider(t *testing.T) {
	ts, _ := startupT(t)
	client := &http.Client{Timeout: waitTimeout}
	defer client.CloseIdleConnections()
	post := func(path, contentType string, body io.Reader) int {
		req, err := http.NewRequest("POST", ts.URL+path, body)
		require.NoError(t, err)
		req.SetBasicAuth("admin", "password")
		req.Header.Set("Content-Type", contentType)
		resp, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}
	backup := `{"version":1} {"id":"c1","pid":"","text":"<p>test</p>","user":{"name":"dev","id":"dev"},` +
		`"locator":{"site":"remark42","url":"https://radio-t.com/blah1"},"time":"2018-04-30T01:37:00Z"}`

	assert.Equal(t, http.StatusBadRequest, post("/api/v1/admin/import?site=remark42&provider=wordpres", "", strings.NewReader(backup)))
	assert.Equal(t, http.StatusBadRequest, post("/api/v1/admin/import/form?site=remark42&provider=wordpres",
		"multipart/form-data; boundary=x", strings.NewReader("--x--")))

	// the documented backup import names no provider and must keep working, on a site the rejections left free
	assert.Equal(t, http.StatusAccepted, post("/api/v1/admin/import?site=remark42", "", strings.NewReader(backup)))
	waitForMigrationCompletion(t, ts)
	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1", "", "")
	assert.Equal(t, 1, comments.Info.Count)
}

func TestMigrator_ImportRefusesBackupOfAnotherSite(t *testing.T) {
	ts, srv := startupT(t)
	const postURL = "https://radio-t.com/blah-before-import"
	addComment(t, store.Comment{Text: "existing comment", Locator: store.Locator{SiteID: "remark42", URL: postURL}}, ts)
	backup := `{"version":1,"site":"other","users":[],"posts":[]}` + "\n" +
		`{"id":"c1","text":"<p>test</p>","user":{"name":"dev","id":"dev"},` +
		`"locator":{"site":"other","url":"https://radio-t.com/blah1"},"time":"2018-04-30T01:37:00Z"}`
	const refused = `the backup is of site \"other\", not \"remark42\"`

	body, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42&provider=native", backup, adminPasswd)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Contains(t, body, refused)
	assert.False(t, isBusy(srv.Migrator, "remark42"), "a refused import frees the site")

	bodyBuf, contentType := multipartFile(t, "import.json", strings.NewReader(backup))
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/import/form?site=remark42", bodyBuf)
	require.NoError(t, err)
	req.SetBasicAuth("admin", "password")
	req.Header.Set("Content-Type", contentType)
	client := &http.Client{Timeout: waitTimeout}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	require.NoError(t, err)
	formBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Contains(t, string(formBody), refused)

	unknown := `{"version":1,"users":[],"posts":[]}` + "\n" + `{"id":"c1","text":"cut of`
	body, code = call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42", unknown, adminPasswd)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Contains(t, body, "unknown backup site", "an older backup whose first comment can't be read for its site is refused too")

	res, code := get(t, ts.URL+"/api/v1/find?site=remark42&url="+postURL)
	require.Equal(t, http.StatusOK, code)
	assert.Contains(t, res, "existing comment", "the site keeps its comments")

	own := strings.ReplaceAll(backup, `"other"`, `"remark42"`)
	_, code = call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42&provider=native", own, adminPasswd)
	require.Equal(t, http.StatusAccepted, code, "the backup of the site itself is accepted")
	waitForMigrationCompletion(t, ts)
	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1", "", "")
	assert.Equal(t, 1, comments.Info.Count)
}

// panickingImporter reads its input and clears the site, as an import does before it writes, then panics
type panickingImporter struct{ ds *service.DataStore }

func (p panickingImporter) Import(r io.Reader, siteID string) (int, error) {
	if _, err := io.Copy(io.Discard, r); err != nil { // the remap mapper writes into a pipe until it is read
		return 0, err
	}
	if err := p.ds.DeleteAll(siteID); err != nil {
		return 0, err
	}
	panic("importer bug")
}

func TestMigrator_ImportPanicKeepsServer(t *testing.T) {
	ts, _ := startupT(t, func(srv *Rest) { // a real cache, the default test one keeps nothing
		lru, err := cache.NewLruCache(cache.NewOpts[[]byte]().MaxKeys(100))
		require.NoError(t, err)
		srv.Cache = cache.NewScache(lru)
		srv.Migrator.Cache = srv.Cache
		srv.Migrator.DisqusImporter = panickingImporter{ds: srv.DataService}
	})

	const postURL = "https://radio-t.com/blah-before-import"
	addComment(t, store.Comment{Text: "existing comment", Locator: store.Locator{SiteID: "remark42", URL: postURL}}, ts)
	res, code := get(t, ts.URL+"/api/v1/find?site=remark42&url="+postURL)
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, res, "existing comment", "the comment is listed, and the listing is cached")
	res, code = get(t, ts.URL+"/api/v1/last/10?site=remark42")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, res, "existing comment", "the comment is in the last comments, and they are cached")

	_, code = call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42&provider=disqus", "<disqus/>", adminPasswd)
	assert.Equal(t, http.StatusAccepted, code)
	waitForMigrationCompletion(t, ts) // the site is released after the panic and the server still answers

	res, _ = get(t, ts.URL+"/api/v1/find?site=remark42&url="+postURL)
	assert.NotContains(t, res, "existing comment", "the cached listing is dropped after the importer panics")
	res, _ = get(t, ts.URL+"/api/v1/last/10?site=remark42")
	assert.NotContains(t, res, "existing comment", "the cached last comments are dropped after the importer panics")
}

// fileImporter hands the file it imports from to files, so a test can check the file is closed afterwards
type fileImporter struct {
	migrator.Importer
	files chan *os.File
}

func (f fileImporter) Import(r io.Reader, siteID string) (int, error) {
	if fh, ok := r.(*os.File); ok {
		f.files <- fh
	}
	return f.Importer.Import(r, siteID)
}

func TestMigrator_ImportClosesFile(t *testing.T) {
	files := make(chan *os.File, 1)
	ts, _ := startupT(t, func(srv *Rest) {
		srv.Migrator.NativeImporter = fileImporter{Importer: srv.Migrator.NativeImporter, files: files}
	})

	r := `{"version":1} {"id":"1","pid":"","text":"<p>test</p>","user":{"name":"dev","id":"dev"},` +
		`"locator":{"site":"remark42","url":"https://radio-t.com/blah1"},"time":"2018-04-30T01:37:00.849053725-05:00"}`
	_, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42&provider=native", r, adminPasswd)
	require.Equal(t, http.StatusAccepted, code)
	waitForMigrationCompletion(t, ts)

	var fh *os.File
	select {
	case fh = <-files:
	default:
		require.FailNow(t, "the importer got no file")
	}
	_, err := fh.Stat()
	assert.ErrorIs(t, err, os.ErrClosed, "the import closes the file it read")
}

func TestMigrator_ImportRejected(t *testing.T) {
	ts, _ := startupT(t)

	r := `{"version":1} {"id":"2aa0478c-df1b-46b1-b561-03d507cf482c","pid":"","text":"<p>test test #1</p>",
"user":{"name":"developer one","id":"dev","picture":"/api/v1/avatar/remark.image","profile":"https://remark42.com",
"admin":true,"ip":"ae12fe3b5f129b5cc4cdd2b136b7b7947c4d2741"},"locator":{"site":"remark42","url":"https://radio-t.com/blah1"},
"score":0,"votes":{},"time":"2018-04-30T01:37:00.849053725-05:00"}
	{"id":"83fd97fd-ff64-48d1-9fb7-ca7769c77037","pid":"p1","text":"<p>test test #2</p>","user":{"name":"developer one",
"id":"dev","picture":"/api/v1/avatar/remark.image","profile":"https://remark42.com","admin":true,
"ip":"ae12fe3b5f129b5cc4cdd2b136b7b7947c4d2741"},"locator":{"site":"remark42","url":"https://radio-t.com/blah2"},"score":0,
"votes":{},"time":"2018-04-30T01:37:00.861387771-05:00"}`

	_, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42&provider=native&secret=XYZ", r, "")
	assert.Equal(t, http.StatusUnauthorized, code)
}

// gatedImporter holds every import until its gate is closed, so a test can check what the server answers while
// an import is still running, however fast the import itself is
type gatedImporter struct {
	migrator.Importer
	gate chan struct{}
}

func (g gatedImporter) Import(r io.Reader, siteID string) (int, error) {
	<-g.gate
	return g.Importer.Import(r, siteID)
}

// startupWithGatedImport starts the server with its native imports held until the returned release is called.
// A test that ends early releases them before the server closes
func startupWithGatedImport(t *testing.T) (ts *httptest.Server, release func()) {
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	ts, _ = startupT(t, func(srv *Rest) {
		srv.Migrator.NativeImporter = gatedImporter{Importer: srv.Migrator.NativeImporter, gate: gate}
	})
	t.Cleanup(release) // registered after startupT's, so it runs first
	return ts, release
}

func TestMigrator_ImportDouble(t *testing.T) {
	ts, release := startupWithGatedImport(t)

	tmpl := `{"id":"%d","pid":"","text":"<p>test test #1</p>","user":{"name":"developer one","id":"dev",
"picture":"/api/v1/avatar/remark.image","profile":"https://remark42.com","admin":true,
"ip":"ae12fe3b5f129b5cc4cdd2b136b7b7947c4d2741"},"locator":{"site":"remark42","url":"https://radio-t.com/blah1"},"score":0,
"votes":{},"time":"2018-04-30T01:37:00.849053725-05:00"}`
	recs := make([]string, 0, 50)
	for i := range 50 {
		recs = append(recs, fmt.Sprintf(tmpl, i))
	}
	// each request needs its own reader. client.Do returns once the response headers are in, which
	// for an accepted import is before the transport's writeLoop has finished copying the body, so
	// handing the same strings.Reader to the second NewRequest races that copy: NewRequest reads
	// Len() to set ContentLength while WriteTo is still advancing it
	body := `{"version":1}` + strings.Join(recs, "\n")
	_, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42&provider=native", body, adminPasswd)
	assert.Equal(t, http.StatusAccepted, code)

	_, code = call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42&provider=native", body, adminPasswd)
	assert.Equal(t, http.StatusConflict, code)
	release()
	waitForMigrationCompletion(t, ts)

	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1", "", "")
	require.Equal(t, 50, comments.Info.Count)

	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://radio-t.com/blah1", "", "")
	require.Equal(t, 50, comments.Info.Count)
}

func TestMigrator_ImportWaitExpired(t *testing.T) {
	ts, release := startupWithGatedImport(t)

	tmpl := `{"id":"%d","pid":"","text":"<p>test test #1</p>","user":{"name":"developer one","id":"dev",
"picture":"/api/v1/avatar/remark.image","profile":"https://remark42.com","admin":true,
"ip":"ae12fe3b5f129b5cc4cdd2b136b7b7947c4d2741"},"locator":{"site":"remark42","url":"https://radio-t.com/blah1"},"score":0,
"votes":{},"time":"2018-04-30T01:37:00.849053725-05:00"}`
	nRecs := 50
	recs := make([]string, 0, nRecs)
	for i := range nRecs {
		recs = append(recs, fmt.Sprintf(tmpl, i))
	}
	r := `{"version":1}` + strings.Join(recs, "\n") // body with `nRecs` records
	_, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42&provider=native", r, adminPasswd)
	assert.Equal(t, http.StatusAccepted, code)

	_, code = call(t, http.MethodGet, ts.URL+"/api/v1/admin/wait?site=remark42&timeout=5ms", "", adminPasswd)
	assert.Equal(t, http.StatusGatewayTimeout, code)
	release()
	waitForMigrationCompletion(t, ts)

	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://example.com/example", "", "")
	require.Equal(t, 0, comments.Info.Count)
	require.Equal(t, 0, len(comments.Comments))
}

func TestMigrator_Export(t *testing.T) {
	ts, _ := startupT(t)

	r := `{"version":1} {"id":"2aa0478c-df1b-46b1-b561-03d507cf482c","pid":"","text":"<p>test test #1</p>",
"user":{"name":"developer one","id":"dev","picture":"/api/v1/avatar/remark.image","profile":"https://remark42.com",
"admin":true,"ip":"ae12fe3b5f129b5cc4cdd2b136b7b7947c4d2741"},"locator":{"site":"remark42","url":"https://radio-t.com/blah1"},
"score":0,"votes":{},"time":"2018-04-30T01:37:00.849053725-05:00"}
	{"id":"83fd97fd-ff64-48d1-9fb7-ca7769c77037","pid":"p1","text":"<p>test test #2</p>","user":{"name":"developer one",
"id":"dev","picture":"/api/v1/avatar/remark.image","profile":"https://remark42.com","admin":true,
"ip":"ae12fe3b5f129b5cc4cdd2b136b7b7947c4d2741"},"locator":{"site":"remark42","url":"https://radio-t.com/blah2"},"score":0,
"votes":{},"time":"2018-04-30T01:37:00.861387771-05:00"}`

	// import comments first
	_, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42&provider=native", r, adminPasswd)
	require.Equal(t, http.StatusAccepted, code)
	waitForMigrationCompletion(t, ts)

	// export unknown site is a client error, not internal
	client := &http.Client{Timeout: waitTimeout}
	defer client.CloseIdleConnections()
	req, err := http.NewRequest("GET", ts.URL+"/api/v1/admin/export?mode=file&site=test", http.NoBody)
	require.NoError(t, err)
	req.SetBasicAuth("admin", "password")
	resp, err := client.Do(req)
	require.NoError(t, err)
	errBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
	assert.Contains(t, string(errBody), `"code":6`)  // rest.ErrSiteNotFound, not ErrInternal
	assert.Contains(t, string(errBody), `not found`) // error detail names the missing site

	// unknown site in stream mode is also a client error
	streamErr, code := call(t, http.MethodGet, ts.URL+"/api/v1/admin/export?mode=stream&site=test", "", adminPasswd)
	require.Equal(t, http.StatusBadRequest, code)
	assert.Contains(t, streamErr, `"code":6`)

	// check file mode
	req, err = http.NewRequest("GET", ts.URL+"/api/v1/admin/export?mode=file&site=remark42", http.NoBody)
	require.NoError(t, err)
	req.SetBasicAuth("admin", "password")
	resp, err = client.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "application/gzip", resp.Header.Get("Content-Type"))

	ungzReader, err := gzip.NewReader(resp.Body)
	assert.NoError(t, err)
	ungzBody, err := io.ReadAll(ungzReader)
	assert.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, 3, strings.Count(string(ungzBody), "\n"))
	assert.Equal(t, 2, strings.Count(string(ungzBody), "\"text\""))
	t.Logf("%s", string(ungzBody))

	// check stream mode
	req, err = http.NewRequest("GET", ts.URL+"/api/v1/admin/export?mode=stream&site=remark42", http.NoBody)
	require.NoError(t, err)
	req.SetBasicAuth("admin", "password")
	resp, err = client.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "text/plain; charset=utf-8", resp.Header.Get("Content-Type"))

	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, 3, strings.Count(string(body), "\n"))
	assert.Equal(t, 2, strings.Count(string(body), "\"text\""))
	t.Logf("%s", string(body))

	_, code = call(t, http.MethodGet, ts.URL+"/api/v1/admin/export?site=remark42", "", "")
	require.Equal(t, http.StatusUnauthorized, code)
}

func TestMigrator_Remap(t *testing.T) {
	ts, srv := startupT(t)

	// create 2 comments in https://remark42.com/demo/
	c1 := store.Comment{Text: "first comment", Timestamp: time.Now(),
		Locator: store.Locator{SiteID: "remark42", URL: "https://remark42.com/demo/"}, User: store.User{ID: "u1"}}
	_, err := srv.DataService.Create(c1)
	require.NoError(t, err)
	c2 := store.Comment{Text: "second comment", Timestamp: time.Now(),
		Locator: store.Locator{SiteID: "remark42", URL: "https://remark42.com/demo/"}, User: store.User{ID: "u2"}}
	_, err = srv.DataService.Create(c2)
	require.NoError(t, err)

	// create 1 comment in https://remark42.com/demo-another/
	c3 := store.Comment{Text: "third comment", Timestamp: time.Now(),
		Locator: store.Locator{SiteID: "remark42", URL: "https://remark42.com/demo-another/"}, User: store.User{ID: "u3"}}
	_, err = srv.DataService.Create(c3)
	require.NoError(t, err)

	// set url https://remark42.com/demo-another/ to be readonly
	err = srv.DataService.SetMetas("remark42", []service.UserMetaData{}, []service.PostMetaData{{
		URL:      "https://remark42.com/demo-another/",
		ReadOnly: true,
	}})
	require.NoError(t, err)

	// check that comments created as expected
	comments := callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://remark42.com/demo/", "", "")
	require.Equal(t, 2, comments.Info.Count)
	require.Equal(t, 2, len(comments.Comments))
	require.False(t, comments.Info.ReadOnly)

	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://remark42.com/demo-another/", "", "")
	require.Equal(t, 1, comments.Info.Count)
	require.Equal(t, 1, len(comments.Comments))
	require.True(t, comments.Info.ReadOnly)

	// we want remap urls to another domain - www.remark42.com
	rules := "https://remark42.com/* https://www.remark42.com/*"
	_, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/remap?site=remark42", rules, adminPasswd)
	require.Equal(t, http.StatusAccepted, code)
	waitForMigrationCompletion(t, ts)

	// after remap finished we should find comments from new urls
	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://www.remark42.com/demo/", "", "")
	require.Equal(t, 2, comments.Info.Count)
	require.Equal(t, 2, len(comments.Comments))
	require.False(t, comments.Info.ReadOnly)

	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&format=tree&url=https://www.remark42.com/demo/", "", "")
	require.Equal(t, 2, comments.Info.Count)
	require.Equal(t, 2, len(comments.Comments))
	require.False(t, comments.Info.ReadOnly)

	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://www.remark42.com/demo-another/", "", "")
	require.Equal(t, 1, comments.Info.Count)
	require.Equal(t, 1, len(comments.Comments))
	require.True(t, comments.Info.ReadOnly)

	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&format=tree&url=https://www.remark42.com/demo-another/", "", "")
	require.Equal(t, 1, comments.Info.Count)
	require.Equal(t, 1, len(comments.Comments))
	require.True(t, comments.Info.ReadOnly)

	// should find nothing from previous url
	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://remark42.com/demo/", "", "")
	require.Equal(t, 0, comments.Info.Count)
	require.Equal(t, 0, len(comments.Comments))

	comments = callJSON[commentsWithInfo](t, http.MethodGet,
		ts.URL+"/api/v1/find?site=remark42&url=https://remark42.com/demo-another/", "", "")
	require.Equal(t, 0, comments.Info.Count)
	require.Equal(t, 0, len(comments.Comments))
}

// clearingFailedImporter clears the site and then fails, like an import that breaks off part way
type clearingFailedImporter struct{ ds *service.DataStore }

func (c clearingFailedImporter) Import(r io.Reader, siteID string) (int, error) {
	if _, err := io.Copy(io.Discard, r); err != nil { // the remap mapper writes into a pipe until it is read
		return 0, err
	}
	if err := c.ds.DeleteAll(siteID); err != nil {
		return 0, err
	}
	return 0, errors.New("import broke off")
}

func TestMigrator_RemapFailureFlushesCache(t *testing.T) {
	ts, _ := startupT(t, func(srv *Rest) { // a real cache, the default test one keeps nothing
		lru, err := cache.NewLruCache(cache.NewOpts[[]byte]().MaxKeys(100))
		require.NoError(t, err)
		srv.Cache = cache.NewScache(lru)
		srv.Migrator.Cache = srv.Cache
		srv.Migrator.NativeImporter = clearingFailedImporter{ds: srv.DataService}
	})

	const postURL = "https://remark42.com/demo/"
	addComment(t, store.Comment{Text: "existing comment", Locator: store.Locator{SiteID: "remark42", URL: postURL}}, ts)
	res, code := get(t, ts.URL+"/api/v1/find?site=remark42&url="+postURL)
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, res, "existing comment", "the comment is listed, and the listing is cached")
	res, code = get(t, ts.URL+"/api/v1/last/10?site=remark42")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, res, "existing comment", "the comment is in the last comments, and they are cached")

	_, code = call(t, http.MethodPost, ts.URL+"/api/v1/admin/remap?site=remark42",
		"https://remark42.com/* https://www.remark42.com/*", adminPasswd)
	require.Equal(t, http.StatusAccepted, code)
	waitForMigrationCompletion(t, ts)

	res, _ = get(t, ts.URL+"/api/v1/find?site=remark42&url="+postURL)
	assert.NotContains(t, res, "existing comment", "the cached listing is dropped after a failed remap import")
	res, _ = get(t, ts.URL+"/api/v1/last/10?site=remark42")
	assert.NotContains(t, res, "existing comment", "the cached last comments are dropped after a failed remap import")
}

// fileExporter hands the file it exports to over to files, so a test can check the file is closed afterwards
type fileExporter struct {
	migrator.Exporter
	files chan *os.File
}

func (f fileExporter) Export(w io.Writer, siteID string) (int, error) {
	if fh, ok := w.(*os.File); ok {
		f.files <- fh
	}
	return f.Exporter.Export(w, siteID)
}

func TestMigrator_RemapClosesFile(t *testing.T) {
	files := make(chan *os.File, 1)
	ts, _ := startupT(t, func(srv *Rest) {
		srv.Migrator.NativeExporter = fileExporter{Exporter: srv.Migrator.NativeExporter, files: files}
	})
	addComment(t, store.Comment{Text: "existing comment", Locator: store.Locator{SiteID: "remark42", URL: "https://remark42.com/demo/"}}, ts)

	_, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/remap?site=remark42",
		"https://remark42.com/* https://www.remark42.com/*", adminPasswd)
	require.Equal(t, http.StatusAccepted, code)
	waitForMigrationCompletion(t, ts)

	var fh *os.File
	select {
	case fh = <-files:
	default:
		require.FailNow(t, "the exporter got no file")
	}
	_, err := fh.Stat()
	assert.ErrorIs(t, err, os.ErrClosed, "the remap closes the file it exported to")
}

func TestMigrator_RemapPanicKeepsServer(t *testing.T) {
	ts, _ := startupT(t, func(srv *Rest) { // a real cache, the default test one keeps nothing
		lru, err := cache.NewLruCache(cache.NewOpts[[]byte]().MaxKeys(100))
		require.NoError(t, err)
		srv.Cache = cache.NewScache(lru)
		srv.Migrator.Cache = srv.Cache
		srv.Migrator.NativeImporter = panickingImporter{ds: srv.DataService}
	})

	const postURL = "https://remark42.com/demo/"
	addComment(t, store.Comment{Text: "existing comment", Locator: store.Locator{SiteID: "remark42", URL: postURL}}, ts)
	res, code := get(t, ts.URL+"/api/v1/find?site=remark42&url="+postURL)
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, res, "existing comment", "the comment is listed, and the listing is cached")

	_, code = call(t, http.MethodPost, ts.URL+"/api/v1/admin/remap?site=remark42",
		"https://remark42.com/* https://www.remark42.com/*", adminPasswd)
	require.Equal(t, http.StatusAccepted, code)
	waitForMigrationCompletion(t, ts) // the site is released after the panic and the server still answers

	res, _ = get(t, ts.URL+"/api/v1/find?site=remark42&url="+postURL)
	assert.NotContains(t, res, "existing comment", "the cached listing is dropped after the remap importer panics")
}

// unreadImporter reads one byte of its input and stops, failing or panicking as an importer bug can.
// The byte it reads means the remap mapper has started writing into its pipe and waits for the rest to be read
type unreadImporter struct{ panics bool }

func (u unreadImporter) Import(r io.Reader, _ string) (int, error) {
	if _, err := r.Read(make([]byte, 1)); err != nil {
		return 0, err
	}
	if u.panics {
		panic("importer bug")
	}
	return 0, errors.New("import broke off")
}

// TestMigrator_RemapStopsMapperWhenImportEnds checks the goroutine that maps the remapped records ends with the
// import, also when the importer stops before reading them all
func TestMigrator_RemapStopsMapperWhenImportEnds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		panics bool
	}{{name: "returns without reading"}, {name: "panics without reading", panics: true}} {
		t.Run(tc.name, func(t *testing.T) {
			ts, _ := startupT(t, func(srv *Rest) { srv.Migrator.NativeImporter = unreadImporter{panics: tc.panics} })
			addComment(t, store.Comment{Text: "existing comment", Locator: store.Locator{SiteID: "remark42", URL: "https://remark42.com/demo/"}}, ts)

			_, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/remap?site=remark42",
				"https://remark42.com/* https://www.remark42.com/*", adminPasswd)
			require.Equal(t, http.StatusAccepted, code)
			waitForMigrationCompletion(t, ts)

			assert.Eventually(t, func() bool {
				buf := make([]byte, 8<<20)
				return !strings.Contains(string(buf[:runtime.Stack(buf, true)]), "migrator.WithMapper")
			}, waitTimeout, pollInterval, "the mapper goroutine is still running after the remap ended")
		})
	}
}

func TestMigrator_RemapReject(t *testing.T) {
	ts, srv := startupT(t)

	// without admin credentials
	_, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/remap?site=remark42",
		"https://remark42.com/* https://www.remark42.com/*", "")
	require.Equal(t, http.StatusUnauthorized, code)

	require.True(t, srv.Migrator.setBusyIfFree("remark42"))
	t.Cleanup(func() { srv.Migrator.clearBusy("remark42") })
	_, code = call(t, http.MethodPost, ts.URL+"/api/v1/admin/remap?site=remark42",
		"https://remark42.com/* https://www.remark42.com/*", adminPasswd)
	require.Equal(t, http.StatusConflict, code)
}

// isBusy reports whether an import or a remap of the site runs, without waiting for its end
func isBusy(m *Migrator, siteID string) bool {
	m.lock.Lock()
	defer m.lock.Unlock()
	return m.busy[siteID] != nil
}

func waitForMigrationCompletion(t *testing.T, ts *httptest.Server) {
	b, code := call(t, http.MethodGet, ts.URL+"/api/v1/admin/wait?site=remark42", "", adminPasswd)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "{\"site_id\":\"remark42\",\"status\":\"completed\"}\n", b)
}

var xmlTestWP = `
<?xml version="1.0" encoding="UTF-8" ?>
<rss version="2.0"
	xmlns:excerpt="http://wordpress.org/export/1.2/excerpt/"
	xmlns:content="http://purl.org/rss/1.0/modules/content/"
	xmlns:wfw="http://wellformedweb.org/CommentAPI/"
	xmlns:dc="http://purl.org/dc/elements/1.1/"
	xmlns:wp="http://wordpress.org/export/1.2/"
>

<channel>
	<title>Real Men Wear Dress.es</title>
	<link>https://realmenweardress.es</link>
	<description>SuperAdmin&#039;s gaming and technological musings</description>
	<pubDate>Mon, 23 Jul 2018 10:21:47 +0000</pubDate>
	<language>en-US</language>
	<wp:wxr_version>1.2</wp:wxr_version>
	<wp:base_site_url>https://realmenweardress.es</wp:base_site_url>
	<wp:base_blog_url>https://realmenweardress.es</wp:base_blog_url>

	<wp:author><wp:author_id>2</wp:author_id><wp:author_login><![CDATA[SuperAdmin]]></wp:author_login><wp:author_email><![CDATA[superadmin@super.eu]]></wp:author_email><wp:author_display_name><![CDATA[SuperAdmin]]></wp:author_display_name><wp:author_first_name><![CDATA[SuperAdmin]]></wp:author_first_name><wp:author_last_name><![CDATA[superadmin]]></wp:author_last_name></wp:author>
	<wp:author><wp:author_id>1</wp:author_id><wp:author_login><![CDATA[admin]]></wp:author_login><wp:author_email><![CDATA[superadmin@superadmin.co.uk]]></wp:author_email><wp:author_display_name><![CDATA[admin]]></wp:author_display_name><wp:author_first_name><![CDATA[]]></wp:author_first_name><wp:author_last_name><![CDATA[]]></wp:author_last_name></wp:author>

	<wp:category>
		<wp:term_id>25</wp:term_id>
		<wp:category_nicename><![CDATA[cataclysm]]></wp:category_nicename>
		<wp:category_parent><![CDATA[]]></wp:category_parent>
		<wp:cat_name><![CDATA[Cataclysm]]></wp:cat_name>
	</wp:category>

	<wp:tag>
		<wp:term_id>39</wp:term_id>
		<wp:tag_slug><![CDATA[addons]]></wp:tag_slug>
		<wp:tag_name><![CDATA[addons]]></wp:tag_name>
	</wp:tag>

	<generator>https://wordpress.org/?v=4.8.1</generator>

	<item>
		<title>Post without comments</title>
		<link>https://realmenweardress.es/2010/06/hello-world/screenshot_013110_200413/</link>
		<pubDate>Sat, 19 Jun 2010 08:34:13 +0000</pubDate>
		<dc:creator><![CDATA[admin]]></dc:creator>
		<guid isPermaLink="false">http://realmenweardress.es/wp-content/uploads/2010/06/ScreenShot_013110_200413.jpeg</guid>
		<description></description>
		<content:encoded><![CDATA[So you can actually fly into the well it appears and if your lucky you stay mounted. I imagine it terrifies the poor rats.]]></content:encoded>
		<excerpt:encoded><![CDATA[]]></excerpt:encoded>
		<wp:post_id>6</wp:post_id>
		<wp:post_date><![CDATA[2010-06-19 08:34:13]]></wp:post_date>
		<wp:post_date_gmt><![CDATA[2010-06-19 08:34:13]]></wp:post_date_gmt>
		<wp:comment_status><![CDATA[open]]></wp:comment_status>
		<wp:ping_status><![CDATA[open]]></wp:ping_status>
		<wp:post_name><![CDATA[screenshot_013110_200413]]></wp:post_name>
		<wp:status><![CDATA[inherit]]></wp:status>
		<wp:post_parent>1</wp:post_parent>
		<wp:menu_order>0</wp:menu_order>
		<wp:post_type><![CDATA[attachment]]></wp:post_type>
		<wp:post_password><![CDATA[]]></wp:post_password>
		<wp:is_sticky>0</wp:is_sticky>
		<wp:attachment_url><![CDATA[https://realmenweardress.es/wp-content/uploads/2010/06/ScreenShot_013110_200413-e1277214413194.jpeg]]></wp:attachment_url>
		<wp:postmeta>
			<wp:meta_key><![CDATA[_wp_attached_file]]></wp:meta_key>
			<wp:meta_value><![CDATA[2010/06/ScreenShot_013110_200413-e1277214413194.jpeg]]></wp:meta_value>
		</wp:postmeta>
	</item>
	<item>
		<title>Post with comments. One is not approved</title>
		<link>https://realmenweardress.es/2010/07/do-you-rp/</link>
		<pubDate>Mon, 19 Jul 2010 14:24:22 +0000</pubDate>
		<dc:creator><![CDATA[SuperAdmin]]></dc:creator>
		<guid isPermaLink="false">http://realmenweardress.es/?p=100</guid>
		<description></description>
		<content:encoded><![CDATA[<a href="http://realmenweardress.es/wp-content/uploads/2010/07/ScreenShot_071410_230307-e1279546180886.jpeg"><img class="size-thumbnail wp-image-102 alignleft" title="I need to stand on things else I can't reach" src="http://realmenweardress.es/wp-content/uploads/2010/07/ScreenShot_071410_230307-e1279546270587-120x120.jpg" alt="I need to stand on things else I can't reach" width="120" height="120" /></a>Meet Grokknomel?]]></content:encoded>
		<excerpt:encoded><![CDATA[]]></excerpt:encoded>
		<wp:post_id>100</wp:post_id>
		<wp:post_date><![CDATA[2010-07-19 14:24:22]]></wp:post_date>
		<wp:post_date_gmt><![CDATA[2010-07-19 14:24:22]]></wp:post_date_gmt>
		<wp:comment_status><![CDATA[open]]></wp:comment_status>
		<wp:ping_status><![CDATA[open]]></wp:ping_status>
		<wp:post_name><![CDATA[do-you-rp]]></wp:post_name>
		<wp:status><![CDATA[publish]]></wp:status>
		<wp:post_parent>0</wp:post_parent>
		<wp:menu_order>0</wp:menu_order>
		<wp:post_type><![CDATA[post]]></wp:post_type>
		<wp:post_password><![CDATA[]]></wp:post_password>
		<wp:is_sticky>0</wp:is_sticky>
		<category domain="post_tag" nicename="alts"><![CDATA[alts]]></category>
		<category domain="post_tag" nicename="role-playing"><![CDATA[role playing]]></category>
		<category domain="category" nicename="stuff"><![CDATA[Stuff]]></category>
		<category domain="post_tag" nicename="weird-in-a-cant-quite-help-myself-way"><![CDATA[weird in a can't quite help myself way]]></category>
		<wp:postmeta>
			<wp:meta_key><![CDATA[_edit_last]]></wp:meta_key>
			<wp:meta_value><![CDATA[2]]></wp:meta_value>
		</wp:postmeta>
		<wp:comment>
			<wp:comment_id>8</wp:comment_id>
			<wp:comment_author><![CDATA[SuperUser1]]></wp:comment_author>
			<wp:comment_author_email><![CDATA[superuser1@aol.com]]></wp:comment_author_email>
			<wp:comment_author_url>http://superuser1.blogspot.com</wp:comment_author_url>
			<wp:comment_author_IP><![CDATA[79.141.141.73]]></wp:comment_author_IP>
			<wp:comment_date><![CDATA[2010-07-20 12:08:08]]></wp:comment_date>
			<wp:comment_date_gmt><![CDATA[2010-07-20 12:08:08]]></wp:comment_date_gmt>
			<wp:comment_content><![CDATA[I do catch myself]]></wp:comment_content>
			<wp:comment_approved><![CDATA[1]]></wp:comment_approved>
			<wp:comment_type><![CDATA[]]></wp:comment_type>
			<wp:comment_parent>0</wp:comment_parent>
			<wp:comment_user_id>0</wp:comment_user_id>
		</wp:comment>
		<wp:comment>
			<wp:comment_id>9</wp:comment_id>
			<wp:comment_author><![CDATA[SuperUser2]]></wp:comment_author>
			<wp:comment_author_email><![CDATA[superuser2@gmail.com]]></wp:comment_author_email>
			<wp:comment_author_url>http://thewowstorm.wordpress.com</wp:comment_author_url>
			<wp:comment_author_IP><![CDATA[97.36.113.1]]></wp:comment_author_IP>
			<wp:comment_date><![CDATA[2010-07-20 13:09:25]]></wp:comment_date>
			<wp:comment_date_gmt><![CDATA[2010-07-20 13:09:25]]></wp:comment_date_gmt>
			<wp:comment_content><![CDATA[I think it us inherent in the game to start seeing your character as a personality]]></wp:comment_content>
			<wp:comment_approved><![CDATA[0]]></wp:comment_approved>
			<wp:comment_type><![CDATA[]]></wp:comment_type>
			<wp:comment_parent>0</wp:comment_parent>
			<wp:comment_user_id>0</wp:comment_user_id>
		</wp:comment>
		<wp:comment>
			<wp:comment_id>13</wp:comment_id>
			<wp:comment_author><![CDATA[Wednesday Reading &laquo; Cynwise&#039;s Battlefield Manual]]></wp:comment_author>
			<wp:comment_author_email><![CDATA[]]></wp:comment_author_email>
			<wp:comment_author_url>http://cynwise.wordpress.com/2010/07/21/wednesday-reading-8/</wp:comment_author_url>
			<wp:comment_author_IP><![CDATA[74.200.244.101]]></wp:comment_author_IP>
			<wp:comment_date><![CDATA[2010-07-21 14:02:08]]></wp:comment_date>
			<wp:comment_date_gmt><![CDATA[2010-07-21 14:02:08]]></wp:comment_date_gmt>
			<wp:comment_content><![CDATA[[...] I know I&#8217;m a bit loony with my attachment to my bankers.  I&#8217;m glad I&#8217;m not the only one. [...]]]></wp:comment_content>
			<wp:comment_approved><![CDATA[1]]></wp:comment_approved>
			<wp:comment_type><![CDATA[pingback]]></wp:comment_type>
			<wp:comment_parent>0</wp:comment_parent>
			<wp:comment_user_id>0</wp:comment_user_id>
		</wp:comment>
		<wp:comment>
			<wp:comment_id>14</wp:comment_id>
			<wp:comment_author><![CDATA[SuperUser3]]></wp:comment_author>
			<wp:comment_author_email><![CDATA[blablah@gmail.com]]></wp:comment_author_email>
			<wp:comment_author_url>http://realmenweardress.es</wp:comment_author_url>
			<wp:comment_author_IP><![CDATA[128.243.253.117]]></wp:comment_author_IP>
			<wp:comment_date><![CDATA[2010-08-18 15:19:14]]></wp:comment_date>
			<wp:comment_date_gmt><![CDATA[2010-08-18 15:19:14]]></wp:comment_date_gmt>
			<wp:comment_content><![CDATA[Looks like http://releases.rancher.com/os/latest is no longer hosted - installs using this 'base-url' are failing.

I switched to Github with success:

'''
set base-url https://github.com/rancher/os/releases/download/v1.1.1-rc1
'''

Thanks for the article!]]></wp:comment_content>
			<wp:comment_approved><![CDATA[1]]></wp:comment_approved>
			<wp:comment_type><![CDATA[]]></wp:comment_type>
			<wp:comment_parent>13</wp:comment_parent>
			<wp:comment_user_id>2</wp:comment_user_id>
		</wp:comment>
	</item>
	</channel>
</rss>
`

func TestMigrator_WaitStopsWhenClientGoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &Migrator{}
		require.True(t, m.setBusyIfFree("remark42"))

		ctx, cancel := context.WithCancel(context.Background())
		req := httptest.NewRequest(http.MethodGet, "/wait?site=remark42", http.NoBody).WithContext(ctx)
		done, answer := make(chan struct{}), httptest.NewRecorder()
		start := time.Now()
		go func() {
			m.waitCtrl(answer, req)
			close(done)
		}()

		time.Sleep(time.Second)
		cancel()
		<-done
		assert.Equal(t, time.Second, time.Since(start), "waiting ends when the client disconnects, not at the 15 minute timeout")
		assert.Empty(t, answer.Body.String(), "there is nobody to answer")
	})
}

func TestMigrator_ImportRefusesWhatWouldClearTheSite(t *testing.T) {
	commento, err := os.ReadFile("../../migrator/testdata/commento.json")
	require.NoError(t, err)
	tbl := []struct{ name, body, want string }{
		{name: "commento export as native", body: string(commento), want: "not a remark42 backup"},
		{name: "truncated first record", body: `{"version":1,"site":"remark42","users":[],"posts":[]}` + "\n" +
			`{"id":"c1","text":"cut of`, want: "damaged backup"},
		{name: "truncated later record", body: `{"version":1,"site":"remark42","users":[],"posts":[]}` + "\n" +
			`{"id":"c1","locator":{"site":"remark42","url":"https://radio-t.com/blah1"}}` + "\n" + `{"id":"c2","te`,
			want: "damaged backup"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			ts, srv := startupT(t)
			const postURL = "https://radio-t.com/blah-before-import"
			addComment(t, store.Comment{Text: "existing comment", Locator: store.Locator{SiteID: "remark42", URL: postURL}}, ts)

			body, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42", tt.body, adminPasswd)
			assert.Equal(t, http.StatusBadRequest, code, "refused before the import starts")
			assert.Contains(t, body, tt.want)
			assert.False(t, isBusy(srv.Migrator, "remark42"), "a refused import frees the site")
			res, code := get(t, ts.URL+"/api/v1/find?site=remark42&url="+postURL)
			require.Equal(t, http.StatusOK, code)
			assert.Contains(t, res, "existing comment", "the site keeps its comments")
		})
	}
}

func TestMigrator_ExportAndImportExcludeEachOther(t *testing.T) {
	ts, release := startupWithGatedImport(t)
	logs := captureLog(t)
	body := `{"version":1,"site":"remark42","users":[],"posts":[]}` + "\n" +
		`{"id":"c1","locator":{"site":"remark42","url":"https://radio-t.com/blah1"},"time":"2018-04-30T01:37:00Z"}`
	_, code := call(t, http.MethodPost, ts.URL+"/api/v1/admin/import?site=remark42", body, adminPasswd)
	require.Equal(t, http.StatusAccepted, code)

	res, code := call(t, http.MethodGet, ts.URL+"/api/v1/admin/export?site=remark42&mode=file", "", adminPasswd)
	assert.Equal(t, http.StatusConflict, code, "no export of a site an import is replacing")
	assert.Contains(t, res, "import or remap in progress")
	assert.Contains(t, logs.String(), " api.(*Migrator).exportCtrl]", "the line of the refusal is logged")
	release()
	waitForMigrationCompletion(t, ts)
	_, code = call(t, http.MethodGet, ts.URL+"/api/v1/admin/export?site=remark42&mode=file", "", adminPasswd)
	assert.Equal(t, http.StatusOK, code, "the export runs once the import ends")
}

func TestMigrator_StartExport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &Migrator{}
		require.True(t, m.setBusyIfFree("site1"), "an import of site1 starts")

		var exportStarted atomic.Bool
		var done func()
		var err error
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			done, err = m.StartExport(t.Context(), "site1")
			exportStarted.Store(true)
		}()
		synctest.Wait()
		assert.False(t, exportStarted.Load(), "the export waits for the import")

		other, err2 := m.StartExport(t.Context(), "site2")
		require.NoError(t, err2, "another site is not held up")
		other()

		m.clearBusy("site1")
		<-finished
		require.NoError(t, err)
		assert.False(t, m.setBusyIfFree("site1"), "no import starts while the export runs")
		done()
		done() // a second call changes nothing
		assert.True(t, m.setBusyIfFree("site1"), "the import starts once the export ends")

		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			synctest.Wait()
			cancel()
		}()
		_, err = m.StartExport(ctx, "site1")
		require.ErrorIs(t, err, context.Canceled, "a backup stopped while it waits returns")
	})
}

// an automatic backup and a request to /wait both wait for the import of the site, also for one that takes the site
// the moment the first ends, and go on as soon as the site is free
func TestMigrator_WaitersOfABusySite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &Migrator{}
		require.True(t, m.setBusyIfFree("site1"), "an import of site1 starts")
		start := time.Now()

		var backupAfter, waitAfter time.Duration
		answer := httptest.NewRecorder()
		var waiters sync.WaitGroup
		waiters.Go(func() {
			done, err := m.StartExport(t.Context(), "site1")
			backupAfter = time.Since(start)
			if assert.NoError(t, err) {
				done()
			}
		})
		waiters.Go(func() {
			m.waitCtrl(answer, httptest.NewRequest(http.MethodGet, "/wait?site=site1", http.NoBody))
			waitAfter = time.Since(start)
		})
		time.Sleep(1010 * time.Millisecond)
		assert.False(t, m.setBusyIfFree("site1"), "a second import is refused while the first runs")

		m.lock.Lock() // another import takes the site before anyone who waits for it can look
		close(m.busy["site1"])
		m.busy["site1"] = make(chan struct{})
		m.lock.Unlock()
		time.Sleep(1010 * time.Millisecond)
		assert.Zero(t, backupAfter, "the backup waits for the second import too")
		assert.Zero(t, waitAfter, "the request waits for the second import too")

		m.clearBusy("site1")
		waiters.Wait()
		assert.Equal(t, 2020*time.Millisecond, backupAfter, "the backup starts as the site gets free")
		assert.Equal(t, 2020*time.Millisecond, waitAfter, "the request is answered as the site gets free")
		assert.Equal(t, http.StatusOK, answer.Code)
		assert.JSONEq(t, `{"status":"completed","site_id":"site1"}`, answer.Body.String())
	})
}

// flushWatcher calls onFlush in place of dropping cached answers
type flushWatcher struct {
	LoadingCache
	onFlush func(cache.FlusherRequest)
}

func (f flushWatcher) Flush(req cache.FlusherRequest) { f.onFlush(req) }

// the cached answers of the site go once, before the log says how the import ended and before the site is free: who
// waits for either then reads what the import left
func TestMigrator_FlushesBeforeTheSiteIsFree(t *testing.T) {
	for _, tt := range []struct {
		name string
		work func() (int, error)
	}{
		{name: "completed", work: func() (int, error) { return 1, nil }},
		{name: "failed", work: func() (int, error) { return 0, errors.New("import broke off") }},
		{name: "panicked", work: func() (int, error) { panic("importer bug") }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, flushed, logs := &Migrator{}, 0, captureLog(t)
			m.Cache = flushWatcher{onFlush: func(req cache.FlusherRequest) {
				flushed++
				assert.Equal(t, cache.Flusher("site1").Scopes("site1"), req)
				assert.True(t, isBusy(m, "site1"), "the site is still taken while its cached answers are dropped")
				assert.NotContains(t, logs.String(), "import "+tt.name, "the end is logged after that")
			}}
			require.True(t, m.setBusyIfFree("site1"))
			m.runInBackground("import", "site1", tt.work)
			assert.Contains(t, logs.String(), "import "+tt.name)
			assert.Equal(t, 1, flushed)
			assert.False(t, isBusy(m, "site1"))
		})
	}
}
