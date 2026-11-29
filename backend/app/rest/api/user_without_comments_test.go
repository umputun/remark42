package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-pkgz/jrpc"
	"github.com/stretchr/testify/assert"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/engine"
)

// userLookupStore answers the lookups of a user's comments, the list and the count, from lookups and passes
// every other call on to the wrapped engine
type userLookupStore struct {
	engine.Interface
	lookups interface {
		Find(req engine.FindRequest) ([]store.Comment, error)
		Count(req engine.FindRequest) (int, error)
	}
}

func (s userLookupStore) Find(req engine.FindRequest) ([]store.Comment, error) {
	if req.Locator.URL == "" && req.UserID != "" {
		return s.lookups.Find(req)
	}
	return s.Interface.Find(req)
}

func (s userLookupStore) Count(req engine.FindRequest) (int, error) {
	if req.Locator.URL == "" && req.UserID != "" {
		return s.lookups.Count(req)
	}
	return s.Interface.Count(req)
}

// nullUserLookups answers as a remote store written in Go does for a user without comments when it keeps
// no list for the user: with a nil list, which the rpc client receives as null, and zero. A site other than
// remark42 is left to the wrapped engine
type nullUserLookups struct{ engine.Interface }

func (n nullUserLookups) Find(req engine.FindRequest) ([]store.Comment, error) {
	if req.Locator.SiteID != "remark42" {
		return n.Interface.Find(req)
	}
	return nil, nil
}

func (n nullUserLookups) Count(req engine.FindRequest) (int, error) {
	if req.Locator.SiteID != "remark42" {
		return n.Interface.Count(req)
	}
	return 0, nil
}

// legacyUserLookups returns an rpc client of a remote store which answers the lookups of a user's comments as
// the bolt engine of v1.18.0 did, and as remote stores written after it do: with a "no comments for user"
// error for the site remark42, and with the error of an unknown site for any other
func legacyUserLookups(t *testing.T) *engine.RPC {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := struct {
			Method string             `json:"method"`
			Params engine.FindRequest `json:"params"`
		}{}
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		userID, siteID := call.Params.UserID, call.Params.Locator.SiteID
		resp := jrpc.Response{ID: 1}
		switch {
		case siteID != "remark42":
			resp.Error = fmt.Sprintf("site %q not found", siteID)
		case call.Method == "store.find":
			resp.Error = fmt.Sprintf("no comments for user %s in store", userID)
		case call.Method == "store.count":
			resp.Error = fmt.Sprintf("no comments for user %s in store for %s site", userID, siteID)
		default:
			resp.Error = "unexpected call " + call.Method
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	transport := &http.Transport{}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		ts.Close()
	})
	return &engine.RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{Transport: transport, Timeout: waitTimeout}}}
}

// a user with no comments gets the same answers from every endpoint that reads the user's comments, whatever
// way the store reports it: bolt and stores like it with an empty list and zero, a store keeping no list with
// null, and a remote store written after the bolt engine of v1.18.0 with an error the rpc client translates
func TestRest_UserWithoutComments(t *testing.T) {
	const export = `{"info": {"name":"developer one","id":"provider1_dev","picture":"http://example.com/pic.png",` +
		`"ip":"127.0.0.1","admin":false,"site_id":"remark42"}, "comments":[]}`

	tbl := []struct {
		name string
		hook func(t *testing.T, srv *Rest)
	}{
		{name: "bolt", hook: func(*testing.T, *Rest) {}},
		{name: "store answering with null", hook: func(_ *testing.T, srv *Rest) {
			bolt := srv.DataService.Engine
			srv.DataService.Engine = userLookupStore{Interface: bolt, lookups: nullUserLookups{Interface: bolt}}
		}},
		{name: "remote store answering with an error", hook: func(t *testing.T, srv *Rest) {
			srv.DataService.Engine = userLookupStore{Interface: srv.DataService.Engine, lookups: legacyUserLookups(t)}
		}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			ts, _ := startupT(t, func(srv *Rest) { tt.hook(t, srv) })

			body, code := get(t, ts.URL+"/api/v1/comments?site=remark42&user=nobody")
			assert.Equal(t, http.StatusOK, code, "the user's comments")
			assert.Equal(t, `{"comments":[],"count":0}`+"\n", body, "the user's comments")

			code, exported := getUserAllDataBody(t, ts.URL)
			assert.Equal(t, http.StatusOK, code, "the user's data export")
			assert.Equal(t, export, string(exported), "the user's data export")

			body, code = call(t, http.MethodGet, ts.URL+"/api/v1/admin/user/nobody?site=remark42", "", adminPasswd)
			assert.Equal(t, http.StatusBadRequest, code, "the user's info for an admin needs a comment")
			assert.Equal(t, `{"code":0,"details":"can't get user info","error":"no comments for user nobody"}`+"\n", body,
				"the user's info for an admin needs a comment")

			body, code = call(t, http.MethodDelete, ts.URL+"/api/v1/admin/user/nobody?site=remark42", "", adminPasswd)
			assert.Equal(t, http.StatusOK, code, "the user's deletion")
			assert.Equal(t, `{"site_id":"remark42","user_id":"nobody"}`+"\n", body, "the user's deletion")

			body, code = get(t, ts.URL+"/api/v1/comments?site=bad&user=nobody")
			assert.Equal(t, http.StatusBadRequest, code, "an unknown site is still an error")
			assert.Equal(t, `{"code":1,"details":"can't get comment by user id","error":"site \"bad\" not found"}`+"\n", body,
				"an unknown site is still an error")
		})
	}
}
