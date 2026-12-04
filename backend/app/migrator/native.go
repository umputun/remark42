package migrator

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"

	log "github.com/go-pkgz/lgr"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/service"
)

const nativeVersion = 1
const defaultConcurrent = 8

// Native implements exporter and importer for internal store format
// {"version": 1, comments:[{...}\n,{}], meta: {meta}}
// each comments starts from the new line
type Native struct {
	DataStore  nativeStore
	Concurrent int
}

// nativeStore is the part of the data store a backup reads and a restore writes: the comments as stored,
// and the users and posts metadata
type nativeStore interface {
	Store
	FindRaw(locator store.Locator) ([]store.Comment, error)
	List(siteID string, limit, skip int) ([]store.PostInfo, error)
	Metas(siteID string) (umetas []service.UserMetaData, pmetas []service.PostMetaData, err error)
	SetMetas(siteID string, umetas []service.UserMetaData, pmetas []service.PostMetaData) error
}

type meta struct {
	Version int                    `json:"version"`
	Site    string                 `json:"site,omitempty"` // the site the backup was made from
	Users   []service.UserMetaData `json:"users"`
	Posts   []service.PostMetaData `json:"posts"`
}

// ErrSiteMismatch is returned for a backup restored into a site other than the one it was made from
var ErrSiteMismatch = errors.New("site mismatch")

// ErrSiteUnknown is returned for a backup whose header names no site and whose first comment can't be read
// for one, so the site it was made from can't be checked
var ErrSiteUnknown = errors.New("unknown backup site")

// Export all comments to writer as json strings. Each comment is one string, separated by "\n"
// The final file is a valid json
func (n *Native) Export(w io.Writer, siteID string) (size int, err error) {
	if err = n.exportMeta(siteID, w); err != nil {
		return 0, fmt.Errorf("failed to export meta for site %s: %w", siteID, err)
	}

	topics, err := n.DataStore.List(siteID, 0, 0)
	if err != nil {
		return 0, err
	}

	log.Printf("[DEBUG] exporting %d topics", len(topics))
	commentsCount := 0
	for _, topic := range slices.Backward(topics) { // topics from List sorted in opposite direction

		comments, e := n.DataStore.FindRaw(store.Locator{SiteID: siteID, URL: topic.URL})
		if e != nil {
			return commentsCount, e
		}

		for _, comment := range comments {
			comment.VotedIPs = nil // voters' IP hashes stay out of backups, as before
			if comment.Deleted {
				comment.PostTitle = "" // a comment deleted before deletes cleared the title still holds it
			}
			buf := &bytes.Buffer{}
			enc := json.NewEncoder(buf)
			enc.SetEscapeHTML(false)

			if err = enc.Encode(comment); err != nil {
				return commentsCount, fmt.Errorf("can't marshal %v: %w", comments, err)
			}
			if _, err = w.Write(buf.Bytes()); err != nil {
				return commentsCount, fmt.Errorf("can't write comment data: %w", err)
			}
			commentsCount++
		}
	}
	log.Printf("[DEBUG] exported %d comments", commentsCount)
	return commentsCount, nil
}

// exportMeta appends user and post metas to exported stream
func (n *Native) exportMeta(siteID string, w io.Writer) (err error) {
	m := meta{Version: nativeVersion, Site: siteID}
	m.Users, m.Posts, err = n.DataStore.Metas(siteID)
	if err != nil {
		return fmt.Errorf("can't get meta: %w", err)
	}

	if err = json.NewEncoder(w).Encode(m); err != nil {
		return fmt.Errorf("can't encode meta: %w", err)
	}
	return nil
}

// WithMapper wraps reader with url-mapper. The reader it returns is an io.ReadCloser, and a caller that may
// stop reading before its end closes it, so the goroutine writing the mapped records ends.
func WithMapper(reader io.Reader, mapper Mapper) io.Reader {
	r, w := io.Pipe()
	go func() {
		var err error
		defer func() {
			log.Printf("[DEBUG] finish write to pipe with %+v", err)
			if errors.Is(err, io.EOF) {
				err = nil
			}
			// a record that can't be mapped ends the stream with its error, so the import fails on it
			// and doesn't take the comments before it for the whole export
			if e := w.CloseWithError(err); e != nil {
				log.Printf("[WARN] failed close pipe writer with %+v", e)
			}
		}()

		// decode from reader and encode to pipe writer
		dec, enc := json.NewDecoder(reader), json.NewEncoder(w)

		m := meta{}
		if err = dec.Decode(&m); err != nil {
			return
		}
		for i := range m.Posts {
			m.Posts[i].URL = mapper.URL(m.Posts[i].URL)
		}
		if err = enc.Encode(m); err != nil {
			return
		}

		for {
			comment := store.Comment{}
			if err = dec.Decode(&comment); err != nil {
				return
			}
			comment.Locator.URL = mapper.URL(comment.Locator.URL)
			if err = enc.Encode(comment); err != nil {
				return
			}
		}
	}()

	return r
}

// nativeHead is the start of a native backup: its header and the record after it
type nativeHead struct {
	meta     meta
	first    json.RawMessage // the first record after the header
	firstErr error           // the error reading the first record, io.EOF for a backup without comments
}

// readNativeHead reads the header of a native backup and the first record after it from dec, and checks
// the backup can be restored into siteID. It returns an error wrapping ErrSiteMismatch for a backup made
// from another site, and one wrapping ErrSiteUnknown for a backup whose header names no site and whose first
// comment can't be read for one.
func readNativeHead(dec *json.Decoder, siteID string) (h nativeHead, err error) {
	if err = dec.Decode(&h.meta); err != nil {
		return h, fmt.Errorf("failed to import meta for site %s: %w", siteID, err)
	}
	if h.meta.Version != nativeVersion && h.meta.Version != 0 { // this version allows back compatibility with 0 version
		return h, fmt.Errorf("unexpected import file version %d", h.meta.Version)
	}
	h.firstErr = dec.Decode(&h.first)
	source, err := h.source()
	if err != nil {
		return h, err
	}
	if source != "" && source != siteID {
		return h, fmt.Errorf("%w: the backup is of site %q, not %q", ErrSiteMismatch, source, siteID)
	}
	return h, nil
}

// source returns the site the backup was made from: the one named in the header or, where the header names
// none, the site of the first comment. It is empty for a backup with neither, one without comments whose
// header names no site. A first comment that can't be read for its site gives an error wrapping ErrSiteUnknown.
func (h nativeHead) source() (string, error) {
	if h.meta.Site != "" {
		return h.meta.Site, nil
	}
	if h.firstErr == io.EOF {
		return "", nil
	}
	if h.firstErr != nil {
		return "", fmt.Errorf("%w: the header names no site and the first comment can't be read, %w", ErrSiteUnknown, h.firstErr)
	}
	var rec struct {
		Locator struct {
			SiteID string `json:"site"`
		} `json:"locator"`
	}
	if err := json.Unmarshal(h.first, &rec); err != nil || rec.Locator.SiteID == "" {
		return "", fmt.Errorf("%w: neither the header nor the first comment names a site", ErrSiteUnknown)
	}
	return rec.Locator.SiteID, nil
}

// CheckNativeSite reads the start of a native backup from r and makes the checks Import makes before it
// changes anything. Its error wraps ErrSiteMismatch for a backup made from a site other than siteID,
// and ErrSiteUnknown for one whose header names no site and whose first comment can't be read for one.
func CheckNativeSite(r io.Reader, siteID string) error {
	_, err := readNativeHead(json.NewDecoder(r), siteID)
	return err
}

// Import comments from json strings produced by Remark.Export. A backup made from another site, or one whose
// header names no site and whose first comment can't be read for one, is refused before anything is written.
func (n *Native) Import(reader io.Reader, siteID string) (size int, err error) {
	dec := json.NewDecoder(reader)
	head, err := readNativeHead(dec, siteID)
	if err != nil {
		return 0, err
	}
	m := head.meta

	if e := n.DataStore.DeleteAll(siteID); e != nil {
		return 0, e
	}

	var failed, total, comments int64
	var decodeErr error

	concurrent := defaultConcurrent
	if n.Concurrent > 0 {
		concurrent = n.Concurrent
	}
	// a slot is taken before a record's write starts, so reading waits while all writers are busy
	slots := make(chan struct{}, concurrent)
	var wg sync.WaitGroup

	// next returns the record readNativeHead read first, then the ones after it
	pending := true
	next := func() (rec json.RawMessage, err error) {
		if pending {
			pending = false
			return head.first, head.firstErr
		}
		err = dec.Decode(&rec)
		return rec, err
	}

	for {
		// read each record as raw JSON first: the decoder can't move past a syntax error or a truncated record
		// and returns it again on every call, while a well-formed record with a wrong value is skipped below
		var rec json.RawMessage
		if rec, err = next(); err != nil {
			if err != io.EOF {
				decodeErr = fmt.Errorf("can't decode comment after %d records: %w", total, err)
			}
			break
		}
		total++
		comment := store.Comment{}
		if err = json.Unmarshal(rec, &comment); err != nil {
			atomic.AddInt64(&failed, 1)
			log.Printf("[WARN] can't decode comment record %d, %s", total, err)
			continue
		}
		// the site was cleared for siteID only, so a comment recorded for another site, in a backup whose
		// header or first comment names siteID, would land in a site nobody cleared and whose cache nobody flushes
		if comment.Locator.SiteID != siteID {
			atomic.AddInt64(&failed, 1)
			log.Printf("[WARN] comment %s belongs to site %q, not %q, skipped", comment.ID, comment.Locator.SiteID, siteID)
			continue
		}
		comment.Imported = true
		// exports made by earlier versions stored the blocked status of the time inside comments;
		// it is kept in the users metadata, and leaving it in the comment marks the user blocked forever
		comment.User.Blocked = false

		// write comments in parallel
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if _, e := n.DataStore.Create(comment); e != nil {
				atomic.AddInt64(&failed, 1)
				log.Printf("[WARN] can't write comment %s on %s to store, %s", comment.ID, comment.Locator.URL, e)
				return
			}
			num := atomic.AddInt64(&comments, 1)
			if num%1000 == 0 {
				log.Printf("[DEBUG] imported %d comments", num)
			}
		})
	}

	wg.Wait()
	log.Printf("[INFO] imported %d comments from %d records", comments, total)

	// metas are restored even when some comments failed, so blocks, verified users, read-only posts
	// and user details are not lost because of one bad record
	var errs []error
	if decodeErr != nil {
		errs = append(errs, decodeErr)
	}
	if failed > 0 {
		errs = append(errs, fmt.Errorf("failed to save %d comments", failed))
	}
	errs = append(errs, n.DataStore.SetMetas(siteID, m.Users, m.Posts))
	return int(comments), errors.Join(errs...)
}
