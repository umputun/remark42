package migrator

import (
	"bytes"
	"fmt"
	"image/color"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/safehttp"
	"github.com/umputun/remark42/backend/app/store"
)

// the example from Gravatar's documentation, and the address the sign-in builds for it
func TestGravatarHash(t *testing.T) {
	assert.Equal(t, "0bc83cb571cd1c50ba6f3e8a78ef1346", gravatarHash(" MyEmailAddress@example.com "))
	assert.Equal(t, "https://www.gravatar.com/avatar/0bc83cb571cd1c50ba6f3e8a78ef1346?d=404&s=80",
		gravatarAvatarURL+gravatarHash("myemailaddress@example.com")+gravatarAvatarOptions)
	assert.Equal(t, "https://www.gravatar.com/avatar/", newGravatarAvatars(nil).baseURL, "production asks Gravatar itself")
}

// wpTestComment renders one comment of a WordPress export
func wpTestComment(id, author, email, approved, commentType, date string) string {
	return `<wp:comment><wp:comment_id>` + id + `</wp:comment_id><wp:comment_author><![CDATA[` + author + `]]></wp:comment_author>` +
		`<wp:comment_author_email><![CDATA[` + email + `]]></wp:comment_author_email>` +
		`<wp:comment_date_gmt>` + date + `</wp:comment_date_gmt><wp:comment_content>text ` + id + `</wp:comment_content>` +
		`<wp:comment_approved>` + approved + `</wp:comment_approved><wp:comment_type>` + commentType + `</wp:comment_type>` +
		`<wp:comment_parent>0</wp:comment_parent></wp:comment>`
}

func TestWordPress_ImportAvatars(t *testing.T) {
	hosts := newPhotoHosts(t)
	ds := newImportStore(t, "test")
	_, err := ds.Create(store.Comment{ID: "old", Text: "old comment", User: store.User{ID: "old_user", Name: "Old"},
		Locator: store.Locator{SiteID: "test", URL: "https://example.com/old"}, Timestamp: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)})
	require.NoError(t, err)

	gravatar := func(email string) string { return "http://203.0.113.1/avatar/" + gravatarHash(email) + "?d=404&s=80" }
	alice := testPNG(t, color.RGBA{R: 255, A: 255})
	var oldWhileFetching atomic.Int64
	hosts.handle(gravatar("alice@example.com"), func(w http.ResponseWriter, _ *http.Request) {
		n, e := ds.Count(store.Locator{SiteID: "test", URL: "https://example.com/old"})
		if e == nil {
			oldWhileFetching.Store(int64(n))
		}
		_, _ = w.Write(alice)
	})
	hosts.serve(gravatar("alice2@example.com"), testPNG(t, color.RGBA{G: 255, A: 255})) // never requested
	// Dave's address has no picture: Gravatar answers 404, which the stand-in does for any address it does not serve

	export := `<rss><channel><wp:wxr_version>1.2</wp:wxr_version><item><title>Post</title><link>https://example.com/p1</link>` +
		wpTestComment("1", "Alice", "alice@example.com", "1", "comment", "2020-01-01 10:00:01") +
		wpTestComment("2", "Alice", "alice2@example.com", "1", "comment", "2020-01-01 10:00:02") +
		wpTestComment("3", "Bob", "bob@example.com", "0", "comment", "2020-01-01 10:00:03") +
		wpTestComment("4", "Carol", "", "1", "comment", "2020-01-01 10:00:04") +
		wpTestComment("5", "Dave", " Dave@Example.COM ", "1", "", "2020-01-01 10:00:05") +
		wpTestComment("6", "Eve", "eve@example.com", "1", "pingback", "2020-01-01 10:00:06") +
		`</item></channel></rss>`

	proxy := &avatar.Proxy{L: logger.NoOp, Store: avatar.NewLocalFS(t.TempDir()), URL: "https://remark42.example.com",
		RoutePath: "/api/v1/avatar"}
	gravatars := newGravatarAvatars(proxy)
	gravatars.baseURL = "http://203.0.113.1/avatar/"
	var waits []time.Duration
	gravatars.sleep = func(d time.Duration) { waits = append(waits, d) }
	size, err := (&WordPress{DataStore: ds, Avatars: proxy, gravatars: gravatars}).Import(strings.NewReader(export), "test")
	require.NoError(t, err)
	assert.Equal(t, 4, size)

	get := func(id string) store.Comment {
		c, e := ds.Get(store.Locator{SiteID: "test", URL: "https://example.com/p1"}, id, adminUser)
		require.NoError(t, e)
		return c
	}
	assert.Equal(t, alice, served(t, proxy, get("1").User.Picture), "alice's Gravatar picture is stored and served by remark42")
	assert.Equal(t, get("1").User.Picture, get("2").User.Picture, "a commenter takes the picture of the first email")
	assert.Empty(t, get("4").User.Picture, "a commenter without an email gets no picture")
	assert.Empty(t, get("5").User.Picture, "an address without a Gravatar picture gets none")
	assert.Equal(t, []string{gravatar("alice@example.com"), gravatar("dave@example.com")}, hosts.requested(),
		"one request a commenter, by the trimmed lower-cased email, for comments the import keeps only")
	assert.Equal(t, []time.Duration{gravatarPause}, waits, "requests are paced")
	assert.Equal(t, int64(1), oldWhileFetching.Load(), "the site keeps its comments while pictures are fetched")
	count, err := ds.Count(store.Locator{SiteID: "test", URL: "https://example.com/old"})
	require.NoError(t, err)
	assert.Zero(t, count, "the import replaces the site's comments")
}

// without an avatar saver nothing is requested and comments come without pictures, as before, even with
// a fetcher set up
func TestWordPress_ImportWithoutAvatars(t *testing.T) {
	hosts := newPhotoHosts(t)
	ds := newImportStore(t, "test")
	export := `<rss><channel><wp:wxr_version>1.2</wp:wxr_version><item><title>Post</title><link>https://example.com/p1</link>` +
		wpTestComment("1", "Alice", "alice@example.com", "1", "comment", "2020-01-01 10:00:01") + `</item></channel></rss>`
	hosts.serve("http://203.0.113.1/avatar/"+gravatarHash("alice@example.com")+"?d=404&s=80", testPNG(t, color.RGBA{R: 255, A: 255}))
	gravatars := newGravatarAvatars(&avatar.Proxy{L: logger.NoOp, Store: avatar.NewLocalFS(t.TempDir()), URL: "https://remark42.example.com",
		RoutePath: "/api/v1/avatar"})
	gravatars.baseURL = "http://203.0.113.1/avatar/"
	size, err := (&WordPress{DataStore: ds, gravatars: gravatars}).Import(strings.NewReader(export), "test")
	require.NoError(t, err)
	assert.Equal(t, 1, size)
	c, err := ds.Get(store.Locator{SiteID: "test", URL: "https://example.com/p1"}, "1", adminUser)
	require.NoError(t, err)
	assert.Empty(t, c.User.Picture)
	assert.Empty(t, hosts.requested())
}

// a WordPress user id comes from the name alone, and the avatar store is shared by every site: an import
// on one site must leave another site's commenter of the same name with their own picture
func TestWordPress_AvatarsKeptApartBySite(t *testing.T) {
	hosts := newPhotoHosts(t)
	gravatar := func(email string) string { return "http://203.0.113.1/avatar/" + gravatarHash(email) + "?d=404&s=80" }
	red, blue := testPNG(t, color.RGBA{R: 255, A: 255}), testPNG(t, color.RGBA{B: 255, A: 255})
	hosts.serve(gravatar("john@a.example"), red)
	hosts.serve(gravatar("john@b.example"), blue)
	export := func(email string) string {
		return `<rss><channel><wp:wxr_version>1.2</wp:wxr_version><item><title>Post</title><link>https://example.com/p1</link>` +
			wpTestComment("1", "John", email, "1", "comment", "2020-01-01 10:00:01") + `</item></channel></rss>`
	}

	proxy := &avatar.Proxy{L: logger.NoOp, Store: avatar.NewLocalFS(t.TempDir()), URL: "https://remark42.example.com",
		RoutePath: "/api/v1/avatar"}
	gravatars := newGravatarAvatars(proxy)
	gravatars.baseURL = "http://203.0.113.1/avatar/"
	gravatars.sleep = func(time.Duration) {}
	wp := &WordPress{Avatars: proxy, gravatars: gravatars}
	userID := "wordpress_" + store.EncodeID("John")

	onA := wp.fetchAvatars(strings.NewReader(export("john@a.example")), "site-a")
	onB := wp.fetchAvatars(strings.NewReader(export("john@b.example")), "site-b")
	require.Contains(t, onA, userID)
	require.Contains(t, onB, userID)
	assert.NotEqual(t, onA[userID], onB[userID])
	assert.Equal(t, red, served(t, proxy, onA[userID]), "site a keeps its John's picture after site b's import")
	assert.Equal(t, blue, served(t, proxy, onB[userID]))
}

// every request goes to Gravatar, so a name that does not resolve, or resolves to an address safehttp
// refuses, is the host out of reach: the fetching stops after avatarMaxFailures of them
func TestGravatarAvatars_UnreachableHostStops(t *testing.T) {
	redirect := func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"ftp://example.com/x"}},
			Body: http.NoBody, Request: r}, nil
	}
	for name, answer := range map[string]func(*http.Request) (*http.Response, error){
		"not found": func(*http.Request) (*http.Response, error) {
			return nil, &net.DNSError{Err: "no such host", Name: "www.gravatar.com", IsNotFound: true}
		},
		"private address": func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("dial: %w", safehttp.ErrPrivateAddress)
		},
		"redirect refused": redirect,
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			gravatars := newGravatarAvatars(&avatar.Proxy{L: logger.NoOp, Store: avatar.NewLocalFS(t.TempDir()),
				URL: "https://remark42.example.com", RoutePath: "/api/v1/avatar"})
			gravatars.sleep = func(time.Duration) {}
			gravatars.transport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return answer(r)
			})
			users := make([]gravatarJob, 0, avatarMaxFailures+3)
			for i := range avatarMaxFailures + 3 {
				id := fmt.Sprintf("u%d", i)
				users = append(users, gravatarJob{key: id, userID: id, email: id + "@example.com"})
			}
			assert.Empty(t, gravatars.fetch(users))
			assert.Equal(t, int64(avatarMaxFailures), calls.Load())
		})
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// most commenters' addresses have no Gravatar picture, and each of them is a 404: a run of them is an answer
// about each address, not Gravatar out of reach, and the fetching goes on to the next commenter
func TestGravatarAvatars_MissingPicturesDoNotStop(t *testing.T) {
	proxy := &avatar.Proxy{L: logger.NoOp, Store: avatar.NewLocalFS(t.TempDir()), URL: "https://remark42.example.com",
		RoutePath: "/api/v1/avatar"}
	gravatars := newGravatarAvatars(proxy)
	gravatars.sleep = func(time.Duration) {}
	picture := testPNG(t, color.RGBA{G: 255, A: 255})
	last := "u" + fmt.Sprint(avatarMaxFailures+1)
	gravatars.transport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, gravatarHash(last+"@example.com")) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(picture)), Request: r}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Request: r}, nil
	})
	users := make([]gravatarJob, 0, avatarMaxFailures+2)
	for i := range avatarMaxFailures + 2 {
		id := fmt.Sprintf("u%d", i)
		users = append(users, gravatarJob{key: id, userID: id, email: id + "@example.com"})
	}
	stored := gravatars.fetch(users)
	require.Contains(t, stored, last, "the commenter after a run of 404s is still asked for")
	assert.Equal(t, picture, served(t, proxy, stored[last]))
	assert.Len(t, stored, 1)
}
