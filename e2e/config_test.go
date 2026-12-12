//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	neturl "net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// remark_config is the widget's public surface: whatever an integrator sets there has to keep
// working, and discussion #1714 asks for it to be written down. None of it was covered, so a
// setting could stop reaching the widget without anything here going red.

// TestConfig_ColorsReachTheWidget covers __colors__, the only setting that does not travel in the
// iframe's query string: the parent puts it in window.name and an inline script in the widget
// document, iframe.html, reads it back before the bundle runs. Nothing else opens
// window.name, so the whole path could be removed unnoticed
func TestConfig_ColorsReachTheWidget(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{"__colors__": map[string]any{"--primary-color": "1, 2, 3"}})
	widget(t, page)

	value, err := page.FrameLocator("#remark42 iframe").Locator(":root").Evaluate(
		`(el) => getComputedStyle(el).getPropertyValue('--primary-color').trim()`, nil,
		playwright.LocatorEvaluateOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	assert.Equal(t, "1, 2, 3", value, "the colors an integrator sets never reached the widget document")
}

// TestConfig_CustomPropertiesReachTheWidget covers custom_properties, the plainly-named
// replacement for __colors__: the field was never actually colors-only (the mechanism above
// applies any "--"-prefixed key, whatever it is), and custom_properties is what an integrator
// should now set to match the widget's font to their own page. custom_properties travels the
// same window.name path as __colors__. The merge behavior is covered in create-iframe.test.ts;
// this test verifies both that custom_properties from a real remark_config reaches the widget
// document and that the widget actually renders with it, not only that the variable is set.
func TestConfig_CustomPropertiesReachTheWidget(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{"custom_properties": map[string]any{"--font-family": "Georgia"}})
	frame := widget(t, page)

	rendered, err := frame.Locator("body").Evaluate(`(el) => getComputedStyle(el).fontFamily`, nil,
		playwright.LocatorEvaluateOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	assert.Contains(t, rendered, "Georgia", "custom_properties reached the variable but body isn't actually rendering it")

	value, err := frame.Locator(":root").Evaluate(
		`(el) => getComputedStyle(el).getPropertyValue('--font-family').trim()`, nil,
		playwright.LocatorEvaluateOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	assert.Equal(t, "Georgia", value, "custom_properties never reached the widget document")
}

// darkDefaultFill stands for the dark theme's own button fill, the default --primary-color mixed
// 70/30 with the default background, which the test reads from the browser
const darkDefaultFill = "the dark theme's own fill"

// TestConfig_ThemeDecidesTheTextColors covers the colors text is rendered in. Each theme has its
// own, the light one dark enough to read on white, keyed on a class of the widget document's root
// element. A color an integrator passes in custom_properties is an inline style on that element,
// so it wins over both themes' own, also after a switch at runtime. Nothing but a browser can
// check this: the unit tests never load a stylesheet
func TestConfig_ThemeDecidesTheTextColors(t *testing.T) {
	t.Parallel()

	tbl := []struct {
		name                string
		config              map[string]any
		switchTo            string // a theme the page switches to once the widget is up
		link, button, label string
		text                string // the widget's text color, checked where set
	}{
		{name: "light", config: map[string]any{"theme": "light"},
			link: "rgb(0, 117, 117)", button: "rgb(0, 117, 117)", label: "rgb(255, 255, 255)"},
		// the dark theme's own fill is its teal taken 30% towards the background, for white text
		// to read on; a fill a site sets is used as it is
		{name: "dark", config: map[string]any{"theme": "dark"},
			link: "rgb(0, 197, 197)", button: darkDefaultFill, label: "rgb(255, 255, 255)"},
		{name: "an integrator's link color in light",
			config: map[string]any{"theme": "light", "custom_properties": map[string]any{"--link-color": "1, 2, 3"}},
			link:   "rgb(1, 2, 3)", button: "rgb(0, 117, 117)", label: "rgb(255, 255, 255)"},
		{name: "an integrator's link color in dark",
			config: map[string]any{"theme": "dark", "custom_properties": map[string]any{"--link-color": "1, 2, 3"}},
			link:   "rgb(1, 2, 3)", button: darkDefaultFill, label: "rgb(255, 255, 255)"},
		{name: "an integrator's primary color in light",
			config: map[string]any{"theme": "light", "custom_properties": map[string]any{"--primary-color": "1, 2, 3"}},
			link:   "rgb(0, 117, 117)", button: "rgb(1, 2, 3)", label: "rgb(255, 255, 255)"},
		// --primary-color has a value of the dark theme's own, --inverse-text-color has none
		{name: "an integrator's primary color in dark",
			config: map[string]any{"theme": "dark", "custom_properties": map[string]any{
				"--primary-color": "1, 2, 3", "--inverse-text-color": "4, 5, 6"}},
			link: "rgb(0, 197, 197)", button: "rgb(1, 2, 3)", label: "rgb(4, 5, 6)"},
		{name: "an integrator's primary color after a switch to dark",
			config:   map[string]any{"theme": "light", "custom_properties": map[string]any{"--primary-color": "1, 2, 3"}},
			switchTo: "dark",
			link:     "rgb(0, 197, 197)", button: "rgb(1, 2, 3)", label: "rgb(255, 255, 255)",
			// a color the dark theme sets on the root element and the light one does not
			text: "rgb(241, 245, 249)"},
		// a fill passed at the dark theme's own value is the site's choice, and is not darkened
		{name: "an integrator's primary color at the dark default",
			config: map[string]any{"theme": "dark", "custom_properties": map[string]any{"--primary-color": "0, 153, 153"}},
			link:   "rgb(0, 197, 197)", button: "rgb(0, 153, 153)", label: "rgb(255, 255, 255)"},
		{name: "an integrator's dark primary color in light",
			config: map[string]any{"theme": "light",
				"custom_properties":      map[string]any{"--primary-color": "1, 2, 3"},
				"custom_properties_dark": map[string]any{"--primary-color": "7, 8, 9"}},
			link: "rgb(0, 117, 117)", button: "rgb(1, 2, 3)", label: "rgb(255, 255, 255)"},
		{name: "an integrator's dark primary color in dark",
			config: map[string]any{"theme": "dark",
				"custom_properties":      map[string]any{"--primary-color": "1, 2, 3"},
				"custom_properties_dark": map[string]any{"--primary-color": "7, 8, 9"}},
			link: "rgb(0, 197, 197)", button: "rgb(7, 8, 9)", label: "rgb(255, 255, 255)"},
		{name: "an integrator's dark primary color after a switch to dark",
			config: map[string]any{"theme": "light",
				"custom_properties":      map[string]any{"--primary-color": "1, 2, 3"},
				"custom_properties_dark": map[string]any{"--primary-color": "7, 8, 9"}},
			switchTo: "dark",
			link:     "rgb(0, 197, 197)", button: "rgb(7, 8, 9)", label: "rgb(255, 255, 255)",
			text: "rgb(241, 245, 249)"},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			page := newPage(t)
			stubSignedOut(t, page)
			embedConfig(t, page, tt.config)
			frame := widget(t, page)
			if tt.switchTo != "" {
				_, err := page.Evaluate(`(theme) => window.REMARK42.changeTheme(theme)`, tt.switchTo)
				require.NoError(t, err)
				// the class remark.ts sets on the body once the widget has taken the theme
				waitVisible(t, frame.Locator("body."+tt.switchTo))
			}

			color := func(selector, property string) string {
				loc := frame.Locator(selector).First()
				waitVisible(t, loc)
				// after the colors finish the transition global.css gives them, which a theme switch
				// starts: read during it, a color is still the one before the switch
				v, err := loc.Evaluate(`async (el, property) => {
					await Promise.all(el.getAnimations().map((a) => a.finished.catch(() => {})));
					return getComputedStyle(el)[property];
				}`, property,
					playwright.LocatorEvaluateOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
				require.NoError(t, err)
				res, ok := v.(string)
				require.True(t, ok, "the browser returned %v for %s of %s", v, property, selector)
				return res
			}

			assert.Equal(t, tt.link, color(`a[href="markdown-help.html"]`, "color"), "the link under the comment form")
			button := tt.button
			if button == darkDefaultFill {
				// the browser's own writing of the mix, which is not an rgb() triplet
				v, err := frame.Locator("body").Evaluate(`(body) => {
					const probe = document.createElement('div');
					probe.style.backgroundColor = 'color-mix(in srgb, rgb(0, 153, 153) 70%, rgb(38, 38, 38))';
					body.append(probe);
					const value = getComputedStyle(probe).backgroundColor;
					probe.remove();
					return value;
				}`, nil)
				require.NoError(t, err)
				button, _ = v.(string)
			}
			assert.Equal(t, button, color(".auth-button", "backgroundColor"), "the fill of the sign-in button")
			assert.Equal(t, tt.label, color(".auth-button", "color"), "the label of the sign-in button")
			if tt.text != "" {
				assert.Equal(t, tt.text, color("#remark42 ."+tt.switchTo, "color"), "the text of the widget")
			}
		})
	}
}

// TestConfig_URLOverrideDecidesTheThread covers remark_config.url, which is how a canonical
// address keeps one conversation across pages that differ: a print view, a path with tracking
// parameters, a page that moved. Two host pages at different addresses name the same thread here,
// and the second has to see what the first posted.
//
// The override carries a query string on purpose, since createInstance strips the fragment and
// nothing else, so the query is part of the thread's identity and dropping it would split the
// conversation in two. One parameter and not two: a url containing "&" cannot be commented on
// at all, see #2204
func TestConfig_URLOverrideDecidesTheThread(t *testing.T) {
	t.Parallel()

	shared := fmt.Sprintf("%s/web/?e2e=config-url-%s", baseURL, runID)
	text := "shared thread " + runID

	page := newPage(t)
	embedConfigOn(t, page, "/web/privacy.html", map[string]any{"url": shared})
	frame := widget(t, page)
	signInAnon(t, page, frame, anonName("urloverride"))
	postComment(t, frame, text)

	// a different host page, same override
	other := newPage(t)
	stubSignedOut(t, other)
	embedConfigOn(t, other, "/web/markdown-help.html", map[string]any{"url": shared})
	otherFrame := widget(t, other)
	// markdown-help.html is long enough to leave the widget below the fold
	waitVisible(t, comment(otherFrame, text))

	// and the query string reached the widget, which is what makes this a test of the override
	// and not of two pages agreeing on a default
	src, err := other.Locator("#remark42 iframe").GetAttribute("src")
	require.NoError(t, err)
	assert.Contains(t, src, "e2e%3Dconfig-url", "the query string was dropped from the thread url")
}

// TestConfig_SubscriptionControlsCanBeHidden covers show_rss_subscription and
// show_email_subscription, which an integrator turns off to keep the form to itself, read in
// common/settings.ts. The both-shown case is the control: without it these would hold on a
// widget that offers neither
func TestConfig_SubscriptionControlsCanBeHidden(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		config      map[string]any
		rss, byMail bool
	}{
		{"both shown", map[string]any{}, true, true},
		{"rss hidden", map[string]any{"show_rss_subscription": false}, false, true},
		{"email hidden", map[string]any{"show_email_subscription": false}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := newPage(t)
			embedConfig(t, page, tc.config)
			frame := widget(t, page)
			// the email control is offered to a registered reader only, which anonymous is not
			signInDev(t, page, frame)

			rss := frame.Locator(`[title="Subscribe by RSS"]`)
			byMail := frame.Locator(`[title="Subscribe by email"]`)

			// this instance runs NOTIFY_USERS=email, so the telegram control has to be absent
			// whatever the display settings say. The email control beside it is the positive
			// control: a widget offering no subscriptions at all would satisfy the absence alone
			waitHidden(t, frame.Locator(`[title="Subscribe by Telegram"]`),
				"the telegram control was offered on an instance with telegram notifications off")

			if tc.rss {
				waitVisible(t, rss)
			} else {
				waitHidden(t, rss, "show_rss_subscription=false left the RSS control in place")
			}
			if tc.byMail {
				waitVisible(t, byMail)
			} else {
				waitHidden(t, byMail, "show_email_subscription=false left the email control in place")
			}
		})
	}
}

// TestConfig_UnknownLocaleFallsBackToEnglish covers loadLocale's only observable guarantee. It
// returns the English defaults both for a name it does not recognize and for a chunk it fails to
// fetch, and the two are indistinguishable from outside, so a widget rendering English for
// locale=xx is all a caller can be promised. Without this, a build that stopped resolving
// catalogs altogether would still look correct to anyone reading English
func TestConfig_UnknownLocaleFallsBackToEnglish(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{"locale": "xx"})

	frame := widget(t, page)
	placeholder, err := frame.Locator(commentFormSel).First().Locator("textarea").GetAttribute("placeholder")
	require.NoError(t, err)
	assert.Equal(t, "Your comment here", placeholder,
		"an unrecognized locale did not fall back to the english defaults")
}

// TestConfig_LocaleCodesUseTheStandardTag covers the two codes the widget took before it used
// standard language tags, `bp` and `ua`, next to the tags themselves and a tag in another case,
// `pt-br`, which has to find the `pt-BR` catalog. Each has to load the renamed catalog, give the
// widget document that language and date a comment the way the language does, which for `bp` was
// the browser's own default and for an English browser the American order. The comment is posted
// through the API, as the sign-in labels are translated
func TestConfig_LocaleCodesUseTheStandardTag(t *testing.T) {
	t.Parallel()

	const datedAt = "2026-11-28T12:00:00Z"

	// each case is named apart from its code: threadURL lowercases the name of a case, so a case
	// named pt-br would share the thread of pt-BR
	for _, tc := range []struct{ name, code, tag, placeholder string }{
		{"bp", "bp", "pt-BR", "Seu comentário aqui"},
		{"pt-BR", "pt-BR", "pt-BR", "Seu comentário aqui"},
		{"lowercase-pt-br", "pt-br", "pt-BR", "Seu comentário aqui"},
		{"ua", "ua", "uk", "Написати коментар"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := threadURL(t)
			posted := seedPosted(t, url, "dated "+runID, "")

			// a code the browser does not know falls back to the browser's own language, so that is
			// pinned: under an en-GB default a raw bp would already read 28/11/2026
			page := newPageInContext(t, browser, playwright.BrowserNewContextOptions{Locale: new("en-US")})
			stubSignedOut(t, page)
			// the comment is dated a fixed day above twelve: on 10 October, 11 November and 12 December
			// the Brazilian and the American date read the same, and the case would prove nothing
			require.NoError(t, page.Route("**/api/v1/find?**", func(route playwright.Route) {
				// the fetch is made outside the browser, which is the only place the stack's name resolves
				resp, ferr := route.Fetch(playwright.RouteFetchOptions{
					URL: new(strings.Replace(route.Request().URL(), baseURL, probeURL, 1)),
				})
				if ferr != nil {
					_ = route.Abort()
					return
				}
				body, berr := resp.Body()
				if berr != nil {
					_ = route.Abort()
					return
				}
				_ = route.Fulfill(playwright.RouteFulfillOptions{
					Response: resp,
					Body:     strings.ReplaceAll(string(body), posted.Time, datedAt),
				})
			}))
			catalog := make(chan string, 4)
			page.OnRequest(func(r playwright.Request) {
				if strings.Contains(r.URL(), "/web/") && strings.HasSuffix(r.URL(), ".json") && !strings.HasSuffix(r.URL(), "/emoji.json") {
					select {
					case catalog <- r.URL():
					default:
					}
				}
			})
			embedConfig(t, page, map[string]any{"url": url, "locale": tc.code})
			// the field itself, whose placeholder is what this reads
			frame := page.FrameLocator("#remark42 iframe")
			textarea := frame.Locator("form textarea").First()
			waitVisible(t, textarea)

			placeholder, err := textarea.GetAttribute("placeholder")
			require.NoError(t, err)
			assert.Equal(t, tc.placeholder, placeholder, "locale=%s did not load the %s catalog", tc.code, tc.tag)
			select {
			case got := <-catalog:
				assert.True(t, strings.HasSuffix(got, "/web/"+tc.tag+".json"), "locale=%s asked for %s", tc.code, got)
			default:
				t.Fatalf("locale=%s asked for no catalog", tc.code)
			}

			lang, err := frame.Locator("html").GetAttribute("lang")
			require.NoError(t, err)
			assert.Equal(t, tc.tag, lang, "locale=%s gave the widget document the wrong language", tc.code)

			// formatted in the page by the same Intl the widget uses, so this asserts which tag reached
			// the formatter and not that two libraries agree on a format
			want, err := page.Evaluate(`([iso, tag]) => [
				new Intl.DateTimeFormat(tag).format(new Date(iso)),
				new Intl.DateTimeFormat().format(new Date(iso)),
			]`, []any{datedAt, tc.tag})
			require.NoError(t, err)
			days, ok := want.([]any)
			require.True(t, ok && len(days) == 2, "unexpected shape from the page: %#v", want)
			day, fallback := days[0].(string), days[1].(string)
			require.NotEqual(t, fallback, day, "the browser's own language dates the day the same way, so the case would prove nothing")

			// the widget sits below the fold here
			shown, err := comment(frame, "dated "+runID).Locator(`a[href*="#remark42__comment-"]`).First().InnerText()
			require.NoError(t, err)
			assert.Contains(t, shown, day, "locale=%s dated the comment %q, not in %s", tc.code, shown, tc.tag)
		})
	}
}

// TestConfig_TimesRenderInTheReadersTimezone covers the one part of a comment's rendering that
// cannot move to the server. The locale is configured and the server knows it, but the timezone
// belongs to the reader's machine, so a design that renders timestamps anywhere else has to keep
// this working. Kiritimati is UTC+14, far enough that a wrong timezone usually lands on the wrong
// day as well as the wrong hour
func TestConfig_TimesRenderInTheReadersTimezone(t *testing.T) {
	t.Parallel()

	const zone = "Pacific/Kiritimati"

	page := newPageInContext(t, browser, playwright.BrowserNewContextOptions{
		TimezoneId: playwright.String(zone),
	})
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("timezone"))

	text := "timezone " + runID
	posted := postCommentMatching(t, frame, text, text)

	shown, err := posted.Locator(`a[href*="#remark42__comment-"]`).First().InnerText()
	require.NoError(t, err)

	// the server's own timestamp for that comment, so the comparison is against what was stored
	// and not against the clock this process reads
	status, body := pageFetch(t, page, "GET",
		fmt.Sprintf("%s/api/v1/find?site=remark&url=%s&format=tree", baseURL, neturl.QueryEscape(threadURL(t))), nil)
	require.Equal(t, http.StatusOK, status, "could not read the thread back: %s", body)

	var thread struct {
		Comments []struct {
			Comment struct {
				Time string `json:"time"`
			} `json:"comment"`
		} `json:"comments"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &thread))
	require.NotEmpty(t, thread.Comments, "the thread came back empty")

	// formatted in the page, by the same Intl the widget uses, so this asserts the timezone
	// reached the rendering and not that two libraries agree on a format
	want, err := page.Evaluate(`([iso, zone]) => {
		const d = new Date(iso);
		const day = new Intl.DateTimeFormat('en', {timeZone: zone}).format(d);
		const time = new Intl.DateTimeFormat('en', {timeZone: zone, hour: 'numeric', minute: 'numeric'}).format(d);
		return {day, time};
	}`, []any{thread.Comments[0].Comment.Time, zone})
	require.NoError(t, err)

	parts, ok := want.(map[string]any)
	require.True(t, ok, "unexpected shape from the page: %#v", want)
	day, _ := parts["day"].(string)
	require.NotEmpty(t, day)

	assert.Contains(t, shown, day,
		"the comment is dated %q, which is not the reader's own day in %s", shown, zone)
}

// TestConfig_PageTitleReachesTheStoredComment covers the title path, which runs the other way
// from everything else here: the host page's title is posted into the widget, the widget sends it
// with the comment, and the backend stores it against the thread. It is what a feed and the admin
// listing show, and nothing else here would notice it going
func TestConfig_PageTitleReachesTheStoredComment(t *testing.T) {
	t.Parallel()

	title := "A title only this test uses " + runID

	page := newPage(t)
	embedConfig(t, page, map[string]any{})
	frame := widget(t, page)

	// set after the widget is up, so this covers the observer embed.ts installs on the title
	// element and not merely the value read once at boot
	_, err := page.Evaluate(`(t) => { document.title = t; }`, title)
	require.NoError(t, err)

	signInAnon(t, page, frame, anonName("pagetitle"))
	text := "titled " + runID
	postComment(t, frame, text)

	status, body := pageFetch(t, page, "GET",
		fmt.Sprintf("%s/api/v1/find?site=remark&url=%s&format=tree", baseURL, neturl.QueryEscape(threadURL(t))), nil)
	require.Equal(t, http.StatusOK, status, "could not read the thread back: %s", body)

	var thread struct {
		Comments []struct {
			Comment struct {
				Title string `json:"title"`
			} `json:"comment"`
		} `json:"comments"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &thread))
	require.NotEmpty(t, thread.Comments)
	assert.Equal(t, title, thread.Comments[0].Comment.Title,
		"the host page's title never reached the stored comment")
}

// TestConfig_ClearedPageTitleIsNotSent covers a host page that empties its title after the widget
// is up. The widget used to keep the title it had before, and a comment then carried a title the
// page no longer had, where an empty one lets the backend read the page
func TestConfig_ClearedPageTitleIsNotSent(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	embedConfig(t, page, map[string]any{})
	frame := widget(t, page)

	_, err := page.Evaluate(`(t) => { document.title = t; }`, "A title the page drops "+runID)
	require.NoError(t, err)
	_, err = page.Evaluate(`() => { document.title = ''; }`)
	require.NoError(t, err)

	signInAnon(t, page, frame, anonName("cleared"))
	req, err := page.ExpectRequest("**/api/v1/comment?**", func() error {
		submitForm(t, frame.Locator(commentFormSel).First(), "cleared "+runID)
		return nil
	}, playwright.PageExpectRequestOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	raw, err := req.PostData()
	require.NoError(t, err)

	var sent struct {
		Title *string `json:"title"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &sent), "unexpected request body: %s", raw)
	require.NotNil(t, sent.Title, "the request carried no title field: %s", raw)
	assert.Empty(t, *sent.Title, "the widget sent the title the host page had before it cleared it")
}

// TestConfig_TitleOfSeveralTextNodesIsSentWhole covers a host page whose title is more than one
// text node, such as a name and a counter of new messages. Every change posts the whole title:
// posting the node that changed would send an empty title once the counter empties, and a comment
// would go out without the page's title
func TestConfig_TitleOfSeveralTextNodesIsSentWhole(t *testing.T) {
	t.Parallel()

	title := "A title in parts " + runID

	page := newPage(t)
	embedConfig(t, page, map[string]any{})
	frame := widget(t, page)

	// two parts that stay and a counter that empties, so the whole title is more than any one node
	_, err := page.Evaluate(`(t) => document.querySelector('title').replaceChildren('A title ', t.slice(8), ' (3)')`, title)
	require.NoError(t, err)
	_, err = page.Evaluate(`() => { document.querySelector('title').lastChild.data = ''; }`)
	require.NoError(t, err)

	signInAnon(t, page, frame, anonName("twoparts"))
	req, err := page.ExpectRequest("**/api/v1/comment?**", func() error {
		submitForm(t, frame.Locator(commentFormSel).First(), "two parts "+runID)
		return nil
	}, playwright.PageExpectRequestOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	raw, err := req.PostData()
	require.NoError(t, err)

	var sent struct {
		Title *string `json:"title"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &sent), "unexpected request body: %s", raw)
	require.NotNil(t, sent.Title, "the request carried no title field: %s", raw)
	assert.Equal(t, title, *sent.Title, "the widget did not send the page's whole title")
}

// TestConfig_ElementCannotStandInForThePageTitle covers a comment whose markup carries an element
// with the id of the global the widget keeps the posted title in. Until a title arrives, as in a
// widget opened on its own, that name resolves to the element, so the form reads the global only
// when it is a string; otherwise every new comment would carry the element and the server would
// refuse it
func TestConfig_ElementCannotStandInForThePageTitle(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	_, err := page.Goto(fmt.Sprintf("%s/web/iframe.html?site_id=remark&url=%s",
		baseURL, neturl.QueryEscape(threadURL(t))))
	require.NoError(t, err)
	waitVisible(t, page.Locator(commentFormSel).First())

	pauseForAuthLimit()
	require.NoError(t, page.Locator(".auth-button").Click())
	waitVisible(t, page.Locator(".auth-dropdown"))
	tab := page.Locator(`label[for="form-provider-anonymous"]`)
	if n, cerr := tab.Count(); cerr == nil && n > 0 {
		require.NoError(t, tab.Click())
	}
	require.NoError(t, page.Locator(".auth-input-username").Fill(anonName("elementtitle")))
	_, err = page.ExpectResponse("**/auth/anonymous/login**", func() error {
		return page.Locator(".auth-submit").Click()
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	waitVisible(t, page.Locator(`[title="Sign out"]`))

	submitForm(t, page.Locator(commentFormSel).First(),
		`<a id="remark42HostPageTitle" href="https://example.com/">an anchor `+runID+`</a>`)
	waitVisible(t, page.Locator("article #remark42HostPageTitle"))

	req, err := page.ExpectRequest("**/api/v1/comment?**", func() error {
		submitForm(t, page.Locator(commentFormSel).First(), "after the anchor "+runID)
		return nil
	}, playwright.PageExpectRequestOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	raw, err := req.PostData()
	require.NoError(t, err)

	var sent struct {
		Title any `json:"title"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &sent), "unexpected request body: %s", raw)
	assert.Equal(t, "", sent.Title, "the widget sent something other than an empty title: %s", raw)
}

// TestConfig_StandaloneWidgetSendsNoPlaceholderTitle covers the widget document opened on its own,
// with no host page to post a title into it. Its own title is the placeholder in iframe.html, and
// sent with a comment it was stored as the thread's title "Comments", because the backend reads
// the page's title only when the widget sends none. Spam gets posted this way, from the widget's
// own address. A host_page_title in the document's query must not stand in for a posted title
// either: the widget used to keep the posted title in remark_config, which the query fills
func TestConfig_StandaloneWidgetSendsNoPlaceholderTitle(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, query string }{
		{name: "placeholder"},
		{name: "query", query: "&host_page_title=" + neturl.PathEscape("A title from the query "+runID)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			page := newPage(t)
			_, err := page.Goto(fmt.Sprintf("%s/web/iframe.html?site_id=remark&url=%s%s",
				baseURL, neturl.QueryEscape(threadURL(t)), tt.query))
			require.NoError(t, err)
			waitVisible(t, page.Locator(commentFormSel).First())

			// signInAnon drives a widget inside a host page; this one is the page itself
			pauseForAuthLimit()
			require.NoError(t, page.Locator(".auth-button").Click())
			waitVisible(t, page.Locator(".auth-dropdown"))
			tab := page.Locator(`label[for="form-provider-anonymous"]`)
			if n, cerr := tab.Count(); cerr == nil && n > 0 {
				require.NoError(t, tab.Click())
			}
			require.NoError(t, page.Locator(".auth-input-username").Fill(anonName("standalone"+tt.name)))
			_, err = page.ExpectResponse("**/auth/anonymous/login**", func() error {
				return page.Locator(".auth-submit").Click()
			}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
			require.NoError(t, err)
			waitVisible(t, page.Locator(`[title="Sign out"]`))

			req, err := page.ExpectRequest("**/api/v1/comment?**", func() error {
				submitForm(t, page.Locator(commentFormSel).First(), "standalone "+runID)
				return nil
			}, playwright.PageExpectRequestOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
			require.NoError(t, err)
			raw, err := req.PostData()
			require.NoError(t, err)

			var sent struct {
				Title *string `json:"title"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &sent), "unexpected request body: %s", raw)
			require.NotNil(t, sent.Title, "the request carried no title field: %s", raw)
			assert.Empty(t, *sent.Title, "the widget sent a title of its own instead of leaving it to the backend")
		})
	}
}

// TestConfig_MaxShownCommentsLimitsTheThread covers max_shown_comments, which used to take effect
// on mobile only, so a desktop reader saw every comment whatever the site set (#812). The thread
// gets four top-level comments; with the setting at two a desktop reader sees two and a Show more
// button that reveals the rest. The page that posted them carries no setting and is the control:
// it shows all four, which is what a desktop reader keeps getting from a site that never set it
func TestConfig_MaxShownCommentsLimitsTheThread(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	embedConfig(t, page, map[string]any{})
	frame := widget(t, page)
	signInAnon(t, page, frame, anonName("maxshown"))
	for i := range 4 {
		postComment(t, frame, fmt.Sprintf("shown %d %s", i, runID))
	}
	assert.Equal(t, 4, articleCount(t, frame), "a desktop thread with no max_shown_comments was cut short")

	limited := newPage(t)
	stubSignedOut(t, limited)
	embedConfig(t, limited, map[string]any{"max_shown_comments": 2})
	limitedFrame := widget(t, limited)
	more := limitedFrame.GetByRole(*playwright.AriaRoleButton, playwright.FrameLocatorGetByRoleOptions{Name: "Show more"})
	waitVisible(t, more)
	assert.Equal(t, 2, articleCount(t, limitedFrame), "max_shown_comments=2 did not limit the desktop thread")

	require.NoError(t, more.Click())
	eventually(t, waitTimeout, "Show more did not reveal the rest of the thread", func() bool {
		n, err := limitedFrame.Locator("article").Count()
		return err == nil && n == 4
	})
	waitHidden(t, more, "Show more stayed with every comment already shown")
}

// TestConfig_LoadingDotsAreLabeledInTheReadersLanguage covers the label of the loading dots, the
// one thing a screen reader announces while the thread is on its way, and the role it is announced
// under: a label on a div with no role may go unannounced. The request for the thread is held so
// the dots can be read; the static dots iframe.html starts with carry no label and no test id, so
// the locator finds only the widget's own
func TestConfig_LoadingDotsAreLabeledInTheReadersLanguage(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	require.NoError(t, page.Route("**/api/v1/find**", func(route playwright.Route) {
		<-release
		_ = route.Fallback()
	}))
	frame := russianWidget(t, page)

	dots := frame.Locator(`[data-testid="preloader"]`).First()
	waitVisible(t, dots)
	want := russianText(t, "auth.loading")
	eventually(t, waitTimeout, "the loading dots are not labeled in the reader's language", func() bool {
		label, err := pollAttr(dots, "aria-label")
		return err == nil && label == want
	})
	// found the way assistive technology finds them, by role and accessible name
	named := frame.GetByRole(*playwright.AriaRoleProgressbar, playwright.FrameLocatorGetByRoleOptions{
		Name: want, Exact: new(true),
	}).First()
	waitVisible(t, named)
	testid, err := pollAttr(named, "data-testid")
	require.NoError(t, err)
	assert.Equal(t, "preloader", testid, "the element named as loading is not the loading dots")
	unblock()
}
