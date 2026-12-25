package service

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
)

func TestService_GetMetas(t *testing.T) {
	// two comments for https://radio-t.com
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticKeyStore("secret 123")}

	um, pm, err := b.Metas("radio-t")
	require.NoError(t, err)
	assert.Equal(t, 0, len(um))
	assert.Equal(t, 0, len(pm))

	assert.NoError(t, b.SetVerified("radio-t", "user1", true))
	assert.NoError(t, b.SetBlock("radio-t", "user1", true, time.Hour))
	assert.NoError(t, b.SetBlock("radio-t", "user2", true, time.Hour))
	assert.NoError(t, b.SetReadOnly(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, true))

	// set email for one existing and one non-existing user
	req := engine.UserDetailRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user2", Detail: engine.UserEmail, Update: "test@example.org"}
	value, err := b.Engine.UserDetail(req)
	assert.NoError(t, err)
	assert.Equal(t, []engine.UserDetailEntry{{UserID: "user2", Email: "test@example.org"}}, value)
	req.UserID = "user3"
	value, err = b.Engine.UserDetail(req)
	assert.NoError(t, err)
	assert.Equal(t, []engine.UserDetailEntry{{UserID: "user3", Email: "test@example.org"}}, value)

	um, pm, err = b.Metas("radio-t")
	require.NoError(t, err)

	require.Equal(t, 3, len(um))
	assert.Equal(t, "user1", um[0].ID)
	assert.Equal(t, true, um[0].Verified)
	assert.Equal(t, engine.UserDetailEntry{Email: ""}, um[0].Details)
	assert.Equal(t, true, um[0].Blocked.Status)
	assert.Equal(t, false, um[1].Verified)
	assert.Equal(t, true, um[1].Blocked.Status)
	assert.Equal(t, "test@example.org", um[1].Details.Email)
	assert.Equal(t, "user3", um[2].ID)
	assert.Equal(t, "test@example.org", um[2].Details.Email)

	require.Equal(t, 1, len(pm))
	assert.Equal(t, "https://radio-t.com", pm[0].URL)
	assert.Equal(t, true, pm[0].ReadOnly)
}

func TestService_SetMetas(t *testing.T) {
	// two comments for https://radio-t.com
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticKeyStore("secret 123")}
	umetas := []UserMetaData{}
	pmetas := []PostMetaData{}
	err := b.SetMetas("radio-t", umetas, pmetas)
	assert.NoError(t, err, "empty metas")

	um1 := UserMetaData{ID: "user1", Verified: true, Details: engine.UserDetailEntry{Email: "test@example.org",
		GithubAccount: "github_account", Website: "https://example.org/me"}}
	um2 := UserMetaData{ID: "user2"}
	um2.Blocked.Status = true
	um2.Blocked.Until = time.Now().AddDate(0, 1, 1)
	um3 := UserMetaData{ID: "user3", Details: engine.UserDetailEntry{Website: "https://example.com"}}

	pmetas = []PostMetaData{{URL: "https://radio-t.com", ReadOnly: true}}
	err = b.SetMetas("radio-t", []UserMetaData{um1, um2, um3}, pmetas)
	assert.NoError(t, err)
	website, err := b.GetUserWebsite("radio-t", "user1")
	require.NoError(t, err)
	assert.Equal(t, "https://example.org/me", website)
	website, err = b.GetUserWebsite("radio-t", "user3")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com", website, "website of a user without comments")
	website, err = b.GetUserWebsite("radio-t", "user2")
	require.NoError(t, err)
	assert.Empty(t, website)

	um4 := UserMetaData{ID: "user4", Details: engine.UserDetailEntry{Website: "javascript:alert(1)"}}
	err = b.SetMetas("radio-t", []UserMetaData{um4}, nil)
	require.ErrorIs(t, err, ErrInvalidWebsite, "invalid website is reported, not dropped silently")
	assert.Contains(t, err.Error(), "user4")
	website, err = b.GetUserWebsite("radio-t", "user4")
	require.NoError(t, err)
	assert.Empty(t, website)

	assert.True(t, b.IsReadOnly(store.Locator{SiteID: "radio-t", URL: "https://radio-t.com"}))
	assert.True(t, b.IsVerified("radio-t", "user1"))
	assert.True(t, b.IsBlocked("radio-t", "user2"))
	val, err := b.Engine.UserDetail(engine.UserDetailRequest{Locator: store.Locator{SiteID: "radio-t"}, UserID: "user1", Detail: engine.UserEmail})
	assert.NoError(t, err)
	assert.Equal(t, []engine.UserDetailEntry{{UserID: "user1", Email: "test@example.org"}}, val)
	account, err := b.GetUserGithubAccount("radio-t", "user1")
	assert.NoError(t, err)
	assert.Equal(t, "github_account", account, "the github account is restored too")
}

// TestService_MetasKeepEveryUserDetail restores into another store what Metas returned, as a backup does. The entry is
// filled by reflection, so a detail added to it and forgotten in UserDetailEntry.Field or SetMetas fails here
func TestService_MetasKeepEveryUserDetail(t *testing.T) {
	entry := engine.UserDetailEntry{}
	fields := reflect.ValueOf(&entry).Elem()
	for i := range fields.NumField() {
		require.Equal(t, reflect.String, fields.Field(i).Kind(), "set a value for %s here", fields.Type().Field(i).Name)
		fields.Field(i).SetString("https://example.com/" + strings.ToLower(fields.Type().Field(i).Name)) // valid as a website too
	}
	entry.UserID = "user1"
	want := []UserMetaData{{ID: "user1", Details: entry}}

	first := DataStore{Engine: prepStoreEngine(t), AdminStore: admin.NewStaticKeyStore("secret 123")}
	require.NoError(t, first.SetMetas("radio-t", want, nil))
	saved, _, err := first.Metas("radio-t")
	require.NoError(t, err)
	assert.Equal(t, want, saved)

	second := DataStore{Engine: prepStoreEngine(t), AdminStore: admin.NewStaticKeyStore("secret 123")}
	require.NoError(t, second.SetMetas("radio-t", saved, nil))
	restored, _, err := second.Metas("radio-t")
	require.NoError(t, err)
	assert.Equal(t, want, restored)
}

func TestService_SetMetasExpiredBlock(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}

	expired := UserMetaData{ID: "user1"}
	expired.Blocked.Status = true
	expired.Blocked.Until = time.Now().Add(-time.Hour)
	permanent := UserMetaData{ID: "user2"} // no end time, as an export without one carries it
	permanent.Blocked.Status = true

	require.NoError(t, b.SetMetas("radio-t", []UserMetaData{expired, permanent}, nil))
	assert.False(t, b.IsBlocked("radio-t", "user1"), "a block that ran out before the restore stays out")
	assert.True(t, b.IsBlocked("radio-t", "user2"), "a block without an end time stays permanent")
	blocked, err := b.BlockedUsers("radio-t")
	require.NoError(t, err)
	require.Len(t, blocked, 1)
	assert.Equal(t, "user2", blocked[0].ID)
}

func TestService_MetasKeepsReadOnlyPostWithoutComments(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
	empty := store.Locator{SiteID: "radio-t", URL: "https://radio-t.com/closed-before-comments"}
	require.NoError(t, b.SetReadOnly(empty, true))
	require.NoError(t, b.SetReadOnly(store.Locator{SiteID: "radio-t", URL: "https://radio-t.com"}, true))

	_, pmetas, err := b.Metas("radio-t")
	require.NoError(t, err)
	assert.ElementsMatch(t, []PostMetaData{{URL: "https://radio-t.com", ReadOnly: true}, {URL: empty.URL, ReadOnly: true}}, pmetas,
		"both read-only posts, each once, the one without comments too")
}

func TestService_ListedFlagsOfAnotherType(t *testing.T) {
	eng := &engine.InterfaceMock{
		ListFlagsFunc: func(req engine.FlagRequest) ([]any, error) {
			if req.Flag == engine.Blocked {
				return []any{"user1"}, nil // a remote store answering with ids
			}
			return []any{store.BlockedUser{ID: "user1"}}, nil
		},
		InfoFunc: func(engine.InfoRequest) ([]store.PostInfo, error) { return nil, nil },
	}
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123")}
	require.NotPanics(t, func() {
		_, err := b.BlockedUsers("radio-t")
		require.Error(t, err, "an entry of the wrong type is an error")
	})

	eng.ListFlagsFunc = func(req engine.FlagRequest) ([]any, error) {
		if req.Flag == engine.Blocked {
			return []any{}, nil
		}
		return []any{store.BlockedUser{ID: "user1"}}, nil // records for verified users
	}
	require.NotPanics(t, func() {
		_, _, err := b.Metas("radio-t")
		require.Error(t, err, "an entry of the wrong type is an error")
	})
}
