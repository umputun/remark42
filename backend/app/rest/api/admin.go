package api

import (
	"crypto/sha1" //nolint:gosec // the avatar store names an avatar by the sha1 of the user id
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/go-pkgz/auth/v2"
	"github.com/go-pkgz/auth/v2/avatar"
	cache "github.com/go-pkgz/lcw/v2"
	log "github.com/go-pkgz/lgr"
	R "github.com/go-pkgz/rest"

	"github.com/umputun/remark42/backend/app/notify"
	"github.com/umputun/remark42/backend/app/rest"
	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/engine"
)

// admin provides router for all requests available for admin users only
type admin struct {
	dataService   adminStore
	cache         LoadingCache
	authenticator *auth.Service
	readOnlyAge   int
	migrator      *Migrator
	premoderator  Premoderator
	notifyService *notify.Service
	userWebsite   bool
}

type adminStore interface {
	Delete(locator store.Locator, commentID string, mode store.DeleteMode) error
	DeleteUser(siteID, userID string, mode store.DeleteMode) error
	DeleteUserDetail(siteID, userID string, detail engine.UserDetail) error
	GetUserGithubAccount(siteID, userID string) (string, error)
	SetUserWebsite(siteID, userID, value string) (string, error)
	User(siteID, userID string, limit, skip int, user store.User) ([]store.Comment, error)
	SetBlock(siteID, userID string, status bool, ttl time.Duration) error
	BlockedUsers(siteID string) ([]store.BlockedUser, error)
	Info(locator store.Locator, readonlyAge int) (store.PostInfo, error)
	SetTitle(locator store.Locator, commentID string) (comment store.Comment, err error)
	SetVerified(siteID, userID string, status bool) error
	SetReadOnly(locator store.Locator, status bool) error
	SetPin(locator store.Locator, commentID string, status bool) error
	ApproveComments(locator store.Locator, commentID string, approveStatus bool, approvePreviousComments bool) (comment store.Comment, released []store.Comment, err error)
}

// DELETE /comment/{id}?site=siteID&url=post-url - removes comment
func (a *admin) deleteCommentCtrl(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	locator := store.Locator{SiteID: r.URL.Query().Get("site"), URL: r.URL.Query().Get("url")}
	log.Printf("[INFO] delete comment %s", id)

	err := a.dataService.Delete(locator, id, store.SoftDelete)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't delete comment", rest.ErrInternal)
		return
	}
	a.cache.Flush(cache.Flusher(locator.SiteID).Scopes(locator.SiteID, locator.URL, lastCommentsScope))
	R.RenderJSON(w, R.JSON{"id": id, "locator": locator})
}

// DELETE /user/{userid}?site=siteID - hard-deletes all the user's comments on the site and the pictures
// they uploaded that no other user's comment on those pages uses, and drops their stored details. The
// avatar stays: the avatar store is shared by every site of the server, and a site admin can't tell
// whether the user's comments on another site still show it
func (a *admin) deleteUserCtrl(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userid")
	siteID := r.URL.Query().Get("site")
	log.Printf("[INFO] delete all user comments for %s, site %s", userID, siteID)

	if err := a.dataService.DeleteUser(siteID, userID, store.HardDelete); err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't delete user", rest.ErrInternal)
		return
	}
	a.cache.Flush(cache.Flusher(siteID).Scopes(userID, siteID, lastCommentsScope))
	R.RenderJSON(w, R.JSON{"user_id": userID, "site_id": siteID})
}

// GET /user/{userid}?site=siteID - returns the user from their latest comment that is not deleted, with the
// blocked and verified flags as the data service sets them on a read, 400 if there is none
func (a *admin) getUserInfoCtrl(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userid")
	siteID := r.URL.Query().Get("site")
	log.Printf("[INFO] get user info for %s, site %s", userID, siteID)

	ucomments, err := a.dataService.User(siteID, userID, 1, 0, rest.GetUserOrEmpty(r))
	if err == nil && len(ucomments) == 0 {
		err = fmt.Errorf("no comments for user %s", userID)
	}
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't get user info", rest.ErrInternal)
		return
	}
	R.RenderJSON(w, ucomments[0].User)
}

// GET /deleteme?token=jwt - delete all user comments and details by user's request. Gets info about deleted used from provided token
// request made GET to allow direct click from the email sent by user
func (a *admin) deleteMeRequestCtrl(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")

	claims, err := a.authenticator.TokenService().Parse(token)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't process token", rest.ErrActionRejected)
		return
	}

	// a token without a user, such as an email confirmation token, can't carry the delete_me attribute
	if claims.User == nil {
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("no user in token"), "can't use provided token", rest.ErrNoAccess)
		return
	}

	// Parse accepts an expired token, so the link deleteMeCtrl issues for three months is checked here
	if claims.ExpiresAt == nil || claims.ExpiresAt.Before(time.Now()) {
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("token expired"), "can't use provided token", rest.ErrNoAccess)
		return
	}

	log.Printf("[INFO] delete all user comments by request for %s, site %s", claims.User.ID, claims.Audience)

	// deleteme set by deleteMeCtrl, this check just to make sure we not trying to delete with leaked token
	if !claims.User.BoolAttr("delete_me") {
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("forbidden"), "can't use provided token", rest.ErrNoAccess)
		return
	}

	// audience is a slice but we set it to a single element, and situation when there is no audience or there are more than one is unexpected
	if len(claims.Audience) != 1 {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, fmt.Errorf("bad request"), "can't process token, claims.Audience expected to be a single element but it's not", rest.ErrActionRejected)
		return
	}

	audience := claims.Audience[0]

	// admin rights hold for the site the session belongs to, which matchSiteID has already matched
	// against this query value. Only the basic-auth admin, who administers every site, may omit it
	if site := r.URL.Query().Get("site"); site != "" && site != audience {
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("token site %q, request site %q", audience, site),
			"can't use provided token for this site", rest.ErrNoAccess)
		return
	}

	if err = a.dataService.DeleteUserDetail(audience, claims.User.ID, engine.AllUserDetails); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't delete user details for user", rest.ErrInternal)
		return
	}

	if err = a.dataService.DeleteUser(audience, claims.User.ID, store.HardDelete); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't delete user", rest.ErrNoAccess)
		return
	}
	// flush before the avatar removal, which can fail after the comments are gone
	a.cache.Flush(cache.Flusher(audience).Scopes(audience, claims.User.ID, lastCommentsScope))

	if err = a.removeAvatar(claims.User.Picture, claims.User.ID, audience); err != nil {
		rest.SendErrorJSONAs(w, r, http.StatusInternalServerError, err, fmt.Errorf("avatar store error"),
			"can't delete user's avatar", rest.ErrInternal)
		return
	}

	R.RenderJSON(w, R.JSON{"user_id": claims.User.ID, "site_id": claims.Audience})
}

// removeAvatar removes the user's avatar from the avatar store: the one the picture names, the one stored
// under the user ID, where the providers store it, and for a GitHub user with an account recorded, the
// one stored under the account-based ID. The GitHub provider stores the picture under the account-based ID,
// and a user who signed in before the account check also has an earlier picture under the login-based ID;
// the picture of a comment or a session can name either. An already-removed avatar is fine (a repeated
// request stays idempotent), but a genuine store failure is returned, which avatar.ErrNotFound lets us
// tell apart
func (a *admin) removeAvatar(picture, userID, siteID string) error {
	if a.authenticator.AvatarProxy() == nil {
		return nil
	}
	var avatarIDs []string
	if picture != "" {
		if avatarID := avatarIDFromPicture(picture); avatarID != "" {
			avatarIDs = append(avatarIDs, avatarID)
		} else {
			log.Printf("[WARN] unexpected avatar picture %q for user %s on site %s, skipping its removal", picture, userID, siteID)
		}
	}
	ownIDs := []string{userID}
	if strings.HasPrefix(userID, "github_") {
		account, err := a.dataService.GetUserGithubAccount(siteID, userID)
		if err != nil {
			log.Printf("[WARN] can't read the github account of %s on site %s to remove its avatar, %v", userID, siteID, err)
		}
		ownIDs = append(ownIDs, account)
	}
	for _, id := range ownIDs {
		if id == "" {
			continue
		}
		if avatarID := fmt.Sprintf("%x.image", sha1.Sum([]byte(id))); !slices.Contains(avatarIDs, avatarID) { //nolint:gosec // the avatar store's own naming
			avatarIDs = append(avatarIDs, avatarID)
		}
	}
	for _, avatarID := range avatarIDs {
		if err := a.authenticator.AvatarProxy().Store.Remove(avatarID); err != nil && !errors.Is(err, avatar.ErrNotFound) {
			return err
		}
	}
	return nil
}

// avatarIDFromPicture returns the avatar-store object id for a user picture, or "" if the picture
// does not resolve to a well-formed id (the store names its objects "<hash>.image"). Guarding on the
// id shape keeps a malformed picture, e.g. a path sentinel, from making a filesystem-backed store
// target an unexpected path.
func avatarIDFromPicture(picture string) string {
	if id := path.Base(picture); strings.HasSuffix(id, ".image") {
		return id
	}
	return ""
}

// PUT /user/{userid}?site=site-id&block=1&ttl=168h - block (block=1) or unblock user.
// ttl is an optional Go duration with units up to hours, such as 30m or 168h. Without it, or with 0,
// the block is permanent and the user's comments are deleted. A ttl that does not parse, or is
// negative, is rejected with 400 and nothing is changed.
func (a *admin) setBlockCtrl(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userid")
	siteID := r.URL.Query().Get("site")
	blockStatus := r.URL.Query().Get("block") == "1"

	ttl, err := parseBlockTTL(r.URL.Query().Get("ttl"))
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err,
			"invalid ttl, expected a duration such as 30m or 168h, or no ttl for a permanent block", rest.ErrDecode)
		return
	}

	if err := a.dataService.SetBlock(siteID, userID, blockStatus, ttl); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't set blocking status", rest.ErrActionRejected)
		return
	}

	// delete comments for permanently blocked user.
	if blockStatus && ttl == time.Duration(0) {
		if err := a.dataService.DeleteUser(siteID, userID, store.SoftDelete); err != nil {
			log.Printf("[WARN] can't delete comments for blocked user %s on site %s, %v", userID, siteID, err)
		}
	}
	a.cache.Flush(cache.Flusher(siteID).Scopes(userID, siteID, lastCommentsScope))
	R.RenderJSON(w, R.JSON{"user_id": userID, "site_id": siteID, "block": blockStatus})
}

// parseBlockTTL returns the block duration for the ttl query parameter, 0 meaning permanent.
// An empty value is permanent, and so is the literal "undefined", which the widget up to v1.16
// sent for its "Permanently" choice. A value that does not parse, a day unit such as 7d included,
// is an error and not a permanent block: a permanent block also deletes the user's comments, so a
// mistyped ttl must not turn into one. A negative value is an error too, since the store would
// keep it as a permanent block while the comments stay.
func parseBlockTTL(ttlParam string) (time.Duration, error) {
	if ttlParam == "" || ttlParam == "undefined" {
		return 0, nil
	}
	ttl, err := time.ParseDuration(ttlParam)
	if err != nil {
		return 0, fmt.Errorf("can't parse ttl %q: %w", ttlParam, err)
	}
	if ttl < 0 {
		return 0, fmt.Errorf("negative ttl %q", ttlParam)
	}
	return ttl, nil
}

// GET /blocked?site=siteID - list blocked users
func (a *admin) blockedUsersCtrl(w http.ResponseWriter, r *http.Request) {
	siteID := r.URL.Query().Get("site")
	users, err := a.dataService.BlockedUsers(siteID)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't get blocked users", rest.ErrSiteNotFound)
		return
	}
	R.RenderJSON(w, users)
}

// PUT /readonly?site=siteID&url=post-url&ro=1 - set or reset read-only status for the post
func (a *admin) setReadOnlyCtrl(w http.ResponseWriter, r *http.Request) {
	locator := store.Locator{SiteID: r.URL.Query().Get("site"), URL: r.URL.Query().Get("url")}
	roStatus := r.URL.Query().Get("ro") == "1"

	isRoByAge := func(info store.PostInfo) bool {
		return a.readOnlyAge > 0 && !info.FirstTS.IsZero() &&
			info.FirstTS.AddDate(0, 0, a.readOnlyAge).Before(time.Now())
	}

	// don't allow to reset ro for posts turned to ro by ReadOnlyAge
	if !roStatus {
		if info, e := a.dataService.Info(locator, a.readOnlyAge); e == nil && isRoByAge(info) {
			rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("rejected"),
				"read-only due the age", rest.ErrActionRejected)
			return
		}
	}

	if err := a.dataService.SetReadOnly(locator, roStatus); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't set readonly status", rest.ErrPostNotFound)
		return
	}
	a.cache.Flush(cache.Flusher(locator.SiteID).Scopes(locator.URL, locator.SiteID))
	R.RenderJSON(w, R.JSON{"locator": locator, "read-only": roStatus})
}

// PUT /title/{id}?site=siteID&url=post-url - set comment PostTitle to page's title
func (a *admin) setTitleCtrl(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	locator := store.Locator{SiteID: r.URL.Query().Get("site"), URL: r.URL.Query().Get("url")}

	c, err := a.dataService.SetTitle(locator, id)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't set title", rest.ErrInternal)
		return
	}
	log.Printf("[INFO] set comment's title %s to %q", id, c.PostTitle)

	a.cache.Flush(cache.Flusher(locator.SiteID).Scopes(locator.URL, lastCommentsScope))
	R.RenderJSON(w, R.JSON{"id": id, "locator": locator})
}

// PUT /verify/{userid}?site=siteID&verified=1 - set or reset verified status for the user
func (a *admin) setVerifyCtrl(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userid")
	siteID := r.URL.Query().Get("site")
	verifyStatus := r.URL.Query().Get("verified") == "1"

	if err := a.dataService.SetVerified(siteID, userID, verifyStatus); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't set verify status", rest.ErrActionRejected)
		return
	}
	a.cache.Flush(cache.Flusher(siteID).Scopes(siteID, userID))
	R.RenderJSON(w, R.JSON{"user": userID, "verified": verifyStatus})
}

// PUT /pin/{id}?site=siteID&url=post-url&pin=1
// mark/unmark comment as a special
func (a *admin) setPinCtrl(w http.ResponseWriter, r *http.Request) {
	commentID := r.PathValue("id")
	locator := store.Locator{SiteID: r.URL.Query().Get("site"), URL: r.URL.Query().Get("url")}
	pinStatus := r.URL.Query().Get("pin") == "1"

	if err := a.dataService.SetPin(locator, commentID, pinStatus); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't set pin status", rest.ErrActionRejected)
		return
	}
	a.cache.Flush(cache.Flusher(locator.SiteID).Scopes(locator.URL, lastCommentsScope))
	R.RenderJSON(w, R.JSON{"id": commentID, "locator": locator, "pin": pinStatus})
}

// PUT /comment/{id}/approve?site=siteID&url=post-url - approves comment
func (a *admin) approveCommentCtrl(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	locator := store.Locator{SiteID: r.URL.Query().Get("site"), URL: r.URL.Query().Get("url")}
	approveStatus := r.URL.Query().Get("approved") == "1"

	comment, released, err := a.premoderator.ApproveComment(locator, id, approveStatus)
	if errors.Is(err, errPremoderationDisabled) {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "premoderation is disabled", rest.ErrActionRejected)
		return
	}

	// admins were told when the comments were created, so a release from premoderation goes to the users
	// the comments belong to, and only for the comments released for the first time. The comments released
	// before an error stay released, so they are announced, and the cache flushed, whether the call failed or not.
	// A release under first can be larger than the notification queue, so none of it is dropped for a full queue
	if a.notifyService != nil {
		reqs := make([]notify.Request, 0, len(released))
		for _, c := range released {
			reqs = append(reqs, notify.Request{Comment: c, Audience: notify.AudienceUsers})
		}
		a.notifyService.SubmitAll(reqs)
	}
	a.cache.Flush(cache.Flusher(locator.SiteID).Scopes(locator.SiteID, locator.URL, lastCommentsScope))
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't approve comment", rest.ErrInternal)
		return
	}

	R.RenderJSON(w, R.JSON{"id": id, "locator": locator, "approved": !comment.PendingApproval})
}

// PUT /website/{userid}?site=site-id with {"website": "https://example.com"} - sets a user's website,
// for example one imported from another system. An empty value removes it.
func (a *admin) setWebsiteCtrl(w http.ResponseWriter, r *http.Request) {
	if !a.userWebsite {
		rest.SendErrorJSON(w, r, http.StatusForbidden, errors.New("user website is disabled"), "user website is disabled", rest.ErrActionRejected)
		return
	}
	userID := r.PathValue("userid")
	siteID := r.URL.Query().Get("site")
	req := struct {
		Website string `json:"website"`
	}{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, hardBodyLimit)).Decode(&req); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't parse website request", rest.ErrDecode)
		return
	}
	website := ""
	if strings.TrimSpace(req.Website) == "" {
		if err := a.dataService.DeleteUserDetail(siteID, userID, engine.UserWebsite); err != nil {
			rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't delete website", rest.ErrInternal)
			return
		}
	} else {
		var err error
		if website, err = a.dataService.SetUserWebsite(siteID, userID, req.Website); err != nil {
			rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "invalid website", rest.ErrActionRejected)
			return
		}
	}
	a.cache.Flush(cache.Flusher(siteID))
	R.RenderJSON(w, R.JSON{"user_id": userID, "site_id": siteID, "website": website})
}

// DELETE /website/{userid}?site=site-id - removes a user's website (moderation)
func (a *admin) deleteWebsiteCtrl(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userid")
	siteID := r.URL.Query().Get("site")
	if err := a.dataService.DeleteUserDetail(siteID, userID, engine.UserWebsite); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't delete website", rest.ErrInternal)
		return
	}
	a.cache.Flush(cache.Flusher(siteID))
	R.RenderJSON(w, R.JSON{"user_id": userID, "site_id": siteID, "deleted": true})
}
