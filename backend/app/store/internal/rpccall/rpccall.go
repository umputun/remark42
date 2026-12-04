// Package rpccall decodes the results of calls to a remote store, for the remote engine, admin and image stores
package rpccall

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/go-pkgz/jrpc"
)

// Caller makes a call to a remote store
type Caller interface {
	Call(method string, args ...any) (*jrpc.Response, error)
}

// ErrNoResult is the error of a call that has to return a value and got null or no result from the remote
var ErrNoResult = errors.New("remote store returned no result")

// ListJSON returns the json of a call that returns a list. A remote written in Go answers with null for a nil
// slice, which leaves Result unset; it is read as null here and unmarshals to an empty list
func ListJSON(resp *jrpc.Response) []byte {
	if resp == nil || resp.Result == nil {
		return []byte("null")
	}
	return *resp.Result
}

// Value makes a remote call that has to return a value and decodes its result into T
func Value[T any](c Caller, method string, args ...any) (res T, err error) {
	resp, err := c.Call(method, args...)
	if err != nil {
		return res, err
	}
	if resp == nil || resp.Result == nil {
		return res, fmt.Errorf("%w for %s", ErrNoResult, method) // the method names the store: admin., image. or store.
	}
	err = json.Unmarshal(*resp.Result, &res)
	return res, err
}

// List makes a remote call that returns a list and decodes its result, null included, into []T
func List[T any](c Caller, method string, args ...any) (res []T, err error) {
	resp, err := c.Call(method, args...)
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal(ListJSON(resp), &res)
	return res, err
}
