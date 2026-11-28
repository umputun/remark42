//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// the two TLS instances: remark42-https sends the token in the X-JWT header as well, and
// remark42-https-cookie runs with the default, header delivery off. A widget framed by another
// site asks both for partitioned cookies, and the cookies are what keep it signed in, so the
// session has to behave alike in the two
var headerModes = []struct {
	name     string
	api      string // the instance as the browser reaches it
	hostPage string // the cross-site page embedding it
	header   bool   // the instance also sends the token in X-JWT
}{
	{name: "header mode on", api: httpsURL, hostPage: "/post-https.html", header: true},
	{name: "header mode off", api: httpsCookieURL, hostPage: "/post-https-cookie.html", header: false},
}

// TestHTTPS_FramedSessionInEitherHeaderMode signs a reader in inside a frame on another site, in a
// Chromium that refuses ordinary third-party cookies, reloads, and signs out, with
// AUTH_SEND_JWT_HEADER on and off. Before the backend issued the partitioned pair with the flag
// off, the reload signed that reader out: the blocking browser drops the ordinary cookies, and
// nothing else carried the session.
//
// With the flag off the token never reaches script: no response carries X-JWT, and the partitioned
// JWT is HttpOnly. The partitioned XSRF-TOKEN is readable, since the widget sends its value back in
// X-XSRF-TOKEN, and posting a comment proves that check passes from the frame.
//
// The instance with the flag off issues 15-second tokens, so the case also outlives one and posts,
// which renews the session from the partitioned cookie. Renewal in header mode is
// TestAuth_HeaderSessionOutlivesItsToken.
func TestHTTPS_FramedSessionInEitherHeaderMode(t *testing.T) {
	t.Parallel()

	blocking, err := pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{
		Headless:          new(os.Getenv("E2E_HEADLESS") != "false"),
		IgnoreDefaultArgs: []string{playwrightDisabledFeatures},
		Args: []string{
			withPartitioningEnabled(t),
			"--test-third-party-cookie-phaseout",
			hostResolverRules(),
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = blocking.Close() })

	for _, mode := range headerModes {
		t.Run(mode.name, func(t *testing.T) {
			page := newPageOn(t, blocking)
			var sawHeader atomic.Bool
			page.OnResponse(func(r playwright.Response) {
				if v, herr := r.HeaderValue("x-jwt"); herr == nil && v != "" {
					sawHeader.Store(true)
				}
			})

			_, err := page.Goto(fmt.Sprintf("%s%s?e2e=framed-%t-%s", httpsHostSiteURL, mode.hostPage, mode.header, runID))
			require.NoError(t, err)
			frame := widget(t, page)
			assertPartitioningEnforced(t, page)

			signInAnon(t, page, frame, anonName("framedmode"))
			jwtCookie := assertPartitionedPair(t, page, mode.api)
			assert.Equal(t, mode.header, sawHeader.Load(),
				"X-JWT seen on a response, with the instance's header delivery set to %t", mode.header)

			frame = reload(t, page)
			assertSignedIn(t, page, frame)

			if !mode.header {
				// outlive the token, then post: the widget holds no token of its own here, so the
				// request carries the expired one in the partitioned cookie, and the backend has to
				// renew it there and accept the X-XSRF-TOKEN the frame read from the partitioned pair
				waitUntil(time.Now().Add(tokenLifetime(t, jwtCookie.Value) + time.Second))
				text := "posted from a frame after the token expired " + runID
				postComment(t, frame, text)
				renewed := assertPartitionedPair(t, page, mode.api)
				assert.NotEqual(t, jwtCookie.Value, renewed.Value, "the expired token was not renewed in the partitioned cookie")
				assert.False(t, sawHeader.Load(), "the renewal sent the token in X-JWT with header delivery off")

				frame = reload(t, page)
				assertSignedIn(t, page, frame)
				waitVisible(t, comment(frame, text))
			}

			signOutAndReload(t, page, frame, mode.api)
		})
	}
}

// TestHTTPS_FirstPartySessionInEitherHeaderMode is the same reader on remark42's own page, which
// asks for no partitioned cookies, in both modes: it is signed in by the ordinary pair, keeps the
// session across a reload, and signs out
func TestHTTPS_FirstPartySessionInEitherHeaderMode(t *testing.T) {
	t.Parallel()

	for _, mode := range headerModes {
		t.Run(mode.name, func(t *testing.T) {
			page := newPage(t)
			frame := openURL(t, page, fmt.Sprintf("%s/web/?e2e=own-%t-%s", mode.api, mode.header, runID))

			signInAnon(t, page, frame, anonName("ownmode"))
			cookies, err := page.Context().Cookies(mode.api)
			require.NoError(t, err)
			for _, name := range []string{"JWT", "XSRF-TOKEN"} {
				require.True(t, slices.ContainsFunc(cookies, func(c playwright.Cookie) bool {
					return c.Name == name && c.PartitionKey == nil
				}), "no ordinary %s cookie after a first-party sign-in: %v", name, cookieNames(cookies))
				assert.False(t, slices.ContainsFunc(cookies, func(c playwright.Cookie) bool {
					return c.Name == name && c.PartitionKey != nil
				}), "a first-party page was given a partitioned %s", name)
			}

			frame = reload(t, page)
			assertSignedIn(t, page, frame)
			signOutAndReload(t, page, frame, mode.api)
		})
	}
}

// assertPartitionedPair finds the partitioned JWT and XSRF-TOKEN the instance set, checks the JWT
// is out of script's reach and the XSRF id is not, and returns the JWT
func assertPartitionedPair(t *testing.T, page playwright.Page, api string) playwright.Cookie {
	t.Helper()

	cookies, err := page.Context().Cookies(api)
	require.NoError(t, err)
	find := func(name string) playwright.Cookie {
		i := slices.IndexFunc(cookies, func(c playwright.Cookie) bool { return c.Name == name && c.PartitionKey != nil })
		require.GreaterOrEqual(t, i, 0, "no partitioned %s cookie: the instance at %s did not give the framed "+
			"widget a session it can keep. stored: %v", name, api, cookieNames(cookies))
		return cookies[i]
	}
	jwtCookie, xsrf := find("JWT"), find("XSRF-TOKEN")
	assert.True(t, jwtCookie.HttpOnly, "the partitioned JWT is readable from script")
	assert.False(t, xsrf.HttpOnly, "the partitioned XSRF-TOKEN is HttpOnly, so the widget cannot send it back")
	assert.True(t, jwtCookie.Secure && xsrf.Secure, "a partitioned cookie has to be Secure")
	return jwtCookie
}

// signOutAndReload signs out from the widget, checks no JWT is left for the instance in either
// form, and that a reload finds the reader signed out
func signOutAndReload(t *testing.T, page playwright.Page, frame playwright.FrameLocator, api string) {
	t.Helper()

	pauseForAuthLimit()
	require.NoError(t, frame.Locator(`[title="Sign out"]`).Click())
	waitHidden(t, frame.Locator(`[title="Sign out"]`), "the widget still offers sign-out after signing out")
	eventually(t, waitTimeout, "a JWT cookie outlived the sign-out", func() bool {
		cookies, err := page.Context().Cookies(api)
		return err == nil && !slices.ContainsFunc(cookies, func(c playwright.Cookie) bool { return c.Name == "JWT" })
	})

	frame = reload(t, page)
	waitVisible(t, frame.Locator(".auth-button"))
	n, err := frame.Locator(`[title="Sign out"]`).Count()
	require.NoError(t, err)
	assert.Zero(t, n, "the reader is signed in again after a reload")
}
