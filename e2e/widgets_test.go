//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	neturl "net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mxschmitt/playwright-go"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWidgets_LastCommentsRendersIntoTheHostPage covers the one component that writes into the
// embedding page and not into the widget's iframe, so a change to the embed script can
// break it without any iframe test noticing
func TestWidgets_LastCommentsRendersIntoTheHostPage(t *testing.T) {
	// The endpoint is a site-wide feed, so this case stays serial while other tests create comments.
	text := "last comments " + runID

	poster := newPage(t)
	frame := openThread(t, poster)
	signInAnon(t, poster, frame, "lastcommenter")
	postComment(t, frame, text)

	page := newPage(t)

	// the stylesheet is appended at runtime and nothing waits for it, so the comments render
	// whether or not it arrives. wait for the response itself instead of sampling afterwards,
	// which reads whatever has landed by then and passes when the miss is still in flight
	css, err := page.ExpectResponse("**/last-comments.css", func() error {
		_, gerr := page.Goto(baseURL + "/web/last-comments.html")
		return gerr
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "the page never asked for its stylesheet")
	assert.Equal(t, 200, css.Status(), "the last-comments stylesheet did not load")

	// the stylesheet lands in the host page, so it declares its palette on the widget's node and
	// nothing on the page's root, and every variable it reads is one it declares there
	sheet, err := css.Text()
	require.NoError(t, err)
	assert.NotContains(t, sheet, ":root", "last-comments.css sets variables on the host page's root")
	palette := regexp.MustCompile(`^\.remark42__last-comments\{([^}]*)\}`).FindStringSubmatch(sheet)
	require.Len(t, palette, 2, "last-comments.css does not start with the widget's palette")
	for _, m := range regexp.MustCompile(`var\((--[\w-]+)`).FindAllStringSubmatch(sheet, -1) {
		assert.Contains(t, palette[1], m[1]+":", "last-comments.css reads %s, which its palette does not declare", m[1])
	}

	list := page.Locator(".remark42__last-comments")
	waitVisible(t, list)
	waitVisible(t, list.Locator("text="+text))

	// the stylesheet carries the list's own rules and none of the widget's global ones: the rich
	// comment rules are global, so on a host page they would restyle the page's own .raw-content
	assert.NotContains(t, sheet, ".raw-content", "last-comments.css carries the rich-comment rules into the host page")

	// with the stylesheet applied, an image of the host page's own under a .raw-content keeps its
	// height, and the snippet still breaks a word longer than its column
	// fn returns null until the stylesheet is in, so each reading is taken once it applies
	const sheetIn = `document.querySelector('link[href$="/web/last-comments.css"]')?.sheet`
	applied := func(fn string) any {
		var res any
		eventually(t, waitTimeout, "the last-comments stylesheet never applied", func() bool {
			v, verr := page.Evaluate(fn)
			res = v
			return verr == nil && v != nil
		})
		return res
	}
	_, err = page.Evaluate(`() => {
		const host = document.createElement('div');
		host.className = 'raw-content';
		// a picture the server has, 400 pixels high, since the page's policy admits no data: image
		host.innerHTML = '<img id="host-image" src="400x400.jpeg">';
		document.body.append(host);
	}`)
	require.NoError(t, err)
	height := applied(`() => { const img = document.getElementById('host-image'); return ` + sheetIn + ` && img.complete && img.naturalHeight ? img.getBoundingClientRect().height : null }`)
	assert.EqualValues(t, 400, height, "an image of the host page under .raw-content lost its height to the widget's stylesheet")
	wrap := applied(`() => ` + sheetIn + ` ? getComputedStyle(document.querySelector('.remark42__last-comments .raw-content')).overflowWrap : null`)
	assert.Equal(t, "break-word", wrap, "the snippet does not break a word longer than its column")

	// the same feed on a page of another origin, in Russian. The list shows no message of its own,
	// so it asks the server for the feed and for no message catalog
	catalogPath := regexp.MustCompile(`/web/[a-z]{2}(-[A-Za-z]{2})?\.json$`)
	var mu sync.Mutex
	var catalogs []string
	ru := newPage(t)
	ru.OnRequest(func(r playwright.Request) {
		if catalogPath.MatchString(r.URL()) {
			mu.Lock()
			catalogs = append(catalogs, r.URL())
			mu.Unlock()
		}
	})
	_, err = ru.Goto(hostSiteURL + "/last-comments.html?locale=ru")
	require.NoError(t, err)
	waitVisible(t, ru.Locator(".remark42__last-comments").Locator("text="+text))
	mu.Lock()
	defer mu.Unlock()
	assert.Empty(t, catalogs, "last-comments asked for a message catalog it never reads")
}

// TestWidgets_LastCommentsShowsACommentAsItsText covers what the list makes of a comment: the start
// of its text and nothing else of it. Whatever a commenter wrote stays text.
func TestWidgets_LastCommentsShowsACommentAsItsText(t *testing.T) {
	// serial for the reason the case above is: the feed is site-wide
	const commenter = "lastsnippets"

	poster := newPage(t)
	frame := openThread(t, poster)
	signInAnon(t, poster, frame, commenter)

	long := "long " + runID + " " + strings.Repeat("a", 150)
	postComment(t, frame, long)
	markup := "markup " + runID
	posted := postCommentMatching(t, frame, markup+" `<img src=x onerror=alert(1)>` `&lt;b&gt;`", markup)
	postedID, err := posted.GetAttribute("id")
	require.NoError(t, err)
	require.NotEmpty(t, postedID, "the posted comment has no id in the thread")

	page := newPage(t)

	// a page of another origin, in a language written right to left
	_, err = page.Goto(hostSiteURL + "/last-comments.html?locale=he")
	require.NoError(t, err)

	list := page.Locator(".remark42__last-comments")
	item := func(marker string) playwright.Locator {
		return list.Locator("article", playwright.LocatorLocatorOptions{HasText: marker})
	}
	snippet := func(marker string) string {
		text, terr := item(marker).Locator(".raw-content").TextContent()
		require.NoError(t, terr)
		return strings.TrimSpace(text)
	}
	waitVisible(t, item(markup))

	dir, err := list.Locator("> div").GetAttribute("dir")
	require.NoError(t, err)
	assert.Equal(t, "rtl", dir, "the list does not follow the direction of the locale")

	// the entities the server escaped are decoded and shown, so markup written as text reads as
	// it was typed and makes no element
	assert.Equal(t, markup+" <img src=x onerror=alert(1)> &lt;b&gt;", snippet(markup))
	elements, err := item(markup).Locator(".raw-content *").Count()
	require.NoError(t, err)
	assert.Zero(t, elements, "the snippet is text, with no element in it")

	assert.Equal(t, long[:100]+"...", snippet(long[:40]), "a long comment is cut to its first hundred characters")

	// the name is kept out of search snippets and the text is not
	named, err := item(markup).Locator("[data-nosnippet]", playwright.LocatorLocatorOptions{HasText: commenter}).Count()
	require.NoError(t, err)
	assert.Equal(t, 1, named, "the commenter's name is not marked as not for search snippets")
	hidden, err := item(markup).Locator(".raw-content").Evaluate(`el => el.closest('[data-nosnippet]') !== null`, nil)
	require.NoError(t, err)
	assert.Equal(t, false, hidden, "the comment text is marked as not for search snippets")

	href, err := item(markup).Locator("a").First().GetAttribute("href")
	require.NoError(t, err)
	assert.Equal(t, threadURL(t)+"#"+postedID, href, "the comment is not linked to its place in the thread")

	// and left to right for any other language
	en := newPage(t)
	_, err = en.Goto(hostSiteURL + "/last-comments.html")
	require.NoError(t, err)
	enList := en.Locator(".remark42__last-comments")
	waitVisible(t, enList.Locator("article", playwright.LocatorLocatorOptions{HasText: markup}))
	dir, err = enList.Locator("> div").GetAttribute("dir")
	require.NoError(t, err)
	assert.Equal(t, "ltr", dir)
}

// TestWidgets_LastCommentsLeavesTheHostPageItsVariables covers a host page that declares variables
// under the names the widget reads, as blog themes do with --link-color. The widget's stylesheet
// lands in that page, so the page keeps its own values and the widget keeps its own colors.
func TestWidgets_LastCommentsLeavesTheHostPageItsVariables(t *testing.T) {
	// serial for the reason the cases above are: the feed is site-wide
	marker := "palette " + runID
	poster := newPage(t)
	frame := openThread(t, poster)
	signInAnon(t, poster, frame, "lastpalette")
	postComment(t, frame, marker)

	for _, tt := range []struct{ theme, host, link, name string }{
		{theme: "light", host: "rgb(1, 2, 3)", link: "rgb(0, 170, 170)", name: "rgb(100, 116, 139)"},
		// the dark theme's own link color, light enough to read on a dark page
		{theme: "dark", host: "rgb(4, 5, 6)", link: "rgb(0, 197, 197)", name: "rgb(209, 213, 219)"},
	} {
		t.Run(tt.theme, func(t *testing.T) {
			page := newPage(t)
			_, err := page.ExpectResponse("**/last-comments.css", func() error {
				_, gerr := page.Goto(hostSiteURL + "/last-comments-palette.html?theme=" + tt.theme)
				return gerr
			}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
			require.NoError(t, err, "the page never asked for the last-comments stylesheet")

			item := page.Locator(".remark42__last-comments").Locator("article", playwright.LocatorLocatorOptions{HasText: marker})
			waitVisible(t, item)
			// a response is not yet an applied stylesheet, so read the color once the sheet is in
			color := func(loc playwright.Locator) string {
				var res string
				eventually(t, waitTimeout, "the last-comments stylesheet never applied", func() bool {
					v, verr := loc.Evaluate(`(el) => document.querySelector('link[href$="/web/last-comments.css"]')?.sheet ? getComputedStyle(el).color : ''`, nil,
						playwright.LocatorEvaluateOptions{Timeout: new(float64(pollTimeout.Milliseconds()))})
					res, _ = v.(string)
					return verr == nil && res != ""
				})
				return res
			}

			assert.Equal(t, tt.host, color(page.Locator(".host-link")), "the site's own link lost the site's color")
			assert.Equal(t, tt.link, color(item.Locator("a").First()), "the comment's link lost the widget's color")
			// the commenter's name, which a titled entry shows as plain text, is gray enough to read
			// on the page's own background: the widget's light-theme darkening never reaches it
			assert.Equal(t, tt.name, color(item.Locator("[data-nosnippet]")), "the commenter's name is not in the secondary text color")
		})
	}
}

// TestWidgets_DeleteMePageServesAndRuns covers the GDPR delete page, which nothing else opens. It
// needs an admin token to do its work, so this drives the branch it takes without one: reaching
// that message proves the html and its bundle were both served and executed.
func TestWidgets_DeleteMePageServesAndRuns(t *testing.T) {
	t.Parallel()

	page := newPage(t)

	resp, err := page.Goto(baseURL + "/web/deleteme.html")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, 200, resp.Status())

	waitVisible(t, page.Locator("text=You are not logged in"))
}

// TestWidgets_CounterFillsInTheCommentCount covers the other host-page script.
//
// The demo page hard-codes both counters to one fixed url, so "some digits appeared" would
// hold just as well if the script always wrote a constant. Post to that same url and assert
// the rendered number moves by exactly as many comments as were added.
func TestWidgets_CounterFillsInTheCommentCount(t *testing.T) {
	// The fixed demo URL is used only by this case, which keeps its seeded count deterministic.
	t.Parallel()

	const counted = "https://remark42.com/demo/"

	poster := newPage(t)
	frame := openThread(t, poster)
	signInAnon(t, poster, frame, "countertester")

	before := commentCount(t, poster, counted)
	for i := range 2 {
		status, body := pageFetch(t, poster, "POST", baseURL+"/api/v1/comment?site=remark", map[string]any{
			"text":    fmt.Sprintf("counted %d %s", i, runID),
			"locator": map[string]string{"site": "remark", "url": counted},
		})
		require.Equal(t, 201, status, "could not seed a comment: %s", body)
	}

	page := newPage(t)

	// the demo page points both of its counters at the same url, one through data-url and one
	// through remark_config, so as shipped the two branches are indistinguishable. add a third
	// node carrying this test's own thread, which only the data-url branch can resolve
	thread := threadURL(t)
	err := page.AddInitScript(playwright.Script{
		Content: new(`document.addEventListener('DOMContentLoaded', () => {
			const node = document.createElement('span');
			node.className = 'remark42__counter';
			node.id = 'own-thread-counter';
			node.dataset.url = ` + fmt.Sprintf("%q", thread) + `;
			document.body.appendChild(node);
		})`),
	})
	require.NoError(t, err)

	_, err = page.Goto(baseURL + "/web/counter.html")
	require.NoError(t, err)

	counters := page.Locator(".remark42__counter")
	count, err := counters.Count()
	require.NoError(t, err)
	require.NotZero(t, count, "the counter demo page should carry at least one counter node")

	want := strconv.Itoa(before + 2)
	for i := range count {
		node := counters.Nth(i)
		id, aerr := node.GetAttribute("id")
		require.NoError(t, aerr)
		if id == "own-thread-counter" {
			continue // asserted separately below, it counts a different url
		}
		waitText(t, node, want, "counter never reported the seeded comments")
	}

	// and the data-url branch resolves to its own thread and not the page's
	own := strconv.Itoa(commentCount(t, poster, thread))
	waitText(t, page.Locator("#own-thread-counter"), own, "the data-url counter did not report its own thread")
}

func TestWidgets_LegacyJSURLLoadsAsAClassicScript(t *testing.T) {
	t.Parallel()

	thread := threadURL(t)

	poster := newPage(t)
	frame := openThread(t, poster)
	signInAnon(t, poster, frame, "aliastester")
	postComment(t, frame, "alias "+runID)

	want := strconv.Itoa(commentCount(t, poster, thread))

	page := newPage(t)
	_, err := page.Goto(baseURL + "/web/privacy.html")
	require.NoError(t, err)

	_, err = page.Evaluate(`([host, url]) => {
		window.remark_config = { host, site_id: 'remark' };
		const node = document.createElement('span');
		node.className = 'remark42__counter';
		node.dataset.url = url;
		document.body.appendChild(node);
	}`, []any{baseURL, thread})
	require.NoError(t, err)

	counter := page.Locator(".remark42__counter")
	blank, err := pollText(counter)
	require.NoError(t, err)
	require.Empty(t, blank, "the counter must start blank or the assertion below is vacuous")

	_, err = page.AddScriptTag(playwright.PageAddScriptTagOptions{URL: new(baseURL + "/web/counter.js")})
	require.NoError(t, err)

	waitText(t, counter, want, "the legacy counter.js url never filled the counter")
}

// TestWidgets_CounterIgnoresTheFragmentOfThePage covers a page opened by a link to a comment that passes its own address
// as the url: the comments are stored under the address without the fragment, and are counted under it too
func TestWidgets_CounterIgnoresTheFragmentOfThePage(t *testing.T) {
	t.Parallel()

	thread := threadURL(t)
	poster := newPage(t)
	frame := openThread(t, poster)
	signInAnon(t, poster, frame, "fragmenttester")
	postComment(t, frame, "fragment "+runID)

	page := newPage(t)
	_, err := page.Goto(baseURL + "/web/privacy.html")
	require.NoError(t, err)
	_, err = page.Evaluate(`([host, url]) => {
		window.remark_config = { host, site_id: 'remark', url };
		const node = document.createElement('span');
		node.className = 'remark42__counter';
		document.body.appendChild(node);
	}`, []any{baseURL, thread + "#remark42__comment-1"})
	require.NoError(t, err)
	_, err = page.AddScriptTag(playwright.PageAddScriptTagOptions{URL: new(baseURL + "/web/counter.js")})
	require.NoError(t, err)

	waitText(t, page.Locator(".remark42__counter"), "1", "the counter did not count the comments of the page")
}

// TestWidgets_CounterSendsTheSiteIDAsItIs covers a site id with characters that mean something in an address, which
// the counter put into its request as written
func TestWidgets_CounterSendsTheSiteIDAsItIs(t *testing.T) {
	t.Parallel()

	const siteID = "news + desk & co#1"
	page := newPage(t)
	_, err := page.Goto(baseURL + "/web/privacy.html")
	require.NoError(t, err)
	_, err = page.Evaluate(`([host, site_id]) => { window.remark_config = { host, site_id }; }`, []any{baseURL, siteID})
	require.NoError(t, err)

	req, err := page.ExpectRequest("**/api/v1/counts**", func() error {
		_, e := page.AddScriptTag(playwright.PageAddScriptTagOptions{URL: new(baseURL + "/web/counter.mjs")})
		return e
	}, playwright.PageExpectRequestOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "the counter asked the server for nothing")
	asked, err := neturl.Parse(req.URL())
	require.NoError(t, err)
	assert.Equal(t, siteID, asked.Query().Get("site"), "the counter asked for another site: %s", req.URL())
}

// commentCount asks the API what the counter should be showing
func commentCount(t *testing.T, page playwright.Page, url string) int {
	t.Helper()
	status, body := pageFetch(t, page, "POST", baseURL+"/api/v1/counts?site=remark", []string{url})
	require.Equal(t, 200, status, "counts: %s", body)

	var counts []struct {
		Count int `json:"count"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &counts))
	require.Len(t, counts, 1)
	return counts[0].Count
}

// TestWidgets_ProfileOpensInItsOwnIframe covers the postMessage handoff: the widget asks the
// parent to open the profile, and the parent creates a second iframe outside #remark42
func TestWidgets_ProfileOpensInItsOwnIframe(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	// match on the page parameter and not the word: the widget's own src carries the
	// thread url, which contains this test's name
	profile := page.Locator(`iframe[src*="page=profile"]`)
	before, err := profile.Count()
	require.NoError(t, err)
	require.Zero(t, before, "no profile iframe should exist before it is asked for")

	require.NoError(t, frame.Locator(`[title="Open your profile"]`).Click())

	waitVisible(t, profile.First())
	src, err := profile.First().GetAttribute("src")
	require.NoError(t, err)
	// the page learns nothing of the reader from it: the profile frame asks the widget frame who
	// that is, and dev_user inside the frame below is the answer
	assert.Contains(t, src, "token=", "the profile frame has no token to ask the widget frame with")
	for _, param := range []string{"id=", "name=", "current="} {
		assert.NotContains(t, src, "&"+param, "the page was told the reader's %s", param)
	}

	// the frame reveals itself after five seconds whether or not its bundle ran, so a 404 or a
	// dead script would satisfy a visibility check on its own. look inside it
	profileFrame := page.FrameLocator(`iframe[src*="page=profile"]`)
	waitVisible(t, profileFrame.Locator("text=dev_user").First())

	// it lives outside the widget's own container, appended straight to the body
	inWidget, err := page.Locator(`#remark42 iframe[src*="page=profile"]`).Count()
	require.NoError(t, err)
	assert.Zero(t, inWidget)
}

// TestWidgets_EveryLocaleLoadsAndRenders drives the fetch behind every translation, once per
// catalog. The catalogs are plain files the widget fetches from /web at runtime, so a change to
// where they are served breaks them without touching a line of widget code, and the failure is
// silent: loadLocale falls back to english instead of throwing, which is also what an
// unrecognized name does. Each case therefore compares against the catalog on disk, so english
// coming back is a failure and not a pass.
//
// The catalog set comes from the list the loader reads and not one here, so a language added to
// the app is covered without an edit, and injected into a plain page and not the demo one,
// which is the only way to hand the widget a remark_config of this test's choosing.
//
// en.json is the exception among the catalogs: it is the reference translators work from,
// written from the english text in the code by translation:generate, and the widget never
// fetches it. The english case shows both halves: the text on screen, which comes from the
// code, equals the one in en.json, and no catalog was requested at all. Every other locale
// requests its own catalog and nothing else
func TestWidgets_EveryLocaleLoadsAndRenders(t *testing.T) {
	t.Parallel()

	catalogPath := regexp.MustCompile(`^/web/[a-z]{2}(-[A-Za-z]{2})?\.json$`)

	for _, locale := range supportedLocales(t) {
		t.Run(locale, func(t *testing.T) {
			raw, rerr := os.ReadFile(filepath.Join(catalogDir, locale+".json")) //nolint:gosec // name from the list
			require.NoError(t, rerr)

			var catalog map[string]string
			require.NoError(t, json.Unmarshal(raw, &catalog))
			want := catalog["commentForm.input-placeholder"]
			require.NotEmpty(t, want, "%s.json carries no placeholder message to compare against", locale)

			page := newPage(t)

			// a page's request event covers its iframes too, which is where the widget runs
			var mu sync.Mutex
			var requested []string
			page.OnRequest(func(r playwright.Request) {
				u, perr := neturl.Parse(r.URL())
				if perr != nil || !catalogPath.MatchString(u.Path) {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				requested = append(requested, u.Path)
			})
			// auth state is outside this translation case
			stubSignedOut(t, page)
			embedConfig(t, page, map[string]any{"locale": locale})

			// not widget(): commentFormSel matches the form's aria-label, which is itself
			// translated, so the shared helper only ever finds an english widget
			frame := page.FrameLocator("#remark42 iframe")
			textarea := frame.Locator("form textarea").First()
			waitVisible(t, textarea)

			got, perr := textarea.GetAttribute("placeholder")
			require.NoError(t, perr)
			assert.Equal(t, want, got, "the %s catalog did not render, so the widget fell back to english", locale)

			// the widget renders only once loadLocale has settled, so every catalog request it
			// makes has been issued by the time the placeholder is there to read
			mu.Lock()
			defer mu.Unlock()
			if locale == "en" {
				assert.Empty(t, requested, "the english widget requested a catalog; en.json is the "+
					"translators' reference and the english text comes from the code")
				return
			}
			assert.Equal(t, []string{"/web/" + locale + ".json"}, requested)
		})
	}
}

// TestWidgets_SimpleViewHidesTheEditingFurniture covers simple_view, the one mode of this kind
// that is a query parameter and not a server flag, so both branches run against the same
// instance. It takes the markdown toolbar and the preview away and leaves everything else,
// including the markdown help line, which is why that is not asserted either way. The full-view
// branch is the control: without it these would hold on a widget that never had a toolbar
func TestWidgets_SimpleViewHidesTheEditingFurniture(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		simple bool
	}{
		{"full view", false},
		{"simple view", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := newPage(t)

			config := map[string]any{}
			if tc.simple {
				config["simple_view"] = true
			}
			embedConfig(t, page, config)
			frame := widget(t, page)
			// signed in, since the preview button is only offered to somebody who could post
			signInAnon(t, page, frame, anonName("simpleview"))

			// by role and name, which is what makes it the bold button whatever its class
			toolbar := frame.GetByRole(*playwright.AriaRoleButton,
				playwright.FrameLocatorGetByRoleOptions{Name: "Bold", Exact: new(true)}).First()
			preview := frame.Locator(`button:has-text("Preview")`).First()

			if tc.simple {
				waitHidden(t, toolbar, "simple_view left the markdown toolbar in place")
				waitHidden(t, preview, "simple_view left the preview button in place")
				return
			}
			waitVisible(t, toolbar)
			waitVisible(t, preview)

			// the preview is the server's rendering of what was typed, shown in place of the field
			form := frame.Locator(commentFormSel).First()
			require.NoError(t, form.Locator("textarea").Fill("**previewed "+runID+"**"))
			require.NoError(t, preview.Click())
			waitText(t, form.Locator(".raw-content strong"), "previewed "+runID,
				"the preview did not show the rendered markdown")
		})
	}
}

// TestWidgets_CommentsPageOpensAThreadOnItsOwnOrigin covers /web/comments.html, which is where the
// widget sends a reader whose browser blocks third-party storage: the auth panel links it, and the
// page mounts the widget on the instance's own origin, where the storage is first-party.
//
// The page is a plain file among the embedded assets. While the bundler still built it from a
// template, the build stopped emitting it and the link went on pointing at it, so readers who
// followed it reached a 404. Nothing noticed, because it is the one page no other test opens.
func TestWidgets_CommentsPageOpensAThreadOnItsOwnOrigin(t *testing.T) {
	t.Parallel()

	thread := threadURL(t)
	text := "cookie fallback " + runID

	poster := newPage(t)
	posted := openURL(t, poster, thread)
	signInAnon(t, poster, posted, "fallbackposter")
	postComment(t, posted, text)

	page := newPage(t)
	resp, err := page.Goto(fmt.Sprintf("%s/web/comments.html?site_id=remark&url=%s",
		baseURL, neturl.QueryEscape(thread)))
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.Equal(t, 200, resp.Status(),
		"the page the auth panel links to when third-party storage is blocked is not served")

	// it reads the thread out of its own query string and mounts the widget itself, so reaching
	// the comment proves the page was served, its inline script ran, and it asked for the right
	// thread. a 200 alone would be satisfied by any page the server happened to return
	frame := widget(t, page)
	waitVisible(t, comment(frame, text))
}

// TestWidgets_CommentsPageRefusesInjectedMarkup covers the reflected injection the fallback page
// carried. It puts the url from its own query string into the title, and building that with
// innerHTML let a crafted url run script in a top-level document on the instance's own origin,
// which is where the reader's session lives; inside the widget frame the same payload would be
// far less use. The hole and the page arrived together, since it is only reachable at all now
// that the build emits it again
func TestWidgets_CommentsPageRefusesInjectedMarkup(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, url string
	}{
		{"markup", `"><img src=x onerror=window.__xss=1>`},
		{"javascript scheme", "javascript:window.__xss=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := newPage(t)

			// %20 and not +, which is what a browser produces and what the page's own parser
			// reads back: it decodes with decodeURIComponent, which leaves a + as a plus
			escaped := strings.ReplaceAll(neturl.QueryEscape(tc.url), "+", "%20")
			_, err := page.Goto(fmt.Sprintf("%s/web/comments.html?site_id=remark&url=%s", baseURL, escaped))
			require.NoError(t, err)
			waitVisible(t, page.Locator("#title"))

			// nothing the url asked for became an element
			imgs, err := page.Locator("#title img").Count()
			require.NoError(t, err)
			assert.Zero(t, imgs, "the url reached the page as markup, so a crafted one runs script "+
				"on the instance's own origin")

			ran, err := page.Evaluate(`() => Boolean(window.__xss)`)
			require.NoError(t, err)
			assert.Equal(t, false, ran, "the injected script ran")

			// and the title still shows what it was given, so what changed is the escaping and
			// not the feature
			txt, err := page.Locator("#title").InnerText()
			require.NoError(t, err)
			assert.Contains(t, txt, tc.url, "the title should carry the url as text")

			// only http(s) reaches href, or the anchor itself becomes the payload
			href, err := page.Locator("#title a").First().GetAttribute("href")
			require.NoError(t, err)
			assert.Empty(t, href, "a url the page will not navigate to should not become a link")
		})
	}
}
