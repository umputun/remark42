package service

import (
	"strings"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/engine"
)

// GetUserEmail gets user email
func (s *DataStore) GetUserEmail(siteID, userID string) (string, error) {
	entry, err := s.userDetail(siteID, userID, engine.UserEmail, "")
	return entry.Email, err
}

// SetUserEmail sets user email
func (s *DataStore) SetUserEmail(siteID, userID, value string) (string, error) {
	entry, err := s.userDetail(siteID, userID, engine.UserEmail, value)
	return entry.Email, err
}

// GetUserTelegram gets user telegram
func (s *DataStore) GetUserTelegram(siteID, userID string) (string, error) {
	entry, err := s.userDetail(siteID, userID, engine.UserTelegram, "")
	return entry.Telegram, err
}

// SetUserTelegram sets user telegram
func (s *DataStore) SetUserTelegram(siteID, userID, value string) (string, error) {
	entry, err := s.userDetail(siteID, userID, engine.UserTelegram, value)
	return entry.Telegram, err
}

// GetUserGithubAccount gets the user ID of the GitHub account the login-based GitHub user ID belongs to
func (s *DataStore) GetUserGithubAccount(siteID, userID string) (string, error) {
	entry, err := s.userDetail(siteID, userID, engine.UserGithubAccount, "")
	return entry.GithubAccount, err
}

// SetUserGithubAccount sets the user ID of the GitHub account the login-based GitHub user ID belongs to
func (s *DataStore) SetUserGithubAccount(siteID, userID, value string) (string, error) {
	entry, err := s.userDetail(siteID, userID, engine.UserGithubAccount, value)
	return entry.GithubAccount, err
}

// GetUserWebsite gets user website. A remote store that does not know this detail can hold none, so there
// it is empty, and what else is read with it, such as the export of the user's data, does not fail
func (s *DataStore) GetUserWebsite(siteID, userID string) (string, error) {
	entry, err := s.userDetail(siteID, userID, engine.UserWebsite, "")
	if err != nil && strings.Contains(err.Error(), "unsupported detail") { // both the go and other remote stores word it so
		return "", nil
	}
	return entry.Website, err
}

// SetUserWebsite validates and sets user website, returning the normalized value
func (s *DataStore) SetUserWebsite(siteID, userID, value string) (string, error) {
	website, err := NormalizeWebsite(value)
	if err != nil {
		return "", err
	}
	entry, err := s.userDetail(siteID, userID, engine.UserWebsite, website)
	return entry.Website, err
}

// DeleteUserDetail deletes user detail
func (s *DataStore) DeleteUserDetail(siteID, userID string, detail engine.UserDetail) error {
	return s.Engine.Delete(engine.DeleteRequest{
		Locator:    store.Locator{SiteID: siteID},
		UserID:     userID,
		UserDetail: detail,
	})
}

// userDetail gets the user's detail, or sets it when update is not empty.
// It returns an empty entry when the engine has none or more than one
func (s *DataStore) userDetail(siteID, userID string, detail engine.UserDetail, update string) (engine.UserDetailEntry, error) {
	res, err := s.Engine.UserDetail(engine.UserDetailRequest{
		Detail:  detail,
		Locator: store.Locator{SiteID: siteID},
		UserID:  userID,
		Update:  update,
	})
	if err != nil || len(res) != 1 {
		return engine.UserDetailEntry{}, err
	}
	return res[0], nil
}
