package migrator

import (
	"crypto/md5" //nolint:gosec // the hash Gravatar looks pictures up by, not for security
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/umputun/remark42/backend/app/safehttp"
)

const (
	gravatarAvatarURL     = "https://www.gravatar.com/avatar/"
	gravatarPause         = 100 * time.Millisecond // between requests to Gravatar
	gravatarTimeout       = 10 * time.Second       // for one picture, its redirects and its body included
	gravatarMaxRedirects  = 3
	gravatarAvatarOptions = "?d=404&s=80" // 404 for an address without a picture instead of the default image
)

// gravatarAvatars fetches the Gravatar pictures of commenters by their email and stores them with an
// AvatarSaver. The address is the one the sign-in uses for a Gravatar picture: the md5 of the trimmed,
// lower-cased email.
type gravatarAvatars struct {
	avatarFetcher
	transport http.RoundTripper // safehttp.Transport() when nil
	baseURL   string
	timeout   time.Duration
}

// gravatarJob is the email of a user, whose Gravatar picture is fetched and stored under key
type gravatarJob struct {
	key, userID, email string
}

func newGravatarAvatars(saver AvatarSaver) *gravatarAvatars {
	return &gravatarAvatars{avatarFetcher: avatarFetcher{source: "gravatar", saver: saver, pause: gravatarPause, sleep: time.Sleep},
		baseURL: gravatarAvatarURL, timeout: gravatarTimeout}
}

// fetch stores the Gravatar pictures of the given users and returns their remark42 avatar URLs by key.
// A user whose email has no Gravatar picture gets none. The log names the user id, never the email or its hash.
//
// Every request goes to one host, so a host name that does not resolve, or resolves to an address
// safehttp refuses, as a DNS sinkhole's 0.0.0.0 does, is the host being unreachable, not an answer about
// one picture: it counts towards the failures that stop the fetching.
func (a *gravatarAvatars) fetch(users []gravatarJob) map[string]string {
	transport := a.transport
	if transport == nil {
		transport = safehttp.Transport()
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   a.timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" && req.URL.Scheme != "http" {
				return fmt.Errorf("%w: to a %q address", errRedirectRefused, req.URL.Scheme)
			}
			if len(via) > gravatarMaxRedirects {
				return fmt.Errorf("%w: more than %d redirects", errRedirectRefused, gravatarMaxRedirects)
			}
			return nil
		},
	}
	defer client.CloseIdleConnections()
	jobs := make([]avatarJob, 0, len(users))
	for _, u := range users {
		jobs = append(jobs, avatarJob{userID: u.key, url: a.baseURL + gravatarHash(u.email) + gravatarAvatarOptions, name: u.userID})
	}
	return a.avatarFetcher.fetch(jobs, func(pictureURL string) ([]byte, error) {
		body, err := getPhoto(client, pictureURL)
		if err != nil && !errors.Is(err, errAvatarUnanswered) && gravatarUnreachable(err) {
			err = fmt.Errorf("%w: %w", errAvatarUnanswered, err)
		}
		return body, err
	})
}

// gravatarUnreachable tells an error that stands for Gravatar's host being out of reach, see fetch
func gravatarUnreachable(err error) bool {
	_, dns := errors.AsType[*net.DNSError](err)
	return dns || errors.Is(err, safehttp.ErrPrivateAddress) || errors.Is(err, errRedirectRefused)
}

// gravatarHash returns the hash Gravatar finds the picture of email by
func gravatarHash(email string) string {
	return fmt.Sprintf("%x", md5.Sum([]byte(strings.ToLower(strings.TrimSpace(email))))) //nolint:gosec // as Gravatar does
}
