package migrator

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/umputun/remark42/backend/app/safehttp"
)

const (
	commentoPhotoPause        = 100 * time.Millisecond // between photo requests
	commentoPhotoTimeout      = 10 * time.Second       // for one photo, its redirects and its body included
	commentoPhotoMaxRedirects = 3
	commentoPhotoMaxSize      = 2 << 20 // ample for an avatar, which the avatar proxy resizes anyway
)

// commentoAvatars fetches the photos of commento commenters and stores them with an AvatarSaver.
// The addresses come from the uploaded export and point to any host, so they are requested through
// safehttp, which refuses private and reserved addresses when connecting and at every redirect.
type commentoAvatars struct {
	avatarFetcher
	transport http.RoundTripper // safehttp.Transport() when nil
	timeout   time.Duration
}

func newCommentoAvatars(saver AvatarSaver) *commentoAvatars {
	return &commentoAvatars{source: "commento", saver: saver, pause: commentoPhotoPause, sleep: time.Sleep,
		timeout: commentoPhotoTimeout}
}

// fetch stores the given photos and returns their remark42 avatar URLs by user id
func (a *commentoAvatars) fetch(photos []avatarJob) map[string]string {
	transport := a.transport
	if transport == nil {
		transport = safehttp.Transport()
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   a.timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("%w: to a %q address", errRedirectRefused, req.URL.Scheme)
			}
			if len(via) > commentoPhotoMaxRedirects {
				return fmt.Errorf("%w: more than %d redirects", errRedirectRefused, commentoPhotoMaxRedirects)
			}
			req.Header.Del("Referer") // the address redirected from may carry a token of a signed link
			return nil
		},
	}
	defer client.CloseIdleConnections()
	return a.avatarFetcher.fetch(photos, func(photoURL string) ([]byte, error) { return getPhoto(client, photoURL) })
}

// getPhoto requests a photo, checking the status before it reads the body
func getPhoto(client *http.Client, photoURL string) ([]byte, error) {
	resp, err := client.Get(photoURL) //nolint:noctx // the import runs without a request context
	if err != nil {
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err // the error of a request quotes its url, which may carry a token of a signed link
		}
		if photoUnanswered(err) {
			return nil, fmt.Errorf("%w: %w", errAvatarUnanswered, err)
		}
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // nothing to do about a failed close of a response read to its limit
	switch {
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return nil, fmt.Errorf("%w: status %s", errAvatarUnanswered, resp.Status)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("status %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, commentoPhotoMaxSize+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: %w", errAvatarUnanswered, err)
	case len(body) > commentoPhotoMaxSize:
		return nil, fmt.Errorf("photo larger than %d bytes", commentoPhotoMaxSize)
	}
	return body, nil
}

// photoUnanswered tells a request that got no answer from one refused for its address or its redirects,
// or for a host name that does not exist, which are answers about that photo alone
func photoUnanswered(err error) bool {
	if errors.Is(err, safehttp.ErrPrivateAddress) || errors.Is(err, errRedirectRefused) {
		return false
	}
	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok && dnsErr.IsNotFound {
		return false
	}
	return true
}

// photoHost returns the host of a photo address for the log, where the rest of it has no place
func photoHost(photo string) string {
	if u, err := url.Parse(photo); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "an address without a host"
}
