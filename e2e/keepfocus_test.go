//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The cases here cover a reader on the keyboard or a screen reader after they press a control that
// goes away or cannot be pressed again: the focus has to stay where they are, or move to where the
// widget sent them, and never drop to the top of the frame, where they start over.

// focused describes the element that has the focus in the frame, as the cases below compare it:
// its tag, its text or title, and the comment it is in. An empty answer is the frame's body
func focused(t *testing.T, frame playwright.FrameLocator) string {
	t.Helper()
	got, err := frame.Locator("body").Evaluate(`() => {
		const el = document.activeElement;
		if (!el || el === document.body) return '';
		const article = el.closest('article');
		const where = article ? ' in ' + (article.querySelector('.comment-text')?.textContent ?? '').trim() : '';
		return el.tagName.toLowerCase() + ':' + (el.getAttribute('title') || el.textContent || '').trim() + where;
	}`, nil)
	require.NoError(t, err)
	s, _ := got.(string)
	return s
}

// waitFocused waits until the element with the focus in the frame is described as want
func waitFocused(t *testing.T, frame playwright.FrameLocator, want, msg string) {
	t.Helper()
	var last string
	for deadline := time.Now().Add(waitTimeout); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if last = focused(t, frame); last == want {
			return
		}
	}
	t.Fatalf("%s: the focus is on %q, wanted %q", msg, last, want)
}

// TestA11y_VoteKeepsTheFocus covers a vote cast from the keyboard: the button cannot vote again, and
// it used to be disabled for that, which drops the focus to the frame's body. It says it is
// unavailable instead, keeps the focus, and ignores a press, both while the vote is sent and after.
// The requests are counted: a second vote the server refused would leave the same score
func TestA11y_VoteKeepsTheFocus(t *testing.T) {
	t.Parallel()

	text := "a vote from the keyboard " + runID
	voter, voterFrame, target := voteScenario(t, "a11yfocusvote", text)
	// the requests by the vote they carry, a query parameter: an up vote and a down vote
	var votes, ups, downs atomic.Int32
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	require.NoError(t, voter.Route("**/api/v1/vote/**", func(route playwright.Route) {
		switch {
		case strings.Contains(route.Request().URL(), "vote=-1"):
			downs.Add(1)
		case strings.Contains(route.Request().URL(), "vote=1"):
			ups.Add(1)
		}
		if votes.Add(1) == 1 {
			<-release
		}
		_ = route.Continue()
	}))

	up := target.Locator(`button[title="Vote up"]`)
	down := target.Locator(`button[title="Vote down"]`)
	require.NoError(t, up.Focus())
	require.NoError(t, voter.Keyboard().Press("Enter"))
	eventually(t, waitTimeout, "the vote was not sent", func() bool { return votes.Load() == 1 })
	waitFocused(t, voterFrame, "button:Vote up in "+text, "the vote took the focus off its button while it was sent")
	// pressed again while the vote is sent
	require.NoError(t, voter.Keyboard().Press("Enter"))
	unblock()
	waitText(t, score(voterFrame, text), "1", "the vote from the keyboard did not count")
	// settled: the upvote holds, so Vote down is available again and Vote up is not
	eventually(t, waitTimeout, "the vote did not settle", func() bool {
		u, uerr := pollAttr(up, "aria-disabled")
		d, derr := down.GetAttribute("aria-disabled")
		return uerr == nil && derr == nil && u == "true" && d == ""
	})
	waitFocused(t, voterFrame, "button:Vote up in "+text, "the vote took the focus off its button once it settled")
	// pressed again once it settled. Vote down is pressed after it, and its request is sent after any the
	// second press of Vote up would send, so once it is in, the count says whether Vote up sent one
	require.NoError(t, voter.Keyboard().Press("Enter"))
	require.NoError(t, down.Focus())
	_, err := voter.ExpectResponse(regexp.MustCompile(`/api/v1/vote/.*[?&]vote=-1`), func() error {
		return voter.Keyboard().Press("Enter")
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "Vote down sent no vote, so the count below says nothing")
	assert.EqualValues(t, 1, ups.Load(), "an unavailable Vote up sent another vote")
	assert.EqualValues(t, 1, downs.Load(), "Vote down sent other than one vote")
}

// TestA11y_SendingClosesTheEmojiList covers the field while a comment is sent with the shortcut: it keeps
// the focus and is read-only, so no blur closes the emoji list that was open. The send closes it, or a
// Tab after it puts the old choice into the emptied field. Undo, which a read-only field reports as input,
// does not open it again
func TestA11y_SendingClosesTheEmojiList(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	enableEmoji(t, page)
	frame := openURL(t, page, renderURL(t))
	signInAnon(t, page, frame, anonName("a11yfocusemoji"))
	form := frame.Locator(commentFormSel).First()
	field := form.Locator("textarea")

	marker := "sent with the emoji list open " + runID
	require.NoError(t, field.Click())
	require.NoError(t, field.PressSequentially(marker+" :smi"))
	waitVisible(t, form.Locator(`[role="option"]`).First())
	release := holdRequests(t, page, "**/api/v1/comment?**")
	// the shortcut the list leaves alone: Command on a Mac, where it takes Control for its own moves
	require.NoError(t, field.Press("ControlOrMeta+Enter"))
	waitHidden(t, form.Locator(`[role="option"]`).First(), "the emoji list stayed open while the comment was sent")
	require.NoError(t, field.Press("ControlOrMeta+z"))
	n, err := form.Locator(`[role="option"]`).Count()
	require.NoError(t, err)
	assert.Zero(t, n, "undo opened the emoji list while the comment was sent")
	release()
	waitVisible(t, comment(frame, marker))

	waitFocused(t, frame, "textarea:", "sending took the focus off the field")
	n, err = form.Locator(`[role="option"]`).Count()
	require.NoError(t, err)
	assert.Zero(t, n, "the emoji list stayed open over the sent comment")
	require.NoError(t, page.Keyboard().Press("Tab"))
	v, err := field.InputValue()
	require.NoError(t, err)
	assert.Empty(t, v, "Tab after sending put an emoji into the empty field")
}

// TestA11y_UploadClosesTheEmojiList covers an image pasted while the emoji list is open: the field keeps the
// focus and is read-only while the image uploads, so the upload closes the list. Left open, Tab or Enter would
// put an emoji into the text while the upload's placeholder waits at a fixed place in it
func TestA11y_UploadClosesTheEmojiList(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	// a reader who may upload images, which anonymous readers may not, signs in on the stack's name, which
	// only the browser resolves: the config is changed through the probe's address
	rewritten := configWith(t, page, baseURL, probeURL, map[string]any{"emoji_enabled": true})
	frame := openThread(t, page)
	require.True(t, rewritten.Load(), "the widget loaded without asking for the config this case changes")
	signInDev(t, page, frame)
	form := frame.Locator(commentFormSel).First()
	field := form.Locator("textarea")

	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	held := make(chan struct{}, 1)
	require.NoError(t, page.Route("**/api/v1/picture**", func(route playwright.Route) {
		select {
		case held <- struct{}{}:
		default:
		}
		<-release
		_ = route.Continue()
	}))

	require.NoError(t, field.Click())
	require.NoError(t, field.PressSequentially("an image and :smi"))
	waitVisible(t, form.Locator(`[role="option"]`).First())
	_, err := field.Evaluate(`(el) => {
		const data = new DataTransfer();
		data.items.add(new File([new Uint8Array([137, 80, 78, 71])], 'pasted.png', { type: 'image/png' }));
		el.dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }));
	}`, nil)
	require.NoError(t, err)
	select {
	case <-held:
	case <-time.After(waitTimeout):
		t.Fatal("the pasted image was not uploaded")
	}

	n, err := form.Locator(`[role="option"]`).Count()
	require.NoError(t, err)
	assert.Zero(t, n, "the emoji list stayed open while the image uploaded")
	before, err := field.InputValue()
	require.NoError(t, err)
	require.NoError(t, field.Press("Tab"))
	after, err := field.InputValue()
	require.NoError(t, err)
	assert.Equal(t, before, after, "Tab during the upload put an emoji into the text")

	// nor does the toolbar change the text the placeholder waits in, or the selection: with the caret inside a
	// word, Bold would select the whole word to wrap it
	_, err = field.Evaluate(`el => el.setSelectionRange(4, 4)`, nil)
	require.NoError(t, err)
	require.NoError(t, form.Locator(`button[title="Bold"]`).Click())
	after, err = field.InputValue()
	require.NoError(t, err)
	assert.Equal(t, before, after, "Bold during the upload changed the text")
	selection, err := field.Evaluate(`el => [el.selectionStart, el.selectionEnd]`, nil)
	require.NoError(t, err)
	got, _ := json.Marshal(selection)
	assert.JSONEq(t, `[4,4]`, string(got), "Bold during the upload changed the selection")
}

// TestA11y_PasteWhileSendingStartsNoUpload covers an image pasted into the field while a comment is sent:
// the field is read-only and keeps the focus, and the paste starts no upload into a text the send is
// about to clear
func TestA11y_PasteWhileSendingStartsNoUpload(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)
	field := frame.Locator(commentFormSel).First().Locator("textarea")

	var uploads atomic.Int32
	require.NoError(t, page.Route("**/api/v1/picture**", func(route playwright.Route) {
		uploads.Add(1)
		_ = route.Continue()
	}))
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	held := make(chan struct{}, 1)
	require.NoError(t, page.Route("**/api/v1/comment?**", func(route playwright.Route) {
		if route.Request().Method() == http.MethodPost {
			held <- struct{}{}
			<-release
		}
		_ = route.Continue()
	}))

	marker := "sent while an image is pasted " + runID
	require.NoError(t, field.Fill(marker))
	require.NoError(t, field.Press("Control+Enter"))
	select {
	case <-held:
	case <-time.After(waitTimeout):
		t.Fatal("the comment was not sent")
	}
	paste := func() error {
		_, err := field.Evaluate(`(el) => {
			const data = new DataTransfer();
			data.items.add(new File([new Uint8Array([137, 80, 78, 71])], 'pasted.png', { type: 'image/png' }));
			el.dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }));
		}`, nil)
		return err
	}
	require.NoError(t, paste())
	unblock()
	waitVisible(t, comment(frame, marker))
	assert.Zero(t, uploads.Load(), "an image pasted while the comment was sent was uploaded")

	// the same paste into the field once the send is over does upload, so the count above can tell
	_, err := page.ExpectRequest("**/api/v1/picture**", paste,
		playwright.PageExpectRequestOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "a paste into the idle field started no upload, so the count above says nothing")
}

// TestA11y_RedrawnFormLeavesTheFocus covers a reply form that is open while its comment is drawn again,
// as a change of sort does: the form comes back, and the focus stays where the reader put it
func TestA11y_RedrawnFormLeavesTheFocus(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("a11yfocusredraw"))
	parent := "a comment with a reply form open " + runID
	postComment(t, frame, parent)
	require.NoError(t, actions(frame, parent).Locator(`button:has-text("Reply")`).Click())
	replyForm(t, frame)

	picker := frame.Locator(".sort-picker select")
	require.NoError(t, picker.Focus())
	_, err := page.ExpectResponse("**/api/v1/find**", func() error {
		setSort(t, frame, sortOldestFirst)
		return nil
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	replyForm(t, frame)
	eventually(t, waitTimeout, "the reply form drawn again took the focus from the sort picker", func() bool {
		return strings.HasPrefix(focused(t, frame), "select:")
	})
}

// TestA11y_ClosingAFormGivesTheFocusBack covers the reply and edit forms, which go once the text is
// sent: the focus they had goes back to the button that opened them. The main form stays, and the
// field keeps the focus while the comment is sent and after it
func TestA11y_ClosingAFormGivesTheFocusBack(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("a11yfocusform"))

	main := frame.Locator(commentFormSel).First()
	parent := "a comment sent with the shortcut " + runID
	field := main.Locator("textarea")
	require.NoError(t, field.Fill(parent))
	require.NoError(t, field.Press("Control+Enter"))
	waitVisible(t, comment(frame, parent))
	waitFocused(t, frame, "textarea:", "sending from the main form took the focus off its field")

	reply := actions(frame, parent).Locator(`button:has-text("Reply")`)
	require.NoError(t, reply.Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	form := replyForm(t, frame)
	waitFocused(t, frame, "textarea: in "+parent, "Reply pressed from the keyboard did not move the focus to the field")
	answer := "a reply sent from the keyboard " + runID
	require.NoError(t, page.Keyboard().Type(answer))
	require.NoError(t, form.Locator(`button[type="submit"]`).Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	waitVisible(t, comment(frame, answer))
	waitFocused(t, frame, "button:Reply in "+parent, "the focus did not come back to Reply once the reply was sent")

	edit := actions(frame, answer).Locator(`button:has-text("Edit")`)
	require.NoError(t, edit.Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	edited := answer + " and edited"
	editForm := replyForm(t, frame)
	require.NoError(t, editForm.Locator("textarea").Fill(edited))
	require.NoError(t, editForm.Locator("textarea").Press("Control+Enter"))
	waitVisible(t, comment(frame, edited))
	waitFocused(t, frame, "button:Edit in "+edited, "the focus did not come back to Edit once the edit was saved")
}

// TestA11y_SigningInAndOutKeepsTheFocusInTheWidget covers the sign-in form, which goes once the
// reader is signed in, and the sign-out button, which goes once they are out. Signing in from the
// keyboard leads on to the comment field; signing out, to the next control, which is the sign-in
// button of the form
func TestA11y_SigningInAndOutKeepsTheFocusInTheWidget(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	pauseForAuthLimit()
	require.NoError(t, frame.Locator(".auth-button").Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	waitVisible(t, frame.Locator(".auth-dropdown"))
	tab := frame.Locator(`label[for="form-provider-anonymous"]`)
	if n, err := tab.Count(); err == nil && n > 0 {
		require.NoError(t, tab.Click())
	}
	name := frame.Locator(".auth-input-username")
	require.NoError(t, name.Fill(anonName("a11yfocussignin")))
	_, err := page.ExpectResponse("**/auth/anonymous/login**", func() error {
		return name.Press("Enter")
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	waitVisible(t, frame.Locator(`[title="Open your profile"]`))
	waitFocused(t, frame, "textarea:", "signing in from the keyboard did not lead on to the comment field")

	// the sign-in is spent: a later redraw with nothing focused leaves the focus where it is. A theme
	// change draws the whole widget again
	_, err = frame.Locator("body").Evaluate(`() => document.activeElement && document.activeElement.blur()`, nil)
	require.NoError(t, err)
	require.Empty(t, focused(t, frame), "the field kept the focus, so the redraw below would say nothing")
	_, err = page.Evaluate(`() => window.REMARK42.changeTheme('dark')`)
	require.NoError(t, err)
	waitVisible(t, frame.Locator("body.dark"))
	assert.Empty(t, focused(t, frame), "a redraw after the sign-in moved the focus to the comment field")

	signOut := frame.Locator(`button[title="Sign out"]`)
	require.NoError(t, signOut.Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	waitVisible(t, frame.Locator(".auth-button"))
	eventually(t, waitTimeout, "signing out from the keyboard dropped the focus to the frame's body", func() bool {
		return focused(t, frame) != ""
	})
}

// TestA11y_ShowMoreMovesTheFocusToWhatItShowed covers Show more pressed from the keyboard: the threads
// it shows are drawn above it, and the button goes once there are no more, so the focus moves to the
// first thread it showed
func TestA11y_ShowMoreMovesTheFocusToWhatItShowed(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	for i := range 3 {
		seedComment(t, url, fmt.Sprintf("shown in turn %d %s", i, runID), "")
	}
	page := newPage(t)
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{"url": url, "max_shown_comments": 2})
	frame := widget(t, page)
	more := frame.GetByRole(*playwright.AriaRoleButton, playwright.FrameLocatorGetByRoleOptions{Name: "Show more"})
	waitVisible(t, more)
	require.Equal(t, 2, articleCount(t, frame), "max_shown_comments=2 did not hold the third thread back")
	require.NoError(t, more.Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	third := frame.Locator("article").Nth(2)
	waitVisible(t, third)
	eventually(t, waitTimeout, "Show more did not move the focus to the first thread it showed", func() bool {
		v, err := third.Evaluate(`el => el.contains(document.activeElement)`, nil)
		return err == nil && v == true
	})
}

// TestA11y_RetryMovesTheFocusToTheThread covers Retry pressed from the keyboard after a first load
// failed: the button goes while the thread loads, and the focus goes to the first thread
func TestA11y_RetryMovesTheFocusToTheThread(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	text := "loaded on a retry " + runID
	seedComment(t, url, text, "")
	page := newPage(t)
	stubSignedOut(t, page)
	var failing atomic.Bool
	failing.Store(true)
	require.NoError(t, page.Route("**/api/v1/find?**", func(route playwright.Route) {
		if failing.Load() {
			fulfillJSON(t, route, http.StatusInternalServerError, `{"code":0,"error":"no","details":"no"}`)
			return
		}
		_ = route.Continue()
	}))
	frame := openURL(t, page, url)
	retry := frame.Locator(`button:has-text("Retry")`)
	waitVisible(t, retry)
	failing.Store(false)
	require.NoError(t, retry.Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	waitVisible(t, comment(frame, text))
	eventually(t, waitTimeout, "Retry did not move the focus to the thread it loaded", func() bool {
		v, err := comment(frame, text).Evaluate(`el => el.contains(document.activeElement)`, nil)
		return err == nil && v == true
	})

	// a thread with no comments: the focus goes on to the widget's first control
	failing.Store(true)
	frame = openURL(t, page, threadURL(t)+"&empty=1")
	waitVisible(t, retry)
	failing.Store(false)
	require.NoError(t, retry.Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	waitHidden(t, retry, "Retry stayed after the empty thread loaded")
	eventually(t, waitTimeout, "Retry on an empty thread dropped the focus to the frame's body", func() bool {
		return focused(t, frame) != ""
	})
}

// TestA11y_EmailSubscriptionKeepsTheFocus covers the email step of the subscription panel sent
// with Enter: the field is read-only while the address is sent, and once the token step replaces it
// the focus goes to that step's field. It runs serially with the other email cases, which
// subscribe the same dev user
func TestA11y_EmailSubscriptionKeepsTheFocus(t *testing.T) {
	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	frame, email := openEmailStep(t, page)
	require.NoError(t, email.Fill(fmt.Sprintf("focus-%s-%d@example.com", runID, os.Getpid())))
	resp, err := page.ExpectResponse("**/api/v1/email/subscribe**", func() error {
		return email.Press("Enter")
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "Enter in the address field sent nothing")
	require.Equal(t, http.StatusOK, resp.Status(), "the server refused to send a verification")
	waitVisible(t, frame.Locator(`button:text-is("Back")`))
	waitFocused(t, frame, "textarea:", "the token step did not take the focus the address field had")
}

// TestA11y_FramesAreNamedInTheReadersLanguage covers the titles of the two frames, which a screen
// reader announces as the reader enters them: the page embedding the widget sets them, in the
// language of the document inside. The heading and the live region speak it too
func TestA11y_FramesAreNamedInTheReadersLanguage(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	text := "a comment whose author has a profile " + runID
	seedComment(t, url, text, "")
	page := newPage(t)
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{"url": url, "locale": "ru"})
	frame := widget(t, page)
	iframe := page.Locator("#remark42 iframe")
	eventually(t, waitTimeout, "the comments frame is not named in the reader's language", func() bool {
		v, err := pollAttr(iframe, "title")
		return err == nil && v == "Комментарии | Remark42"
	})
	waitText(t, frame.Locator("h2.root-title"), "Комментарии: 1", "the heading is not in the reader's language")

	require.NoError(t, comment(frame, text).Locator(".comment-username").Click())
	profileFrame := page.Locator(`iframe[src*="page=profile"]`)
	waitVisible(t, profileFrame)
	eventually(t, waitTimeout, "the profile frame and its dialog are not named in the reader's language", func() bool {
		title, err := pollAttr(profileFrame, "title")
		if err != nil || title != "Профиль | Remark42" {
			return false
		}
		label, err := pollAttr(page.Locator(`[role="dialog"]`), "aria-label")
		return err == nil && label == "Профиль | Remark42"
	})
}

// TestA11y_FramesAreNamedInTheReadersLanguageBeforeTheyLoad covers the name a frame gets from the page that creates
// it, which is the one VoiceOver in Safari keeps. The frames' documents are answered with an error here, so the name
// is there whatever becomes of the document
func TestA11y_FramesAreNamedInTheReadersLanguageBeforeTheyLoad(t *testing.T) {
	t.Parallel()

	failFrames := func(t *testing.T, page playwright.Page, profileOnly bool) *atomic.Bool {
		t.Helper()
		var failed atomic.Bool
		require.NoError(t, page.Route("**/web/iframe.html?**", func(route playwright.Route) {
			if !profileOnly || strings.Contains(route.Request().URL(), "page=profile") {
				failed.Store(true)
				_ = route.Fulfill(playwright.RouteFulfillOptions{Status: new(http.StatusBadGateway), Body: "Bad Gateway"})
				return
			}
			_ = route.Fallback()
		}))
		return &failed
	}

	page := newPage(t)
	failed := failFrames(t, page, false)
	embedConfig(t, page, map[string]any{"locale": "ru"})
	eventually(t, waitTimeout, "the comments frame was not asked for, so nothing failed", failed.Load)
	title, err := pollAttr(page.Locator("#remark42 iframe"), "title")
	require.NoError(t, err)
	assert.Equal(t, "Комментарии | Remark42", title, "the page created the comments frame without the reader's name for it")

	url := threadURL(t)
	text := "a comment whose author has a profile " + runID
	seedComment(t, url, text, "")
	page = newPage(t)
	stubSignedOut(t, page)
	failed = failFrames(t, page, true)
	embedConfig(t, page, map[string]any{"url": url, "locale": "ru"})
	frame := widget(t, page)
	require.NoError(t, comment(frame, text).Locator(".comment-username").Click())
	eventually(t, waitTimeout, "the profile frame was not asked for, so nothing failed", failed.Load)
	title, err = pollAttr(page.Locator(`iframe[src*="page=profile"]`), "title")
	require.NoError(t, err)
	label, err := pollAttr(page.Locator(`[role="dialog"]`), "aria-label")
	require.NoError(t, err)
	assert.Equal(t, []string{"Профиль | Remark42", "Профиль | Remark42"}, []string{title, label},
		"the page created the profile frame and its dialog without the reader's name for them")
}

// TestA11y_FoldedCommentAtTheDeepestLevelOpens covers a comment folded at the deepest level of the
// thread, where the thread above draws its replies after it: it had no control to open it from the
// keyboard, as the control was kept for the levels above. Opened, it loses the control, and the focus
// moves into the comment, or to the comment itself when the reader hid its author and it has no
// control of its own
func TestA11y_FoldedCommentAtTheDeepestLevelOpens(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	pid := ""
	ids := make([]string, 8)
	text := func(i int) string { return fmt.Sprintf("level %d %s", i, runID) }
	for i := range ids {
		pid = seedComment(t, url, text(i), pid)
		ids[i] = pid
	}
	article := func(f playwright.FrameLocator, i int) playwright.Locator {
		return f.Locator("article#remark42__comment-" + ids[i])
	}
	toggle := func(f playwright.FrameLocator) playwright.Locator {
		return f.Locator(`[role="listitem"]:has(> article#remark42__comment-` + ids[6] + `) > button.thread-collapse-button`)
	}
	// the fold as the reader left it on an earlier visit, in the widget's storage, before the widget loads
	open := func(page playwright.Page) playwright.FrameLocator {
		t.Helper()
		_, err := page.Goto(baseURL + "/web/privacy.html")
		require.NoError(t, err)
		folds, err := json.Marshal(map[string]map[string][]string{"remark": {url: {ids[6]}}})
		require.NoError(t, err)
		_, err = page.Evaluate(`(value) => localStorage.setItem('__remarkCollapsed', value)`, string(folds))
		require.NoError(t, err)
		embedConfig(t, page, map[string]any{"url": url})
		frame := widget(t, page)
		// by id: the comments of a hidden author show no text to find them by
		waitVisible(t, article(frame, 5))
		v, err := pollAttr(toggle(frame), "aria-expanded")
		require.NoError(t, err, "the comment folded at the deepest level has no control to open it")
		require.Equal(t, "false", v, "the comment at the deepest level is not folded, so there is nothing to open")
		n, err := article(frame, 7).Count()
		require.NoError(t, err)
		require.Zero(t, n, "the folded comment's reply is drawn")
		require.NoError(t, toggle(frame).Focus())
		require.NoError(t, page.Keyboard().Press("Enter"))
		waitVisible(t, article(frame, 7))
		return frame
	}

	page := newPage(t)
	stubSignedOut(t, page)
	frame := open(page)
	eventually(t, waitTimeout, "the focus left the comment that was opened", func() bool {
		v, err := article(frame, 6).Evaluate(`el => el.contains(el.ownerDocument.activeElement)`, nil)
		return err == nil && v == true
	})

	// the author hidden, the comment is one line with no control, and the comment itself takes the focus
	page.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	require.NoError(t, actions(frame, text(0)).Locator(`button:has-text("Hide")`).Click())
	waitVisible(t, article(frame, 6).GetByText("Comment by a user you have hidden"))
	frame = open(page)
	eventually(t, waitTimeout, "the focus did not go to the opened comment of the hidden author", func() bool {
		v, err := article(frame, 6).Evaluate(`el => el === el.ownerDocument.activeElement`, nil)
		return err == nil && v == true
	})
}
