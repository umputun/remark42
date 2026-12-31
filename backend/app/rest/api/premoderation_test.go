package api

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
)

// mockPremoderationStore implements PremoderationStore for testing.
type mockPremoderationStore struct {
	isVerified     bool
	userComments   []store.Comment
	userPage       int  // the most comments User returns at a time, when set
	ignoreSkip     bool // User returns the first page whatever skip is
	userCalls      int
	userErr        error
	approveErr     error
	approved       store.Comment
	released       []store.Comment
	approvePrev    bool
	approveStatus  bool
	approveLocator store.Locator
	approveID      string
}

func (m *mockPremoderationStore) IsVerified(_, _ string) bool {
	return m.isVerified
}

func (m *mockPremoderationStore) AdminForSite(_ string, user store.User) bool {
	return user.Admin
}

func (m *mockPremoderationStore) User(_, _ string, limit, skip int, _ store.User) ([]store.Comment, error) {
	m.userCalls++
	if m.userErr != nil {
		return nil, m.userErr
	}
	if m.userPage > 0 && m.userPage < limit {
		limit = m.userPage
	}
	if m.ignoreSkip {
		skip = 0
	}
	if skip >= len(m.userComments) {
		return nil, nil
	}
	return m.userComments[skip:min(skip+limit, len(m.userComments))], nil
}

func (m *mockPremoderationStore) ApproveComments(locator store.Locator, id string, approveStatus, approvePrevious bool, _ ...string) (
	comment store.Comment, released []store.Comment, err error) {
	m.approveLocator = locator
	m.approveID = id
	m.approveStatus = approveStatus
	m.approvePrev = approvePrevious
	if m.approveErr != nil {
		return store.Comment{}, nil, m.approveErr
	}
	return m.approved, m.released, nil
}

func TestNewPremoderationStrategy(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected Premoderation
		wantErr  bool
	}{
		{name: "links", input: "links", expected: PremoderationLinks},
		{name: "empty defaults to links", input: "", expected: PremoderationLinks},
		{name: "first", input: "first", expected: PremoderationFirst},
		{name: "all", input: "all", expected: PremoderationAll},
		{name: "none", input: "none", expected: PremoderationNone},
		{name: "case insensitive", input: "LINKS", expected: PremoderationLinks},
		{name: "trimmed", input: "  first  ", expected: PremoderationFirst},
		{name: "unknown", input: "bogus", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := newPremoderationStrategy(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestNewPremoderator(t *testing.T) {
	t.Run("valid strategy", func(t *testing.T) {
		p, err := NewPremoderator("links", &mockPremoderationStore{})
		require.NoError(t, err)
		assert.Equal(t, PremoderationLinks, p.strategy)
	})

	t.Run("invalid strategy", func(t *testing.T) {
		_, err := NewPremoderator("bogus", &mockPremoderationStore{})
		require.Error(t, err)
	})
}

func TestPremoderator_WithPageHosts(t *testing.T) {
	user, admin, verified := store.User{ID: "user1"}, store.User{ID: "admin", Admin: true}, store.User{ID: "user2"}
	hosts := []string{"'self'", "https://blog.example:8443", " *.sub.example:* ", "[2001:db8::1]", "bücher.example/shop"}
	tbl := []struct {
		name    string
		allowed []string
		page    string
		user    store.User
		held    bool
	}{
		{"listed host", hosts, "https://blog.example/post", user, false},
		{"listed host, another port, http and upper case", hosts, "http://BLOG.example:8080/post", user, false},
		{"listed host without a scheme", hosts, "//blog.example/post", user, false},
		{"subdomain of a wildcard", hosts, "https://a.b.sub.example/post", user, false},
		{"listed address", hosts, "http://[2001:db8:0::1]:8080/post", user, false},
		{"listed international name", hosts, "https://xn--bcher-kva.example/post", user, false},
		{"host of remark42", hosts, "https://remark.example:8080/web/", user, false},
		{"listed host after one slash", hosts, "https:/blog.example/post", user, false},
		{"listed host after three slashes", hosts, "///blog.example/post", user, false},
		{"listed host without slashes", hosts, "https:blog.example/post", user, false},
		{"path", hosts, "/post/1", user, false},
		{"id", hosts, "post-1", user, false},

		{"other host", hosts, "https://other.example/post", user, true},
		{"other host without a scheme", hosts, "//other.example/post", user, true},
		{"other host after three slashes", hosts, "///other.example/post", user, true},
		{"other host without slashes", hosts, "https:other.example/post", user, true},
		{"other host after a user name", hosts, "https://blog.example@other.example/post", user, true},
		{"subdomain of a listed host", hosts, "https://a.blog.example/post", user, true},
		{"host that ends like a listed one", hosts, "https://notblog.example/post", user, true},
		{"domain of a wildcard", hosts, "https://sub.example/post", user, true},
		{"mail address", hosts, "mailto:user@blog.example", user, true},
		{"admin", hosts, "https://other.example/post", admin, false},
		{"verified user", hosts, "https://other.example/post", verified, false},

		{"no list", nil, "https://other.example/post", user, false},
		{"empty entry", []string{""}, "https://other.example/post", user, false},
		{"keyword only", []string{"'self'"}, "https://other.example/post", user, false},
		{"schemes of no web page only", []string{"file:", "capacitor:"}, "https://other.example/post", user, false},
		{"scheme of no web page", []string{"https://blog.example", "file:"}, "https://other.example/post", user, true},
		{"path that ends like a scheme", []string{"https://blog.example/docs:"}, "https://other.example/post", user, true},
		{"any host", []string{"https://blog.example", "*"}, "https://other.example/post", user, false},
		{"any host of a scheme", []string{"https://blog.example", " HTTPS:"}, "https://other.example/post", user, false},
		{"any host with a port", []string{"https://blog.example", "https://*:443"}, "https://other.example/post", user, false},
		{"any host of a scheme, with a wildcard", []string{"https://blog.example", "https://*"}, "https://other.example/post", user, false},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			c := store.Comment{Text: "<p>text</p>", User: tt.user, Locator: store.Locator{SiteID: "site1", URL: tt.page}}
			require.Equal(t, tt.page, c.SanitizeAsURL(tt.page), "the address is one a comment can have")
			p, err := NewPremoderator("links", &mockPremoderationStore{isVerified: tt.user.ID == verified.ID})
			require.NoError(t, err)
			got, err := p.newCommentNeedsApproval(c, tt.user)
			require.NoError(t, err)
			assert.False(t, got, "not held without the page hosts")

			p = p.WithPageHosts("https://remark.example/comments", tt.allowed)
			got, err = p.newCommentNeedsApproval(c, tt.user)
			require.NoError(t, err)
			assert.Equal(t, tt.held, got)
		})
	}

	t.Run("author trusted with links", func(t *testing.T) {
		link := `<a href="https://link.example">link</a>`
		p, err := NewPremoderator("links", &mockPremoderationStore{userComments: []store.Comment{{ID: "published", Text: link}}})
		require.NoError(t, err)
		p = p.WithPageHosts("https://remark.example", hosts)
		for page, held := range map[string]bool{"https://blog.example/post": false, "https://other.example/post": true} {
			got, err := p.newCommentNeedsApproval(store.Comment{Text: link, Locator: store.Locator{SiteID: "site1", URL: page}}, user)
			require.NoError(t, err)
			assert.Equal(t, held, got, page)
		}
	})

	for _, strategy := range []string{"none", "first"} {
		t.Run("not under "+strategy, func(t *testing.T) {
			p, err := NewPremoderator(strategy, &mockPremoderationStore{userComments: []store.Comment{{ID: "approved"}}})
			require.NoError(t, err)
			p = p.WithPageHosts("https://remark.example", hosts)
			got, err := p.newCommentNeedsApproval(store.Comment{Locator: store.Locator{SiteID: "site1", URL: "https://other.example"}}, user)
			require.NoError(t, err)
			assert.False(t, got)
		})
	}
}

func TestPremoderateComment(t *testing.T) {
	adminUser := store.User{ID: "admin", Admin: true}
	regularUser := store.User{ID: "user1", SiteID: "site1"}
	verifiedUser := store.User{ID: "user2", SiteID: "site1"}

	t.Run("admin always approved", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationAll, store: &mockPremoderationStore{}}
		c := store.Comment{PendingApproval: true, User: adminUser}
		got, err := p.newCommentNeedsApproval(c, adminUser)
		require.NoError(t, err)
		assert.False(t, got)
	})

	t.Run("links strategy: no link", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		c := store.Comment{Text: "just text", User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, regularUser)
		require.NoError(t, err)
		assert.False(t, got)
	})

	t.Run("links strategy: with link", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		c := store.Comment{Text: `<a href="http://example.com">link</a>`, User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, regularUser)
		require.NoError(t, err)
		assert.True(t, got)
	})

	link := `<a href="http://example.com">link</a>`
	t.Run("links strategy: published comment with a link trusts the user", func(t *testing.T) {
		prev := []store.Comment{{Text: "plain"}, {Text: `<a href="http://other.example.com">approved</a>`}}
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{userComments: prev}}
		c := store.Comment{Text: link, User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, regularUser)
		require.NoError(t, err)
		assert.False(t, got, "a user with a published comment with a link is held again")
	})

	t.Run("links strategy: no published comment with a link", func(t *testing.T) {
		prev := []store.Comment{
			{Text: "plain, published"},
			{Text: link, PendingApproval: true},
			{Text: link, Deleted: true},
		}
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{userComments: prev}}
		c := store.Comment{Text: link, User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, regularUser)
		require.NoError(t, err)
		assert.True(t, got)
	})

	t.Run("links strategy: a store returning short pages", func(t *testing.T) {
		prev := make([]store.Comment, 150)
		for i := range prev {
			prev[i] = store.Comment{Text: "plain"}
		}
		prev[149].Text = link
		ms := &mockPremoderationStore{userComments: prev, userPage: 100}
		p := Premoderator{strategy: PremoderationLinks, store: ms}
		c := store.Comment{Text: link, User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, regularUser)
		require.NoError(t, err)
		assert.False(t, got, "a comment with a link past a short page is not found")
	})

	t.Run("links strategy: a store ignoring skip", func(t *testing.T) {
		ms := &mockPremoderationStore{userComments: []store.Comment{{Text: "plain"}}, ignoreSkip: true}
		p := Premoderator{strategy: PremoderationLinks, store: ms}
		c := store.Comment{Text: link, User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, regularUser)
		require.NoError(t, err)
		assert.True(t, got)
		assert.LessOrEqual(t, ms.userCalls, trustMaxComments, "the search does not stop at its bound")
	})

	t.Run("links strategy: store error", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{userErr: errors.New("db down")}}
		c := store.Comment{Text: link, User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		_, err := p.newCommentNeedsApproval(c, regularUser)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "db down")
	})

	t.Run("links strategy: verified user approved", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{isVerified: true}}
		c := store.Comment{Text: `<a href="http://example.com">link</a>`, User: verifiedUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, verifiedUser)
		require.NoError(t, err)
		assert.False(t, got)
	})

	t.Run("links strategy: admin in comment approved", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		c := store.Comment{Text: `<a href="http://example.com">link</a>`, User: adminUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, adminUser)
		require.NoError(t, err)
		assert.False(t, got)
	})

	t.Run("first strategy: no previous comments", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationFirst, store: &mockPremoderationStore{}}
		c := store.Comment{User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, regularUser)
		require.NoError(t, err)
		assert.True(t, got)
	})

	t.Run("first strategy: previously approved comment exists", func(t *testing.T) {
		prev := []store.Comment{{PendingApproval: false, Deleted: false}}
		p := Premoderator{strategy: PremoderationFirst, store: &mockPremoderationStore{userComments: prev}}
		c := store.Comment{User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, regularUser)
		require.NoError(t, err)
		assert.False(t, got)
	})

	t.Run("first strategy: only pending/deleted previous comments", func(t *testing.T) {
		prev := []store.Comment{
			{PendingApproval: true, Deleted: false},
			{PendingApproval: false, Deleted: true},
		}
		p := Premoderator{strategy: PremoderationFirst, store: &mockPremoderationStore{userComments: prev}}
		c := store.Comment{PendingApproval: true, User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, regularUser)
		require.NoError(t, err)
		assert.True(t, got)
	})

	t.Run("first strategy: store error", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationFirst, store: &mockPremoderationStore{userErr: errors.New("db down")}}
		c := store.Comment{User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		_, err := p.newCommentNeedsApproval(c, regularUser)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "db down")
	})

	t.Run("all strategy: always pending", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationAll, store: &mockPremoderationStore{}}
		c := store.Comment{User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, regularUser)
		require.NoError(t, err)
		assert.True(t, got)
	})

	t.Run("none strategy: always approved", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationNone, store: &mockPremoderationStore{}}
		c := store.Comment{User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.newCommentNeedsApproval(c, regularUser)
		require.NoError(t, err)
		assert.False(t, got)
	})
}

func TestPremoderatorActive(t *testing.T) {
	t.Run("none is not active", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationNone}
		assert.False(t, p.Active())
	})
	t.Run("links is active", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks}
		assert.True(t, p.Active())
	})
	t.Run("first is active", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationFirst}
		assert.True(t, p.Active())
	})
	t.Run("all is active", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationAll}
		assert.True(t, p.Active())
	})
}

func TestPremoderatorVisibleTo(t *testing.T) {
	admin := store.User{ID: "admin", Admin: true}
	author := store.User{ID: "user1"}
	stranger := store.User{ID: "user2"}

	t.Run("approved comment visible to all", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		c := store.Comment{PendingApproval: false, User: author}
		assert.True(t, p.VisibleTo(c, stranger))
	})

	t.Run("inactive strategy: pending held before is not visible to stranger", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationNone, store: &mockPremoderationStore{}}
		c := store.Comment{PendingApproval: true, User: author}
		assert.False(t, p.VisibleTo(c, stranger))
		assert.True(t, p.VisibleTo(c, author))
		assert.True(t, p.VisibleTo(c, admin))
	})

	t.Run("pending visible to admin", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		c := store.Comment{PendingApproval: true, User: author}
		assert.True(t, p.VisibleTo(c, admin))
	})

	t.Run("pending visible to author", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		c := store.Comment{PendingApproval: true, User: author}
		assert.True(t, p.VisibleTo(c, author))
	})

	t.Run("pending not visible to stranger", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		c := store.Comment{PendingApproval: true, User: author}
		assert.False(t, p.VisibleTo(c, stranger))
	})
}

func TestPremoderatorFilterVisibleTo(t *testing.T) {
	admin := store.User{ID: "admin", Admin: true}
	author := store.User{ID: "user1"}
	stranger := store.User{ID: "user2"}

	approved := store.Comment{ID: "1", PendingApproval: false, User: author}
	pending := store.Comment{ID: "2", PendingApproval: true, User: author}

	t.Run("inactive leaves out pending held before", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationNone, store: &mockPremoderationStore{}}
		got := p.FilterVisibleTo([]store.Comment{approved, pending}, stranger)
		require.Len(t, got, 1)
		assert.Equal(t, "1", got[0].ID)
	})

	t.Run("admin sees all", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		got := p.FilterVisibleTo([]store.Comment{approved, pending}, admin)
		assert.Len(t, got, 2)
	})

	t.Run("author sees own pending", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		got := p.FilterVisibleTo([]store.Comment{approved, pending}, author)
		assert.Len(t, got, 2)
	})

	t.Run("stranger sees only approved", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		got := p.FilterVisibleTo([]store.Comment{approved, pending}, stranger)
		assert.Len(t, got, 1)
		assert.Equal(t, "1", got[0].ID)
	})

	t.Run("does not mutate input", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		original := []store.Comment{approved, pending}
		_ = p.FilterVisibleTo(original, stranger)
		assert.Len(t, original, 2)
	})
}

func TestPremoderatorUpdateNeedApproval(t *testing.T) {
	tbl := []struct {
		name     string
		strategy Premoderation
		curr     store.Comment
		edited   store.Comment
		verified bool
		prev     []store.Comment // the author's comments, including held ones
		userErr  error           // the error reading prev
		want     bool
		wantErr  bool
	}{
		{name: "none strategy: no check", strategy: PremoderationNone,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a>`},
			edited: store.Comment{Text: `<a href="https://b.com">y</a>`}, want: false},
		// a published comment with a link trusts its author by itself, so its links can change without a hold and
		// without a look at the author's other comments, which the store error in the last of these cases shows
		{name: "same links", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a>`},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: false},
		{name: "link added", strategy: PremoderationLinks,
			curr:   store.Comment{Text: "text"},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: true},
		{name: "first link added while the store fails", strategy: PremoderationLinks, userErr: errors.New("db down"),
			curr:   store.Comment{Text: "text"},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: true, wantErr: true},
		{name: "link removed", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a>`},
			edited: store.Comment{Text: "text"}, want: false},
		{name: "link changed", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a>`},
			edited: store.Comment{Text: `<a href="https://b.com">x</a>`}, want: false},
		{name: "multiple links same", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a> <a href="https://b.com">y</a>`},
			edited: store.Comment{Text: `<a href="https://b.com">y</a> <a href="https://a.com">x</a>`}, want: false},
		{name: "multiple links one removed", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a> <a href="https://b.com">y</a>`},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: false},
		{name: "one link removed, one added", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a> <a href="https://b.com">y</a>`},
			edited: store.Comment{Text: `<a href="https://a.com">x</a> <a href="https://c.com">z</a>`}, want: false},
		{name: "link path changes case", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com/Abc">x</a>`},
			edited: store.Comment{Text: `<a href="https://a.com/abc">x</a>`}, want: false},
		{name: "link changed while the store fails", strategy: PremoderationLinks, userErr: errors.New("db down"),
			curr:   store.Comment{Text: `<a href="https://a.com">x</a>`},
			edited: store.Comment{Text: `<a href="https://b.com">x</a>`}, want: false},
		{name: "first strategy: no link check", strategy: PremoderationFirst,
			curr:   store.Comment{Text: "text"},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: false},
		{name: "all strategy: same links", strategy: PremoderationAll,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a>`},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: false},
		{name: "all strategy: link changed", strategy: PremoderationAll,
			curr:   store.Comment{Orig: "[x](https://a.com)", Text: `<a href="https://a.com">x</a>`},
			edited: store.Comment{Orig: "[x](https://b.com)", Text: `<a href="https://b.com">x</a>`}, want: true},
		{name: "all strategy: text saved unchanged, stored html differs", strategy: PremoderationAll,
			curr:   store.Comment{Orig: "[x](https://a.com)", Text: `<a href="https://a.com" rel="nofollow ugc">x</a>`},
			edited: store.Comment{Orig: "[x](https://a.com)", Text: `<a href="https://a.com" rel="nofollow">x</a>`}, want: false},
		{name: "all strategy: case of the text changed", strategy: PremoderationAll,
			curr:   store.Comment{Orig: "some text", Text: "some text"},
			edited: store.Comment{Orig: "Some Text", Text: "Some Text"}, want: true},
		// an edit never releases a held comment, one an admin rejected included
		{name: "held, link removed", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a>`, PendingApproval: true},
			edited: store.Comment{Text: "text"}, want: true},
		{name: "rejected, no links before or after", strategy: PremoderationLinks,
			curr:   store.Comment{Text: "text", PendingApproval: true},
			edited: store.Comment{Text: "other text"}, want: true},
		{name: "rejected, verified author", strategy: PremoderationLinks, verified: true,
			curr:   store.Comment{Text: "text", PendingApproval: true},
			edited: store.Comment{Text: "other text"}, want: true},
		{name: "all strategy: held comment saved unchanged", strategy: PremoderationAll,
			curr:   store.Comment{Orig: "text", PendingApproval: true},
			edited: store.Comment{Orig: "text"}, want: true},
		{name: "rejected, admin author", strategy: PremoderationAll,
			curr:   store.Comment{Orig: "text", PendingApproval: true, User: store.User{ID: "admin", Admin: true}},
			edited: store.Comment{Orig: "other text", User: store.User{ID: "admin", Admin: true}}, want: true},
		// an author with a published comment with a link is not held for a new link, and a held comment stays held
		{name: "trusted author adds a link", strategy: PremoderationLinks,
			prev:   []store.Comment{{Text: `<a href="https://z.com">z</a>`}},
			curr:   store.Comment{Text: "text"},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: false},
		{name: "trusted author changes a link of a held comment", strategy: PremoderationLinks,
			prev:   []store.Comment{{Text: `<a href="https://z.com">z</a>`}},
			curr:   store.Comment{Text: `<a href="https://a.com">x</a>`, PendingApproval: true},
			edited: store.Comment{Text: `<a href="https://b.com">x</a>`}, want: true},
		{name: "a held comment gains a link while the store fails", strategy: PremoderationLinks, userErr: errors.New("db down"),
			curr:   store.Comment{Text: "text", PendingApproval: true},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: true},
		{name: "author with held and deleted comments with links adds a link", strategy: PremoderationLinks,
			prev: []store.Comment{{Text: `<a href="https://z.com">z</a>`, PendingApproval: true},
				{Text: `<a href="https://z.com">z</a>`, Deleted: true}, {Text: "plain"}},
			curr:   store.Comment{Text: "text"},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: true},
		{name: "verified author adds a link", strategy: PremoderationLinks, verified: true,
			curr:   store.Comment{Text: "text"},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: false},
		{name: "admin author changes the text", strategy: PremoderationAll,
			curr:   store.Comment{Orig: "text", User: store.User{ID: "admin", Admin: true}},
			edited: store.Comment{Orig: "other text", User: store.User{ID: "admin", Admin: true}}, want: false},
		// the editor's admin status counts as it is now, not as it was when the comment was posted
		{name: "author made admin since posting", strategy: PremoderationAll,
			curr:   store.Comment{Orig: "text", User: store.User{ID: "user1"}},
			edited: store.Comment{Orig: "other text", User: store.User{ID: "user1", Admin: true}}, want: false},
		{name: "author no longer admin", strategy: PremoderationAll,
			curr:   store.Comment{Orig: "text", User: store.User{ID: "user1", Admin: true}},
			edited: store.Comment{Orig: "other text", User: store.User{ID: "user1"}}, want: true},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			p := Premoderator{strategy: tt.strategy,
				store: &mockPremoderationStore{isVerified: tt.verified, userComments: tt.prev, userErr: tt.userErr}}
			got, err := p.UpdateNeedApproval(tt.curr, tt.edited)
			if tt.wantErr {
				require.ErrorIs(t, err, tt.userErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestPremoderatorApproveComment(t *testing.T) {
	loc := store.Locator{SiteID: "site1", URL: "http://example.com/post"}
	approved := store.Comment{ID: "c1", PendingApproval: false}

	t.Run("none strategy rejects a rejection", func(t *testing.T) {
		m := &mockPremoderationStore{approved: approved}
		p := Premoderator{strategy: PremoderationNone, store: m}
		_, _, err := p.ApproveComment(loc, "c1", false)
		require.ErrorIs(t, err, errPremoderationDisabled)
		assert.Empty(t, m.approveID, "the store is not asked to change anything")
	})

	t.Run("none strategy approves a comment held before", func(t *testing.T) {
		m := &mockPremoderationStore{approved: approved}
		p := Premoderator{strategy: PremoderationNone, store: m}
		_, _, err := p.ApproveComment(loc, "c1", true)
		require.NoError(t, err)
		assert.Equal(t, "c1", m.approveID)
		assert.True(t, m.approveStatus)
		assert.False(t, m.approvePrev)
	})

	t.Run("first strategy passes approvePrevious=true", func(t *testing.T) {
		m := &mockPremoderationStore{approved: approved}
		p := Premoderator{strategy: PremoderationFirst, store: m}
		got, released, err := p.ApproveComment(loc, "c1", true)
		require.NoError(t, err)
		assert.Equal(t, approved, got)
		assert.Empty(t, released)
		assert.True(t, m.approvePrev)
		assert.True(t, m.approveStatus)
		assert.Equal(t, loc, m.approveLocator)
		assert.Equal(t, "c1", m.approveID)
	})

	t.Run("links strategy passes approvePrevious=false", func(t *testing.T) {
		m := &mockPremoderationStore{approved: approved}
		p := Premoderator{strategy: PremoderationLinks, store: m}
		_, _, err := p.ApproveComment(loc, "c1", true)
		require.NoError(t, err)
		assert.False(t, m.approvePrev)
	})

	t.Run("all strategy passes approvePrevious=false", func(t *testing.T) {
		m := &mockPremoderationStore{approved: approved}
		p := Premoderator{strategy: PremoderationAll, store: m}
		_, _, err := p.ApproveComment(loc, "c1", false)
		require.NoError(t, err)
		assert.False(t, m.approvePrev)
		assert.False(t, m.approveStatus)
	})

	t.Run("store error propagates", func(t *testing.T) {
		m := &mockPremoderationStore{approveErr: errors.New("boom")}
		p := Premoderator{strategy: PremoderationLinks, store: m}
		_, _, err := p.ApproveComment(loc, "c1", true)
		require.Error(t, err)
		assert.Equal(t, "boom", err.Error())
	})
}

// under "first" the user's earlier approved comment approves a new one however many of their newer comments are
// held, as the held ones take no room in the comments read for it
func TestPremoderateCommentFirstWithManyHeld(t *testing.T) {
	_, srv := startupT(t)
	p, err := NewPremoderator("first", srv.DataService)
	require.NoError(t, err)
	user := store.User{ID: "prolific", Name: "prolific", SiteID: "remark42"}
	locator := store.Locator{SiteID: "remark42", URL: "https://radio-t.com/first"}
	start := time.Now().Add(-time.Hour)
	_, err = srv.DataService.Engine.Create(store.Comment{ID: "approved", Text: "approved", Locator: locator, User: user, Timestamp: start})
	require.NoError(t, err)
	for i := 1; i <= 100; i++ { // rejected by an admin since, so held
		_, err = srv.DataService.Engine.Create(store.Comment{ID: fmt.Sprintf("held-%d", i), Text: "held", Locator: locator,
			User: user, Timestamp: start.Add(time.Duration(i) * time.Second), PendingApproval: true})
		require.NoError(t, err)
	}

	pending, err := p.newCommentNeedsApproval(store.Comment{Text: "new", Locator: locator, User: user, PendingApproval: true}, user)
	require.NoError(t, err)
	assert.False(t, pending, "the earlier approved comment approves the new one")
}

// a user is trusted with links by a published comment with a link however many comments they posted since, while
// one that is held, rejected or deleted does not count, as the store returns them
func TestPremoderateCommentLinksTrust(t *testing.T) {
	_, srv := startupT(t)
	p, err := NewPremoderator("links", srv.DataService)
	require.NoError(t, err)
	locator := store.Locator{SiteID: "remark42", URL: "https://radio-t.com/links"}
	start := time.Now().Add(-time.Hour)
	link := `<a href="https://example.com/">a link</a>`
	create := func(c store.Comment) {
		t.Helper()
		c.Locator = locator
		_, e := srv.DataService.Engine.Create(c)
		require.NoError(t, e)
	}
	premoderate := func(user store.User) bool {
		t.Helper()
		pending, e := p.newCommentNeedsApproval(store.Comment{Text: "new " + link, Locator: locator, User: user}, user)
		require.NoError(t, e)
		return pending
	}

	trusted := store.User{ID: "trusted", Name: "trusted", SiteID: "remark42"}
	create(store.Comment{ID: "approved", Text: link, User: trusted, Timestamp: start})
	for i := 1; i <= trustPageSize+100; i++ { // more than a page of plain comments since
		create(store.Comment{ID: fmt.Sprintf("plain-%d", i), Text: "plain", User: trusted,
			Timestamp: start.Add(time.Duration(i) * time.Millisecond)})
	}
	assert.False(t, premoderate(trusted), "a published comment with a link a page back does not trust the user")

	untrusted := store.User{ID: "untrusted", Name: "untrusted", SiteID: "remark42"}
	create(store.Comment{ID: "held", Text: link, User: untrusted, Timestamp: start, PendingApproval: true})
	create(store.Comment{ID: "deleted", Text: link, User: untrusted, Timestamp: start.Add(time.Second)})
	require.NoError(t, srv.DataService.Delete(locator, "deleted", store.SoftDelete))
	create(store.Comment{ID: "plain", Text: "plain", User: untrusted, Timestamp: start.Add(2 * time.Second)})
	assert.True(t, premoderate(untrusted), "a held or deleted comment with a link trusts the user")

	// an admin's approval of the held comment trusts the user
	_, _, err = p.ApproveComment(locator, "held", true)
	require.NoError(t, err)
	assert.False(t, premoderate(untrusted), "an approved comment with a link does not trust the user")

	// a rejection holds the comment again, and the user with it
	_, _, err = p.ApproveComment(locator, "held", false)
	require.NoError(t, err)
	assert.True(t, premoderate(untrusted), "a rejected comment with a link trusts the user")

	// held comments count towards the bound, so a pile of them ends the search instead of being read through
	piled := store.User{ID: "piled", Name: "piled", SiteID: "remark42"}
	create(store.Comment{ID: "piled-approved", Text: link, User: piled, Timestamp: start})
	for i := 1; i <= trustMaxComments; i++ {
		create(store.Comment{ID: fmt.Sprintf("piled-held-%d", i), Text: link, User: piled, PendingApproval: true,
			Timestamp: start.Add(time.Duration(i) * time.Millisecond)})
	}
	assert.True(t, premoderate(piled), "the search read past the bound through held comments")

}
