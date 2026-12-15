package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-pkgz/jrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/internal/rpccall"
)

var _ Interface = (*RPC)(nil)

func TestRemote_Create(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.create","params":{"id":"123","pid":"","text":"msg","user":{"name":"","id":"","picture":"","admin":false},"locator":{"site":"site","url":"http://example.com/url"},"score":0,"vote":0,"time":"0001-01-01T00:00:00Z","pendingApproval":false},"id":1}`,
		`{"result":"12345","id":1}`)}

	res, err := c.Create(store.Comment{ID: "123", Locator: store.Locator{URL: "http://example.com/url", SiteID: "site"},
		Text: "msg"})
	assert.NoError(t, err)
	assert.Equal(t, "12345", res)
	t.Logf("%v %T", res, res)
}

func TestRemote_Get(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.get","params":{"locator":{"url":"http://example.com/url"},"comment_id":"site"},"id":1}`, `{"result":{"id":"123","pid":"","text":"msg","delete":true}}`)}

	req := GetRequest{Locator: store.Locator{URL: "http://example.com/url"}, CommentID: "site"}
	res, err := c.Get(req)
	assert.NoError(t, err)
	assert.Equal(t, store.Comment{ID: "123", Text: "msg", Deleted: true}, res)
	t.Logf("%v %T", res, res)
}

func TestRemote_GetWithErrorResult(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.get","params":{"locator":{"url":"http://example.com/url"},"comment_id":"site"},"id":1}`, `{"error":"failed"}`)}

	req := GetRequest{Locator: store.Locator{URL: "http://example.com/url"}, CommentID: "site"}
	_, err := c.Get(req)
	assert.EqualError(t, err, "failed")
}

func TestRemote_GetWithErrorDecode(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.get","params":{"locator":{"url":"http://example.com/url"},"comment_id":"site"},"id":1}`, ``)}

	req := GetRequest{Locator: store.Locator{URL: "http://example.com/url"}, CommentID: "site"}
	_, err := c.Get(req)
	assert.EqualError(t, err, "failed to decode response for store.get: EOF")
}

func TestRemote_GetWithErrorRemote(t *testing.T) {
	refusing := http.Client{Transport: &http.Transport{DialContext: func(_ context.Context, network, _ string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: network, Addr: &net.TCPAddr{IP: net.IPv4(10, 1, 2, 3), Port: 9191},
			Err: errors.New("connect: connection refused")}
	}}}
	c := RPC{Client: jrpc.Client{API: "http://comment-store.internal:9191/rpc", Client: refusing}}

	req := GetRequest{Locator: store.Locator{URL: "http://example.com/url"}, CommentID: "site"}
	_, err := c.Get(req)
	assert.EqualError(t, err, "remote call failed for store.get", "the address of the store is not in the error")
}

func TestRemote_FailedStatus(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		t.Logf("req: %s", string(body))
		w.WriteHeader(400)
	}))
	defer ts.Close()
	c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}

	req := GetRequest{Locator: store.Locator{URL: "http://example.com/url"}, CommentID: "site"}
	_, err := c.Get(req)
	assert.EqualError(t, err, "bad status 400 Bad Request for store.get")
}

func TestRemote_Update(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.update","params":{"id":"123","pid":"","text":"msg","user":{"name":"","id":"","picture":"","admin":false},"locator":{"site":"site123","url":"http://example.com/url"},"score":0,"vote":0,"time":"0001-01-01T00:00:00Z","pendingApproval":false},"id":1}`, `{}`)}

	err := c.Update(store.Comment{ID: "123", Locator: store.Locator{URL: "http://example.com/url", SiteID: "site123"},
		Text: "msg"})
	assert.NoError(t, err)
}

func TestRemote_Find(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.find","params":{"locator":{"url":"http://example.com/url"},"sort":"-time","since":"0001-01-01T00:00:00Z","limit":10},"id":1}`, `{"result":[{"text":"1"},{"text":"2"}]}`)}

	res, err := c.Find(FindRequest{Locator: store.Locator{URL: "http://example.com/url"}, Sort: "-time", Limit: 10})
	assert.NoError(t, err)
	assert.Equal(t, []store.Comment{{Text: "1"}, {Text: "2"}}, res)
}

func TestRemote_Info(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.info","params":{"locator":{"url":"http://example.com/url"},"limit":10,"skip":5,"ro_age":10},"id":1}`, `{"result":[{"url":"u1","count":22},{"url":"u2","count":33}]}`)}

	res, err := c.Info(InfoRequest{Locator: store.Locator{URL: "http://example.com/url"},
		Limit: 10, Skip: 5, ReadOnlyAge: 10})
	assert.NoError(t, err)
	assert.Equal(t, []store.PostInfo{{URL: "u1", Count: 22}, {URL: "u2", Count: 33}}, res)
}

func TestRemote_Flag(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.flag","params":{"flag":"verified","locator":{"url":"http://example.com/url"}},"id":1}`, `{"result":false}`)}

	res, err := c.Flag(FlagRequest{Locator: store.Locator{URL: "http://example.com/url"}, Flag: Verified})
	assert.NoError(t, err)
	assert.Equal(t, false, res)
}

func TestRemote_ListFlag(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.list_flags","params":{"flag":"blocked","locator":{"site":"site_id","url":""}},"id":1}`, `{"result":[{"ID":"id1"},{"ID":"id2"}]}`)}
	res, err := c.ListFlags(FlagRequest{Locator: store.Locator{SiteID: "site_id"}, Flag: Blocked})
	assert.NoError(t, err)
	require.Equal(t, 2, len(res))
	blockedUsers := make([]store.BlockedUser, 0, len(res))
	for _, v := range res {
		blockedUsers = append(blockedUsers, v.(store.BlockedUser))
	}
	assert.Equal(t, 2, len(blockedUsers))
	assert.Equal(t, []store.BlockedUser{{ID: "id1"}, {ID: "id2"}}, blockedUsers)
}

func TestRemote_ListFlagOfAnotherKind(t *testing.T) {
	tbl := []struct {
		name   string
		flag   Flag
		result string
		want   []any
		err    bool
	}{
		{name: "ids for blocked users", flag: Blocked, result: `["id1","id2"]`, err: true},
		{name: "records for verified users", flag: Verified, result: `[{"ID":"id1"}]`, err: true},
		{name: "ids for verified users", flag: Verified, result: `["id1","id2"]`, want: []any{"id1", "id2"}},
		{name: "empty list for blocked users", flag: Blocked, result: `[]`, want: []any{}},
		{name: "null for verified users", flag: Verified, result: `null`, want: []any{}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"result":`+tt.result+`,"id":1}`)
			}))
			defer ts.Close()
			c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}
			res, err := c.ListFlags(FlagRequest{Locator: store.Locator{SiteID: "site_id"}, Flag: tt.flag})
			if tt.err {
				require.Error(t, err, "a list of the wrong kind is an error, not entries of another type")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, res)
		})
	}
}

func TestRemote_UserDetail(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.user_detail","params":{"detail":"email","locator":{"url":"http://example.com/url"},"user_id":"username"},"id":1}`, `{"result":[{"user_id":"u1","email":"test_email@example.com"}]}`)}

	req := UserDetailRequest{Locator: store.Locator{URL: "http://example.com/url"}, UserID: "username", Detail: UserEmail}
	res, err := c.UserDetail(req)
	assert.NoError(t, err)
	assert.Equal(t, []UserDetailEntry{{UserID: "u1", Email: "test_email@example.com"}}, res)
	t.Logf("%v %T", res, res)
}

func TestRemote_UserDetailWithErrorResult(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.user_detail","params":{"detail":"email","locator":{"url":"http://example.com/url"},"user_id":"username","update":"new_value@example.com"},"id":1}`, `{"error":"failed"}`)}

	req := UserDetailRequest{Locator: store.Locator{URL: "http://example.com/url"}, UserID: "username", Detail: UserEmail, Update: "new_value@example.com"}
	_, err := c.UserDetail(req)
	assert.EqualError(t, err, "failed")
}

func TestRemote_Count(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.count","params":{"locator":{"url":"http://example.com/url"},"since":"0001-01-01T00:00:00Z"},"id":1}`, `{"result":11}`)}

	res, err := c.Count(FindRequest{Locator: store.Locator{URL: "http://example.com/url"}})
	assert.NoError(t, err)
	assert.Equal(t, 11, res)
}

// a remote store written after the bolt engine of v1.18.0 answers a lookup of a user's comments with a
// "no comments for user" error when the user has none. The client reads it as the empty list and zero the
// engines return now, for a user's lookup only, and passes every other error on
func TestRemote_UserWithoutComments(t *testing.T) {
	user := FindRequest{Locator: store.Locator{SiteID: "site"}, UserID: "u1"}
	post := FindRequest{Locator: store.Locator{SiteID: "site", URL: "http://example.com/url"}, UserID: "u1"}
	last := FindRequest{Locator: store.Locator{SiteID: "site"}}
	const noComments, noCommentsCount = "no comments for user u1 in store", "no comments for user u1 in store for site site"

	tbl := []struct {
		name    string
		req     FindRequest
		remote  string // the error the remote store answers find and count with
		wantErr string // empty when the answer is read as an empty result
	}{
		{name: "user without comments", req: user, remote: noComments},
		{name: "user without comments, the text of count", req: user, remote: noCommentsCount},
		{name: "user lookup failed", req: user, remote: `site "site" not found`, wantErr: `site "site" not found`},
		{name: "post lookup with the same text", req: post, remote: noComments, wantErr: noComments},
		{name: "site lookup with the same text", req: last, remote: noComments, wantErr: noComments},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(jrpc.Response{Error: tt.remote, ID: 1})
			}))
			defer ts.Close()
			c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}

			comments, err := c.Find(tt.req)
			count, countErr := c.Count(tt.req)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				require.EqualError(t, countErr, tt.wantErr)
				return
			}
			require.NoError(t, err, "no comments is not an error of find")
			assert.Equal(t, []store.Comment{}, comments, "an empty list, not nil")
			require.NoError(t, countErr, "no comments is not an error of count")
			assert.Zero(t, count)
		})
	}
}

func TestRemote_Delete(t *testing.T) {
	c := RPC{Client: rpcForTest(t, `{"method":"store.delete","params":{"locator":{"url":"http://example.com/url"},"del_mode":0},"id":1}`,
		`{}`)}

	err := c.Delete(DeleteRequest{Locator: store.Locator{URL: "http://example.com/url"}})
	assert.NoError(t, err)
}

func TestRemote_Close(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		assert.Contains(t, string(body), "{\"method\":\"store.close\",\"id\":")
		t.Logf("req: %s", string(body))
		_, _ = fmt.Fprint(w, "{}")
	}))
	defer ts.Close()
	c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}
	assert.NoError(t, c.Close())
	assert.NoError(t, c.Close(), "second call should not result in panic or errors")
}

func rpcForTest(t *testing.T, req, resp string) jrpc.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		assert.Equal(t, req, string(body))
		t.Logf("req: %s", string(body))
		_, _ = fmt.Fprint(w, resp)
	}))
	t.Cleanup(srv.Close)
	return jrpc.Client{API: srv.URL, Client: http.Client{}}
}

// a remote engine written in Go answers with null for a nil slice, as the memory_store example does for a
// site without user details: a list call reads that as empty, a call that has to return a value fails
func TestRemote_NullResult(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID uint64 `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		_, _ = fmt.Fprintf(w, `{"result":null,"id":%d}`, req.ID)
	}))
	defer ts.Close()
	c := RPC{Client: jrpc.Client{API: ts.URL, Client: http.Client{}}}
	loc := store.Locator{SiteID: "site", URL: "http://example.com/url"}

	details, err := c.UserDetail(UserDetailRequest{Locator: loc, UserID: "all", Detail: AllUserDetails})
	require.NoError(t, err)
	assert.Empty(t, details)

	comments, err := c.Find(FindRequest{Locator: loc})
	require.NoError(t, err)
	assert.Empty(t, comments)

	info, err := c.Info(InfoRequest{Locator: loc})
	require.NoError(t, err)
	assert.Empty(t, info)

	flags, err := c.ListFlags(FlagRequest{Flag: Blocked, Locator: loc})
	require.NoError(t, err)
	assert.Empty(t, flags)

	_, err = c.Flag(FlagRequest{Flag: ReadOnly, Locator: loc})
	require.ErrorIs(t, err, rpccall.ErrNoResult)

	_, err = c.Count(FindRequest{Locator: loc})
	require.ErrorIs(t, err, rpccall.ErrNoResult)

	_, err = c.Get(GetRequest{Locator: loc, CommentID: "id"})
	require.ErrorIs(t, err, rpccall.ErrNoResult, "no comment is not an empty comment")

	_, err = c.Create(store.Comment{Locator: loc})
	require.ErrorIs(t, err, rpccall.ErrNoResult, "no ID is not a created comment")
}
