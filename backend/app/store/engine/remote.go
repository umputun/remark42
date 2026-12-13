package engine

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/go-pkgz/jrpc"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/internal/rpccall"
)

// RPC implements remote engine and delegates all Calls to remote http server
type RPC struct {
	jrpc.Client
}

// Call makes the remote call, see store.HideRemoteAddress about its errors
func (r *RPC) Call(method string, args ...any) (*jrpc.Response, error) {
	resp, err := r.Client.Call(method, args...)
	return resp, store.HideRemoteAddress(method, err)
}

// Create comment and return ID
func (r *RPC) Create(comment store.Comment) (commentID string, err error) {
	return rpccall.Value[string](r, "store.create", comment)
}

// Get comment by ID
func (r *RPC) Get(req GetRequest) (comment store.Comment, err error) {
	return rpccall.Value[store.Comment](r, "store.get", req)
}

// Update comment, mutable parts only
func (r *RPC) Update(comment store.Comment) error {
	_, err := r.Call("store.update", comment)
	return err
}

// Find comments for locator
func (r *RPC) Find(req FindRequest) (comments []store.Comment, err error) {
	if comments, err = rpccall.List[store.Comment](r, "store.find", req); isNoUserComments(req, err) {
		return []store.Comment{}, nil
	}
	return comments, err
}

// Info returns post(s) meta info
func (r *RPC) Info(req InfoRequest) (info []store.PostInfo, err error) {
	return rpccall.List[store.PostInfo](r, "store.info", req)
}

// Flag sets and gets flags
func (r *RPC) Flag(req FlagRequest) (status bool, err error) {
	return rpccall.Value[bool](r, "store.flag", req)
}

// ListFlags get list of flagged keys, like blocked & verified user
func (r *RPC) ListFlags(req FlagRequest) ([]any, error) {
	resp, err := r.Call("store.list_flags", req)
	if err != nil {
		return nil, err
	}
	// blocked users come as records, verified users as ids; no other flag is listable
	var list []any
	switch req.Flag {
	case Blocked:
		list, err = unmarshalList[store.BlockedUser](rpccall.ListJSON(resp))
	case Verified:
		list, err = unmarshalList[string](rpccall.ListJSON(resp))
	default:
		return nil, fmt.Errorf("flag %s not listable", req.Flag)
	}
	if err != nil {
		return nil, fmt.Errorf("can't decode the list of flag %s: %w", req.Flag, err)
	}
	return list, nil
}

// UserDetail sets or gets single detail value, or gets all details for requested site.
// UserDetail returns list even for single entry request is a compromise in order to have both single detail getting and setting
// and all site's details listing under the same function (and not to extend interface by two separate functions).
func (r *RPC) UserDetail(req UserDetailRequest) (result []UserDetailEntry, err error) {
	return rpccall.List[UserDetailEntry](r, "store.user_detail", req)
}

// Count gets comments count by user or site
func (r *RPC) Count(req FindRequest) (count int, err error) {
	if count, err = rpccall.Value[int](r, "store.count", req); isNoUserComments(req, err) {
		return 0, nil
	}
	return count, err
}

// Delete post(s), user, comment, user details, or everything
func (r *RPC) Delete(req DeleteRequest) error {
	_, err := r.Call("store.delete", req)
	return err
}

// Close storage engine
func (r *RPC) Close() error {
	_, err := r.Call("store.close")
	r.Client.Client.CloseIdleConnections()
	return err
}

// isNoUserComments reports whether err is how a remote store says that the user has no comments: stores
// written after the bolt engine of v1.18.0 and earlier answer a lookup of a user's comments with a
// "no comments for user" error. Find and Count read it as the empty list and zero the Interface asks for.
// The same text in the error of any other lookup stays an error.
func isNoUserComments(req FindRequest, err error) bool {
	userLookup := req.Locator.URL == "" && req.UserID != ""
	return userLookup && err != nil && strings.Contains(err.Error(), "no comments for user")
}

// unmarshalList decodes a json list of T into a list of any
func unmarshalList[T any](data []byte) ([]any, error) {
	var items []T
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, err
	}
	list := make([]any, 0, len(items))
	for _, item := range items {
		list = append(list, item)
	}
	return list, nil
}
