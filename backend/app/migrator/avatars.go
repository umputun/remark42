package migrator

import (
	"bytes"
	"errors"
	"time"

	log "github.com/go-pkgz/lgr"
)

// avatarMaxFailures is how many avatar requests in a row may get no answer before the rest of the users go without
const avatarMaxFailures = 5

// errAvatarUnanswered is an avatar request that got no answer: a network failure, a timeout, a server error or
// throttling. Several of them in a row suggest the server can't reach the avatar hosts at all.
var errAvatarUnanswered = errors.New("no answer")

// avatarJob is the avatar of a user to fetch from url. name stands for the user in the log, where the url, which
// may carry a token of a signed link, has no place.
type avatarJob struct {
	userID, url, name string
}

// avatarFetcher fetches the avatars of an import one by one and stores them with an AvatarSaver
type avatarFetcher struct {
	source string // named in the log
	saver  AvatarSaver
	pause  time.Duration // between requests
	sleep  func(time.Duration)
}

// fetch stores the avatars get returns for jobs and returns their remark42 avatar URLs by user id. get returns
// nil without an error for a user without an avatar. A user whose avatar could not be fetched, or is not an
// image, is left out of the result. After avatarMaxFailures requests in a row without an answer, the rest of
// the users go without.
func (a *avatarFetcher) fetch(jobs []avatarJob, get func(url string) ([]byte, error)) map[string]string {
	res := map[string]string{}
	failures := 0
	for i, job := range jobs {
		if failures >= avatarMaxFailures {
			log.Printf("[WARN] %s avatars unavailable, %d stored, %d users imported without avatars", a.source, len(res), len(jobs)-i)
			break
		}
		if i > 0 {
			a.sleep(a.pause)
		}
		body, err := get(job.url)
		if errors.Is(err, errAvatarUnanswered) {
			failures++
			log.Printf("[WARN] can't get %s avatar of %s, %v", a.source, job.name, err)
			continue
		}
		failures = 0
		if err == nil && body != nil {
			var avatarURL string
			if avatarURL, err = a.saver.PutContent(job.userID, bytes.NewReader(body)); err == nil && avatarURL != "" {
				res[job.userID] = avatarURL
			}
		}
		if err != nil {
			log.Printf("[DEBUG] no %s avatar for %s, %v", a.source, job.name, err)
		}
		if (i+1)%100 == 0 {
			log.Printf("[INFO] processed %s avatars of %d of %d users", a.source, i+1, len(jobs))
		}
	}
	log.Printf("[INFO] stored %s avatars of %d of %d users", a.source, len(res), len(jobs))
	return res
}
