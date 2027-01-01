// Package image handles storing, resizing and retrieval of images
// Provides Store with Save and Load implementations on top of local file system and bolt db.
// Service object encloses Store and add common methods, this is the one consumer should use.
package image

// NOTE: matryer/moq should be installed globally and works with `go generate ./...`
//go:generate moq --out image_mock.go . Store

import (
	"context"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // not used for cryptography
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	log "github.com/go-pkgz/lgr"
)

// Service wraps Store with common functions needed for any store implementation
// It also provides async Submit with func param retrieving all submitting IDs.
// Submitted IDs committed (i.e. moved from staging to final) on ServiceParams.EditDuration expiration.
type Service struct {
	ServiceParams

	store     Store
	wg        sync.WaitGroup
	once      sync.Once     // starts the submitter on the first Submit
	mu        sync.Mutex    // guards queue; Close closes done under it, so nothing is queued after that
	queue     []submitReq   // submits waiting for the submitter, oldest first; not bounded, so Submit never blocks
	queued    *sync.Cond    // wakes the submitter when a submit is queued or Close is called
	done      chan struct{} // closed by Close, so queued submits commit without waiting out EditDuration
	closed    chan struct{} // closed once every submitted image is committed after Close
	closeOnce sync.Once

	extOnce    sync.Once        // starts the external image fetchers on the first SubmitExternal
	extMu      sync.Mutex       // guards extPending and the sends to extJobs
	extPending map[string]int   // external images waiting to be fetched, per user
	extJobs    chan externalJob // external images waiting to be fetched

	unsavedMu  sync.Mutex             // guards unsaved, pending and committing
	unsaved    map[string]struct{}    // staged images whose commit failed: Cleanup keeps them and commits them again
	pending    map[string][]time.Time // images submitted or being committed, with the time each such commit is due: Cleanup keeps them
	committing int                    // Commit calls in progress
}

// ServiceParams contains externally adjustable parameters of Service
type ServiceParams struct {
	EditDuration time.Duration // edit period for comments
	ImageAPI     string        // image api matching path
	ProxyAPI     string        // proxy api matching path
	MaxSize      int
	MaxHeight    int
	MaxWidth     int
	// FetchExternal downloads an external image shown through the image proxy; set only when external images
	// are cached, see SubmitExternal
	FetchExternal func(ctx context.Context, imgURL string) ([]byte, error)
}

// StoreInfo contains image store meta information
type StoreInfo struct {
	FirstStagingImageTS time.Time
}

// Store defines interface for saving and loading pictures.
// Declares two-stage save with Commit. Save stores to staging area and Commit moves to the final location.
// Two-stage commit scheme is used for not storing images which are uploaded but later never used in the comments,
// e.g. when somebody uploaded a picture but did not sent the comment.
type Store interface {
	Info() (StoreInfo, error)         // get meta information about storage
	Save(id string, img []byte) error // store image with passed id to staging
	Load(id string) ([]byte, error)   // load image by ID
	Delete(id string) error           // delete image by ID

	ResetCleanupTimer(id string) error                    // resets cleanup timer for the image, called on comment preview
	Commit(id string) error                               // move image from staging to permanent
	Cleanup(ctx context.Context, ttl time.Duration) error // run removal loop for old images on staging
}

// keepingStore is a Store whose cleanup can leave out images by id. In any other store, a remote one included,
// Service keeps an image by resetting its cleanup timer
type keepingStore interface {
	// CleanupExcept removes the images staged before the given time, except the ones keep returns. It calls keep once
	// no commit can run beside it, so an image submitted while it waited for that is kept as well
	CleanupExcept(ctx context.Context, before time.Time, keep func() []string) error
}

// stagedStore is a Store that can tell if an image is staged without reading it. In any other store, a remote one
// included, Service tells by loading the image
type stagedStore interface {
	Staged(id string) bool // whether the image is in staging, readable or not
}

type submitReq struct {
	idsFn func() (ids []string)
	ids   []string  // what idsFn returned on Submit, pending until the commit is over
	due   time.Time // when EditDuration is over
}

// NewService returns new Service instance
func NewService(s Store, p ServiceParams) *Service {
	res := &Service{ServiceParams: p, store: s, done: make(chan struct{}), closed: make(chan struct{})}
	res.queued = sync.NewCond(&res.mu)
	return res
}

// Commit multiple ids immediately. An image that is staged and can't be committed is kept there by Cleanup, which
// commits it again before each of its runs
func (s *Service) Commit(idsFn func() []string) error {
	if s == nil {
		return nil
	}
	s.addCommitting(1)
	defer s.addCommitting(-1)
	ids, now := idsFn(), time.Now()
	s.addPending(ids, now)
	defer s.removePending(ids, now) // after a failure is recorded in unsaved, so Cleanup sees the image in one or the other

	var errs []error
	for _, id := range ids {
		err := s.commitImage(id)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to commit image %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// commitImage commits one image and remembers it as unsaved if that failed with the image still there
func (s *Service) commitImage(id string) error {
	err := s.store.Commit(id)
	unsaved := err != nil && s.EditDuration > 0 && !s.missing(id) // without EditDuration nothing removes staged images

	s.unsavedMu.Lock()
	defer s.unsavedMu.Unlock()
	if !unsaved {
		delete(s.unsaved, id)
		return err
	}
	if s.unsaved == nil {
		s.unsaved = map[string]struct{}{}
	}
	s.unsaved[id] = struct{}{}
	return err
}

// missing reports whether the store has no image with this id, as for an external image that is not cached or an
// address made up by the commenter. Stores have no common error for that, so an image is taken for missing if the store
// answers and doesn't deny access to it, but fails to load it, also once more after it answered: it may have been down
// for the first load only
func (s *Service) missing(id string) bool {
	if st, ok := s.store.(stagedStore); ok && st.Staged(id) {
		return false // there, even if a disk error or a lock keeps it from being read now
	}
	_, err := s.store.Load(id)
	if err == nil || errors.Is(err, fs.ErrPermission) {
		return false
	}
	if _, err = s.store.Info(); err != nil {
		return false
	}
	_, err = s.store.Load(id)
	return err != nil
}

// addCommitting changes the number of Commit calls in progress by n
func (s *Service) addCommitting(n int) {
	s.unsavedMu.Lock()
	defer s.unsavedMu.Unlock()
	s.committing += n
}

// addPending makes Cleanup keep the images, whose commit is due at the given time, until removePending is called with the
// same arguments
func (s *Service) addPending(ids []string, due time.Time) {
	s.unsavedMu.Lock()
	defer s.unsavedMu.Unlock()
	if s.pending == nil {
		s.pending = map[string][]time.Time{}
	}
	for _, id := range ids {
		s.pending[id] = append(s.pending[id], due)
	}
}

// removePending undoes one addPending
func (s *Service) removePending(ids []string, due time.Time) {
	s.unsavedMu.Lock()
	defer s.unsavedMu.Unlock()
	for _, id := range ids {
		if i := slices.IndexFunc(s.pending[id], due.Equal); i >= 0 {
			s.pending[id] = slices.Delete(s.pending[id], i, i+1)
		}
		if len(s.pending[id]) == 0 {
			delete(s.pending, id)
		}
	}
}

// overdue reports whether a commit of the image is past its time and not over, so it is stalled or waits for a stalled
// one. The caller holds unsavedMu
func (s *Service) overdue(id string) bool {
	now := time.Now()
	return slices.ContainsFunc(s.pending[id], func(due time.Time) bool { return !due.After(now) })
}

// keepIDs returns the ids of the images the cleanup must not remove: the unsaved and the pending ones
func (s *Service) keepIDs() []string {
	s.unsavedMu.Lock()
	defer s.unsavedMu.Unlock()
	return slices.AppendSeq(slices.Collect(maps.Keys(s.unsaved)), maps.Keys(s.pending))
}

// unsavedIDs returns the ids of the staged images whose commit failed
func (s *Service) unsavedIDs() []string {
	s.unsavedMu.Lock()
	defer s.unsavedMu.Unlock()
	return slices.Sorted(maps.Keys(s.unsaved))
}

// Submit multiple ids via function for delayed commit
func (s *Service) Submit(idsFn func() []string) {
	if idsFn == nil || s == nil {
		return
	}

	due := time.Now().Add(s.EditDuration) // before idsFn, which may take a while to read the comment
	// reset cleanup timer before submitting the images
	// to prevent them from being cleaned up while waiting for EditDuration to expire
	ids := idsFn()
	s.addPending(ids, due) // a commit that stalls can hold up this one for longer than the timer lasts
	for _, imgID := range ids {
		_ = s.ResetCleanupTimer(imgID)
	}

	s.mu.Lock()
	select {
	case <-s.done: // closed, nothing is left to wait out EditDuration, so commit right away
		s.mu.Unlock()
		if err := s.Commit(idsFn); err != nil {
			log.Printf("[WARN] image commit error %v", err)
		}
		s.removePending(ids, due)
		return
	default:
	}

	s.once.Do(func() {
		log.Printf("[DEBUG] image submitter activated")
		s.wg.Go(func() {
			for {
				req, ok := s.nextSubmit()
				if !ok {
					break
				}
				// wait for EditDuration expiration, Close cuts the wait short
				select {
				case <-time.After(time.Until(req.due)):
				case <-s.done:
				}
				if err := s.Commit(req.idsFn); err != nil {
					log.Printf("[WARN] image commit error %v", err)
				}
				s.removePending(req.ids, req.due)
			}
			log.Printf("[INFO] image submitter terminated")
		})
	})
	s.queue = append(s.queue, submitReq{idsFn: idsFn, ids: ids, due: due})
	s.mu.Unlock()
	s.queued.Signal()
}

// nextSubmit takes the oldest submit off the queue, waiting for one while the queue is empty.
// Returns false once Close was called and the queue is empty.
func (s *Service) nextSubmit() (req submitReq, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.queue) == 0 {
		select {
		case <-s.done:
			return submitReq{}, false
		default:
		}
		s.queued.Wait()
	}
	req = s.queue[0]
	s.queue[0] = submitReq{} // the backing array stays in use, so don't let it hold on to idsFn
	s.queue = s.queue[1:]
	return req, true
}

// ExtractPictures gets list of images from the doc html and convert from urls to ids, i.e. user/pic.png
func (s *Service) ExtractPictures(commentHTML string) (ids []string) {
	return extractImageIDs(commentHTML, func(src string) []string { return s.srcImageIDs(src, true) })
}

// ExtractNonProxiedPictures gets list of non-proxied images from the doc html and convert from urls to ids, i.e. user/pic.png
// This method is used in image check on post preview and load, as proxied images have lazy loading
// and wouldn't be present on disk but still valid as they will be loaded the first time someone requests them.
func (s *Service) ExtractNonProxiedPictures(commentHTML string) (ids []string) {
	return extractImageIDs(commentHTML, func(src string) []string { return s.srcImageIDs(src, false) })
}

// ExtractUploads gets the ids of the uploads the doc html shows, under any address remark42 had when the comment was
// posted: the id alone tells an upload after REMARK_URL has changed. It is for removing uploads and keeping the ones still
// shown, and not for checking a posted comment, where an upload of another remark42 is a picture like any other
func (s *Service) ExtractUploads(commentHTML string) (ids []string) {
	return extractImageIDs(commentHTML, s.uploadIDs)
}

// Cleanup runs periodic cleanup with 1.5*ServiceParams.EditDuration. Before each run it commits again the images whose
// commit failed, and the run leaves the ones that failed once more. Blocking loop, should be called inside of goroutine by consumer
func (s *Service) Cleanup(ctx context.Context) {
	if s.EditDuration <= 0 {
		log.Printf("[INFO] pictures cleanup disabled, edit duration is %v", s.EditDuration)
		<-ctx.Done()
		return
	}

	cleanupTTL := s.EditDuration * 15 / 10 // cleanup images older than 1.5 * EditDuration
	log.Printf("[INFO] start pictures cleanup, staging ttl=%v", cleanupTTL)

	for {
		select {
		case <-ctx.Done():
			log.Printf("[INFO] cleanup terminated, %v", ctx.Err())
			return
		case <-time.After(cleanupTTL):
			if err := s.cleanup(ctx, cleanupTTL); err != nil {
				log.Printf("[WARN] failed to cleanup, %v", err)
			}
		}
	}
}

// cleanup commits the unsaved images again and removes old images from staging, except the ones still unsaved
// and the ones submitted and not committed yet. The age of an image counts at the start: a stalled commit can hold up
// the retries and the store, and an image staged meanwhile must not grow old before its own commit
func (s *Service) cleanup(ctx context.Context, ttl time.Duration) error {
	started := time.Now()
	for _, id := range s.unsavedIDs() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.commitImage(id); err != nil {
			log.Printf("[WARN] image %s still can't be committed, %v", id, err)
			continue
		}
		log.Printf("[INFO] image %s committed after an earlier failure", id)
	}

	if st, ok := s.store.(keepingStore); ok {
		return st.CleanupExcept(ctx, started.Add(-ttl), s.keepIDs)
	}

	s.unsavedMu.Lock()
	committing := s.committing > 0
	s.unsavedMu.Unlock()
	if committing {
		// the commit may be stalled, with its images and the ones submitted after it past the ttl by now. Resetting their
		// timers would lose their staging time, see ResetCleanupTimer, so the old images wait for the next run
		log.Printf("[INFO] pictures cleanup skipped, a commit is in progress")
		return nil
	}
	for _, id := range s.unsavedIDs() {
		err := s.store.ResetCleanupTimer(id)
		if err == nil {
			continue
		}
		if _, infoErr := s.store.Info(); infoErr != nil {
			return fmt.Errorf("can't keep image %s, not committed yet: %w", id, err) // the store is down
		}
		// the store may have been down for the first reset only
		if err = s.store.ResetCleanupTimer(id); err != nil {
			// most likely not in staging: a store may fail the commit of an image it has committed already, and that must
			// not stop the cleanup. A store that refuses writes answers the same, so the image is still tried again
			log.Printf("[WARN] can't reset cleanup timer of image %s, not committed yet, %v", id, err)
		}
	}
	return s.store.Cleanup(ctx, ttl+time.Since(started))
}

// ResetCleanupTimer resets cleanup timer for the image. An unsaved image is kept without it, and so is one with an
// overdue commit in a store with CleanupExcept. The staging time of such an image has to stay: after a restart it tells
// how far back to look for the comments with staged images. Until the commit is due, a reset leaves the comment within
// that range, and it is needed: another server with the same staging area goes by the staging time alone, and the comment
// the image is pending for may drop it while another one still shows it
func (s *Service) ResetCleanupTimer(id string) error {
	s.unsavedMu.Lock()
	_, unsaved := s.unsaved[id]
	overdue := s.overdue(id)
	s.unsavedMu.Unlock()
	if unsaved || overdue && s.keepsStaged(id) {
		return nil
	}
	return s.store.ResetCleanupTimer(id)
}

// keepsStaged reports whether the store has CleanupExcept and the image is staged there, as far as the store can tell
// that without reading it. An image that is not staged may be committed already or missing, and the store's reset tells
// one from the other
func (s *Service) keepsStaged(id string) bool {
	if _, ok := s.store.(keepingStore); !ok {
		return false
	}
	st, ok := s.store.(stagedStore)
	return !ok || st.Staged(id)
}

// Info returns meta information about storage
func (s *Service) Info() (StoreInfo, error) {
	return s.store.Info()
}

// Close commits all submitted images without waiting for EditDuration and returns once they are committed,
// or when ctx is done, leaving the rest to finish in the background. Submit after Close commits immediately.
func (s *Service) Close(ctx context.Context) {
	log.Printf("[INFO] close image service ")
	s.closeOnce.Do(func() {
		s.mu.Lock() // a Submit either queued its request before this or sees done closed
		close(s.done)
		s.mu.Unlock()
		s.queued.Broadcast()
		go func() {
			s.wg.Wait()
			close(s.closed)
		}()
	})
	select {
	case <-s.closed:
	case <-ctx.Done():
		log.Printf("[WARN] image service closed before all submitted images were committed, %v", ctx.Err())
	}
}

// Load wraps storage Load function.
func (s *Service) Load(id string) ([]byte, error) {
	return s.store.Load(id)
}

// Delete wraps storage Delete function.
func (s *Service) Delete(id string) error {
	s.unsavedMu.Lock()
	delete(s.unsaved, id)
	s.unsavedMu.Unlock()
	return s.store.Delete(id)
}

// Save wraps storage Save function, validating and resizing the image before calling it.
func (s *Service) Save(userID string, r io.Reader) (id string, err error) {
	id = path.Join(userID, guid())
	return id, s.SaveWithID(id, r)
}

// SaveWithID wraps storage Save function, validating and resizing the image before calling it.
func (s *Service) SaveWithID(id string, r io.Reader) error {
	img, err := s.prepareImage(r)
	if err != nil {
		return err
	}
	return s.store.Save(id, img)
}

// SafeIDSegment reports whether seg can be one segment of an image id. It rejects empty and dot
// segments, any "..", path separators and control characters, so an id built from untrusted
// input can't resolve outside the image directories.
func SafeIDSegment(seg string) bool {
	if seg == "" || seg == "." || strings.Contains(seg, "..") || strings.ContainsAny(seg, `/\`) {
		return false
	}
	return !strings.ContainsFunc(seg, unicode.IsControl)
}

// returns list of image IDs from the comment html, including proxied images if includeProxied is true
func extractImageIDs(commentHTML string, srcIDs func(src string) []string) (ids []string) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(commentHTML))
	if err != nil {
		log.Printf("[ERROR] can't parse commentHTML to parse images: %q, error: %v", commentHTML, err)
		return nil
	}
	doc.Find("img").Each(func(_ int, sl *goquery.Selection) {
		if im, ok := sl.Attr("src"); ok {
			ids = append(ids, srcIDs(im)...)
		}
	})

	return ids
}

// srcImageIDs returns the IDs of the stored image an img src points to, including a proxied
// image if includeProxied is true
func (s *Service) srcImageIDs(src string, includeProxied bool) (ids []string) {
	if strings.Contains(src, s.ImageAPI) {
		elems := strings.Split(src, "/")
		if len(elems) >= 2 {
			user, file := elems[len(elems)-2], elems[len(elems)-1]
			if SafeIDSegment(user) && SafeIDSegment(file) {
				ids = append(ids, user+"/"+file)
			}
		}
	}
	if includeProxied {
		if img, ok := s.proxiedImage(src); ok {
			ids = append(ids, img.ID)
		}
	}
	return ids
}

// reUploadPath matches the address of an upload by the end of its path, the same under any host and base path
var reUploadPath = regexp.MustCompile(`^[^?#]*/api/v1/picture/([^/?#]+)/([^/?#]+)(?:[?#]|$)`)

// uploadIDs returns the ID of the upload an img src points to, directly or through the image proxy, which an edit
// puts in front of an address remark42 no longer has
func (s *Service) uploadIDs(src string) []string {
	addrs := []string{src}
	if img, ok := decodeProxied(src); ok {
		addrs = append(addrs, img.URL)
	}
	for _, addr := range addrs {
		if m := reUploadPath.FindStringSubmatch(addr); len(m) == 3 && SafeIDSegment(m[1]) && SafeIDSegment(m[2]) {
			return []string{m[1] + "/" + m[2]}
		}
	}
	if !strings.HasPrefix(src, s.ImageAPI) {
		return nil
	}
	return s.srcImageIDs(src, false)
}

// guid makes a picture id from 128 random bits, hex-encoded. The id is all that protects a picture
// uploaded but not yet posted, since GET /picture serves it to anyone, so it must reveal nothing about
// other uploads. Nothing parses the id beyond SafeIDSegment, so pictures saved under the 20-character
// ids of earlier versions keep loading
func guid() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error, it crashes the program instead
	return hex.EncodeToString(b)
}

// Sha1Str converts provided string to sha1
func Sha1Str(s string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(s))) //nolint:gosec // not used for cryptography
}

// CachedImgID generates ID for a cached image.
// ID would look like: "cached_images/<sha1-of-image-url-hostname>-<sha1-of-image-entire-url>"
// <sha1-of-image-url-hostname> - would allow us to identify all images from particular site if ever needed
// <sha1-of-image-entire-url> - would allow us to avoid storing duplicates of the same image
// (as accurate as deduplication based on potentially mutable url can be)
func CachedImgID(imgURL string) (string, error) {
	parsedURL, err := url.Parse(imgURL)
	if err != nil {
		return "", fmt.Errorf("can parse url %s: %w", imgURL, err)
	}
	return fmt.Sprintf("cached_images/%s-%s", Sha1Str(parsedURL.Hostname()), Sha1Str(imgURL)), nil
}
