package api

import (
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-pkgz/auth/v2"
	"github.com/go-pkgz/auth/v2/token"
	log "github.com/go-pkgz/lgr"
	R "github.com/go-pkgz/rest"
	"github.com/golang-jwt/jwt/v5"
	"github.com/microcosm-cc/bluemonday"

	"github.com/umputun/remark42/backend/app/notify"
	"github.com/umputun/remark42/backend/app/rest"
	"github.com/umputun/remark42/backend/app/rest/proxy"
	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/engine"
	"github.com/umputun/remark42/backend/app/store/image"
	"github.com/umputun/remark42/backend/app/store/service"
)

type private struct {
	dataService                privStore
	cache                      LoadingCache
	readOnlyAge                int
	commentFormatter           *store.CommentFormatter
	imageService               *image.Service
	imageProxy                 *proxy.Image
	notifyService              *notify.Service
	authenticator              *auth.Service
	telegramService            telegramService
	remarkURL                  string
	disableFancyTextFormatting bool // disables SmartyPants in the comment text rendering of the posted comments
	disableImages              bool // refuses image uploads, the comment formatter strips images from the comment text
	premoderator               Premoderator
}

// telegramService is a subset of Telegram service used for setting up user telegram notifications
type telegramService interface {
	AddToken(token, user, site string, expires time.Time)
	CheckToken(token, userID string) (telegram, site string, err error)
	GetBotUsername() string
}

type privStore interface {
	Create(comment store.Comment) (commentID string, err error)
	EditComment(locator store.Locator, commentID string, req service.EditRequest) (comment store.Comment, err error)
	Vote(req service.VoteReq) (comment store.Comment, err error)
	Get(locator store.Locator, commentID string, user store.User) (store.Comment, error)
	ReplyDepth(locator store.Locator, comment store.Comment, limit int) (int, error)
	User(siteID, userID string, limit, skip int, user store.User) ([]store.Comment, error)
	GetUserEmail(siteID, userID string) (string, error)
	SetUserEmail(siteID, userID, value string) (string, error)
	GetUserTelegram(siteID, userID string) (string, error)
	SetUserTelegram(siteID, userID, value string) (string, error)
	GetUserWebsite(siteID, userID string) (string, error)
	SetUserWebsite(siteID, userID, value string) (string, error)
	DeleteUserDetail(siteID, userID string, detail engine.UserDetail) error
	ValidateComment(c *store.Comment) error
	CommentSizeLimit() int
	IsVerified(siteID, userID string) bool
	IsReadOnly(locator store.Locator) bool
	IsBlocked(siteID, userID string) bool
	Info(locator store.Locator, readonlyAge int) (store.PostInfo, error)
}

// POST /preview, body is a comment, returns rendered html
func (s *private) previewCommentCtrl(w http.ResponseWriter, r *http.Request) {
	user := rest.MustGetUserInfo(r)

	comment := store.Comment{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, hardBodyLimit)).Decode(&comment); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't bind comment", rest.ErrDecode)
		return
	}

	comment.User = user
	comment, ok := s.renderComment(w, r, comment)
	if !ok {
		return
	}
	comment.Sanitize()

	if !s.picturesFound(w, r, comment.Text, s.imageService.ResetCleanupTimer) {
		return
	}
	// the external images are fetched as for a posted comment, so that posting after the preview finds them
	// stored and gives them their sizes. A preview commits nothing: the post commits what it shows, and staging
	// cleanup removes the rest
	s.imageService.SubmitExternal(user.ID, time.Now(), s.imageService.ExternalPictures(comment.Text), func() []string { return nil })
	if s.imageProxy != nil {
		// a preview is not posted, so its images get signatures that expire, long enough to write the comment
		comment.Text = s.imageProxy.SignURLsUntil(comment.Text, time.Now().Add(previewImageTTL))
	}
	rest.HTMLResponse(w, http.StatusOK, comment.Text)
}

// previewImageTTL is how long the image urls of a comment preview stay signed
const previewImageTTL = 30 * time.Minute

// maxReplyDepth is how many replies can stand one under another below a top-level comment. The tree of
// a post goes out as nested JSON, a level of nesting for every reply in such a chain, and the encoder
// refuses nesting past a limit of its own; discussions stay far below either number.
const maxReplyDepth = 500

// POST /comment - adds comment, resets all immutable fields
func (s *private) createCommentCtrl(w http.ResponseWriter, r *http.Request) {
	comment := store.Comment{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, hardBodyLimit)).Decode(&comment); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't bind comment", rest.ErrDecode)
		return
	}

	user := rest.MustGetUserInfo(r)
	if !isBasicAuthAdmin(user) && user.SiteID != comment.Locator.SiteID {
		rest.SendErrorJSON(w, r, http.StatusForbidden,
			fmt.Errorf("site mismatch, %q not allowed to post to %s", user.SiteID, comment.Locator.SiteID), "invalid site",
			rest.ErrCommentValidation)
		return
	}

	comment.PrepareUntrusted() // clean all fields user not supposed to set
	comment.User = user
	comment.User.IP = extractIP(r.RemoteAddr)

	// the store files a comment under the sanitized url of its post, so the read-only check, the parent
	// lookup, the read-back and the cache flush below all use that url. The url as it was sent is checked
	// for read-only as well: posts stored before urls were sanitized, and read-only flags set for such a
	// url, are kept under it.
	sentLocator := comment.Locator
	comment.Locator.URL = comment.SanitizeAsURL(comment.Locator.URL)
	if comment.Locator.URL == "" {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, fmt.Errorf("invalid post url %q", sentLocator.URL),
			"invalid comment", rest.ErrCommentValidation)
		return
	}

	comment, ok := s.renderComment(w, r, comment)
	if !ok {
		return
	}
	load := func(id string) error { _, err := s.imageService.Load(id); return err }
	if !s.picturesFound(w, r, comment.Text, load) {
		return
	}

	// check if user blocked
	if s.dataService.IsBlocked(comment.Locator.SiteID, comment.User.ID) {
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("rejected"), "user blocked", rest.ErrUserBlocked)
		return
	}

	if s.isReadOnly(comment.Locator) || (sentLocator.URL != comment.Locator.URL && s.isReadOnly(sentLocator)) {
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("rejected"), "old post, read-only", rest.ErrReadOnly)
		return
	}

	if comment.ParentID != "" && !s.canReply(w, r, comment) {
		return
	}

	pending, err := s.premoderator.newCommentNeedsApproval(comment, user)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "error handling premoderation", rest.ErrPremoderationFailure)
		return
	}
	comment.PendingApproval = pending
	comment.Released = !pending // a comment published on arrival is announced now

	id, err := s.dataService.Create(comment)
	if errors.Is(err, service.ErrUserBlocked) { // the author got blocked during the title fetch in Create
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("rejected"), "user blocked", rest.ErrUserBlocked)
		return
	}
	if errors.Is(err, service.ErrRestrictedWordsFound) {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "invalid comment", rest.ErrCommentRestrictWords)
		return
	}
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't save comment", rest.ErrInternal)
		return
	}

	// dataService modifies comment
	finalComment, err := s.dataService.Get(comment.Locator, id, rest.GetUserOrEmpty(r))
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't load created comment", rest.ErrInternal)
		return
	}
	flushSite(s.cache, comment.Locator.SiteID)

	s.announceCreated(finalComment, comment.PendingApproval)

	log.Printf("[DEBUG] created comment %+v", finalComment)

	_ = R.EncodeJSON(w, http.StatusCreated, &finalComment)
}

// maxRenderedBytesPerChar limits the rendered text of a comment to this many bytes for each character a comment can
// have. Highlighted code takes the most of ordinary text, up to about 96 bytes for a character
const maxRenderedBytesPerChar = 128

// renderComment checks the text a user wrote and renders it, for a preview, a new comment and an edit alike, so each
// refuses what the others would. It answers the request and returns false when it refuses the text
func (s *private) renderComment(w http.ResponseWriter, r *http.Request, comment store.Comment) (rendered store.Comment, ok bool) {
	comment.Orig = comment.Text // the text as written, before it is rendered
	if err := s.dataService.ValidateComment(&comment); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "invalid comment", rest.ErrCommentValidation)
		return store.Comment{}, false
	}
	// no text is longer than the body it came in, whatever limit is set
	maxSize := min(s.dataService.CommentSizeLimit(), hardBodyLimit) * maxRenderedBytesPerChar
	comment, fits := s.commentFormatter.FormatWithin(comment, s.disableFancyTextFormatting, maxSize)
	if !fits {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, fmt.Errorf("rendered comment text is too large"), "invalid comment",
			rest.ErrCommentRenderedSize)
		return store.Comment{}, false
	}
	if s.noTextLeft(comment.Text) {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, fmt.Errorf("no text left"), "invalid comment, images are disabled",
			rest.ErrCommentValidation)
		return store.Comment{}, false
	}
	return comment, true
}

// picturesFound calls find with the id of every uploaded picture the comment text shows, and refuses the request when
// one is not found. Proxied images are left out, as they are loaded when the comment is shown
func (s *private) picturesFound(w http.ResponseWriter, r *http.Request, text string, find func(id string) error) bool {
	for _, id := range s.imageService.ExtractNonProxiedPictures(text) {
		if err := find(id); err != nil {
			rest.SendErrorJSONAs(w, r, http.StatusBadRequest, err, fmt.Errorf("image not found"), "can't load picture from the comment", rest.ErrImgNotFound)
			return false
		}
	}
	return true
}

// canReply refuses a reply whose parent is not on the same post, is not visible to the author or is too deep in the
// thread. The comments tree is built by following parents from the top-level comments, so a reply to anything else
// would be stored and counted but never shown. A deleted parent stays in the store and can still be answered
func (s *private) canReply(w http.ResponseWriter, r *http.Request, reply store.Comment) bool {
	parent, err := s.dataService.Get(reply.Locator, reply.ParentID, store.User{})
	if err == nil && !s.premoderator.VisibleTo(parent, reply.User) {
		// a reply would put a held comment the reader can't see back on the page as its parent
		err = fmt.Errorf("parent comment %s is held for premoderation", reply.ParentID)
	}
	if err != nil {
		rest.SendErrorJSONAs(w, r, http.StatusBadRequest, err, fmt.Errorf("parent comment not found"),
			"can't find parent comment", rest.ErrCommentNotFound)
		return false
	}
	depth, err := s.dataService.ReplyDepth(reply.Locator, parent, maxReplyDepth)
	if err != nil {
		rest.SendErrorJSONAs(w, r, http.StatusInternalServerError, err, fmt.Errorf("can't read the thread"),
			"can't check reply depth", rest.ErrInternal)
		return false
	}
	if depth >= maxReplyDepth {
		rest.SendErrorJSON(w, r, http.StatusBadRequest,
			fmt.Errorf("a reply can be at most %d replies below a top-level comment", maxReplyDepth),
			"invalid comment", rest.ErrCommentValidation)
		return false
	}
	return true
}

// announceCreated sends the notifications of a new comment, stored as read back after it was created. One held for
// premoderation is announced to admins only, without its text in Telegram, Slack and the webhook; the readers learn
// about it when it is approved. createdHeld keeps it an admins' notice when the read-back shows it published: an admin
// approval in between announced it to readers already, and a remote store that dropped the hold must not spread it
// further, see DataStore.Create. A comment deleted before the read-back, as when a permanent block of its author lands
// in between, has no text left and is not announced
func (s *private) announceCreated(stored store.Comment, createdHeld bool) {
	if s.notifyService == nil || stored.Deleted {
		return
	}
	audience := notify.AudienceAll
	if stored.PendingApproval || createdHeld {
		stored.PendingApproval, audience = true, notify.AudienceAdmins
	}
	s.notifyService.Submit(notify.Request{Comment: stored, Audience: audience})
}

// PUT /comment/{id}?site=siteID&url=post-url - update comment
func (s *private) updateCommentCtrl(w http.ResponseWriter, r *http.Request) {
	edit := struct {
		Text    string
		Summary string
		Delete  bool
	}{}

	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, hardBodyLimit)).Decode(&edit); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't read comment details from body", rest.ErrDecode)
		return
	}

	user := rest.MustGetUserInfo(r)
	locator := store.Locator{SiteID: r.URL.Query().Get("site"), URL: r.URL.Query().Get("url")}
	id := r.PathValue("id")

	log.Printf("[DEBUG] update comment %s", id)

	var currComment store.Comment
	var err error
	if currComment, err = s.dataService.Get(locator, id, rest.GetUserOrEmpty(r)); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't find comment", rest.ErrCommentNotFound)
		return
	}

	if currComment.User.ID != user.ID {
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("rejected"),
			"can not edit comments for other users", rest.ErrNoAccess)
		return
	}

	editReq := service.EditRequest{Orig: edit.Text, Summary: edit.Summary, Delete: edit.Delete, Admin: user.Admin}
	heldAgain := false // the edit put a published comment on hold, set by NeedApproval
	if !edit.Delete {
		edited, ok := s.checkEdit(w, r, locator, currComment, edit.Text)
		if !ok {
			return
		}
		editReq.Text = edited.Text
		// decided from the comment as stored when the edit is made, as an admin may approve or reject it meanwhile.
		// The call runs under the lock of the post, which also tells whether the edit holds a published comment again
		editReq.NeedApproval = func(stored store.Comment) (bool, error) {
			pending, e := s.premoderator.UpdateNeedApproval(stored, edited)
			heldAgain = e == nil && pending && !stored.PendingApproval
			return pending, e
		}
	}

	_, err = s.dataService.EditComment(locator, id, editReq)
	if errors.Is(err, service.ErrRestrictedWordsFound) {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "invalid comment", rest.ErrCommentRestrictWords)
		return
	}

	if err != nil {
		code := parseError(err, rest.ErrCommentRejected)
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't update comment", code)
		return
	}

	flushSite(s.cache, locator.SiteID)

	// answer with what a read returns: the record EditComment hands back is the stored one
	res, err := s.dataService.Get(locator, id, rest.GetUserOrEmpty(r))
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't load updated comment", rest.ErrInternal)
		return
	}

	s.announceEdited(res, heldAgain)

	R.RenderJSON(w, res)
}

// announceEdited tells the admins about an edit of a published comment, stored as read back after it, so a text swapped
// in during the edit window does not pass unseen. heldAgain says that the edit put the comment on hold: it disappears
// from the page and is announced as held. An edit of a comment held before is not announced, nor is a delete, as mailing
// the removed text out would defeat the removal. The readers are told at a comment's first release only, see
// DataStore.ApproveComments
func (s *private) announceEdited(stored store.Comment, heldAgain bool) {
	if s.notifyService == nil || stored.Deleted || (stored.PendingApproval && !heldAgain) {
		return
	}
	stored.PendingApproval = heldAgain // an admin may have approved it before it was read back
	s.notifyService.Submit(notify.Request{Comment: stored, Audience: notify.AudienceAdmins})
}

// checkEdit holds the new text of a comment to the rules of a new comment and returns the comment as the edit leaves
// it, or answers the request and returns false. Deleting one's own comment stays allowed where an edit is not and
// stores no text, so a delete does not come here
func (s *private) checkEdit(w http.ResponseWriter, r *http.Request, locator store.Locator, curr store.Comment, text string) (
	edited store.Comment, ok bool) {
	user := rest.MustGetUserInfo(r)
	// a token issued before the block is still accepted until it is refreshed, so check the block here,
	// as creating a comment and voting do
	if s.dataService.IsBlocked(locator.SiteID, user.ID) {
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("rejected"), "user blocked", rest.ErrUserBlocked)
		return store.Comment{}, false
	}
	// a closed post takes no new text, as it takes no new comments. An admin's edit keeps working
	if !user.Admin && s.isReadOnly(locator) {
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("rejected"), "old post, read-only", rest.ErrReadOnly)
		return store.Comment{}, false
	}

	shown := s.imageService.ExtractNonProxiedPictures(curr.Text)
	curr.Text = text
	curr.User = user // the stored name was sanitized and can be empty where the signed-in one is not
	if edited, ok = s.renderComment(w, r, curr); !ok {
		return store.Comment{}, false
	}
	// only the pictures the edit adds, as a comment whose picture is lost can still be edited
	load := func(id string) error {
		if slices.Contains(shown, id) {
			return nil
		}
		_, err := s.imageService.Load(id)
		return err
	}
	if !s.picturesFound(w, r, edited.Text, load) {
		return store.Comment{}, false
	}
	return edited, true
}

// GET /user?site=siteID - returns user info
func (s *private) userInfoCtrl(w http.ResponseWriter, r *http.Request) {
	user := rest.MustGetUserInfo(r)
	if siteID := r.URL.Query().Get("site"); siteID != "" {
		user.Verified = s.dataService.IsVerified(siteID, user.ID)

		email, err := s.dataService.GetUserEmail(siteID, user.ID)
		if err != nil {
			log.Printf("[WARN] can't read email for %s, %v", user.ID, err)
		}
		if email != "" {
			user.EmailSubscription = true
		}

		telegram, err := s.dataService.GetUserTelegram(siteID, user.ID)
		if err != nil {
			log.Printf("[WARN] can't read telegram for %s, %v", user.ID, err)
		}
		user.TelegramSubscription = telegram != ""
	}

	R.RenderJSON(w, user)
}

// PUT /vote/{id}?site=siteID&url=post-url&vote=1 - vote for/against comment
func (s *private) voteCtrl(w http.ResponseWriter, r *http.Request) {
	user := rest.MustGetUserInfo(r)
	locator := store.Locator{SiteID: r.URL.Query().Get("site"), URL: r.URL.Query().Get("url")}
	id := r.PathValue("id")
	log.Printf("[DEBUG] vote for comment %s", id)

	vote := r.URL.Query().Get("vote") == "1"

	if s.isReadOnly(locator) {
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("rejected"), "old post, read-only", rest.ErrReadOnly)
		return
	}

	// check if user blocked
	if s.dataService.IsBlocked(locator.SiteID, user.ID) {
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("rejected"), "user blocked", rest.ErrUserBlocked)
		return
	}

	req := service.VoteReq{
		Locator:   locator,
		CommentID: id,
		UserID:    user.ID,
		UserIP:    extractIP(r.RemoteAddr),
		Val:       vote,
		Visible:   func(c store.Comment) bool { return s.premoderator.VisibleTo(c, user) },
	}
	comment, err := s.dataService.Vote(req)
	if errors.Is(err, service.ErrCommentNotFound) {
		// one answer for a missing and a hidden comment, whatever the store said
		rest.SendErrorJSONAs(w, r, http.StatusBadRequest, err, service.ErrCommentNotFound, "can't vote for comment",
			rest.ErrVoteRejected)
		return
	}
	if err != nil {
		code := parseError(err, rest.ErrVoteRejected)
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't vote for comment", code)
		return
	}
	flushVoted(s.cache, comment)
	R.RenderJSON(w, R.JSON{"id": comment.ID, "score": comment.Score, "vote": comment.Vote})
}

// telegramSubscribeCtrl generates and verifies telegram notification request
// GET /telegram/subscribe?site=siteID<&tkn=token>
func (s *private) telegramSubscribeCtrl(w http.ResponseWriter, r *http.Request) {
	user := rest.MustGetUserInfo(r)

	if s.telegramService == nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError,
			fmt.Errorf("not enabled"), "telegram notifications are not enabled", rest.ErrActionRejected)
		return
	}

	queryToken := r.URL.Query().Get("tkn")
	if queryToken == "" {
		// GET /telegram/subscribe?site=siteID (No token supplied)
		siteID := r.URL.Query().Get("site")
		if siteID == "" {
			rest.SendErrorJSON(w, r, http.StatusBadRequest, fmt.Errorf("missing parameter"), "site parameter is required", rest.ErrInternal)
			return
		}
		// we don't care as much if we can't retrieve the current value of that field for the user, so ignore the error
		if existingAddress, _ := s.dataService.GetUserTelegram(siteID, user.ID); existingAddress != "" {
			rest.SendErrorJSON(w, r, http.StatusConflict,
				fmt.Errorf("already subscribed"), "telegram subscription is already set for this user, delete if first to re-subscribe", rest.ErrActionRejected)
			return
		}
		// generate and send token
		rnd := make([]byte, 20)
		_, _ = rand.Read(rnd) // never fails, crashes the program instead
		tkn := hex.EncodeToString(rnd)
		expires := time.Now().Add(10 * time.Minute)

		s.telegramService.AddToken(tkn, user.ID, siteID, expires)

		R.RenderJSON(w, R.JSON{"token": tkn, "bot": s.telegramService.GetBotUsername()})

		return
	}

	// GET /telegram/subscribe?tkn=token (verify token)
	var address, siteID string
	address, siteID, err := s.telegramService.CheckToken(queryToken, user.ID)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusNotFound, err, "request is not verified yet", rest.ErrInternal)
		return
	}

	log.Printf("[DEBUG] set telegram notifications for user %s", user.ID)

	if _, err := s.dataService.SetUserTelegram(siteID, user.ID, address); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't set telegram for user", rest.ErrInternal)
		return
	}

	R.RenderJSON(w, R.JSON{"updated": true})
}

// DELETE /telegram?site=siteID - removes user's telegram
func (s *private) deleteTelegramCtrl(w http.ResponseWriter, r *http.Request) {
	user := rest.MustGetUserInfo(r)
	siteID := r.URL.Query().Get("site")
	log.Printf("[DEBUG] remove telegram for user %s", user.ID)

	if err := s.dataService.DeleteUserDetail(siteID, user.ID, engine.UserTelegram); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't delete telegram for user", rest.ErrInternal)
		return
	}
	R.RenderJSON(w, R.JSON{"deleted": true})
}

const (
	// userDataPageSize is how many comments userAllDataCtrl requests from the store at a time
	userDataPageSize = 100
	// maxUserDataComments bounds the user data export, so no store can make it run forever; reaching it is logged
	maxUserDataComments = 10000
)

// GET /userdata?site=siteID - exports all data about the user as a json with user info, the stored
// details (notification email and telegram, and website, if any) and list of all comments
func (s *private) userAllDataCtrl(w http.ResponseWriter, r *http.Request) {
	siteID := r.URL.Query().Get("site")
	user := rest.MustGetUserInfo(r)
	userB, err := json.Marshal(&user)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't marshal user info", rest.ErrInternal)
		return
	}

	// the first page is read before anything is written, so a store error still gets a normal JSON error.
	// It is empty for a user without comments, who still gets an export with their info
	page, err := s.dataService.User(siteID, user.ID, userDataPageSize, 0, rest.GetUserOrEmpty(r))
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't get user comments", rest.ErrInternal)
		return
	}

	// details are read before anything is written as well, for the same reason
	detailsB, err := s.userDetailsJSON(siteID, user.ID)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't get user details", rest.ErrInternal)
		return
	}

	exportFile := fmt.Sprintf("%s-%s-%s.json.gz", siteID, user.ID, time.Now().Format("20060102"))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", "attachment;filename="+exportFile)

	// stream page by page, so memory use stays at one page, and the ids of the comments, whatever the user's history.
	// After the first byte an error can only be logged; the gzip stream is then left unterminated,
	// so the client sees a broken download instead of a complete-looking but truncated export.
	gzWriter := gzip.NewWriter(w)
	write := func(b []byte) bool {
		if _, e := gzWriter.Write(b); e != nil {
			log.Printf("[WARN] can't write user data export for %s, %v", user.ID, e)
			return false
		}
		return true
	}
	if !write([]byte(`{"info": `)) || !write(userB) {
		return
	}
	if detailsB != nil && (!write([]byte(`, "details": `)) || !write(detailsB)) {
		return
	}
	if !write([]byte(`, "comments":[`)) {
		return
	}
	// a store may return fewer comments than asked for, or ignore skip and return the same ones again, so the
	// next page starts after the comments returned and a page with nothing new is the end
	seen := map[string]bool{}
	for exported, skip := 0, 0; ; {
		returned := len(page)
		skip += returned
		page = slices.DeleteFunc(page, func(c store.Comment) bool {
			key := c.Locator.URL + "|" + c.ID
			exists := seen[key]
			seen[key] = true
			return exists
		})
		if len(page) == 0 {
			if returned > 0 {
				log.Printf("[WARN] user data export for %s can be incomplete, the store returned the same comments again", user.ID)
			}
			break
		}
		pageB, e := json.Marshal(page)
		if e != nil {
			log.Printf("[WARN] can't marshal user data export for %s, %v", user.ID, e)
			return
		}
		pageB = pageB[1 : len(pageB)-1] // array elements only, the brackets are written once around all pages
		if (exported > 0 && !write([]byte(","))) || !write(pageB) {
			return
		}
		exported += len(page)
		if exported >= maxUserDataComments {
			log.Printf("[WARN] user data export for %s stopped at %d comments", user.ID, exported)
			break
		}
		if page, e = s.dataService.User(siteID, user.ID, userDataPageSize, skip, rest.GetUserOrEmpty(r)); e != nil {
			log.Printf("[WARN] can't get user comments for data export of %s, %v", user.ID, e)
			return
		}
	}
	if !write([]byte(`]}`)) {
		return
	}
	if err = gzWriter.Close(); err != nil {
		log.Printf("[WARN] can't close gzip writer, %v", err)
	}
}

// userDetailsJSON returns the notification details stored for the user, email and telegram, as a json object.
// The result is nil for a user with none of them, so such an export has no "details" key.
func (s *private) userDetailsJSON(siteID, userID string) ([]byte, error) {
	var details struct {
		Email    string `json:"email,omitempty"`
		Telegram string `json:"telegram,omitempty"`
		Website  string `json:"website,omitempty"`
	}
	var err error
	if details.Email, err = s.dataService.GetUserEmail(siteID, userID); err != nil {
		return nil, fmt.Errorf("can't read email: %w", err)
	}
	if details.Telegram, err = s.dataService.GetUserTelegram(siteID, userID); err != nil {
		return nil, fmt.Errorf("can't read telegram: %w", err)
	}
	if details.Website, err = s.dataService.GetUserWebsite(siteID, userID); err != nil {
		return nil, fmt.Errorf("can't read website: %w", err)
	}
	if details.Email == "" && details.Telegram == "" && details.Website == "" {
		return nil, nil
	}
	return json.Marshal(details)
}

// POST /deleteme?site=siteID - deletes nothing itself: makes a deletion request token for the user, valid for
// three months and not usable for login, and returns it with the link to the page where an admin carries it out
func (s *private) deleteMeCtrl(w http.ResponseWriter, r *http.Request) {
	user := rest.MustGetUserInfo(r)
	siteID := r.URL.Query().Get("site")

	claims := token.Claims{
		Audience:  jwt.ClaimStrings{siteID},
		Issuer:    "remark42",
		ExpiresAt: jwt.NewNumericDate(time.Now().AddDate(0, 3, 0)),
		NotBefore: jwt.NewNumericDate(time.Now().Add(-1 * time.Minute)),
		User: &token.User{
			ID:      user.ID,
			Name:    user.Name,
			Picture: user.Picture, // carried so the avatar can be removed when the request is processed
			Attributes: map[string]any{
				"delete_me": true, // prevents this token from being used for login
			},
		},
	}

	tokenStr, err := s.authenticator.TokenService().Token(claims)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't make token", rest.ErrInternal)
		return
	}

	// the page signs the admin's requests for the site it is given, so the link names the user's site
	link := fmt.Sprintf("%s/web/deleteme.html?site_id=%s&token=%s", s.remarkURL, url.QueryEscape(siteID), tokenStr)
	R.RenderJSON(w, R.JSON{"site": siteID, "user_id": user.ID, "token": tokenStr, "link": link})
}

// POST /picture - saves the image from the "file" field of a multipart form and returns its id
func (s *private) savePictureCtrl(w http.ResponseWriter, r *http.Request) {
	if s.disableImages {
		rest.SendErrorJSON(w, r, http.StatusForbidden, fmt.Errorf("rejected"), "image uploads are disabled", rest.ErrActionRejected)
		return
	}

	user := rest.MustGetUserInfo(r)

	// net/http removes the temp files of a parsed form only for the request it created, and the middlewares
	// pass a copy (WithContext) on, so the form is removed here. The removal is deferred before parsing,
	// as ParseMultipartForm can write the form to disk and still return an error.
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	r.Body = http.MaxBytesReader(w, r.Body, 32*1024*1024) // hard cap on upload to prevent memory exhaustion
	// gosec G120: r.Body is already bounded by MaxBytesReader on the line above (32 MB),
	// so ParseMultipartForm cannot read more than that regardless of the in-memory threshold.
	// The 5 MB argument is the soft threshold above which the form is spilled to disk.
	if err := r.ParseMultipartForm(5 * 1024 * 1024); err != nil { //nolint:gosec // bounded by MaxBytesReader above
		rest.SendErrorJSONAs(w, r, http.StatusInternalServerError, err, withoutPath(err, fmt.Errorf("upload storage error")),
			"can't parse multipart form", rest.ErrDecode)
		return
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		// a part over the in-memory limit is read back from a temp file, whose error names its path
		rest.SendErrorJSONAs(w, r, http.StatusInternalServerError, err, withoutPath(err, fmt.Errorf("upload storage error")),
			"can't get image file from the request", rest.ErrInternal)
		return
	}
	defer func() { _ = file.Close() }()

	id, err := s.imageService.Save(user.ID, file)
	if err != nil {
		code := rest.ErrInternal
		if errors.Is(err, image.ErrTooManyPixels) {
			code = rest.ErrImgTooManyPixels
		}
		rest.SendErrorJSONAs(w, r, http.StatusBadRequest, err, imageRejection(err), "can't save image", code)
		return
	}

	R.RenderJSON(w, R.JSON{"id": id})
}

// textOnlyPolicy keeps the text of a comment and drops every tag but a horizontal rule, which is content of its own
var textOnlyPolicy = bluemonday.StrictPolicy().AllowElements("hr")

// noTextLeft tells whether the formatted comment text holds nothing to read. With images disabled this means the
// comment held nothing but images, and the markup that wrapped them, such as a link, emphasis, a list or a quote, is
// left empty, so there is nothing to post
func (s *private) noTextLeft(formattedText string) bool {
	return s.disableImages && strings.TrimSpace(textOnlyPolicy.Sanitize(formattedText)) == ""
}

func (s *private) isReadOnly(locator store.Locator) bool {
	if s.readOnlyAge > 0 {
		// check RO by age
		if info, e := s.dataService.Info(locator, s.readOnlyAge); e == nil && info.ReadOnly {
			return true
		}
	}
	return s.dataService.IsReadOnly(locator) // ro manually
}

// extractIP returns the IP portion of the remote address, handling both IPv4 and IPv6 formats.
// supports "ip:port", "[ip]:port", and bare "ip" formats.
func extractIP(remoteAddr string) string {
	ip, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr // already a bare IP (no port)
	}
	return ip
}

// imageRejection returns err when the image service rejected the upload itself, as too large, not an image or
// malformed, since API users tell those cases apart by the text. Any other error comes from the image store and
// can name a file on the server, so a fixed error is returned in its place
func imageRejection(err error) error {
	for _, prefix := range []string{"can't load image: file is too large", "can't load image: file format not allowed",
		"image rejected: "} {
		if strings.HasPrefix(err.Error(), prefix) {
			return err
		}
	}
	return fmt.Errorf("image store error")
}

// withoutPath returns err, or replacement when err carries a file system path, as the errors of temp files do
func withoutPath(err, replacement error) error {
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		return replacement
	}
	return err
}

// PUT /website?site=site-id with {"website": "https://example.com"} - sets the current user's website.
// Only absolute http(s) URLs of a public host are accepted; an empty value removes the website.
func (s *private) setWebsiteCtrl(w http.ResponseWriter, r *http.Request) {
	user := rest.MustGetUserInfo(r)
	siteID := r.URL.Query().Get("site")
	req := struct {
		Website string `json:"website"`
	}{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, hardBodyLimit)).Decode(&req); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't parse website request", rest.ErrDecode)
		return
	}

	if strings.TrimSpace(req.Website) == "" {
		if err := s.dataService.DeleteUserDetail(siteID, user.ID, engine.UserWebsite); err != nil {
			rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't delete website", rest.ErrInternal)
			return
		}
		R.RenderJSON(w, R.JSON{"website": ""})
		return
	}

	website, err := s.dataService.SetUserWebsite(siteID, user.ID, req.Website)
	if errors.Is(err, service.ErrInvalidWebsite) {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "invalid website", rest.ErrActionRejected)
		return
	}
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't set website", rest.ErrInternal)
		return
	}
	R.RenderJSON(w, R.JSON{"website": website})
}
