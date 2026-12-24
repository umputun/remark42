package service

import (
	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/engine"
)

func (s *DataStore) alterComments(cc []store.Comment, user store.User) (res []store.Comment) {
	res = make([]store.Comment, len(cc))
	flags := s.newUserFlagCache()
	for i, c := range cc {
		res[i] = s.alterCommentCached(c, user, flags)
	}
	return res
}

func (s *DataStore) alterComment(c store.Comment, user store.User) (res store.Comment) {
	return s.alterCommentCached(c, user, s.newUserFlagCache())
}

// alterCommentCached is alterComment sharing a userFlagCache so that block/verified
// lookups for a user repeated across a listing hit the engine only once.
func (s *DataStore) alterCommentCached(c store.Comment, user store.User, flags *userFlagCache) (res store.Comment) {
	// mark user blocked
	if flags.blocked(c.Locator.SiteID, c.User.ID) {
		c.User.Blocked = true
	}

	// set verified status retroactively
	if !c.User.Blocked {
		c.User.Verified = flags.verified(c.Locator.SiteID, c.User.ID)
	}

	// hide info from non-admins
	if !flags.admin(c.Locator.SiteID, user) {
		c.User.IP = ""
	}

	c = s.prepVotes(c, user)
	c.Released = false                             // bookkeeping for the release notifications, of no use to readers
	c.Locator.URL = c.SanitizeAsURL(c.Locator.URL) // urls prior to #927
	c.PostTitle = c.SanitizeText(c.PostTitle)
	if c.Deleted {
		c.PostTitle = "" // comments deleted before SetDeleted cleared the title still hold it
	}
	c.SanitizeEditSummary() // summaries stored before edits cleaned them
	c.MarkLinksUGC()        // links stored before they were marked ugc
	if s.ImageURLSigner != nil {
		c.Text = s.ImageURLSigner.SignURLs(c.Text) // stored text holds proxied images without signatures
	}
	return c
}

// userFlagCache memoises engine block/verified flag lookups by site and user within
// a single listing, avoiding two engine.Flag calls per comment for repeated users.
// It also keeps the viewer's admin status per site, see admin.
type userFlagCache struct {
	s      *DataStore
	flags  map[engine.FlagRequest]bool // engine flag by flag, site and user
	adminM map[string]bool             // viewer's admin status by site, for sites other than user.SiteID
}

func (s *DataStore) newUserFlagCache() *userFlagCache {
	return &userFlagCache{s: s, flags: map[engine.FlagRequest]bool{}, adminM: map[string]bool{}}
}

// admin reports whether the viewer counts as an admin for a comment on siteID. The admin flag of a
// signed-in user was set for the site the token was issued for, user.SiteID, while the open routes
// accept that token for any site the instance serves. On another site the flag holds only if the
// admin store lists the user for that site as well, which with the shared store is always the case.
// A user with no site is the basic-auth admin, who is admin of every site
func (f *userFlagCache) admin(siteID string, user store.User) bool {
	if v, ok := f.adminM[siteID]; ok {
		return v
	}
	v := f.s.AdminForSite(siteID, user)
	f.adminM[siteID] = v
	return v
}

func (f *userFlagCache) blocked(siteID, userID string) bool {
	return f.flag(engine.Blocked, siteID, userID)
}

func (f *userFlagCache) verified(siteID, userID string) bool {
	return f.flag(engine.Verified, siteID, userID)
}

func (f *userFlagCache) flag(flag engine.Flag, siteID, userID string) bool {
	req := engine.FlagRequest{Flag: flag, Locator: store.Locator{SiteID: siteID}, UserID: userID}
	if v, ok := f.flags[req]; ok {
		return v
	}
	v, err := f.s.Engine.Flag(req)
	if err != nil {
		// don't cache on error so a repeated user is retried; treat this comment as not flagged
		return false
	}
	f.flags[req] = v
	return v
}

// prepare vote info for client view
func (s *DataStore) prepVotes(c store.Comment, user store.User) store.Comment {
	c.Vote = 0 // default is "none" (not voted)

	if v, ok := c.Votes[user.ID]; ok {
		if v {
			c.Vote = 1
		} else {
			c.Vote = -1
		}
	}

	c.Votes = nil    // hide voters list
	c.VotedIPs = nil // hide voted ips (hashes)
	return c
}
