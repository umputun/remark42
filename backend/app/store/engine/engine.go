package engine

// Package engine defines interfaces each supported storage should implement.
// Includes default implementation with boltdb

import (
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/umputun/remark42/backend/app/store"
)

// ErrSiteNotFound is returned by engines when the requested site does not exist.
// Its message is "not found" so wrapping it as `site %q %w` reads "site \"x\" not found".
var ErrSiteNotFound = errors.New("not found")

// NOTE: matryer/moq should be installed globally and works with `go generate ./...`
//go:generate moq --out engine_mock.go . Interface

// Interface defines methods provided by low-level storage engine.
// A user with no comments on an existing site is not an error: Find returns an empty list and Count returns zero.
type Interface interface {
	Create(comment store.Comment) (commentID string, err error) // create new comment, avoid dups by id
	Update(comment store.Comment) error                         // update comment, mutable parts only; fails for a deleted comment
	Get(req GetRequest) (store.Comment, error)                  // get comment by id
	Find(req FindRequest) ([]store.Comment, error)              // find comments for locator or site
	Info(req InfoRequest) ([]store.PostInfo, error)             // get post(s) meta info
	Count(req FindRequest) (int, error)                         // get count for post or user, see FindRequest.AdminRequest
	Delete(req DeleteRequest) error                             // Delete post(s), user, comment, user details, or everything
	Flag(req FlagRequest) (bool, error)                         // set and get flags
	ListFlags(req FlagRequest) ([]any, error)                   // get list of flagged keys, like blocked & verified user

	// UserDetail sets or gets single detail value, or gets all details for requested site
	// Returns list even for single entry request is a compromise in order to have both single detail getting and setting
	// and all site's details listing under the same function (and not to extend interface by two separate functions)
	UserDetail(req UserDetailRequest) ([]UserDetailEntry, error)

	Close() error // close storage engine
}

// GetRequest is the input for Get func
type GetRequest struct {
	Locator   store.Locator `json:"locator"`
	CommentID string        `json:"comment_id"`
}

// FindRequest is the input for all find operations
type FindRequest struct {
	Locator store.Locator `json:"locator"`           // lack of URL means site operation
	UserID  string        `json:"user_id,omitempty"` // presence of UserID treated as user-related find
	Sort    string        `json:"sort,omitempty"`    // sort order with +/-field syntax
	Since   time.Time     `json:"since"`             // time limit for found results
	Limit   int           `json:"limit,omitempty"`
	Skip    int           `json:"skip,omitempty"`
	// AdminRequest includes the comments held for premoderation in the site's last comments, a user's comments
	// and a user's count. A post's comments include them whatever it says, as the tree needs them, and a post's
	// count never does. A remote store built before premoderation ignores it and drops the hold
	AdminRequest bool `json:"admin_request,omitempty"`
}

// InfoRequest is the input of Info operation used to get meta data about posts
type InfoRequest struct {
	Locator     store.Locator `json:"locator"`
	Limit       int           `json:"limit,omitempty"`
	Skip        int           `json:"skip,omitempty"`
	ReadOnlyAge int           `json:"ro_age,omitempty"`
}

// DeleteRequest is the input for all delete operations (comments, sites, users)
type DeleteRequest struct {
	Locator    store.Locator    `json:"locator"` // lack of URL means site operation
	CommentID  string           `json:"comment_id,omitempty"`
	UserID     string           `json:"user_id,omitempty"`
	UserDetail UserDetail       `json:"user_detail,omitempty"`
	DeleteMode store.DeleteMode `json:"del_mode"`
}

// Flag defines type of binary attribute
type Flag string

// FlagStatus represents values of the flag update
type FlagStatus int

// enum of update values
const (
	FlagNonSet FlagStatus = 0
	FlagTrue   FlagStatus = 1
	FlagFalse  FlagStatus = -1
)

// Enum of all flags
const (
	ReadOnly = Flag("readonly")
	Verified = Flag("verified")
	Blocked  = Flag("blocked")
)

// All possible user details
const (
	// UserEmail is a user email
	UserEmail = UserDetail("email")
	// UserTelegram is a user telegram
	UserTelegram = UserDetail("telegram")
	// UserGithubAccount is the user ID made from the numeric GitHub account ID of the account that the
	// login-based GitHub user ID belongs to
	UserGithubAccount = UserDetail("github_account")
	// UserWebsite is a user website, shown as a link in the user's profile
	UserWebsite = UserDetail("website")
	// AllUserDetails used for listing and deletion requests
	AllUserDetails = UserDetail("all")
)

// FlagRequest is the input for both get/set for flags, like blocked, verified and so on
type FlagRequest struct {
	Flag    Flag          `json:"flag"`              // flag type
	Locator store.Locator `json:"locator"`           // post locator
	UserID  string        `json:"user_id,omitempty"` // for flags setting user status
	Update  FlagStatus    `json:"update,omitempty"`  // if FlagNonSet it will be get op, if set will set the value
	TTL     time.Duration `json:"ttl,omitempty"`     // ttl for time-sensitive flags only, like blocked for some period
}

// UserDetail defines name of the user detail
type UserDetail string

// UserDetailEntry contains single user details entry
type UserDetailEntry struct {
	UserID   string `json:"user_id"`            // duplicate user's id to use this structure not only embedded but separately
	Email    string `json:"email,omitempty"`    // UserEmail
	Telegram string `json:"telegram,omitempty"` // UserTelegram
	// GithubAccount is UserGithubAccount
	GithubAccount string `json:"github_account,omitempty"`
	Website       string `json:"website,omitempty"` // UserWebsite
}

// Field returns the place in the entry that holds the given detail, to read or to change it, and nil for a
// detail that is not a single value of the entry: AllUserDetails or an unknown one
func (e *UserDetailEntry) Field(detail UserDetail) *string {
	switch detail {
	case UserEmail:
		return &e.Email
	case UserTelegram:
		return &e.Telegram
	case UserGithubAccount:
		return &e.GithubAccount
	case UserWebsite:
		return &e.Website
	}
	return nil
}

// UserDetailRequest is the input for both get/set for details, like email
type UserDetailRequest struct {
	Detail  UserDetail    `json:"detail"`           // detail name
	Locator store.Locator `json:"locator"`          // post locator
	UserID  string        `json:"user_id"`          // user id for get\set
	Update  string        `json:"update,omitempty"` // update value
}

const (
	// limits
	lastLimit = 1000
	userLimit = 500
)

// SortComments is for engines can't sort data internally
func SortComments(comments []store.Comment, sortFld string) []store.Comment {
	sort.Slice(comments, func(i, j int) bool { return LessComments(&comments[i], &comments[j], sortFld) })
	return comments
}

// LessComments reports whether comment a sorts before b by sortFld: time, active, score or controversy,
// optionally prefixed with + for ascending or - for descending order. Active sorts by Timestamp here.
// Equal scores or controversies, and any other sortFld, sort by Timestamp, oldest first.
func LessComments(a, b *store.Comment, sortFld string) bool {
	desc := strings.HasPrefix(sortFld, "-")
	switch sortFld {
	case "+time", "-time", "time", "+active", "-active", "active":
		if desc {
			return a.Timestamp.After(b.Timestamp)
		}
	case "+score", "-score", "score":
		if a.Score != b.Score {
			if desc {
				return a.Score > b.Score
			}
			return a.Score < b.Score
		}
	case "+controversy", "-controversy", "controversy":
		if a.Controversy != b.Controversy {
			if desc {
				return a.Controversy > b.Controversy
			}
			return a.Controversy < b.Controversy
		}
	}
	return a.Timestamp.Before(b.Timestamp)
}
