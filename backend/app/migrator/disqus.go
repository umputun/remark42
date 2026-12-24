package migrator

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	log "github.com/go-pkgz/lgr"

	"github.com/umputun/remark42/backend/app/store"
)

// Disqus implements Importer from disqus xml
type Disqus struct {
	DataStore Store
	Avatars   AvatarSaver // stores the avatars of disqus users; without it comments are imported without avatars

	avatars *disqusAvatars // set up from Avatars on import, tests replace it
}

// disqusThread holds the fields of a disqus thread the import reads, and the author email
type disqusThread struct {
	UID         string `xml:"id,attr"`
	Link        string `xml:"link"`
	Title       string `xml:"title"`
	AuthorEmail string `xml:"author>email"`
	Deleted     bool   `xml:"isDeleted"`
}

type disqusComment struct {
	UID            string    `xml:"id,attr"`
	ID             string    `xml:"id"`
	Message        string    `xml:"message"`
	CreatedAt      time.Time `xml:"createdAt"`
	AuthorEmail    string    `xml:"author>email"`
	AuthorName     string    `xml:"author>name"`
	AuthorUserName string    `xml:"author>username"`
	IP             string    `xml:"ipAddress"`
	Tid            uid       `xml:"thread"`
	Pid            uid       `xml:"parent"`
	IsSpam         bool      `xml:"isSpam"`
	Deleted        bool      `xml:"isDeleted"`
}

type uid struct {
	Val string `xml:"id,attr"`
}

// Import from disqus and save to store
func (d *Disqus) Import(r io.Reader, siteID string) (size int, err error) {
	pictures := map[string]string{}
	if d.Avatars != nil || d.avatars != nil {
		// the export is read twice, avatars first, so the site keeps its comments while they are fetched
		rs, start, cleanup, e := seekable(r)
		if e != nil {
			return 0, e
		}
		defer cleanup()
		pictures = d.fetchAvatars(rs)
		if _, e = rs.Seek(start, io.SeekStart); e != nil {
			return 0, fmt.Errorf("can't rewind disqus export: %w", e)
		}
		r = rs
	}
	return importComments(d.DataStore, r, siteID, func(r io.Reader, siteID string, emit func(store.Comment) error) error {
		return d.convert(r, siteID, pictures, emit)
	})
}

// fetchAvatars stores the avatars of the commenters in the export and returns their URLs by user id.
// An export that can't be read gets no avatars, and the import itself reports what is wrong with it.
func (d *Disqus) fetchAvatars(r io.Reader) map[string]string {
	usernames, err := disqusUsernames(r)
	if err != nil {
		log.Printf("[WARN] can't read disqus export for avatars, %v", err)
		return map[string]string{}
	}
	avatars := d.avatars
	if avatars == nil {
		avatars = newDisqusAvatars(d.Avatars)
	}
	return avatars.fetch(usernames)
}

// convert reads disqus export (xml) from r and passes each comment to emit, with the avatar URLs of disqus users
// from pictures, by user id
func (d *Disqus) convert(r io.Reader, siteID string, pictures map[string]string, emit func(store.Comment) error) error {
	stats := disqusStats{}
	err := readDisqus(r, &stats, func(comment disqusComment, thread disqusThread) error {
		c := store.Comment{
			ID:        comment.UID,
			Locator:   store.Locator{URL: thread.Link, SiteID: siteID},
			PostTitle: thread.Title,
			User: store.User{
				ID:   disqusUserID(comment.AuthorUserName),
				Name: comment.AuthorName,
				IP:   comment.IP,
			},
			Text:      d.cleanText(comment.Message),
			Timestamp: comment.CreatedAt,
			ParentID:  comment.Pid.Val,
			Imported:  true,
		}
		if comment.AuthorUserName == "" { // empty comment.AuthorUserName from disqus
			c.User.ID = "disqus_" + store.EncodeID(c.User.Name)
		} else {
			// a guest without a disqus account may share the user id of an account named like them,
			// so only a comment with a disqus username gets the avatar
			c.User.Picture = pictures[c.User.ID]
		}
		if c.ID == "" { // no comment.UID
			c.ID = comment.ID
		}
		if comment.Deleted || comment.IsSpam {
			// kept without its text and author, so replies to it stay in their thread,
			// the way Disqus shows them; with no replies it is not shown at all
			if comment.Deleted {
				stats.deletedComments++
			} else {
				stats.spamComments++
			}
			c.SetDeleted(store.HardDelete)
			return emit(c)
		}
		if err := emit(c); err != nil {
			return err
		}
		stats.commentsCount++
		if stats.commentsCount%1000 == 0 {
			log.Printf("[DEBUG] processed %d comments", stats.commentsCount)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if stats.commentsCount == 0 && (stats.failedPosts > 0 || stats.failedThreads > 0) {
		return fmt.Errorf("no comments could be read from the disqus export, %d threads and %d posts failed to decode",
			stats.failedThreads, stats.failedPosts)
	}
	log.Printf("[INFO] converted disqus export, %+v", stats)
	return nil
}

// disqusStats counts what a read of a disqus export found
type disqusStats struct {
	inpThreads, inpComments          int
	commentsCount, spamComments      int
	failedThreads, failedPosts       int
	deletedComments, skippedComments int
}

// readDisqus reads the disqus export in r and passes each post with its thread to post. It leaves out the
// posts of deleted threads and of threads the export does not have, and counts what it reads in stats.
func readDisqus(r io.Reader, stats *disqusStats, post func(disqusComment, disqusThread) error) error {
	threads := map[string]disqusThread{} // threads that are not deleted, by id
	decoder := xml.NewDecoder(&xmlCharReader{r: r})
	rootSeen := false
	for {
		t, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("can't read disqus export: %w", err)
		}
		se, ok := t.(xml.StartElement)
		switch {
		case !ok:
		case !rootSeen:
			if se.Name.Local != "disqus" {
				return fmt.Errorf("not a disqus export, the root element is <%s>", se.Name.Local)
			}
			rootSeen = true
		case se.Name.Local == "thread":
			stats.inpThreads++
			thread := disqusThread{}
			if err = decoder.DecodeElement(&thread, &se); err != nil {
				log.Printf("[WARN] can't decode disqus thread, %s", err)
				stats.failedThreads++
			} else if !thread.Deleted {
				threads[thread.UID] = thread
			}
		case se.Name.Local == "post":
			stats.inpComments++
			comment := disqusComment{}
			if err = decoder.DecodeElement(&comment, &se); err != nil {
				log.Printf("[WARN] can't decode disqus comment, %s", err)
				stats.failedPosts++
				continue
			}
			thread, ok := threads[comment.Tid.Val]
			if !ok {
				stats.skippedComments++
				continue
			}
			if err := post(comment, thread); err != nil {
				return err
			}
		}
	}
	if !rootSeen {
		return fmt.Errorf("not a disqus export, no <disqus> element found")
	}
	return nil
}

func (*Disqus) cleanText(text string) string {
	text = strings.TrimSpace(text)
	text = strings.ReplaceAll(text, "\n", "")
	text = strings.ReplaceAll(text, "\t", "")
	return text
}
