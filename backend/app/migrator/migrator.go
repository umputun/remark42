// Package migrator imports comments from Disqus, WordPress and Commento exports, and exports and restores
// remark42's own "native" backup format. AutoBackup runs native exports on a schedule and keeps them locally.
package migrator

import (
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	log "github.com/go-pkgz/lgr"

	"github.com/umputun/remark42/backend/app/store"
)

// Importer defines interface to convert posts from external sources
type Importer interface {
	Import(r io.Reader, siteID string) (int, error)
}

// Exporter defines interface to export comments from internal store
type Exporter interface {
	Export(w io.Writer, siteID string) (int, error)
}

// Mapper defines interface to convert data in import procedure
type Mapper interface {
	URL(url string) string
}

// MapperMaker defines function that reads rules from reader and
// returns new Mapper with loaded rules. If rules are not valid
// it returns error.
type MapperMaker func(reader io.Reader) (Mapper, error)

// Store is the part of the data store an import of another comment system writes to
type Store interface {
	Create(comment store.Comment) (commentID string, err error)
	DeleteAll(siteID string) error
}

var adminUser = store.User{Admin: true}

// converter reads an export of another comment system from r and passes each comment to emit.
// It returns the first error of emit, or an error when r can't be read to the end.
type converter func(r io.Reader, siteID string, emit func(store.Comment) error) error

// importComments replaces the comments of siteID with the ones convert reads from r.
// The site is cleared when the first comment arrives, or once a conversion without comments
// completes, so an input that can't be read at all leaves the site as it was.
//
// A reply is saved once its parent is, and a reply whose parent is not in the export or was not
// imported becomes a top-level comment: the comments tree shows only replies it can reach from a
// top-level comment, so a reply left pointing at a missing parent would be stored but never shown.
// A deleted comment is saved only as a placeholder for replies to it, and is not counted in passed.
func importComments(ds Store, r io.Reader, siteID string, convert converter) (passed int, err error) {
	cleared, failed := false, 0
	clearSite := func() error {
		if cleared {
			return nil
		}
		cleared = true
		return ds.DeleteAll(siteID)
	}

	saved := map[string]bool{}              // ids of the comments in the store
	held := map[string]store.Comment{}      // deleted comments no reply has needed yet
	waiting := map[string][]store.Comment{} // replies by the id of a parent not saved yet
	save := func(c store.Comment) {
		for queue := []store.Comment{c}; len(queue) > 0; {
			c, queue = queue[0], queue[1:]
			if _, e := ds.Create(c); e != nil {
				failed++
				continue
			}
			if !c.Deleted {
				passed++
			}
			saved[c.ID] = true
			queue = append(queue, waiting[c.ID]...)
			delete(waiting, c.ID)
		}
	}
	// place saves c together with the held deleted comments above it, or leaves them waiting
	// for a parent that has not arrived yet
	place := func(c store.Comment) {
		chain := []store.Comment{c} // c and its held ancestors, the topmost last
		for parentID := c.ParentID; parentID != "" && !saved[parentID]; {
			p, ok := held[parentID]
			if !ok {
				break
			}
			delete(held, parentID)
			chain = append(chain, p)
			parentID = p.ParentID
		}
		for i := len(chain) - 1; i > 0; i-- {
			waiting[chain[i].ID] = append(waiting[chain[i].ID], chain[i-1])
		}
		top := chain[len(chain)-1]
		if top.ParentID != "" && !saved[top.ParentID] {
			waiting[top.ParentID] = append(waiting[top.ParentID], top)
			return
		}
		save(top)
	}

	err = convert(r, siteID, func(c store.Comment) error {
		if e := clearSite(); e != nil {
			return e
		}
		if c.Deleted && len(waiting[c.ID]) == 0 {
			held[c.ID] = c
			return nil
		}
		place(c)
		return nil
	})
	if err == nil {
		err = clearSite()
	}

	// what is still waiting has no parent in the store, also when the input broke off, as the comments
	// read before that are imported. Replies to a parent missing from the export become top-level,
	// and saving them releases the replies waiting on them. A parent id that belongs to a waiting
	// comment is resolved that way, unless the comments only wait on each other.
	for len(waiting) > 0 {
		pending := map[string]store.Comment{} // the waiting comments, by id
		for _, replies := range waiting {
			for _, c := range replies {
				pending[c.ID] = c
			}
		}
		parentIDs := slices.Sorted(maps.Keys(waiting))
		missing := slices.DeleteFunc(slices.Clone(parentIDs), func(id string) bool { _, ok := pending[id]; return ok })
		if len(missing) == 0 {
			// every waiting comment waits on another waiting one, so following the parents from any of them
			// ends in a cycle; the first comment reached twice is on it, becomes top-level and releases the rest
			seen := map[string]bool{}
			id := waiting[parentIDs[0]][0].ID
			for !seen[id] {
				seen[id] = true
				id = pending[id].ParentID
			}
			c := pending[id]
			siblings := slices.DeleteFunc(waiting[c.ParentID], func(r store.Comment) bool { return r.ID == c.ID })
			if len(siblings) == 0 {
				delete(waiting, c.ParentID)
			} else {
				waiting[c.ParentID] = siblings
			}
			log.Printf("[DEBUG] comment %s replies in a cycle, the comment becomes top-level", c.ID)
			c.ParentID = ""
			save(c)
			continue
		}
		for _, parentID := range missing {
			replies := waiting[parentID]
			delete(waiting, parentID)
			for _, c := range replies {
				log.Printf("[DEBUG] parent %s of comment %s is not imported, the comment becomes top-level", parentID, c.ID)
				c.ParentID = ""
				save(c)
			}
		}
	}
	if err != nil {
		return passed, err
	}

	if failed > 0 {
		err = fmt.Errorf("failed to save %d comments", failed)
		if passed == 0 {
			err = fmt.Errorf("import failed")
		}
	}

	log.Printf("[DEBUG] imported %d comments to site %s", passed, siteID)

	return passed, err
}

// rereadableReader is a reader that can go back to where it started
type rereadableReader struct {
	io.ReadSeeker
	start int64
}

// rewind goes back to the position the reader was at when it was made
func (r rereadableReader) rewind() error {
	if _, err := r.Seek(r.start, io.SeekStart); err != nil {
		return fmt.Errorf("can't read the import again: %w", err)
	}
	return nil
}

// rereadable returns reader itself when it can seek, and otherwise a temporary file with everything read from it,
// with the function that removes that file
func rereadable(reader io.Reader) (rereadableReader, func(), error) {
	if rs, ok := reader.(io.ReadSeeker); ok {
		if start, err := rs.Seek(0, io.SeekCurrent); err == nil { // a pipe is an *os.File that can't seek
			return rereadableReader{ReadSeeker: rs, start: start}, func() {}, nil
		}
	}
	fh, err := os.CreateTemp("", "remark42-import-*")
	if err != nil {
		return rereadableReader{}, nil, fmt.Errorf("can't make temp file for the import: %w", err)
	}
	cleanup := func() {
		_ = fh.Close()
		if e := os.Remove(fh.Name()); e != nil {
			log.Printf("[WARN] failed to remove temp file %s, %v", fh.Name(), e)
		}
	}
	if _, err = io.Copy(fh, reader); err != nil {
		cleanup()
		return rereadableReader{}, nil, fmt.Errorf("can't read the import: %w", err)
	}
	if _, err = fh.Seek(0, io.SeekStart); err != nil {
		cleanup()
		return rereadableReader{}, nil, fmt.Errorf("can't read the import again: %w", err)
	}
	return rereadableReader{ReadSeeker: fh}, cleanup, nil
}

// xmlCharReader replaces the characters XML 1.0 does not allow in what it reads from r. WordPress exports them
// as they are in the text of posts and comments, and the xml decoder stops for good at the first one.
//
// Control characters become spaces, U+FFFE and U+FFFF become U+FFFD. Each replacement is as long as what it
// replaces, and nothing is removed: without the control character "]]\f>" would close the CDATA section it is in.
type xmlCharReader struct {
	r    io.Reader
	prev [2]byte // the last two bytes read, as a character may be split between two reads
}

// Read implements io.Reader
func (x *xmlCharReader) Read(p []byte) (n int, err error) {
	n, err = x.r.Read(p)
	for i, b := range p[:n] {
		switch {
		case b < 0x20 && b != '\t' && b != '\n' && b != '\r':
			p[i] = ' '
		case (b == 0xBE || b == 0xBF) && x.prev == [2]byte{0xEF, 0xBF}: // the last byte of U+FFFE and U+FFFF
			p[i] = 0xBD
		}
		x.prev = [2]byte{x.prev[1], b}
	}
	return n, err
}
