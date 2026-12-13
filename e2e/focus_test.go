//go:build e2e

package e2e

import (
	"encoding/json"
	"testing"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// focusedTargetScript names the target the focus is on, if any, with how the focus shows there:
// the browser's outline, the ring a control draws for itself (for the sort picker on the box around
// its invisible select), and whether it, or the box of that select, is fully transparent once
// its transitions have run
const focusedTargetScript = `(body, targets) => {
	const el = document.activeElement;
	if (!el || el === body) return '';
	const hit = targets.find((t) => el.matches(t.selector));
	if (!hit) return '';
	// a fade the focus started is taken to its end, so what is read is where it settles
	// (one that never ends, such as a spinner's, cannot be and is left running)
	document.getAnimations().forEach((animation) => {
		try { animation.finish(); } catch (e) {}
	});
	const own = getComputedStyle(el);
	const ring = getComputedStyle(el.closest('.select') || el).boxShadow;
	let seen = true;
	for (let node = el.closest('.select') || el; node; node = node.parentElement) {
		if (parseFloat(getComputedStyle(node).opacity) === 0) seen = false;
	}
	return JSON.stringify({
		name: hit.name,
		outline: own.outlineStyle !== 'none' && parseFloat(own.outlineWidth) > 0,
		ring: ring !== '' && ring !== 'none',
		seen,
	});
}`

// TestFocus_KeyboardShowsItAndAClickDoesNot covers the focus outline, in every engine. A reader who
// moves through the widget with the keyboard has to see where they are on a link, a comment
// action, the sort picker, a vote button and the collapse toggle, while a click with the mouse
// leaves no outline behind. The vote buttons are enabled for an anonymous reader through the
// configuration the widget reads, changed for this page alone
func TestFocus_KeyboardShowsItAndAClickDoesNot(t *testing.T) {
	t.Parallel()

	for _, engine := range engines() {
		t.Run(engine, func(t *testing.T) {
			b := browserFor(t, engine)
			url := renderURL(t)

			// a thread with a reply, so it has a collapse toggle, by someone other than the reader,
			// whose own comments take no votes
			author := newPageOn(t, b)
			authorFrame := openURL(t, author, url)
			signInAnon(t, author, authorFrame, anonName("focusauthor"+engine))
			text := "focus " + engine + " " + runID
			postComment(t, authorFrame, text)
			require.NoError(t, actions(authorFrame, text).Locator(`button:has-text("Reply")`).Click())
			submitForm(t, replyForm(t, authorFrame), "focus reply "+engine+" "+runID)
			waitVisible(t, comment(authorFrame, "focus reply "+engine))

			page := newPageOn(t, b)
			require.NoError(t, page.Route("**/api/v1/config?**", func(route playwright.Route) {
				resp, err := route.Fetch()
				if err != nil {
					_ = route.Abort()
					return
				}
				var config map[string]any
				body, bodyErr := resp.Body()
				if bodyErr != nil || json.Unmarshal(body, &config) != nil {
					_ = route.Fulfill(playwright.RouteFulfillOptions{Response: resp})
					return
				}
				config["anon_vote"] = true
				changed, _ := json.Marshal(config)
				_ = route.Fulfill(playwright.RouteFulfillOptions{Response: resp, Body: string(changed)})
			}))
			frame := openURL(t, page, url)
			signInAnon(t, page, frame, anonName("focusreader"+engine))
			waitVisible(t, comment(frame, "focus reply "+engine))
			waitVisible(t, frame.Locator(`button[title="Vote up"]:not([aria-disabled="true"])`).First())

			// each target has to show its focus. The comment action and the sort picker draw a ring
			// of their own, which they did before the outline came back too
			targets := []map[string]string{
				{"name": "the footer link", "selector": `.root-copyright a`},
				{"name": "a comment action", "selector": `.comment-actions > button`},
				{"name": "a comment action shown on hover", "selector": `.comment-actions-additional button`},
				{"name": "the sort picker", "selector": `.sort-picker select`},
				{"name": "a vote button", "selector": `button[title="Vote up"], button[title="Vote down"]`},
				{"name": "the collapse toggle", "selector": collapseToggleSel},
			}
			// the form playwright hands to a script: plain values
			scriptTargets := make([]any, 0, len(targets))
			for _, tc := range targets {
				scriptTargets = append(scriptTargets, map[string]any{"name": tc["name"], "selector": tc["selector"]})
			}
			type focusSeen struct {
				Name                string
				Outline, Ring, Seen bool
			}
			reached := map[string]focusSeen{}
			// Tab from the top of the host page through the widget, noting how the focus shows on
			// each target it lands on
			_, err := page.Evaluate(`() => document.activeElement && document.activeElement.blur()`)
			require.NoError(t, err)
			for range 300 {
				require.NoError(t, page.Keyboard().Press(tabKey(engine)))
				v, evalErr := frame.Locator("body").Evaluate(focusedTargetScript, scriptTargets)
				if evalErr != nil {
					continue
				}
				s, _ := v.(string)
				var got focusSeen
				if s == "" || json.Unmarshal([]byte(s), &got) != nil {
					continue
				}
				if _, seen := reached[got.Name]; !seen {
					reached[got.Name] = got
				}
				if len(reached) == len(targets) {
					break
				}
			}
			for _, tc := range targets {
				got, ok := reached[tc["name"]]
				require.True(t, ok, "Tab never reached %s, only %v", tc["name"], reached)
				assert.True(t, got.Seen, "%s is invisible when reached with the keyboard", tc["name"])
				assert.True(t, got.Outline || got.Ring, "%s shows no focus when reached with the keyboard", tc["name"])
			}

			// a control that draws its own focus ring shows it alone, without the browser's outline on
			// top. The sign-out button is focused directly after the Tab presses, so the browsers take
			// the focus as the keyboard's
			signOut := frame.Locator(`[title="Sign out"]`)
			require.NoError(t, signOut.Focus())
			v, err := frame.Locator("body").Evaluate(focusedTargetScript, []any{map[string]any{"name": "sign out", "selector": `[title="Sign out"]`}})
			require.NoError(t, err)
			var ring focusSeen
			require.NoError(t, json.Unmarshal([]byte(v.(string)), &ring))
			assert.True(t, ring.Ring && !ring.Outline, "the sign-out button has to show its own ring alone, got outline %v and ring %v",
				ring.Outline, ring.Ring)

			// a click leaves no outline on the toggle. Chromium and Firefox put the focus on a button
			// that is clicked, which is the case this is about; Safari does not, so there the click
			// leaves it unfocused and with no outline either way
			toggle := frame.Locator(collapseToggleSel).First()
			require.NoError(t, toggle.Click())
			focused, err := toggle.Evaluate(`el => el === document.activeElement`, nil)
			require.NoError(t, err)
			if engine != "webkit" {
				require.Equal(t, true, focused, "the click did not focus the collapse toggle, so the check below proves nothing")
			}
			outline, err := toggle.Evaluate(`el => getComputedStyle(el).outlineStyle`, nil)
			require.NoError(t, err)
			assert.Equal(t, "none", outline, "a click with the mouse left an outline on the collapse toggle")
		})
	}
}

// collapseToggleSel is the control that collapses a thread: a button that says whether the thread
// is open, a direct child of its list item, whatever its class
const collapseToggleSel = `[role="listitem"] > button[aria-expanded]`

// tabKey is the key that moves the focus to the next control. WebKit on macOS skips links on a
// plain Tab, as Safari does unless the reader turns that on, and Option-Tab is how its readers reach
// them
func tabKey(engine string) string {
	if engine == "webkit" {
		return "Alt+Tab"
	}
	return "Tab"
}
