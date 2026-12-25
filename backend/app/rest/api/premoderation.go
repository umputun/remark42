package api

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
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
	// PremoderationLinks holds a message with links until its author has a published message with links
	PremoderationLinks Premoderation = "links"
)

// trustPageSize is how many comments of a user are asked for at a time to find one that trusts them with links,
// the most the bolt store returns for a page, and trustMaxComments bounds the search: each page is read from the
// newest comment on, so the cost grows with the square of the comments read
const (
	trustPageSize    = 500
	trustMaxComments = 2000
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
	strategy  Premoderation
	store     PremoderationStore
	pageHosts []string // the hosts of the pages with comments, as pictureHosts gives them; empty for any host
}

// NewPremoderator creates a Premoderator with the given strategy and store.
func NewPremoderator(strategy string, dataStore PremoderationStore) (Premoderator, error) {
	ps, err := newPremoderationStrategy(strategy)
	if err != nil {
		return Premoderator{}, err
	}
	return Premoderator{strategy: ps, store: dataStore}, nil
}

// WithPageHosts returns a Premoderator that, under PremoderationLinks, also holds the comments on pages outside the host
// of remarkURL and allowedHosts, the ALLOWED_HOSTS entries. It changes nothing when these name no host or allow any
func (p Premoderator) WithPageHosts(remarkURL string, allowedHosts []string) Premoderator {
	for _, entry := range allowedHosts {
		switch strings.ToLower(strings.TrimSpace(entry)) {
		case "*", "http:", "https:":
			return p
		}
	}
	if hosts := pictureHosts("", allowedHosts); len(hosts) > 0 && !slices.Contains(hosts, "*") {
		p.pageHosts = append([]string{ownHost(remarkURL)}, hosts...)
	}
	return p
}

// webAddress matches what comes before the host in the address of a web page. A browser takes any number of slashes
// after the scheme, and takes an address that starts with two for one with the scheme of the page it is on
var webAddress = regexp.MustCompile(`(?i)^(?:https?:/*|//+)`)

// elsewhere reports whether the address of a page, cleaned by SanitizeAsURL, leads to a host other than pageHosts. An
// address without a host does not, be it a path or an id the site gives its pages
func (p *Premoderator) elsewhere(page string) bool {
	if len(p.pageHosts) == 0 {
		return false
	}
	start := webAddress.FindString(page)
	if start == "" {
		u, err := url.Parse(page)
		return err != nil || u.Scheme != ""
	}
	page = "https://" + page[len(start):]
	if u, err := url.Parse(page); err != nil || u.Hostname() == "" {
		return true
	}
	_, other := hotlinkHost(page, p.pageHosts)
	return other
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
		if p.elsewhere(comment.Locator.URL) {
			comment.PendingApproval = true
			return comment, nil
		}
		hasLink, err := comment.ContainsLinks()
		if err != nil {
			return store.Comment{}, err
		}
		if !hasLink {
			comment.PendingApproval = false
			return comment, nil
		}
		trusted, err := p.trustedWithLinks(comment.Locator.SiteID, user.ID)
		if err != nil {
			return store.Comment{}, err
		}
		comment.PendingApproval = !trusted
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

// trustedWithLinks reports whether the user has a published comment with a link on the site, one an admin
// approved or one posted while it was not held. Such a user passed the check that links premoderation is for,
// so their comments with links are not held again. Held and deleted comments do not count. The comments are
// read as the user reads their own, the held ones included, so those take their place in the pages and in the
// bound: read as a guest, a store would pass over every held comment to fill the first page
func (p *Premoderator) trustedWithLinks(siteID, userID string) (bool, error) {
	// a store may return fewer comments than asked for, so the next page starts after the comments returned
	for skip := 0; skip < trustMaxComments; {
		comments, err := p.store.User(siteID, userID, trustPageSize, skip, store.User{ID: userID})
		if err != nil {
			return false, fmt.Errorf("error accessing user's comments: %w", err)
		}
		if len(comments) == 0 {
			return false, nil
		}
		skip += len(comments)
		for _, c := range comments {
			if c.PendingApproval || c.Deleted {
				continue
			}
			hasLink, err := c.ContainsLinks()
			if err == nil && hasLink {
				return true, nil
			}
		}
	}
	return false, nil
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
		// a held comment stays held whatever the edit does to its links
		if currComment.PendingApproval {
			return true, nil
		}

		// a published comment that gains a link is held again, unless its author is trusted with links. A published
		// comment with a link trusts its author by itself, so only a comment without links can be held here
		hadLinks, err := currComment.ContainsLinks()
		if err != nil {
			return true, err
		}
		if hadLinks {
			return false, nil
		}
		hasLinks, err := edited.ContainsLinks()
		if err != nil {
			return true, err
		}
		if !hasLinks {
			return false, nil
		}
		trusted, err := p.trustedWithLinks(siteID, edited.User.ID)
		if err != nil {
			return true, err
		}
		return !trusted, nil
	default:
		return currComment.PendingApproval, nil
	}
}
