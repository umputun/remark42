package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	log "github.com/go-pkgz/lgr"
	bolt "go.etcd.io/bbolt"
	berrors "go.etcd.io/bbolt/errors"

	"github.com/umputun/remark42/backend/app/store"
)

// BoltDB implements store.Interface, represents multiple sites with multiplexing to different bolt dbs. Thread safe.
// there are 6 types of top-level buckets:
//   - comments for post in "posts" top-level bucket. Each url (post) makes its own bucket and each k:v pair is commentID:comment
//   - history of all comments. They all in a single "last" bucket (per site) and key is defined by ref struct as ts+commentID
//     value is not full comment but a reference combined from post-url+commentID
//   - user to comment references in "users" bucket. It used to get comments for user. Key is userID and value
//     is a nested bucket named userID with kv as ts:reference
//   - users details in "user_details" bucket. Key is userID, value - UserDetailEntry
//   - blocking info sits in "block" bucket. Key is userID, value - ts
//   - counts per post to keep number of comments. Key is post url, value - count
//   - readonly per post to keep status of manually set RO posts. Key is post url, value - ts
type BoltDB struct {
	dbs map[string]*bolt.DB
}

const (
	// top level buckets
	postsBucketName       = "posts"
	lastBucketName        = "last"
	userBucketName        = "users"
	userDetailsBucketName = "user_details"
	blocksBucketName      = "block"
	infoBucketName        = "info"
	readonlyBucketName    = "readonly"
	verifiedBucketName    = "verified"

	tsNano = "2006-01-02T15:04:05.000000000Z07:00"
)

// BoltSite defines single site param
type BoltSite struct {
	FileName string // full path to boltdb
	SiteID   string // ID of given site
}

// NewBoltDB makes persistent boltdb-based store. For each site new boltdb file created
func NewBoltDB(options bolt.Options, sites ...BoltSite) (*BoltDB, error) {
	log.Printf("[INFO] bolt store for sites %+v, options %+v", sites, options)
	result := BoltDB{dbs: make(map[string]*bolt.DB)}
	for _, site := range sites {
		db, err := bolt.Open(site.FileName, 0o600, &options) //nolint:gocritic //octalLiteral is OK as FileMode
		if err != nil {
			return nil, fmt.Errorf("failed to make boltdb for %s: %w", site.FileName, err)
		}

		// make top-level buckets
		topBuckets := []string{postsBucketName, lastBucketName, userBucketName, userDetailsBucketName,
			blocksBucketName, infoBucketName, readonlyBucketName, verifiedBucketName}
		err = db.Update(func(tx *bolt.Tx) error {
			for _, bktName := range topBuckets {
				if _, e := tx.CreateBucketIfNotExists([]byte(bktName)); e != nil {
					return fmt.Errorf("failed to create top level bucket %s: %w", bktName, e)
				}
			}
			return nil
		})

		if err != nil {
			return nil, fmt.Errorf("failed to create top level bucket): %w", err)
		}

		result.dbs[site.SiteID] = db
		log.Printf("[DEBUG] bolt store created for %s", site.SiteID)
	}
	return &result, nil
}

// Create saves new comment to store. Adds to posts bucket, reference to last and user bucket and increments count bucket
func (b *BoltDB) Create(comment store.Comment) (commentID string, err error) {
	if _, err = b.db(comment.Locator.SiteID); err != nil {
		return "", err
	}

	// an imported comment is written whatever the post's state: a restore, an import or a remap has to
	// bring back the comments of a post closed for new ones
	if !comment.Imported && b.checkFlag(FlagRequest{Locator: comment.Locator, Flag: ReadOnly}) {
		return "", fmt.Errorf("post %s is read-only", comment.Locator.URL)
	}

	err = b.update(comment.Locator.SiteID, func(tx *bolt.Tx) (err error) {
		var postBkt, lastBkt, userBkt *bolt.Bucket

		if postBkt, err = b.makePostBucket(tx, comment.Locator.URL); err != nil {
			return err
		}
		// check if key already in store, reject doubles
		if postBkt.Get([]byte(comment.ID)) != nil {
			return fmt.Errorf("key %s already in store", comment.ID)
		}

		// serialize comment to json []byte for bolt and save
		if err = b.save(postBkt, comment.ID, comment); err != nil {
			return fmt.Errorf("failed to put key %s to bucket %s: %w", comment.ID, comment.Locator.URL, err)
		}

		ref := b.makeRef(comment) // reference combines url and comment id

		// add reference to comment to "last" bucket
		lastBkt = tx.Bucket([]byte(lastBucketName))
		if err = b.putRef(lastBkt, comment.Timestamp, ref); err != nil {
			return fmt.Errorf("can't put reference %s to %s: %w", ref, lastBucketName, err)
		}

		// add reference to commentID to "users" bucket
		if userBkt, err = b.getUserBucket(tx, comment.User.ID); err != nil {
			return fmt.Errorf("can't get bucket %s: %w", comment.User.ID, err)
		}
		// put into individual user's bucket with ts as a key
		if err = b.putRef(userBkt, comment.Timestamp, ref); err != nil {
			return fmt.Errorf("failed to put user comment %s for %s: %w", comment.ID, comment.User.ID, err)
		}

		// set info with the count for post url
		if _, err = b.setInfo(tx, comment); err != nil {
			return fmt.Errorf("failed to set info for %s: %w", comment.Locator, err)
		}
		return nil
	})

	return comment.ID, err
}

// Get returns comment for locator.URL and commentID string
func (b *BoltDB) Get(req GetRequest) (comment store.Comment, err error) {
	err = b.view(req.Locator.SiteID, func(tx *bolt.Tx) error {
		bucket, e := b.getPostBucket(tx, req.Locator.URL)
		if e != nil {
			return e
		}
		return b.load(bucket, req.CommentID, &comment)
	})
	return comment, err
}

// Find returns all comments for given request and sorts results
func (b *BoltDB) Find(req FindRequest) (comments []store.Comment, err error) {
	comments = []store.Comment{}

	if _, err = b.db(req.Locator.SiteID); err != nil {
		return nil, err
	}

	switch {
	case req.Locator.SiteID != "" && req.Locator.URL != "": // find post comments, i.e. for site and url
		err = b.view(req.Locator.SiteID, func(tx *bolt.Tx) error {
			bucket, e := b.getPostBucket(tx, req.Locator.URL)
			if e != nil {
				return e
			}

			return bucket.ForEach(func(_, v []byte) error {
				comment := store.Comment{}
				if e = json.Unmarshal(v, &comment); e != nil {
					return fmt.Errorf("failed to unmarshal: %w", e)
				}
				if req.Since.IsZero() || comment.Timestamp.After(req.Since) {
					comments = append(comments, comment)
				}
				return nil
			})
		})
	case req.Locator.SiteID != "" && req.Locator.URL == "" && req.UserID == "": // find last comments for site
		comments, err = b.lastComments(req.Locator.SiteID, req.Limit, req.Since, req.AdminRequest)
	case req.Locator.SiteID != "" && req.UserID != "": // find comments for user
		comments, err = b.userComments(req.Locator.SiteID, req.UserID, req.Limit, req.Skip, false, req.AdminRequest)
	}

	if err != nil {
		return nil, err
	}
	return SortComments(comments, req.Sort), nil
}

// Flag sets and gets flag values
func (b *BoltDB) Flag(req FlagRequest) (val bool, err error) {
	if req.Update == FlagNonSet { // read flag value, no update requested
		return b.checkFlag(req), nil
	}

	// write flag value
	return b.setFlag(req)
}

// UserDetail sets or gets single detail value, or gets all details for requested site.
// UserDetail returns list even for single entry request is a compromise in order to have both single detail getting and setting
// and all site's details listing under the same function (and not to extend interface by two separate functions).
func (b *BoltDB) UserDetail(req UserDetailRequest) ([]UserDetailEntry, error) {
	switch req.Detail {
	case UserEmail, UserTelegram, UserGithubAccount, UserWebsite:
		if req.UserID == "" {
			return nil, fmt.Errorf("userid cannot be empty in request for single detail")
		}

		if req.Update == "" { // read detail value, no update requested
			return b.getUserDetail(req)
		}

		return b.setUserDetail(req)
	case AllUserDetails:
		// list of all details returned in case request is a read request
		// (Update is not set) and does not have UserID
		if req.Update == "" && req.UserID == "" { // read list of all details
			return b.listDetails(req.Locator)
		}
		return nil, fmt.Errorf("unsupported request with userdetail all")
	default:
		return nil, fmt.Errorf("unsupported detail %q", req.Detail)
	}
}

// Update for locator.URL with mutable part of comment. The stored comment is read inside the write
// transaction: a caller's copy can be older than a delete, and a deleted comment is not written over.
func (b *BoltDB) Update(comment store.Comment) error {
	return b.update(comment.Locator.SiteID, func(tx *bolt.Tx) error {
		bucket, e := b.getPostBucket(tx, comment.Locator.URL)
		if e != nil {
			return e
		}
		curComment := store.Comment{}
		if e = b.load(bucket, comment.ID, &curComment); e == nil {
			if curComment.Deleted {
				return fmt.Errorf("comment %s is deleted", comment.ID)
			}
			// if we are toggling approval need to update the post count
			if curComment.PendingApproval != comment.PendingApproval {
				val := 1
				if comment.PendingApproval {
					// we are sending it back to unapproved
					val = -1
				}
				_, err := b.count(tx, comment.Locator.URL, val)
				if err != nil {
					return err
				}
				if !comment.PendingApproval {
					if err := b.showTimes(tx, curComment); err != nil {
						return err
					}
				}
			}
			// preserve immutable fields
			comment.ParentID = curComment.ParentID
			comment.Locator = curComment.Locator
			comment.Timestamp = curComment.Timestamp
			comment.User = curComment.User
		}
		return b.save(bucket, comment.ID, comment)
	})
}

// Count returns number of comments for post or user, zero for a user with no comments on the site
func (b *BoltDB) Count(req FindRequest) (count int, err error) {
	if _, err = b.db(req.Locator.SiteID); err != nil {
		return 0, err
	}

	if req.Locator.URL != "" { // comment's count for post
		err = b.view(req.Locator.SiteID, func(tx *bolt.Tx) error {
			var e error
			count, e = b.count(tx, req.Locator.URL, 0)
			return e
		})
		return count, err
	}

	if req.UserID != "" { // comment's count for user
		err = b.view(req.Locator.SiteID, func(tx *bolt.Tx) error {
			usersBkt := tx.Bucket([]byte(userBucketName))
			userIDBkt := usersBkt.Bucket([]byte(req.UserID))
			if userIDBkt == nil { // no references, the user has no comments on the site
				return nil
			}
			var e error
			count, e = b.countUserComments(tx, userIDBkt, req.AdminRequest)
			return e
		})
		return count, err
	}

	return 0, fmt.Errorf("invalid count request %+v", req)
}

// Info get post(s) meta info
func (b *BoltDB) Info(req InfoRequest) ([]store.PostInfo, error) {
	if _, err := b.db(req.Locator.SiteID); err != nil {
		return []store.PostInfo{}, err
	}

	if req.Locator.URL != "" { // post info
		info := store.PostInfo{}
		err := b.view(req.Locator.SiteID, func(tx *bolt.Tx) error {
			infoBkt := tx.Bucket([]byte(infoBucketName))
			if e := b.load(infoBkt, req.Locator.URL, &info); e != nil {
				return fmt.Errorf("can't load info for %s: %w", req.Locator.URL, e)
			}
			return nil
		})

		// set read-only from age and manual bucket
		info.ReadOnly = req.ReadOnlyAge > 0 && !info.FirstTS.IsZero() && info.FirstTS.AddDate(0, 0, req.ReadOnlyAge).Before(time.Now())
		if !info.ReadOnly && b.checkFlag(FlagRequest{Locator: req.Locator, Flag: ReadOnly}) {
			info.ReadOnly = true
		}
		return []store.PostInfo{info}, err
	}

	if req.Locator.URL == "" && req.Locator.SiteID != "" { // site info (list)
		list := []store.PostInfo{}
		err := b.view(req.Locator.SiteID, func(tx *bolt.Tx) error {
			postsBkt := tx.Bucket([]byte(postsBucketName))

			c := postsBkt.Cursor()
			n := 0
			for k, _ := c.Last(); k != nil; k, _ = c.Prev() {
				n++
				if req.Skip > 0 && n <= req.Skip {
					continue
				}
				postURL := string(k)
				infoBkt := tx.Bucket([]byte(infoBucketName))
				info := store.PostInfo{}
				if e := b.load(infoBkt, postURL, &info); e != nil {
					return fmt.Errorf("can't load info for %s: %w", postURL, e)
				}
				list = append(list, info)
				if req.Limit > 0 && len(list) >= req.Limit {
					break
				}
			}
			return nil
		})
		return list, err
	}

	return nil, fmt.Errorf("invalid info request %+v", req)
}

// ListFlags get list of flagged keys, like blocked & verified user
// works for full locator (post flags) or with userID
func (b *BoltDB) ListFlags(req FlagRequest) (res []any, err error) {
	res = []any{}
	var blocked []store.BlockedUser
	err = b.view(req.Locator.SiteID, func(tx *bolt.Tx) error {
		switch req.Flag {
		case Verified:
			return tx.Bucket([]byte(verifiedBucketName)).ForEach(func(k, _ []byte) error {
				res = append(res, string(k))
				return nil
			})
		case Blocked:
			return tx.Bucket([]byte(blocksBucketName)).ForEach(func(k, v []byte) error {
				until, e := time.Parse(tsNano, string(v))
				if e != nil {
					return fmt.Errorf("can't parse block ts: %w", e)
				}
				if time.Now().Before(until) {
					blocked = append(blocked, store.BlockedUser{ID: string(k), Until: until})
				}
				return nil
			})
		}
		return fmt.Errorf("flag %s not listable", req.Flag)
	})
	if err != nil {
		return nil, err
	}

	// names come from the user's latest comment, read after the transaction above is closed.
	// Deleted comments keep the user's name and are often all a blocked user has left.
	for _, u := range blocked {
		if comments, e := b.userComments(req.Locator.SiteID, u.ID, 1, 0, true, true); e == nil && len(comments) > 0 {
			u.Name = comments[0].User.Name
		}
		res = append(res, u)
	}
	return res, nil
}

// ReadOnlyURLs returns the urls of the site's posts set read-only, posts without comments included.
// It is not part of Interface, where read-only is not a listable flag; the backup uses it when the engine has it
func (b *BoltDB) ReadOnlyURLs(siteID string) (urls []string, err error) {
	err = b.view(siteID, func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(readonlyBucketName)).ForEach(func(k, _ []byte) error {
			urls = append(urls, string(k))
			return nil
		})
	})
	return urls, err
}

// Delete post(s), user, comment, user details, or everything
func (b *BoltDB) Delete(req DeleteRequest) error {
	bdb, e := b.db(req.Locator.SiteID)
	if e != nil {
		return e
	}

	switch {
	case req.UserDetail != "": // delete user detail
		return b.deleteUserDetail(bdb, req.UserID, req.UserDetail)
	case req.Locator.URL != "" && req.CommentID != "" && req.UserDetail == "": // delete comment
		return b.deleteComment(bdb, req.Locator, req.CommentID, req.DeleteMode)
	case req.Locator.SiteID != "" && req.UserID != "" && req.CommentID == "" && req.UserDetail == "": // delete user
		return b.deleteUser(bdb, req.UserID, req.DeleteMode)
	case req.Locator.SiteID != "" && req.Locator.URL == "" && req.CommentID == "" && req.UserID == "" && req.UserDetail == "": // delete site
		return b.deleteAll(bdb, req.Locator.SiteID)
	}

	return fmt.Errorf("invalid delete request %+v", req)
}

// Close boltdb store
func (b *BoltDB) Close() error {
	var errs []error
	for site, db := range b.dbs {
		err := db.Close()
		if err != nil {
			errs = append(errs, fmt.Errorf("can't close site %s: %w", site, err))
		}
	}
	return errors.Join(errs...)
}

// Last returns up to max last comments for given siteID
func (b *BoltDB) lastComments(siteID string, maximum int, since time.Time, adminRequest bool) (comments []store.Comment, err error) {
	comments = []store.Comment{}

	if maximum > lastLimit || maximum == 0 {
		maximum = lastLimit
	}

	err = b.view(siteID, func(tx *bolt.Tx) error {
		lastBkt := tx.Bucket([]byte(lastBucketName))
		c := lastBkt.Cursor()

		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			if !since.IsZero() {
				// stop if reached "since" ts
				tsSince := []byte(since.Format(tsNano))
				if bytes.Compare(k, tsSince) <= 0 {
					break
				}
			}
			// a reference that cannot be read is passed over, as a comment that cannot be loaded is below,
			// so one bad entry does not fail the whole list
			url, commentID, e := b.parseRef(v)
			if e != nil {
				log.Printf("[WARN] skip last comment reference %s: %v", v, e)
				continue
			}
			postBkt, e := b.getPostBucket(tx, url)
			if e != nil {
				log.Printf("[WARN] skip last comment reference %s: %v", v, e)
				continue
			}

			comment := store.Comment{}
			if e = b.load(postBkt, commentID, &comment); e != nil {
				log.Printf("[WARN] can't load comment for %s from store %s", commentID, url)
				continue
			}
			// a key moved forward by putRef can sort after since while its comment is not newer
			if comment.Deleted || (!since.IsZero() && !comment.Timestamp.After(since)) {
				continue
			}
			// pending messages are only returned to admins
			if !adminRequest && comment.PendingApproval {
				continue
			}
			comments = append(comments, comment)
			if len(comments) >= maximum {
				break
			}
		}
		return nil
	})

	return comments, err
}

// userComments extracts comments for given site and given userID, newest first.
// "users" bucket has sub-bucket for each userID, and keeps it as ts:ref.
// Deleted comments keep their reference there; unless withDeleted is set they are passed over
// and do not count towards limit or skip. A user with no comments on the site gets an empty list.
func (b *BoltDB) userComments(siteID, userID string, limit, skip int, withDeleted, adminReq bool) (comments []store.Comment, err error) {
	comments = []store.Comment{}

	if limit == 0 || limit > userLimit {
		limit = userLimit
	}

	err = b.view(siteID, func(tx *bolt.Tx) error {
		usersBkt := tx.Bucket([]byte(userBucketName))
		userIDBkt := usersBkt.Bucket([]byte(userID))
		if userIDBkt == nil { // no references, the user has no comments on the site
			return nil
		}

		postsBkt := tx.Bucket([]byte(postsBucketName))
		c := userIDBkt.Cursor()
		skipComments, refs := 0, 0
		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			if refs >= limit {
				break
			}
			if !withDeleted {
				live, e := b.isLiveRef(postsBkt, v)
				if e != nil {
					return e
				}
				if !live {
					continue
				}
			}
			// a reference counts towards skip and limit even if its comment can't be loaded, while a held
			// comment its reader cannot see is passed over without using up either, so pages don't overlap.
			// An admin request sees every comment, so it skips before loading one
			if adminReq && skip > 0 && skipComments < skip {
				skipComments++
				continue
			}
			url, commentID, e := b.parseRef(v)
			if e != nil {
				return fmt.Errorf("can't parse reference %s: %w", v, e)
			}
			comment := store.Comment{}
			postBkt, loadErr := b.getPostBucket(tx, url)
			loaded := loadErr == nil && b.load(postBkt, commentID, &comment) == nil
			if loaded && comment.PendingApproval && !adminReq {
				continue
			}
			if skip > 0 && skipComments < skip {
				skipComments++
				continue
			}
			refs++
			if loaded {
				comments = append(comments, comment)
			}
		}
		return nil
	})

	return comments, err
}

// countUserComments counts the comments referenced from a user's bucket that are not deleted, and of the held
// ones only for an admin request, as userComments lists them.
// Deleted comments keep their reference, so the bucket's key count alone would include them.
func (b *BoltDB) countUserComments(tx *bolt.Tx, userIDBkt *bolt.Bucket, adminReq bool) (count int, err error) {
	postsBkt := tx.Bucket([]byte(postsBucketName))
	err = userIDBkt.ForEach(func(_, ref []byte) error {
		url, commentID, e := b.parseRef(ref)
		if e != nil {
			log.Printf("[WARN] skip user comment reference %s: %v", ref, e)
			return nil
		}
		postBkt := postsBkt.Bucket([]byte(url))
		if postBkt == nil {
			return nil
		}
		comment := store.Comment{}
		if loadErr := b.load(postBkt, commentID, &comment); loadErr != nil {
			return loadErr
		}
		if !comment.Deleted && (adminReq || !comment.PendingApproval) {
			count++
		}
		return nil
	})
	return count, err
}

// isLiveRef reports whether a user bucket's url!!id reference points to a stored comment that is not deleted.
// Only the deleted flag is decoded from the comment. A reference that cannot be parsed, one without the "!!"
// separator, is logged and passed over, so one such entry does not fail the whole list.
func (b *BoltDB) isLiveRef(postsBkt *bolt.Bucket, ref []byte) (bool, error) {
	url, commentID, err := b.parseRef(ref)
	if err != nil {
		log.Printf("[WARN] skip user comment reference %s: %v", ref, err)
		return false, nil
	}
	postBkt := postsBkt.Bucket([]byte(url))
	if postBkt == nil {
		return false, nil
	}
	data := postBkt.Get([]byte(commentID))
	if data == nil {
		return false, nil
	}
	var c struct {
		Deleted bool `json:"delete"`
	}
	if err = json.Unmarshal(data, &c); err != nil {
		return false, fmt.Errorf("failed to unmarshal comment %s: %w", ref, err)
	}
	return !c.Deleted, nil
}

func (b *BoltDB) checkFlag(req FlagRequest) (val bool) {
	_ = b.view(req.Locator.SiteID, func(tx *bolt.Tx) error {
		bucket, err := b.flagBucket(tx, req.Flag)
		if err != nil {
			return err
		}
		v := bucket.Get(flagKey(req))
		if req.Flag != Blocked || v == nil {
			val = v != nil
			return nil
		}
		// blocked flag holds the time the block expires
		until, err := time.Parse(tsNano, string(v))
		val = err == nil && time.Now().Before(until)
		return nil
	})
	return val
}

func (b *BoltDB) setFlag(req FlagRequest) (res bool, err error) {
	err = b.update(req.Locator.SiteID, func(tx *bolt.Tx) error {
		bucket, e := b.flagBucket(tx, req.Flag)
		if e != nil {
			return e
		}
		key := flagKey(req)
		switch req.Update {
		case FlagTrue:
			val := time.Now()
			if req.Flag == Blocked {
				val = val.AddDate(100, 0, 0) // permanent is 100 years
				if req.TTL > 0 {
					val = time.Now().Add(req.TTL)
				}
			}
			if e = bucket.Put(key, []byte(val.Format(tsNano))); e != nil {
				return fmt.Errorf("failed to set flag %s for %s: %w", req.Flag, key, e)
			}
			res = true
		case FlagFalse:
			if e = bucket.Delete(key); e != nil {
				return fmt.Errorf("failed to clean flag %s for %s: %w", req.Flag, key, e)
			}
		}
		return nil
	})
	return res, err
}

// flagBuckets maps each flag to the top-level bucket holding it
var flagBuckets = map[Flag]string{ReadOnly: readonlyBucketName, Blocked: blocksBucketName, Verified: verifiedBucketName}

func (b *BoltDB) flagBucket(tx *bolt.Tx, flag Flag) (*bolt.Bucket, error) {
	name, ok := flagBuckets[flag]
	if !ok {
		return nil, fmt.Errorf("unsupported flag %v", flag)
	}
	return tx.Bucket([]byte(name)), nil
}

// flagKey returns the key of a flag: user ID for user flags, post URL for post flags
func flagKey(req FlagRequest) []byte {
	if req.UserID != "" {
		return []byte(req.UserID)
	}
	return []byte(req.Locator.URL)
}

// getUserDetail returns UserDetailEntry with requested userDetail (omitting other details)
// as an only element of the slice, or nil if the user has no details.
func (b *BoltDB) getUserDetail(req UserDetailRequest) (result []UserDetailEntry, err error) {
	err = b.view(req.Locator.SiteID, func(tx *bolt.Tx) error {
		entry, found, e := b.loadDetail(tx, req.UserID)
		if e != nil || !found {
			return e
		}
		switch req.Detail {
		case UserEmail:
			result = []UserDetailEntry{{UserID: req.UserID, Email: entry.Email}}
		case UserTelegram:
			result = []UserDetailEntry{{UserID: req.UserID, Telegram: entry.Telegram}}
		case UserGithubAccount:
			result = []UserDetailEntry{{UserID: req.UserID, GithubAccount: entry.GithubAccount}}
		case UserWebsite:
			result = []UserDetailEntry{{UserID: req.UserID, Website: entry.Website}}
		}
		return nil
	})
	return result, err
}

// setUserDetail sets requested userDetail, returning complete updated UserDetailEntry as an only
// element of the slice in case of success
func (b *BoltDB) setUserDetail(req UserDetailRequest) ([]UserDetailEntry, error) {
	var entry UserDetailEntry
	err := b.update(req.Locator.SiteID, func(tx *bolt.Tx) (err error) {
		if entry, _, err = b.loadDetail(tx, req.UserID); err != nil {
			return err
		}
		if entry.UserID == "" { // new entry
			entry.UserID = req.UserID
		}
		switch req.Detail {
		case UserEmail:
			entry.Email = req.Update
		case UserTelegram:
			entry.Telegram = req.Update
		case UserGithubAccount:
			entry.GithubAccount = req.Update
		case UserWebsite:
			entry.Website = req.Update
		}
		if err = b.save(tx.Bucket([]byte(userDetailsBucketName)), req.UserID, entry); err != nil {
			return fmt.Errorf("failed to update detail %s for %s in %s: %w", req.Detail, req.UserID, req.Locator.SiteID, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return []UserDetailEntry{entry}, nil
}

// listDetails lists all available users details for given site
func (b *BoltDB) listDetails(loc store.Locator) (result []UserDetailEntry, err error) {
	err = b.view(loc.SiteID, func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(userDetailsBucketName)).ForEach(func(_, value []byte) error {
			var entry UserDetailEntry // fresh for each user, json.Unmarshal leaves absent fields as they were
			if e := json.Unmarshal(value, &entry); e != nil {
				return fmt.Errorf("failed to unmarshal entry: %w", e)
			}
			result = append(result, entry)
			return nil
		})
	})
	return result, err
}

// deleteUserDetail deletes requested UserDetail or whole UserDetailEntry
func (b *BoltDB) deleteUserDetail(bdb *bolt.DB, userID string, userDetail UserDetail) error {
	return bdb.Update(func(tx *bolt.Tx) error {
		entry, _, err := b.loadDetail(tx, userID)
		if err != nil || entry == (UserDetailEntry{}) { // nothing to delete
			return err
		}

		switch userDetail {
		case UserEmail:
			entry.Email = ""
		case UserTelegram:
			entry.Telegram = ""
		case UserGithubAccount:
			entry.GithubAccount = ""
		case UserWebsite:
			entry.Website = ""
		case AllUserDetails:
			// the github account stays: it keeps the next holder of a login from the user's block and admin
			// right, which outlive the deletion of the user's data
			entry = UserDetailEntry{UserID: userID, GithubAccount: entry.GithubAccount}
		}

		bucket := tx.Bucket([]byte(userDetailsBucketName))
		if entry == (UserDetailEntry{UserID: userID}) { // no details left, drop the entry
			if err = bucket.Delete([]byte(userID)); err != nil {
				return fmt.Errorf("failed to delete user detail %s for %s: %w", userDetail, userID, err)
			}
			return nil
		}
		if err = b.save(bucket, userID, entry); err != nil {
			return fmt.Errorf("failed to update detail %s for %s: %w", userDetail, userID, err)
		}
		return nil
	})
}

// loadDetail reads user's entry from the user details bucket; found is false if there is none
func (b *BoltDB) loadDetail(tx *bolt.Tx, userID string) (entry UserDetailEntry, found bool, err error) {
	value := tx.Bucket([]byte(userDetailsBucketName)).Get([]byte(userID))
	if value == nil {
		return entry, false, nil
	}
	if err = json.Unmarshal(value, &entry); err != nil {
		return entry, false, fmt.Errorf("failed to unmarshal entry for %s: %w", userID, err)
	}
	return entry, true, nil
}

func (b *BoltDB) deleteComment(bdb *bolt.DB, locator store.Locator, commentID string, mode store.DeleteMode) error {
	return bdb.Update(func(tx *bolt.Tx) error {
		postBkt, e := b.getPostBucket(tx, locator.URL)
		if e != nil {
			return e
		}

		comment := store.Comment{}
		if e = b.load(postBkt, commentID, &comment); e != nil {
			return fmt.Errorf("can't load key %s from bucket %s: %w", commentID, locator.URL, e)
		}

		if !comment.Deleted && !comment.PendingApproval {
			// decrement comments count for post url
			if _, e = b.count(tx, comment.Locator.URL, -1); e != nil {
				return fmt.Errorf("failed to decrement count for %s: %w", comment.Locator, e)
			}
		}

		// set deleted status and clear fields
		comment.SetDeleted(mode)

		if e = b.save(postBkt, commentID, comment); e != nil {
			return fmt.Errorf("can't save deleted comment for key %s from bucket %s: %w", commentID, locator.URL, e)
		}

		return nil
	})
}

// deleteAll removes all top-level buckets for given siteID
func (b *BoltDB) deleteAll(bdb *bolt.DB, siteID string) error {
	// delete all buckets except blocked users
	toDelete := []string{postsBucketName, lastBucketName, userBucketName, userDetailsBucketName, infoBucketName}

	// delete top-level buckets
	err := bdb.Update(func(tx *bolt.Tx) error {
		for _, bktName := range toDelete {
			if e := tx.DeleteBucket([]byte(bktName)); e != nil {
				return fmt.Errorf("failed to delete top level bucket %s: %w", bktName, e)
			}
			if _, e := tx.CreateBucketIfNotExists([]byte(bktName)); e != nil {
				return fmt.Errorf("failed to create top level bucket %s: %w", bktName, e)
			}
		}
		return nil
	})

	if err != nil {
		return fmt.Errorf("failed to delete top level buckets from site %s: %w", siteID, err)
	}
	return nil
}

// deleteUser removes all comments and details for given user. Everything will be market as deleted
// and user name and userID will be changed to "deleted". Also removes from last and from user buckets.
func (b *BoltDB) deleteUser(bdb *bolt.DB, userID string, mode store.DeleteMode) error {
	type commentInfo struct {
		locator   store.Locator
		commentID string
	}

	// collect all user's comments in one pass over the posts
	comments := []commentInfo{}
	err := bdb.View(func(tx *bolt.Tx) error {
		postsBkt := tx.Bucket([]byte(postsBucketName))
		return postsBkt.ForEachBucket(func(postURL []byte) error {
			e := postsBkt.Bucket(postURL).ForEach(func(_, commentVal []byte) error {
				comment := store.Comment{}
				if err := json.Unmarshal(commentVal, &comment); err != nil {
					return fmt.Errorf("failed to unmarshal: %w", err)
				}
				if comment.User.ID == userID {
					comments = append(comments, commentInfo{locator: comment.Locator, commentID: comment.ID})
				}
				return nil
			})
			if e != nil {
				return fmt.Errorf("failed to collect list of comments for deletion from %s: %w", postURL, e)
			}
			return nil
		})
	})
	if err != nil {
		return err
	}

	log.Printf("[DEBUG] comments for removal=%d", len(comments))

	// delete collected comments
	for _, ci := range comments {
		if e := b.deleteComment(bdb, ci.locator, ci.commentID, mode); e != nil {
			return fmt.Errorf("failed to delete comment %+v: %w", ci, e)
		}
	}

	// delete the user's bucket in hard mode. A user who only logged in but never commented has
	// no per-user bucket, so tolerate ErrBucketNotFound; the top-level users bucket is created
	// by NewBoltDB and is always present.
	if mode == store.HardDelete {
		err = bdb.Update(func(tx *bolt.Tx) error {
			usersBkt := tx.Bucket([]byte(userBucketName))
			if e := usersBkt.DeleteBucket([]byte(userID)); e != nil && !errors.Is(e, berrors.ErrBucketNotFound) {
				return fmt.Errorf("failed to delete user bucket for %s: %w", userID, e)
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("can't delete user meta: %w", err)
		}
	}

	return b.deleteUserDetail(bdb, userID, AllUserDetails)
}

// getPostBucket return bucket with all comments for postURL
func (b *BoltDB) getPostBucket(tx *bolt.Tx, postURL string) (*bolt.Bucket, error) {
	postsBkt := tx.Bucket([]byte(postsBucketName))
	if postsBkt == nil {
		return nil, fmt.Errorf("no bucket %s", postsBucketName)
	}
	res := postsBkt.Bucket([]byte(postURL))
	if res == nil {
		return nil, fmt.Errorf("no bucket %s in store", postURL)
	}
	return res, nil
}

// makePostBucket create new bucket for postURL as a key. This bucket holds all comments for the post.
func (b *BoltDB) makePostBucket(tx *bolt.Tx, postURL string) (*bolt.Bucket, error) {
	postsBkt := tx.Bucket([]byte(postsBucketName))
	if postsBkt == nil {
		return nil, fmt.Errorf("no bucket %s", postsBucketName)
	}
	res, err := postsBkt.CreateBucketIfNotExists([]byte(postURL))
	if err != nil {
		return nil, fmt.Errorf("no bucket %s in store: %w", postURL, err)
	}
	return res, nil
}

func (b *BoltDB) getUserBucket(tx *bolt.Tx, userID string) (*bolt.Bucket, error) {
	usersBkt := tx.Bucket([]byte(userBucketName))
	userIDBkt, e := usersBkt.CreateBucketIfNotExists([]byte(userID)) // get bucket for userID
	if e != nil {
		return nil, fmt.Errorf("can't get bucket %s: %w", userID, e)
	}
	return userIDBkt, nil
}

// save marshaled value to key for bucket. Should run in update tx
func (b *BoltDB) save(bkt *bolt.Bucket, key string, value any) (err error) {
	if value == nil {
		return fmt.Errorf("can't save nil value for %s", key)
	}
	jdata, jerr := json.Marshal(value)
	if jerr != nil {
		return fmt.Errorf("can't marshal comment: %w", jerr)
	}
	if err = bkt.Put([]byte(key), jdata); err != nil {
		return fmt.Errorf("failed to save key %s: %w", key, err)
	}
	return nil
}

// load and unmarshal json value by key from bucket. Should run in view tx
func (b *BoltDB) load(bkt *bolt.Bucket, key string, res any) error {
	value := bkt.Get([]byte(key))
	if value == nil {
		return fmt.Errorf("no value for %s", key)
	}

	if err := json.Unmarshal(value, &res); err != nil {
		return fmt.Errorf("failed to unmarshal: %w", err)
	}
	return nil
}

// count adds val to counts key postURL. val can be negative to subtract. if val 0 can be used as accessor
// it uses separate counts bucket because boltdb Stat call is very slow
func (b *BoltDB) count(tx *bolt.Tx, postURL string, val int) (int, error) {
	infoBkt := tx.Bucket([]byte(infoBucketName))

	info := store.PostInfo{}
	if err := b.load(infoBkt, postURL, &info); err != nil {
		info = store.PostInfo{}
	}
	if val == 0 { // get current count, don't update
		return info.Count, nil
	}
	info.Count += val

	return info.Count, b.save(infoBkt, postURL, &info)
}

func (b *BoltDB) setInfo(tx *bolt.Tx, comment store.Comment) (store.PostInfo, error) {
	infoBkt := tx.Bucket([]byte(infoBucketName))
	info := store.PostInfo{}
	if err := b.load(infoBkt, comment.Locator.URL, &info); err != nil {
		info = store.PostInfo{URL: comment.Locator.URL}
	}
	// imports and backup restores create comments out of time order, and may create deleted ones;
	// a deleted comment is not counted, the same as after a delete, and still sets the first and last time.
	// A held comment never published sets neither, as it would tell readers when it was posted; its approval
	// does, see showTimes. One published before, Released, as a restore brings back, sets them
	if !comment.Deleted && !comment.PendingApproval {
		info.Count++
	}
	if !comment.PendingApproval || comment.Released {
		info.MoveTimes(comment.Timestamp)
	}
	err := b.save(infoBkt, comment.Locator.URL, &info)
	return info, err
}

// showTimes moves the first and last times of the comment's post to take in the comment, made visible
func (b *BoltDB) showTimes(tx *bolt.Tx, comment store.Comment) error {
	infoBkt := tx.Bucket([]byte(infoBucketName))
	info := store.PostInfo{URL: comment.Locator.URL}
	if err := b.load(infoBkt, comment.Locator.URL, &info); err != nil {
		info = store.PostInfo{URL: comment.Locator.URL}
	}
	info.MoveTimes(comment.Timestamp)
	return b.save(infoBkt, comment.Locator.URL, &info)
}

func (b *BoltDB) db(siteID string) (*bolt.DB, error) {
	if res, ok := b.dbs[siteID]; ok {
		return res, nil
	}
	return nil, fmt.Errorf("site %q %w", siteID, ErrSiteNotFound)
}

// view runs fn in a read-only transaction on the site's db
func (b *BoltDB) view(siteID string, fn func(tx *bolt.Tx) error) error {
	bdb, err := b.db(siteID)
	if err != nil {
		return err
	}
	return bdb.View(fn)
}

// update runs fn in a read-write transaction on the site's db
func (b *BoltDB) update(siteID string, fn func(tx *bolt.Tx) error) error {
	bdb, err := b.db(siteID)
	if err != nil {
		return err
	}
	return bdb.Update(fn)
}

// putRef stores ref in an index bucket, "last" or a user's, under the comment's timestamp. Comments sharing a
// timestamp, as imported ones with one-second resolution do, would overwrite each other's entry, so a key already
// taken moves forward a nanosecond at a time until it is free. The key stays a timestamp in
// the format every version writes and reads, and the entries keep their order by time.
func (b *BoltDB) putRef(bkt *bolt.Bucket, ts time.Time, ref []byte) error {
	key := []byte(ts.Format(tsNano))
	for bkt.Get(key) != nil {
		ts = ts.Add(time.Nanosecond)
		key = []byte(ts.Format(tsNano))
	}
	return bkt.Put(key, ref)
}

// makeRef creates reference combining url and comment id
func (b *BoltDB) makeRef(comment store.Comment) []byte {
	return fmt.Appendf(nil, "%s!!%s", comment.Locator.URL, comment.ID)
}

// parseRef gets parts of reference made by makeRef. It splits at the last separator: the url comes from the
// page and may contain "!!" or end with "!", while the comment id comes last. That is right for an id that
// neither contains "!!" nor starts with "!", as every id the server and the importers make is; a url ending
// with "!" and an id starting with "!" give the same reference as the url without it and the id with one more.
func (b *BoltDB) parseRef(val []byte) (url, id string, err error) {
	ref := string(val)
	idx := strings.LastIndex(ref, "!!")
	if idx < 0 {
		return "", "", fmt.Errorf("invalid reference value %s", ref)
	}
	return ref[:idx], ref[idx+len("!!"):], nil
}
