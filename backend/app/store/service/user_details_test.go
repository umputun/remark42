package service

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
)

func TestService_UserDetailsOperations(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond,
		AdminStore: admin.NewStaticKeyStore("secret 123")}

	// add single valid entry
	result, err := b.SetUserEmail("radio-t", "u1", "test@example.com")
	assert.NoError(t, err, "No error inserting entry expected")
	assert.Equal(t, "test@example.com", result)
	result, err = b.SetUserTelegram("radio-t", "u1", "test@example.com")
	assert.NoError(t, err, "No error inserting entry expected")
	assert.Equal(t, "test@example.com", result)
	result, err = b.SetUserGithubAccount("radio-t", "u1", "github_account")
	assert.NoError(t, err, "No error inserting entry expected")
	assert.Equal(t, "github_account", result)

	// read valid entry back
	result, err = b.GetUserEmail("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Equal(t, "test@example.com", result)
	result, err = b.GetUserTelegram("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Equal(t, "test@example.com", result)

	result, err = b.GetUserGithubAccount("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Equal(t, "github_account", result)

	// delete existing entry
	err = b.DeleteUserDetail("radio-t", "u1", engine.UserEmail)
	assert.NoError(t, err, "No error deleting entry expected")
	err = b.DeleteUserDetail("radio-t", "u1", engine.UserTelegram)
	assert.NoError(t, err, "No error deleting entry expected")
	result, err = b.GetUserGithubAccount("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Equal(t, "github_account", result, "kept when the other details are deleted")
	_, err = b.SetUserEmail("radio-t", "u1", "test@example.com")
	assert.NoError(t, err)
	err = b.DeleteUserDetail("radio-t", "u1", engine.AllUserDetails)
	assert.NoError(t, err, "No error deleting entry expected")
	result, err = b.GetUserEmail("radio-t", "u1")
	assert.NoError(t, err)
	assert.Empty(t, result, "deleting all details removes the email")
	result, err = b.GetUserGithubAccount("radio-t", "u1")
	assert.NoError(t, err)
	assert.Equal(t, "github_account", result, "and keeps the github account")
	err = b.DeleteUserDetail("radio-t", "u1", engine.UserGithubAccount)
	assert.NoError(t, err, "No error deleting entry expected")
	result, err = b.GetUserGithubAccount("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Empty(t, result)

	// read deleted entry
	result, err = b.GetUserEmail("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Empty(t, result)
	result, err = b.GetUserTelegram("radio-t", "u1")
	assert.NoError(t, err, "No error reading entry expected")
	assert.Empty(t, result)

	// insert entry with invalid site_id
	result, err = b.SetUserEmail("bad-site", "u3", "does_not_matter@example.com")
	assert.Error(t, err, "Site not found")
	assert.Empty(t, result)
	result, err = b.SetUserTelegram("bad-site", "u3", "does_not_matter@example.com")
	assert.Error(t, err, "Site not found")
	assert.Empty(t, result)

	// read entry with invalid site_id
	result, err = b.GetUserEmail("bad-site", "u3")
	assert.Error(t, err, "Site not found")
	assert.Empty(t, result)
	result, err = b.GetUserTelegram("bad-site", "u3")
	assert.Error(t, err, "Site not found")
	assert.Empty(t, result)
}

func TestService_UserWebsite(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, EditDuration: 100 * time.Millisecond, AdminStore: admin.NewStaticKeyStore("secret 123")}

	res, err := b.SetUserWebsite("radio-t", "u1", "example.com/me")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/me", res)

	res, err = b.GetUserWebsite("radio-t", "u1")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/me", res)

	_, err = b.SetUserWebsite("radio-t", "u1", "javascript:alert(1)")
	require.ErrorIs(t, err, ErrInvalidWebsite)
	res, err = b.GetUserWebsite("radio-t", "u1")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/me", res, "invalid value doesn't overwrite the stored one")

	require.NoError(t, b.DeleteUserDetail("radio-t", "u1", engine.UserWebsite))
	res, err = b.GetUserWebsite("radio-t", "u1")
	require.NoError(t, err)
	assert.Empty(t, res)

	_, err = b.SetUserWebsite("bad-site", "u1", "https://example.com")
	assert.Error(t, err)
}

// a remote store made before the website detail refuses it with this text, as the memory store example does
func TestService_UserWebsiteStoreErrors(t *testing.T) {
	var storeErr error
	b := DataStore{Engine: &engine.InterfaceMock{
		UserDetailFunc: func(engine.UserDetailRequest) ([]engine.UserDetailEntry, error) { return nil, storeErr },
	}}

	storeErr = errors.New(`unsupported detail "website"`)
	res, err := b.GetUserWebsite("radio-t", "u1")
	require.NoError(t, err)
	assert.Empty(t, res)
	_, err = b.SetUserWebsite("radio-t", "u1", "https://example.com")
	require.Error(t, err, "a website that was not saved is not reported as saved")

	storeErr = errors.New("connection refused")
	_, err = b.GetUserWebsite("radio-t", "u1")
	require.Error(t, err)
}
