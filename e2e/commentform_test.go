//go:build e2e

package e2e

import (
	"encoding/json"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fieldState is what the comment field holds: its text, its selection and whether it has the focus
type fieldState struct {
	Value   string `json:"value"`
	Start   int    `json:"start"`
	End     int    `json:"end"`
	Focused bool   `json:"focused"`
}

func readField(t *testing.T, field playwright.Locator) fieldState {
	t.Helper()
	raw, err := field.Evaluate(`el => JSON.stringify({
		value: el.value, start: el.selectionStart, end: el.selectionEnd, focused: el.ownerDocument.activeElement === el,
	})`, nil)
	require.NoError(t, err)
	var state fieldState
	require.NoError(t, json.Unmarshal([]byte(raw.(string)), &state))
	return state
}

// waitField waits for the field to hold the text with this selection, and the focus
func waitField(t *testing.T, field playwright.Locator, want fieldState, msg string) {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for {
		got := readField(t, field)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the field holds %+v, want %+v", msg, got, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// groupsTyping says whether the engine holds typing and an insert made after it as one undo step,
// which WebKit does on macOS and nowhere else the suite runs
func groupsTyping(engine string) bool {
	return engine == "webkit" && runtime.GOOS == "darwin"
}

// typedAlongTheWay lists every text a field held while text was typed into it one key at a time,
// from the empty field on, and then the text it was edited into
func typedAlongTheWay(text, edited string) []string {
	keys := []rune(text)
	typed := make([]string, 0, len(keys)+2)
	for i := range keys {
		typed = append(typed, string(keys[:i]))
	}
	return append(typed, text, edited)
}

// waitUndoneToTyped waits for undo to leave the field holding one of the texts typed along the way,
// with the focus, and returns that text. WebKit on macOS ends an undo step wherever its timing put
// the end, so which one is not fixed there
func waitUndoneToTyped(t *testing.T, field playwright.Locator, typed []string, msg string) string {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for {
		got := readField(t, field)
		if got.Focused && slices.Contains(typed, got.Value) {
			return got.Value
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the field holds %+v, want the focus and one of %q", msg, got, typed)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitValue waits for the field to hold the text
func waitValue(t *testing.T, field playwright.Locator, want, msg string) {
	t.Helper()
	eventually(t, waitTimeout, msg, func() bool { return readField(t, field).Value == want })
}

// TestCommentForm_CaretAndUndoSurviveTheToolbar types into the middle of the comment field and
// uses a toolbar button, in every engine. The form draws itself again on every key, and drawing
// must leave the caret where the reader put it; the toolbar's edit must stay in the browser's own
// undo history, and the text undo brings back must be the text the form sends.
//
// WebKit on macOS takes some or all of the typing before the edit back in the same step as the
// edit, as it did with the toolbar package, and where that step starts depends on timing: run
// alone, the first undo empties the field; in a loaded parallel run it took back the last key and
// the edit. There undo only has to drop the bold and leave a text typed along the way, and the
// comment is sent from every other engine and OS. Measured on a bare page with a textarea, the
// package's insert and no widget: Chromium, Firefox and WebKit on Linux (the playwright image of
// the version this module drives) take back the insert alone.
func TestCommentForm_CaretAndUndoSurviveTheToolbar(t *testing.T) {
	t.Parallel()

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		engine := page.Context().Browser().BrowserType().Name()
		frame := openURL(t, page, renderURL(t))
		signInAnon(t, page, frame, anonName("toolbar"+engine))
		form := frame.Locator(commentFormSel).First()
		field := form.Locator("textarea")

		// a marker to find the comment by, typed first, so nothing is typed after the undo
		marker := "undone " + engine + " " + runID + " "
		at := len(marker)
		require.NoError(t, field.Click())
		require.NoError(t, field.PressSequentially(marker+"helloworld"))
		for range 5 {
			require.NoError(t, field.Press("ArrowLeft"))
		}
		require.NoError(t, field.PressSequentially(" "))
		waitField(t, field, fieldState{Value: marker + "hello world", Start: at + 6, End: at + 6, Focused: true},
			"typing in the middle moved the caret")

		_, err := field.Evaluate(`(el, at) => el.setSelectionRange(at + 6, at + 11)`, at)
		require.NoError(t, err)
		bold := form.Locator(`[role="toolbar"]`).GetByRole(*playwright.AriaRoleButton,
			playwright.LocatorGetByRoleOptions{Name: "Bold", Exact: new(true)})
		require.NoError(t, bold.Click())
		waitField(t, field, fieldState{Value: marker + "hello **world**", Start: at + 8, End: at + 13, Focused: true},
			"the bold button did not wrap the selection")

		undone := fieldState{Value: marker + "hello world", Start: at + 6, End: at + 11, Focused: true}
		require.NoError(t, field.Press("ControlOrMeta+z"))
		if groupsTyping(engine) {
			undone.Value = waitUndoneToTyped(t, field, typedAlongTheWay(marker+"helloworld", marker+"hello world"),
				"undo did not take the bold back to a text typed before it")
		} else {
			waitField(t, field, undone, "undo did not take the bold back")
		}
		require.NoError(t, field.Press("ControlOrMeta+Shift+z"))
		waitValue(t, field, marker+"hello **world**", "redo did not put the bold back")
		require.NoError(t, field.Press("ControlOrMeta+z"))
		waitValue(t, field, undone.Value, "undo did not take the bold back a second time")
		if groupsTyping(engine) {
			return
		}

		// sent straight after the undo: the form has to hold what undo left, without the bold
		require.NoError(t, form.Locator(`button[type="submit"]`).Click())
		posted := comment(frame, strings.TrimSpace(marker))
		waitVisible(t, posted)
		text, err := posted.Locator(".raw-content").InnerText()
		require.NoError(t, err)
		assert.Equal(t, marker+"hello world", text)
		n, err := posted.Locator(".raw-content strong").Count()
		require.NoError(t, err)
		assert.Zero(t, n, "the comment carries the bold that undo took away")
	})
}

// toolbarFocus reads and moves the keyboard focus around the Markdown toolbar of a comment form
type toolbarFocus struct {
	page    playwright.Page
	toolbar playwright.Locator
}

// at names what has the focus: a toolbar button by its label, the toolbar itself as "toolbar",
// its file input as "file", anything else as "outside"
func (f toolbarFocus) at(t *testing.T) string {
	t.Helper()
	v, err := f.toolbar.Evaluate(`bar => {
		const el = bar.ownerDocument.activeElement;
		if (el === bar) return 'toolbar';
		if (!el || !bar.contains(el)) return 'outside';
		if (el.type === 'file') return 'file';
		return el.getAttribute('aria-label') || el.tagName.toLowerCase();
	}`, nil)
	require.NoError(t, err)
	return v.(string)
}

func (f toolbarFocus) wait(t *testing.T, want, msg string) {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for {
		got := f.at(t)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the focus is on %s, want %s", msg, got, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// press sends a key and, when it lands on the file input of the image upload, the same key
// again: that input is the toolbar's other stop when the instance takes images
func (f toolbarFocus) press(t *testing.T, key string) {
	t.Helper()
	require.NoError(t, f.page.Keyboard().Press(key))
	if f.at(t) == "file" {
		require.NoError(t, f.page.Keyboard().Press(key))
	}
}

// TestCommentForm_ToolbarKeyboard walks the Markdown toolbar with the keyboard, in every engine.
// The toolbar is one stop in the tab order, entered from either side on the button whose turn it
// is; the arrow keys, Home and End move between the buttons; Enter and Space each apply the focused
// button's Markdown once and hand the focus back to the field with the result selected. The
// buttons are real buttons, so the browser turns Enter and Space into a click: a button that
// stops taking either key fails here. A first press on a button, let go elsewhere, applies
// nothing and hands the focus to the first button, and the toolbar is still one stop from there.
func TestCommentForm_ToolbarKeyboard(t *testing.T) {
	t.Parallel()

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		engine := page.Context().Browser().BrowserType().Name()
		frame := openURL(t, page, renderURL(t))
		signInAnon(t, page, frame, anonName("tbkeys"+engine))
		form := frame.Locator(commentFormSel).First()
		field := form.Locator("textarea")
		focus := toolbarFocus{page: page, toolbar: form.Locator(`[role="toolbar"]`)}
		waitVisible(t, focus.toolbar.Locator(`[aria-label="Bold"]`))

		// backwards from the field the toolbar is entered on its first button, and the next key
		// leaves it: one stop, not one per button
		require.NoError(t, field.Click())
		focus.press(t, "Shift+Tab")
		focus.wait(t, "Heading", "Shift+Tab from the field did not enter the toolbar on its first button")
		require.NoError(t, page.Keyboard().Press("Shift+Tab"))
		focus.wait(t, "outside", "Shift+Tab from the first button did not leave the toolbar")
		require.NoError(t, page.Keyboard().Press("Tab"))
		focus.wait(t, "Heading", "Tab did not enter the toolbar on the button whose turn it is")

		for _, step := range []struct{ key, want string }{
			{"ArrowRight", "Bold"},
			{"End", "Numbered list"},
			{"ArrowRight", "Heading"},
			{"ArrowLeft", "Numbered list"},
			{"Home", "Heading"},
			{"ArrowRight", "Bold"},
		} {
			require.NoError(t, page.Keyboard().Press(step.key))
			focus.wait(t, step.want, step.key+" moved the focus elsewhere")
		}
		focus.press(t, "Tab")
		assert.Equal(t, "outside", focus.at(t), "Tab from a button stopped on another part of the toolbar")

		// each key, on the button the arrows left the turn with, applies bold once to the selection
		for _, key := range []string{"Enter", "Space"} {
			t.Run(key, func(t *testing.T) {
				require.NoError(t, field.Fill("hello world"))
				_, err := field.Evaluate(`el => { el.focus(); el.setSelectionRange(6, 11); }`, nil)
				require.NoError(t, err)
				focus.press(t, "Shift+Tab")
				focus.wait(t, "Bold", "Shift+Tab from the field did not return to the button whose turn it is")
				require.NoError(t, page.Keyboard().Press(key))
				waitField(t, field, fieldState{Value: "hello **world**", Start: 8, End: 13, Focused: true},
					key+" on the bold button did not wrap the selection once")
			})
		}

		// in a reply form nothing has focused yet, a press on a button let go over the field applies
		// nothing. Whether the engine focuses the pressed button or the toolbar, the toolbar hands
		// the focus to its first button, as the elements before these buttons did, and is one stop
		// from there: Shift+Tab leaves it and Tab comes back to the first button. The first button
		// is pressed as well as another, since there the focus does not move
		for _, label := range []string{"Italic", "Heading"} {
			t.Run("abandoned press on "+label, func(t *testing.T) {
				text := "toolbar press " + label + " " + engine + " " + runID
				require.NoError(t, field.Fill(text))
				require.NoError(t, form.Locator(`button[type="submit"]`).Click())
				posted := comment(frame, text)
				waitVisible(t, posted)
				require.NoError(t, posted.Locator(`button:text-is("Reply")`).Click())
				reply := posted.Locator(commentFormSel)
				replyField := reply.Locator("textarea")
				waitVisible(t, replyField)
				inReply := toolbarFocus{page: page, toolbar: reply.Locator(`[role="toolbar"]`)}
				require.NoError(t, inReply.toolbar.Locator(`[aria-label="`+label+`"]`).Hover())
				require.NoError(t, page.Mouse().Down())
				require.NoError(t, replyField.Hover())
				require.NoError(t, page.Mouse().Up())
				value, err := replyField.InputValue()
				require.NoError(t, err)
				assert.Empty(t, value, "a press let go outside the button applied it")

				inReply.wait(t, "Heading", "the press did not hand the focus to the first button")
				require.NoError(t, page.Keyboard().Press("Shift+Tab"))
				inReply.wait(t, "outside", "Shift+Tab after an abandoned press stopped in the toolbar")
				require.NoError(t, page.Keyboard().Press("Tab"))
				inReply.wait(t, "Heading", "Tab after an abandoned press did not come back to the first button")
			})
		}
	})
}

// enableEmoji turns the emoji completion on for one page: the stack runs without the option, and
// the server's answer is changed for this page alone
func enableEmoji(t *testing.T, page playwright.Page) {
	t.Helper()
	require.NoError(t, page.Route("**/api/v1/config?**", func(route playwright.Route) {
		resp, err := route.Fetch()
		if err != nil {
			_ = route.Abort()
			return
		}
		var config map[string]any
		body, err := resp.Body()
		if err != nil || json.Unmarshal(body, &config) != nil {
			_ = route.Fulfill(playwright.RouteFulfillOptions{Response: resp})
			return
		}
		config["emoji_enabled"] = true
		changed, _ := json.Marshal(config)
		_ = route.Fulfill(playwright.RouteFulfillOptions{Response: resp, Body: string(changed)})
	}))
}

// TestCommentForm_EmojiListSurvivesARedraw covers the emoji list while the form draws itself again
// from outside, as it does on any change to the widget's state. The list sits beside the field in
// a wrapper whose children the form sets on every draw, so the form has to keep the open list
// there: dropped, it would vanish while the completion still takes Enter for it. A theme switch
// on the host page is the change used, since it draws the whole widget again and changes no text
func TestCommentForm_EmojiListSurvivesARedraw(t *testing.T) {
	t.Parallel()

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		engine := page.Context().Browser().BrowserType().Name()
		enableEmoji(t, page)
		frame := openURL(t, page, renderURL(t))
		signInAnon(t, page, frame, anonName("emojiredraw"+engine))
		form := frame.Locator(commentFormSel).First()
		field := form.Locator("textarea")

		require.NoError(t, field.Click())
		require.NoError(t, field.PressSequentially("hi :smi"))
		options := form.Locator(`[role="option"]`)
		waitVisible(t, options.First())
		first, err := options.First().GetAttribute("data-value")
		require.NoError(t, err)

		_, err = page.Evaluate(`() => window.REMARK42.changeTheme('dark')`)
		require.NoError(t, err)
		// set in the same handler that draws the widget again
		waitVisible(t, frame.Locator("body.dark"))

		n, err := options.Count()
		require.NoError(t, err)
		require.NotZero(t, n, "the open list went when the form drew itself again")
		require.NoError(t, field.Press("Enter"))
		completed := "hi :" + first + ": "
		waitField(t, field, fieldState{Value: completed, Start: len(completed), End: len(completed), Focused: true},
			"Enter did not put the selected name in after the redraw")
	})
}

// TestCommentForm_EmojiCompletionInsertsWhatIsSent turns the emoji completion on for one page and
// completes a name from the list, in every engine. The list has to open under the field, move with
// the arrows and put the chosen name in on Enter, and the comment sent right after a completion has
// to carry it. Undo and redo then have to take a completion back and put it back; WebKit on macOS
// takes some or all of the typing before the completion back with it, as it does for the toolbar,
// so there undo only has to leave a text typed along the way.
func TestCommentForm_EmojiCompletionInsertsWhatIsSent(t *testing.T) {
	t.Parallel()

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		engine := page.Context().Browser().BrowserType().Name()
		enableEmoji(t, page)
		frame := openURL(t, page, renderURL(t))
		signInAnon(t, page, frame, anonName("emoji"+engine))
		form := frame.Locator(commentFormSel).First()
		field := form.Locator("textarea")

		// a marker to find the comment by, typed first, so nothing is typed after the completion;
		// the name goes on the second line, where the list has to follow the caret
		marker := "emoji " + engine + " " + runID
		prefix := marker + "\nhi :"
		require.NoError(t, field.Click())
		require.NoError(t, field.PressSequentially(marker))
		require.NoError(t, field.Press("Enter"))
		require.NoError(t, field.PressSequentially("hi :smi"))
		options := form.Locator(`[role="option"]`)
		waitVisible(t, options.First())
		names, err := options.EvaluateAll(`items => items.map((item) => item.dataset.value)`)
		require.NoError(t, err)
		list, ok := names.([]any)
		require.True(t, ok)
		require.GreaterOrEqual(t, len(list), 2, "fewer than two names start with smi")
		selected, err := options.First().GetAttribute("aria-selected")
		require.NoError(t, err)
		assert.Equal(t, "true", selected, "the first name is not selected")

		// what assistive technology reads: a named listbox of options, each with an id, and the field
		// naming the selected one
		aria, err := field.Evaluate(`field => {
			const list = document.getElementById(field.getAttribute('aria-controls'));
			const options = list ? [...list.querySelectorAll('[role="option"]')] : [];
			const active = field.getAttribute('aria-activedescendant') || '';
			const named = active ? document.getElementById(active) : null;
			return JSON.stringify({
				found: list !== null,
				role: list ? list.getAttribute('role') : null,
				name: list ? list.getAttribute('aria-label') : null,
				ids: options.length > 0 && options.every((o) => o.id !== '') && new Set(options.map((o) => o.id)).size === options.length,
				active: named !== null && named.getAttribute('aria-selected') === 'true' && options.includes(named),
			});
		}`, nil)
		require.NoError(t, err)
		var a11y struct {
			Found  bool
			Role   string
			Name   string
			IDs    bool
			Active bool
		}
		require.NoError(t, json.Unmarshal([]byte(aria.(string)), &a11y))
		require.True(t, a11y.Found, "the field's aria-controls names no list")
		assert.Equal(t, "listbox", a11y.Role, "the list is not a listbox")
		assert.Equal(t, "Emoji suggestions", a11y.Name, "the list has no name")
		assert.True(t, a11y.IDs, "the options have no ids of their own")
		assert.True(t, a11y.Active, "aria-activedescendant does not name the selected option")

		// the list opens under the second line, at the colon, where it would not be if nothing
		// placed it: its stylesheet puts it at the field's corner
		fieldBox, err := field.BoundingBox()
		require.NoError(t, err)
		listBox, err := form.Locator(`ul:has([role="option"])`).BoundingBox()
		require.NoError(t, err)
		// where the caret after the colon is drawn: past the field's padding, the width of "hi :" in
		// its font, and the bottom of the second line
		raw, err := field.Evaluate(`el => {
			const style = getComputedStyle(el);
			const context = document.createElement('canvas').getContext('2d');
			context.font = style.font;
			return JSON.stringify({
				line: parseFloat(style.lineHeight),
				top: parseFloat(style.paddingTop) + parseFloat(style.borderTopWidth),
				left: parseFloat(style.paddingLeft) + parseFloat(style.borderLeftWidth),
				text: context.measureText('hi :').width,
			});
		}`, nil)
		require.NoError(t, err)
		var metrics struct{ Line, Top, Left, Text float64 }
		require.NoError(t, json.Unmarshal([]byte(raw.(string)), &metrics))
		wantX := fieldBox.X + metrics.Left + metrics.Text
		wantY := fieldBox.Y + metrics.Top + 2*metrics.Line
		assert.InDelta(t, wantX, listBox.X, 6, "the list is not at the colon")
		assert.InDelta(t, wantY, listBox.Y, metrics.Line/2, "the list is not under the second line")

		require.NoError(t, field.Press("ArrowDown"))
		require.NoError(t, field.Press("Enter"))
		second := list[1].(string)
		completed := prefix + second + ": "
		waitField(t, field, fieldState{Value: completed, Start: len(completed), End: len(completed), Focused: true},
			"Enter did not put the second name in")
		waitHidden(t, options.First(), "the list stayed open after the completion")

		// sent at once, before anything else touches the field: the form has to hold what the
		// completion put in
		require.NoError(t, form.Locator(`button[type="submit"]`).Click())
		posted := comment(frame, marker)
		waitVisible(t, posted)
		text, err := posted.Locator(".raw-content").InnerText()
		require.NoError(t, err)
		assert.Equal(t, marker+" hi :"+second+":", strings.Join(strings.Fields(text), " "))

		// a second completion, which undo takes back and redo puts back. It is made on a new page:
		// once the form has emptied the field from script, the undo history of WebKit on macOS no
		// longer matches the text, with the package as without it
		waitValue(t, field, "", "the field was not emptied once the comment was sent")
		frame = reload(t, page)
		form = frame.Locator(commentFormSel).First()
		field = form.Locator("textarea")
		options = form.Locator(`[role="option"]`)
		require.NoError(t, field.Click())
		require.NoError(t, field.PressSequentially("again :smi"))
		waitVisible(t, options.First())
		require.NoError(t, field.Press("Enter"))
		again := "again :" + list[0].(string) + ": "
		waitValue(t, field, again, "Enter did not put the first name in")
		require.NoError(t, field.Press("ControlOrMeta+z"))
		if groupsTyping(engine) {
			waitUndoneToTyped(t, field, typedAlongTheWay("again :smi", "again :smi"),
				"undo did not take the completion back to a text typed before it")
		} else {
			waitValue(t, field, "again :smi", "undo did not take the completion back")
		}
		require.NoError(t, field.Press("ControlOrMeta+Shift+z"))
		waitValue(t, field, again, "redo did not put the completion back")
	})
}
