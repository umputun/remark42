// Package service wraps engine interfaces with common logic unrelated to any particular engine implementation.
// All consumers should be using service.DataStore and not the naked engine!
package service

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	log "github.com/go-pkgz/lgr"
	"github.com/google/uuid"
	bf "github.com/russross/blackfriday/v2"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
	"github.com/umputun/remark42/backend/app/store/image"
	"github.com/umputun/remark42/backend/app/store/internal/markdown"
)

// DataStore wraps store.Interface with additional methods
type DataStore struct {
	Engine              engine.Interface
	EditDuration        time.Duration // how long the author can edit or delete a comment, 0 allows neither
	AdminStore          admin.Store
	Sites               []string // sites of the server, they share the image store
	MinCommentSize      int
	MaxCommentSize      int
	MaxVotes            int
	RestrictSameIPVotes struct {
		Enabled  bool
		Duration time.Duration
	}
	PositiveScore          bool
	TitleExtractor         *TitleExtractor
	RestrictedWordsMatcher *RestrictedWordsMatcher
	ImageService           *image.Service
	ImageURLSigner         ImageURLSigner // signs the image proxy urls of the comments read, none when nil
	AdminEdits             bool           // let admins edit their own comments with no edit window

	// granular locks
	scopedLocks struct {
		sync.Mutex
		sync.Once
		locks map[string]*scopedLock
	}
}

// ImageURLSigner adds signatures to the image proxy urls of comment html, the image proxy serves no url without one
type ImageURLSigner interface {
	SignURLs(commentHTML string) string
}

// scopedLock is a lock for a single scope with the number of callers holding or waiting for it
type scopedLock struct {
	sync.Mutex
	refs int
}

const defaultCommentMaxSize = 2048
const maxLastCommentsReply = 5000

var nonAdminUser = store.User{}

// ErrRestrictedWordsFound returned in case comment text contains restricted words
var ErrRestrictedWordsFound = fmt.Errorf("comment contains restricted words")

// ErrUserBlocked returned by Create when the author of a new comment is blocked
var ErrUserBlocked = errors.New("user blocked")

// ErrCommentChanged is returned by an approval of a comment whose text is not the one the admin was shown
var ErrCommentChanged = errors.New("comment text has changed")

// ErrCommentNotFound returned by Vote for a comment it can't read and for one the voter can't see, alike
var ErrCommentNotFound = errors.New("comment not found")

// Create prepares comment and forward to Interface.Create
func (s *DataStore) Create(comment store.Comment) (commentID string, err error) {
	if comment, err = s.prepareNewComment(comment); err != nil {
		return "", fmt.Errorf("failed to prepare comment: %w", err)
	}

	// restricted words are checked on new comments only, an import brings back what the site already had
	if !comment.Imported && s.RestrictedWordsMatcher != nil && s.RestrictedWordsMatcher.Match(comment.Locator.SiteID, comment.Text) {
		return "", ErrRestrictedWordsFound
	}

	if comment.Deleted { // only an import brings one, and one deleted before titles were cleared still has its title
		comment.PostTitle = ""
	}

	func() { // keep input title and set to extracted if missing; a deleted comment has no title to show
		if s.TitleExtractor == nil || comment.PostTitle != "" || comment.Deleted {
			return
		}
		title, e := s.TitleExtractor.Get(comment.Locator.URL)
		if e != nil {
			log.Printf("[WARN] failed to set title, %v", e)
			return
		}
		comment.PostTitle = title
	}()

	// the author may have been blocked while the page title was fetched, which can take seconds,
	// and the block removes their comments stored so far. An import brings back what the site had
	if !comment.Imported && s.IsBlocked(comment.Locator.SiteID, comment.User.ID) {
		return "", ErrUserBlocked
	}

	commentID, err = s.Engine.Create(comment)
	if err == nil {
		s.submitImages(comment)
	}
	if err == nil && comment.PendingApproval && !comment.Imported {
		s.checkHold(comment.Locator, commentID)
	}

	if e := s.AdminStore.OnEvent(comment.Locator.SiteID, admin.EvCreate); e != nil {
		log.Printf("[WARN] failed to send create event, %s", e)
	}
	return commentID, err
}

// Find wraps engine's Find call and alter results if needed. User used to alter comments
// in order to differentiate between user's comments vs others comments.
func (s *DataStore) Find(locator store.Locator, sortMethod string, user store.User) ([]store.Comment, error) {
	return s.FindSince(locator, sortMethod, user, time.Time{})
}

// FindSince wraps engine's Find call and alter results if needed. Returns comments after since tx
func (s *DataStore) FindSince(locator store.Locator, sortMethod string, user store.User, since time.Time) ([]store.Comment, error) {
	req := engine.FindRequest{Locator: locator, Sort: sortMethod, Since: since}
	comments, err := s.Engine.Find(req)
	if err != nil {
		return comments, err
	}

	changedSort := false
	flags := s.newUserFlagCache()
	// sets votes controversy for comments added prior to #274
	// also sanitizes locator.URL for comments added prior to #927
	for i, c := range comments {
		if c.Controversy == 0 && len(c.Votes) > 0 {
			c.Controversy = s.controversy(s.upsAndDowns(c))
			if !changedSort && strings.Contains(sortMethod, "controversy") { // trigger sort change
				changedSort = true
			}
		}
		comments[i] = s.alterCommentCached(c, user, flags)
	}

	// resort commits if altered
	if changedSort {
		comments = engine.SortComments(comments, sortMethod)
	}

	return comments, nil
}

// FindRaw returns the post's comments sorted by time as the engine stores them, without the changes
// Find makes for a reader: blocked and verified marks, hidden votes and voter IPs. Used for backups.
func (s *DataStore) FindRaw(locator store.Locator) ([]store.Comment, error) {
	return s.Engine.Find(engine.FindRequest{Locator: locator, Sort: "time"})
}

// Get comment by ID
func (s *DataStore) Get(locator store.Locator, commentID string, user store.User) (store.Comment, error) {
	c, err := s.Engine.Get(engine.GetRequest{Locator: locator, CommentID: commentID})
	if err != nil {
		return store.Comment{}, err
	}
	return s.alterComment(c, user), nil
}

// ReplyDepth returns how many comments stand above the comment in its thread, 0 for a top-level one,
// counting no further than limit. It reads only the stored comments, one per step, since nothing but
// their parent ids is needed. A comment above it that can't be read is an error, as the depth is then
// unknown.
func (s *DataStore) ReplyDepth(locator store.Locator, comment store.Comment, limit int) (int, error) {
	depth := 0
	for comment.ParentID != "" && depth < limit {
		parent, err := s.Engine.Get(engine.GetRequest{Locator: locator, CommentID: comment.ParentID})
		if err != nil {
			return depth, fmt.Errorf("can't read comment %s above %s: %w", comment.ParentID, comment.ID, err)
		}
		comment = parent
		depth++
	}
	return depth, nil
}

// Put updates comment, mutable parts only
func (s *DataStore) Put(locator store.Locator, comment store.Comment) error {
	comment.Locator = locator
	return s.Engine.Update(comment)
}

// prepareNewComment sets new comment fields, hashing and sanitizing data
func (s *DataStore) prepareNewComment(comment store.Comment) (store.Comment, error) {
	// fill ID and time if empty
	if comment.ID == "" {
		comment.ID = uuid.New().String()
	}
	if comment.Timestamp.IsZero() {
		comment.Timestamp = time.Now()
	}
	// reset votes if nothing
	if comment.Votes == nil {
		comment.Votes = make(map[string]bool)
	}
	comment.Sanitize() // clear potentially dangerous js from all parts of comment

	secret, err := s.getSecret(comment.Locator.SiteID)
	if err != nil {
		return store.Comment{}, fmt.Errorf("can't get secret for site %s: %w", comment.Locator.SiteID, err)
	}
	comment.User.HashIP(secret) // replace ip by hash
	return comment, nil
}

// DeleteAll removes all data from site
func (s *DataStore) DeleteAll(siteID string) error {
	req := engine.DeleteRequest{Locator: store.Locator{SiteID: siteID}}
	return s.Engine.Delete(req)
}

// SetPin pin/un-pin comment as special
func (s *DataStore) SetPin(locator store.Locator, commentID string, status bool) error {
	unlock := s.lockScope(locator.URL) // the whole comment is written back, see EditComment
	defer unlock()

	comment, err := s.Engine.Get(engine.GetRequest{Locator: locator, CommentID: commentID})
	if err != nil {
		return err
	}
	comment.Pin = status
	comment.Locator = locator
	return s.Engine.Update(comment)
}

// EditRequest contains fields needed for comment update
type EditRequest struct {
	Text    string
	Orig    string
	Summary string
	Delete  bool
	Admin   bool
	// NeedApproval decides whether the edited comment is held for approval, from the comment as stored, read
	// under the lock of the post, so an approval made after the caller read the comment is not undone. Without
	// it the comment keeps its approval status
	NeedApproval func(stored store.Comment) (bool, error)
}

// EditComment to edit text and update Edit info
func (s *DataStore) EditComment(locator store.Locator, commentID string, req EditRequest) (comment store.Comment, err error) {
	if s.ImageService != nil && !req.Delete {
		// the uploads of the new text are committed once it is stored; an upload staged long before, as for an
		// administrator's edit after the edit window, gets a full cleanup period until then, as a preview gives it
		for _, id := range s.ImageService.ExtractNonProxiedPictures(req.Text) {
			_ = s.ImageService.ResetCleanupTimer(id)
		}
	}
	comment, res, err := s.editComment(locator, commentID, req)

	// the admin store, which may be a remote one, is told with the post unlocked, and also when the write failed
	if res.notify {
		if e := s.AdminStore.OnEvent(comment.Locator.SiteID, res.event); e != nil {
			what := "update"
			if req.Delete {
				what = "delete"
			}
			log.Printf("[WARN] failed to send %s event, %s", what, e)
		}
	}
	if err != nil {
		return comment, err
	}

	if !req.Delete {
		s.commitEditedImages(comment)
	}

	// the pictures go with the post unlocked as well, finding them reads every comment of the author. They
	// go after the commit of the new uploads: a delete that hangs must not leave those in staging for the cleanup
	newText := comment.Text
	if req.Delete {
		newText = ""
	}
	s.deleteRemovedPictures(locator, commentID, comment.User.ID, res.oldText, newText)
	return comment, nil
}

// editResult is what editComment leaves for EditComment to do once the post is unlocked
type editResult struct {
	oldText string          // text before the change, to find the pictures the change removed
	event   admin.EventType // event for the admin store
	notify  bool            // the request got as far as its event
}

// editComment makes the edit or the delete of EditComment. It holds the lock of the post, the one Vote, SetPin and
// SetTitle take. Each of them reads a comment and writes all of it back, so without the lock a vote or a pin made
// between the read and the write of an edit would be lost, and so would an edit made between the read and the
// write of a vote.
func (s *DataStore) editComment(locator store.Locator, commentID string, req EditRequest) (comment store.Comment, res editResult, err error) {
	unlock := s.lockScope(locator.URL)
	defer unlock()

	editAllowed := func(comment store.Comment) error {
		if req.Admin && s.AdminEdits {
			return nil
		}
		// edit allowed in editDuration window only, and a zero window allows none
		if s.EditDuration <= 0 {
			return fmt.Errorf("too late to edit %s, editing is disabled", commentID)
		}
		if time.Now().After(comment.Timestamp.Add(s.EditDuration)) {
			return fmt.Errorf("too late to edit %s", commentID)
		}

		// edit rejected on replayed threads
		if s.HasReplies(comment) {
			return fmt.Errorf("parent comment with reply can't be edited, %s", commentID)
		}
		return nil
	}

	if comment, err = s.Engine.Get(engine.GetRequest{Locator: locator, CommentID: commentID}); err != nil {
		return comment, res, err
	}

	if err = editAllowed(comment); err != nil { //nolint gocritic
		return comment, res, err
	}

	// a soft-deleted comment keeps its author, who must not be able to write text back into it,
	// admin edits included; a repeated delete request is still accepted
	if comment.Deleted && !req.Delete {
		return comment, res, fmt.Errorf("deleted comment can't be edited, %s", commentID)
	}

	if req.Delete { // delete request
		res = editResult{oldText: comment.Text, event: admin.EvDelete, notify: true}
		comment.Deleted = true
		delReq := engine.DeleteRequest{Locator: locator, CommentID: commentID, DeleteMode: store.SoftDelete}
		return comment, res, s.Engine.Delete(delReq)
	}

	if req.NeedApproval != nil {
		pending, e := req.NeedApproval(comment)
		if e != nil {
			return comment, res, fmt.Errorf("can't decide the approval of %s: %w", commentID, e)
		}
		// a published comment an edit holds again was announced when it was published
		if pending && !comment.PendingApproval {
			comment.Released = true
		}
		comment.PendingApproval = pending
	}

	res.oldText = comment.Text
	comment.Text = req.Text
	comment.Orig = req.Orig
	comment.Edit = &store.Edit{Timestamp: time.Now(), Summary: req.Summary}
	comment.Sanitize()
	comment.Locator = locator // the post the comment is stored under, whether sanitizing its url changes it or not

	// match the sanitized text, as Create does, because this is the text to store and show
	if s.RestrictedWordsMatcher != nil && s.RestrictedWordsMatcher.Match(comment.Locator.SiteID, comment.Text) {
		return comment, res, ErrRestrictedWordsFound
	}

	res.event, res.notify = admin.EvUpdate, true
	return comment, res, s.Engine.Update(comment)
}

// HasReplies checks if there is any reply to the comment among the comments of its post
func (s *DataStore) HasReplies(comment store.Comment) bool {
	comments, err := s.Engine.Find(engine.FindRequest{Locator: comment.Locator})
	if err != nil {
		log.Printf("[WARN] can't get comments for reply check, %v", err)
		return false
	}
	// a held reply is not shown to the parent's author, so it neither locks the parent nor tells that it exists
	return slices.ContainsFunc(comments, func(c store.Comment) bool {
		return c.ParentID == comment.ID && !c.Deleted && !c.PendingApproval
	})
}

// UserReplies returns list of all comments replied to given user. It looks for them among the site's
// last maxLastCommentsReply comments, a number the engine caps (bolt returns at most 1000)
func (s *DataStore) UserReplies(siteID, userID string, limit int, duration time.Duration) ([]store.Comment, string, error) {
	comments, e := s.Last(siteID, maxLastCommentsReply, time.Time{}, nonAdminUser)
	if e != nil {
		return nil, "", fmt.Errorf("can't get last comments: %w", e)
	}
	replies := []store.Comment{}

	// get a comment for given userID in order to retrieve name
	userName := ""
	if cc, err := s.User(siteID, userID, 1, 0, nonAdminUser); err == nil && len(cc) > 0 {
		userName = cc[0].User.Name
	}

	// collect replies
	postIDs := map[string]map[string]bool{} // comment IDs of the posts read by parentMissing, by post URL
	for _, c := range comments {
		if len(replies) >= limit || time.Since(c.Timestamp) > duration {
			break
		}

		if c.ParentID != "" && !c.Deleted && c.User.ID != userID { // not interested in replies to yourself
			var pc store.Comment
			if pc, e = s.Get(c.Locator, c.ParentID, nonAdminUser); e != nil {
				if !s.parentMissing(c, postIDs) {
					return nil, "", fmt.Errorf("can't get parent comment: %w", e)
				}
				log.Printf("[DEBUG] skip reply %s to missing comment %s", c.ID, c.ParentID)
				continue
			}
			if pc.User.ID == userID {
				if userName == "" { // the user's own comments may all be deleted; a deleted one keeps the name
					userName = pc.User.Name
				}
				replies = append(replies, c)
			}
		}
	}

	return replies, userName, nil
}

// parentMissing reports whether the post of the reply was read and has no comment with the reply's ParentID,
// as for a reply stored before parents were checked. Get doesn't tell a missing comment from a failed read.
// A post is read once per postIDs, which keeps the comment IDs of the posts read so far by post URL
func (s *DataStore) parentMissing(reply store.Comment, postIDs map[string]map[string]bool) bool {
	ids, ok := postIDs[reply.Locator.URL]
	if !ok {
		comments, err := s.Engine.Find(engine.FindRequest{Locator: reply.Locator})
		if err != nil {
			return false
		}
		ids = make(map[string]bool, len(comments))
		for _, c := range comments {
			ids[c.ID] = true
		}
		postIDs[reply.Locator.URL] = ids
	}
	return !ids[reply.ParentID]
}

// SetTitle puts title from the locator.URL page and overwrites any existing title
func (s *DataStore) SetTitle(locator store.Locator, commentID string) (comment store.Comment, err error) {
	if s.TitleExtractor == nil {
		return comment, fmt.Errorf("no title extractor")
	}

	comment, err = s.Engine.Get(engine.GetRequest{Locator: locator, CommentID: commentID})
	if err != nil {
		return comment, err
	}

	if comment.Deleted { // the engine takes no update for a deleted comment, and a title run goes over every comment
		return comment, nil
	}

	// set title, overwrite the current one
	title, e := s.TitleExtractor.Get(comment.Locator.URL)
	if e != nil {
		return comment, e
	}

	// the page was fetched with the post unlocked, so the comment is read again under the lock: the whole
	// comment is written back, and a vote, a pin or an edit made during the fetch has to stay, see EditComment
	unlock := s.lockScope(locator.URL)
	defer unlock()
	if comment, err = s.Engine.Get(engine.GetRequest{Locator: locator, CommentID: commentID}); err != nil {
		return comment, err
	}
	comment.PostTitle = title
	comment.Locator = locator
	if err = s.Engine.Update(comment); err != nil {
		// the engine refuses to update a deleted comment; one deleted while the page was fetched, or by a user
		// deletion, which takes no post lock, between the read above and the update, is skipped
		if stored, e := s.Engine.Get(engine.GetRequest{Locator: locator, CommentID: commentID}); e == nil && stored.Deleted {
			return stored, nil
		}
	}
	return comment, err
}

// ApproveComments sets the approved status on comments. The boolean approvePrevious defines
// whether or not previous message should be approved as well.
// Returns the approved message and the comments it released from premoderation for the first time, the approved
// one included, which are the ones to announce: a comment released once, rejected and approved again was announced
// at its first release. Nothing is returned when no comment changed, as for a repeated approval. The other comments
// are released only by the approval that releases this one, so a repeated approval does not undo a rejection
// of one of them. On an error the comments released before it are returned with it, as they stay released.
// An approval given the text the admin was shown fails with ErrCommentChanged when the comment has another one now.
func (s *DataStore) ApproveComments(locator store.Locator, commentID string, approveStatus, approvePrevious bool, shown ...string) (
	comment store.Comment, released []store.Comment, err error) {
	comment, changed, first, err := s.setApproval(locator, commentID, approveStatus, shown...)
	if err != nil {
		return comment, nil, err
	}
	if comment.Deleted || !changed {
		return comment, nil, nil
	}
	if !approveStatus {
		return comment, nil, nil
	}
	if first {
		released = append(released, comment)
	}
	if !approvePrevious {
		return comment, released, nil
	}

	// all the author's comments, page by page and held ones included, as the held ones are those to release
	held := []store.Comment{}
	err = s.eachUserComment(locator.SiteID, comment.User.ID, func(c store.Comment) {
		if c.User.ID == comment.User.ID && c.PendingApproval && (c.ID != commentID || c.Locator.URL != comment.Locator.URL) {
			held = append(held, c)
		}
	})
	if err != nil {
		return comment, released, err
	}

	// approve the other unapproved ones, each read again under the lock of its own post
	for _, c := range held {
		rc, _, rcFirst, e := s.setApproval(c.Locator, c.ID, true)
		if e != nil {
			return comment, released, e
		}
		if rcFirst {
			released = append(released, rc)
		}
	}
	return comment, released, nil
}

// setApproval approves the comment or holds it again, and reports whether its status changed and whether the
// approval released it for the first time. It holds the lock of the post that edits, votes and pins take, as the
// whole comment is written back, see EditComment. A deleted comment is returned as it is
func (s *DataStore) setApproval(locator store.Locator, commentID string, approve bool, shown ...string) (
	comment store.Comment, changed, firstRelease bool, err error) {
	unlock := s.lockScope(locator.URL)
	defer unlock()

	comment, err = s.Engine.Get(engine.GetRequest{Locator: locator, CommentID: commentID})
	if err != nil || comment.Deleted || comment.PendingApproval == !approve {
		return comment, false, false, err
	}
	// compared as a read returns it: the stored text has no image signatures, and an old one no marks on its links
	if approve && len(shown) > 0 && s.alterComment(comment, store.User{}).Text != shown[0] {
		return comment, false, false, ErrCommentChanged
	}
	firstRelease = approve && !comment.Released
	comment.PendingApproval = !approve
	// past the check above an approval releases the comment, and a rejection holds one that was published,
	// which was announced then
	comment.Released = true
	comment.Locator = locator
	if e := s.Engine.Update(comment); e != nil {
		return comment, false, false, e
	}
	return comment, true, firstRelease, nil
}

// checkHold logs an error when a comment created held is stored without the hold, as by a remote store built
// before premoderation, which shows it to everyone. Released tells an approval made meanwhile from a dropped hold.
// The check is best-effort: the comment is stored either way
func (s *DataStore) checkHold(locator store.Locator, commentID string) {
	c, err := s.Engine.Get(engine.GetRequest{Locator: locator, CommentID: commentID})
	if err != nil {
		log.Printf("[WARN] can't read comment %s back to check its premoderation hold, %v", commentID, err)
		return
	}
	if !c.PendingApproval && !c.Released && !c.Deleted {
		log.Printf("[ERROR] the store dropped the premoderation hold of comment %s on %s, "+
			"update the remote store to keep held comments", commentID, locator.URL)
	}
}

// Counts returns postID+count list for given comments. It leaves out the posts it can't count and returns
// the last error along with the rest of the list
func (s *DataStore) Counts(siteID string, postIDs []string) ([]store.PostInfo, error) {
	res := []store.PostInfo{}
	var lastErr error
	for _, p := range postIDs {
		req := engine.FindRequest{Locator: store.Locator{SiteID: siteID, URL: p}}
		c, err := s.Engine.Count(req)
		if err != nil {
			lastErr = fmt.Errorf("can't count comments of %s: %w", p, err)
			if errors.Is(err, engine.ErrSiteNotFound) {
				break // no other post of this site can be counted either
			}
			continue
		}
		res = append(res, store.PostInfo{URL: p, Count: c})
	}
	return res, lastErr
}

// CommentSizeLimit returns how many characters a comment can have: MaxCommentSize, or the default for zero and less
func (s *DataStore) CommentSizeLimit() int {
	if s.MaxCommentSize <= 0 {
		return defaultCommentMaxSize
	}
	return s.MaxCommentSize
}

// ValidateComment checks if comment size below max and user fields set.
// It also validates the absence of relative links as they are almost never the intention of the commenter,
// usually added by mistakes and only create confusion.
func (s *DataStore) ValidateComment(c *store.Comment) error {
	maxSize := s.CommentSizeLimit()
	if c.Orig == "" {
		return fmt.Errorf("empty comment text")
	}
	commentLength := len([]rune(c.Orig))
	if commentLength > maxSize {
		return fmt.Errorf("comment text exceeded max allowed size %d (%d)", maxSize, commentLength)
	}
	if s.MinCommentSize > 0 && commentLength < s.MinCommentSize {
		return fmt.Errorf("comment text is smaller than min allowed size %d (%d)", s.MinCommentSize, commentLength)
	}
	if c.User.ID == "" || c.User.Name == "" {
		return fmt.Errorf("empty user info")
	}

	// the links are read from the parsed text, so no renderer is needed
	doc, err := parseMarkdown(bf.New(bf.WithExtensions(markdown.Extensions)), c.Orig)
	if err != nil {
		return err
	}
	var wrongLinkError error
	doc.Walk(func(node *bf.Node, _ bool) bf.WalkStatus {
		if len(node.Destination) != 0 &&
			(!strings.HasPrefix(string(node.Destination), "http://") && !strings.HasPrefix(string(node.Destination), "https://") && !strings.HasPrefix(string(node.Destination), "mailto:")) {
			wrongLinkError = fmt.Errorf("links should start with mailto:, http:// or https://")
			return bf.Terminate
		}
		return bf.GoToNext
	})
	return wrongLinkError
}

// parseMarkdown parses the comment text, the parser panics on some text, which is refused then
func parseMarkdown(parser *bf.Markdown, txt string) (doc *bf.Node, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[WARN] can't parse comment text, %v", rec)
			err = fmt.Errorf("can't parse comment text")
		}
	}()
	return parser.Parse([]byte(txt)), nil
}

// IsAdmin checks if usesID in the list of admins
func (s *DataStore) IsAdmin(siteID, userID string) bool {
	admins, err := s.AdminStore.Admins(siteID)
	if err != nil {
		log.Printf("[WARN] can't get admins for %s, %v", siteID, err)
		return false
	}
	return slices.Contains(admins, userID)
}

// IsReadOnly checks if post read-only
func (s *DataStore) IsReadOnly(locator store.Locator) bool {
	req := engine.FlagRequest{Locator: locator, Flag: engine.ReadOnly}
	ro, err := s.Engine.Flag(req)
	return err == nil && ro
}

// SetReadOnly set/reset read-only flag
func (s *DataStore) SetReadOnly(locator store.Locator, status bool) error {
	roStatus := engine.FlagFalse
	if status {
		roStatus = engine.FlagTrue
	}
	req := engine.FlagRequest{Locator: locator, Flag: engine.ReadOnly, Update: roStatus}
	if _, err := s.Engine.Flag(req); err != nil {
		return err
	}
	// a new comment is stored under the sanitized url of its post, and every spelling of the url that
	// sanitizes the same way reaches that post, so the flag is kept for the sanitized url as well
	if clean := (&store.Comment{}).SanitizeAsURL(locator.URL); clean != "" && clean != locator.URL {
		req.Locator.URL = clean
		if _, err := s.Engine.Flag(req); err != nil {
			return err
		}
	}
	return nil
}

// IsVerified checks if user verified
func (s *DataStore) IsVerified(siteID, userID string) bool {
	req := engine.FlagRequest{Locator: store.Locator{SiteID: siteID}, UserID: userID, Flag: engine.Verified}
	ro, err := s.Engine.Flag(req)
	return err == nil && ro
}

// SetVerified set/reset verified status for user
func (s *DataStore) SetVerified(siteID, userID string, status bool) error {
	roStatus := engine.FlagFalse
	if status {
		roStatus = engine.FlagTrue
	}
	req := engine.FlagRequest{Locator: store.Locator{SiteID: siteID}, UserID: userID, Flag: engine.Verified, Update: roStatus}
	_, err := s.Engine.Flag(req)
	return err
}

// IsBlocked checks if user blocked
func (s *DataStore) IsBlocked(siteID, userID string) bool {
	req := engine.FlagRequest{Locator: store.Locator{SiteID: siteID}, UserID: userID, Flag: engine.Blocked}
	ro, err := s.Engine.Flag(req)
	return err == nil && ro
}

// AdminForSite reports whether the user administers the site. Admin status is kept per site, so a user who
// is an admin of one site is not an admin of another, while the basic-auth admin, who has no site of their
// own, is an admin of every site.
func (s *DataStore) AdminForSite(siteID string, user store.User) bool {
	if !user.Admin {
		return false
	}
	if user.SiteID == "" || user.SiteID == siteID {
		return true
	}
	return s.IsAdmin(siteID, user.ID)

}

// SetBlock set/reset blocked status for user, for ttl or for good when it is zero
func (s *DataStore) SetBlock(siteID, userID string, status bool, ttl time.Duration) error {
	roStatus := engine.FlagFalse
	if status {
		roStatus = engine.FlagTrue
	}
	req := engine.FlagRequest{Locator: store.Locator{SiteID: siteID}, UserID: userID,
		Flag: engine.Blocked, Update: roStatus, TTL: ttl}
	_, err := s.Engine.Flag(req)
	return err
}

// BlockedUsers returns list with all blocked users for given siteID
func (s *DataStore) BlockedUsers(siteID string) (res []store.BlockedUser, err error) {
	blocked, e := s.Engine.ListFlags(engine.FlagRequest{Locator: store.Locator{SiteID: siteID}, Flag: engine.Blocked})
	if e != nil {
		return nil, fmt.Errorf("can't get list of blocked users for %s: %w", siteID, e)
	}
	for _, v := range blocked {
		b, ok := v.(store.BlockedUser)
		if !ok {
			return nil, fmt.Errorf("can't get list of blocked users for %s: unexpected entry %T", siteID, v)
		}
		res = append(res, b)
	}
	return res, nil
}

// Info get post info
func (s *DataStore) Info(locator store.Locator, readonlyAge int) (store.PostInfo, error) {
	req := engine.InfoRequest{Locator: locator, ReadOnlyAge: readonlyAge}
	res, err := s.Engine.Info(req)
	if err != nil {
		return store.PostInfo{}, err
	}
	if len(res) == 0 {
		return store.PostInfo{}, fmt.Errorf("post %+v not found", locator)
	}
	// URL request
	if locator.URL != "" {
		return res[0], nil
	}
	// site-wide request which returned multiple store.PostInfo, so that URL and ReadOnly flags don't make sense
	var info store.PostInfo
	for _, i := range res {
		info.Count += i.Count
		if i.FirstTS.IsZero() { // a post with held comments only has no times yet
			continue
		}
		info.MoveTimes(i.FirstTS)
		info.MoveTimes(i.LastTS)
	}
	return info, nil

}

// Delete comment by id. The pictures its author uploaded go with it once the engine has deleted it, unless another
// comment still shows them, see deleteRemovedPictures
func (s *DataStore) Delete(locator store.Locator, commentID string, mode store.DeleteMode) error {
	if e := s.AdminStore.OnEvent(locator.SiteID, admin.EvDelete); e != nil {
		log.Printf("[WARN] failed to send delete event, %s", e)
	}
	comment, err := s.deleteComment(locator, commentID, mode)
	if err != nil {
		return err
	}
	// the pictures go with the post unlocked, finding them reads every comment of the author
	s.deleteRemovedPictures(locator, commentID, comment.User.ID, comment.Text, "")
	return nil
}

// deleteComment reads the comment, to learn its author and pictures, and deletes it, holding the lock of the post
// that edits, votes, pins and title updates take, so the text read is the text deleted
func (s *DataStore) deleteComment(locator store.Locator, commentID string, mode store.DeleteMode) (store.Comment, error) {
	unlock := s.lockScope(locator.URL)
	defer unlock()
	comment, err := s.Engine.Get(engine.GetRequest{Locator: locator, CommentID: commentID})
	if err != nil {
		return comment, err
	}
	return comment, s.Engine.Delete(engine.DeleteRequest{Locator: locator, CommentID: commentID, DeleteMode: mode})
}

// DeleteUser removes all comments from user, along with the pictures used in them that the user's comments on
// other sites don't show
func (s *DataStore) DeleteUser(siteID, userID string, mode store.DeleteMode) error {
	// collect the pictures before the comments are blanked, delete them only once the comments are gone
	imgIDs := s.userPictures(siteID, userID)
	req := engine.DeleteRequest{Locator: store.Locator{SiteID: siteID}, UserID: userID, DeleteMode: mode}
	if err := s.Engine.Delete(req); err != nil {
		return err
	}
	if len(imgIDs) == 0 {
		return nil
	}

	// read after the comments are gone: of two sites deleting the user at once, the last one finds no other
	keep, err := s.picturesOnOtherSites(siteID, userID)
	if err != nil {
		log.Printf("[WARN] can't get comments of user %s for image cleanup, %v", userID, err)
		return nil
	}
	for _, id := range imgIDs {
		if slices.Contains(keep, id) {
			continue
		}
		if err := s.ImageService.Delete(id); err != nil {
			log.Printf("[WARN] failed to delete image %s on user %s deletion, %v", id, userID, err)
		}
	}
	return nil
}

// eachUserComment calls fn for every comment of the user on the site, held ones included, reading them page by
// page and keeping no page once it is passed on. It stops on a page with nothing new, as an engine may ignore
// Skip. For a user with no comments fn is never called
func (s *DataStore) eachUserComment(siteID, userID string, fn func(c store.Comment)) error {
	seen := map[string]bool{}
	for skip := 0; ; {
		comments, err := s.Engine.Find(engine.FindRequest{Locator: store.Locator{SiteID: siteID}, UserID: userID, Skip: skip,
			AdminRequest: true})
		if err != nil {
			return err
		}
		added := 0
		for _, c := range comments {
			key := c.Locator.URL + "|" + c.ID
			if seen[key] {
				continue
			}
			seen[key] = true
			added++
			fn(c)
		}
		if added == 0 {
			return nil
		}
		skip += len(comments)
	}
}

// List of commented posts
func (s *DataStore) List(siteID string, limit, skip int) ([]store.PostInfo, error) {
	req := engine.InfoRequest{Locator: store.Locator{SiteID: siteID}, Limit: limit, Skip: skip}
	return s.Engine.Info(req)
}

// Count gets number of comments for the post
func (s *DataStore) Count(locator store.Locator) (int, error) {
	req := engine.FindRequest{Locator: locator}
	return s.Engine.Count(req)
}

// User gets comment for given userID on siteID. The held comments are included for the site's admins and for
// the user reading their own comments
func (s *DataStore) User(siteID, userID string, limit, skip int, user store.User) ([]store.Comment, error) {
	req := engine.FindRequest{Locator: store.Locator{SiteID: siteID}, UserID: userID,
		Limit: limit, Skip: skip, Sort: "-time", AdminRequest: s.ownOrAdmin(siteID, userID, user)}
	comments, err := s.Engine.Find(req)
	if err != nil {
		return comments, err
	}
	return s.alterComments(comments, user), nil
}

// UserCount is comments count by user, the held ones included for the readers User lists them for, so the count
// tells such a reader how many comments they can page through
func (s *DataStore) UserCount(siteID, userID string, user store.User) (int, error) {
	req := engine.FindRequest{Locator: store.Locator{SiteID: siteID}, UserID: userID, AdminRequest: s.ownOrAdmin(siteID, userID, user)}
	return s.Engine.Count(req)
}

// ownOrAdmin reports whether the reader sees the held comments of the user: they are the user, or an admin of the site
func (s *DataStore) ownOrAdmin(siteID, userID string, user store.User) bool {
	return (user.ID != "" && user.ID == userID) || s.AdminForSite(siteID, user)
}

// Last gets last comments for site, cross-post. Limited by count and optional since ts
func (s *DataStore) Last(siteID string, limit int, since time.Time, user store.User) ([]store.Comment, error) {
	req := engine.FindRequest{Locator: store.Locator{SiteID: siteID}, Limit: limit, Since: since, Sort: "-time", AdminRequest: s.AdminForSite(siteID, user)}
	comments, err := s.Engine.Find(req)
	if err != nil {
		return comments, err
	}
	return s.alterComments(comments, user), nil
}

// Close store service
func (s *DataStore) Close() error {
	var errs []error
	if s.TitleExtractor != nil {
		errs = append(errs, s.TitleExtractor.Close())
	}
	errs = append(errs, s.Engine.Close())
	return errors.Join(errs...)
}

// lockScope pulls lock from the map if found or creates a new one, locks it and returns the func to unlock it.
// The lock stays in the map only while somebody holds or waits for it. The id is whatever the caller sent and
// may not match any post, so keeping a lock for every id ever seen would grow the map without limit.
func (s *DataStore) lockScope(id string) (unlock func()) {
	s.scopedLocks.Do(func() { s.scopedLocks.locks = map[string]*scopedLock{} })

	s.scopedLocks.Lock()
	lock, ok := s.scopedLocks.locks[id]
	if !ok {
		lock = &scopedLock{}
		s.scopedLocks.locks[id] = lock
	}
	lock.refs++
	s.scopedLocks.Unlock()

	lock.Lock()
	return func() {
		lock.Unlock()

		s.scopedLocks.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(s.scopedLocks.locks, id)
		}
		s.scopedLocks.Unlock()
	}
}

// get secret for given siteID
// Note: siteID ignored for the default admin.Static store
func (s *DataStore) getSecret(siteID string) (secret string, err error) {
	if secret, err = s.AdminStore.Key(siteID); err != nil {
		return "", fmt.Errorf("can't get secret for site %s: %w", siteID, err)
	}

	ok, err := s.AdminStore.Enabled(siteID)
	if err != nil {
		return "", fmt.Errorf("can't check secret enabled for site %s: %w", siteID, err)
	}
	if !ok {
		return "", fmt.Errorf("site %s disabled", siteID)
	}
	return secret, nil
}
