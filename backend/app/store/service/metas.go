package service

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/engine"
)

// UserMetaData keeps info about user flags and details
type UserMetaData struct {
	ID      string `json:"id"`
	Blocked struct {
		Status bool      `json:"status"`
		Until  time.Time `json:"until"`
	} `json:"blocked"`
	Verified bool                   `json:"verified"`
	Details  engine.UserDetailEntry `json:"details"`
}

// PostMetaData keeps info about post flags
type PostMetaData struct {
	URL      string `json:"url"`
	ReadOnly bool   `json:"read_only"`
}

// readOnlyLister is an engine that lists the read-only posts of a site, as the bolt engine does
type readOnlyLister interface {
	ReadOnlyURLs(siteID string) ([]string, error)
}

// Metas returns metadata for users and posts
func (s *DataStore) Metas(siteID string) (umetas []UserMetaData, pmetas []PostMetaData, err error) {
	umetas = []UserMetaData{}
	pmetas = []PostMetaData{}

	// set posts meta
	posts, err := s.Engine.Info(engine.InfoRequest{Locator: store.Locator{SiteID: siteID}})
	if err != nil {
		return nil, nil, fmt.Errorf("can't get list of posts for %s: %w", siteID, err)
	}

	for _, p := range posts {
		if s.IsReadOnly(store.Locator{SiteID: siteID, URL: p.URL}) {
			pmetas = append(pmetas, PostMetaData{URL: p.URL, ReadOnly: true})
		}
	}
	// a post set read-only before it has comments is not among the posts listed above. The bolt engine lists
	// the read-only posts themselves; with other engines such a post stays out of the backup
	if lister, ok := s.Engine.(readOnlyLister); ok {
		urls, e := lister.ReadOnlyURLs(siteID)
		if e != nil {
			return nil, nil, fmt.Errorf("can't get list of read-only posts for %s: %w", siteID, e)
		}
		listed := map[string]bool{}
		for _, p := range pmetas {
			listed[p.URL] = true
		}
		for _, postURL := range urls {
			if !listed[postURL] {
				pmetas = append(pmetas, PostMetaData{URL: postURL, ReadOnly: true})
				listed[postURL] = true
			}
		}
	}

	// set users meta, key is userID
	users := map[string]*UserMetaData{}
	user := func(id string) *UserMetaData {
		if users[id] == nil {
			users[id] = &UserMetaData{ID: id}
		}
		return users[id]
	}

	// process blocked users
	blocked, err := s.BlockedUsers(siteID)
	if err != nil {
		return nil, nil, fmt.Errorf("can't get list of blocked users for %s: %w", siteID, err)
	}
	for _, b := range blocked {
		u := user(b.ID)
		u.Blocked.Status, u.Blocked.Until = true, b.Until
	}

	// process verified users
	verified, err := s.Engine.ListFlags(engine.FlagRequest{Locator: store.Locator{SiteID: siteID}, Flag: engine.Verified})
	if err != nil {
		return nil, nil, fmt.Errorf("can't get list of verified users for %s: %w", siteID, err)
	}
	for _, vi := range verified {
		v, isID := vi.(string)
		if !isID {
			return nil, nil, fmt.Errorf("can't get list of verified users for %s: unexpected entry %T", siteID, vi)
		}
		user(v).Verified = true
	}

	// process users details
	usersDetails, err := s.Engine.UserDetail(engine.UserDetailRequest{Locator: store.Locator{SiteID: siteID}, Detail: engine.AllUserDetails})
	if err != nil {
		return nil, nil, fmt.Errorf("can't get user details for %s: %w", siteID, err)
	}
	for _, entry := range usersDetails {
		user(entry.UserID).Details = entry
	}

	for _, u := range users {
		umetas = append(umetas, *u)
	}
	sort.Slice(umetas, func(i, j int) bool { return umetas[i].ID < umetas[j].ID })

	return umetas, pmetas, nil
}

// SetMetas saves metadata for users and posts
func (s *DataStore) SetMetas(siteID string, umetas []UserMetaData, pmetas []PostMetaData) (err error) {
	var errs []error

	// save posts metas
	for _, pm := range pmetas {
		if pm.ReadOnly {
			errs = append(errs, s.SetReadOnly(store.Locator{SiteID: siteID, URL: pm.URL}, true))
		}
	}

	// save users metas
	for _, um := range umetas {
		// a block that ran out before the restore is skipped: a negative TTL would make it permanent.
		// a block without an end time stays permanent
		if um.Blocked.Status && (um.Blocked.Until.IsZero() || um.Blocked.Until.After(time.Now())) {
			errs = append(errs, s.SetBlock(siteID, um.ID, true, time.Until(um.Blocked.Until)))
		}
		if um.Verified {
			errs = append(errs, s.SetVerified(siteID, um.ID, true))
		}
		// this code doesn't delete user details in case they are not set in import but present in DB already
		for _, detail := range []engine.UserDetail{engine.UserEmail, engine.UserTelegram, engine.UserGithubAccount} {
			if value := *um.Details.Field(detail); value != "" {
				_, err := s.userDetail(siteID, um.ID, detail, value)
				errs = append(errs, err)
			}
		}
		if um.Details.Website != "" {
			if _, err := s.SetUserWebsite(siteID, um.ID, um.Details.Website); err != nil {
				errs = append(errs, fmt.Errorf("can't restore website of %s: %w", um.ID, err))
			}
		}
	}

	return errors.Join(errs...)
}
