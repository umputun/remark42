package cmd

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/token"
	log "github.com/go-pkgz/lgr"

	"github.com/umputun/remark42/backend/app/safehttp"
)

// customAvatarTimeout is the longest a picture of a custom OAuth2 provider's user has to arrive in. The
// auth routes answer within five seconds, and the sign-in has the token and the user info to get too
const customAvatarTimeout = 3 * time.Second

// customAvatarSaver stores the picture of a user signing in through the custom OAuth2 provider. The
// address of the picture comes from the provider's user info, where it can be whatever a user of
// that provider has set, so it is requested through safehttp, which refuses private and reserved
// addresses, at every redirect too, and without the provider's access token, which the client handed
// to Put adds to its requests. Of that client only the timeout is used, which the auth library sets from
// the time the sign-in has left. A picture that can't be fetched or is not an image is replaced by an
// identicon and the user is signed in all the same.
type customAvatarSaver struct {
	proxy     *avatar.Proxy
	transport http.RoundTripper // safehttp.Transport() when nil
}

// Put stores the picture of u and returns the address remark42 serves it from
func (a customAvatarSaver) Put(u token.User, client *http.Client) (avatarURL string, err error) {
	if u.Picture != "" {
		timeout := customAvatarTimeout
		if client != nil && client.Timeout > 0 {
			timeout = min(timeout, client.Timeout)
		}
		if avatarURL, err = a.fetch(u, timeout); err == nil {
			return avatarURL, nil
		}
		// a Gravatar address asks for 404 when the email has no picture there, which most emails have not
		if statusErr, ok := errors.AsType[pictureStatusError](err); ok && statusErr.code == http.StatusNotFound &&
			strings.HasPrefix(u.Picture, gravatarAvatarURL) {
			log.Printf("[DEBUG] no gravatar picture for %s, identicon is used", u.ID)
		} else {
			log.Printf("[WARN] can't store the picture of %s from %s, identicon is used: %v", u.ID, pictureHost(u.Picture), err)
		}
		u.Picture = ""
	}
	return a.proxy.Put(u, nil) // no picture, so nothing is requested and no client is needed
}

// fetch requests the picture of u and hands it to the avatar proxy, which limits its size, checks
// that it is an image and stores it
func (a customAvatarSaver) fetch(u token.User, timeout time.Duration) (avatarURL string, err error) {
	transport := a.transport
	if transport == nil {
		transport = safehttp.Transport()
	}
	client := http.Client{Timeout: timeout, Transport: transport}
	defer client.CloseIdleConnections()

	resp, err := client.Get(u.Picture) //nolint:gosec // the transport refuses private and reserved addresses
	if err != nil {
		// the error of a request quotes its url, which may carry a token of a signed link
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}
		return "", fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // nothing to do about a failed close of a response read to its limit
	if resp.StatusCode != http.StatusOK {
		return "", pictureStatusError{code: resp.StatusCode, status: resp.Status}
	}
	return a.proxy.PutContent(u.ID, resp.Body)
}

// pictureStatusError is the answer to a request for a picture with a status other than 200
type pictureStatusError struct {
	code   int
	status string
}

func (e pictureStatusError) Error() string { return "status " + e.status }

// pictureHost returns the host of a picture address for the log, where the rest of it has no place
func pictureHost(picture string) string {
	if u, err := url.Parse(picture); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "an address without a host"
}
