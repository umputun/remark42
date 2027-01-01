//go:build e2e

package e2e

import (
	"net/url"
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

// TestEmbed_PlaceholderGivesWayToOneOwnedIframe covers #2192 together with the placeholder
// support #2002 added. createInstance took root.firstElementChild as its iframe, so anything the
// integrator left in the root was adopted instead: a <noscript> fallback became "the iframe",
// createIframe never ran, and the height messages went to an element that cannot show comments.
// The same defect defeated the placeholder promise, since an element placeholder is mistaken for
// the iframe and inited never arrives to clear it.
//
// A text node and an element, because only the element was ever adopted and a test carrying text
// alone passes against the defect.
func TestEmbed_PlaceholderGivesWayToOneOwnedIframe(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{},
		`loading the comments`, `<div id="element-placeholder">a spinner of the integrator's own</div>`)

	widget(t, page)

	// the placeholder goes only when the document reports itself inited, so reaching this means
	// the message arrived from a real widget document and not from an adopted div
	waitHidden(t, page.Locator("#element-placeholder"),
		"the element placeholder survived, so the widget never reported itself inited")

	frames, err := page.Locator("#remark42 iframe").Count()
	require.NoError(t, err)
	assert.Equal(t, 1, frames, "the root should hold exactly the one iframe the embed created")

	owned, err := page.Locator("#remark42 iframe[data-remark42-iframe]").Count()
	require.NoError(t, err)
	assert.Equal(t, 1, owned, "the iframe is not marked as the embed's own, so the next "+
		"createInstance cannot tell it from whatever else is in the root")

	text, err := page.Locator("#remark42").InnerText()
	require.NoError(t, err)
	assert.NotContains(t, text, "loading the comments", "the text placeholder was never cleared")

	// a second instance has to reuse the marked iframe, not add another. this is what a
	// single-page app does on every navigation
	_, err = page.Evaluate(`() => window.REMARK42.createInstance(window.remark_config)`)
	require.NoError(t, err)

	frames, err = page.Locator("#remark42 iframe").Count()
	require.NoError(t, err)
	assert.Equal(t, 1, frames, "a second createInstance added an iframe instead of reusing the one there")
}

// TestEmbed_DestroyRemovesTheWidgetAndCreateInstanceBringsItBack covers the rest of the surface a
// single-page app holds, documented in configuration/frontend/spa.md and exercised by nothing.
// Neither half is observable from inside the widget, which is where the rest of this suite looks
func TestEmbed_DestroyRemovesTheWidgetAndCreateInstanceBringsItBack(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{})
	widget(t, page)

	// destroy takes the iframe out of the page, and the widget document goes with it
	_, err := page.Evaluate(`() => window.REMARK42.destroy()`)
	require.NoError(t, err)

	waitHidden(t, page.Locator("#remark42 iframe"), "destroy left the iframe in the page")

	// and destroy drops the two functions it documents dropping, so a caller can tell a live
	// instance from a destroyed one
	live, err := page.Evaluate(`() => typeof window.REMARK42.destroy`)
	require.NoError(t, err)
	assert.Equal(t, "undefined", live, "destroy left its own handle behind")

	_, err = page.Evaluate(`() => window.REMARK42.createInstance(window.remark_config)`)
	require.NoError(t, err)
	widget(t, page)
}

// TestEmbed_ThemeChangesReachTheWidgetAfterLoad covers the runtime half of the color-scheme
// contract. The iframe cases assert what a load with a theme parameter produces; this is the
// path the demo page's own toggle takes, and the one an integrator calls when a reader switches
// themes on the host page
func TestEmbed_ThemeChangesReachTheWidgetAfterLoad(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{"theme": "light"})
	widget(t, page)

	require.Equal(t, "light", widgetColorScheme(t, page), "the widget did not start in the theme it was given")

	_, err := page.Evaluate(`() => window.REMARK42.changeTheme('dark')`)
	require.NoError(t, err)

	// both sides, since it is the disagreement between them that paints the opaque canvas the
	// iframe cases are about
	eventually(t, waitTimeout, "the widget document never took the new theme", func() bool {
		return widgetColorScheme(t, page) == "dark"
	})

	onElement, err := page.Evaluate(`() => document.querySelector('#remark42 iframe').style.colorScheme`)
	require.NoError(t, err)
	assert.Equal(t, "dark", onElement, "the parent left the old scheme on the iframe element")
}

// TestEmbed_ThemeChangeRecolorsTheThreadAndTheForm covers the colors a theme switch at runtime
// changes through a rule of each theme and not through a variable alone: the time of a comment,
// the line beside its thread and the text under the comment form. Those rules key on the theme
// class of the widget's document, which the switch moves, and a rule keyed on a class the widget
// no longer writes would leave the part in the light theme's color after a switch to dark. The
// page goes to dark and back, since each direction is a separate redraw
func TestEmbed_ThemeChangeRecolorsTheThreadAndTheForm(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("themeswitch"))
	text := "recolored by a theme switch " + runID
	postComment(t, frame, text)
	// a reply, so the comment has a thread to fold and the line beside it is drawn
	require.NoError(t, actions(frame, text).Locator(`button:has-text("Reply")`).Click())
	submitForm(t, replyForm(t, frame), "a reply that draws the line "+runID)
	waitVisible(t, comment(frame, "a reply that draws the line"))

	// after the colors finish the transition a theme switch starts, as in TestConfig_ThemeDecidesTheTextColors
	color := func(loc playwright.Locator, pseudo, property string) string {
		t.Helper()
		v, err := loc.Evaluate(`async (el, [pseudo, property]) => {
			await Promise.all(document.getAnimations().map((a) => a.finished.catch(() => {})));
			return getComputedStyle(el, pseudo || null)[property];
		}`, []string{pseudo, property},
			playwright.LocatorEvaluateOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
		require.NoError(t, err)
		res, ok := v.(string)
		require.True(t, ok, "the browser returned %v for %s", v, property)
		return res
	}

	commentTime := comment(frame, text).Locator("a:has(time)").First()
	threadLine := frame.Locator(`.thread-collapse`).First()
	// the Markdown tip under the form, which takes the text color of the form's actions
	formText := frame.Locator(commentFormSel).First().Locator(`div:has(> a[href="markdown-help.html"])`)
	for _, tc := range []struct{ theme, time, line, form string }{
		// --lighter-text-color, --line-brighter-color and --primary-text-color of the light theme
		{"light", "rgb(106, 106, 106)", "rgb(203, 213, 225)", "rgb(38, 38, 38)"},
		// the dark theme's own rules: --secondary-text-color for the time and the form's text, and
		// --line-color for the line, where the variables alone would give 150, 136 and 241
		{"dark", "rgb(209, 213, 219)", "rgb(87, 87, 87)", "rgb(209, 213, 219)"},
		{"light", "rgb(106, 106, 106)", "rgb(203, 213, 225)", "rgb(38, 38, 38)"},
	} {
		_, err := page.Evaluate(`(theme) => window.REMARK42.changeTheme(theme)`, tc.theme)
		require.NoError(t, err)
		// the class remark.ts sets on the body once the widget has taken the theme
		taken := "body:not(.dark)"
		if tc.theme == "dark" {
			taken = "body.dark"
		}
		waitVisible(t, frame.Locator(taken))

		// the parts redraw once the widget has taken the theme, which may come after the body's class
		want := []string{tc.time, tc.line, tc.form}
		var got []string
		for deadline := time.Now().Add(waitTimeout); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			got = []string{
				color(commentTime, "", "color"),
				color(threadLine, "::after", "borderInlineStartColor"),
				color(formText, "", "color"),
			}
			if slices.Equal(got, want) {
				break
			}
		}
		assert.Equal(t, want, got,
			"the time of the comment, the line beside its thread and the text under the form in the %s theme", tc.theme)
	}
}

// TestEmbed_AutoThemeFollowsTheSystemPreference covers theme 'auto', which takes the visitor's
// system preference and follows it while the page is open. The embed script reads the preference
// on the host page, since inside the iframe prefers-color-scheme reports the color-scheme of the
// iframe element, which is the theme the widget was given. So the case flips the preference the
// page sees and expects the iframe element and the document inside it to follow
func TestEmbed_AutoThemeFollowsTheSystemPreference(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	require.NoError(t, page.EmulateMedia(playwright.PageEmulateMediaOptions{ColorScheme: playwright.ColorSchemeDark}))
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{"theme": "auto"})
	widget(t, page)

	require.Equal(t, "dark", widgetColorScheme(t, page), "the widget did not start in the scheme the system prefers")

	require.NoError(t, page.EmulateMedia(playwright.PageEmulateMediaOptions{ColorScheme: playwright.ColorSchemeLight}))

	eventually(t, waitTimeout, "the widget document never followed the system preference", func() bool {
		return widgetColorScheme(t, page) == "light"
	})

	onElement, err := page.Evaluate(`() => document.querySelector('#remark42 iframe').style.colorScheme`)
	require.NoError(t, err)
	assert.Equal(t, "light", onElement, "the parent left the old scheme on the iframe element")

	// the setting stays 'auto' on the host page, so the next change is followed too
	setting, err := page.Evaluate(`() => window.remark_config.theme`)
	require.NoError(t, err)
	assert.Equal(t, "auto", setting, "the host page's config lost the 'auto' setting")
}

// TestEmbed_DemoPageFollowsTheSystemTheme covers the demo page while the system changes its theme: the widget used to
// follow alone, so the page stayed in the old theme and the next press of the button asked for the one already shown
func TestEmbed_DemoPageFollowsTheSystemTheme(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	require.NoError(t, page.EmulateMedia(playwright.PageEmulateMediaOptions{ColorScheme: playwright.ColorSchemeLight}))
	stubSignedOut(t, page)
	openThread(t, page)
	dark := func() bool {
		v, err := page.Locator("body").First().Evaluate(`(el) => el.classList.contains('document_theme_dark')`, nil)
		require.NoError(t, err)
		return v == true
	}
	eventually(t, waitTimeout, "the widget did not start in the scheme the system prefers", func() bool {
		return widgetColorScheme(t, page) == "light"
	})
	require.False(t, dark(), "the page did not start in the scheme the system prefers")

	require.NoError(t, page.EmulateMedia(playwright.PageEmulateMediaOptions{ColorScheme: playwright.ColorSchemeDark}))
	eventually(t, waitTimeout, "the widget never followed the system theme", func() bool {
		return widgetColorScheme(t, page) == "dark"
	})
	assert.True(t, dark(), "the page stayed light around a dark widget")

	require.NoError(t, page.Locator("#toggle-theme").Click())
	eventually(t, waitTimeout, "the first press of the button did not change the widget", func() bool {
		return widgetColorScheme(t, page) == "light"
	})
	assert.False(t, dark(), "the page stayed dark around a light widget")
}

// TestEmbed_DemoPageThemeBeforeTheWidgetLoads presses the demo page's button while the widget's script is on its way:
// there is no widget to tell yet, so it has to start in the theme the page shows by then
func TestEmbed_DemoPageThemeBeforeTheWidgetLoads(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	require.NoError(t, page.EmulateMedia(playwright.PageEmulateMediaOptions{ColorScheme: playwright.ColorSchemeLight}))
	stubSignedOut(t, page)
	release := holdRequests(t, page, "**/web/embed.mjs")
	_, err := page.Goto(threadURL(t), playwright.PageGotoOptions{WaitUntil: playwright.WaitUntilStateDomcontentloaded})
	require.NoError(t, err)
	require.NoError(t, page.Locator("#toggle-theme").Click())
	waitVisible(t, page.Locator("body.document_theme_dark"))
	release()

	widget(t, page)
	eventually(t, waitTimeout, "the widget started light in a page that had turned dark", func() bool {
		return widgetColorScheme(t, page) == "dark"
	})
}

// TestEmbed_SiteIDReachesEveryRequest covers a site id with characters that mean something in an address. The sign-in
// link carried it as written, so the server read another site, and the page that shows the comments alone read a space as
// a plus. The stack has one site, so the requests to it are given that site after their own has been noted
func TestEmbed_SiteIDReachesEveryRequest(t *testing.T) {
	t.Parallel()

	const siteID = "news + desk & co#1"
	page := newPage(t)
	stubSignedOut(t, page)
	var mu sync.Mutex
	asked := map[string]bool{}
	require.NoError(t, page.Route("**/api/v1/**", func(route playwright.Route) {
		u, err := url.Parse(route.Request().URL())
		if err != nil || !u.Query().Has("site") {
			_ = route.Fallback()
			return
		}
		q := u.Query()
		mu.Lock()
		asked[q.Get("site")] = true
		mu.Unlock()
		q.Set("site", "remark")
		u.RawQuery = q.Encode()
		_ = route.Fallback(playwright.RouteFallbackOptions{URL: new(u.String())})
	}))
	onlySite := func() {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, map[string]bool{siteID: true}, asked, "the widget asked for another site")
		clear(asked)
	}

	embedConfig(t, page, map[string]any{"site_id": siteID})
	frame := widget(t, page)
	onlySite()

	require.NoError(t, frame.Locator(".auth-button").Click())
	href, err := frame.Locator(".oauth-button").First().GetAttribute("href")
	require.NoError(t, err)
	signIn, err := url.Parse(href)
	require.NoError(t, err, "parse the sign-in link %q", href)
	assert.Equal(t, siteID, signIn.Query().Get("site"), "the sign-in link names another site: %s", href)

	// the link to the page with the comments alone has the query of the widget's frame
	src, err := page.Locator("#remark42 iframe").GetAttribute("src")
	require.NoError(t, err)
	_, query, _ := strings.Cut(src, "?")
	_, err = page.Goto(baseURL + "/web/comments.html?" + query)
	require.NoError(t, err)
	widget(t, page)
	onlySite()
}

// TestEmbed_ThemeChangedWhileLoadingReachesTheWidget covers a changeTheme made before the widget
// can hear it: while its document is still loading, and after the document has reported inited
// but before the bundle has run. Neither has a listener for the theme, so the change used to be
// lost and the widget stayed in the theme its URL carried. The request is held until the change
// is made, so the case does not depend on how fast the stack answers
func TestEmbed_ThemeChangedWhileLoadingReachesTheWidget(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		hold *regexp.Regexp
		// whether to wait for the iframe to be revealed, which happens on inited, before the change
		afterInited bool
	}{
		{"before the document loads", regexp.MustCompile(`/web/iframe\.html`), false},
		{"before the bundle runs", regexp.MustCompile(`remark\.m?js(\?|$)`), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := newPage(t)
			stubSignedOut(t, page)

			release := make(chan struct{})
			var releaseOnce sync.Once
			releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(releaseAll)
			var held atomic.Bool
			require.NoError(t, page.Route(tc.hold, func(route playwright.Route) {
				held.Store(true)
				// off the handler, so a held request does not hold up the others
				go func() {
					<-release
					// fails only once the page is gone, which the assertions report on their own
					_ = route.Continue()
				}()
			}))

			embedConfig(t, page, map[string]any{"theme": "light"})

			if tc.afterInited {
				eventually(t, waitTimeout, "the iframe was never revealed, so inited never arrived", func() bool {
					v, err := page.Evaluate(`() => document.querySelector('#remark42 iframe')?.style.visibility`)
					return err == nil && v == "visible"
				})
			}

			// without this the case passes on a pattern that matches nothing: the widget then loads
			// before the change and takes it through its own listener
			eventually(t, waitTimeout, "the request this case holds was never made", held.Load)

			_, err := page.Evaluate(`() => window.REMARK42.changeTheme('dark')`)
			require.NoError(t, err)
			releaseAll()

			widget(t, page)

			eventually(t, waitTimeout, "the widget document never took the theme changed while it loaded", func() bool {
				return widgetColorScheme(t, page) == "dark"
			})

			// the body class drives the stylesheets and the bare class on Root comes from the store,
			// which take the theme by different paths
			frame := page.FrameLocator("#remark42 iframe")
			isDark, err := frame.Locator("body").Evaluate(`(el) => el.classList.contains('dark')`, nil)
			require.NoError(t, err)
			assert.Equal(t, true, isDark, "the widget body was left without the dark class")

			count, err := frame.Locator("#remark42 .dark").Count()
			require.NoError(t, err)
			assert.Positive(t, count, "Root rendered from the theme in the URL")
		})
	}
}

// widgetColorScheme is the color-scheme in force inside the widget document
func widgetColorScheme(t *testing.T, page playwright.Page) string {
	t.Helper()

	v, err := page.FrameLocator("#remark42 iframe").Locator(":root").Evaluate(
		`(el) => getComputedStyle(el).colorScheme`, nil,
		playwright.LocatorEvaluateOptions{Timeout: new(float64(pollTimeout.Milliseconds()))})
	if err != nil {
		return ""
	}
	scheme, _ := v.(string)
	return scheme
}

// TestEmbed_ThreeWidgetsKeepTheirOwnThreads covers several widgets on one page, each mounted with
// createInstance into an element of its own for a thread of its own. Every widget asks for the
// session as it loads and again when the reader signs in through another, and at the sign-in
// routes' limit of two a second some of those requests were refused, which showed the reader as
// signed out. Signing in through one shows the reader in the others without a reload, and a
// comment posted in each lands in its own thread, which the page shows again after a reload
func TestEmbed_ThreeWidgetsKeepTheirOwnThreads(t *testing.T) {
	t.Parallel()

	ids := []string{"remark42", "second", "third"}
	urls := make([]string, len(ids))
	for i, id := range ids {
		urls[i] = threadURL(t) + "-" + id
	}
	page := newPage(t)
	open := func() []playwright.FrameLocator {
		embedConfig(t, page, map[string]any{"url": urls[0]})
		widget(t, page)
		_, err := page.Evaluate(`([ids, urls]) => ids.forEach((id, i) => {
			let node = document.getElementById(id);
			if (!node) {
				node = document.createElement('div');
				node.id = id;
				document.body.appendChild(node);
			}
			window.REMARK42.createInstance({ ...window.remark_config, node, url: urls[i] });
		})`, []any{ids, urls})
		require.NoError(t, err)
		frames := make([]playwright.FrameLocator, len(ids))
		for i, id := range ids {
			frames[i] = page.FrameLocator("#" + id + " iframe")
			waitVisible(t, frames[i].Locator(commentFormSel).First())
		}
		return frames
	}

	frames := open()
	signInAnon(t, page, frames[0], anonName("threewidgets"))
	for _, frame := range frames[1:] {
		waitVisible(t, frame.Locator(`[title="Sign out"]`))
	}

	texts := make([]string, len(ids))
	for i, frame := range frames {
		texts[i] = ids[i] + " thread " + runID
		postComment(t, frame, texts[i])
	}

	// all three ask for the session again as the page loads, and each has to show the reader
	frames = open()
	for i, frame := range frames {
		waitVisible(t, frame.Locator(`[title="Sign out"]`))
		// the widgets sit below the fold of the host page
		waitVisible(t, comment(frame, texts[i]))
		assert.Equal(t, 1, articleCount(t, frame), "the %s thread holds a comment posted in another widget", ids[i])
	}
}

// TestEmbed_SignInInAnotherTabLoadsTheThreadAgain covers the widget that learns of a sign-in in
// another tab of the same site. Votes and the actions offered on a comment depend on who reads it,
// so showing the reader is not enough: the thread has to be loaded again for them, or it keeps
// what it showed a guest until the reader reloads
func TestEmbed_SignInInAnotherTabLoadsTheThreadAgain(t *testing.T) {
	t.Parallel()

	thread := threadURL(t)
	first := newPage(t)
	firstFrame := openURL(t, first, thread)
	second := newPageInContextOf(t, first)

	var loads atomic.Int32
	second.OnRequest(func(r playwright.Request) {
		if strings.Contains(r.URL(), "/api/v1/find") {
			loads.Add(1)
		}
	})
	secondFrame := openURL(t, second, thread)
	waitVisible(t, secondFrame.Locator(".auth-button"))
	eventually(t, waitTimeout, "the second tab never loaded its thread", func() bool { return loads.Load() > 0 })
	before := loads.Load()

	signInAnon(t, first, firstFrame, anonName("tabreload"))
	waitVisible(t, secondFrame.Locator(`[title="Sign out"]`))
	eventually(t, waitTimeout, "the other tab showed the reader without loading the thread again for them", func() bool {
		return loads.Load() > before
	})
}

// TestEmbed_PageWideMethodsActOnEveryWidget covers window.REMARK42.changeTheme and destroy on a
// page with three widgets. They used to act on the widget the last call created alone, so a site's
// dark-mode switch turned one of three dark, and the page-wide destroy then took both methods away
// from the other two. A handle still acts on its own widget, and the page-wide methods keep working
// for the others after a handle destroys the last one created
func TestEmbed_PageWideMethodsActOnEveryWidget(t *testing.T) {
	t.Parallel()

	ids := []string{"remark42", "second", "third"}
	urls := make([]string, len(ids))
	for i, id := range ids {
		urls[i] = threadURL(t) + "-" + id
	}
	page := newPage(t)
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{"url": urls[0], "theme": "light"})
	widget(t, page)
	_, err := page.Evaluate(`([ids, urls]) => {
		window.__handles = ids.map((id, i) => {
			let node = document.getElementById(id);
			if (!node) {
				node = document.createElement('div');
				node.id = id;
				document.body.appendChild(node);
			}
			return window.REMARK42.createInstance({ ...window.remark_config, node, url: urls[i] });
		});
	}`, []any{ids, urls})
	require.NoError(t, err)

	scheme := func(id string) string {
		v, serr := page.FrameLocator("#"+id+" iframe").Locator(":root").Evaluate(
			`(el) => getComputedStyle(el).colorScheme`, nil,
			playwright.LocatorEvaluateOptions{Timeout: new(float64(pollTimeout.Milliseconds()))})
		if serr != nil {
			return ""
		}
		s, _ := v.(string)
		return s
	}
	frames := func(id string) int {
		n, cerr := page.Locator("#" + id + " iframe").Count()
		require.NoError(t, cerr)
		return n
	}
	for _, id := range ids {
		waitVisible(t, page.FrameLocator("#"+id+" iframe").Locator(commentFormSel).First())
	}

	_, err = page.Evaluate(`() => window.REMARK42.changeTheme('dark')`)
	require.NoError(t, err)
	for _, id := range ids {
		eventually(t, waitTimeout, "the page-wide changeTheme did not reach the widget in #"+id, func() bool {
			return scheme(id) == "dark"
		})
	}

	// the last one created, which the page-wide methods used to act on alone
	_, err = page.Evaluate(`() => window.__handles[2].destroy()`)
	require.NoError(t, err)
	assert.Equal(t, 0, frames("third"), "the handle left its widget in the page")

	_, err = page.Evaluate(`() => window.REMARK42.changeTheme('light')`)
	require.NoError(t, err)
	for _, id := range ids[:2] {
		eventually(t, waitTimeout, "after a handle's destroy, changeTheme did not reach the widget in #"+id, func() bool {
			return scheme(id) == "light"
		})
	}

	_, err = page.Evaluate(`() => window.REMARK42.destroy()`)
	require.NoError(t, err)
	for _, id := range ids[:2] {
		assert.Equal(t, 0, frames(id), "the page-wide destroy left the widget in #%s", id)
	}
	gone, err := page.Evaluate(`() => typeof window.REMARK42.destroy + ' ' + typeof window.REMARK42.changeTheme`)
	require.NoError(t, err)
	assert.Equal(t, "undefined undefined", gone, "the page-wide destroy left its methods behind")
}

// TestEmbed_RemountShowsTheNewThreadAndAStaleHandleLeavesIt covers a single-page site that mounts
// into the same element on each route. A call for another thread in that element has to show that
// thread, where the iframe used to stay on the first one, and the handle the first call returned
// has to leave the new widget alone: its destroy() used to take the current iframe away
func TestEmbed_RemountShowsTheNewThreadAndAStaleHandleLeavesIt(t *testing.T) {
	t.Parallel()

	first, next := threadURL(t)+"-first", threadURL(t)+"-next"
	page := newPage(t)
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{"url": first})
	widget(t, page)

	_, err := page.Evaluate(`([first, next]) => {
		const node = document.getElementById('remark42');
		window.__firstHandle = window.REMARK42.createInstance({ ...window.remark_config, node, url: first });
		window.__nextHandle = window.REMARK42.createInstance({ ...window.remark_config, node, url: next });
	}`, []any{first, next})
	require.NoError(t, err)

	iframes := page.Locator("#remark42 iframe")
	count, err := iframes.Count()
	require.NoError(t, err)
	require.Equal(t, 1, count, "the element should show one widget after the second call")
	shown, err := iframes.First().Evaluate(`(el) => new URL(el.src).searchParams.get('url')`, nil)
	require.NoError(t, err)
	assert.Equal(t, next, shown, "the element went on showing the first thread")
	frame := page.FrameLocator("#remark42 iframe")
	waitVisible(t, frame.Locator(commentFormSel).First())

	// the handle for the first thread no longer owns the element
	_, err = page.Evaluate(`() => window.__firstHandle.destroy()`)
	require.NoError(t, err)
	count, err = iframes.Count()
	require.NoError(t, err)
	assert.Equal(t, 1, count, "the first call's handle took the current widget away")
	waitVisible(t, frame.Locator(commentFormSel).First())

	_, err = page.Evaluate(`() => window.__nextHandle.destroy()`)
	require.NoError(t, err)
	waitHidden(t, page.Locator("#remark42 iframe"), "the current handle left its iframe in the page")
}
