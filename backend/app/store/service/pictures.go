package service

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	log "github.com/go-pkgz/lgr"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/engine"
)

// StagingImagesSince returns the time to go through the comments from, for ResubmitStagingImagesSince. An image gets
// its staging time from its upload, from the submit of its comment right after the comment is posted, and from
// previews and uploads while the comment is edited, so its comment is at most one edit window older than it. The
// comments posted from two edit windows before the oldest staged image on are gone through, the second window
// covering a submit that resets the time just as its comment's window ends. Comments still in their edit window are
// gone through as well, staged images or not: an edit after the restart can add an image, and their submit commits
// the text as it is once the window ends. The server reads it before it answers requests and keeps it through
// retries, as a preview moves the staging time of the images it shows
func (s *DataStore) StagingImagesSince() (time.Time, error) {
	info, err := s.ImageService.Info()
	if err != nil {
		return time.Time{}, err
	}
	since := time.Now().Add(-s.EditDuration)
	if ts := info.FirstStagingImageTS; !ts.IsZero() && ts.Add(-2*s.EditDuration).Before(since) {
		since = ts.Add(-2 * s.EditDuration)
	}
	return since, nil
}

// ResubmitStagingImagesSince commits the images of comments posted or edited since since, before a restart. The ones of
// a comment in its edit window at the start are submitted as well, to fetch its external images and to commit at the end
// of the window what an edit adds until then. The commit comes first: a submit moves the staging time of an image to now
// unless its commit has failed, and another comment showing the same image, on a post read later or not read at all, could
// be out of the range on the next start. An upload committed that early is not left behind, as an edit or a delete
// removes it from the permanent location too. It reads the comments post by post, held ones included, as their pictures
// have to be kept as well: the site's last comments are capped, and a held comment doesn't move the time of its post's
// last comment, so neither can tell which posts to skip. A comment edited after since counts too, as an administrator
// can edit a comment long after it was posted. Each post's comments are handled before the next post is read, so the
// whole site is never held at once
func (s *DataStore) ResubmitStagingImagesSince(sites []string, since time.Time) error {
	windowStart := time.Now().Add(-s.EditDuration) // taken once, as the commits before a comment can outlast its edit window
	var errs []error
	for _, site := range sites {
		posts, err := s.Engine.Info(engine.InfoRequest{Locator: store.Locator{SiteID: site}})
		if err != nil {
			errs = append(errs, fmt.Errorf("problem finding comments for site %s: %w", site, err))
			continue
		}
		for _, p := range posts {
			req := engine.FindRequest{Locator: store.Locator{SiteID: site, URL: p.URL}, AdminRequest: true}
			comments, e := s.Engine.Find(req)
			if e != nil {
				errs = append(errs, fmt.Errorf("problem finding comments for site %s: post %s: %w", site, p.URL, e))
				continue
			}
			for _, c := range comments {
				if !c.Timestamp.After(since) && (c.Edit == nil || !c.Edit.Timestamp.After(since)) {
					continue
				}
				s.commitImages(c)
				if c.Timestamp.After(windowStart) {
					s.submitImages(c)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// ResubmitStagingImages commits the images of comments posted or edited before a restart, for a caller that does it once.
// One that retries keeps the time from StagingImagesSince and calls ResubmitStagingImagesSince, as the server does
func (s *DataStore) ResubmitStagingImages(sites []string) error {
	since, err := s.StagingImagesSince()
	if err != nil {
		return err
	}
	return s.ResubmitStagingImagesSince(sites, since)
}

// submitImages initiated delayed commit of all images from the comment uploaded to remark42, and the fetch of
// the external images it shows through the image proxy, which the commit keeps as well
func (s *DataStore) submitImages(comment store.Comment) {
	if comment.Imported {
		s.commitImages(comment)
		return
	}
	idsFn := s.imageIDsFn(comment)
	s.ImageService.Submit(idsFn)
	s.ImageService.SubmitExternal(comment.User.ID, comment.Timestamp, s.ImageService.ExternalPictures(comment.Text), idsFn)
}

// commitImages commits all images from the comment uploaded to remark42 right away
func (s *DataStore) commitImages(comment store.Comment) {
	if err := s.ImageService.Commit(s.imageIDsFn(comment)); err != nil {
		log.Printf("[WARN] failed to commit comment's images: %v", err)
	}
}

// commitEditedImages commits the pictures the edit of the stored comment has added, and starts the fetch of the
// external ones
func (s *DataStore) commitEditedImages(comment store.Comment) {
	// the pictures uploaded for the edit are committed now: the comment's delayed commit, submitted when it
	// was posted, has run already for an administrator's edit after the edit window, an imported comment has
	// none, and a commit at the end of the window races an edit made just before it
	if s.ImageService != nil {
		// the uploads of the text just stored, leaving out the external images the image proxy stores,
		// which are committed once they are fetched
		uploads := s.ImageService.ExtractNonProxiedPictures(comment.Text)
		if err := s.ImageService.Commit(func() []string { return uploads }); err != nil {
			log.Printf("[WARN] failed to commit pictures of edited comment %s, %v", comment.ID, err)
		}
	}
	// the comment's delayed commit reads the edited text; the external images the edit added have to be
	// fetched before it. An imported comment was committed at once and has no delayed commit, so its images
	// are committed as soon as they are fetched
	posted := comment.Timestamp
	if comment.Imported {
		posted = time.Time{}
	}
	s.ImageService.SubmitExternal(comment.User.ID, posted, s.ImageService.ExternalPictures(comment.Text),
		s.imageIDsFn(comment))
}

// imageIDsFn returns a func listing the ids of images uploaded to remark42 in the comment's current text. If the
// comment can't be read, it lists the ones in the text passed here: the cleanup would delete them otherwise. An
// upload removed from the comment since is deleted already, and one added by an edit is committed by the edit
func (s *DataStore) imageIDsFn(comment store.Comment) func() []string {
	// idsFn waits in the image submit queue for the edit window, so it keeps only what it needs to read
	// the comment again and the ids to fall back to, not the comment with its text
	locator, commentID := comment.Locator, comment.ID
	var submittedIDs []string
	if s.ImageService != nil {
		submittedIDs = s.ImageService.ExtractPictures(comment.Text)
	}
	return func() []string { // get all ids from comment's text
		// this can be called after last edit, we have to retrieve fresh comment
		cc, err := s.Engine.Get(engine.GetRequest{Locator: locator, CommentID: commentID})
		if err != nil {
			log.Printf("[WARN] can't get comment's %s text for image extraction, using the images it was submitted with, %v",
				commentID, err)
			return submittedIDs
		}
		imgIDs := s.ImageService.ExtractPictures(cc.Text)
		if len(imgIDs) > 0 {
			log.Printf("[DEBUG] image ids extracted from %s - %+v", commentID, imgIDs)
		}
		return imgIDs
	}
}

// ownPictures returns the IDs of the pictures in commentHTML that userID uploaded, saved as userID/<guid>.
// A comment can also show another user's upload or a cached external image, which other comments may
// use on any page, so deleting the comment or its author must leave those alone
func (s *DataStore) ownPictures(userID, commentHTML string) []string {
	res := []string{}
	for _, id := range s.ImageService.ExtractPictures(commentHTML) {
		if strings.HasPrefix(id, userID+"/") {
			res = append(res, id)
		}
	}
	return res
}

// deleteRemovedPictures deletes the pictures authorID uploaded that oldHTML shows and newHTML does not, once the
// edit or delete of comment commentID is stored. A picture another comment on the same page shows stays, and
// so does one any other comment of the author shows, on any page of any site: the address of an upload can be
// pasted into another comment. Other users' uploads and cached external images stay too. A picture still
// waiting in staging is deleted there, and the delayed commit, which reads the comment's stored text, no longer
// looks for it
func (s *DataStore) deleteRemovedPictures(locator store.Locator, commentID, authorID, oldHTML, newHTML string) {
	if s.ImageService == nil {
		return
	}
	keep := s.ImageService.ExtractPictures(newHTML)
	removed := []string{}
	for _, id := range s.ownPictures(authorID, oldHTML) {
		if !slices.Contains(keep, id) && !slices.Contains(removed, id) {
			removed = append(removed, id)
		}
	}
	if len(removed) == 0 {
		return
	}

	comments, err := s.Engine.Find(engine.FindRequest{Locator: locator})
	if err != nil {
		log.Printf("[WARN] can't get comments of %s for image cleanup of comment %s, %v", locator.URL, commentID, err)
		return
	}
	// the comment's stored text counts as well: another edit of it may have been stored in the meantime
	for _, c := range comments {
		keep = append(keep, s.ImageService.ExtractPictures(c.Text)...)
	}
	shown := func(id string) bool { return slices.Contains(keep, id) }
	if removed = slices.DeleteFunc(removed, shown); len(removed) == 0 {
		return
	}

	err = s.eachUserComment(locator.SiteID, authorID, func(c store.Comment) {
		keep = append(keep, s.ImageService.ExtractPictures(c.Text)...)
	})
	if err != nil {
		log.Printf("[WARN] can't get comments of user %s for image cleanup of comment %s, %v", authorID, commentID, err)
		return
	}
	if removed = slices.DeleteFunc(removed, shown); len(removed) == 0 {
		return
	}

	keep, err = s.picturesOnOtherSites(locator.SiteID, authorID)
	if err != nil {
		log.Printf("[WARN] can't get comments of user %s for image cleanup of comment %s, %v", authorID, commentID, err)
		return
	}
	for _, id := range slices.DeleteFunc(removed, shown) {
		if err := s.ImageService.Delete(id); err != nil {
			log.Printf("[WARN] failed to delete image %s removed from comment %s, %v", id, commentID, err)
		}
	}
}

// picturesOnOtherSites returns IDs of the pictures userID uploaded that their comments on the other sites of the
// server show. A site it can't read is an error, as its comments may show any of them
func (s *DataStore) picturesOnOtherSites(siteID, userID string) ([]string, error) {
	res := []string{}
	for _, site := range s.Sites {
		if site == siteID {
			continue
		}
		err := s.eachUserComment(site, userID, func(c store.Comment) {
			res = append(res, s.ownPictures(userID, c.Text)...)
		})
		if err != nil {
			return nil, fmt.Errorf("site %s: %w", site, err)
		}
	}
	return res, nil
}

// userPictures returns IDs of the pictures the user uploaded and used in their comments, leaving out
// those other users' comments to the same pages also use, the same check Delete makes for one comment
func (s *DataStore) userPictures(siteID, userID string) []string {
	userImgIDs := []string{}
	pages := map[string]bool{}
	err := s.eachUserComment(siteID, userID, func(c store.Comment) {
		if ids := s.ownPictures(userID, c.Text); len(ids) > 0 {
			userImgIDs = append(userImgIDs, ids...)
			pages[c.Locator.URL] = true
		}
	})
	if err != nil {
		log.Printf("[WARN] can't get comments of user %s for image cleanup, %v", userID, err)
		return nil
	}
	if len(userImgIDs) == 0 {
		return nil
	}

	skipIDs := map[string]bool{} // pictures other users use, then also the ones already listed
	for url := range pages {
		comments, err := s.Engine.Find(engine.FindRequest{Locator: store.Locator{SiteID: siteID, URL: url}})
		if err != nil {
			log.Printf("[WARN] can't get comments of %s for image cleanup of user %s, %v", url, userID, err)
			return nil
		}
		for _, c := range comments {
			if c.User.ID != userID {
				for _, id := range s.ImageService.ExtractPictures(c.Text) {
					skipIDs[id] = true
				}
			}
		}
	}

	res := []string{}
	for _, id := range userImgIDs {
		if !skipIDs[id] {
			skipIDs[id] = true
			res = append(res, id)
		}
	}
	return res
}
