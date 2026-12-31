package api

import (
	"bytes"
	"crypto/sha1" // nolint
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	cache "github.com/go-pkgz/lcw/v2"
	log "github.com/go-pkgz/lgr"
	R "github.com/go-pkgz/rest"
	"github.com/skip2/go-qrcode"

	"github.com/umputun/remark42/backend/app/rest"
	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/image"
	"github.com/umputun/remark42/backend/app/store/service"
)

type public struct {
	dataService      pubStore
	cache            LoadingCache
	readOnlyAge      int
	commentFormatter *store.CommentFormatter
	imageService     *image.Service
	premoderator     Premoderator
}

type pubStore interface {
	Get(locator store.Locator, commentID string, user store.User) (store.Comment, error)
	FindSince(locator store.Locator, sort string, user store.User, since time.Time) ([]store.Comment, error)
	Last(siteID string, limit int, since time.Time, user store.User) ([]store.Comment, error)
	User(siteID, userID string, limit, skip int, user store.User) ([]store.Comment, error)
	UserCount(siteID, userID string, user store.User) (int, error)
	Count(locator store.Locator) (int, error)
	List(siteID string, limit, skip int) ([]store.PostInfo, error)
	Info(locator store.Locator, readonlyAge int) (store.PostInfo, error)
	IsReadOnly(locator store.Locator) bool
	Counts(siteID string, postIDs []string) ([]store.PostInfo, error)
	IsBlocked(siteID, userID string) bool
	GetUserWebsite(siteID, userID string) (string, error)
}

// GET /find?site=siteID&url=post-url&format=[tree|plain]&sort=[+/-time|+/-score|+/-controversy]&view=[user|all]&since=unix_ts_msec&limit=100&offset_id={id}
// find comments for given post. Returns in tree or plain formats, sorted.
//
// When `url` parameter is not set (e.g. request is for site-wide comments), does not return deleted comments.
//
// When `limit` is set, first {limit} comments are returned. When `offset_id` is set, comments are returned starting
// after the comment with the given id.
// format="tree" limits comments by top-level comments and all their replies,
// and never returns parent comment with only part of replies.
//
// `count` in the response refers to total number of comments that are neither deleted nor held for premoderation,
// `count_left` to amount of comments left to be returned _including deleted_.
func (s *public) findCommentsCtrl(w http.ResponseWriter, r *http.Request) {
	locator := store.Locator{SiteID: r.URL.Query().Get("site"), URL: r.URL.Query().Get("url")}
	sort := r.URL.Query().Get("sort")
	if strings.HasPrefix(sort, " ") { // restore + replaced by " "
		sort = "+" + sort[1:]
	}

	view := r.URL.Query().Get("view")
	since, err := s.parseSince(r)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't parse since", rest.ErrCommentNotFound)
		return
	}
	format := r.URL.Query().Get("format")
	if format == "tree" {
		since = time.Time{} // since doesn't make sense for tree
	}

	limitParam := r.URL.Query().Get("limit")
	var limit int
	if limitParam != "" {
		if limit, err = strconv.Atoi(limitParam); err != nil {
			rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "bad limit value", rest.ErrCommentNotFound)
			return
		}
	}

	// not checked for a UUID: imported comments keep the IDs of the system they came from
	offsetID := r.URL.Query().Get("offset_id")

	log.Printf("[DEBUG] get comments for %+v, sort %s, format %s, since %v, limit %d, offset %s", locator, sort, format, since, limit, offsetID)

	key := cache.NewKey(locator.SiteID).ID(urlKey(r, true)).Scopes(locator.SiteID, locator.URL)
	s.cachedJSON(w, r, key, func() (any, error) {
		user := rest.GetUserOrEmpty(r)
		comments, e := s.dataService.FindSince(locator, sort, user, since)
		if e != nil {
			comments = []store.Comment{} // error should clear comments and continue for post info
			e = errIncomplete
		}

		unfilteredComments := comments // FilterVisibleTo returns a copy and leaves these for the tree
		comments = s.premoderator.FilterVisibleTo(unfilteredComments, user)

		var commentsInfo store.PostInfo
		if info, ee := s.dataService.Info(locator, s.readOnlyAge); ee == nil {
			commentsInfo = info
		} else if len(unfilteredComments) > 0 || !since.IsZero() {
			// a post without comments may have no info, but with since the list is empty for other posts too
			e = errIncomplete
		}

		// counted before the view, which keeps only the id and the user and so loses which comments are held
		if !since.IsZero() { // if since is set, number of comments can be different from total in the DB
			commentsInfo.Count = 0
			for _, c := range comments {
				if !c.Deleted && !c.PendingApproval {
					commentsInfo.Count++
				}
			}
		}
		comments = s.applyView(comments, view)
		// the tree of the full comments keeps a held parent of a visible reply, masked, while the tree of the user
		// view has every comment as a top-level node, as the view clears the parents
		treeComments := unfilteredComments
		if strings.EqualFold(view, "user") {
			treeComments = comments
		}

		// post might be readonly without any comments, Info call will fail then and ReadOnly flag should be checked separately
		if !commentsInfo.ReadOnly && locator.URL != "" && s.dataService.IsReadOnly(locator) {
			commentsInfo.ReadOnly = true
		}

		if format == "tree" {
			withInfo := treeWithInfo{Tree: service.MakeTree(treeComments, sort, limit, offsetID, user, s.premoderator.IsAdmin(locator.SiteID, user)), Info: commentsInfo}
			withInfo.Info.CountLeft = withInfo.CountLeft()
			withInfo.Info.LastComment = withInfo.LastComment()
			// a first page with more to come lists the pins of the later pages too; a whole thread holds its pins
			if limit > 0 && offsetID == "" && withInfo.Info.CountLeft > 0 {
				withInfo.Pinned = pinnedComments(comments)
			}
			if withInfo.Nodes == nil { // eliminate json nil serialization
				withInfo.Nodes = []*service.Node{}
			}
			return withInfo, e
		}
		if limit > 0 || offsetID != "" {
			comments, commentsInfo.CountLeft = limitComments(comments, limit, offsetID)
		}
		if limit > 0 && len(comments) > 0 {
			commentsInfo.LastComment = comments[len(comments)-1].ID
		}
		return commentsWithInfo{Comments: comments, Info: commentsInfo}, e
	}, http.StatusBadRequest, "can't find comments", rest.ErrCommentNotFound)
}

// GET /info?site=siteID&url=post-url - get info about the post
func (s *public) infoCtrl(w http.ResponseWriter, r *http.Request) {
	locator := store.Locator{SiteID: r.URL.Query().Get("site"), URL: r.URL.Query().Get("url")}

	key := cache.NewKey(locator.SiteID).ID(urlKey(r, false)).Scopes(locator.SiteID, locator.URL)
	s.cachedJSON(w, r, key, func() (any, error) {
		return s.dataService.Info(locator, s.readOnlyAge)
	}, http.StatusBadRequest, "can't get post info", rest.ErrPostNotFound)
}

// GET /last/{limit}?site=siteID&since=unix_ts_msec - last comments for the siteID, across all posts, sorted by time, optionally
// limited with "since" param
func (s *public) lastCommentsCtrl(w http.ResponseWriter, r *http.Request) {
	siteID := r.URL.Query().Get("site")
	log.Printf("[DEBUG] get last comments for %s", siteID)

	limit, err := strconv.Atoi(r.PathValue("limit"))
	if err != nil {
		limit = 0
	}

	sinceTime, err := s.parseSince(r)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't translate since parameter", rest.ErrDecode)
		return
	}

	key := cache.NewKey(siteID).ID(urlKey(r, true)).Scopes(siteID, lastCommentsScope, lastVotesScope)
	s.cachedJSON(w, r, key, func() (any, error) {
		user := rest.GetUserOrEmpty(r)
		comments, e := s.dataService.Last(siteID, limit, sinceTime, user)
		if e != nil {
			return nil, e
		}

		// filter deleted from last comments view. Blocked marked as deleted and will sneak in without
		deleteFilter := func(c store.Comment) bool { return !c.Deleted }
		comments = filterComments(comments, deleteFilter)
		// we don't want to leak unapproved comments
		return s.premoderator.FilterVisibleTo(comments, user), nil
	}, http.StatusInternalServerError, "can't get last comments", rest.ErrInternal)
}

// GET /id/{id}?site=siteID&url=post-url - gets a comment by id
func (s *public) commentByIDCtrl(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	siteID := r.URL.Query().Get("site")
	url := r.URL.Query().Get("url")

	log.Printf("[DEBUG] get comments by id %s, %s %s", id, siteID, url)
	user := rest.GetUserOrEmpty(r)

	comment, err := s.dataService.Get(store.Locator{SiteID: siteID, URL: url}, id, user)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't get comment by id", rest.ErrCommentNotFound)
		return
	}

	if !s.premoderator.VisibleTo(comment, user) {
		// the answer of a comment that does not exist, so a held one is not revealed by a different error
		rest.SendErrorJSON(w, r, http.StatusBadRequest, fmt.Errorf("no value for %s", id),
			"can't get comment by id", rest.ErrCommentNotFound)
		return
	}

	if err = R.RenderJSONWithHTML(w, r, comment); err != nil {
		log.Printf("[WARN] can't render last comments for url=%s, id=%s", url, id)
	}
}

// GET /comments?site=siteID&user=id&limit=123&skip=10 - returns comments for given userID
func (s *public) findUserCommentsCtrl(w http.ResponseWriter, r *http.Request) {
	userID := r.URL.Query().Get("user")
	siteID := r.URL.Query().Get("site")

	getNumWithDef := func(key string) int {
		res, err := strconv.Atoi(r.URL.Query().Get(key))
		if err != nil {
			res = 0
		}
		return res
	}

	limit, skip := getNumWithDef("limit"), getNumWithDef("skip")

	type userComments struct {
		Comments []store.Comment `json:"comments"`
		Count    int             `json:"count"`
	}

	log.Printf("[DEBUG] get comments for userID %s, %s", userID, siteID)

	key := cache.NewKey(siteID).ID(urlKey(r, true)).Scopes(userID, siteID)
	s.cachedJSON(w, r, key, func() (any, error) {
		user := rest.GetUserOrEmpty(r)
		comments, e := s.dataService.User(siteID, userID, limit, skip, user)
		if e != nil {
			return nil, e
		}

		// filter deleted from the user's comments view. Blocked users' comments are marked as deleted
		// and would sneak in without
		deleteFilter := func(c store.Comment) bool { return !c.Deleted }
		comments = filterComments(comments, deleteFilter)
		// we don't want to leak unapproved comments
		comments = s.premoderator.FilterVisibleTo(comments, user)

		count, e := s.dataService.UserCount(siteID, userID, user)
		if e != nil {
			return nil, e
		}
		return userComments{Comments: comments, Count: count}, nil

	}, http.StatusBadRequest, "can't get comment by user id", rest.ErrCommentNotFound)
}

// GET /website?site=siteID&user=userID - returns the website shown in the user's profile. The answer is the same
// empty website for a user without one, for a blocked user and for an id nobody has
func (s *public) getWebsiteCtrl(w http.ResponseWriter, r *http.Request) {
	siteID, userID := r.URL.Query().Get("site"), r.URL.Query().Get("user")
	website, err := s.dataService.GetUserWebsite(siteID, userID)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't get website", rest.ErrInternal)
		return
	}
	if website != "" && s.dataService.IsBlocked(siteID, userID) {
		website = ""
	}
	R.RenderJSON(w, R.JSON{"website": website})
}

// GET /count?site=siteID&url=post-url - get number of comments for given post
func (s *public) countCtrl(w http.ResponseWriter, r *http.Request) {
	locator := store.Locator{SiteID: r.URL.Query().Get("site"), URL: r.URL.Query().Get("url")}
	count, err := s.dataService.Count(locator)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't get count", rest.ErrPostNotFound)
		return
	}
	R.RenderJSON(w, R.JSON{"count": count, "locator": locator})
}

// POST /counts?site=siteID - get number of comments for posts from post body
func (s *public) countMultiCtrl(w http.ResponseWriter, r *http.Request) {
	const countBodyLimit int64 = 1024 * 128 // count request can be big for some site because it lists all urls
	siteID := r.URL.Query().Get("site")
	posts := []string{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, countBodyLimit)).Decode(&posts); err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "can't get list of posts from request", rest.ErrSiteNotFound)
		return
	}

	// key could be long for multiple posts, make it sha1. Every post is quoted and the list is kept apart
	// from the request url, which holds no line break, so different lists never share a key
	k := fmt.Sprintf("%s\n%q", urlKey(r, false), posts)
	h := sha1.Sum([]byte(k)) // nolint
	sha := base64.URLEncoding.EncodeToString(h[:])

	key := cache.NewKey(siteID).ID(sha).Scopes(siteID)
	s.cachedJSON(w, r, key, func() (any, error) {
		counts, e := s.dataService.Counts(siteID, posts)
		if e != nil {
			e = errIncomplete
		}
		return counts, e
	}, http.StatusBadRequest, "can't get counts for "+siteID, rest.ErrSiteNotFound)
}

// GET /list?site=siteID&limit=50&skip=10 - list posts with comments
func (s *public) listCtrl(w http.ResponseWriter, r *http.Request) {
	siteID := r.URL.Query().Get("site")
	limit, skip := 0, 0

	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil {
		limit = v
	}
	if v, err := strconv.Atoi(r.URL.Query().Get("skip")); err == nil {
		skip = v
	}

	key := cache.NewKey(siteID).ID(urlKey(r, false)).Scopes(siteID)
	s.cachedJSON(w, r, key, func() (any, error) {
		return s.dataService.List(siteID, limit, skip)
	}, http.StatusBadRequest, "can't get list of comments for "+siteID, rest.ErrSiteNotFound)
}

// errIncomplete is returned by a load along with a response made without some of the stored data
var errIncomplete = errors.New("incomplete response")

// cachedJSON responds with the JSON of what load returns, cached under key. A load error is not cached
// and is sent as a JSON error with errStatus, errDetails and errCode. The response that comes with
// errIncomplete is sent as usual but not cached, so a store that is down for a moment does not leave it there
func (s *public) cachedJSON(w http.ResponseWriter, r *http.Request, key cache.Key, load func() (any, error),
	errStatus int, errDetails string, errCode int) {
	data, err := s.cache.Get(key, func() ([]byte, error) {
		v, e := load()
		if e != nil && !errors.Is(e, errIncomplete) {
			return nil, e
		}
		encoded, encodeErr := encodeJSONWithHTML(v)
		if encodeErr != nil {
			return nil, encodeErr
		}
		return encoded, e
	})
	if err != nil && !errors.Is(err, errIncomplete) {
		rest.SendErrorJSONFromHelper(w, r, errStatus, err, errDetails, errCode)
		return
	}
	if err = R.RenderJSONFromBytes(w, r, data); err != nil {
		log.Printf("[WARN] can't render %s, %v", r.URL.Path, err)
	}
}

// sendPictureError writes a no-store Cache-Control header and delegates to rest.SendErrorJSON.
// Used by every rejection branch in loadPictureCtrl so error responses never inherit the
// 7-day client cache of the success path.
func sendPictureError(w http.ResponseWriter, r *http.Request, status int, err error, details string, code int) {
	w.Header().Set("Cache-Control", "no-store")
	rest.SendErrorJSONFromHelper(w, r, status, err, details, code)
}

// GET /picture/{user}/{id} - get picture
func (s *public) loadPictureCtrl(w http.ResponseWriter, r *http.Request) {
	rest.SetImageDefenseHeaders(w)

	user, imgID := r.PathValue("user"), r.PathValue("id")
	if user == "" || imgID == "" || !image.SafeIDSegment(user) || !image.SafeIDSegment(imgID) {
		log.Printf("[WARN] rejected picture request with unsafe id segments user=%q id=%q", user, imgID)
		sendPictureError(w, r, http.StatusBadRequest, fmt.Errorf("invalid picture id"), "invalid picture id", rest.ErrAssetNotFound)
		return
	}
	id := user + "/" + imgID
	img, err := s.imageService.Load(id)
	if err != nil {
		log.Printf("[WARN] can't load image %s: %v", id, err)
		sendPictureError(w, r, http.StatusBadRequest, fmt.Errorf("image not found"), "can't get image", rest.ErrAssetNotFound)
		return
	}

	contentType, err := rest.SafeImgContentType(img)
	if err != nil {
		log.Printf("[WARN] rejecting non-image picture %s: %v", id, err)
		sendPictureError(w, r, http.StatusUnsupportedMediaType, err, "invalid image content", rest.ErrAssetNotFound)
		return
	}

	// /picture/ does not need a security-version etag prefix — the upload flow
	// validates input format (readAndValidateImage) and the serve path re-validates
	// the stored bytes via rest.SafeImgContentType. Bytes within the resize dimension
	// limits ARE preserved verbatim by resize, so the browser defense relies on the
	// response headers (validated Content-Type + nosniff + strict CSP +
	// Content-Disposition: inline), not on byte normalization. Picture IDs are limited
	// to image.SafeIDSegment (alphanumeric generated guids), so the comma split
	// inside rest.EtagMatches cannot collide; if the ID format ever changes, revisit.
	etag := `"` + id + `"`
	w.Header().Set("Etag", etag)
	w.Header().Set("Cache-Control", "max-age=604800") // 7 days
	if match := r.Header.Get("If-None-Match"); match != "" && rest.EtagMatches(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(img)))
	w.WriteHeader(http.StatusOK)
	if _, err = io.Copy(w, bytes.NewReader(img)); err != nil {
		log.Printf("[WARN] can't send response to %s, %s", r.RemoteAddr, err)
	}
}

// GET /robots.txt
func (s *public) robotsCtrl(w http.ResponseWriter, _ *http.Request) {
	allowed := []string{"/find", "/last", "/id", "/count", "/counts", "/list", "/config", "/user",
		"/img", "/avatar", "/picture"}
	for i := range allowed {
		allowed[i] = "Allow: /api/v1" + allowed[i]
	}
	responseText := fmt.Sprintf("User-agent: *\nDisallow: /auth/\nDisallow: /api/\n%s\n", strings.Join(allowed, "\n"))
	rest.PlainTextResponse(w, http.StatusOK, responseText)
}

// GET /qr/telegram - generates QR for provided URL, used for Telegram auth and notifications subscription. The first
// step of both is the user opening a link to Telegram and writing bot a message, and the user might try to log in
// from a computer but have Telegram installed only on the mobile device.
// Provided text should start with https://t.me/.
func (s *public) telegramQrCtrl(w http.ResponseWriter, r *http.Request) {
	text := r.URL.Query().Get("url")
	if text == "" {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, fmt.Errorf("missing parameter"), "text parameter is required", rest.ErrInternal)
		return
	}

	if !strings.HasPrefix(text, "https://t.me/") {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, fmt.Errorf("wrong parameter"), "text parameter should start with https://t.me/", rest.ErrInternal)
		return
	}

	q, err := qrcode.New(text, qrcode.Medium)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't generate QR", rest.ErrInternal)
		return
	}
	q.DisableBorder = true
	png, err := q.PNG(256)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't generate QR", rest.ErrInternal)
		return
	}

	w.Header().Set("Content-Type", "image/png")
	if _, err = w.Write(png); err != nil { //nolint:gosec // png bytes from go-qrcode, not HTML
		log.Printf("[WARN] can't render qr, %v", err)
	}
}

func (s *public) applyView(comments []store.Comment, view string) []store.Comment {
	if strings.EqualFold(view, "user") {
		projection := make([]store.Comment, 0, len(comments))
		for _, c := range comments {
			if c.Deleted {
				continue
			}
			p := store.Comment{
				ID:   c.ID,
				User: c.User,
			}
			projection = append(projection, p)
		}
		return projection
	}

	return comments
}

func (s *public) parseSince(r *http.Request) (time.Time, error) {
	sinceTS := time.Time{}
	if since := r.URL.Query().Get("since"); since != "" {
		unixTS, e := strconv.ParseInt(since, 10, 64)
		if e != nil {
			return time.Time{}, fmt.Errorf("can't translate since parameter: %w", e)
		}
		sinceTS = time.Unix(unixTS/1000, 1000000*(unixTS%1000)) // since param in msec timestamp
	}
	return sinceTS, nil
}

// pinnedComments returns the pinned comments that are not deleted, oldest first
func pinnedComments(comments []store.Comment) []store.Comment {
	res := filterComments(comments, func(c store.Comment) bool { return c.Pin && !c.Deleted })
	slices.SortStableFunc(res, func(a, b store.Comment) int { return a.Timestamp.Compare(b.Timestamp) })
	return res
}

// limitComments returns limited list of comments and count of comments left after limit.
// If offsetID is provided, the list will be sliced starting from the comment with this ID.
// If offsetID is not found, the full list will be returned.
// It's used only for the plain format of GET /find; service.MakeTree limits the tree format.
func limitComments(c []store.Comment, limit int, offsetID string) (comments []store.Comment, countLeft int) {
	if offsetID != "" {
		for i, comment := range c {
			if comment.ID == offsetID {
				c = c[i+1:]
				break
			}
		}
	}

	if limit > 0 && len(c) > limit {
		countLeft = len(c) - limit
		c = c[:limit]
	}

	return c, countLeft
}
