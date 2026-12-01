package image

import (
	"context"
	"encoding/base64"
	"io"
	"strings"
	"time"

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

// Save saves image with given id to staging.
func (r *RPC) Save(id string, img []byte) error {
	_, err := r.Call("image.save_with_id", id, img)
	return err
}

// ResetCleanupTimer resets cleanup timer for the image
func (r *RPC) ResetCleanupTimer(id string) error {
	_, err := r.Call("image.reset_cleanup_timer", id)
	return err
}

// Load image with given id
func (r *RPC) Load(id string) ([]byte, error) {
	rawImg, err := rpccall.Value[string](r, "image.load", id)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(base64.NewDecoder(base64.StdEncoding, strings.NewReader(rawImg)))
}

// Delete image from storage
func (r *RPC) Delete(id string) error {
	_, err := r.Call("image.delete", id)
	return err
}

// Commit file stored in staging location by moving it to permanent location
func (r *RPC) Commit(id string) error {
	_, err := r.Call("image.commit", id)
	return err
}

// Cleanup runs scan of staging and removes old files based on ttl
func (r *RPC) Cleanup(_ context.Context, ttl time.Duration) error {
	_, err := r.Call("image.cleanup", ttl)
	return err
}

// Info returns meta information about storage
func (r *RPC) Info() (StoreInfo, error) {
	info, err := rpccall.Value[StoreInfo](r, "image.info")
	if err != nil {
		return StoreInfo{}, err // no part of a result that failed to decode
	}
	return info, nil
}
