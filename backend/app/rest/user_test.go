package rest

import (
	"net/http"
	"testing"

	"github.com/go-pkgz/auth/v2/token"
	"github.com/stretchr/testify/assert"

	"github.com/umputun/remark42/backend/app/store"
)

func TestUser_GetUserInfo(t *testing.T) {
	r, err := http.NewRequest("GET", "http://blah.com", http.NoBody)
	assert.NoError(t, err)
	_, err = GetUserInfo(r)
	assert.Error(t, err, "no user info")

	r = token.SetUserInfo(r, token.User{Name: "test", ID: "id", Audience: "test"})
	u, err := GetUserInfo(r)
	assert.NoError(t, err)
	assert.Equal(t, store.User{Name: "test", ID: "id", SiteID: "test"}, u)
}

func TestUser_MustGetUserInfo(t *testing.T) {
	r, err := http.NewRequest("GET", "http://blah.com", http.NoBody)
	assert.NoError(t, err)
	assert.Panics(t, func() { MustGetUserInfo(r) }, "no user info")

	r = token.SetUserInfo(r, token.User{Name: "test", ID: "id"})
	assert.Equal(t, store.User{Name: "test", ID: "id"}, MustGetUserInfo(r))
}
