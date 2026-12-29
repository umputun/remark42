//go:build e2e

package e2e

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// signInDev completes the dev oauth2 flow, which opens a popup on the provider's own origin
func signInDev(t *testing.T, page playwright.Page, frame playwright.FrameLocator) {
	t.Helper()

	pauseForAuthLimit()
	require.NoError(t, frame.Locator(".auth-button").Click())
	popup, err := page.ExpectPopup(func() error {
		return frame.Locator(".oauth-button").First().Click()
	})
	require.NoError(t, err)

	// Opening the provider and completing its callback are separate /auth/ requests. The initial
	// status probe may still occupy the other token in this reader's bucket.
	pauseForAuthLimit()
	require.NoError(t, popup.Locator("text=Authorize").Click())

	// the popup closes itself through the ?selfClose stub. while an oauth sign-in is pending
	// the widget listens for visibilitychange and window focus, so hand focus back to the
	// frame to make it re-read auth state
	pauseForAuthLimit()
	require.NoError(t, page.Locator("#remark42 iframe").Press("Tab"))
	assertSignedIn(t, page, frame)
}

// signInAnon signs in through the anonymous provider, an in-frame form with no popup. it takes
// the page because assertSignedIn may have to nudge it, see there
func signInAnon(t *testing.T, page playwright.Page, frame playwright.FrameLocator, username string) {
	t.Helper()

	pauseForAuthLimit()
	require.NoError(t, frame.Locator(".auth-button").Click())
	waitVisible(t, frame.Locator(".auth-dropdown"))

	// the tabs only render when more than one form provider is enabled; with anonymous alone
	// the form shows it directly. the labels are translated, so match the radio
	tab := frame.Locator(`label[for="form-provider-anonymous"]`)
	if n, err := tab.Count(); err == nil && n > 0 {
		require.NoError(t, tab.Click())
	}
	require.NoError(t, frame.Locator(".auth-input-username").Fill(username))

	// wait for the request the submit is supposed to make, so a form the browser refuses to
	// submit fails here naming that, and not fifteen seconds later on a panel that was never
	// going to change. the input is validated against a pattern, see anonName
	_, err := page.ExpectResponse("**/auth/anonymous/login**", func() error {
		return frame.Locator(".auth-submit").Click()
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "the anonymous form was never submitted, most likely because %q is not "+
		"a username it accepts", username)

	assertSignedIn(t, page, frame)
}

func TestAuth_DevProviderSignsIn(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)

	signInDev(t, page, frame)
	assertSignedIn(t, page, frame)
}

func TestAuth_AnonymousSignsIn(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)

	// a dot and a hyphen, which the form's pattern accepts only when the hyphen is escaped for
	// the v flag browsers compile it with
	signInAnon(t, page, frame, "anon.tester-1")
	assertSignedIn(t, page, frame)

	name, err := frame.Locator(`[title="Open your profile"]`).InnerText()
	require.NoError(t, err)
	assert.Contains(t, name, "anon.tester-1")
}

// TestAuth_PostsBesideTheSiteXSRFCookie posts as a reader whose browser lists another XSRF-TOKEN
// cookie ahead of remark42's. A site that sets one on its parent domain hands it to remark42 on a
// subdomain as well, and the older of the two comes first; sent alone, it fails every post with an
// xsrf mismatch while the reader still appears signed in. The suite's hosts are single names that
// cannot share a parent domain, so the cookie is set on the path of the widget's own document, which
// a browser lists ahead of the root path whatever their age
func TestAuth_PostsBesideTheSiteXSRFCookie(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)

	body := frame.Locator("body")
	_, err := body.Evaluate(`() => { document.cookie = 'XSRF-TOKEN=site-token; Path=/web'; }`, nil)
	require.NoError(t, err)
	signInAnon(t, page, frame, anonName("sitexsrf"))

	// the site's cookie has to be listed first, or the case passes without the defect it is about
	listed, err := body.Evaluate(`() => document.cookie.split('; ').filter((c) => c.startsWith('XSRF-TOKEN='))`, nil)
	require.NoError(t, err)
	values, ok := listed.([]any)
	require.True(t, ok, "unexpected shape from the page: %#v", listed)
	require.Len(t, values, 2, "both xsrf cookies are listed")
	require.Equal(t, "XSRF-TOKEN=site-token", values[0], "the site's cookie is listed first")

	postComment(t, frame, "posted beside a foreign xsrf cookie "+anonName("sitexsrf"))
}

// TestAuth_PostsBesideTheSiteJWTCookie posts with a JWT cookie of the site's own beside the reader's
// session. A site that keeps its session in a JWT cookie on its parent domain gives the widget on a
// subdomain two of them, and the server used to read only the first. Here the site's cookie has a longer
// path, which every browser lists first on the API requests, as a parent-domain cookie set earlier is
func TestAuth_PostsBesideTheSiteJWTCookie(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)

	body := frame.Locator("body")
	_, err := body.Evaluate(`() => { document.cookie = 'JWT=site-session; Path=/api'; }`, nil)
	require.NoError(t, err)
	cookies, err := page.Context().Cookies(baseURL + "/api/v1/")
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(cookies, func(c playwright.Cookie) bool {
		return c.Name == "JWT" && c.Value == "site-session" && c.Path == "/api"
	}), "the site's JWT cookie is set: %v", cookieNames(cookies))

	signInAnon(t, page, frame, anonName("sitejwt"))
	postComment(t, frame, "posted beside a foreign jwt cookie "+anonName("sitejwt"))
}

// TestAuth_NameFieldAppliesItsPattern checks the browser compiles the name field's pattern. A
// browser compiles it with the v flag, under which a bare hyphen in a class is a syntax error, and
// a pattern that does not compile is ignored: every name is then valid, and the ones the server
// refuses come back as a bare 403. jsdom compiles it differently, so only a browser can tell
func TestAuth_NameFieldAppliesItsPattern(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)

	require.NoError(t, frame.Locator(".auth-button").Click())
	waitVisible(t, frame.Locator(".auth-dropdown"))
	tab := frame.Locator(`label[for="form-provider-anonymous"]`)
	if n, err := tab.Count(); err == nil && n > 0 {
		require.NoError(t, tab.Click())
	}
	input := frame.Locator(".auth-input-username")

	cases := map[string]bool{
		"Ann-Marie O. Smith":             false,
		"abc\u00a0":                      false, // trimmed on submit
		strings.Repeat("\U00020BB7", 33): false, // 66 UTF-16 code units, 33 characters as the server counts them
		"Ева\u00a0Ли":                    true,
		"a*b":                            true,
		"ab ":                            true,
		"\U00020BB7田":                    true,
	}
	// typed key by key, so a length cap on the field would cut the name and show here
	for name, mismatch := range cases {
		require.NoError(t, input.Clear())
		require.NoError(t, input.PressSequentially(name))
		value, err := input.InputValue()
		require.NoError(t, err)
		assert.Equal(t, name, value, "the field kept only part of %q", name)
		got, err := input.Evaluate(`(el) => el.validity.patternMismatch`, nil)
		require.NoError(t, err)
		assert.Equal(t, mismatch, got, "patternMismatch for %q", name)
	}

	// the email tab takes no dot, since the name goes into a mail to an unconfirmed address
	require.NoError(t, frame.Locator(`label[for="form-provider-email"]`).Click())
	for name, mismatch := range map[string]bool{"Ann-Marie Smith": false, "evil-site.com": true} {
		require.NoError(t, input.Clear())
		require.NoError(t, input.PressSequentially(name))
		got, err := input.Evaluate(`(el) => el.validity.patternMismatch`, nil)
		require.NoError(t, err)
		assert.Equal(t, mismatch, got, "patternMismatch on the email tab for %q", name)
	}
}

// TestAuth_EmailSignsIn drives the full email flow: request a code, read it back out of the
// mail catcher, and submit it. The token is what the widget sends, so a broken template or a
// broken token round-trip fails here and not silently in production.
func TestAuth_EmailSignsIn(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)

	// the mailbox is per-run: mailpit keeps everything, and with the stack left up between
	// runs a fixed address would let this test read a previous run's token
	signInEmail(t, page, frame, "email-tester-1", fmt.Sprintf("email-tester-%s@example.com", runID))
}

// signInEmail completes the email flow: ask for a code, read it out of the mail catcher, paste
// it. The field signs in by itself once it holds a token, so nothing presses the submit button.
// The address decides the user id, sha1 of it, so a case needing a known id picks the address
func signInEmail(t *testing.T, page playwright.Page, frame playwright.FrameLocator, username, address string) {
	t.Helper()

	token := verificationToken(t, requestSignInEmail(t, frame, username, address))
	require.NoError(t, frame.Locator(".auth-token-textarea").Fill(token))

	assertSignedIn(t, page, frame)
}

// requestSignInEmail sends the email sign-in form, waits for the token step and returns the
// message the reader gets
func requestSignInEmail(t *testing.T, frame playwright.FrameLocator, username, address string) string {
	t.Helper()

	pauseForAuthLimit()
	require.NoError(t, frame.Locator(".auth-button").Click())
	waitVisible(t, frame.Locator(".auth-dropdown"))

	// only rendered when more than one form provider is enabled; with email alone the form is
	// shown directly
	tab := frame.Locator(`label[for="form-provider-email"]`)
	if n, err := tab.Count(); err == nil && n > 0 {
		require.NoError(t, tab.Click())
	}
	require.NoError(t, frame.Locator(".auth-input-username").Fill(username))
	require.NoError(t, frame.Locator(".auth-input-email").Fill(address))
	require.NoError(t, frame.Locator(".auth-submit").Click())

	waitVisible(t, frame.Locator(".auth-token-textarea"))
	return mailpitMessage(t, address)
}

// assertSignedIn checks the panel has swapped Sign in for the signed-in user's own controls.
// Sign out is an icon button, so its title is the only text it carries.
//
// The first wait is deliberately short. After a sign-in in a provider's window the widget asks who
// is signed in when the focus comes back to the frame, and a focus that came back before that window
// had closed tells it nothing, while one that came before its cookies were there is asked about again
// only a minute later. So when the short wait ends the frame is given the focus once more. The other
// sign-ins ask by themselves, and one that failed fails here all the same, since the focus makes
// nobody signed in
func assertSignedIn(t *testing.T, page playwright.Page, frame playwright.FrameLocator) {
	t.Helper()

	signOut := frame.Locator(`[title="Sign out"]`)
	if err := signOut.WaitFor(playwright.LocatorWaitForOptions{
		State:   playwright.WaitForSelectorStateVisible,
		Timeout: new(float64(authRepaintWait.Milliseconds())),
	}); err != nil {
		pauseForAuthLimit()
		require.NoError(t, page.Locator("#remark42 iframe").Press("Tab"))
	}

	waitVisible(t, signOut)
	waitVisible(t, frame.Locator(`[title="Open your profile"]`))
	waitHidden(t, frame.Locator(".auth-button"), "the panel still offers sign-in after a sign-in")
}

// verificationToken pulls the token to paste out of the confirmation mail. The mail carries the
// link's own token too, inside the link, and that one is skipped: the login endpoint takes either,
// so pasting the link's token would pass while the token meant for pasting went untested
func verificationToken(t *testing.T, body string) string {
	t.Helper()
	re := regexp.MustCompile(`(tkn=)?([A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,})`)
	for _, m := range re.FindAllStringSubmatch(body, -1) {
		if m[1] == "" {
			return m[2]
		}
	}
	require.FailNow(t, "no token to paste in message body", body)
	return ""
}

// TestAuth_SignOutEndsTheSession covers the one half of authentication nothing tested at any
// level: that signing out actually ends the session instead of only repainting the panel. The
// assertion after the reload is the point, since a cleared store with a live cookie looks
// identical until the page comes back
func TestAuth_SignOutEndsTheSession(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)

	signInDev(t, page, frame)

	pauseForAuthLimit()
	require.NoError(t, frame.Locator(`[title="Sign out"]`).Click())
	waitVisible(t, frame.Locator(".auth-button"))
	waitHidden(t, frame.Locator(`[title="Sign out"]`))

	frame = reload(t, page)
	waitVisible(t, frame.Locator(".auth-button"))
	waitHidden(t, frame.Locator(`[title="Sign out"]`),
		"the panel signed out but the session survived the reload, so the cookie was never cleared")
}

// TestAuth_SignOutTakesTheEditControlsAway covers the reader changing under a mounted thread.
// Signing out loads the comments again in place, so the comment the reader has just posted is the
// same component before and after, and it has to stop offering an edit it would be refused. No
// reload in between: a reload renders the comment anew and shows nothing of this
func TestAuth_SignOutTakesTheEditControlsAway(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, "editthensignout")

	text := "mine until I sign out " + runID
	postComment(t, frame, text)
	edit := actions(frame, text).Locator(`button:has-text("Edit")`)
	waitVisible(t, edit)

	pauseForAuthLimit()
	require.NoError(t, frame.Locator(`[title="Sign out"]`).Click())
	waitVisible(t, frame.Locator(".auth-button"))

	waitHidden(t, edit, "the comment still offers Edit to a reader who has signed out")
	waitHidden(t, actions(frame, text).Locator(`[role="timer"]`),
		"the comment still counts an edit window down for a reader who has signed out")
	// the comment itself is still there, so the controls are gone and not the thread
	waitVisible(t, comment(frame, text))
}

// TestAuth_CommentPostedRightAfterSigningInStays covers the reload the widget makes for a reader
// who has just signed in. The thread stays usable while that request is out, so a comment can be
// posted before its response arrives, and the response shows the thread as the server had it
// before the post. The widget has to leave such a response out and ask again, or the comment goes
// off the list until the page is reloaded.
//
// The response is fetched when the widget asks for it and handed over only after the post. Holding
// the request itself would let it reach the server after the comment did, and then the response
// would have the comment in it.
func TestAuth_CommentPostedRightAfterSigningInStays(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)

	// only the first load made after signing in is held: the one before it has to render the thread,
	// and the one after it is the widget asking again
	var armed atomic.Bool
	var loads atomic.Int32
	var fetchErr error
	fetched := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHeld := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseHeld)
	require.NoError(t, page.Route("**/api/v1/find?**", func(route playwright.Route) {
		if !armed.Load() || loads.Add(1) > 1 {
			// fails only once the page is gone, which the assertions report on their own
			_ = route.Fallback()
			return
		}
		// off the handler, so the held response does not hold up the other requests
		go func() {
			// the fetch is made outside the browser, which is the only place the stack's name resolves
			resp, err := route.Fetch(playwright.RouteFetchOptions{
				URL: new(strings.Replace(route.Request().URL(), baseURL, probeURL, 1)),
			})
			fetchErr = err
			close(fetched)
			<-release
			if err != nil {
				_ = route.Abort()
				return
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{Response: resp})
		}()
	}))

	armed.Store(true)
	signInAnon(t, page, frame, "postsatonce")
	select {
	case <-fetched:
	case <-time.After(waitTimeout):
		t.Fatal("signing in did not load the comments again")
	}
	require.NoError(t, fetchErr, "the load made after signing in could not be fetched")

	text := "posted while the thread loads again " + runID
	postComment(t, frame, text)
	releaseHeld()

	// the held response has been dealt with once the widget either asks again or takes it, and
	// taking it is what removes the comment
	posted := comment(frame, text)
	eventually(t, waitTimeout, "the widget neither asked for the comments again nor took the held response", func() bool {
		n, err := posted.Count()
		return loads.Load() > 1 || (err == nil && n == 0)
	})
	n, err := posted.Count()
	require.NoError(t, err)
	require.Equal(t, 1, n, "the comment posted while the thread was loading again went off the list "+
		"when the older response arrived")
}

// TestAuth_SessionCookiesComeAfterTheSignInAnswer covers a sign-in whose cookies script cannot read yet when the widget
// asks for the user, as WebKit sometimes has it. The backend refuses that request, and the widget has to ask again
// instead of taking the refusal for the end of the session and clearing the cookies as they come
func TestAuth_SessionCookiesComeAfterTheSignInAnswer(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)

	// the sign-in is made outside the browser, which gets its answer without the cookies
	session := make(chan []playwright.OptionalCookie, 1)
	require.NoError(t, page.Route("**/auth/anonymous/login?**", func(route playwright.Route) {
		req, err := http.NewRequest(http.MethodGet, strings.Replace(route.Request().URL(), baseURL, probeURL, 1), http.NoBody)
		if err != nil {
			t.Errorf("build the sign-in request: %v", err)
			return
		}
		req.Header.Set("X-Real-IP", forwardedReaderIP(1, contextSeq.Add(1)))
		resp, err := probeClient.Do(req)
		if err != nil {
			t.Errorf("sign in outside the browser: %v", err)
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Errorf("read the sign-in answer: %v", err)
			return
		}
		cookies := make([]playwright.OptionalCookie, 0, 2)
		for _, c := range resp.Cookies() {
			cookies = append(cookies, playwright.OptionalCookie{Name: c.Name, Value: c.Value, URL: new(baseURL), HttpOnly: new(c.HttpOnly)})
		}
		session <- cookies
		fulfillJSON(t, route, resp.StatusCode, string(body))
	}))

	// the cookies come once the backend has refused the first request for the user
	var refused atomic.Bool
	page.OnResponse(func(resp playwright.Response) {
		if !strings.Contains(resp.URL(), "/api/v1/user?") || resp.Status() != http.StatusUnauthorized || refused.Swap(true) {
			return
		}
		go func() {
			if err := page.Context().AddCookies(<-session); err != nil {
				t.Errorf("give the browser the cookies of the sign-in: %v", err)
			}
		}()
	})

	signInAnon(t, page, frame, anonName("latecookies"))
	assert.True(t, refused.Load(), "the widget asked for the user with the cookies already there")

	// the session is whole: a reload finds the reader signed in
	assertSignedIn(t, page, reload(t, page))
}

// TestAuth_HostPageMessageDoesNotCloseTheDropdown covers #2139. Every message reaching the widget
// closed the sign-in dropdown, because the handler returned early only for a clickOutside payload
// and fell through to closing in every other case. embed.ts watches the host page's title element
// and posts on every mutation, so a page that updates its own title discarded whatever the reader
// had typed into the login form. Browser extensions posting into the page did the same, which is
// what #1761 reports.
//
// The theme change at the end is the synchronization, not a second assertion: postMessage is
// delivered in order, so a widget that has visibly acted on the later message has already had the
// title message. Without it this would assert on a dropdown that simply has not closed yet.
func TestAuth_HostPageMessageDoesNotCloseTheDropdown(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{"theme": "light"})
	frame := widget(t, page)

	require.NoError(t, frame.Locator(".auth-button").Click())
	waitVisible(t, frame.Locator(".auth-dropdown"))

	require.NoError(t, frame.Locator(`label[for="form-provider-email"]`).Click())
	const typed = "half-written name"
	require.NoError(t, frame.Locator(".auth-input-username").Fill(typed))

	// an ordinary thing for a host page to do, and all it took
	_, err := page.Evaluate(`() => { document.title = 'the host page renamed itself'; }`)
	require.NoError(t, err)

	_, err = page.Evaluate(`() => window.REMARK42.changeTheme('dark')`)
	require.NoError(t, err)
	eventually(t, waitTimeout, "the widget never acted on the message sent after the title change", func() bool {
		return widgetColorScheme(t, page) == "dark"
	})

	waitVisible(t, frame.Locator(".auth-dropdown"))
	value, err := frame.Locator(".auth-input-username").InputValue()
	require.NoError(t, err)
	assert.Equal(t, typed, value, "the host page's own message emptied the login form")

	// and the message that is supposed to close it still does, or the fix above would be a
	// dropdown that never closes
	require.NoError(t, page.Mouse().Click(5, 5))
	waitHidden(t, frame.Locator(".auth-dropdown"), "a genuine click outside the widget no longer closes the dropdown")
}

// TestAuth_FormsAreNamedInTheReadersLanguage opens the sign-in form in Spanish, whose names for the two forms do not
// fit on one line. Each is a tab when both forms are offered, and the heading of a form offered alone
func TestAuth_FormsAreNamedInTheReadersLanguage(t *testing.T) {
	t.Parallel()

	const nameOnly, email = "Solo nombre", "Correo electrónico"
	for name, tc := range map[string]struct {
		providers []string
		names     string
		want      []string
	}{
		"both forms":     {[]string{"anonymous", "email"}, ".auth-tabs-item", []string{nameOnly, email}},
		"anonymous form": {[]string{"anonymous"}, ".auth-form-title", []string{nameOnly}},
		"email form":     {[]string{"email"}, ".auth-form-title", []string{email}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			page := newPage(t)
			stubSignedOut(t, page)
			stubAuthProviders(t, page, tc.providers...)
			embedConfig(t, page, map[string]any{"locale": "es"})
			frame := page.FrameLocator("#remark42 iframe")
			waitText(t, frame.Locator(".auth-button"), "Iniciar sesión", "the widget never showed its sign-in button in Spanish")
			require.NoError(t, frame.Locator(".auth-button").Click())
			waitVisible(t, frame.Locator(tc.names).First())

			got, err := frame.Locator(tc.names).AllTextContents()
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			cut, err := frame.Locator(tc.names).EvaluateAll(`(els) => els
				.filter((el) => el.scrollWidth > el.clientWidth || el.scrollHeight > el.clientHeight)
				.map((el) => el.textContent)`)
			require.NoError(t, err)
			assert.Empty(t, cut, "names that do not fit in their place")
		})
	}
}

// stubAuthProviders offers the reader these sign-in providers, in place of the ones the stack has. Only
// their buttons and forms are drawn; the stack still refuses a provider it does not have
func stubAuthProviders(t *testing.T, page playwright.Page, providers ...string) {
	t.Helper()
	require.NoError(t, page.Route("**/api/v1/config?**", func(route playwright.Route) {
		// the fetch is made outside the browser, which is the only place the stack's name resolves
		resp, err := route.Fetch(playwright.RouteFetchOptions{
			URL: new(strings.Replace(route.Request().URL(), baseURL, probeURL, 1)),
		})
		if err != nil {
			_ = route.Abort()
			return
		}
		var cfg map[string]any
		body, err := resp.Body()
		if err != nil || json.Unmarshal(body, &cfg) != nil {
			_ = route.Abort()
			return
		}
		cfg["auth_providers"] = providers
		patched, err := json.Marshal(cfg)
		if err != nil {
			_ = route.Abort()
			return
		}
		fulfillJSON(t, route, http.StatusOK, string(patched))
	}))
}

// TestAuth_OAuthIconsFollowTheTheme switches the theme while a guest's sign-in dropdown is open,
// in the reply form under a comment and in the form for a new comment. GitHub has an icon for
// each theme, and the open dropdown has to swap it: the reply form is drawn again only when the
// comment above it is, and the comment leaves itself alone unless something it draws changed
func TestAuth_OAuthIconsFollowTheTheme(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	stubSignedOut(t, page)
	stubAuthProviders(t, page, "dev", "github", "anonymous")
	thread := threadURL(t)
	tree, err := json.Marshal(map[string]any{
		"comments": []any{map[string]any{"comment": map[string]any{
			"id": "icons-1", "pid": "", "text": "<p>the comment to reply to</p>", "orig": "the comment to reply to",
			"user":    map[string]any{"name": "Someone", "id": "dev_someone", "picture": ""},
			"locator": map[string]any{"site": "remark", "url": thread},
			"score":   0, "vote": 0, "time": "2026-01-15T10:00:00Z",
		}}},
		"info": map[string]any{"url": thread, "count": 1, "read_only": false},
	})
	require.NoError(t, err)
	require.NoError(t, page.Route("**/api/v1/find?**", func(route playwright.Route) {
		fulfillJSON(t, route, http.StatusOK, string(tree))
	}))
	embedConfig(t, page, map[string]any{"theme": "light", "url": thread})
	frame := widget(t, page)

	icon := func(scope playwright.Locator) playwright.Locator {
		return scope.Locator(`.auth-dropdown .oauth-button[data-provider-name="GitHub"] .oauth-icon`)
	}
	iconIs := func(scope playwright.Locator, file, msg string) {
		t.Helper()
		eventually(t, waitTimeout, msg, func() bool {
			src, aerr := pollAttr(icon(scope), "src")
			return aerr == nil && strings.HasSuffix(src, "/"+file)
		})
	}
	switchTo := func(theme string) {
		t.Helper()
		_, serr := page.Evaluate(`(theme) => window.REMARK42.changeTheme(theme)`, theme)
		require.NoError(t, serr)
		eventually(t, waitTimeout, "the widget never took the "+theme+" theme", func() bool {
			return widgetColorScheme(t, page) == theme
		})
	}

	// a comment out of view is drawn as an empty placeholder until it is scrolled to
	article := frame.Locator("#remark42__comment-icons-1")
	require.NoError(t, article.ScrollIntoViewIfNeeded())
	require.NoError(t, article.Locator(`button:text-is("Reply")`).Click())
	reply := article.Locator(commentFormSel)
	require.NoError(t, reply.Locator(".auth-button").Click())
	iconIs(reply, "github-light.svg", "the reply form's dropdown did not show the light icon")
	switchTo("dark")
	iconIs(reply, "github-dark.svg", "the reply form's open dropdown kept the light icon")

	top := frame.Locator(commentFormSel).First()
	require.NoError(t, top.Locator(".auth-button").Click())
	iconIs(top, "github-dark.svg", "the new comment's dropdown did not show the dark icon")
	switchTo("light")
	iconIs(top, "github-light.svg", "the new comment's open dropdown kept the dark icon")
}

// TestAuth_SessionSurvivesATransientStatusFailure covers the probe #1763 introduced. The widget
// asks /auth/status on every load, and a single failed answer must not be taken for a signed-out
// reader in any lasting way: the session lives in a cookie the server issued, and one bad
// response says nothing about it. A reader on a flaky connection otherwise appears to be logged
// out and cannot get back without signing in again
func TestAuth_SessionSurvivesATransientStatusFailure(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	// one failure, then out of the way. Unroute and not a counter, so the restored state is the
	// real endpoint and not a stub standing in for it
	require.NoError(t, page.Route("**/auth/status**", func(route playwright.Route) {
		fulfillJSON(t, route, http.StatusInternalServerError, `{"error":"failed"}`)
	}))

	pauseForAuthLimit()
	_, err := page.Reload()
	require.NoError(t, err)
	widget(t, page)

	require.NoError(t, page.Unroute("**/auth/status**"))

	// the session has to be there again once the endpoint is, which is the whole claim: a
	// transient failure cost the reader nothing
	frame = reload(t, page)
	assertSignedIn(t, page, frame)
}

// TestAuth_RefusedSessionShowsNobody has the server refuse an edit as it does once the session has ended. The
// browser may still hold a session of another account, so a reader left on screen, here or in another tab, would
// have the next comment posted under that account. The edit waits for its author to sign in again
func TestAuth_RefusedSessionShowsNobody(t *testing.T) {
	t.Parallel()

	thread, name := threadURL(t), anonName("refused")
	page := newPage(t)
	frame := openURL(t, page, thread)
	signInAnon(t, page, frame, name)
	posted, edited := "posted "+runID, "edited "+runID
	postComment(t, frame, posted)
	other := newPageInContextOf(t, page)
	otherFrame := openURL(t, other, thread)
	assertSignedIn(t, other, otherFrame)

	require.NoError(t, page.Route("**/api/v1/comment/**", func(route playwright.Route) {
		fulfillJSON(t, route, http.StatusUnauthorized, `{"error":"Unauthorized"}`)
	}))
	require.NoError(t, actions(frame, posted).Locator(`button:has-text("Edit")`).Click())
	edit := replyForm(t, frame)
	submitForm(t, edit, edited)

	refusal := edit.Locator(`p[role="alert"]`)
	waitText(t, refusal, "Please sign in to do this.", "the edit does not say why it was refused")
	waitHidden(t, frame.Locator(`[title="Sign out"]`), "the widget still shows the reader")
	waitVisible(t, actions(frame, posted).Locator(`button:has-text("Cancel")`))
	waitVisible(t, otherFrame.Locator(".auth-button"))
	waitHidden(t, otherFrame.Locator(`[title="Sign out"]`), "the other tab still shows the reader")

	require.NoError(t, page.Unroute("**/api/v1/comment/**"))
	signInAnon(t, other, otherFrame, name)
	assertSignedIn(t, page, frame)
	waitHidden(t, refusal, "the edit still asks a signed-in reader to sign in")
	require.NoError(t, edit.Locator(`button[type="submit"]`).Click())
	waitVisible(t, comment(frame, edited))
}

// TestAuth_AnotherReadersSessionStoresNothing sends a comment after the browser's session became another reader's, which
// the widget was not told of
func TestAuth_AnotherReadersSessionStoresNothing(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("replaced"))
	reloaded, text := "posted since the page loaded "+runID, "sent under another name "+runID
	status, body := pageFetch(t, page, http.MethodPost, baseURL+"/api/v1/comment?site=remark", map[string]any{
		"text": reloaded, "locator": map[string]string{"site": "remark", "url": threadURL(t)},
	})
	require.Equal(t, http.StatusCreated, status, body)
	other := "another reader " + runID
	sessionFor(t, page, "dev_читатель"+runID, other)

	form := frame.Locator(commentFormSel).First()
	submitForm(t, form, text)
	// drawn once the comments are loaded again for the other reader
	waitVisible(t, comment(frame, reloaded))
	refusal := form.Locator(`p[role="alert"]`)
	waitText(t, refusal, "This browser is now signed in with another account. Please check it and try again.",
		"the form does not say why the comment was refused")
	waitText(t, frame.Locator(`[title="Open your profile"]`), other, "the widget does not show whose session it is")
	waitValue(t, form.Locator("textarea"), text, "the text of the refused comment")

	require.NoError(t, form.Locator(`button[type="submit"]`).Click())
	waitVisible(t, comment(frame, text))
	waitHidden(t, refusal, "the refusal stayed after the comment was posted")
	frame = reload(t, page)
	waitText(t, comment(frame, text).Locator(".comment-username"), other, "the comment is not the other reader's")
	assert.Equal(t, 2, articleCount(t, frame), "the refused comment was stored as well")
}

func TestAuth_EditOutlivesASignInWithAnotherAccount(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("editkept"))
	posted, edited := "posted "+runID, "edited "+runID
	postComment(t, frame, posted)
	require.NoError(t, actions(frame, posted).Locator(`button:has-text("Edit")`).Click())
	another := "another editor " + runID
	sessionFor(t, page, "dev_editor"+runID, another)

	edit := replyForm(t, frame)
	submitForm(t, edit, edited)
	pauseForAuthLimit()
	require.NoError(t, edit.Locator(".auth-button").Click())
	popup, err := page.ExpectPopup(func() error {
		return edit.Locator(".oauth-button").First().Click()
	})
	require.NoError(t, err)
	pauseForAuthLimit()
	require.NoError(t, popup.Close())
	// the login the window started took the place of the session's cookie, which one of the parent domain would outlive
	sessionFor(t, page, "dev_editor"+runID, another)
	host := page.Locator("#remark42 iframe")
	require.NoError(t, host.Blur())
	require.NoError(t, host.Focus())

	const mismatch = "This browser is now signed in with another account. Please check it and try again."
	reason := edit.Locator(".auth-error")
	waitText(t, reason, mismatch, "the form does not say how the sign-in in a window ended")
	text := edit.Locator("textarea").First()
	waitValue(t, text, edited, "the text of the edit after a sign-in in a window")
	waitHidden(t, frame.Locator(`[title="Sign out"]`), "the widget shows a reader over the edit of another one")

	name, address := "editlink", fmt.Sprintf("edit-link-%s@example.com", runID)
	require.NoError(t, edit.Locator(`label[for="form-provider-email"]`).Click())
	require.NoError(t, edit.Locator(".auth-input-username").Fill(name))
	require.NoError(t, edit.Locator(".auth-input-email").Fill(address))
	pauseForAuthLimit()
	require.NoError(t, edit.Locator(".auth-submit").Click())
	waitVisible(t, edit.Locator(".auth-token-textarea"))
	waitHidden(t, reason, "the token step shows why the sign-in before it ended")
	pressSignIn(t, openAsMailClient(t, page.Context(), signInLink(t, mailpitMessage(t, address), baseURL)))
	waitText(t, reason, mismatch, "the form does not say how the sign-in by the link ended")
	waitValue(t, text, edited, "the text of the edit after a sign-in by the link")

	require.NoError(t, actions(frame, posted).Locator(`button:has-text("Cancel")`).Click())
	waitText(t, frame.Locator(`[title="Open your profile"]`), name, "the widget does not show who is signed in")
	waitVisible(t, comment(frame, posted))
}

func TestAuth_EditTellsOtherTabsOfASignInWithAnotherAccount(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("edittells"))
	posted, edited := "posted "+runID, "edited "+runID
	postComment(t, frame, posted)
	require.NoError(t, actions(frame, posted).Locator(`button:has-text("Edit")`).Click())
	require.NoError(t, page.Context().ClearCookies())
	other := newPageInContextOf(t, page)
	otherFrame := openThread(t, other)
	waitVisible(t, otherFrame.Locator(".auth-button"))

	edit := replyForm(t, frame)
	submitForm(t, edit, edited)
	pauseForAuthLimit()
	require.NoError(t, edit.Locator(".auth-button").Click())
	popup, err := page.ExpectPopup(func() error {
		return edit.Locator(".oauth-button").First().Click()
	})
	require.NoError(t, err)
	pauseForAuthLimit()
	require.NoError(t, popup.Locator("text=Authorize").Click())
	pauseForAuthLimit()
	host := page.Locator("#remark42 iframe")
	require.NoError(t, host.Blur())
	require.NoError(t, host.Focus())

	waitText(t, edit.Locator(".auth-error"), "This browser is now signed in with another account. Please check it and try again.",
		"the form does not say how the sign-in ended")
	waitVisible(t, otherFrame.Locator(`[title="Sign out"]`))
	waitValue(t, edit.Locator("textarea").First(), edited, "the text of the edit")
}

func TestAuth_ShowMoreKeepsTheEditOfAHeldComment(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("heldedit"))
	held, edited := "held "+runID, "edited "+runID
	postCommentMatching(t, frame, held+" [a link](https://example.com)", held)
	resp, err := page.ExpectResponse("**/api/v1/find**", func() error {
		reload(t, page)
		return nil
	})
	require.NoError(t, err)
	var tree struct {
		Comments json.RawMessage `json:"comments"`
		Info     map[string]any  `json:"info"`
	}
	require.NoError(t, resp.JSON(&tree))
	tree.Info["count_left"] = 1
	unfinished, err := json.Marshal(map[string]any{"comments": tree.Comments, "info": tree.Info})
	require.NoError(t, err)
	var asGuest atomic.Bool
	require.NoError(t, page.Route("**/api/v1/find**", func(route playwright.Route) {
		if asGuest.Load() {
			fulfillJSON(t, route, http.StatusOK, `{"comments":[],"info":{"url":"","count":1,"count_left":1}}`)
			return
		}
		fulfillJSON(t, route, http.StatusOK, string(unfinished))
	}))
	frame = reload(t, page)
	require.NoError(t, actions(frame, held).Locator(`button:has-text("Edit")`).Click())
	text := replyForm(t, frame).Locator("textarea").First()
	require.NoError(t, text.Fill(edited))

	asGuest.Store(true)
	more := frame.GetByRole(*playwright.AriaRoleButton, playwright.FrameLocatorGetByRoleOptions{Name: "Show more"})
	_, err = page.ExpectResponse("**/api/v1/find**", func() error { return more.Click() })
	require.NoError(t, err)
	eventually(t, waitTimeout, "Show more is still loading", func() bool {
		disabled, err := more.GetAttribute("aria-disabled")
		return err == nil && disabled != "true"
	})
	waitValue(t, text, edited, "the text of the edit")

	require.NoError(t, actions(frame, held).Locator(`button:has-text("Cancel")`).Click())
	waitHidden(t, comment(frame, held), "the comments were not loaded again after the edit")
}

func TestAuth_FoldingAnEditShowsWhoIsSignedIn(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("folded"))
	posted, reply := "posted "+runID, "reply "+runID
	postComment(t, frame, posted)
	require.NoError(t, actions(frame, posted).Locator(`button:has-text("Reply")`).Click())
	submitForm(t, replyForm(t, frame), reply)
	waitVisible(t, comment(frame, reply))
	require.NoError(t, actions(frame, reply).Locator(`button:has-text("Edit")`).Click())
	another := "another reader " + runID
	sessionFor(t, page, "dev_folded"+runID, another)

	edit := replyForm(t, frame)
	submitForm(t, edit, "edited "+runID)
	waitText(t, edit.Locator(`p[role="alert"]`), "This browser is now signed in with another account. Please check it and try again.",
		"the edit does not say why it was refused")
	waitHidden(t, frame.Locator(`[title="Sign out"]`), "the widget shows a reader over the edit of another one")

	require.NoError(t, frame.Locator(".thread-collapse-button").First().Click())
	waitText(t, frame.Locator(`[title="Open your profile"]`), another, "the widget does not show who is signed in")
}

// TestAuth_SessionEndedByAnotherTab opens a second tab once the session has ended. No request is refused: the status the
// tab asks for as it loads says nobody is signed in, and the tab drops the session cookie both of them read. The first
// one has to stop showing the reader, or its next comment could go out on a session of another account
func TestAuth_SessionEndedByAnotherTab(t *testing.T) {
	t.Parallel()

	thread := threadURL(t)
	page := newPage(t)
	frame := openURL(t, page, thread)
	signInAnon(t, page, frame, anonName("ended"))
	draft := "not sent yet " + runID
	textarea := frame.Locator(commentFormSel).First().Locator("textarea")
	require.NoError(t, textarea.Fill(draft))

	other := newPageInContextOf(t, page)
	require.NoError(t, other.Route("**/auth/status**", func(route playwright.Route) {
		fulfillJSON(t, route, http.StatusOK, `{"status":"not logged in"}`)
	}))
	otherFrame := openURL(t, other, thread)
	waitVisible(t, otherFrame.Locator(".auth-button"))

	waitHidden(t, frame.Locator(`[title="Sign out"]`), "the first tab still shows the reader")
	waitVisible(t, frame.Locator(".auth-button"))
	waitValue(t, textarea, draft, "the text of the first tab's comment")
}

// TestAuth_TokenStepGoesBackAndCloses covers the two ways out of the token step, which no other
// case takes. Back returns to the email form with what the reader typed still in it, and the step
// it leads to again starts with an empty token field; the cross closes the dropdown, and the next
// opening offers the email form as the reader left it. Each Confirm mails one code. A click outside
// is no way out: the code comes by mail, and the reader goes to fetch it
func TestAuth_TokenStepGoesBackAndCloses(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)

	var mu sync.Mutex
	mailed := 0
	page.OnRequest(func(r playwright.Request) {
		if strings.Contains(r.URL(), "/auth/email/login") && !strings.Contains(r.URL(), "token=") {
			mu.Lock()
			mailed++
			mu.Unlock()
		}
	})
	sent := func() int {
		mu.Lock()
		defer mu.Unlock()
		return mailed
	}

	address := fmt.Sprintf("token-steps-%s@example.com", runID)
	requestSignInEmail(t, frame, "token-steps", address)
	require.NoError(t, frame.Locator(".auth-token-textarea").Fill("not a token yet"))

	// the edge of the footer's line, which has nothing to press. The widget hears a click in its own
	// document before Click returns, so a step that closes on it is gone by now
	require.NoError(t, frame.Locator(".root-copyright").Click(playwright.LocatorClickOptions{
		Position: &playwright.Position{X: 1, Y: 1},
	}))
	kept, err := frame.Locator(".auth-token-textarea").InputValue()
	require.NoError(t, err, "a click outside closed the token step")
	assert.Equal(t, "not a token yet", kept)

	require.NoError(t, frame.Locator(".auth-back-button").Click())
	waitVisible(t, frame.Locator(".auth-input-email"))
	waitHidden(t, frame.Locator(".auth-token-textarea"), "the token step is still shown after Back")
	typed, err := frame.Locator(".auth-input-email").InputValue()
	require.NoError(t, err)
	assert.Equal(t, address, typed, "the address typed before the token step")
	name, err := frame.Locator(".auth-input-username").InputValue()
	require.NoError(t, err)
	assert.Equal(t, "token-steps", name, "the name typed before the token step")

	pauseForAuthLimit()
	require.NoError(t, frame.Locator(".auth-submit").Click())
	waitVisible(t, frame.Locator(".auth-token-textarea"))
	token, err := frame.Locator(".auth-token-textarea").InputValue()
	require.NoError(t, err)
	assert.Empty(t, token, "the token step came back with the text of the last visit")

	require.NoError(t, frame.Locator(".auth-close-button").Click())
	waitHidden(t, frame.Locator(".auth-dropdown"), "the cross did not close the dropdown")
	require.NoError(t, frame.Locator(".auth-button").Click())
	waitVisible(t, frame.Locator(".auth-input-email"))
	typed, err = frame.Locator(".auth-input-email").InputValue()
	require.NoError(t, err)
	assert.Equal(t, address, typed, "the address after closing and opening again")

	assert.Equal(t, 2, sent(), "one code mailed for each Confirm")
}

// TestAuth_SignInErrorIsInTheReadersLanguage covers the message a failed sign-in shows. The
// server answers with a status the catalog has a message for, and the reader has to get that
// message in the widget's language, as the subscription forms give it, and not the English text
// the error was raised with.
//
// The answer is a 500 and not the rate limit a reader meets more often: the suite fails any case
// that receives a 429, and the two take the same path to the message
func TestAuth_SignInErrorIsInTheReadersLanguage(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	require.NoError(t, page.Route("**/auth/anonymous/login**", func(route playwright.Route) {
		fulfillJSON(t, route, http.StatusInternalServerError, `{"error":"failed"}`)
	}))
	frame := russianWidget(t, page)

	require.NoError(t, frame.Locator(".auth-button").Click())
	waitVisible(t, frame.Locator(".auth-dropdown"))
	tab := frame.Locator(`label[for="form-provider-anonymous"]`)
	if n, err := tab.Count(); err == nil && n > 0 {
		require.NoError(t, tab.Click())
	}
	require.NoError(t, frame.Locator(".auth-input-username").Fill(anonName("ruerror")))
	require.NoError(t, frame.Locator(".auth-submit").Click())

	waitText(t, frame.Locator(".auth-dropdown .auth-error"), russianText(t, "errors.unexpected-error"),
		"the failed sign-in was not explained in the reader's language")
}

// TestAuth_RefusalStaysWithItsStep covers a reader who leaves a step of the sign-in form while its request is on its
// way. The refusal is about what they sent there, so the step they are on by then does not show it
func TestAuth_RefusalStaysWithItsStep(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	refuse := make(chan struct{})
	refused := func(route playwright.Route) {
		go func() {
			<-refuse
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: new(http.StatusInternalServerError), ContentType: new("application/json"), Body: `{"error":"failed"}`,
			})
		}()
	}
	t.Cleanup(func() { close(refuse) })
	require.NoError(t, page.Route("**/auth/anonymous/login**", refused))
	require.NoError(t, page.Route("**/auth/email/login**", func(route playwright.Route) {
		if strings.Contains(route.Request().URL(), "token=") {
			refused(route)
			return
		}
		fulfillJSON(t, route, http.StatusOK, `{}`)
	}))
	frame := openThread(t, page)
	require.NoError(t, frame.Locator(".auth-button").Click())
	waitVisible(t, frame.Locator(".auth-dropdown"))
	leaves := func(step string, leave playwright.Locator) {
		t.Helper()
		waitVisible(t, frame.Locator(`.auth-submit[aria-disabled="true"]`))
		require.NoError(t, leave.Click())
		waitVisible(t, frame.Locator(".auth-input-email"))
		refuse <- struct{}{}
		waitVisible(t, frame.Locator(`.auth-submit:not([aria-disabled="true"])`))
		n, err := frame.Locator(".auth-error").Count()
		require.NoError(t, err)
		assert.Zero(t, n, "the email form shows the refusal of the %s step", step)
	}

	require.NoError(t, frame.Locator(`label[for="form-provider-anonymous"]`).Click())
	require.NoError(t, frame.Locator(".auth-input-username").Fill(anonName("leaves")))
	require.NoError(t, frame.Locator(".auth-submit").Click())
	leaves("anonymous", frame.Locator(`label[for="form-provider-email"]`))

	require.NoError(t, frame.Locator(".auth-input-username").Fill("leaves"))
	require.NoError(t, frame.Locator(".auth-input-email").Fill("leaves@example.com"))
	require.NoError(t, frame.Locator(".auth-submit").Click())
	token := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(`{"exp":4102444800}`)) + "." + strings.Repeat("A", 43)
	require.NoError(t, frame.Locator(".auth-token-textarea").Fill(token))
	leaves("token", frame.Locator(".auth-back-button"))
}

// TestAuth_CloseButtonIsTitledInTheReadersLanguage covers the cross of the token step, an icon
// button whose title is all a screen reader has to say about it. The email request is answered
// here, since the step only needs the form to have been accepted and no message has to be sent
func TestAuth_CloseButtonIsTitledInTheReadersLanguage(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	require.NoError(t, page.Route("**/auth/email/login**", func(route playwright.Route) {
		fulfillJSON(t, route, http.StatusOK, `{}`)
	}))
	frame := russianWidget(t, page)

	require.NoError(t, frame.Locator(".auth-button").Click())
	waitVisible(t, frame.Locator(".auth-dropdown"))
	tab := frame.Locator(`label[for="form-provider-email"]`)
	if n, err := tab.Count(); err == nil && n > 0 {
		require.NoError(t, tab.Click())
	}
	require.NoError(t, frame.Locator(".auth-input-username").Fill("close-title"))
	require.NoError(t, frame.Locator(".auth-input-email").Fill("close-title@example.com"))
	require.NoError(t, frame.Locator(".auth-submit").Click())
	waitVisible(t, frame.Locator(".auth-token-textarea"))

	want := russianText(t, "subscribeByEmail.close")
	eventually(t, waitTimeout, "the cross of the token step is not titled in the reader's language", func() bool {
		title, err := pollAttr(frame.Locator(".auth-close-button"), "title")
		return err == nil && title == want
	})
}
