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

func (m *mockPremoderationStore) User(_, _ string, _, _ int, _ store.User) ([]store.Comment, error) {
	if m.userErr != nil {
		return nil, m.userErr
	}
	return m.userComments, nil
}

func (m *mockPremoderationStore) ApproveComments(locator store.Locator, id string, approveStatus, approvePrevious bool) (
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

func TestPremoderateComment(t *testing.T) {
	adminUser := store.User{ID: "admin", Admin: true}
	regularUser := store.User{ID: "user1", SiteID: "site1"}
	verifiedUser := store.User{ID: "user2", SiteID: "site1"}

	t.Run("admin always approved", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationAll, store: &mockPremoderationStore{}}
		c := store.Comment{PendingApproval: true, User: adminUser}
		got, err := p.premoderateComment(c, adminUser)
		require.NoError(t, err)
		assert.False(t, got.PendingApproval)
	})

	t.Run("links strategy: no link", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		c := store.Comment{Text: "just text", User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.premoderateComment(c, regularUser)
		require.NoError(t, err)
		assert.False(t, got.PendingApproval)
	})

	t.Run("links strategy: with link", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		c := store.Comment{Text: `<a href="http://example.com">link</a>`, User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.premoderateComment(c, regularUser)
		require.NoError(t, err)
		assert.True(t, got.PendingApproval)
	})

	t.Run("links strategy: verified user approved", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{isVerified: true}}
		c := store.Comment{Text: `<a href="http://example.com">link</a>`, User: verifiedUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.premoderateComment(c, verifiedUser)
		require.NoError(t, err)
		assert.False(t, got.PendingApproval)
	})

	t.Run("links strategy: admin in comment approved", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationLinks, store: &mockPremoderationStore{}}
		c := store.Comment{Text: `<a href="http://example.com">link</a>`, User: adminUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.premoderateComment(c, adminUser)
		require.NoError(t, err)
		assert.False(t, got.PendingApproval)
	})

	t.Run("first strategy: no previous comments", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationFirst, store: &mockPremoderationStore{}}
		c := store.Comment{User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.premoderateComment(c, regularUser)
		require.NoError(t, err)
		assert.True(t, got.PendingApproval)
	})

	t.Run("first strategy: previously approved comment exists", func(t *testing.T) {
		prev := []store.Comment{{PendingApproval: false, Deleted: false}}
		p := Premoderator{strategy: PremoderationFirst, store: &mockPremoderationStore{userComments: prev}}
		c := store.Comment{User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.premoderateComment(c, regularUser)
		require.NoError(t, err)
		assert.False(t, got.PendingApproval)
	})

	t.Run("first strategy: only pending/deleted previous comments", func(t *testing.T) {
		prev := []store.Comment{
			{PendingApproval: true, Deleted: false},
			{PendingApproval: false, Deleted: true},
		}
		p := Premoderator{strategy: PremoderationFirst, store: &mockPremoderationStore{userComments: prev}}
		c := store.Comment{PendingApproval: true, User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.premoderateComment(c, regularUser)
		require.NoError(t, err)
		assert.True(t, got.PendingApproval)
	})

	t.Run("first strategy: store error", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationFirst, store: &mockPremoderationStore{userErr: errors.New("db down")}}
		c := store.Comment{User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		_, err := p.premoderateComment(c, regularUser)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "db down")
	})

	t.Run("all strategy: always pending", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationAll, store: &mockPremoderationStore{}}
		c := store.Comment{User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.premoderateComment(c, regularUser)
		require.NoError(t, err)
		assert.True(t, got.PendingApproval)
	})

	t.Run("none strategy: always approved", func(t *testing.T) {
		p := Premoderator{strategy: PremoderationNone, store: &mockPremoderationStore{}}
		c := store.Comment{User: regularUser, Locator: store.Locator{SiteID: "site1"}}
		got, err := p.premoderateComment(c, regularUser)
		require.NoError(t, err)
		assert.False(t, got.PendingApproval)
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
		want     bool
	}{
		{name: "none strategy: no check", strategy: PremoderationNone,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a>`},
			edited: store.Comment{Text: `<a href="https://b.com">y</a>`}, want: false},
		{name: "same links", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a>`},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: false},
		{name: "link added", strategy: PremoderationLinks,
			curr:   store.Comment{Text: "text"},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: true},
		{name: "link removed", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a>`},
			edited: store.Comment{Text: "text"}, want: false},
		{name: "link changed", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a>`},
			edited: store.Comment{Text: `<a href="https://b.com">x</a>`}, want: true},
		{name: "multiple links same", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a> <a href="https://b.com">y</a>`},
			edited: store.Comment{Text: `<a href="https://b.com">y</a> <a href="https://a.com">x</a>`}, want: false},
		{name: "multiple links one removed", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a> <a href="https://b.com">y</a>`},
			edited: store.Comment{Text: `<a href="https://a.com">x</a>`}, want: false},
		{name: "one link removed, one added", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com">x</a> <a href="https://b.com">y</a>`},
			edited: store.Comment{Text: `<a href="https://a.com">x</a> <a href="https://c.com">z</a>`}, want: true},
		{name: "link path changes case", strategy: PremoderationLinks,
			curr:   store.Comment{Text: `<a href="https://a.com/Abc">x</a>`},
			edited: store.Comment{Text: `<a href="https://a.com/abc">x</a>`}, want: true},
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
		{name: "rejected, admin author", strategy: PremoderationAll,
			curr:   store.Comment{Orig: "text", PendingApproval: true, User: store.User{ID: "admin", Admin: true}},
			edited: store.Comment{Orig: "other text", User: store.User{ID: "admin", Admin: true}}, want: true},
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
			p := Premoderator{strategy: tt.strategy, store: &mockPremoderationStore{isVerified: tt.verified}}
			got, err := p.UpdateNeedApproval(tt.curr, tt.edited)
			require.NoError(t, err)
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

	c, err := p.premoderateComment(store.Comment{Text: "new", Locator: locator, User: user, PendingApproval: true}, user)
	require.NoError(t, err)
	assert.False(t, c.PendingApproval, "the earlier approved comment approves the new one")
}
