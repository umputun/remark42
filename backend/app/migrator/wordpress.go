package migrator

import (
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"strings"
	"time"

	log "github.com/go-pkgz/lgr"

	"github.com/umputun/remark42/backend/app/store"
)

const wpTimeLayout = "2006-01-02 15:04:05"

// WordPress implements Importer from WP xml
type WordPress struct {
	DataStore                  Store
	DisableFancyTextFormatting bool
}

type wpItem struct {
	Link     string      `xml:"link"`
	Title    string      `xml:"title"`
	Comments []wpComment `xml:"comment"`
}

type wpComment struct {
	ID          string `xml:"comment_id"`
	Author      string `xml:"comment_author"`
	AuthorEmail string `xml:"comment_author_email"`
	AuthorURL   string `xml:"comment_author_url"`
	AuthorIP    string `xml:"comment_author_IP"`
	Date        wpTime `xml:"comment_date_gmt"`
	Content     string `xml:"comment_content"`
	Approved    string `xml:"comment_approved"`
	PID         string `xml:"comment_parent"`
	Type        string `xml:"comment_type"`
}

type wpTime struct {
	time time.Time
}

// UnmarshalXML decoding xml with time in WP format
func (w *wpTime) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	var v string
	if err := d.DecodeElement(&v, &start); err != nil {
		return err
	}
	t, err := time.Parse(wpTimeLayout, v)
	if err != nil {
		return err
	}
	w.time = t
	return err
}

// Convert satisfies formatter.CommentConverter by unescaping HTML entities.
//
// Deprecated: the importer keeps entities and no longer calls Convert; it stays for existing callers.
func (w *WordPress) Convert(text string) string {
	return html.UnescapeString(text) // sanitize remains on comment create
}

// websiteSetter is implemented by stores that keep user websites (service.DataStore)
type websiteSetter interface {
	SetUserWebsite(siteID, userID, value string) (string, error)
}

// websiteStore keeps the website a WordPress comment carries as a user detail of its author, not as part of the
// stored comment
type websiteStore struct{ Store }

// Create saves the comment without the website, then sets the website when the store keeps them
func (s websiteStore) Create(c store.Comment) (string, error) {
	website := c.User.Website
	c.User.Website = ""
	id, err := s.Store.Create(c)
	if err != nil || website == "" {
		return id, err
	}
	if websites, ok := s.Store.(websiteSetter); ok {
		if _, e := websites.SetUserWebsite(c.Locator.SiteID, c.User.ID, website); e != nil {
			log.Printf("[DEBUG] skip website %q of %s: %v", website, c.User.ID, e)
		}
	}
	return id, nil
}

// Import comments from WP and save to store
func (w *WordPress) Import(r io.Reader, siteID string) (size int, err error) {
	return importComments(websiteStore{Store: w.DataStore}, r, siteID, w.convert)
}

// convert reads WordPress export (xml) from r and passes each approved comment to emit
func (w *WordPress) convert(r io.Reader, siteID string, emit func(store.Comment) error) error {
	decoder := xml.NewDecoder(r)

	stats := struct {
		inpItems, failedItems       int
		inpComments, failedComments int
		rejectedComments            int // not approved
		skippedComments             int // pingbacks, trackbacks and other non-comment types
	}{}

	commentFormatter := store.NewCommentFormatter()

	rootSeen, wxrSeen := false, false // a WordPress export (WXR) is an rss document with <wp:wxr_version> in its channel
	for {
		t, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("can't read wordpress export: %w", err)
		}
		if se, ok := t.(xml.StartElement); ok && !rootSeen {
			if se.Name.Local != "rss" {
				return fmt.Errorf("not a wordpress export, the root element is <%s>", se.Name.Local)
			}
			rootSeen = true
			continue
		}

		if el, ok := t.(xml.StartElement); ok {
			if el.Name.Local == "wxr_version" {
				wxrSeen = true
				continue
			}
			if el.Name.Local == "item" {
				if !wxrSeen {
					return fmt.Errorf("not a wordpress export, no <wp:wxr_version> before the first item")
				}
				stats.inpItems++
				item := wpItem{}
				if err = decoder.DecodeElement(&item, &el); err != nil {
					log.Printf("[WARN] Can't decode item, %s", err)
					stats.failedItems++
					continue
				}
				if item.Comments != nil {
					for _, comment := range item.Comments {
						if comment.Approved != "1" {
							stats.rejectedComments++
							continue
						}
						if !wpReaderComment(comment.Type) {
							stats.skippedComments++
							continue
						}

						if comment.PID == "0" {
							comment.PID = ""
						}

						c := store.Comment{
							ID:        comment.ID,
							Locator:   store.Locator{URL: item.Link, SiteID: siteID},
							PostTitle: item.Title,
							User: store.User{
								ID:      "wordpress_" + store.EncodeID(comment.Author),
								Name:    comment.Author,
								IP:      comment.AuthorIP,
								Website: strings.TrimSpace(comment.AuthorURL),
							},
							Text:      commentFormatter.FormatHTML(wpCommentHTML(comment.Content, !w.DisableFancyTextFormatting)),
							Timestamp: comment.Date.time,
							ParentID:  comment.PID,
							Imported:  true,
						}
						if err := emit(c); err != nil {
							return err
						}
						stats.inpComments++
						if stats.inpComments%1000 == 0 {
							log.Printf("[DEBUG] processed %d comments", stats.inpComments)
						}
					}
				}
			}
		}
	}
	if !rootSeen || !wxrSeen {
		return fmt.Errorf("not a wordpress export, no <rss> element with <wp:wxr_version> found")
	}
	if stats.inpComments == 0 && stats.failedItems > 0 {
		return fmt.Errorf("no comments could be read from the wordpress export, %d items failed to decode", stats.failedItems)
	}
	log.Printf("[INFO] converted %d comments, %+v", stats.inpComments-stats.failedComments, stats)
	return nil
}

// wpReaderComment reports whether a WordPress comment of the given type was written by a reader.
// Pingbacks and trackbacks are notices about links from other sites, and plugins keep their own
// records as comments too, such as WooCommerce order notes, which are not public.
func wpReaderComment(commentType string) bool {
	switch commentType {
	case "", "comment", "review": // WordPress 5.5+ writes "comment", WooCommerce product reviews are "review"
		return true
	}
	return false
}
