package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
)

func TestService_ReadSanitizesStoredSummary(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
	defer b.Close()

	// a summary stored before edits cleaned it
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	const raw = `<script>alert(1)</script><b>why</b> & "how"`
	const clean = `why &amp; "how"`
	c, err := b.Engine.Get(getReq(locator, "id-1"))
	require.NoError(t, err)
	c.Edit = &store.Edit{Timestamp: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Summary: raw}
	require.NoError(t, b.Engine.Update(c))

	summaryOf := func(t *testing.T, cc []store.Comment) string {
		t.Helper()
		for _, c := range cc {
			if c.ID == "id-1" {
				require.NotNil(t, c.Edit)
				return c.Edit.Summary
			}
		}
		require.FailNow(t, "id-1 not in the result")
		return ""
	}

	got, err := b.Get(locator, "id-1", store.User{})
	require.NoError(t, err)
	require.NotNil(t, got.Edit)
	assert.Equal(t, clean, got.Edit.Summary, "Get")

	cc, err := b.Find(locator, "time", store.User{})
	require.NoError(t, err)
	assert.Equal(t, clean, summaryOf(t, cc), "Find")

	cc, err = b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)
	assert.Equal(t, clean, summaryOf(t, cc), "Last")

	cc, err = b.User("radio-t", "user1", 0, 0, store.User{})
	require.NoError(t, err)
	assert.Equal(t, clean, summaryOf(t, cc), "User")

	c, err = b.Engine.Get(getReq(locator, "id-1"))
	require.NoError(t, err)
	assert.Equal(t, raw, c.Edit.Summary, "reading does not rewrite the stored record")
}

// comments stored by a release that marked links nofollow only, or kept opener on an area, are read back with ugc
// and without opener
func TestService_ReadMarksStoredLinksUGC(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticStore("secret 123", nil, []string{"user2"}, "user@email.com")}

	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	_, err := b.Engine.Create(store.Comment{ID: "stored", Text: `see <a href="http://radio-t.com" rel="nofollow">link</a>` +
		`<map name="m"><area href="http://radio-t.com" rel="opener nofollow ugc"></map>`,
		Timestamp: time.Date(2017, 12, 20, 15, 18, 24, 0, time.UTC), Locator: locator,
		User: store.User{ID: "user1", Name: "user name"}}) // written directly, as an earlier release stored it
	require.NoError(t, err)
	want := `see <a href="http://radio-t.com" rel="nofollow ugc">link</a>` +
		`<map name="m"><area href="http://radio-t.com" rel="nofollow ugc"></map>`

	res, err := b.Find(locator, "time", store.User{})
	require.NoError(t, err)
	require.Len(t, res, 3)
	assert.Equal(t, want, res[2].Text, "find")

	c, err := b.Get(locator, "stored", store.User{})
	require.NoError(t, err)
	assert.Equal(t, want, c.Text, "get")
}

// every read of comments passes their text through ImageURLSigner, and the text stays as stored
func TestService_ReadSignsImageURLs(t *testing.T) {
	eng := prepStoreEngine(t)
	const stored = `<img src="https://remark42.example.com/api/v1/img?src=aHR0cDovL3gueS9wLnBuZw=="/>`
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticStore("secret 123", nil, []string{"user2"}, "user@email.com"),
		ImageURLSigner: signerFunc(func(text string) string { return strings.ReplaceAll(text, `=="`, `==&amp;sig=s"`) })}
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	_, err := b.Engine.Create(store.Comment{ID: "stored", Text: stored, Timestamp: time.Date(2017, 12, 20, 15, 18, 24, 0, time.UTC),
		Locator: locator, User: store.User{ID: "user1", Name: "user name"}})
	require.NoError(t, err)
	want := `<img src="https://remark42.example.com/api/v1/img?src=aHR0cDovL3gueS9wLnBuZw==&amp;sig=s"/>`

	res, err := b.Find(locator, "time", store.User{})
	require.NoError(t, err)
	require.Len(t, res, 3)
	assert.Equal(t, want, res[2].Text, "find")

	res, err = b.FindSince(locator, "time", store.User{}, time.Date(2017, 12, 20, 15, 18, 23, 0, time.UTC))
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Equal(t, want, res[0].Text, "find since")

	c, err := b.Get(locator, "stored", store.User{})
	require.NoError(t, err)
	assert.Equal(t, want, c.Text, "get")

	res, err = b.Last("radio-t", 1, time.Time{}, store.User{})
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Equal(t, want, res[0].Text, "last")

	res, err = b.User("radio-t", "user1", 1, 0, store.User{})
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Equal(t, want, res[0].Text, "user")

	res, err = b.FindRaw(locator)
	require.NoError(t, err)
	require.Len(t, res, 3)
	assert.Equal(t, stored, res[2].Text, "the raw text, which exports read, is not signed")
	raw, err := b.Engine.Get(getReq(locator, "stored"))
	require.NoError(t, err)
	assert.Equal(t, stored, raw.Text, "and the stored text is unchanged")
}

func TestService_alterComment(t *testing.T) {
	engineMock := engine.InterfaceMock{
		FlagFunc: func(engine.FlagRequest) (bool, error) {
			return false, nil
		},
	}
	svc := DataStore{Engine: &engineMock}

	r := svc.alterComment(store.Comment{ID: "123", User: store.User{IP: "127.0.0.1", ID: "devid"},
		Locator: store.Locator{URL: "http://example.com?foo=bar"}},
		store.User{Name: "dev", ID: "devid", Admin: false})
	assert.Equal(t, store.Comment{ID: "123", User: store.User{IP: "", ID: "devid"},
		Locator: store.Locator{URL: "http://example.com?foo=bar"}}, r, "ip cleaned")
	r = svc.alterComment(store.Comment{ID: "123", User: store.User{IP: "127.0.0.1", ID: "devid"}},
		store.User{Name: "dev", ID: "devid", Admin: true})
	assert.Equal(t, store.Comment{ID: "123", User: store.User{IP: "127.0.0.1", ID: "devid"}}, r, "ip not cleaned")
	assert.Equal(t, 4, len(engineMock.FlagCalls()))
	assert.Equal(t, engine.FlagRequest{Flag: engine.Blocked, UserID: "devid"}, engineMock.FlagCalls()[0].Req)
	assert.Equal(t, engine.FlagRequest{Flag: engine.Verified, UserID: "devid"}, engineMock.FlagCalls()[1].Req)
	assert.Equal(t, engine.FlagRequest{Flag: engine.Blocked, UserID: "devid"}, engineMock.FlagCalls()[2].Req)
	assert.Equal(t, engine.FlagRequest{Flag: engine.Verified, UserID: "devid"}, engineMock.FlagCalls()[3].Req)

	first := true
	engineMock = engine.InterfaceMock{
		FlagFunc: func(engine.FlagRequest) (bool, error) {
			if first {
				first = false
				return false, nil
			}
			return true, nil
		},
	}
	svc = DataStore{Engine: &engineMock}
	r = svc.alterComment(store.Comment{ID: "123", User: store.User{IP: "127.0.0.1", ID: "devid", Verified: true}},
		store.User{Name: "dev", ID: "devid", Admin: false})
	assert.Equal(t, store.Comment{ID: "123", User: store.User{IP: "", ID: "devid", Verified: true}}, r, "verified set")
	assert.Equal(t, 2, len(engineMock.FlagCalls()))
	assert.Equal(t, engine.FlagRequest{Flag: engine.Blocked, UserID: "devid"}, engineMock.FlagCalls()[0].Req)
	assert.Equal(t, engine.FlagRequest{Flag: engine.Verified, UserID: "devid"}, engineMock.FlagCalls()[1].Req)

	first = true
	engineMock = engine.InterfaceMock{
		FlagFunc: func(engine.FlagRequest) (bool, error) {
			if first {
				first = false
				return true, nil
			}
			return false, nil
		},
	}
	svc = DataStore{Engine: &engineMock}
	r = svc.alterComment(store.Comment{ID: "123", User: store.User{IP: "127.0.0.1", ID: "devid", Verified: true},
		Locator: store.Locator{URL: "javascript:alert('XSS1')"}},
		store.User{Name: "dev", ID: "devid", Admin: false})
	assert.Equal(t, store.Comment{ID: "123", User: store.User{IP: "", Verified: true, Blocked: true, ID: "devid"},
		Deleted: false}, r, "blocked")
	assert.Equal(t, 1, len(engineMock.FlagCalls()))
	assert.Equal(t, engine.FlagRequest{Flag: engine.Blocked, UserID: "devid"}, engineMock.FlagCalls()[0].Req)
}

// a comment deleted before SetDeleted cleared the title keeps it in the store, readers must not get it
func TestService_alterCommentDeletedTitle(t *testing.T) {
	engineMock := engine.InterfaceMock{
		FlagFunc: func(engine.FlagRequest) (bool, error) { return false, nil },
	}
	svc := DataStore{Engine: &engineMock}

	for _, user := range []store.User{{}, {ID: "devid"}, {ID: "admin", Admin: true}} {
		r := svc.alterComment(store.Comment{ID: "123", PostTitle: "some title", Deleted: true}, user)
		assert.Empty(t, r.PostTitle, "title of a deleted comment is dropped for %+v", user)
		r = svc.alterComment(store.Comment{ID: "123", PostTitle: "some title"}, user)
		assert.Equal(t, "some title", r.PostTitle, "title of a live comment is kept for %+v", user)
	}
}

func TestService_alterCommentsFlagCaching(t *testing.T) {
	t.Run("repeated user looked up once", func(t *testing.T) {
		engineMock := engine.InterfaceMock{
			FlagFunc: func(engine.FlagRequest) (bool, error) { return false, nil },
		}
		svc := DataStore{Engine: &engineMock}

		comments := make([]store.Comment, 0, 5)
		for i := range 5 {
			comments = append(comments, store.Comment{ID: fmt.Sprintf("c%d", i),
				User: store.User{ID: "u1"}, Locator: store.Locator{SiteID: "site1"}})
		}
		svc.alterComments(comments, store.User{ID: "u1"})

		// one Blocked + one Verified lookup for the single user, not two per comment
		assert.Equal(t, 2, len(engineMock.FlagCalls()), "5 comments by one user -> 2 flag lookups")
	})

	t.Run("distinct users looked up per user", func(t *testing.T) {
		engineMock := engine.InterfaceMock{
			FlagFunc: func(req engine.FlagRequest) (bool, error) {
				return req.Flag == engine.Blocked && req.UserID == "blocked", nil // "blocked" user is blocked
			},
		}
		svc := DataStore{Engine: &engineMock}

		comments := []store.Comment{
			{ID: "c1", User: store.User{ID: "u1"}, Locator: store.Locator{SiteID: "site1"}},
			{ID: "c2", User: store.User{ID: "u1"}, Locator: store.Locator{SiteID: "site1"}},
			{ID: "c3", User: store.User{ID: "blocked"}, Locator: store.Locator{SiteID: "site1"}},
			{ID: "c4", User: store.User{ID: "blocked"}, Locator: store.Locator{SiteID: "site1"}},
		}
		res := svc.alterComments(comments, store.User{ID: "admin", Admin: true})

		// u1: Blocked+Verified (2); blocked user: Blocked only, Verified skipped (1) = 3 total
		assert.Equal(t, 3, len(engineMock.FlagCalls()), "two distinct users -> 3 flag lookups")
		assert.True(t, res[2].User.Blocked && res[3].User.Blocked, "blocked user marked blocked")
		assert.False(t, res[0].User.Blocked, "u1 not blocked")
	})

	t.Run("flag read error is not cached", func(t *testing.T) {
		var blockedCalls int
		engineMock := engine.InterfaceMock{
			FlagFunc: func(req engine.FlagRequest) (bool, error) {
				if req.Flag == engine.Blocked {
					blockedCalls++
					if blockedCalls == 1 {
						return false, fmt.Errorf("transient flag read error")
					}
					return true, nil
				}
				return false, nil
			},
		}
		svc := DataStore{Engine: &engineMock}

		comments := []store.Comment{
			{ID: "c0", User: store.User{ID: "u1"}, Locator: store.Locator{SiteID: "site1"}},
			{ID: "c1", User: store.User{ID: "u1"}, Locator: store.Locator{SiteID: "site1"}},
			{ID: "c2", User: store.User{ID: "u1"}, Locator: store.Locator{SiteID: "site1"}},
		}
		res := svc.alterComments(comments, store.User{ID: "admin", Admin: true})

		// the errored first lookup must not be cached, so the next comment retries and
		// picks up the real blocked state; once it succeeds the result is cached
		assert.False(t, res[0].User.Blocked, "errored lookup treated as not blocked")
		assert.True(t, res[1].User.Blocked, "retry after error picks up blocked state")
		assert.True(t, res[2].User.Blocked, "successful read is cached")
		assert.Equal(t, 2, blockedCalls, "blocked retried once after the error, then cached")
	})
}

// a token's admin flag is set for the site it was issued for, and the open routes accept the token
// for every site of the instance, so on another site the viewer counts as admin only if the admin
// store says so for that site
func TestService_alterCommentAdminPerSite(t *testing.T) {
	engineMock := &engine.InterfaceMock{FlagFunc: func(engine.FlagRequest) (bool, error) { return false, nil }}
	comments := func() []store.Comment {
		return []store.Comment{
			{ID: "a1", User: store.User{ID: "u1", IP: "ip-a1"}, Locator: store.Locator{SiteID: "site-a"}},
			{ID: "b1", User: store.User{ID: "u1", IP: "ip-b1"}, Locator: store.Locator{SiteID: "site-b"}},
			{ID: "b2", User: store.User{ID: "u2", IP: "ip-b2"}, Locator: store.Locator{SiteID: "site-b"}},
		}
	}
	ips := func(cc []store.Comment) []string {
		res := make([]string, len(cc))
		for i, c := range cc {
			res[i] = c.User.IP
		}
		return res
	}
	adminOfA := store.User{ID: "adm", Name: "adm", Admin: true, SiteID: "site-a"}

	t.Run("admin of one site only", func(t *testing.T) {
		as := &admin.StoreMock{AdminsFunc: func(siteID string) ([]string, error) {
			if siteID == "site-a" {
				return []string{"adm"}, nil
			}
			return []string{"other"}, nil
		}}
		svc := DataStore{Engine: engineMock, AdminStore: as}

		res := svc.alterComments(comments(), adminOfA)
		assert.Equal(t, []string{"ip-a1", "", ""}, ips(res), "ip kept on the token's site only")
		require.Len(t, as.AdminsCalls(), 1, "other site's admins read once per listing")
		assert.Equal(t, "site-b", as.AdminsCalls()[0].SiteID)

		c := svc.alterComment(comments()[1], adminOfA)
		assert.Empty(t, c.User.IP, "single comment of the other site")
	})

	t.Run("shared admins see every site as today", func(t *testing.T) {
		as := &admin.StoreMock{AdminsFunc: func(string) ([]string, error) { return []string{"adm"}, nil }}
		svc := DataStore{Engine: engineMock, AdminStore: as}
		res := svc.alterComments(comments(), adminOfA)
		assert.Equal(t, []string{"ip-a1", "ip-b1", "ip-b2"}, ips(res))
	})

	t.Run("admin store error hides ip", func(t *testing.T) {
		as := &admin.StoreMock{AdminsFunc: func(string) ([]string, error) { return nil, errors.New("rpc failed") }}
		svc := DataStore{Engine: engineMock, AdminStore: as}
		res := svc.alterComments(comments(), adminOfA)
		assert.Equal(t, []string{"ip-a1", "", ""}, ips(res))
	})

	t.Run("basic-auth admin sees every site", func(t *testing.T) {
		as := &admin.StoreMock{AdminsFunc: func(string) ([]string, error) { return []string{"other"}, nil }}
		svc := DataStore{Engine: engineMock, AdminStore: as}
		res := svc.alterComments(comments(), store.User{ID: "admin", Name: "admin", Admin: true})
		assert.Equal(t, []string{"ip-a1", "ip-b1", "ip-b2"}, ips(res))
		assert.Empty(t, as.AdminsCalls(), "no lookup for a user without a site")
	})

	t.Run("non-admin sees no ip anywhere", func(t *testing.T) {
		as := &admin.StoreMock{AdminsFunc: func(string) ([]string, error) { return []string{"adm"}, nil }}
		svc := DataStore{Engine: engineMock, AdminStore: as}
		res := svc.alterComments(comments(), store.User{ID: "adm", SiteID: "site-a"})
		assert.Equal(t, []string{"", "", ""}, ips(res))
		assert.Empty(t, as.AdminsCalls(), "the token's flag is not widened by the store")
	})
}

// signerFunc is an ImageURLSigner made of a func
type signerFunc func(string) string

func (f signerFunc) SignURLs(commentHTML string) string { return f(commentHTML) }

func TestService_ReleasedHiddenFromReaders(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
	defer b.Close()

	locator := store.Locator{URL: "https://radio-t.com/p", SiteID: "radio-t"}
	id, err := b.Create(store.Comment{Text: "text", Locator: locator, Released: true, User: store.User{ID: "user1", Name: "user1"}})
	require.NoError(t, err)

	c, err := b.Get(locator, id, store.User{ID: "user2"})
	require.NoError(t, err)
	assert.False(t, c.Released)
	cc, err := b.Find(locator, "time", store.User{ID: "user2"})
	require.NoError(t, err)
	require.Len(t, cc, 1)
	assert.False(t, cc[0].Released)
	stored, err := b.Engine.Get(getReq(locator, id))
	require.NoError(t, err)
	assert.True(t, stored.Released, "the store keeps it")
}
