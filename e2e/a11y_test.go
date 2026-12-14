//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The cases here cover what a screen reader and the keyboard get from the widget beyond what the
// page shows: names, the heading and the landmarks, the live region, and the profile as a modal
// dialog that gives the focus back when it closes.

// TestA11y_NamesHeadingAndLandmarks covers the structure a screen reader navigates by: the
// heading with the count, which follows a comment the reader posts; the comment field's name,
// which is a label and not the placeholder alone; the footer line, which claims no landmark of
// the page it is on; the header of each comment with its time; and the votes, a block that holds
// blocks
func TestA11y_NamesHeadingAndLandmarks(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)

	heading := frame.Locator("h2.root-title")
	eventually(t, waitTimeout, "an empty thread is not headed with its count", func() bool {
		got, herr := heading.TextContent()
		return herr == nil && got == "Comments: 0"
	})

	field := frame.GetByLabel("Your comment", playwright.FrameLocatorGetByLabelOptions{Exact: new(true)})
	n, err := field.Count()
	require.NoError(t, err)
	require.Equal(t, 1, n, "the comment field has no label of its own")
	tagName, err := field.Evaluate(`el => el.tagName`, nil)
	require.NoError(t, err)
	assert.Equal(t, "TEXTAREA", tagName, "the label names something other than the comment field")

	landmarks, err := frame.Locator(`[role="contentinfo"], footer`).Count()
	require.NoError(t, err)
	assert.Zero(t, landmarks, "the widget's footer line claims the page's footer landmark")
	waitVisible(t, frame.Locator(".root-copyright a"))

	reader := anonName("a11ynames")
	signInAnon(t, page, frame, reader)
	posted := "a comment with a header " + runID
	postComment(t, frame, posted)
	eventually(t, waitTimeout, "the heading did not count the comment the reader posted", func() bool {
		got, cerr := heading.TextContent()
		return cerr == nil && got == "Comments: 1"
	})

	// each form has a name of its own: two forms of one name are two landmarks nobody can tell apart
	require.NoError(t, actions(frame, posted).Locator(`button:has-text("Reply")`).Click())
	waitVisible(t, frame.Locator(`form[aria-label="Reply"]`))
	forms, err := frame.Locator(`form[aria-label="New comment"]`).Count()
	require.NoError(t, err)
	assert.Equal(t, 1, forms, "the main form is not the one form named New comment")

	// author and time in the comment's header, inside a div: search engines read data-nosnippet,
	// which keeps them out of snippets, on a div, a span or a section only
	header := comment(frame, posted).Locator(":scope > header > div.comment-info[data-nosnippet]")
	waitVisible(t, header.Locator("time"))
	name, err := header.Locator(".comment-username").TextContent()
	require.NoError(t, err)
	assert.Equal(t, reader, name, "the author's name is outside the part kept out of search snippets")
	tag, err := comment(frame, posted).Locator(".comment-votes").Evaluate(`el => el.tagName`, nil)
	require.NoError(t, err)
	assert.Equal(t, "DIV", tag, "the votes are an inline element holding blocks")
}

// TestA11y_CollapseToggleIsAButtonBeforeTheReplies covers the control that folds a thread: a
// button, met after the comment and before its replies when reading or moving with the keyboard,
// at least 24 pixels a side, and one that keeps the focus when it is pressed from the keyboard. A
// comment with no replies has none
func TestA11y_CollapseToggleIsAButtonBeforeTheReplies(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("a11ytoggle"))
	parent := "a parent to fold " + runID
	postComment(t, frame, parent)
	leaf := "a comment with nothing to fold " + runID
	postComment(t, frame, leaf)
	require.NoError(t, actions(frame, parent).Locator(`button:has-text("Reply")`).Click())
	reply := "a reply under the fold " + runID
	submitForm(t, replyForm(t, frame), reply)
	waitVisible(t, comment(frame, reply))

	// by the comment's id: a folded comment shows no text to find it by
	parentID, err := comment(frame, parent).GetAttribute("id")
	require.NoError(t, err)
	item := frame.Locator(`[role="listitem"]:has(> article#` + parentID + `)`)
	order, err := item.Evaluate(`el => Array.from(el.children).map((c) => c.tagName.toLowerCase() + (c.getAttribute('role') ? '[' + c.getAttribute('role') + ']' : ''))`, nil)
	require.NoError(t, err)
	raw, _ := json.Marshal(order)
	assert.Equal(t, `["article","button","div[list]","div"]`, string(raw),
		"the toggle is not a button between the comment and its replies")

	toggle := item.Locator(":scope > button.thread-collapse-button")
	box, err := toggle.BoundingBox()
	require.NoError(t, err)
	require.NotNil(t, box)
	assert.GreaterOrEqual(t, box.Width, 24.0, "the toggle is narrower than 24 pixels")
	assert.GreaterOrEqual(t, box.Height, 24.0, "the toggle is lower than 24 pixels")

	leafItem := frame.Locator(`[role="listitem"]`).Filter(playwright.LocatorFilterOptions{Has: comment(frame, leaf)}).First()
	folds, err := leafItem.Locator(":scope > button, :scope > .thread-collapse").Count()
	require.NoError(t, err)
	assert.Zero(t, folds, "a comment with no replies has a control that folds nothing")

	require.NoError(t, toggle.Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	eventually(t, waitTimeout, "Enter on the toggle did not fold the thread", func() bool {
		v, aerr := pollAttr(toggle, "aria-expanded")
		return aerr == nil && v == "false"
	})
	focused, err := toggle.Evaluate(`el => el === document.activeElement`, nil)
	require.NoError(t, err)
	assert.Equal(t, true, focused, "folding the thread took the focus off its toggle")
	require.NoError(t, page.Keyboard().Press(" "))
	eventually(t, waitTimeout, "Space on the toggle did not open the thread once, or opened and folded it again", func() bool {
		v, aerr := pollAttr(toggle, "aria-expanded")
		return aerr == nil && v == "true"
	})
	waitVisible(t, comment(frame, reply))
}

// TestA11y_AnnouncesAPostedCommentAndARefusedVote covers the widget's live region, which tells a
// screen reader what changed away from where the reader is: their comment posted, and a vote the
// server refused, whose message is otherwise a tooltip beside the score
func TestA11y_AnnouncesAPostedCommentAndARefusedVote(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	author := newPage(t)
	authorFrame := openURL(t, author, url)
	signInAnon(t, author, authorFrame, anonName("a11yauthor"))
	text := "a comment to vote on " + runID
	postComment(t, authorFrame, text)

	region := authorFrame.Locator(`.root-announcement[role="status"]`)
	eventually(t, waitTimeout, "posting a comment was not announced", func() bool {
		got, err := region.TextContent()
		return err == nil && got == "Your comment is posted."
	})

	page := newPage(t)
	// votes from anonymous readers, which this instance does not take, for this page alone
	rewritten := configWith(t, page, baseURL, probeURL, map[string]any{"anon_vote": true})
	require.NoError(t, page.Route("**/api/v1/vote/**", func(route playwright.Route) {
		fulfillJSON(t, route, http.StatusForbidden, `{"code":0,"error":"refused","details":"refused"}`)
	}))
	frame := openURL(t, page, url)
	require.True(t, rewritten.Load(), "the widget loaded without asking for the config this case changes")
	signInAnon(t, page, frame, anonName("a11yvoter"))
	up := comment(frame, text).Locator(`button[title="Vote up"]:not([aria-disabled="true"])`)
	waitVisible(t, up)
	require.NoError(t, up.Click())

	tooltip := comment(frame, text).Locator(".comment-votes-error")
	waitVisible(t, tooltip)
	shown, err := tooltip.TextContent()
	require.NoError(t, err)
	require.NotEmpty(t, shown, "the refused vote showed no message, so there is nothing to compare")
	eventually(t, waitTimeout, "the refused vote was not announced", func() bool {
		got, rerr := frame.Locator(`.root-announcement[role="status"]`).TextContent()
		return rerr == nil && got == shown
	})
}

// TestA11y_ProfileIsModalAndGivesTheFocusBack covers the profile as a dialog: it says it is
// modal, the page behind it is out of reach while it is open and back once it closes, the focus
// starts on its close button, and after Escape it is back on the control that opened the profile.
// The profile is opened from the keyboard, which is where the focus has somewhere to come back to
func TestA11y_ProfileIsModalAndGivesTheFocusBack(t *testing.T) {
	t.Parallel()

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		frame := openURL(t, page, renderURL(t))
		signInAnon(t, page, frame, anonName("a11yprofile"))
		opener := frame.Locator(`[title="Open your profile"]`)
		require.NoError(t, opener.Focus())
		require.NoError(t, page.Keyboard().Press("Enter"))
		waitVisible(t, page.Locator(`iframe[src*="page=profile"]`).First())
		profile := page.FrameLocator(`iframe[src*="page=profile"]`)

		modal, err := page.Evaluate(`() => {
			const dialog = document.querySelector('[role="dialog"]');
			const others = Array.from(document.body.children).filter((el) => el !== dialog);
			return { modal: dialog && dialog.getAttribute('aria-modal'), notInert: others.filter((el) => !el.inert).map((el) => el.tagName) };
		}`)
		require.NoError(t, err)
		got, _ := json.Marshal(modal)
		assert.JSONEq(t, `{"modal":"true","notInert":[]}`, string(got), "the page behind the profile is still in reach")

		eventually(t, waitTimeout, "the focus did not start on the profile's close button", func() bool {
			v, ferr := profile.Locator("body").Evaluate(`() => document.activeElement && document.activeElement.title`, nil)
			return ferr == nil && v == "Close profile"
		})

		require.NoError(t, page.Keyboard().Press("Escape"))
		waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "Escape did not close the profile")

		inert, err := page.Evaluate(`() => document.querySelectorAll('[inert]').length`)
		require.NoError(t, err)
		assert.EqualValues(t, 0, inert, "the page stayed inert after the profile closed")
		eventually(t, waitTimeout, "the focus did not come back to the control that opened the profile", func() bool {
			onFrame, perr := page.Evaluate(`() => document.activeElement && document.activeElement.matches('#remark42 iframe')`)
			if perr != nil || onFrame != true {
				return false
			}
			v, ferr := opener.Evaluate(`el => el === document.activeElement`, nil)
			return ferr == nil && v == true
		})
	})
}

// TestA11y_ProfileOpenedAgainWhileItFadesStaysOpen covers a reader who closes the profile and, with
// the focus back on the control that opened it, opens it again before the overlay has faded out.
// The close used to finish all the same once a transition ended, taking the new profile away and
// leaving the page inert. The fade is slowed here, so the second open lands inside it for sure
func TestA11y_ProfileOpenedAgainWhileItFadesStaysOpen(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("a11yreopen"))
	_, err := page.Evaluate(`() => {
		const style = document.createElement('style');
		style.textContent = '[role="dialog"] { transition-duration: 3s !important; }';
		document.head.append(style);
	}`)
	require.NoError(t, err)

	opener := frame.Locator(`[title="Open your profile"]`)
	require.NoError(t, opener.Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	profile := page.FrameLocator(`iframe[src*="page=profile"]`)
	eventually(t, waitTimeout, "the focus did not start on the profile's close button", func() bool {
		v, ferr := profile.Locator("body").Evaluate(`() => document.activeElement && document.activeElement.title`, nil)
		return ferr == nil && v == "Close profile"
	})

	// the fade-in runs to its end first: a fade-out that reverses a fade-in barely begun is cut as
	// short as the part of it that ran, and would be over before the profile is opened again
	eventually(t, waitTimeout, "the profile never finished fading in", func() bool {
		v, perr := page.Evaluate(`() => {
			const dialog = document.querySelector('[role="dialog"]');
			return dialog.getAnimations().length === 0 && getComputedStyle(dialog).opacity === '1';
		}`)
		return perr == nil && v == true
	})
	require.NoError(t, page.Keyboard().Press("Escape"))
	eventually(t, waitTimeout, "the focus did not come back to the control that opened the profile", func() bool {
		v, ferr := opener.Evaluate(`el => el === document.activeElement`, nil)
		return ferr == nil && v == true
	})
	// the fade-out starts on the next frame, and with it the wait the old close finished on
	eventually(t, waitTimeout, "the profile did not start fading out, so opening it again tests nothing", func() bool {
		v, perr := page.Evaluate(`() => {
			const dialog = document.querySelector('[role="dialog"]');
			return dialog.getAnimations().length > 0 && getComputedStyle(dialog).opacity !== '1';
		}`)
		return perr == nil && v == true
	})

	require.NoError(t, page.Keyboard().Press("Enter"))

	// the open fades the overlay back in, and the old close finished when that fade ended: it hid
	// the overlay in the same moment, so a profile seen whole once the fade is over stayed open
	var last string
	eventually(t, waitTimeout, "the profile opened again did not stay open", func() bool {
		v, perr := page.Evaluate(`() => {
			const dialog = document.querySelector('[role="dialog"]');
			return {
				frames: document.querySelectorAll('iframe[src*="page=profile"]').length,
				shown: getComputedStyle(dialog).display !== 'none',
				settled: dialog.getAnimations().length === 0 && getComputedStyle(dialog).opacity === '1',
				inert: Array.from(document.body.children).filter((el) => el !== dialog).every((el) => el.inert),
			};
		}`)
		if perr != nil {
			return false
		}
		got, _ := json.Marshal(v)
		last = string(got)
		return last == `{"frames":1,"inert":true,"settled":true,"shown":true}`
	})
	t.Logf("the overlay once settled: %s", last)
}

// TestA11y_ProfileOpensAgainAfterItsDialogLeftThePage covers a site whose router replaces the
// page's body while the embed script stays, as Astro's ClientRouter and Turbo do: the dialog the
// profile was shown in goes with the old body. Removing the dialog stands for that here. The
// profile opened next used to go into the detached dialog, so nothing appeared, while the whole
// page was made inert
func TestA11y_ProfileOpensAgainAfterItsDialogLeftThePage(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("a11ydetached"))
	opener := frame.Locator(`[title="Open your profile"]`)
	profile := page.FrameLocator(`iframe[src*="page=profile"]`)
	// the profile listens for Escape once it has loaded, which is when it focuses its close button
	closeFocused := func(msg string) {
		eventually(t, waitTimeout, msg, func() bool {
			v, ferr := profile.Locator("body").Evaluate(`() => document.activeElement && document.activeElement.title`, nil)
			return ferr == nil && v == "Close profile"
		})
	}
	require.NoError(t, opener.Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	waitVisible(t, page.Locator(`iframe[src*="page=profile"]`).First())
	closeFocused("the focus did not start on the profile's close button")
	require.NoError(t, page.Keyboard().Press("Escape"))
	waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "Escape did not close the profile")

	removed, err := page.Evaluate(`() => {
		const dialog = document.querySelector('[role="dialog"]');
		dialog?.remove();
		return dialog !== null;
	}`)
	require.NoError(t, err)
	require.Equal(t, true, removed, "the profile left no dialog behind, so there is nothing to take away")

	eventually(t, waitTimeout, "the focus did not come back to the control that opened the profile", func() bool {
		v, ferr := opener.Evaluate(`el => el === document.activeElement`, nil)
		return ferr == nil && v == true
	})
	require.NoError(t, page.Keyboard().Press("Enter"))
	waitVisible(t, page.Locator(`iframe[src*="page=profile"]`).First())

	state, err := page.Evaluate(`() => {
		const dialog = document.querySelector('[role="dialog"]');
		return {
			inDialog: dialog !== null && dialog.querySelector('iframe[src*="page=profile"]') !== null,
			notInert: Array.from(document.body.children).filter((el) => el !== dialog && !el.inert).map((el) => el.tagName),
			dialogInert: dialog !== null && dialog.inert,
		};
	}`)
	require.NoError(t, err)
	got, _ := json.Marshal(state)
	assert.JSONEq(t, `{"inDialog":true,"notInert":[],"dialogInert":false}`, string(got),
		"the profile opened after its dialog left the page is not a working dialog")

	closeFocused("the focus did not start on the close button of the profile opened again")
	require.NoError(t, page.Keyboard().Press("Escape"))
	waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "Escape did not close the profile opened again")
	inert, err := page.Evaluate(`() => document.querySelectorAll('[inert]').length`)
	require.NoError(t, err)
	assert.EqualValues(t, 0, inert, "the page stayed inert after the profile closed")
}

// TestA11y_ProfileLeavesNoInertPageInTurbosCache covers a site on Turbo Drive, which keeps a copy of the page to
// show on Back and Forward and takes it as it leaves the page, announced by turbo:before-cache. With the profile
// open the copy held the overlay and the inert host content, and coming back to it left that content out of
// reach. The profile goes before the copy is taken, so the page in it is whole
func TestA11y_ProfileLeavesNoInertPageInTurbosCache(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("a11yturbo"))
	require.NoError(t, frame.Locator(`[title="Open your profile"]`).Click())
	waitVisible(t, page.Locator(`iframe[src*="page=profile"]`).First())
	inert, err := page.Evaluate(`() => document.querySelectorAll('[inert]').length`)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, inert, "the open profile made nothing inert, so the cache below would say nothing")

	// what Turbo does as it leaves the page: the event, then a copy of the body
	snapshot, err := page.Evaluate(`() => {
		document.dispatchEvent(new Event('turbo:before-cache', { bubbles: true }));
		const copy = document.body.cloneNode(true);
		return {
			inert: copy.querySelectorAll('[inert]').length,
			profile: copy.querySelectorAll('iframe[src*="page=profile"]').length,
			overflow: document.body.style.overflow,
		};
	}`)
	require.NoError(t, err)
	got, _ := json.Marshal(snapshot)
	assert.JSONEq(t, `{"inert":0,"profile":0,"overflow":""}`, string(got),
		"the page Turbo keeps for Back and Forward holds the open profile or inert content")
}

// TestA11y_ProfileClosesAtOnceUnderReducedMotion covers a reader who asked for less motion: the
// profile neither slides nor fades, so no transition ends, and its close button has to close it
// all the same, both in the profile, which used to wait for the slide, and on the page, which
// used to wait for the fade
func TestA11y_ProfileClosesAtOnceUnderReducedMotion(t *testing.T) {
	t.Parallel()

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		require.NoError(t, page.EmulateMedia(playwright.PageEmulateMediaOptions{ReducedMotion: playwright.ReducedMotionReduce}))
		frame := openURL(t, page, renderURL(t))
		signInAnon(t, page, frame, anonName("a11ymotion"))
		profile := profileFrame(t, page, frame)

		moves, err := profile.Locator(".profile").Evaluate(`el => getComputedStyle(el).transitionDuration`, nil)
		require.NoError(t, err)
		require.Equal(t, "0s", moves, "the profile still slides, so this does not test a close with nothing to wait for")

		require.NoError(t, profile.Locator(`[title="Close profile"]`).Click())
		waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "the close button did not close the profile")
	})
}
