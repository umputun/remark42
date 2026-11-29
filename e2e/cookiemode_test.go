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
// remark42-https-cookie runs with the default, header delivery off. Both give a widget framed by
// another site its embedded pair, and the cookies are what keep it signed in, so the session has
// to behave alike in the two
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
// AUTH_SEND_JWT_HEADER on and off. Before the backend issued a framed widget its own cookies with
// the flag off, the reload signed that reader out: the blocking browser drops the ordinary cookies,
// and nothing else carried the session.
//
// With the flag off the token never reaches script: no response carries X-JWT, and the embedded
// JWT is HttpOnly. The embedded XSRF cookie is readable, since the widget sends its value back in
// X-XSRF-TOKEN, and posting a comment proves that check passes from the frame.
//
// The instance with the flag off issues 15-second tokens, so the case also outlives one and posts,
// which renews the session in the embedded pair. Renewal in header mode is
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
			jwtCookie := assertEmbeddedPair(t, page, mode.api)
			assert.Equal(t, mode.header, sawHeader.Load(),
				"X-JWT seen on a response, with the instance's header delivery set to %t", mode.header)

			frame = reload(t, page)
			assertSignedIn(t, page, frame)

			if !mode.header {
				// outlive the token, then post: the widget holds no token of its own here, so the
				// request carries the expired one in the embedded cookie, and the backend has to
				// renew it there and accept the X-XSRF-TOKEN the frame read from the embedded pair
				waitUntil(time.Now().Add(tokenLifetime(t, jwtCookie.Value) + time.Second))
				text := "posted from a frame after the token expired " + runID
				postComment(t, frame, text)
				renewed := assertEmbeddedPair(t, page, mode.api)
				assert.NotEqual(t, jwtCookie.Value, renewed.Value, "the expired token was not renewed in the embedded cookie")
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
// is not framed by another host, in both modes: it is signed in by the ordinary pair alone, keeps
// the session across a reload, and signs out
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
			assert.False(t, slices.ContainsFunc(cookies, func(c playwright.Cookie) bool { return c.Name == embeddedJWT }),
				"a first-party page was given the embedded pair")

			frame = reload(t, page)
			assertSignedIn(t, page, frame)
			signOutAndReload(t, page, frame, mode.api)
		})
	}
}

// the embedded pair, the cookies of a widget framed by another host that does not see remark42's own
const (
	embeddedJWT  = "__Host-JWT-EMBEDDED"
	embeddedXSRF = "__Host-XSRF-TOKEN-EMBEDDED"
)

// assertEmbeddedPair finds the embedded pair the instance set, checks both are partitioned, the JWT
// is out of script's reach and the XSRF id is not, and returns the JWT
func assertEmbeddedPair(t *testing.T, page playwright.Page, api string) playwright.Cookie {
	t.Helper()

	cookies, err := page.Context().Cookies(api)
	require.NoError(t, err)
	find := func(name string) playwright.Cookie {
		i := slices.IndexFunc(cookies, func(c playwright.Cookie) bool { return c.Name == name && c.PartitionKey != nil })
		require.GreaterOrEqual(t, i, 0, "no partitioned %s cookie: the instance at %s did not give the framed "+
			"widget a session it can keep. stored: %v", name, api, cookieNames(cookies))
		return cookies[i]
	}
	jwtCookie, xsrf := find(embeddedJWT), find(embeddedXSRF)
	assert.True(t, jwtCookie.HttpOnly, "the embedded JWT is readable from script")
	assert.False(t, xsrf.HttpOnly, "the embedded XSRF cookie is HttpOnly, so the widget cannot send it back")
	assert.True(t, jwtCookie.Secure && xsrf.Secure, "a partitioned cookie has to be Secure")
	return jwtCookie
}

// hasEmbeddedJWT reports whether the browser holds an embedded JWT for api
func hasEmbeddedJWT(t *testing.T, page playwright.Page, api string) bool {
	t.Helper()
	cookies, err := page.Context().Cookies(api)
	require.NoError(t, err)
	return slices.ContainsFunc(cookies, func(c playwright.Cookie) bool { return c.Name == embeddedJWT })
}

// signOutAndReload signs out from the widget, checks no JWT is left for the instance under either
// name, and that a reload finds the reader signed out
func signOutAndReload(t *testing.T, page playwright.Page, frame playwright.FrameLocator, api string) {
	t.Helper()

	pauseForAuthLimit()
	require.NoError(t, frame.Locator(`[title="Sign out"]`).Click())
	waitHidden(t, frame.Locator(`[title="Sign out"]`), "the widget still offers sign-out after signing out")
	eventually(t, waitTimeout, "a JWT cookie outlived the sign-out", func() bool {
		cookies, err := page.Context().Cookies(api)
		return err == nil && !slices.ContainsFunc(cookies, func(c playwright.Cookie) bool { return c.Name == "JWT" || c.Name == embeddedJWT })
	})

	frame = reload(t, page)
	waitVisible(t, frame.Locator(".auth-button"))
	n, err := frame.Locator(`[title="Sign out"]`).Count()
	require.NoError(t, err)
	assert.Zero(t, n, "the reader is signed in again after a reload")
}

// partitioningWithThirdPartyCookies launches a Chromium that keeps partitioned cookies under their
// partition key and still takes ordinary third-party cookies, which is Chrome's own default for a
// reader. Playwright's default arguments disable partitioning, and a partitioned cookie is then
// filed as the shared one, so the case below would have nothing to tell apart
func partitioningWithThirdPartyCookies(t *testing.T) playwright.Browser {
	t.Helper()

	b, err := pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{
		Headless:          new(os.Getenv("E2E_HEADLESS") != "false"),
		IgnoreDefaultArgs: []string{playwrightDisabledFeatures},
		Args:              []string{withPartitioningEnabled(t), hostResolverRules()},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })
	return b
}

// assertThirdPartyCookiesWithPartitions proves, from inside the widget frame, that the browser
// stores an ordinary third-party cookie and a partitioned one apart: both survive, and the
// partitioned one carries the embedding site as its key. Without the first the shared session does
// not exist here; without the second the frame's copy is the shared cookie itself
func assertThirdPartyCookiesWithPartitions(t *testing.T, page playwright.Page, api string) {
	t.Helper()

	raw, err := page.FrameLocator("#remark42 iframe").Locator("body").Evaluate(`() => {
		document.cookie = 'e2eshared=1; Path=/; Secure; SameSite=None';
		document.cookie = 'e2epartitioned=1; Path=/; Secure; SameSite=None; Partitioned';
		return document.cookie.split(';').map((c) => c.trim().split('=')[0]);
	}`, nil)
	require.NoError(t, err)
	names, ok := raw.([]any)
	require.True(t, ok, "expected a list of names from the frame, got %T", raw)
	require.Contains(t, names, "e2eshared", "the browser refused an ordinary third-party cookie, so there is no shared session to test")
	require.Contains(t, names, "e2epartitioned", "the browser refused a partitioned cookie")

	cookies, err := page.Context().Cookies(api)
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(cookies, func(c playwright.Cookie) bool {
		return c.Name == "e2epartitioned" && c.PartitionKey != nil
	}), "the partitioned cookie carries no partition key, so partitioning is off and the frame's copy "+
		"would be the shared cookie: see playwrightDisabledFeatures. stored: %v", cookieNames(cookies))
}

// sharedJWT is the reader's unpartitioned JWT for remark42-https-shared, nil when there is none
func sharedJWT(t *testing.T, page playwright.Page) *playwright.Cookie {
	t.Helper()

	cookies, err := page.Context().Cookies(httpsSharedURL)
	require.NoError(t, err)
	i := slices.IndexFunc(cookies, func(c playwright.Cookie) bool { return c.Name == "JWT" && c.PartitionKey == nil })
	if i < 0 {
		return nil
	}
	return &cookies[i]
}

// TestHTTPS_SignOutStaysOverAFramedRenewal covers a reader in a browser that still takes
// third-party cookies, on an instance with AUTH_SAME_SITE=none: a sign-in in site A's frame leaves
// the shared pair, which remark42's own page and every other site read, and A's embedded pair. The
// frame sees the shared session, so it is served from that one and its embedded pair is expired.
// Signing out on remark42's own page then signs the frame out too: once the token has expired, a
// reload of A's frame finds nothing to renew, and nothing writes the shared pair again, so
// remark42's own page stays signed out.
func TestHTTPS_SignOutStaysOverAFramedRenewal(t *testing.T) {
	t.Parallel()

	page := newPageOn(t, partitioningWithThirdPartyCookies(t))
	siteA := fmt.Sprintf("%s/post-https-shared.html?e2e=signout-%s", httpsHostSiteURL, runID)
	own := fmt.Sprintf("%s/web/?e2e=signout-own-%s", httpsSharedURL, runID)

	_, err := page.Goto(siteA)
	require.NoError(t, err)
	frame := widget(t, page)
	assertThirdPartyCookiesWithPartitions(t, page, httpsSharedURL)
	signInAnon(t, page, frame, anonName("signoutshared"))
	shared := sharedJWT(t, page)
	require.NotNil(t, shared, "a sign-in in the frame left no shared JWT, so there is nothing for this case to sign out of")
	frame = reload(t, page)
	assertSignedIn(t, page, frame)
	assert.False(t, hasEmbeddedJWT(t, page, httpsSharedURL), "the frame sees the shared session and kept an embedded pair beside it")

	// remark42's own page reads the shared pair, and signing out there expires it
	own1 := newPageInContextOf(t, page)
	ownFrame := openURL(t, own1, own)
	assertSignedIn(t, own1, ownFrame)
	pauseForAuthLimit()
	require.NoError(t, ownFrame.Locator(`[title="Sign out"]`).Click())
	waitHidden(t, ownFrame.Locator(`[title="Sign out"]`), "remark42's own page still offers sign-out after signing out")
	eventually(t, waitTimeout, "the sign-out left the shared JWT", func() bool { return sharedJWT(t, page) == nil })

	// A's frame, once the token would have needed renewing, has nothing left to renew
	waitUntil(time.Now().Add(tokenLifetime(t, shared.Value) + time.Second))
	frame = reload(t, page)
	waitVisible(t, frame.Locator(".auth-button"))
	assert.Nil(t, sharedJWT(t, page), "the frame on site A wrote the shared JWT again")
	assert.False(t, hasEmbeddedJWT(t, page, httpsSharedURL))

	ownFrame = reload(t, own1)
	waitVisible(t, ownFrame.Locator(".auth-button"))
	n, err := ownFrame.Locator(`[title="Sign out"]`).Count()
	require.NoError(t, err)
	assert.Zero(t, n, "remark42's own page is signed in again after a reload of a frame on another site")
}

// TestHTTPS_FramedRenewalFromTheSharedCookie is the session cross-site OAuth leaves where the browser
// sends the frame remark42's own cookies: signed in at the top level, so the reader holds the shared
// pair, and a frame on another site reads that pair. Once the token has expired, the frame renews
// the shared cookie, holds no embedded pair, and the reader stays signed in there, across a reload
// and a post
func TestHTTPS_FramedRenewalFromTheSharedCookie(t *testing.T) {
	t.Parallel()

	page := newPageOn(t, partitioningWithThirdPartyCookies(t))
	ownFrame := openURL(t, page, fmt.Sprintf("%s/web/?e2e=shared-own-%s", httpsSharedURL, runID))
	signInAnon(t, page, ownFrame, anonName("sharedrenew"))
	shared := sharedJWT(t, page)
	require.NotNil(t, shared, "a sign-in on remark42's own page left no shared JWT")

	siteA := newPageInContextOf(t, page)
	_, err := siteA.Goto(fmt.Sprintf("%s/post-https-shared.html?e2e=shared-%s", httpsHostSiteURL, runID))
	require.NoError(t, err)
	frame := widget(t, siteA)
	assertThirdPartyCookiesWithPartitions(t, siteA, httpsSharedURL)
	assertSignedIn(t, siteA, frame)

	waitUntil(time.Now().Add(tokenLifetime(t, shared.Value) + time.Second))
	frame = reload(t, siteA)
	assertSignedIn(t, siteA, frame)
	// the frame is served from the shared cookie it sees, so the renewal is written there
	renewed := sharedJWT(t, siteA)
	require.NotNil(t, renewed, "the renewal in the frame removed the shared JWT")
	assert.NotEqual(t, shared.Value, renewed.Value, "the shared JWT holds the expired token, not a renewed one")
	assert.False(t, hasEmbeddedJWT(t, siteA, httpsSharedURL), "a frame on the shared session was given an embedded pair")
	text := "posted from a frame on the shared session after the token expired " + runID
	postComment(t, frame, text)
	frame = reload(t, siteA)
	assertSignedIn(t, siteA, frame)
	waitVisible(t, comment(frame, text))
}

// TestHTTPS_FrameSignOutLeavesTheSitesOtherReader signs reader A in on remark42's own page and B in
// a frame on another site, in a Chromium that still takes third-party cookies, on the instance with
// AUTH_SAME_SITE at its default. The site's cookies are not sent to the frame there, so B gets the
// frame's own pair. Signing B out in the frame has to leave A signed in: the widget's script can
// write remark42's cookies from that frame, and clearing A's XSRF cookie there would leave A's JWT
// without it, so remark42's own page would read as signed out.
func TestHTTPS_FrameSignOutLeavesTheSitesOtherReader(t *testing.T) {
	t.Parallel()

	page := newPageOn(t, partitioningWithThirdPartyCookies(t))
	ownFrame := openURL(t, page, fmt.Sprintf("%s/web/?e2e=other-own-%s", httpsCookieURL, runID))
	readerA := anonName("sitereader")
	signInAnon(t, page, ownFrame, readerA)

	siteA := newPageInContextOf(t, page)
	_, err := siteA.Goto(fmt.Sprintf("%s/post-https-cookie.html?e2e=other-frame-%s", httpsHostSiteURL, runID))
	require.NoError(t, err)
	frame := widget(t, siteA)
	assertThirdPartyCookiesWithPartitions(t, siteA, httpsCookieURL)
	signInAnon(t, siteA, frame, anonName("framereader"))
	require.True(t, hasEmbeddedJWT(t, siteA, httpsCookieURL), "the frame was not given its own pair, so this case "+
		"tests nothing: the site's session is visible to it")

	pauseForAuthLimit()
	require.NoError(t, frame.Locator(`[title="Sign out"]`).Click())
	waitVisible(t, frame.Locator(".auth-button"))

	ownFrame = reload(t, page)
	assertSignedIn(t, page, ownFrame)
	name, err := ownFrame.Locator(`[title="Open your profile"]`).InnerText()
	require.NoError(t, err)
	assert.Contains(t, name, readerA, "remark42's own page lost reader A to a sign-out in a frame on another site")
}

// TestHTTPS_FailedFrameSignOutStaysOut signs a reader out in a frame on its own pair while the
// sign-out never reaches the server. The widget clears the pair's XSRF cookie itself, and the
// server serves the pair only with both of its cookies, so the frame stays signed out after a
// reload and the leftover JWT is expired
func TestHTTPS_FailedFrameSignOutStaysOut(t *testing.T) {
	t.Parallel()

	page := newPageOn(t, partitioningWithThirdPartyCookies(t))
	_, err := page.Goto(fmt.Sprintf("%s/post-https-cookie.html?e2e=failed-signout-%s", httpsHostSiteURL, runID))
	require.NoError(t, err)
	frame := widget(t, page)
	assertThirdPartyCookiesWithPartitions(t, page, httpsCookieURL)
	signInAnon(t, page, frame, anonName("failedsignout"))
	require.True(t, hasEmbeddedJWT(t, page, httpsCookieURL), "the frame was not given its own pair")

	// both attempts of the widget's sign-out fail on the network
	var aborted, abortFailed atomic.Int32
	require.NoError(t, page.Route("**/auth/logout**", func(r playwright.Route) {
		aborted.Add(1)
		if r.Abort() != nil {
			abortFailed.Add(1)
		}
	}))
	pauseForAuthLimit()
	require.NoError(t, frame.Locator(`[title="Sign out"]`).Click())
	waitVisible(t, frame.Locator(".auth-button"))
	require.NoError(t, page.Unroute("**/auth/logout**"))
	// the panel shows the reader signed out only once both attempts are over; a sign-out that got
	// through would make the rest of this case about nothing
	require.EqualValues(t, 2, aborted.Load(), "the sign-out was not sent twice and stopped on the way each time")
	require.Zero(t, abortFailed.Load(), "a sign-out request could not be stopped, so it may have reached the server")

	frame = reload(t, page)
	waitVisible(t, frame.Locator(".auth-button"))
	n, err := frame.Locator(`[title="Sign out"]`).Count()
	require.NoError(t, err)
	assert.Zero(t, n, "the frame is signed in again after a sign-out that never reached the server")
	eventually(t, waitTimeout, "the leftover embedded JWT was not expired", func() bool {
		return !hasEmbeddedJWT(t, page, httpsCookieURL)
	})
}

// newPageInContextOf opens another page in the context of page, so the two share one cookie jar
// the way two tabs of a reader's browser do
func newPageInContextOf(t *testing.T, page playwright.Page) playwright.Page {
	t.Helper()

	p, err := page.Context().NewPage()
	require.NoError(t, err)
	t.Cleanup(func() { _ = p.Close() })
	monitorPage(t, p)
	return p
}
