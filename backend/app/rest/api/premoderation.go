package api

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/umputun/remark42/backend/app/store"
)

// errPremoderationDisabled reports an attempt to hold a comment while premoderation is off.
var errPremoderationDisabled = errors.New("premoderation is disabled")

// Premoderation strategy defined in the system as part of the initialization.
// Unapproved messages are only visible to mods who can decide to approve it.
type Premoderation string

const (
	// PremoderationNone means that all messages approved by default
	PremoderationNone Premoderation = "none"
	// PremoderationFirst means that once a message from a user is approved, all previous messages from the same user are also approved
	PremoderationFirst Premoderation = "first"
	// PremoderationAll requires all messages to be approved
	PremoderationAll Premoderation = "all"
	// PremoderationLinks requires all messages that contain links are not from admin or verified users need to be approved
	PremoderationLinks Premoderation = "links"
)

// newPremoderationStrategy matches the provided string with available premoderations strategies.
// Defaults to PremoderationLinks
func newPremoderationStrategy(str string) (Premoderation, error) {
	switch strings.ToLower(strings.TrimSpace(str)) {
	case string(PremoderationLinks), "":
		return PremoderationLinks, nil
	case string(PremoderationFirst):
		return PremoderationFirst, nil
	case string(PremoderationAll):
		return PremoderationAll, nil
	case string(PremoderationNone):
		return PremoderationNone, nil
	default:
		return "", fmt.Errorf("unkwonwn value selected for premoderation: %s", str)
	}
}

// PremoderationStore is what a Premoderator reads: the comments of a user, the admin and verified status
// of a user, and the approval of a comment.
type PremoderationStore interface {
	ApproveComments(locator store.Locator, id string, approveStatus, approvePrevious bool) (store.Comment, []store.Comment, error)
	AdminForSite(siteID string, user store.User) bool
	IsVerified(siteID, userID string) bool
	User(siteID, userID string, limit, skip int, user store.User) ([]store.Comment, error)
}

// Premoderator holds the premoderation strategy and decides which comments wait for approval and which
// readers see them while they wait.
type Premoderator struct {
	strategy Premoderation
	store    PremoderationStore
}

// NewPremoderator creates a Premoderator with the given strategy and store.
func NewPremoderator(strategy string, dataStore PremoderationStore) (Premoderator, error) {
	ps, err := newPremoderationStrategy(strategy)
	if err != nil {
		return Premoderator{}, err
	}
	return Premoderator{strategy: ps, store: dataStore}, nil
}

// IsAdmin reports whether the user administers the site, as admin status is kept per site.
func (p *Premoderator) IsAdmin(siteID string, user store.User) bool {
	return p.store.AdminForSite(siteID, user)
}

// premoderateComment sets PendingApproval on the comment according to the active strategy.
func (p *Premoderator) premoderateComment(comment store.Comment, user store.User) (store.Comment, error) {
	// admin messages are approved by default
	if p.IsAdmin(comment.Locator.SiteID, user) || p.store.IsVerified(comment.Locator.SiteID, comment.User.ID) {
		comment.PendingApproval = false
		return comment, nil
	}

	// if previous comments were approved and the strategy is "first" approve other comments by default
	switch p.strategy {
	case PremoderationLinks:

		hasLink, err := comment.ContainsLinks()
		if err != nil {
			return store.Comment{}, err
		}

		comment.PendingApproval = hasLink
		return comment, nil

	case PremoderationFirst:
		comment.PendingApproval = true
		// read as a guest reads them, so the held comments of the user, which do not count here, take no room
		prevComments, err := p.store.User(user.SiteID, user.ID, 100, 0, store.User{})
		if err != nil {
			return store.Comment{}, fmt.Errorf("error accessing user's comments: %s", err.Error())
		}
		// if there is a previously approved comment then approve the new comment
		for _, pc := range prevComments {
			if !pc.PendingApproval && !pc.Deleted {
				comment.PendingApproval = false
				return comment, nil
			}
		}
	case PremoderationAll: // we need to approve every single comment
		comment.PendingApproval = true
	default: // if no premoderation is applied we mark new comments as approved
		comment.PendingApproval = false
	}
	return comment, nil
}

// Active reports whether premoderation is enabled.
func (p Premoderator) Active() bool {
	return p.strategy != PremoderationNone
}

// VisibleTo reports whether the comment is visible to the user. A held comment is visible to its author and the
// admins only, whatever the strategy, as one held before the strategy changed to none stays held until approved
func (p Premoderator) VisibleTo(c store.Comment, user store.User) bool {
	if !c.PendingApproval {
		return true
	}
	return p.IsAdmin(c.Locator.SiteID, user) || c.User.ID == user.ID
}

// FilterVisibleTo returns only the comments visible to the user.
func (p Premoderator) FilterVisibleTo(comments []store.Comment, user store.User) []store.Comment {
	return slices.DeleteFunc(slices.Clone(comments), func(c store.Comment) bool {
		return !p.VisibleTo(c, user)
	})
}

// ApproveComment approves or rejects the comment with the given id. It returns the comment and, when the
// call released comments from premoderation, those comments, so they can be announced to their readers.
// With the strategy none a comment held before can still be approved, while a rejection, which holds a
// comment, is refused.
func (p Premoderator) ApproveComment(locator store.Locator, id string, approveStatus bool) (
	comment store.Comment, released []store.Comment, err error) {
	if !p.Active() && !approveStatus {
		return store.Comment{}, nil, errPremoderationDisabled
	}

	switch p.strategy {
	// if we use the "ApproveFirst" strategy we need to approve all pending comments once one is approved
	case PremoderationFirst:
		return p.store.ApproveComments(locator, id, approveStatus, true)
	default:
		return p.store.ApproveComments(locator, id, approveStatus, false)
	}
}

// UpdateNeedApproval returns the pendingApproval status for this comment update. Ex: false, means that pendingApproval should be false.
// An edit can hold a comment again but never releases a held one, as only an admin's approval does, and a
// comment an admin rejected stays held whatever its new text is. currComment is the comment as stored, edited
// the comment as the edit leaves it, with the signed-in editor as its user, whose admin status counts now
func (p Premoderator) UpdateNeedApproval(currComment, edited store.Comment) (bool, error) {
	siteID := currComment.Locator.SiteID
	if p.IsAdmin(siteID, edited.User) || p.store.IsVerified(siteID, edited.User.ID) {
		return currComment.PendingApproval, nil
	}

	switch p.strategy {
	case PremoderationAll:
		// we always want to check what is being posted, unless the user saved the text they wrote unchanged,
		// compared as written, as a change of case is a change too
		if currComment.Orig == edited.Orig { // keep the status as is
			return currComment.PendingApproval, nil
		}
		// else put it in pendingApproval
		return true, nil
	case PremoderationLinks:

		// If not user or verififed we want to safeguard for links that are added/modified after the comment is approved.
		newLinks, err := edited.Hrefs(false)
		if err != nil {
			return true, err
		}

		oldLinks, err := currComment.Hrefs(false)
		if err != nil {
			return true, err
		}

		// a link the comment did not have holds it again, while removing links, some or all, keeps it as it is
		for link := range newLinks {
			if !oldLinks[link] {
				return true, nil
			}
		}
		return currComment.PendingApproval, nil
	default:
		return currComment.PendingApproval, nil
	}
}
