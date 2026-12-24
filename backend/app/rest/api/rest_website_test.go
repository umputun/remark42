package api

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/engine"
)

const (
	websiteURL    = "/api/v1/website?site=remark42"
	devWebsiteURL = websiteURL + "&user=provider1_dev"
)

func TestRest_WebsiteOfCurrentUser(t *testing.T) {
	ts, _ := startupT(t)

	// what is set is what anyone reads, without signing in
	body, code := call(t, http.MethodPut, ts.URL+websiteURL, `{"website":"dev.example.com/blog"}`, devToken)
	require.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{"website":"https://dev.example.com/blog"}`, body)
	body, code = get(t, ts.URL+devWebsiteURL)
	require.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{"website":"https://dev.example.com/blog"}`, body)

	refused := []struct {
		name, body, cred string
		code             int
	}{
		{name: "not signed in", body: `{"website":"https://other.example.com"}`, code: http.StatusUnauthorized},
		{name: "anonymous user", body: `{"website":"https://other.example.com"}`, cred: anonToken, code: http.StatusForbidden},
		{name: "script", body: `{"website":"javascript:alert(1)"}`, cred: devToken, code: http.StatusBadRequest},
		{name: "ip in a form browsers read", body: `{"website":"http://0x7f.0.0.1"}`, cred: devToken, code: http.StatusBadRequest},
		{name: "not json", body: `not json`, cred: devToken, code: http.StatusBadRequest},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			res, status := call(t, http.MethodPut, ts.URL+websiteURL, tt.body, tt.cred)
			assert.Equal(t, tt.code, status, res)
			res, status = get(t, ts.URL+devWebsiteURL)
			require.Equal(t, http.StatusOK, status, res)
			assert.JSONEq(t, `{"website":"https://dev.example.com/blog"}`, res, "the stored website stays")
		})
	}
	body, code = get(t, ts.URL+websiteURL+"&user=anonymous_test_user")
	require.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{"website":""}`, body, "nothing stored for the anonymous user")

	// an empty value removes it
	body, code = call(t, http.MethodPut, ts.URL+websiteURL, `{"website":" "}`, devToken)
	require.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{"website":""}`, body)
	body, code = get(t, ts.URL+devWebsiteURL)
	require.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{"website":""}`, body)
}

// the lookup is open to everyone, so its answer must not tell an id that exists from one that doesn't
func TestRest_WebsiteLookupTellsNoUsersApart(t *testing.T) {
	ts, srv := startupT(t)
	loc := store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah"}
	for _, id := range []string{"nosite", "blocked"} {
		_, err := srv.DataService.Create(store.Comment{Text: "hello", Locator: loc, User: store.User{ID: id, Name: id}})
		require.NoError(t, err)
	}
	_, err := srv.DataService.SetUserWebsite("remark42", "blocked", "https://blocked.example.com")
	require.NoError(t, err)

	body, code := get(t, ts.URL+websiteURL+"&user=blocked")
	require.Equal(t, http.StatusOK, code, body)
	require.JSONEq(t, `{"website":"https://blocked.example.com"}`, body, "shown before the block")
	require.NoError(t, srv.DataService.SetBlock("remark42", "blocked", true, time.Hour))

	for _, id := range []string{"nobody", "nosite", "blocked"} {
		body, code = get(t, ts.URL+websiteURL+"&user="+id)
		assert.Equal(t, http.StatusOK, code, id)
		assert.Equal(t, `{"website":""}`+"\n", body, id)
	}

	require.NoError(t, srv.DataService.SetBlock("remark42", "blocked", false, 0))
	body, _ = get(t, ts.URL+websiteURL+"&user=blocked")
	assert.JSONEq(t, `{"website":"https://blocked.example.com"}`, body, "back once the block is lifted")

	body, code = get(t, ts.URL+"/api/v1/website?site=bad&user=nosite")
	assert.Equal(t, http.StatusBadRequest, code, body)
	body, code = get(t, ts.URL+websiteURL)
	assert.Equal(t, http.StatusBadRequest, code, body)
}

// a user's website is answered by its own lookup alone: no comment and no user record carries it
func TestRest_WebsiteNotInCommentResponses(t *testing.T) {
	ts, _ := startupT(t)
	body, code := call(t, http.MethodPut, ts.URL+websiteURL, `{"website":"https://dev.example.com"}`, devToken)
	require.Equal(t, http.StatusOK, code, body)

	created, code := call(t, http.MethodPost, ts.URL+"/api/v1/comment?site=remark42",
		`{"text":"hello","locator":{"url":"https://radio-t.com/blah","site":"remark42"}}`, devToken)
	require.Equal(t, http.StatusCreated, code, created)
	id := addComment(t, store.Comment{Text: "hello again", Locator: store.Locator{SiteID: "remark42", URL: "https://radio-t.com/blah"}}, ts)

	responses := map[string]string{"created comment": created}
	for _, path := range []string{
		"/find?site=remark42&url=https://radio-t.com/blah&format=plain",
		"/find?site=remark42&url=https://radio-t.com/blah&format=tree",
		"/id/" + id + "?site=remark42&url=https://radio-t.com/blah",
		"/comments?site=remark42&user=provider1_dev",
		"/last/10?site=remark42",
		"/rss/post?site=remark42&url=https://radio-t.com/blah",
		"/user?site=remark42",
	} {
		for who, cred := range map[string]string{"visitor": "", "author": devToken, "admin": adminUmputunToken} {
			if cred == "" && path == "/user?site=remark42" {
				continue
			}
			res, status := call(t, http.MethodGet, ts.URL+"/api/v1"+path, "", cred)
			require.Equal(t, http.StatusOK, status, "%s %s: %s", who, path, res)
			responses[who+" "+path] = res
		}
	}
	for name, res := range responses {
		assert.NotContains(t, res, "website", name)
		assert.NotContains(t, res, "dev.example.com", name)
	}
	assert.Contains(t, responses["visitor /comments?site=remark42&user=provider1_dev"], "hello again")
}

func TestRest_AdminRemovesWebsite(t *testing.T) {
	ts, srv := startupT(t)
	_, err := srv.DataService.SetUserWebsite("remark42", "provider1_dev", "https://dev.example.com")
	require.NoError(t, err)
	adminURL := ts.URL + "/api/v1/admin/website/provider1_dev?site=remark42"

	_, code := call(t, http.MethodDelete, adminURL, "", devToken)
	assert.Equal(t, http.StatusForbidden, code, "regular user refused")
	body, code := get(t, ts.URL+devWebsiteURL)
	require.Equal(t, http.StatusOK, code, body)
	require.JSONEq(t, `{"website":"https://dev.example.com"}`, body)

	body, code = callAdminOnly(t, http.MethodDelete, adminURL, adminUmputunToken)
	require.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{"user_id":"provider1_dev","site_id":"remark42","deleted":true}`, body)
	body, code = get(t, ts.URL+devWebsiteURL)
	require.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{"website":""}`, body)

	// a user without a website is no error, so a removal repeated from another tab succeeds
	body, code = call(t, http.MethodDelete, adminURL, "", adminUmputunToken)
	assert.Equal(t, http.StatusOK, code, body)
}

// the widget tells the user to correct the address on a 400, so a store that fails must not answer with one
func TestRest_WebsiteStoreFailure(t *testing.T) {
	ts, srv := startupT(t)
	srv.privRest.dataService = failingWebsiteStore{privStore: srv.privRest.dataService}

	body, code := call(t, http.MethodPut, ts.URL+websiteURL, `{"website":"https://dev.example.com"}`, devToken)
	assert.Equal(t, http.StatusInternalServerError, code, body)
	assert.Contains(t, body, "can't set website")

	body, code = call(t, http.MethodPut, ts.URL+websiteURL, `{"website":""}`, devToken)
	assert.Equal(t, http.StatusInternalServerError, code, body)
	assert.Contains(t, body, "can't delete website")
}

// failingWebsiteStore is a store unable to save or delete a website
type failingWebsiteStore struct{ privStore }

func (failingWebsiteStore) SetUserWebsite(string, string, string) (string, error) {
	return "", errors.New("store failed")
}

func (failingWebsiteStore) DeleteUserDetail(string, string, engine.UserDetail) error {
	return errors.New("store failed")
}
