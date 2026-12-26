/*
 * Copyright 2020 Umputun. All rights reserved.
 * Use of this source code is governed by a MIT-style
 * license that can be found in the LICENSE file.
 */

package accessor

import (
	"context"
	"encoding/base64"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// gopher png for test, from https://golang.org/src/image/png/example_test.go
const rawGopher = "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"

func gopherPNG() io.Reader {
	return base64.NewDecoder(base64.StdEncoding, strings.NewReader(rawGopher))
}

func TestMemImage_LoadAfterSave(t *testing.T) {
	svc := NewMemImageStore()
	gopher, err := io.ReadAll(gopherPNG())
	assert.NoError(t, err)

	img, err := svc.Load("test_id")
	assert.EqualError(t, err, "image test_id not found")
	assert.Empty(t, img)

	id := "test_img"
	err = svc.Save(id, gopher)
	assert.NoError(t, err)

	img, err = svc.Load(id)
	assert.NoError(t, err)
	assert.Equal(t, gopher, img)

	err = svc.ResetCleanupTimer(id)
	assert.NoError(t, err)

	err = svc.Commit(id)
	assert.NoError(t, err)

	err = svc.Cleanup(context.TODO(), 0)
	assert.NoError(t, err)

	img, err = svc.Load(id)
	assert.NoError(t, err)
	assert.Equal(t, gopher, img)
}

func TestMemImage_LoadAfterDelete(t *testing.T) {
	svc := NewMemImageStore()
	gopher, err := io.ReadAll(gopherPNG())
	assert.NoError(t, err)

	id := "test_img"
	err = svc.Save(id, gopher)
	assert.NoError(t, err)

	err = svc.Delete(id)
	assert.NoError(t, err)

	img, err := svc.Load(id)
	assert.EqualError(t, err, "image test_img not found")
	assert.Empty(t, img)

	err = svc.ResetCleanupTimer(id)
	assert.EqualError(t, err, "image test_img not found")
}

func TestMemImage_CommitFail(t *testing.T) {
	svc := NewMemImageStore()
	err := svc.Commit("test_id")
	assert.EqualError(t, err, "failed to commit test_id, not found in staging")
}

func TestMemImage_Cleanup(t *testing.T) {
	svc := NewMemImageStore()
	err := svc.Cleanup(context.TODO(), time.Minute)
	assert.NoError(t, err)
}

// whichever of the two comes first, the picture is gone after both
func TestMemImage_CommitWithDelete(t *testing.T) {
	for range 5000 {
		svc := NewMemImageStore()
		assert.NoError(t, svc.Save("test_img", []byte("img")))

		var wg sync.WaitGroup
		wg.Go(func() { _ = svc.Commit("test_img") }) // fails if the picture is deleted first
		wg.Go(func() { assert.NoError(t, svc.Delete("test_img")) })
		wg.Wait()

		if _, err := svc.Load("test_img"); !assert.EqualError(t, err, "image test_img not found", "a deleted picture is back") {
			return
		}
	}
}

// a cleanup that comes first removes the picture and the reset fails, one that comes second keeps it
func TestMemImage_CleanupWithReset(t *testing.T) {
	for range 5000 {
		svc := NewMemImageStore()
		assert.NoError(t, svc.Save("test_img", []byte("img")))
		svc.insertTime["test_img"] = time.Now().Add(-2 * time.Hour)

		var resetErr error
		var wg sync.WaitGroup
		wg.Go(func() { assert.NoError(t, svc.Cleanup(context.Background(), time.Hour)) })
		wg.Go(func() { resetErr = svc.ResetCleanupTimer("test_img") })
		wg.Wait()

		if _, err := svc.Load("test_img"); !assert.Equal(t, resetErr == nil, err == nil, "a picture whose timer was reset is kept") {
			return
		}
	}
}

func TestMemImage_Info(t *testing.T) {
	svc := NewMemImageStore()
	gopher, err := io.ReadAll(gopherPNG())
	assert.NoError(t, err)

	// get info on empty storage, should be zero
	info, err := svc.Info()
	assert.NoError(t, err)
	assert.True(t, info.FirstStagingImageTS.IsZero())

	// save image
	err = svc.Save("test_img", gopher)
	assert.NoError(t, err)

	// get info after saving, should be non-zero
	info, err = svc.Info()
	assert.NoError(t, err)
	assert.False(t, info.FirstStagingImageTS.IsZero())
}
