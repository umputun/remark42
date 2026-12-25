package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
	"github.com/umputun/remark42/backend/app/store/image"
)

func TestService_deleteImagesOnCommentDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mockStore := image.StoreMock{
			DeleteFunc:            func(string) error { return nil },
			CommitFunc:            func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		imgSvc := image.NewService(&mockStore,
			image.ServiceParams{
				EditDuration: 50 * time.Millisecond,
				ImageAPI:     "/images/dev/",
				ProxyAPI:     "/non_existent",
			})
		defer imgSvc.Close(context.TODO())

		// two comments for https://radio-t.com
		eng := prepStoreEngine(t)
		b := DataStore{Engine: eng, EditDuration: 50 * time.Millisecond,
			AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

		c := store.Comment{
			ID:        "id-22",
			Text:      `some text <img src="/images/dev/pic1.png"/> xx <img src="/images/dev/pic2.png"/>`,
			Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
			Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:      store.User{ID: "dev", Name: "user name"}, // the author of the dev/ uploads
		}
		_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
		assert.NoError(t, err)
		b.submitImages(c)
		// reply to the first comment with one new image and one existing one
		c = store.Comment{
			ID:       "id-23",
			ParentID: "id-22",
			Text:     `some text <img src="/images/dev/pic2.png"/> xx <img src="/images/dev/pic3.png"/>`,
			Locator:  store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:     store.User{ID: "dev", Name: "user name"},
		}
		_, err = b.Engine.Create(c) // create directly with engine, doesn't call submitImages
		assert.NoError(t, err)
		b.submitImages(c)

		// verify that images are in staging store
		assert.Equal(t, 4, len(mockStore.ResetCleanupTimerCalls()))
		assert.Equal(t, "dev/pic1.png", mockStore.ResetCleanupTimerCalls()[0].ID)
		assert.Equal(t, "dev/pic2.png", mockStore.ResetCleanupTimerCalls()[1].ID)
		assert.Equal(t, "dev/pic2.png", mockStore.ResetCleanupTimerCalls()[2].ID)
		assert.Equal(t, "dev/pic3.png", mockStore.ResetCleanupTimerCalls()[3].ID)
		time.Sleep(b.EditDuration + 100*time.Millisecond)
		// verify that they got into the main store
		assert.Equal(t, 4, len(mockStore.CommitCalls()))
		assert.Equal(t, "dev/pic1.png", mockStore.CommitCalls()[0].ID)
		assert.Equal(t, "dev/pic2.png", mockStore.CommitCalls()[1].ID)
		assert.Equal(t, "dev/pic2.png", mockStore.CommitCalls()[2].ID)
		assert.Equal(t, "dev/pic3.png", mockStore.CommitCalls()[3].ID)

		// delete the first comment
		err = b.Delete(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "id-22", store.SoftDelete)
		assert.NoError(t, err)
		// verify that images are deleted from the main store
		assert.Equal(t, 1, len(mockStore.DeleteCalls()))
		assert.Equal(t, "dev/pic1.png", mockStore.DeleteCalls()[0].ID)

		// delete the second comment
		err = b.Delete(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "id-23", store.SoftDelete)
		assert.NoError(t, err)
		// verify that images are deleted from the main store
		assert.Equal(t, 3, len(mockStore.DeleteCalls()))
		assert.Equal(t, "dev/pic2.png", mockStore.DeleteCalls()[1].ID)
		assert.Equal(t, "dev/pic3.png", mockStore.DeleteCalls()[2].ID)
	})
}

// deleting a comment, by an admin or by its author, removes only the pictures its author uploaded
func TestService_DeleteCommentPictures(t *testing.T) {
	proxied := `<img src="/non_existent?src=` + base64.URLEncoding.EncodeToString([]byte("https://example.com/cat.png")) + `"/>`
	prep := func(t *testing.T) (*DataStore, *image.StoreMock) {
		mockStore := &image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil }}
		imgSvc := image.NewService(mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
		t.Cleanup(func() { imgSvc.Close(context.TODO()) })
		eng := prepStoreEngine(t)
		b := &DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}
		for _, c := range []store.Comment{
			// user1 shows their own upload, user2's upload and a cached external image
			{ID: "u1-a", Text: `<img src="/images/user1/own.png"/> <img src="/images/user2/up.png"/> ` + proxied,
				Locator: store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}, User: store.User{ID: "user1"},
				Timestamp: time.Now()},
			{ID: "u2-b", Text: `<img src="/images/user2/up.png"/>`,
				Locator: store.Locator{URL: "https://radio-t.com/b", SiteID: "radio-t"}, User: store.User{ID: "user2"},
				Timestamp: time.Now().Add(time.Second)},
		} {
			_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
			require.NoError(t, err)
		}
		return b, mockStore
	}

	for _, mode := range []store.DeleteMode{store.HardDelete, store.SoftDelete} {
		t.Run(fmt.Sprintf("admin delete, mode %d", mode), func(t *testing.T) {
			b, mockStore := prep(t)
			require.NoError(t, b.Delete(store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}, "u1-a", mode))
			// user2's upload and the cached external image stay although only the deleted comment shows them on page a
			assert.Equal(t, []string{"user1/own.png"}, deletedImages(mockStore))
			c, err := b.Engine.Get(engine.GetRequest{Locator: store.Locator{URL: "https://radio-t.com/b", SiteID: "radio-t"}, CommentID: "u2-b"})
			require.NoError(t, err)
			assert.Contains(t, c.Text, "/images/user2/up.png", "user2's comment untouched")
		})
	}

	t.Run("user's own delete", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}, "u1-a", EditRequest{Delete: true})
		require.NoError(t, err)
		// user2's upload and the cached external image stay, as on an admin delete
		assert.Equal(t, []string{"user1/own.png"}, deletedImages(mockStore))
	})
}

// editing a picture out of a comment removes it only when its author uploaded it and no other comment on the page shows it
func TestService_EditCommentPictures(t *testing.T) {
	pic := func(id string) string { return `<img src="/images/` + id + `"/>` }
	proxied := `<img src="/non_existent?src=` + base64.URLEncoding.EncodeToString([]byte("https://example.com/cat.png")) + `"/>`
	allPics := pic("user1/own.png") + pic("user1/kept.png") + pic("user1/reused.png") + pic("user2/up.png") + proxied
	locator := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
	prep := func(t *testing.T) (*DataStore, *image.StoreMock) {
		mockStore := &image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil }}
		imgSvc := image.NewService(mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
		t.Cleanup(func() { imgSvc.Close(context.TODO()) })
		eng := prepStoreEngine(t)
		b := &DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}
		now := time.Now()
		for _, c := range []store.Comment{
			{ID: "u1-a", Text: allPics, Locator: locator, User: store.User{ID: "user1"}, Timestamp: now},
			// user2 shows user1's upload on the same page
			{ID: "u2-a", Text: pic("user1/reused.png"), Locator: locator, User: store.User{ID: "user2"}, Timestamp: now.Add(time.Second)},
			// past the edit window
			{ID: "u1-old", Text: pic("user1/old.png"), Locator: locator, User: store.User{ID: "user1"}, Timestamp: now.Add(-2 * time.Hour)},
		} {
			_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
			require.NoError(t, err)
		}
		return b, mockStore
	}

	t.Run("pictures edited out", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(locator, "u1-a", EditRequest{Text: pic("user1/kept.png")})
		require.NoError(t, err)
		// user1/reused.png stays as user2 shows it on the page, user2's upload and the cached external image are not user1's
		assert.Equal(t, []string{"user1/own.png"}, deletedImages(mockStore))
	})

	t.Run("edit keeps every picture", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(locator, "u1-a", EditRequest{Text: allPics + " more text"})
		require.NoError(t, err)
		assert.Empty(t, deletedImages(mockStore))
	})

	t.Run("rejected edit", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(locator, "u1-old", EditRequest{Text: "no picture"})
		require.EqualError(t, err, "too late to edit u1-old")
		_, err = b.EditComment(locator, "u1-old", EditRequest{Delete: true})
		require.EqualError(t, err, "too late to edit u1-old")
		assert.Empty(t, deletedImages(mockStore))
	})
}

// the address of an upload can be pasted into another comment: a picture any other comment of its author shows,
// on whatever page, stays when one of the comments showing it is deleted or edited
func TestService_EditCommentPicturesUsedOnAnotherPage(t *testing.T) {
	pic := func(id string) string { return `<img src="/images/` + id + `"/>` }
	pageA := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
	pageB := store.Locator{URL: "https://radio-t.com/b", SiteID: "radio-t"}
	prep := func(t *testing.T) (*DataStore, *image.StoreMock) {
		mockStore := &image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil }}
		imgSvc := image.NewService(mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
		t.Cleanup(func() { imgSvc.Close(context.TODO()) })
		eng := prepStoreEngine(t)
		b := &DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}
		now := time.Now()
		for _, c := range []store.Comment{
			{ID: "u1-a", Text: pic("user1/first.png"), Locator: pageA, User: store.User{ID: "user1"}, Timestamp: now},
			// the same upload shown again in a new comment on another page, next to an upload of its own
			{ID: "u1-b", Text: pic("user1/first.png") + pic("user1/second.png"), Locator: pageB, User: store.User{ID: "user1"},
				Timestamp: now.Add(time.Second)},
		} {
			_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
			require.NoError(t, err)
		}
		return b, mockStore
	}

	t.Run("second comment deleted", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(pageB, "u1-b", EditRequest{Delete: true})
		require.NoError(t, err)
		assert.Equal(t, []string{"user1/second.png"}, deletedImages(mockStore), "the first comment still shows first.png")
	})

	t.Run("pictures edited out of the second comment", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(pageB, "u1-b", EditRequest{Text: "no pictures"})
		require.NoError(t, err)
		assert.Equal(t, []string{"user1/second.png"}, deletedImages(mockStore), "the first comment still shows first.png")
	})

	t.Run("both comments deleted", func(t *testing.T) {
		b, mockStore := prep(t)
		_, err := b.EditComment(pageB, "u1-b", EditRequest{Delete: true})
		require.NoError(t, err)
		_, err = b.EditComment(pageA, "u1-a", EditRequest{Delete: true})
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"user1/second.png", "user1/first.png"}, deletedImages(mockStore),
			"a deleted comment keeps no picture")
	})
}

// an admin's delete keeps a picture the author's comment on another page shows, as the author's own delete does
func TestService_DeletePicturesUsedOnAnotherPage(t *testing.T) {
	pic := func(id string) string { return `<img src="/images/` + id + `"/>` }
	pageA := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
	pageB := store.Locator{URL: "https://radio-t.com/b", SiteID: "radio-t"}

	for _, mode := range []store.DeleteMode{store.SoftDelete, store.HardDelete} {
		t.Run(fmt.Sprintf("mode %d", mode), func(t *testing.T) {
			mockStore := &image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())
			eng := prepStoreEngine(t)
			b := &DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}
			now := time.Now()
			for _, c := range []store.Comment{
				{ID: "u1-a", Text: pic("user1/first.png"), Locator: pageA, User: store.User{ID: "user1"}, Timestamp: now},
				// the same upload shown again in a new comment on another page, next to an upload of its own
				{ID: "u1-b", Text: pic("user1/first.png") + pic("user1/second.png"), Locator: pageB, User: store.User{ID: "user1"},
					Timestamp: now.Add(time.Second)},
			} {
				_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
				require.NoError(t, err)
			}

			require.NoError(t, b.Delete(pageB, "u1-b", mode))
			assert.Equal(t, []string{"user1/second.png"}, deletedImages(mockStore), "the first comment still shows first.png")

			require.NoError(t, b.Delete(pageA, "u1-a", mode))
			assert.ElementsMatch(t, []string{"user1/second.png", "user1/first.png"}, deletedImages(mockStore),
				"no comment shows first.png any more")
		})
	}
}

// a comment held for approval keeps the pictures it shows like any other comment of the author, and the author's
// deletion takes the pictures of held comments with the rest
func TestService_PicturesOfHeldComments(t *testing.T) {
	pic := func(id string) string { return `<img src="/images/` + id + `"/>` }
	pageA := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
	pageB := store.Locator{URL: "https://radio-t.com/b", SiteID: "radio-t"}

	tbl := []struct {
		name    string
		act     func(b *DataStore) error
		deleted []string
	}{
		{name: "second comment deleted", deleted: []string{"user1/second.png"},
			act: func(b *DataStore) error {
				_, err := b.EditComment(pageB, "u1-b", EditRequest{Delete: true})
				return err
			}},
		{name: "pictures edited out of the second comment", deleted: []string{"user1/second.png"},
			act: func(b *DataStore) error {
				_, err := b.EditComment(pageB, "u1-b", EditRequest{Text: "no pictures"})
				return err
			}},
		{name: "second comment deleted by an admin", deleted: []string{"user1/second.png"},
			act: func(b *DataStore) error { return b.Delete(pageB, "u1-b", store.SoftDelete) }},
		{name: "author deleted", deleted: []string{"user1/first.png", "user1/second.png", "user1/held.png"},
			act: func(b *DataStore) error { return b.DeleteUser("radio-t", "user1", store.HardDelete) }},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := &image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())
			eng := prepStoreEngine(t)
			b := &DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"),
				ImageService: imgSvc}
			now := time.Now()
			for _, c := range []store.Comment{
				// held for approval, the only comment showing first.png once the second one lets it go, and the
				// only one ever showing held.png
				{ID: "u1-a", Text: pic("user1/first.png") + pic("user1/held.png"), Locator: pageA, User: store.User{ID: "user1"},
					Timestamp: now, PendingApproval: true},
				{ID: "u1-b", Text: pic("user1/first.png") + pic("user1/second.png"), Locator: pageB, User: store.User{ID: "user1"},
					Timestamp: now.Add(time.Second)},
			} {
				_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
				require.NoError(t, err)
			}

			require.NoError(t, tt.act(b))
			assert.ElementsMatch(t, tt.deleted, deletedImages(mockStore),
				"the pictures of the held comment go only with its author")
		})
	}
}

func TestService_PicturesUsedOnAnotherSite(t *testing.T) {
	first := store.Locator{SiteID: "first", URL: "https://first.example.com/post"}
	second := store.Locator{SiteID: "second", URL: "https://second.example.com/post"}
	own, other := "user1/own.png", "user1/other.png"

	tbl := []struct {
		name   string
		change func(b *DataStore, locator store.Locator) error
	}{
		{name: "comment deleted", change: func(b *DataStore, locator store.Locator) error {
			return b.Delete(locator, "c1", store.SoftDelete)
		}},
		{name: "pictures edited out", change: func(b *DataStore, locator store.Locator) error {
			_, err := b.EditComment(locator, "c1", EditRequest{Text: "no pictures"})
			return err
		}},
		{name: "user deleted", change: func(b *DataStore, locator store.Locator) error {
			return b.DeleteUser(locator.SiteID, "user1", store.HardDelete)
		}},
	}
	for _, tt := range tbl {
		// the sites are the ones the server is started with, the store knows only the first two
		prep := func(t *testing.T, sites ...string) (*DataStore, *image.StoreMock) {
			mockStore := &image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			t.Cleanup(func() { imgSvc.Close(context.TODO()) })
			eng, err := engine.NewBoltDB(bolt.Options{NoSync: true},
				engine.BoltSite{SiteID: first.SiteID, FileName: filepath.Join(t.TempDir(), "first.db")},
				engine.BoltSite{SiteID: second.SiteID, FileName: filepath.Join(t.TempDir(), "second.db")})
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, eng.Close()) })
			for _, c := range []store.Comment{
				{Locator: first, Text: `<img src="/images/` + own + `"/> <img src="/images/` + other + `"/>`},
				{Locator: second, Text: `<img src="/images/` + own + `"/>`},
			} {
				c.ID, c.User, c.Timestamp = "c1", store.User{ID: "user1"}, time.Now()
				_, err = eng.Create(c) // create directly with engine, doesn't call submitImages
				require.NoError(t, err)
			}
			return &DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"),
				Sites: sites, ImageService: imgSvc}, mockStore
		}

		t.Run(tt.name, func(t *testing.T) {
			b, mockStore := prep(t, "first", "second")
			require.NoError(t, tt.change(b, first))
			assert.Equal(t, []string{other}, deletedImages(mockStore), "the second site still shows the other picture")
			require.NoError(t, tt.change(b, second))
			assert.Equal(t, []string{other, own}, deletedImages(mockStore), "no site shows it any more")
		})

		t.Run(tt.name+", a site can't be read", func(t *testing.T) {
			b, mockStore := prep(t, "first", "second", "unknown")
			require.NoError(t, tt.change(b, first))
			assert.Empty(t, deletedImages(mockStore), "the comments that can't be read may show the pictures")
		})
	}
}

func TestService_OtherSitesReadOnlyBeforeDeletingPicture(t *testing.T) {
	post := store.Locator{SiteID: "first", URL: "https://first.example.com/post"}
	comment := func(id, userID, url string) store.Comment {
		return store.Comment{ID: id, Text: `<img src="/images/user1/own.png"/>`, User: store.User{ID: userID},
			Locator: store.Locator{SiteID: "first", URL: url}}
	}
	deleteComment := func(b *DataStore) error { return b.Delete(post, "c1", store.SoftDelete) }
	deleteUser := func(b *DataStore) error { return b.DeleteUser("first", "user1", store.HardDelete) }
	c1 := comment("c1", "user1", post.URL)

	tbl := []struct {
		name         string
		onPage       []store.Comment
		byUser       []store.Comment
		onAnother    []store.Comment // the user's comments on the other site until the deletion on this one ends
		change       func(b *DataStore) error
		readsAnother bool
	}{
		{name: "comment deleted, another user shows the picture on the page",
			onPage: []store.Comment{comment("c2", "user2", post.URL)}, change: deleteComment},
		{name: "comment deleted, its author shows the picture on another page",
			byUser: []store.Comment{comment("c3", "user1", "https://first.example.com/other")}, change: deleteComment},
		{name: "comment deleted, nobody on the site shows the picture", change: deleteComment, readsAnother: true},
		{name: "user deleted, another user shows the picture on the page",
			onPage: []store.Comment{c1, comment("c2", "user2", post.URL)}, byUser: []store.Comment{c1}, change: deleteUser},
		{name: "user deleted, nobody else shows the picture",
			onPage: []store.Comment{c1}, byUser: []store.Comment{c1}, change: deleteUser, readsAnother: true},
		{name: "user deleted on both sites at once",
			onPage: []store.Comment{c1}, byUser: []store.Comment{c1}, onAnother: []store.Comment{c1}, change: deleteUser, readsAnother: true},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }}
			imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())
			readsAnother, onAnother := false, tt.onAnother
			eng := engine.InterfaceMock{
				GetFunc: func(engine.GetRequest) (store.Comment, error) { return c1, nil },
				FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
					if req.Locator.SiteID != "first" {
						readsAnother = true
						return onAnother, nil
					}
					assert.False(t, readsAnother, "the site itself is read once more")
					if req.UserID != "" {
						return tt.byUser, nil
					}
					return tt.onPage, nil
				},
				DeleteFunc: func(engine.DeleteRequest) error {
					onAnother = nil
					return nil
				},
			}
			b := &DataStore{Engine: &eng, AdminStore: admin.NewStaticKeyStore("secret 123"), Sites: []string{"second", "first"},
				ImageService: imgSvc}

			require.NoError(t, tt.change(b))
			assert.Equal(t, tt.readsAnother, readsAnother, "another site read")
			assert.Equal(t, tt.readsAnother, len(deletedImages(&mockStore)) == 1, "picture deleted")
		})
	}
}

// an admin's delete removes pictures only once the engine has deleted the comment, and only when the page could be read
func TestService_DeletePicturesEngineError(t *testing.T) {
	tbl := []struct {
		name               string
		deleteErr, findErr error
		wantErr            bool
		deleted            []string
	}{
		{name: "delete stored", deleted: []string{"user1/own.png"}},
		{name: "delete fails", deleteErr: errors.New("delete failed"), wantErr: true},
		{name: "page lookup fails", findErr: errors.New("find failed")},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())
			locator := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
			eng := engine.InterfaceMock{
				GetFunc: func(engine.GetRequest) (store.Comment, error) {
					return store.Comment{ID: "c1", Text: `<img src="/images/user1/own.png"/>`, Locator: locator,
						User: store.User{ID: "user1"}, Timestamp: time.Now()}, nil
				},
				FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
					if req.UserID != "" { // the author has no other comments on the site
						return []store.Comment{}, nil
					}
					return nil, tt.findErr
				},
				DeleteFunc: func(engine.DeleteRequest) error { return tt.deleteErr },
			}
			b := DataStore{Engine: &eng, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

			err := b.Delete(locator, "c1", store.SoftDelete)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.ElementsMatch(t, tt.deleted, deletedImages(&mockStore))
		})
	}
}

// a picture is removed only once the engine has stored the edit or the delete, and only when the page could be read
func TestService_EditCommentPicturesEngineError(t *testing.T) {
	tbl := []struct {
		name                          string
		req                           EditRequest
		updateErr, deleteErr, findErr error
		userFindErr                   error // for the lookup of the author's comments on the site
		found                         []store.Comment
		wantErr                       bool
		deleted                       []string
	}{
		{name: "edit stored", req: EditRequest{Text: "no picture"}, deleted: []string{"user1/own.png"}},
		{name: "delete stored", req: EditRequest{Delete: true}, deleted: []string{"user1/own.png"}},
		{name: "update fails", req: EditRequest{Text: "no picture"}, updateErr: errors.New("update failed"), wantErr: true},
		{name: "delete fails", req: EditRequest{Delete: true}, deleteErr: errors.New("delete failed"), wantErr: true},
		{name: "page lookup fails", req: EditRequest{Text: "no picture"}, findErr: errors.New("find failed")},
		{name: "author's comments lookup fails", req: EditRequest{Text: "no picture"}, userFindErr: errors.New("find failed")},
		{name: "stored text shows the picture again", req: EditRequest{Text: "no picture"},
			found: []store.Comment{{ID: "c1", Text: `<img src="/images/user1/own.png"/>`}}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())
			locator := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
			eng := engine.InterfaceMock{
				GetFunc: func(engine.GetRequest) (store.Comment, error) {
					return store.Comment{ID: "c1", Text: `<img src="/images/user1/own.png"/>`, Locator: locator,
						User: store.User{ID: "user1"}, Timestamp: time.Now()}, nil
				},
				FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
					if req.UserID != "" { // the author's comments on the site: none, or the error of the case
						return nil, tt.userFindErr
					}
					return tt.found, tt.findErr
				},
				UpdateFunc: func(store.Comment) error { return tt.updateErr },
				DeleteFunc: func(engine.DeleteRequest) error { return tt.deleteErr },
			}
			b := DataStore{Engine: &eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

			_, err := b.EditComment(locator, "c1", tt.req)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.ElementsMatch(t, tt.deleted, deletedImages(&mockStore))
		})
	}
}

// a picture edited out of a comment before the delayed commit is removed from staging at once, and the
// commit, which reads the comment's current text, moves only the pictures the comment still shows
func TestService_EditCommentPicturesStaged(t *testing.T) {
	fs := &image.FileSystem{Location: t.TempDir(), Staging: t.TempDir()}
	imgSvc := image.NewService(fs, image.ServiceParams{EditDuration: time.Hour, ImageAPI: "/images/", ProxyAPI: "/non_existent"})
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

	for _, id := range []string{"user1/gone.png", "user1/kept.png"} {
		require.NoError(t, fs.Save(id, []byte("image data"))) // uploaded, in staging
	}
	locator := store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}
	id, err := b.Create(store.Comment{Text: `<img src="/images/user1/gone.png"/> <img src="/images/user1/kept.png"/>`,
		Locator: locator, User: store.User{ID: "user1", Name: "user1"}}) // queues the commit for EditDuration
	require.NoError(t, err)

	_, err = b.EditComment(locator, id, EditRequest{Text: `<img src="/images/user1/kept.png"/>`})
	require.NoError(t, err)
	_, err = fs.Load("user1/gone.png")
	require.Error(t, err, "the picture edited out is removed from staging")

	imgSvc.Close(context.Background()) // commits the queued pictures without waiting out EditDuration
	_, err = os.Stat(filepath.Join(fs.Location, "user1", "kept.png"))
	require.NoError(t, err, "the picture the comment still shows is committed")
	_, err = fs.Load("user1/gone.png")
	assert.Error(t, err, "the picture edited out is not committed")
}

// the external images a comment shows through the image proxy are fetched for a stored comment only, and those an
// edit adds to an imported comment, which has no delayed commit, are committed once fetched
func TestService_CommentExternalPictures(t *testing.T) {
	const proxyAPI = "https://remark42.example/api/v1/img"
	pic, err := os.ReadFile("../image/testdata/circles.png")
	require.NoError(t, err)
	proxied := func(imgURL string) string {
		return `<img src="` + proxyAPI + "?src=" + base64.URLEncoding.EncodeToString([]byte(imgURL)) + `"/>`
	}
	prep := func(t *testing.T) (*DataStore, *image.FileSystem, func() []string) {
		fs := &image.FileSystem{Location: t.TempDir(), Staging: t.TempDir()}
		var mu sync.Mutex
		var fetched []string
		imgSvc := image.NewService(fs, image.ServiceParams{EditDuration: time.Hour, ImageAPI: "/images/", ProxyAPI: proxyAPI,
			MaxSize: 1 << 20, FetchExternal: func(_ context.Context, imgURL string) ([]byte, error) {
				mu.Lock()
				defer mu.Unlock()
				fetched = append(fetched, imgURL)
				return pic, nil
			}})
		t.Cleanup(func() { imgSvc.Close(context.Background()) })
		eng := prepStoreEngine(t)
		b := &DataStore{Engine: eng, EditDuration: time.Hour, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}
		return b, fs, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), fetched...)
		}
	}

	t.Run("a comment the store refuses has nothing fetched", func(t *testing.T) {
		b, _, fetched := prep(t)
		locator := store.Locator{URL: "https://radio-t.com/ro", SiteID: "radio-t"}
		require.NoError(t, b.SetReadOnly(locator, true))
		_, err := b.Create(store.Comment{Text: proxied("https://images.example/ro.png"), Locator: locator,
			User: store.User{ID: "user1", Name: "user1"}})
		require.Error(t, err)
		require.Never(t, func() bool { return len(fetched()) > 0 }, 300*time.Millisecond, 10*time.Millisecond)
	})

	t.Run("an image an edit adds to an imported comment is committed", func(t *testing.T) {
		b, fs, fetched := prep(t)
		locator := store.Locator{URL: "https://radio-t.com/imported", SiteID: "radio-t"}
		id, err := b.Create(store.Comment{Text: "imported", Locator: locator, Imported: true, Timestamp: time.Now(),
			User: store.User{ID: "user1", Name: "user1"}})
		require.NoError(t, err)
		_, err = b.EditComment(locator, id, EditRequest{Text: proxied("https://images.example/added.png")})
		require.NoError(t, err)
		imgID, err := image.CachedImgID("https://images.example/added.png")
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			_, err := os.Stat(filepath.Join(fs.Location, imgID))
			return err == nil
		}, 30*time.Second, 10*time.Millisecond, "the image is committed, fetched %v", fetched())
	})
}

func TestService_DeleteUserPictures(t *testing.T) {
	for _, mode := range []store.DeleteMode{store.HardDelete, store.SoftDelete} {
		t.Run(fmt.Sprintf("mode %d", mode), func(t *testing.T) {
			mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())

			eng := prepStoreEngine(t)
			b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

			ts := time.Date(2018, 12, 20, 15, 18, 22, 0, time.UTC)
			for _, c := range []store.Comment{
				{ID: "u1-a", Text: `<img src="/images/user1/own1.png"/> <img src="/images/user1/shared.png"/>`,
					Locator: store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}, User: store.User{ID: "user1"}},
				{ID: "u1-b", Text: `<img src="/images/user1/own2.png"/> <img src="/images/user1/own1.png"/>`,
					Locator: store.Locator{URL: "https://radio-t.com/b", SiteID: "radio-t"}, User: store.User{ID: "user1"}},
				{ID: "u2-a", Text: `<img src="/images/user2/other.png"/> <img src="/images/user1/shared.png"/>`,
					Locator: store.Locator{URL: "https://radio-t.com/a", SiteID: "radio-t"}, User: store.User{ID: "user2"}},
				{ID: "u2-c", Text: `<img src="/images/user2/other2.png"/>`,
					Locator: store.Locator{URL: "https://radio-t.com/c", SiteID: "radio-t"}, User: store.User{ID: "user2"}},
				// user1 shows user2's upload and a cached external image on a page where nobody else uses them
				{ID: "u1-d", Text: `<img src="/images/user2/other2.png"/> <img src="/non_existent?src=` +
					base64.URLEncoding.EncodeToString([]byte("https://example.com/cat.png")) + `"/>`,
					Locator: store.Locator{URL: "https://radio-t.com/d", SiteID: "radio-t"}, User: store.User{ID: "user1"}},
			} {
				c.Timestamp = ts
				ts = ts.Add(time.Minute)
				_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
				require.NoError(t, err)
			}

			require.NoError(t, b.DeleteUser("radio-t", "user1", mode))

			deleted := deletedImages(&mockStore)
			// only user1's own uploads go: user1/shared.png stays as user2 reuses it on the same page,
			// user2's upload and the cached external image stay although only user1 shows them on page d
			assert.ElementsMatch(t, []string{"user1/own1.png", "user1/own2.png"}, deleted)

			u2, err := b.User("radio-t", "user2", 0, 0, store.User{})
			require.NoError(t, err)
			require.Len(t, u2, 2)
			for _, c := range u2 {
				assert.Contains(t, c.Text, "/images/user2/", "user2's comments untouched")
			}
		})
	}
}

func TestService_DeleteUserPicturesNoComments(t *testing.T) {
	mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
		ResetCleanupTimerFunc: func(string) error { return nil }}
	imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
	defer imgSvc.Close(context.TODO())

	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

	require.NoError(t, b.DeleteUser("radio-t", "no-such-user", store.HardDelete))
	assert.Empty(t, mockStore.DeleteCalls())
}

func TestService_DeleteUserPicturesEngine(t *testing.T) {
	// the user's comments come in pages, each page asked for with a growing skip
	pages := [][]store.Comment{
		{{ID: "c1", Text: `<img src="/images/user1/p1.png"/>`, Locator: store.Locator{SiteID: "s", URL: "u1"}, User: store.User{ID: "user1"}}},
		{{ID: "c2", Text: `<img src="/images/user1/p2.png"/>`, Locator: store.Locator{SiteID: "s", URL: "u2"}, User: store.User{ID: "user1"}}},
	}
	findFn := func(req engine.FindRequest) []store.Comment {
		if req.UserID == "" { // page lookup
			for _, p := range pages {
				if p[0].Locator.URL == req.Locator.URL {
					return p
				}
			}
			return nil
		}
		if req.Skip < len(pages) {
			return pages[req.Skip]
		}
		return []store.Comment{}
	}

	tbl := []struct {
		name      string
		findErr   error
		deleteErr error
		wantErr   bool
		deleted   []string
	}{
		{name: "all pages", deleted: []string{"user1/p1.png", "user1/p2.png"}},
		{name: "engine delete fails", deleteErr: errors.New("delete failed"), wantErr: true, deleted: []string{}},
		{name: "find fails", findErr: errors.New("find failed"), deleted: []string{}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
				ResetCleanupTimerFunc: func(string) error { return nil }}
			imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
			defer imgSvc.Close(context.TODO())
			eng := engine.InterfaceMock{
				FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
					if tt.findErr != nil {
						return nil, tt.findErr
					}
					return findFn(req), nil
				},
				DeleteFunc: func(engine.DeleteRequest) error { return tt.deleteErr },
			}
			b := DataStore{Engine: &eng, ImageService: imgSvc}

			err := b.DeleteUser("s", "user1", store.HardDelete)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Len(t, eng.DeleteCalls(), 1, "comments deleted even when the picture lookup fails")
			deleted := deletedImages(&mockStore)
			assert.ElementsMatch(t, tt.deleted, deleted)
		})
	}

	t.Run("engine ignores skip", func(t *testing.T) {
		mockStore := image.StoreMock{DeleteFunc: func(string) error { return nil }, CommitFunc: func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil }}
		imgSvc := image.NewService(&mockStore, image.ServiceParams{ImageAPI: "/images/", ProxyAPI: "/non_existent"})
		defer imgSvc.Close(context.TODO())
		userFinds := 0
		eng := engine.InterfaceMock{
			FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
				if req.UserID == "" {
					return nil, nil
				}
				userFinds++
				if userFinds > 5 {
					return nil, errors.New("paging never stopped")
				}
				return []store.Comment{pages[0][0], pages[1][0]}, nil // every comment, whatever the skip
			},
			DeleteFunc: func(engine.DeleteRequest) error { return nil },
		}
		b := DataStore{Engine: &eng, ImageService: imgSvc}

		require.NoError(t, b.DeleteUser("s", "user1", store.HardDelete))
		assert.Equal(t, 2, userFinds, "second page brings nothing new and ends the paging")
		deleted := deletedImages(&mockStore)
		assert.ElementsMatch(t, []string{"user1/p1.png", "user1/p2.png"}, deleted)
	})
}

func TestService_submitImages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mockStore := image.StoreMock{
			CommitFunc:            func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		imgSvc := image.NewService(&mockStore,
			image.ServiceParams{
				EditDuration: 50 * time.Millisecond,
				ImageAPI:     "/images/dev/",
				ProxyAPI:     "/non_existent",
			})
		defer imgSvc.Close(context.TODO())

		// two comments for https://radio-t.com
		eng := prepStoreEngine(t)
		b := DataStore{Engine: eng, EditDuration: 50 * time.Millisecond,
			AdminStore: admin.NewStaticKeyStore("secret 123"), ImageService: imgSvc}

		c := store.Comment{
			ID:        "id-22",
			Text:      `some text <img src="/images/dev/pic1.png"/> xx <img src="/images/dev/pic2.png"/>`,
			Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
			Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:      store.User{ID: "user1", Name: "user name"},
		}
		_, err := b.Engine.Create(c) // create directly with engine, doesn't call submitImages
		assert.NoError(t, err)

		b.submitImages(c)
		assert.Equal(t, 2, len(mockStore.ResetCleanupTimerCalls()))
		assert.Equal(t, "dev/pic1.png", mockStore.ResetCleanupTimerCalls()[0].ID)
		assert.Equal(t, "dev/pic2.png", mockStore.ResetCleanupTimerCalls()[1].ID)
		time.Sleep(b.EditDuration + 100*time.Millisecond)
		assert.Equal(t, 2, len(mockStore.CommitCalls()))
		assert.Equal(t, "dev/pic1.png", mockStore.CommitCalls()[0].ID)
		assert.Equal(t, "dev/pic2.png", mockStore.CommitCalls()[1].ID)
	})
}

// a comment held for approval keeps its staged pictures over a restart, as any other comment does
func TestService_ResubmitStagingImagesHeldComment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mockStore := image.StoreMock{
			InfoFunc: func() (image.StoreInfo, error) {
				return image.StoreInfo{FirstStagingImageTS: time.Time{}.Add(time.Second)}, nil
			},
			CommitFunc:            func(string) error { return nil },
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		imgSvc := image.NewService(&mockStore, image.ServiceParams{EditDuration: 10 * time.Millisecond,
			ImageAPI: "http://127.0.0.1:8080/api/v1/picture/", ProxyAPI: "http://127.0.0.1:8080/api/v1/img"})
		defer imgSvc.Close(context.TODO())

		eng := prepStoreEngine(t)
		b := DataStore{Engine: eng, EditDuration: 10 * time.Millisecond, ImageService: imgSvc}
		_, err := b.Engine.Create(store.Comment{
			ID: "held", PendingApproval: true,
			Text: `<img src="http://127.0.0.1:8080/api/v1/picture/dev_user/bqf122eq9r8ad657n3ng" alt="a.jpg">` +
				`<img src="http://127.0.0.1:8080/api/v1/picture/dev_user/bqf321eq9r8ad657n3ng" alt="b.png">`,
			Timestamp: time.Date(2017, 12, 20, 15, 18, 23, 0, time.UTC),
			Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:      store.User{ID: "user1", Name: "user name"},
		})
		require.NoError(t, err)

		require.NoError(t, resubmitStagingImages(&b, []string{"radio-t"}))
		time.Sleep(b.EditDuration + time.Millisecond*100) // the fake clock of the bubble, see TestService_ResubmitStagingImages

		committed := make([]string, 0, len(mockStore.CommitCalls()))
		for _, c := range mockStore.CommitCalls() {
			committed = append(committed, c.ID)
		}
		assert.Equal(t, []string{
			"dev_user/bqf122eq9r8ad657n3ng", "dev_user/bqf321eq9r8ad657n3ng", // right away
			"dev_user/bqf122eq9r8ad657n3ng", "dev_user/bqf321eq9r8ad657n3ng", // at the end of the edit window
		}, committed, "the pictures of the held comment are committed")
	})
}

func TestService_ResubmitStagingImages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mockStore := image.StoreMock{
			InfoFunc: func() (image.StoreInfo, error) {
				return image.StoreInfo{FirstStagingImageTS: time.Time{}.Add(time.Second)}, nil
			},
			CommitFunc: func(string) error {
				return nil
			},
			ResetCleanupTimerFunc: func(string) error { return nil },
		}
		imgSvc := image.NewService(&mockStore,
			image.ServiceParams{
				EditDuration: 10 * time.Millisecond,
				ImageAPI:     "http://127.0.0.1:8080/api/v1/picture/",
				ProxyAPI:     "http://127.0.0.1:8080/api/v1/img",
			})
		defer imgSvc.Close(context.TODO())

		eng := prepStoreEngine(t)
		b := DataStore{Engine: eng, EditDuration: 10 * time.Millisecond, ImageService: imgSvc}

		// create comment with three images without preparing it properly
		comment := store.Comment{
			ID: "id-0",
			Text: `<img src="http://127.0.0.1:8080/api/v1/picture/dev_user/bqf122eq9r8ad657n3ng" alt="startrails_01.jpg"><br/>
               <img src="http://127.0.0.1:8080/api/v1/picture/dev_user/bqf321eq9r8ad657n3ng" alt="cat.png"><br/>
               <img src="http://127.0.0.1:8080/api/v1/img?src=aHR0cHM6Ly9ob21lcGFnZXMuY2FlLndpc2MuZWR1L35lY2U1MzMvaW1hZ2VzL2JvYXQucG5n" alt="cat.png"><br/>
               <img src="https://homepages.cae.wisc.edu/~ece533/images/boat.png" alt="boat.png">`,
			Timestamp: time.Date(2017, 12, 20, 15, 18, 22, 0, time.UTC),
			Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:      store.User{ID: "user1", Name: "user name"},
		}
		_, err := b.Engine.Create(comment)
		require.NoError(t, err)

		// resubmit single comment with three images, of which two are in staging storage
		err = resubmitStagingImages(&b, []string{"radio-t"})
		assert.NoError(t, err)
		assert.Equal(t, 3, len(mockStore.CommitCalls()), "committed right away")

		// wait for Submit goroutine to commit image
		time.Sleep(b.EditDuration + time.Millisecond*100)

		assert.Equal(t, 1, len(mockStore.InfoCalls()))
		assert.Equal(t, 6, len(mockStore.CommitCalls()), "committed again at the end of the edit window")

		// empty answer
		mockStoreEmpty := image.StoreMock{InfoFunc: func() (image.StoreInfo, error) {
			return image.StoreInfo{FirstStagingImageTS: time.Time{}}, nil
		}}
		imgSvcEmpty := image.NewService(&mockStoreEmpty,
			image.ServiceParams{
				EditDuration: 10 * time.Millisecond,
				ImageAPI:     "http://127.0.0.1:8080/api/v1/picture/",
			})
		defer imgSvcEmpty.Close(context.TODO())
		engEmpty := engine.InterfaceMock{
			InfoFunc: func(req engine.InfoRequest) ([]store.PostInfo, error) {
				return []store.PostInfo{{URL: "https://" + req.Locator.SiteID}}, nil
			},
			FindFunc: func(engine.FindRequest) ([]store.Comment, error) { return nil, nil },
		}
		bEmpty := DataStore{Engine: &engEmpty, EditDuration: 10 * time.Millisecond, ImageService: imgSvcEmpty}

		// with nothing staged, resubmit goes through the comments still in their edit window only
		err = resubmitStagingImages(&bEmpty, []string{"radio-t", "non_existent"})
		assert.NoError(t, err)
		require.Len(t, engEmpty.FindCalls(), 2)
		assert.Equal(t, store.Locator{SiteID: "radio-t", URL: "https://radio-t"}, engEmpty.FindCalls()[0].Req.Locator)
		assert.Equal(t, "non_existent", engEmpty.FindCalls()[1].Req.Locator.SiteID)

		assert.Equal(t, 1, len(mockStore.InfoCalls()))

		// error from image storage
		mockStoreError := image.StoreMock{InfoFunc: func() (image.StoreInfo, error) {
			return image.StoreInfo{}, fmt.Errorf("mock_err")
		}}
		imgSvcError := image.NewService(&mockStoreError,
			image.ServiceParams{
				EditDuration: 10 * time.Millisecond,
				ImageAPI:     "http://127.0.0.1:8080/api/v1/picture/",
			})
		defer imgSvcError.Close(context.TODO())
		bError := DataStore{Engine: eng, EditDuration: 10 * time.Millisecond, ImageService: imgSvcError}

		// resubmit will receive error from image storage and should return it
		err = resubmitStagingImages(&bError, []string{"radio-t"})
		assert.EqualError(t, err, "mock_err")

		assert.Equal(t, 1, len(mockStore.InfoCalls()))
		assert.Equal(t, 3, len(mockStore.ResetCleanupTimerCalls()))
		assert.Equal(t, "dev_user/bqf122eq9r8ad657n3ng", mockStore.ResetCleanupTimerCalls()[0].ID)
		assert.Equal(t, "dev_user/bqf321eq9r8ad657n3ng", mockStore.ResetCleanupTimerCalls()[1].ID)
		assert.Equal(t, "cached_images/12318fbd4c55e9d177b8b5ae197bc89c5afd8e07-a41fcb00643f28d700504256ec81cbf2e1aac53e", mockStore.ResetCleanupTimerCalls()[2].ID)
	})
}

// TestService_ResubmitStagingImages_CommitFails restarts twice while the permanent location can't be written, then
// once more with it writable, and checks the image of the comment is kept until it is committed
func TestService_ResubmitStagingImages_CommitFails(t *testing.T) {
	const used, unused = "user1/used", "user1/unused"
	dir := t.TempDir()
	imgStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
	staged := func(id string) string { return filepath.Join(imgStore.Staging, id) }
	posted := time.Now().Add(-time.Hour)
	stage := func(id string) {
		require.NoError(t, imgStore.Save(id, []byte("img")))
		require.NoError(t, os.Chtimes(staged(id), posted, posted))
	}
	// a file in place of the permanent location fails every commit, for any user the tests run as
	require.NoError(t, os.WriteFile(imgStore.Location, nil, 0o600))

	eng := prepStoreEngine(t)
	_, err := eng.Create(store.Comment{
		ID: "id-0", Text: `<img src="/api/v1/picture/` + used + `">`, Timestamp: posted,
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, User: store.User{ID: "user1", Name: "user name"},
	})
	require.NoError(t, err)

	const editDuration = 20 * time.Millisecond
	// restart recovers the staged images and runs the cleanup until check, polled, returns true
	restart := func(check func() bool, msg string) {
		imgSvc := image.NewService(imgStore, image.ServiceParams{EditDuration: editDuration, ImageAPI: "/api/v1/picture/"})
		defer imgSvc.Close(context.Background())
		b := DataStore{Engine: eng, EditDuration: editDuration, ImageService: imgSvc}
		require.NoError(t, resubmitStagingImages(&b, []string{"radio-t"}))
		ctx, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() { imgSvc.Cleanup(ctx) })
		defer wg.Wait()
		defer cancel()
		require.Eventually(t, check, 30*time.Second, 5*time.Millisecond, msg)
	}

	stage(used)
	for range 2 {
		stage(unused)
		restart(func() bool { _, e := os.Stat(staged(unused)); return os.IsNotExist(e) }, "unused image is removed")
		require.FileExists(t, staged(used), "the cleanup that removed the unused image keeps the comment's one")
	}

	require.NoError(t, os.Remove(imgStore.Location))
	restart(func() bool { _, e := os.Stat(filepath.Join(imgStore.Location, used)); return e == nil }, "image is committed")
	data, err := imgStore.Load(used)
	require.NoError(t, err)
	assert.Equal(t, []byte("img"), data)
}

// TestService_ResubmitStagingImages_StagedAfterComment checks the images of a comment are resubmitted
// although their staging time is later than the comment's own, as it always is once the comment's
// submit has reset their cleanup timers
func TestService_ResubmitStagingImages_StagedAfterComment(t *testing.T) {
	const editDuration = 5 * time.Minute
	const imageAPI = "http://127.0.0.1:8080/api/v1/picture/"

	// prep returns a data store with a comment posted age ago, holding one staged picture whose staging
	// time is stagedAfter after the comment's, and a check whether that picture is committed
	prep := func(t *testing.T, age, stagedAfter time.Duration) (b *DataStore, committed func() bool) {
		t.Helper()
		eng := prepStoreEngine(t)
		dir := t.TempDir()
		fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
		imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: editDuration, ImageAPI: imageAPI})
		t.Cleanup(func() { imgSvc.Close(context.Background()) })

		const picID = "dev_user/pic1"
		require.NoError(t, fsStore.Save(picID, []byte("picture")))
		ts := time.Now().Add(-age)
		stagedTS := ts.Add(stagedAfter)
		require.NoError(t, os.Chtimes(filepath.Join(fsStore.Staging, picID), stagedTS, stagedTS))
		_, err := eng.Create(store.Comment{
			ID:        "id-pic",
			Text:      `<img src="` + imageAPI + picID + `">`,
			Timestamp: ts,
			Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
			User:      store.User{ID: "dev_user", Name: "dev user"},
		})
		require.NoError(t, err)

		b = &DataStore{Engine: eng, EditDuration: editDuration, ImageService: imgSvc}
		committed = func() bool {
			_, err := os.Stat(filepath.Join(fsStore.Location, picID))
			return err == nil
		}
		return b, committed
	}

	t.Run("comment in its edit window", func(t *testing.T) {
		b, committed := prep(t, time.Minute, time.Second)
		require.NoError(t, resubmitStagingImages(b, []string{"radio-t"}))
		assert.True(t, committed(), "picture committed right away")
	})

	t.Run("comment past its edit window", func(t *testing.T) {
		b, committed := prep(t, 2*editDuration, time.Second)
		require.NoError(t, resubmitStagingImages(b, []string{"radio-t"}))
		assert.True(t, committed(), "picture committed right away")
	})

	t.Run("picture staged just after its comment's edit window", func(t *testing.T) {
		// a submit after a restart can reset the staging time just as the comment's window ends
		b, committed := prep(t, 3*editDuration, editDuration+time.Second)
		require.NoError(t, resubmitStagingImages(b, []string{"radio-t"}))
		assert.True(t, committed(), "picture committed right away")
	})
}

// TestService_ResubmitStagingImages_ShownWhileStalled shows a picture once more long after its comment was posted, while
// its commit is stalled, and checks the comment is still found after a restart
func TestService_ResubmitStagingImages_ShownWhileStalled(t *testing.T) {
	const picID, editDuration = "dev_user/pic1", 5 * time.Minute
	ids := func() []string { return []string{picID} }
	tests := []struct {
		name string
		show func(svc *image.Service)
	}{
		{"in a preview", func(svc *image.Service) { assert.NoError(t, svc.ResetCleanupTimer(picID)) }},
		{"in a comment deleted since", func(svc *image.Service) { svc.Submit(ids) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
			posted := time.Now().Add(-2*editDuration - time.Minute)
			eng := prepStoreEngine(t)
			_, err := eng.Create(store.Comment{
				ID: "id-pic", Text: `<img src="/api/v1/picture/` + picID + `">`, Timestamp: posted,
				Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, User: store.User{ID: "dev_user", Name: "dev user"},
			})
			require.NoError(t, err)
			require.NoError(t, fsStore.Save(picID, []byte("picture")))

			stalledStore := &stalledImageStore{FileSystem: fsStore, stalled: make(chan string, 2), release: make(chan struct{})}
			stalledSvc := image.NewService(stalledStore, image.ServiceParams{EditDuration: time.Millisecond})
			defer stalledSvc.Close(context.Background())
			defer close(stalledStore.release)
			stalledSvc.Submit(ids)
			require.Equal(t, picID, <-stalledStore.stalled)
			require.NoError(t, os.Chtimes(filepath.Join(fsStore.Staging, picID), posted, posted))
			tt.show(stalledSvc)

			imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: editDuration, ImageAPI: "/api/v1/picture/"})
			defer imgSvc.Close(context.Background())
			b := DataStore{Engine: eng, EditDuration: editDuration, ImageService: imgSvc}
			require.NoError(t, resubmitStagingImages(&b, []string{"radio-t"}))
			assert.FileExists(t, filepath.Join(fsStore.Location, picID), "the recovery finds the comment and commits its picture")
		})
	}
}

// TestService_ResubmitStagingImages_SharedWithNewerComment restarts while the permanent location can't be written and a
// newer comment, read first, shows the picture of an older one. The newer comment is deleted before the next restart,
// which has to find the older one, also if that one couldn't be read on the first restart
func TestService_ResubmitStagingImages_SharedWithNewerComment(t *testing.T) {
	const picID, editDuration = "dev_user/pic1", 5 * time.Minute
	newer := store.Locator{SiteID: "radio-t", URL: "https://radio-t.com/b"}
	sameSite := store.Locator{SiteID: "radio-t", URL: "https://radio-t.com/a"} // the store lists it after /b
	otherSite := store.Locator{SiteID: "other", URL: "https://other.com/a"}
	tests := []struct {
		name   string
		older  store.Locator
		unread store.Locator // the request for it fails on the first restart
	}{
		{name: "on the same site", older: sameSite},
		{name: "on another site", older: otherSite},
		{name: "in a post not read", older: sameSite, unread: sameSite},
		{name: "on a site not read", older: otherSite, unread: store.Locator{SiteID: "other"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
			// a file in place of the permanent location fails every commit, for any user the tests run as
			require.NoError(t, os.WriteFile(fsStore.Location, nil, 0o600))
			eng, err := engine.NewBoltDB(bolt.Options{NoSync: true},
				engine.BoltSite{FileName: filepath.Join(dir, "radio-t.db"), SiteID: "radio-t"},
				engine.BoltSite{FileName: filepath.Join(dir, "other.db"), SiteID: "other"})
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, eng.Close()) })

			now := time.Now()
			posted := now.Add(-2*editDuration - 2*time.Minute)
			for locator, ts := range map[store.Locator]time.Time{tt.older: posted, newer: now.Add(-time.Minute)} {
				_, err = eng.Create(store.Comment{ID: "id-pic", Text: `<img src="/api/v1/picture/` + picID + `">`, Timestamp: ts,
					Locator: locator, User: store.User{ID: "dev_user", Name: "dev user"}})
				require.NoError(t, err)
			}
			require.NoError(t, fsStore.Save(picID, []byte("picture")))
			require.NoError(t, os.Chtimes(filepath.Join(fsStore.Staging, picID), posted, posted))

			unread := tt.unread
			failing := &engine.InterfaceMock{
				InfoFunc: func(req engine.InfoRequest) ([]store.PostInfo, error) {
					if req.Locator == unread {
						return nil, errors.New("not read")
					}
					return eng.Info(req)
				},
				FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
					if req.Locator == unread {
						return nil, errors.New("not read")
					}
					return eng.Find(req)
				},
				GetFunc: eng.Get,
			}
			restart := func() error {
				imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: editDuration, ImageAPI: "/api/v1/picture/",
					ProxyAPI: "/api/v1/img"})
				// a stop commits what is submitted, so it waits for the end of the test
				t.Cleanup(func() { imgSvc.Close(context.Background()) })
				b := DataStore{Engine: failing, EditDuration: editDuration, ImageService: imgSvc}
				return resubmitStagingImages(&b, []string{"radio-t", "other"})
			}

			err = restart()
			if tt.unread == (store.Locator{}) {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "not read")
			}

			unread = store.Locator{}
			require.NoError(t, eng.Delete(engine.DeleteRequest{Locator: newer, CommentID: "id-pic", DeleteMode: store.HardDelete}))
			require.NoError(t, os.Remove(fsStore.Location))
			require.NoError(t, restart())
			assert.FileExists(t, filepath.Join(fsStore.Location, picID), "the recovery finds the older comment and commits its picture")
		})
	}
}

// TestService_ResubmitStagingImages_WindowEndsMeanwhile checks the external image of a comment is fetched although its edit
// window ends during the commit of the comment before it
func TestService_ResubmitStagingImages_WindowEndsMeanwhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const editDuration, externalURL = 5 * time.Minute, "https://example.com/cat.png"
		mockStore := &image.StoreMock{
			CommitFunc: func(id string) error {
				if id == "dev_user/slow" {
					time.Sleep(editDuration - time.Second)
				}
				return nil
			},
			ResetCleanupTimerFunc: func(string) error { return nil },
			LoadFunc:              func(string) ([]byte, error) { return nil, errors.New("not stored") },
		}
		var fetched []string
		imgSvc := image.NewService(mockStore, image.ServiceParams{EditDuration: editDuration, ImageAPI: "/api/v1/picture/",
			ProxyAPI: "/api/v1/img", FetchExternal: func(_ context.Context, imgURL string) ([]byte, error) {
				fetched = append(fetched, imgURL)
				return nil, errors.New("not found")
			}})
		defer imgSvc.Close(context.Background())
		eng := prepStoreEngine(t)
		for postURL, img := range map[string]string{ // the store lists /b first
			"https://radio-t.com/b": "/api/v1/picture/dev_user/slow",
			"https://radio-t.com/a": "/api/v1/img?src=" + base64.URLEncoding.EncodeToString([]byte(externalURL)),
		} {
			_, err := eng.Create(store.Comment{ID: "id-pic", Text: `<img src="` + img + `">`, Timestamp: time.Now().Add(-time.Minute),
				Locator: store.Locator{SiteID: "radio-t", URL: postURL}, User: store.User{ID: "dev_user", Name: "dev user"}})
			require.NoError(t, err)
		}

		b := DataStore{Engine: eng, EditDuration: editDuration, ImageService: imgSvc}
		require.NoError(t, b.ResubmitStagingImagesSince([]string{"radio-t"}, time.Time{}))
		synctest.Wait()
		assert.Equal(t, []string{externalURL}, fetched)
	})
}

// TestService_ResubmitStagingImages_EditAfterRestart checks a picture added by editing a comment after a
// restart is committed, although nothing was staged when the server started, as after a graceful stop
func TestService_ResubmitStagingImages_EditAfterRestart(t *testing.T) {
	const imageAPI = "http://127.0.0.1:8080/api/v1/picture/"
	eng := prepStoreEngine(t)
	dir := t.TempDir()
	fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
	imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: 5 * time.Minute, ImageAPI: imageAPI})
	defer imgSvc.Close(context.Background())
	b := DataStore{Engine: eng, EditDuration: 5 * time.Minute, ImageService: imgSvc}

	// a comment posted a minute before the restart, whose first picture was committed at the stop
	require.NoError(t, fsStore.Save("dev_user/pic1", []byte("picture 1")))
	require.NoError(t, fsStore.Commit("dev_user/pic1"))
	comment := store.Comment{
		ID:        "id-pic",
		Text:      `<img src="` + imageAPI + `dev_user/pic1">`,
		Timestamp: time.Now().Add(-time.Minute),
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		User:      store.User{ID: "dev_user", Name: "dev user"},
	}
	_, err := eng.Create(comment)
	require.NoError(t, err)

	require.NoError(t, resubmitStagingImages(&b, []string{"radio-t"}))

	// the comment is edited after the restart to add a second picture
	require.NoError(t, fsStore.Save("dev_user/pic2", []byte("picture 2")))
	comment.Text += `<img src="` + imageAPI + `dev_user/pic2">`
	require.NoError(t, eng.Update(comment))

	imgSvc.Close(context.Background()) // commits submitted images without waiting
	for _, id := range []string{"dev_user/pic1", "dev_user/pic2"} {
		_, err = os.Stat(filepath.Join(fsStore.Location, id))
		assert.NoError(t, err, "%s committed", id)
	}
}

func TestService_ResubmitStagingImages_EngineError(t *testing.T) {
	mockStore := image.StoreMock{InfoFunc: func() (image.StoreInfo, error) {
		return image.StoreInfo{FirstStagingImageTS: time.Time{}.Add(time.Second)}, nil
	}}
	imgSvc := image.NewService(&mockStore,
		image.ServiceParams{
			EditDuration: 10 * time.Millisecond,
			ImageAPI:     "http://127.0.0.1:8080/api/v1/picture/",
		})
	defer imgSvc.Close(context.TODO())

	engineMock := engine.InterfaceMock{
		InfoFunc: func(req engine.InfoRequest) ([]store.PostInfo, error) {
			return []store.PostInfo{{URL: "https://" + req.Locator.SiteID + "/post"}}, nil
		},
		FindFunc: func(req engine.FindRequest) ([]store.Comment, error) {
			if req.Locator.SiteID == "site1" {
				return nil, nil
			}
			return nil, fmt.Errorf("mockError")
		},
	}
	site1Req := engine.FindRequest{Locator: store.Locator{SiteID: "site1", URL: "https://site1/post"}, AdminRequest: true}
	site2Req := engine.FindRequest{Locator: store.Locator{SiteID: "site2", URL: "https://site2/post"}, AdminRequest: true}
	b := DataStore{Engine: &engineMock, EditDuration: 10 * time.Millisecond, ImageService: imgSvc}

	// one call without error and one with error
	err := resubmitStagingImages(&b, []string{"site1", "site2"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "problem finding comments for site site2: post https://site2/post: mockError")

	assert.Equal(t, 1, len(mockStore.InfoCalls()))
	assert.Equal(t, 2, len(engineMock.FindCalls()))
	assert.Equal(t, site1Req, engineMock.FindCalls()[0].Req)
	assert.Equal(t, site2Req, engineMock.FindCalls()[1].Req)
}

// the site's last comments are capped at 1000, and the recovery after a restart has to see every comment
// posted in the window, or the cleanup deletes the pictures of the comments it missed
func TestService_ResubmitStagingImagesManyNewerComments(t *testing.T) {
	const imageAPI = "http://127.0.0.1:8080/api/v1/picture/"
	for _, newer := range []int{999, 1000, 1500} {
		t.Run(fmt.Sprintf("%d newer comments", newer), func(t *testing.T) {
			eng := prepStoreEngine(t)
			dir := t.TempDir()
			fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
			imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: 5 * time.Minute, ImageAPI: imageAPI})
			defer imgSvc.Close(context.Background())
			b := DataStore{Engine: eng, EditDuration: 5 * time.Minute, ImageService: imgSvc}

			// a comment posted before the stop, past its edit window, whose picture is still in staging
			require.NoError(t, fsStore.Save("dev_user/pic1", []byte("picture 1")))
			posted := time.Now().Add(-8 * time.Minute)
			_, err := eng.Create(store.Comment{ID: "with-picture", Text: `<img src="` + imageAPI + `dev_user/pic1">`, Timestamp: posted,
				Locator: store.Locator{URL: "https://radio-t.com/pictures", SiteID: "radio-t"}, User: store.User{ID: "dev_user"}})
			require.NoError(t, err)
			for i := range newer {
				_, err = eng.Create(store.Comment{ID: fmt.Sprintf("newer-%d", i), Text: "text",
					Timestamp: posted.Add(time.Duration(i+1) * time.Millisecond),
					Locator:   store.Locator{URL: fmt.Sprintf("https://radio-t.com/%d", i%7), SiteID: "radio-t"}, User: store.User{ID: "user2"}})
				require.NoError(t, err)
			}

			require.NoError(t, resubmitStagingImages(&b, []string{"radio-t"}))
			_, err = os.Stat(filepath.Join(fsStore.Location, "dev_user", "pic1"))
			assert.NoError(t, err, "the picture of the older comment is committed")
		})
	}
}

// an administrator can edit a comment after its edit window, when its delayed commit has run long ago
func TestService_EditCommentCommitsUploadAfterEditWindow(t *testing.T) {
	const imageAPI = "http://127.0.0.1:8080/api/v1/picture/"
	eng := prepStoreEngine(t)
	dir := t.TempDir()
	fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
	imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: 5 * time.Minute, ImageAPI: imageAPI})
	defer imgSvc.Close(context.Background())
	b := DataStore{Engine: eng, EditDuration: 5 * time.Minute, AdminEdits: true, ImageService: imgSvc,
		AdminStore: admin.NewStaticKeyStore("secret 123")}

	_, err := eng.Create(store.Comment{ID: "old", Text: "old text", Timestamp: time.Now().Add(-time.Hour),
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, User: store.User{ID: "dev_user"}})
	require.NoError(t, err)
	require.NoError(t, fsStore.Save("dev_user/pic2", []byte("picture 2")))

	_, err = b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "old",
		EditRequest{Text: `old text <img src="` + imageAPI + `dev_user/pic2">`, Admin: true})
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(fsStore.Location, "dev_user", "pic2"))
	assert.NoError(t, err, "the picture the edit added is committed")
}

// an administrator can edit a comment long after it was posted; the recovery after a restart finds it by the
// time of the edit, as the commit at the end of the edit can be cut off by the stop
func TestService_ResubmitStagingImagesLateEdit(t *testing.T) {
	const imageAPI = "http://127.0.0.1:8080/api/v1/picture/"
	eng := prepStoreEngine(t)
	dir := t.TempDir()
	fsStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
	imgSvc := image.NewService(fsStore, image.ServiceParams{EditDuration: 5 * time.Minute, ImageAPI: imageAPI})
	defer imgSvc.Close(context.Background())
	b := DataStore{Engine: eng, EditDuration: 5 * time.Minute, ImageService: imgSvc}

	require.NoError(t, fsStore.Save("dev_user/pic3", []byte("picture 3")))
	_, err := eng.Create(store.Comment{ID: "old-edited", Text: `<img src="` + imageAPI + `dev_user/pic3">`,
		Timestamp: time.Now().Add(-time.Hour), Edit: &store.Edit{Timestamp: time.Now().Add(-time.Minute)},
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, User: store.User{ID: "dev_user"}})
	require.NoError(t, err)

	require.NoError(t, resubmitStagingImages(&b, []string{"radio-t"}))
	_, err = os.Stat(filepath.Join(fsStore.Location, "dev_user", "pic3"))
	assert.NoError(t, err, "the picture of the comment edited before the stop is committed")
}

// the uploads of an edit get a full cleanup period before the edit is stored, and they are committed
// before the pictures the edit removes are deleted: a delete that hangs must not leave them to the cleanup
func TestService_EditCommentResetsCleanupTimerOfUploads(t *testing.T) {
	var events []string
	mockStore := &image.StoreMock{
		ResetCleanupTimerFunc: func(id string) error { events = append(events, "reset "+id); return nil },
		CommitFunc:            func(id string) error { events = append(events, "commit "+id); return nil },
		DeleteFunc:            func(id string) error { events = append(events, "delete "+id); return nil },
	}
	imgSvc := image.NewService(mockStore, image.ServiceParams{EditDuration: 5 * time.Minute, ImageAPI: "/images/"})
	defer imgSvc.Close(context.Background())
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 5 * time.Minute, AdminEdits: true, ImageService: imgSvc,
		AdminStore: admin.NewStaticKeyStore("secret 123")}
	_, err := eng.Create(store.Comment{ID: "old", Text: `old text <img src="/images/dev_user/pic3"/>`, Timestamp: time.Now().Add(-time.Hour),
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, User: store.User{ID: "dev_user"}})
	require.NoError(t, err)

	_, err = b.EditComment(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, "old",
		EditRequest{Text: `old text <img src="/images/dev_user/pic4"/>`, Admin: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"reset dev_user/pic4", "commit dev_user/pic4", "delete dev_user/pic3"}, events)
}

// deletedImages lists the IDs of the pictures removed from the image store
func deletedImages(m *image.StoreMock) []string {
	res := make([]string, 0, len(m.DeleteCalls()))
	for _, call := range m.DeleteCalls() {
		res = append(res, call.ID)
	}
	return res
}

// resubmitStagingImages runs the recovery of staged images as the server does after a restart
func resubmitStagingImages(s *DataStore, sites []string) error {
	since, err := s.StagingImagesSince()
	if err != nil {
		return err
	}
	return s.ResubmitStagingImagesSince(sites, since)
}

// the pictures of a comment that can't be read when they are due are committed as the comment had them when it was
// submitted, except the ones removed from it since; an upload no comment uses is still cleaned up
func TestService_submitImages_CommentUnreadable(t *testing.T) {
	const editDuration = 5 * time.Minute
	const kept, removed, unused = "user1/kept", "user1/removed", "user1/unused"
	img := func(id string) string { return `<img src="/api/v1/picture/` + id + `">` }

	tests := []struct {
		name    string
		change  func(t *testing.T, b *DataStore, locator store.Locator)
		saved   []string
		cleaned []string
	}{
		{name: "unreadable when due",
			saved: []string{kept, removed}, cleaned: []string{unused}},
		{name: "one picture removed by an edit",
			change: func(t *testing.T, b *DataStore, locator store.Locator) {
				_, err := b.EditComment(locator, "id-pics", EditRequest{Text: img(kept), Orig: img(kept)})
				require.NoError(t, err)
			},
			saved: []string{kept}, cleaned: []string{removed, unused}},
		{name: "comment deleted",
			change: func(t *testing.T, b *DataStore, locator store.Locator) {
				require.NoError(t, b.Delete(locator, "id-pics", store.SoftDelete))
			},
			cleaned: []string{kept, removed, unused}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			eng := prepStoreEngine(t)
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				imgStore := &image.FileSystem{Location: filepath.Join(dir, "images"), Staging: filepath.Join(dir, "staging")}
				imgSvc := image.NewService(imgStore, image.ServiceParams{EditDuration: editDuration, ImageAPI: "/api/v1/picture/"})
				var failing atomic.Bool
				flaky := &unreadableEngine{Interface: eng, failing: &failing}
				b := &DataStore{Engine: flaky, EditDuration: editDuration, AdminStore: admin.NewStaticKeyStore("secret 123"),
					ImageService: imgSvc}

				for _, id := range []string{kept, removed, unused} {
					require.NoError(t, imgStore.Save(id, []byte("img")))
					staged := filepath.Join(imgStore.Staging, id)
					require.NoError(t, os.Chtimes(staged, time.Now(), time.Now())) // the clock of the test, not the real one
				}
				locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
				_, err := b.Create(store.Comment{ID: "id-pics", Text: img(kept) + img(removed), Locator: locator,
					User: store.User{ID: "user1", Name: "user name"}})
				require.NoError(t, err)
				if tt.change != nil {
					tt.change(t, b, locator)
				}

				failing.Store(true)
				ctx, cancel := context.WithCancel(t.Context())
				var wg sync.WaitGroup
				wg.Go(func() { imgSvc.Cleanup(ctx) })
				time.Sleep(4 * editDuration) // the commit after one, the cleanups after 1.5 and 3
				cancel()
				wg.Wait()
				imgSvc.Close(context.Background())

				for _, id := range tt.saved {
					assert.FileExists(t, filepath.Join(imgStore.Location, id), "saved")
				}
				for _, id := range tt.cleaned {
					_, err := imgStore.Load(id)
					assert.Error(t, err, "%s is removed", id)
				}
			})
		})
	}
}

// unreadableEngine is an engine that can't read a comment while failing is set, as a remote one that is down
type unreadableEngine struct {
	engine.Interface
	failing *atomic.Bool
}

func (e *unreadableEngine) Get(req engine.GetRequest) (store.Comment, error) {
	if e.failing.Load() {
		return store.Comment{}, errors.New("store is down")
	}
	return e.Interface.Get(req)
}

// stalledImageStore is a file system store whose commits hang until release is closed and fail then
type stalledImageStore struct {
	*image.FileSystem
	stalled chan string // gets the id of each commit that hangs
	release chan struct{}
}

func (s *stalledImageStore) Commit(id string) error {
	s.stalled <- id
	<-s.release
	return errors.New("stalled")
}
