package api

import (
	"encoding/xml"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	cache "github.com/go-pkgz/lcw/v2"
	log "github.com/go-pkgz/lgr"

	"github.com/umputun/remark42/backend/app/rest"
	"github.com/umputun/remark42/backend/app/store"
)

type rss struct {
	dataService  rssStore
	premoderator Premoderator
	cache        LoadingCache
}

type rssStore interface {
	Find(locator store.Locator, sort string, user store.User) ([]store.Comment, error)
	Last(siteID string, limit int, since time.Time, user store.User) ([]store.Comment, error)
	Get(locator store.Locator, commentID string, user store.User) (store.Comment, error)
	UserReplies(siteID, userID string, limit int, duration time.Duration) ([]store.Comment, string, error)
}

const maxRssItems = 20
const maxReplyDuration = 31 * 24 * time.Hour

// ui uses links like <post-url>#remark42__comment-<comment-id>
const uiNav = "#remark42__comment-"

// GET /rss/post?site=siteID&url=post-url
func (s *rss) postCommentsCtrl(w http.ResponseWriter, r *http.Request) {
	locator := store.Locator{SiteID: r.URL.Query().Get("site"), URL: r.URL.Query().Get("url")}
	log.Printf("[DEBUG] get rss for post %+v", locator)

	key := cache.NewKey(locator.SiteID).ID(urlKey(r, true)).Scopes(locator.SiteID, locator.URL)
	s.cachedFeed(w, r, key, func() (string, error) {
		user := rest.GetUserOrEmpty(r)
		comments, e := s.dataService.Find(locator, "-time", user)
		if e != nil {
			return "", e
		}
		// a post's comments include the deleted ones, which would take the feed's places with empty items
		comments = slices.DeleteFunc(comments, func(c store.Comment) bool { return c.Deleted })
		comments = s.premoderator.FilterVisibleTo(comments, user)
		return s.toRssFeed(locator.URL, comments, "post comments for "+locator.URL, user)
	}, "can't find comments", rest.ErrPostNotFound)
}

// GET /rss/site?site=siteID
func (s *rss) siteCommentsCtrl(w http.ResponseWriter, r *http.Request) {
	siteID := r.URL.Query().Get("site")
	log.Printf("[DEBUG] get rss for site %s", siteID)

	key := cache.NewKey(siteID).ID(urlKey(r, true)).Scopes(siteID, lastCommentsScope)
	s.cachedFeed(w, r, key, func() (string, error) {
		user := rest.GetUserOrEmpty(r)
		comments, e := s.dataService.Last(siteID, maxRssItems, time.Time{}, user)
		if e != nil {
			return "", e
		}
		comments = s.premoderator.FilterVisibleTo(comments, user)
		return s.toRssFeed(siteID, comments, "site comment for "+siteID, user)
	}, "can't get last comments", rest.ErrSiteNotFound)
}

// GET /rss/reply?user=userID&site=siteID
func (s *rss) repliesCtrl(w http.ResponseWriter, r *http.Request) {
	userID := r.URL.Query().Get("user")
	siteID := r.URL.Query().Get("site")
	log.Printf("[DEBUG] get rss replies to user %s for site %s", userID, siteID)

	key := cache.NewKey(siteID).ID(urlKey(r, true)).Scopes(siteID, lastCommentsScope)
	s.cachedFeed(w, r, key, func() (string, error) {
		replies, userName, e := s.dataService.UserReplies(siteID, userID, maxRssItems, maxReplyDuration)
		if e != nil {
			return "", fmt.Errorf("can't get last comments: %w", e)
		}
		user := rest.GetUserOrEmpty(r)
		replies = s.premoderator.FilterVisibleTo(replies, user)
		return s.toRssFeed(siteID, replies, "replies to "+userName, user)
	}, "can't get replies", rest.ErrSiteNotFound)
}

// cachedFeed responds with the rss feed load returns, cached under key. A load error is not cached
// and is sent as a 400 JSON error with errDetails and errCode
func (s *rss) cachedFeed(w http.ResponseWriter, r *http.Request, key cache.Key, load func() (string, error),
	errDetails string, errCode int) {
	data, err := s.cache.Get(key, func() ([]byte, error) {
		feed, e := load()
		if e != nil {
			return nil, e
		}
		return []byte(feed), nil
	})
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, errDetails, errCode)
		return
	}

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if _, err = w.Write(data); err != nil { //nolint:gosec // xml feed bytes from encoding/xml, not HTML
		log.Printf("[WARN] failed to send response to %s, %s", r.RemoteAddr, err)
	}
}

// rssDocument is an RSS 2.0 feed with the content namespace declared
type rssDocument struct {
	XMLName   xml.Name   `xml:"rss"`
	Version   string     `xml:"version,attr"`
	Namespace string     `xml:"xmlns:content,attr"`
	Channel   rssChannel `xml:"channel"`
}

type rssChannel struct {
	Title       string    `xml:"title"`
	Link        string    `xml:"link"`
	Description string    `xml:"description"`
	PubDate     string    `xml:"pubDate,omitempty"`
	Items       []rssItem `xml:"item"`
}

type rssItem struct {
	Title       string `xml:"title"`
	Link        string `xml:"link"`
	Description string `xml:"description"`
	Author      string `xml:"author,omitempty"`
	GUID        string `xml:"guid,omitempty"`
	PubDate     string `xml:"pubDate,omitempty"`
}

// rssDate formats t for a pubDate, empty for the zero time
func rssDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC1123Z)
}

// toRssFeed renders the feed for the reader, who sees the comments FilterVisibleTo left and whose view
// of a quoted parent is the same as everywhere else
func (s *rss) toRssFeed(url string, comments []store.Comment, description string, user store.User) (string, error) {
	if description == "" {
		description = "comment updates"
	}
	lastCommentTS := time.Unix(0, 0)
	if len(comments) > 0 {
		lastCommentTS = comments[0].Timestamp
	}

	channel := rssChannel{Title: "Remark42 comments", Link: url, Description: description, PubDate: rssDate(lastCommentTS)}
	for _, c := range comments[:min(len(comments), maxRssItems)] {
		f := rssItem{
			Title:       c.User.Name,
			Link:        c.Locator.URL + uiNav + c.ID,
			Description: c.Text,
			Author:      c.User.Name,
			GUID:        c.ID,
			PubDate:     rssDate(c.Timestamp),
		}
		if c.ParentID != "" {
			// add indication to parent comment
			parentComment, err := s.dataService.Get(c.Locator, c.ParentID, user)
			if err == nil {
				f.Title = fmt.Sprintf("%s > %s", c.User.Name, parentComment.User.Name)
				// a held parent is quoted only for those who can see it, as its text is not public yet
				if s.premoderator.VisibleTo(parentComment, user) {
					f.Description = f.Description + "<blockquote><p>" + parentComment.Snippet(300) + "</p></blockquote>"
				}
			} else {
				log.Printf("[WARN] failed to get info about parent comment, %s", err)
			}
		}
		if c.PostTitle != "" {
			f.Title = f.Title + ", " + c.PostTitle
		}
		channel.Items = append(channel.Items, f)
	}

	data, err := xml.MarshalIndent(rssDocument{Version: "2.0", Namespace: "http://purl.org/rss/1.0/modules/content/", Channel: channel}, "", "  ")
	if err != nil {
		return "", err
	}
	// the xml declaration without its newline, so the root element follows it on the same line
	return strings.TrimSuffix(xml.Header, "\n") + string(data), nil
}
