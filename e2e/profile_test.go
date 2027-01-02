//go:build e2e

package e2e

import (
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The profile overlay is a second document the widget opens against its own origin. The cases here
// cover the states a reader actually meets in it: the comment list, the pagination and the controls
// a reader is or is not offered, behind the real API and the iframe boundary.

// profileFrame opens the overlay from a signed-in widget and hands back its frame. The overlay is
// appended to the host page's body, outside the widget's container, so it is addressed through the
// page and not through the widget frame
func profileFrame(t *testing.T, page playwright.Page, frame playwright.FrameLocator) playwright.FrameLocator {
	t.Helper()

	require.NoError(t, frame.Locator(`[title="Open your profile"]`).Click())
	waitVisible(t, page.Locator(`iframe[src*="page=profile"]`).First())
	return page.FrameLocator(`iframe[src*="page=profile"]`)
}

// TestProfile_ListsTheReadersOwnCommentsAndPaginates covers the load-more control, which appears
// only past the page size and has to disappear once the last page arrives. Both halves matter: a
// control that never appears hides a reader's history, and one that never goes away asks for a page
// that does not exist.
//
// COMMENTS_LIMIT in profile.tsx is 10, so eleven comments is the smallest thread that pages
func TestProfile_ListsTheReadersOwnCommentsAndPaginates(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("profilepager"))

	// COMMENTS_LIMIT in profile.tsx. One past it is the smallest thread that pages
	const pageSize = 10
	const total = pageSize + 1
	// the oldest is the one that can only arrive on the second page, so it is the marker the
	// assertions below turn on
	oldest := fmt.Sprintf("profile paging 0 %s", runID)
	for i := range total {
		postComment(t, frame, fmt.Sprintf("profile paging %d %s", i, runID))
	}

	overlay := profileFrame(t, page, frame)

	// exactly the page size, not at least it: an API that ignored limit and returned all eleven
	// would satisfy every ">=" here and still show a load-more control, so the whole case would
	// pass against pagination that is not happening
	eventually(t, waitTimeout, "the profile never showed a full first page", func() bool {
		n, err := overlay.Locator("article").Count()
		return err == nil && n == pageSize
	})

	// and it is a page of different comments, not the same one counted twice: the oldest cannot be
	// on it. A second fetch repeating the first, or returning somebody else's comments, satisfies
	// any assertion made on counts alone.
	//
	// A text filter is sound for an absence here because the page has been counted above: every
	// comment the profile holds is drawn with its text
	absent, err := overlay.Locator("article", playwright.FrameLocatorLocatorOptions{HasText: oldest}).Count()
	require.NoError(t, err)
	require.Zero(t, absent, "the oldest comment is on the first page, so the page size is not being applied")

	// the count beside the heading, which nothing else reads, found by its class
	counter := overlay.Locator(".comments-counter").First()
	waitVisible(t, counter)
	eventually(t, waitTimeout, "the profile never showed the number of comments the reader has", func() bool {
		shown, err := counter.TextContent()
		return err == nil && strings.TrimSpace(shown) == strconv.Itoa(total)
	})

	loadMore := overlay.Locator(`button:has-text("Load more")`)
	waitVisible(t, loadMore)

	require.NoError(t, loadMore.Click())

	// the eleventh arrives and the control goes, since nothing is left to fetch
	eventually(t, waitTimeout, "the profile did not load the last page", func() bool {
		n, err := overlay.Locator("article").Count()
		return err == nil && n == total
	})

	// the second page brought the one the first could not hold
	waitVisible(t, overlay.Locator("article", playwright.FrameLocatorLocatorOptions{HasText: oldest}).First())

	// the control must be gone. While a fetch is in flight it is replaced by a spinner, so "not
	// visible" is briefly true for a reason that has nothing to do with the last page
	eventually(t, waitTimeout, "the load-more control survived the last page, so it asks for comments that do not exist",
		func() bool {
			n, err := loadMore.Count()
			return err == nil && n == 0
		})
}

// TestProfile_AnonymousReaderIsNotOfferedRemoval covers the one control whose absence is the
// feature. Removal deletes every comment a reader has written, and an anonymous identity is derived
// from the name alone, so the next reader to pick that name would be handed the button.
//
// The signed-in half is the control: without it a selector that stopped matching would report the
// button as absent for everyone and pass
func TestProfile_AnonymousReaderIsNotOfferedRemoval(t *testing.T) {
	t.Parallel()

	removal := `button:has-text("Request deletion of my data")`

	t.Run("anonymous", func(t *testing.T) {
		page := newPage(t)
		frame := openThread(t, page)
		signInAnon(t, page, frame, anonName("profileanon"))
		postComment(t, frame, "profile anon "+runID)

		overlay := profileFrame(t, page, frame)
		waitVisible(t, overlay.Locator("article").First())

		n, err := overlay.Locator(removal).Count()
		require.NoError(t, err)
		assert.Zero(t, n, "an anonymous reader was offered data removal, which deletes every comment "+
			"written under a name anyone can claim")
	})

	t.Run("registered", func(t *testing.T) {
		page := newPage(t)
		frame := openThread(t, page)
		signInDev(t, page, frame)
		postComment(t, frame, "profile dev "+runID)

		overlay := profileFrame(t, page, frame)
		waitVisible(t, overlay.Locator("article").First())

		waitVisible(t, overlay.Locator(removal))
	})
}

// TestProfile_LoadingAndFailureStates covers the two states the profile shows instead of a list,
// which nothing else reaches: every other case answers at once and succeeds, so a profile that
// never says it is working, or that swallows a failure and shows an empty list, passes them all.
func TestProfile_LoadingAndFailureStates(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("profilestates"))
	postComment(t, frame, "profile states "+runID)

	// held open so the loading state can be read, then failed so the error state follows
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	// a regexp and not a glob: `?` is a single-character wildcard in playwright's url matching, so
	// a pattern written with the query string never matches the request it names
	profileList := regexp.MustCompile(`/api/v1/comments\?.*user=`)
	require.NoError(t, page.Route(profileList, func(route playwright.Route) {
		<-release
		fulfillJSON(t, route, http.StatusInternalServerError, `{"error":"failed"}`)
	}))

	overlay := profileFrame(t, page, frame)

	// while the list is out: the preloader, and none of what a settled profile shows
	waitVisible(t, overlay.Locator(".preloader"))
	waitHidden(t, overlay.Locator(`button:has-text("Retry")`),
		"the profile offered a retry before anything had failed")
	waitHidden(t, overlay.Locator(".comments-counter"),
		"the profile showed a comment count before the list arrived")
	waitHidden(t, overlay.Locator(`button:has-text("Load more")`),
		"the profile offered another page before the first had arrived")
	waitHidden(t, overlay.Locator("h3.profile-title"),
		"the profile showed its comments heading before the list arrived")

	unblock()

	// after it fails: the message and a way to try again, and still no count
	waitVisible(t, overlay.Locator(".profile-error"))
	waitVisible(t, overlay.Locator(`button:has-text("Retry")`))
	waitHidden(t, overlay.Locator(".preloader"),
		"the profile was still loading after the request had failed")
	waitHidden(t, overlay.Locator(".comments-counter"),
		"the profile showed a comment count after the list failed to load")
	waitHidden(t, overlay.Locator(`button:has-text("Load more")`),
		"the profile offered another page after the list failed to load")
	waitHidden(t, overlay.Locator("h3.profile-title"),
		"the profile showed its comments heading after the list failed to load")
}

// TestProfile_PageLearnsNothingOfTheReader covers the messages the widget posts to open a profile,
// which any page framing it reads. Opening one's own profile has to name nobody, and opening the
// profile of the author of a comment has to leave out whether that author is the reader. The
// profile frame still recognizes the reader in both, by asking the widget frame, so each half also
// requires the sign-out the reader's own profile offers: without it, a widget that sent nothing at
// all would pass
func TestProfile_PageLearnsNothingOfTheReader(t *testing.T) {
	t.Parallel()

	t.Run("own profile from the auth panel", func(t *testing.T) {
		t.Parallel()

		page, frame, _ := quietReader(t, threadURL(t), "profilequietpanel")
		require.NoError(t, frame.Locator(`[title="Open your profile"]`).Click())
		waitVisible(t, profileSignout(page))

		messages := profileMessages(t, page)
		require.NotEmpty(t, messages, "the page saw no profile message, so nothing here was checked")
		for _, m := range messages {
			for _, key := range []string{"id", "name", "picture", "current"} {
				assert.NotContains(t, m, key, "the page was told the %s of the reader: %v", key, m)
			}
			assertProfileKeysAllowed(t, m)
		}

		// the sidebar slides in once the widget frame has answered, and its close button is on it.
		// A sidebar that never slid in leaves the reader under a dimmed page with no way out
		require.NoError(t, page.FrameLocator(`iframe[src*="page=profile"]`).
			GetByTitle("Close profile").Click())
		waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "the reader's own profile did not close")
	})

	t.Run("own name above a comment", func(t *testing.T) {
		t.Parallel()

		page, frame, reader := quietReader(t, threadURL(t), "profilequietname")
		comment := frame.Locator("article").Filter(playwright.LocatorFilterOptions{HasText: "profile quiet " + reader})
		require.NoError(t, comment.Locator("button", playwright.LocatorLocatorOptions{HasText: reader}).First().Click())
		waitVisible(t, profileSignout(page))

		messages := profileMessages(t, page)
		require.NotEmpty(t, messages, "the page saw no profile message, so nothing here was checked")
		for _, m := range messages {
			assert.NotContains(t, m, "current", "the page was told the author is the reader: %v", m)
			assertProfileKeysAllowed(t, m)
		}
	})

	t.Run("name above a held comment", func(t *testing.T) {
		t.Parallel()

		thread, writer := threadURL(t), anonName("profileheld")
		held := "profile held " + writer
		author := newPage(t)
		authorFrame := openURL(t, author, thread)
		signInAnon(t, author, authorFrame, writer)
		postCommentMatching(t, authorFrame, held+" [a link](https://example.com)", held)
		admin := newPage(t)
		adminFrame := openURL(t, admin, thread)
		signInDev(t, admin, adminFrame)

		for _, reader := range []struct {
			name  string
			page  playwright.Page
			frame playwright.FrameLocator
			own   bool
		}{{"its author", author, authorFrame, true}, {"an admin", admin, adminFrame, false}} {
			recordMessages(t, reader.page)
			require.NoError(t, comment(reader.frame, held).Locator(".comment-username").First().Click())

			profile := reader.page.FrameLocator(`iframe[src*="page=profile"]`)
			waitVisible(t, profile.Locator(".profile-name", playwright.FrameLocatorLocatorOptions{HasText: writer}))
			waitVisible(t, profile.Locator("article", playwright.FrameLocatorLocatorOptions{HasText: held}))
			signouts, err := profileSignout(reader.page).Count()
			require.NoError(t, err)
			assert.Equal(t, reader.own, signouts == 1, "the sign-out in the profile opened by %s", reader.name)

			messages := profileMessages(t, reader.page)
			require.NotEmpty(t, messages, "the page saw no profile message, so nothing here was checked")
			for _, m := range messages {
				for _, key := range []string{"id", "name", "picture"} {
					assert.NotContains(t, m, key, "%s clicked, and the page was told the %s of the author: %v", reader.name, key, m)
				}
				assertProfileKeysAllowed(t, m)
			}
			require.NoError(t, profile.GetByTitle("Close profile").Click())
			waitHidden(t, reader.page.Locator(`iframe[src*="page=profile"]`), "the profile did not close")
		}
	})

	// with AUTH_SEND_JWT_HEADER the widget frame keeps the session as a token in its memory. A
	// browser that blocks third-party cookies stores none for the frame, which is the case here once
	// the cookies are gone: the profile frame then has no session, and only the widget frame can say
	// who the reader is. The page is on another site, so the two frames find each other as frames
	// of a foreign page
	t.Run("own profile in header mode on another site", func(t *testing.T) {
		t.Parallel()

		page, frame, _ := quietReader(t, httpsThread(t, "profile-quiet-header"), "profilequietheader")
		require.NoError(t, page.Context().ClearCookies())

		require.NoError(t, frame.Locator(`[title="Open your profile"]`).Click())
		waitVisible(t, profileSignout(page))

		// read after the profile opened, since a response on the way could have set a cookie again
		cookies, err := page.Context().Cookies(httpsURL)
		require.NoError(t, err)
		assert.False(t, slices.ContainsFunc(cookies, func(c playwright.Cookie) bool { return c.Name == "JWT" }),
			"the profile frame had a cookie session of its own, so this case does not show the widget frame answering")
	})
}

// profileKeys are the only fields a profile message may carry to the page: what the profile frame
// needs to show an author, and the token it asks the widget frame with. Anything else the comment
// holds about its author, such as an address, a verified flag or a subscription, would reach every
// page that frames the widget
var profileKeys = []string{"id", "name", "picture", "token"}

// assertProfileKeysAllowed fails on any field of a profile message outside profileKeys
func assertProfileKeysAllowed(t *testing.T, m map[string]any) {
	t.Helper()
	for key := range m {
		assert.Contains(t, profileKeys, key, "a profile message told the page the reader's %s: %v", key, m)
	}
}

// TestProfile_SignOutInTheProfileSignsTheWidgetOut covers the sign-out the reader's own profile
// offers. The profile is a document of its own and leaves the request to the widget frame, so the
// widget has to act on the profile's message: it asks the server to end the session, the panel
// shows the reader signed out, and a reload finds no session
func TestProfile_SignOutInTheProfileSignsTheWidgetOut(t *testing.T) {
	t.Parallel()

	page, frame, _ := quietReader(t, threadURL(t), "profilesignout")
	require.NoError(t, frame.Locator(`[title="Open your profile"]`).Click())
	signout := profileSignout(page)
	waitVisible(t, signout)

	pauseForAuthLimit()
	// the widget clears its own cookies as well, so a reload alone would pass without the server
	// ever being asked
	resp, err := page.ExpectResponse("**/auth/logout**", func() error {
		return signout.Click()
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "signing out in the profile never asked the server to end the session")
	require.Equal(t, http.StatusOK, resp.Status(), "the server refused to end the session")
	waitVisible(t, frame.Locator(".auth-button"))
	waitHidden(t, frame.Locator(`[title="Sign out"]`), "the widget still shows the reader after the profile signed them out")

	frame = reload(t, page)
	waitVisible(t, frame.Locator(".auth-button"))
	waitHidden(t, frame.Locator(`[title="Sign out"]`),
		"the session survived a sign-out from the profile that the server accepted")
}

// quietReader signs a new reader in, posts a comment as them and starts recording the messages to the page
func quietReader(t *testing.T, thread, prefix string) (playwright.Page, playwright.FrameLocator, string) {
	t.Helper()

	page := newPage(t)
	frame := openURL(t, page, thread)
	reader := anonName(prefix)
	signInAnon(t, page, frame, reader)
	postComment(t, frame, "profile quiet "+reader)
	recordMessages(t, page)
	return page, frame, reader
}

// recordMessages starts recording every message the widget posts to the page from then on
func recordMessages(t *testing.T, page playwright.Page) {
	t.Helper()

	_, err := page.Evaluate(`() => {
		window.e2eMessages = [];
		window.addEventListener('message', (e) => {
			if (e.data && typeof e.data === 'object') window.e2eMessages.push(e.data);
		});
	}`)
	require.NoError(t, err)
}

// profileMessages hands back the profile messages the page has received since recordMessages. The
// answer the widget frame gives the profile frame must not be among what the page received at all
func profileMessages(t *testing.T, page playwright.Page) []map[string]any {
	t.Helper()

	got, err := page.Evaluate(`() => window.e2eMessages`)
	require.NoError(t, err)
	var out []map[string]any
	for _, m := range got.([]any) {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		for _, key := range []string{"reader", "author", "readerAnswer", "readerAsk"} {
			assert.NotContains(t, msg, key, "the page received the exchange between the frames: %v", msg)
		}
		if p, ok := msg["profile"].(map[string]any); ok {
			out = append(out, p)
		}
	}
	return out
}

// profileSignout is the sign-out the profile offers on the reader's own profile only
func profileSignout(page playwright.Page) playwright.Locator {
	return page.FrameLocator(`iframe[src*="page=profile"]`).Locator(".profile-signout")
}

// TestProfile_SlidesInAndClosesOnEscape opens the reader's own profile, waits for the sidebar to
// slide into the window, and closes the profile with Escape pressed inside it
func TestProfile_SlidesInAndClosesOnEscape(t *testing.T) {
	t.Parallel()

	page, frame, _ := quietReader(t, threadURL(t), "profileescape")
	profile := profileFrame(t, page, frame)
	sidebar := profile.Locator(".profile-sidebar")
	waitVisible(t, profileSignout(page))

	eventually(t, waitTimeout, "the sidebar did not slide into the window", func() bool {
		box, err := sidebar.BoundingBox()
		if err != nil || box == nil {
			return false
		}
		size := page.ViewportSize()
		return box.X >= 0 && box.X+box.Width <= float64(size.Width)+0.5
	})

	// the host page's own console stays the site's: the overlay listens to every key while the
	// profile is open, and must not print them
	var logged []string
	var loggedMu sync.Mutex
	page.OnConsole(func(msg playwright.ConsoleMessage) {
		loggedMu.Lock()
		defer loggedMu.Unlock()
		logged = append(logged, msg.Type()+": "+msg.Text())
	})
	// keys pressed on the host page itself, where the overlay's own listener hears them: the focus
	// is taken off the frame it went to, back to the page
	_, err := page.Evaluate(`() => document.activeElement && document.activeElement.blur()`)
	require.NoError(t, err)
	for _, key := range []string{"KeyA", "KeyB"} {
		require.NoError(t, page.Keyboard().Press(key))
	}
	waitVisible(t, page.Locator(`iframe[src*="page=profile"]`))

	require.NoError(t, profile.Locator(".profile-id").Click())
	require.NoError(t, page.Keyboard().Press("Escape"))
	waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "Escape did not close the profile")
	// a message logged during the presses reaches this process before the result of an evaluation
	// that follows them
	_, err = page.Evaluate("() => true")
	require.NoError(t, err)
	loggedMu.Lock()
	defer loggedMu.Unlock()
	assert.Empty(t, logged, "the host page's console printed something while keys were pressed")
}

// TestProfile_FailedConfigRequestClosesTheProfile covers the profile's request for the instance's
// configuration failing. The profile shows nothing without it, and the page it is opened over has
// its scrolling locked and no control of its own to close it, so the profile closes and gives the
// page back
func TestProfile_FailedConfigRequestClosesTheProfile(t *testing.T) {
	t.Parallel()

	page, frame, _ := quietReader(t, threadURL(t), "profileconfig")
	var failed atomic.Bool
	require.NoError(t, page.Route("**/api/v1/config?**", func(route playwright.Route) {
		if f := route.Request().Frame(); f != nil && strings.Contains(f.URL(), "page=profile") {
			failed.Store(true)
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:      new(http.StatusInternalServerError),
				ContentType: new("application/json"),
				Body:        `{"code":0,"error":"can't load the config","details":"can't load the config"}`,
			})
			return
		}
		_ = route.Fallback()
	}))

	require.NoError(t, frame.Locator(`[title="Open your profile"]`).Click())
	eventually(t, waitTimeout, "the profile never asked for the configuration", failed.Load)
	waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "the profile stayed open after its configuration failed")
	eventually(t, waitTimeout, "the page stayed locked after the profile closed", func() bool {
		overflow, err := page.Evaluate(`() => document.body.style.overflow`)
		return err == nil && overflow == ""
	})
}

// TestProfile_FailedDeletionRequestSaysSo covers a refused request to delete the reader's data,
// which used to leave the button doing nothing at all. The profile has to say it failed and keep
// the reader signed in: signing out is what follows a request that went through.
//
// Escape closes the profile through the same channel a sign-out would take, after it, so by the
// time the profile is gone a sign-out sent with the failure would have reached the widget
func TestProfile_FailedDeletionRequestSaysSo(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	var mu sync.Mutex
	logouts := 0
	page.OnRequest(func(r playwright.Request) {
		if strings.Contains(r.URL(), "/auth/logout") {
			mu.Lock()
			logouts++
			mu.Unlock()
		}
	})
	require.NoError(t, page.Route("**/api/v1/deleteme**", func(route playwright.Route) {
		fulfillJSON(t, route, http.StatusInternalServerError, `{"error":"failed"}`)
	}))

	overlay := profileFrame(t, page, frame)
	removal := overlay.Locator(`button:has-text("Request deletion of my data")`)
	waitVisible(t, removal)
	require.NoError(t, removal.Click())

	waitText(t, overlay.Locator(".profile-footer .profile-error"), "Something went wrong. Please try again a bit later.",
		"the profile did not say the deletion request failed")

	require.NoError(t, overlay.Locator(".profile-id").Click())
	require.NoError(t, page.Keyboard().Press("Escape"))
	waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "Escape did not close the profile")
	waitVisible(t, frame.Locator(`[title="Sign out"]`))
	mu.Lock()
	defer mu.Unlock()
	assert.Zero(t, logouts, "a failed deletion request signed the reader out")
}

// TestProfile_ClosesOnceTheSessionEnds refuses the deletion request as the server does once the session has ended.
// The browser may still hold a session of another account, and a second press would ask to delete that one's data
func TestProfile_ClosesOnceTheSessionEnds(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)
	require.NoError(t, page.Route("**/api/v1/deleteme**", func(route playwright.Route) {
		fulfillJSON(t, route, http.StatusUnauthorized, `{"error":"Unauthorized"}`)
	}))

	overlay := profileFrame(t, page, frame)
	require.NoError(t, overlay.Locator(`button:has-text("Request deletion of my data")`).Click())
	waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "the profile of a reader whose session ended stayed open")
	waitVisible(t, frame.Locator(".auth-button"))
}

// TestProfile_AsksForNoDeletionOfAnotherReader presses the deletion request after the browser's session became another
// reader's, which neither the profile nor the widget was told of
func TestProfile_AsksForNoDeletionOfAnotherReader(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)
	overlay := profileFrame(t, page, frame)
	other := "another profile " + runID
	sessionFor(t, page, "dev_profile"+runID, other)

	answer, err := page.ExpectResponse("**/api/v1/deleteme**", func() error {
		return overlay.Locator(`button:has-text("Request deletion of my data")`).Click()
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, answer.Status())
	waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "the profile of the reader before stayed open")
	waitText(t, frame.Locator(`[title="Open your profile"]`), other, "the widget does not show whose session it is")
}

// TestProfile_CloseButtonWaitsForTheSlide covers the close button, whose own transition used to
// end inside the profile before the profile's slide did. The profile asks the page to close it
// when the slide ends, and the page then fades the overlay out and removes the frame, so a message
// sent early takes the frame away part way through the slide.
//
// The page reads where the sidebar is at the moment the message arrives, which is a state and not
// a duration: it has to be out of the window. The times are logged for whoever reads a failure
func TestProfile_CloseButtonWaitsForTheSlide(t *testing.T) {
	t.Parallel()

	page, frame, _ := quietReader(t, threadURL(t), "profileclose")
	profile := profileFrame(t, page, frame)
	sidebar := profile.Locator(".profile-sidebar")
	waitVisible(t, profileSignout(page))

	eventually(t, waitTimeout, "the sidebar did not slide into the window", func() bool {
		box, err := sidebar.BoundingBox()
		if err != nil || box == nil {
			return false
		}
		size := page.ViewportSize()
		return box.X >= 0 && box.X+box.Width <= float64(size.Width)+0.5
	})

	// the profile frame is on the page's own origin, so the page can read it and listen on it
	_, err := page.Evaluate(`() => {
		const frame = document.querySelector('iframe[src*="page=profile"]');
		window.e2eClose = {};
		frame.contentWindow.addEventListener('click', () => { window.e2eClose.clickedAt = performance.now(); }, true);
		window.addEventListener('message', (e) => {
			if (!e.data || typeof e.data !== 'object' || e.data.profile !== null || window.e2eClose.box) return;
			const box = frame.contentDocument.querySelector('.profile-sidebar').getBoundingClientRect();
			window.e2eClose.box = { left: box.left, width: frame.contentWindow.innerWidth };
			window.e2eClose.messageAt = performance.now();
		});
		new MutationObserver((records, observer) => {
			if (!frame.isConnected) {
				window.e2eClose.removedAt = performance.now();
				observer.disconnect();
			}
		}).observe(document.body, { childList: true, subtree: true });
	}`)
	require.NoError(t, err)

	require.NoError(t, profile.Locator(`[title="Close profile"]`).Click())
	waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "the close button did not close the profile")

	got, err := page.Evaluate(`() => window.e2eClose`)
	require.NoError(t, err)
	closed, ok := got.(map[string]any)
	require.True(t, ok, "the page recorded nothing of the close: %v", got)
	t.Logf("from the click: message after %v ms, frame removed after %v ms",
		elapsed(closed["clickedAt"], closed["messageAt"]), elapsed(closed["clickedAt"], closed["removedAt"]))
	box, ok := closed["box"].(map[string]any)
	require.True(t, ok, "the page never read the sidebar when the profile asked to close: %v", closed)
	left, lok := number(box["left"])
	width, wok := number(box["width"])
	require.True(t, lok && wok, "the sidebar's position is not a number: %v", box)
	assert.GreaterOrEqual(t, left, width-0.5,
		"the profile asked to be closed while its sidebar was still sliding out")
}

// TestProfile_ClosesDuringTheOpeningSlide covers the close button used before the sidebar is in its place. The
// opening slide is held at one moment, so the case does not depend on how fast the browser draws. At its start the
// sidebar is outside the window: the focus on the close button must not scroll the frame to it. Closed from any
// moment, the profile goes, and only once its sidebar is out of the window again
func TestProfile_ClosesDuringTheOpeningSlide(t *testing.T) {
	t.Parallel()

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		frame := openURL(t, page, renderURL(t))
		signInAnon(t, page, frame, anonName("profileslide"))
		_, err := page.Evaluate(`() => {
			window.addEventListener('message', (e) => {
				if (!e.data || typeof e.data !== 'object' || e.data.profile !== null) return;
				const frame = document.querySelector('iframe[src*="page=profile"]');
				const { left } = frame.contentDocument.querySelector('.profile-sidebar').getBoundingClientRect();
				window.e2eLeft ??= left - frame.contentWindow.innerWidth;
			});
		}`)
		require.NoError(t, err)

		for _, tc := range []struct{ name, moment string }{
			{"at its start", `slide.currentTime = 0`},
			{"half way", `slide.currentTime = 250`},
			{"as it ends", `slide.finish()`},
		} {
			_, err := page.Evaluate(`() => { window.e2eLeft = undefined; }`)
			require.NoError(t, err)

			// the profile draws nothing before it has the configuration, so the slide is watched for from the start
			release := holdRequests(t, page, "**/api/v1/config?**")
			_, err = page.ExpectRequest("**/api/v1/config?**", func() error {
				return frame.Locator(`[title="Open your profile"]`).Click()
			}, playwright.PageExpectRequestOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
			require.NoError(t, err, "the profile never asked for the configuration")
			body := page.FrameLocator(`iframe[src*="page=profile"]`).Locator("body")
			_, err = body.Evaluate(`() => {
				new MutationObserver((records, observer) => {
					const profile = document.querySelector('.profile_appear');
					if (!profile) return;
					observer.disconnect();
					window.e2eSlide = profile.getAnimations().find((a) => a.transitionProperty === 'transform');
					window.e2eSlide.pause();
				}).observe(document.body, { subtree: true, childList: true, attributes: true });
			}`, nil)
			require.NoError(t, err)
			release()

			eventually(t, waitTimeout, "the focus did not start on the profile's close button", func() bool {
				v, ferr := body.Evaluate(`() => document.hasFocus() && document.activeElement.title`, nil)
				return ferr == nil && v == "Close profile"
			})
			v, err := body.Evaluate(`() => document.querySelector('.profile-sidebar').getBoundingClientRect().left - innerWidth`, nil)
			require.NoError(t, err)
			left, ok := number(v)
			require.True(t, ok, "the sidebar's position is not a number: %v", v)
			assert.GreaterOrEqual(t, left, -0.5, "the sidebar is in the window before it slides in")

			// in one task, so no frame is drawn between the moment and the click
			_, err = body.Evaluate(`() => {
				const slide = window.e2eSlide;
				`+tc.moment+`;
				document.querySelector('[title="Close profile"]').click();
			}`, nil)
			require.NoError(t, err)
			waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "the profile closed "+tc.name+" stayed open")
			v, err = page.Evaluate(`() => window.e2eLeft`)
			require.NoError(t, err)
			left, ok = number(v)
			require.True(t, ok, "the page never read the sidebar when the profile asked to close: %v", v)
			assert.GreaterOrEqual(t, left, -0.5, "the profile closed "+tc.name+" asked to go while its sidebar was in the window")
		}
	})
}

// elapsed is the difference of two times read with performance.now() in the page, or NaN when
// either is missing
func elapsed(from, to any) float64 {
	a, aok := number(from)
	b, bok := number(to)
	if !aok || !bok {
		return math.NaN()
	}
	return b - a
}

// number reads a number handed back from the page, which arrives as an int when it is whole
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	default:
		return 0, false
	}
}

// TestProfile_CommentsOfferNoActionsThatDoNothing covers the comments listed in a profile, which
// can be neither replied to nor have their author hidden from there: the profile has no thread to
// reply in and no list of hidden users to add to, so Reply and Hide user did nothing. The same
// comment in the thread keeps its actions
func TestProfile_CommentsOfferNoActionsThatDoNothing(t *testing.T) {
	t.Parallel()

	page, frame, reader := quietReader(t, threadURL(t), "profileactions")
	text := "profile quiet " + reader
	waitVisible(t, actions(frame, text).Locator(`button:has-text("Reply")`))

	profile := profileFrame(t, page, frame)
	listed := profile.Locator("article", playwright.FrameLocatorLocatorOptions{HasText: text})
	waitVisible(t, listed)
	for _, label := range []string{"Reply", "Hide user"} {
		n, err := listed.Locator(`button:has-text("` + label + `")`).Count()
		require.NoError(t, err)
		assert.Zero(t, n, "a comment in the profile offers %s, which does nothing there", label)
	}
	n, err := listed.Locator(".comment-actions").Count()
	require.NoError(t, err)
	assert.Zero(t, n, "a comment in the profile has an actions row with nothing in it that works")
}

// TestProfile_ShowsAHeldCommentToItsAuthor covers a comment held for approval in its author's profile, which
// shows the text under the pending label, as the thread does. The stack's links mode holds the comment
func TestProfile_ShowsAHeldCommentToItsAuthor(t *testing.T) {
	t.Parallel()

	held := "held in the profile " + runID
	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("heldprofile"))
	postCommentMatching(t, frame, held+" [a link](https://example.com)", held)

	profile := profileFrame(t, page, frame)
	listed := profile.Locator("article", playwright.FrameLocatorLocatorOptions{HasText: held})
	waitVisible(t, listed)
	assertPendingLabel(t, listed, "the author in their profile")
}

// TestProfile_ListsTheUsersTheReaderHid covers the users a signed-in reader hid, which their own
// profile lists in place of the widget's settings. The profile is a document of its own, so showing
// a user there has to reach the widget, which brings their comments back without a reload
func TestProfile_ListsTheUsersTheReaderHid(t *testing.T) {
	t.Parallel()

	thread := threadURL(t)
	text := "hidden from the profile " + runID
	authorName := anonName("hiddenauthor")
	author := newPage(t)
	authorFrame := openURL(t, author, thread)
	signInAnon(t, author, authorFrame, authorName)
	postComment(t, authorFrame, text)

	page := newPage(t)
	frame := openURL(t, page, thread)
	signInAnon(t, page, frame, anonName("hider"))
	waitVisible(t, comment(frame, text))

	// hiding asks for confirmation
	page.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	require.NoError(t, actions(frame, text).Locator(`button:has-text("Hide user")`).Click())
	waitHidden(t, comment(frame, text), "the comment of the user just hidden is still shown")

	settings, err := frame.Locator(`button:has-text("Show settings")`).Count()
	require.NoError(t, err)
	assert.Zero(t, settings, "a signed-in reader who is not an admin is still sent to the settings for hidden users")

	// the record is anybody's to write on the widget's origin, and an entry that is no user must not
	// keep the profile from opening
	_, err = frame.Locator("body").Evaluate(`() => {
		const record = JSON.parse(localStorage.getItem('__remarkHiddenUsers'));
		record.junk = null;
		localStorage.setItem('__remarkHiddenUsers', JSON.stringify(record));
	}`, nil)
	require.NoError(t, err)

	profile := profileFrame(t, page, frame)
	hidden := profile.Locator(`[role="region"][aria-label="Hidden users"]`)
	waitVisible(t, hidden.GetByText(authorName, playwright.LocatorGetByTextOptions{Exact: new(true)}))
	// the restore control is a span, matched exactly inside the list
	require.NoError(t, hidden.GetByText("show", playwright.LocatorGetByTextOptions{Exact: new(true)}).Click())

	// the widget is open beside the profile and follows it, with no reload
	waitVisible(t, comment(frame, text))
}
