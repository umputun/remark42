//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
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

		// the page goes out of reach once the frame reports the profile mounted, a moment after the frame shows
		var modal string
		eventually(t, waitTimeout, "the page behind the profile is still in reach", func() bool {
			v, perr := page.Evaluate(`() => {
				const dialog = document.querySelector('[role="dialog"]');
				const others = Array.from(document.body.children).filter((el) => el !== dialog);
				return { modal: dialog && dialog.getAttribute('aria-modal'), notInert: others.filter((el) => !el.inert).map((el) => el.tagName) };
			}`)
			if perr != nil {
				return false
			}
			got, _ := json.Marshal(v)
			modal = string(got)
			return modal == `{"modal":"true","notInert":[]}`
		})
		t.Logf("the dialog once the profile mounted: %s", modal)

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
	// the page goes out of reach once the profile mounted, which is when it focuses its close button
	closeFocused("the focus did not start on the close button of the profile opened again")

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
	eventually(t, waitTimeout, "the open profile made nothing inert, so the cache below would say nothing", func() bool {
		v, perr := page.Evaluate(`() => document.querySelectorAll('[inert]').length`)
		return perr == nil && v != 0
	})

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

// TestA11y_ProfileThatFailsToLoadLeavesThePageInReach covers a profile frame that never shows the profile, here
// because the server answers its document with 502, as it may when the reader lost the connection too. The frame
// has no Escape and no close button then, and the page behind the profile was made inert as the profile opened, so
// a keyboard reader could neither close the profile nor reach the page. The page now goes out of reach only once
// the frame reports the profile mounted
func TestA11y_ProfileThatFailsToLoadLeavesThePageInReach(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("a11ynoprofile"))
	_, err := page.Evaluate(`() => {
		const control = document.createElement('button');
		control.id = 'host-control';
		control.textContent = 'Host page control';
		document.body.prepend(control);
	}`)
	require.NoError(t, err)
	var failed atomic.Bool
	require.NoError(t, page.Route("**/web/iframe.html?**", func(route playwright.Route) {
		if strings.Contains(route.Request().URL(), "page=profile") {
			failed.Store(true)
			_ = route.Fulfill(playwright.RouteFulfillOptions{Status: new(http.StatusBadGateway), Body: "Bad Gateway"})
			return
		}
		_ = route.Fallback()
	}))

	opener := frame.Locator(`[title="Open your profile"]`)
	require.NoError(t, opener.Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	waitVisible(t, page.Locator(`iframe[src*="page=profile"]`).First())
	eventually(t, waitTimeout, "the profile frame was not asked for, so nothing failed", failed.Load)
	// with no document to report itself, the frame shows on a timer and takes the focus then
	eventually(t, waitTimeout, "the focus did not go to the profile frame", func() bool {
		v, perr := page.Evaluate(`() => document.activeElement && document.activeElement.matches('iframe[src*="page=profile"]')`)
		return perr == nil && v == true
	})

	state, err := page.Evaluate(`() => {
		const dialog = document.querySelector('[role="dialog"]');
		return { inert: document.querySelectorAll('[inert]').length, modal: dialog && dialog.getAttribute('aria-modal') };
	}`)
	require.NoError(t, err)
	got, _ := json.Marshal(state)
	assert.JSONEq(t, `{"inert":0,"modal":null}`, string(got),
		"the page behind a profile that never loaded is out of reach, and the frame has no way to close")

	// the way out a keyboard reader has: back to the page, where Escape closes the profile. The browser here keeps
	// Tab inside a frame with nothing to focus, so the focus goes to a control of the page directly, which an
	// inert page refuses
	focused, err := page.Evaluate(`() => {
		const control = document.querySelector('#host-control');
		control.focus();
		return document.activeElement === control;
	}`)
	require.NoError(t, err)
	require.Equal(t, true, focused, "a control of the page behind the profile takes no focus")
	require.NoError(t, page.Keyboard().Press("Escape"))
	waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "Escape on the page did not close the profile")
}

// TestA11y_ProfileMountedAfterItClosedLeavesThePageInReach covers a profile closed before its frame got as far as
// showing it. The frame lives on while the overlay fades, and the report that the profile mounted, arriving then,
// must not take the page out of reach behind a profile that is going away. The fade-out is slowed here, and the
// frame's config request is held until the profile has closed
func TestA11y_ProfileMountedAfterItClosedLeavesThePageInReach(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("a11ylatemount"))
	var held atomic.Bool
	release := make(chan struct{})
	require.NoError(t, page.Route("**/api/v1/config?**", func(route playwright.Route) {
		if f := route.Request().Frame(); f != nil && strings.Contains(f.URL(), "page=profile") {
			held.Store(true)
			<-release
		}
		_ = route.Fallback()
	}))
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	require.NoError(t, frame.Locator(`[title="Open your profile"]`).Click())
	waitVisible(t, page.Locator(`iframe[src*="page=profile"]`).First())
	eventually(t, waitTimeout, "the profile frame did not ask for the config, so nothing was held", held.Load)
	// the fade-in runs to its end at its own pace, and only the fade-out is slowed: a fade-out that reverses a
	// fade-in under way is cut as short as the part of it that ran
	eventually(t, waitTimeout, "the profile never finished fading in", func() bool {
		v, perr := page.Evaluate(`() => {
			const dialog = document.querySelector('[role="dialog"]');
			return dialog.getAnimations().length === 0 && getComputedStyle(dialog).opacity === '1';
		}`)
		return perr == nil && v == true
	})
	_, err := page.Evaluate(`() => {
		const style = document.createElement('style');
		style.textContent = '[role="dialog"] { transition-duration: 10s !important; }';
		document.head.append(style);
	}`)
	require.NoError(t, err)

	// Escape on the page, where the focus is not: the frame has no listener of its own yet
	_, err = page.Evaluate(`() => window.dispatchEvent(new KeyboardEvent('keydown', { code: 'Escape', key: 'Escape' }))`)
	require.NoError(t, err)
	close(release)

	// the profile sets its page's height as it mounts, right before it reports the mount
	profile := page.FrameLocator(`iframe[src*="page=profile"]`)
	eventually(t, waitTimeout, "the profile never mounted in the frame while the overlay faded", func() bool {
		v, ferr := profile.Locator("html").Evaluate(`el => el.style.height`, nil)
		return ferr == nil && v == "100%"
	})
	// the report reaches the page as a message, which the page handles in a later task
	state, err := page.Evaluate(`() => new Promise((resolve) => setTimeout(() => {
		const dialog = document.querySelector('[role="dialog"]');
		resolve({
			fading: dialog !== null && getComputedStyle(dialog).display !== 'none',
			inert: document.querySelectorAll('[inert]').length,
		});
	}, 300))`)
	require.NoError(t, err)
	got, _ := json.Marshal(state)
	assert.JSONEq(t, `{"fading":true,"inert":0}`, string(got),
		"the page went out of reach behind a profile that had closed, or the overlay was gone before the check")
}

// TestA11y_ProfileClosedWhileItFadesInFadesOut covers a profile closed while it still fades in. The fade-out takes
// the fade-in's place, and the browser reports the fade-in canceled: WebKit always, Chromium to a page that listens
// for such reports. That report must not end the close at once, and the overlay fades out from where it was. The fade
// is slowed here, so the close lands inside the fade-in and the fade-out lasts long enough to look at
func TestA11y_ProfileClosedWhileItFadesInFadesOut(t *testing.T) {
	t.Parallel()

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		frame := openURL(t, page, renderURL(t))
		signInAnon(t, page, frame, anonName("a11yfadein"))
		_, err := page.Evaluate(`() => {
			const style = document.createElement('style');
			style.textContent = '[role="dialog"] { transition-duration: 10s !important; }';
			document.head.append(style);
			document.addEventListener('transitioncancel', () => {});
		}`)
		require.NoError(t, err)

		require.NoError(t, frame.Locator(`[title="Open your profile"]`).Click())
		// a fade-out that reverses a fade-in lasts as long as the part of the fade-in that ran
		var fadeIn string
		eventually(t, waitTimeout, "the profile did not get far into its fade-in", func() bool {
			v, perr := page.Evaluate(`() => {
				const dialog = document.querySelector('[role="dialog"]');
				if (!dialog) return null;
				const style = getComputedStyle(dialog);
				const running = dialog.getAnimations().length, opacity = Number(style.opacity);
				return { far: running > 0 && opacity > 0.1 && opacity < 1, shown: running === 0 && opacity === 1, running, opacity };
			}`)
			got, _ := json.Marshal(v)
			fadeIn = string(got)
			m, ok := v.(map[string]any)
			return perr == nil && ok && (m["far"] == true || m["shown"] == true)
		})
		if !strings.Contains(fadeIn, `"far":true`) {
			t.Skip("this engine shows the profile whole at once, with no fade-in to close it during")
		}

		_, err = page.Evaluate(`() => window.dispatchEvent(new KeyboardEvent('keydown', { code: 'Escape', key: 'Escape' }))`)
		require.NoError(t, err)
		state, err := page.Evaluate(`() => new Promise((resolve) => setTimeout(() => {
			const dialog = document.querySelector('[role="dialog"]');
			resolve({ shown: getComputedStyle(dialog).display !== 'none', fading: dialog.getAnimations().length > 0 });
		}, 300))`)
		require.NoError(t, err)
		got, _ := json.Marshal(state)
		assert.JSONEq(t, `{"fading":true,"shown":true}`, string(got), "the overlay was gone before it faded out")

		waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "the profile did not close once it faded out")
		overflow, err := page.Evaluate(`() => document.body.style.overflow`)
		require.NoError(t, err)
		assert.Equal(t, "", overflow, "the page did not scroll again after the profile closed")
	})
}

// TestA11y_ProfileClosesUnderTheSitesOwnDialogAnimation covers a site that animates every dialog on its pages, which
// reaches the profile's overlay too. Such an animation, held at its end, stays on the overlay for good, and the close
// must not wait for it: only the overlay's own fade counts
func TestA11y_ProfileClosesUnderTheSitesOwnDialogAnimation(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("a11ysiteanim"))
	_, err := page.Evaluate(`() => {
		const style = document.createElement('style');
		style.textContent = '@keyframes site-enter { from { transform: translateY(8px); } to { transform: none; } }'
			+ '[role="dialog"] { animation: site-enter 50ms both; }';
		document.head.append(style);
	}`)
	require.NoError(t, err)

	require.NoError(t, frame.Locator(`[title="Open your profile"]`).Click())
	profile := page.FrameLocator(`iframe[src*="page=profile"]`)
	eventually(t, waitTimeout, "the focus did not start on the profile's close button", func() bool {
		v, ferr := profile.Locator("body").Evaluate(`() => document.activeElement && document.activeElement.title`, nil)
		return ferr == nil && v == "Close profile"
	})
	held, err := page.Evaluate(`() => document.querySelector('[role="dialog"]').getAnimations().some((a) => a.animationName === 'site-enter')`)
	require.NoError(t, err)
	require.Equal(t, true, held, "the site's animation is not on the overlay, so this tests nothing")

	require.NoError(t, page.Keyboard().Press("Escape"))
	waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "the profile did not close under the site's animation")
	overflow, err := page.Evaluate(`() => document.body.style.overflow`)
	require.NoError(t, err)
	assert.Equal(t, "", overflow, "the page did not scroll again after the profile closed")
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

// TestA11y_KeyboardFocusShowsOnEveryControl walks through the sign-in form and the comment form with Tab, in both themes
// and in forced colors, which take every box-shadow away. Each control that takes the focus shows it, by an outline or a
// shadow in another color than what is next to it: the control's own fill, unless the outline stands clear of it, and
// what the control stands on. The sort picker, the choices of the sign-in form and the toolbar's file input are hidden,
// so there the element drawn in their place does
func TestA11y_KeyboardFocusShowsOnEveryControl(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, theme string
		colors      *playwright.ForcedColors
	}{
		{"light theme", "light", playwright.ForcedColorsNone},
		{"dark theme", "dark", playwright.ForcedColorsNone},
		{"forced colors", "", playwright.ForcedColorsActive}, // the colors of the reader's system replace the theme's
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := newPage(t)
			require.NoError(t, page.EmulateMedia(playwright.PageEmulateMediaOptions{ForcedColors: tc.colors}))
			frame := openThread(t, page)
			if tc.theme != "" {
				_, err := page.Evaluate(`(theme) => window.REMARK42.changeTheme(theme)`, tc.theme)
				require.NoError(t, err)
				eventually(t, waitTimeout, "the widget did not take the theme", func() bool {
					return widgetColorScheme(t, page) == tc.theme
				})
			}

			// walk presses Tab from the control given until the focus reaches the last one, and hands back the
			// controls on the way that do not show the focus
			walk := func(first, last string) (hidden []string) {
				t.Helper()
				require.NoError(t, frame.Locator(first).First().Focus())
				for range 25 {
					require.NoError(t, page.Keyboard().Press("Tab"))
					v, err := frame.Locator("body").Evaluate(`(body, last) => {
						const el = document.activeElement;
						const shown = el.matches('.auth-tabs-radio')
							? el.nextElementSibling
							: el.closest('.select, label.markdown-toolbar-item') ?? el;
						const clear = (color) => color === 'transparent' || /^rgba\(.*, 0\)$/.test(color);
						const behind = (at) => {
							while (at.parentElement && clear(getComputedStyle(at).backgroundColor)) at = at.parentElement;
							return getComputedStyle(at).backgroundColor;
						};
						// the widget is transparent there, and what it stands on is the host page's
						body.style.backgroundColor = 'rgb(var(--primary-background-color))';
						const own = behind(shown);
						const around = behind(shown.parentElement);
						const seen = (color, ...next) => !clear(color) && !next.includes(color);
						const style = getComputedStyle(shown);
						const outlined = style.outlineStyle !== 'none' && parseFloat(style.outlineWidth) > 0 &&
							seen(style.outlineColor, around, ...(parseFloat(style.outlineOffset) > 0 ? [] : [own]));
						const shadows = style.boxShadow === 'none' ? [] : style.boxShadow.split(/,(?![^(]*\))/);
						const shows = outlined ||
							shadows.some((shadow) => seen(shadow.trim().replace(/ -?[\d.]+px .*/, ''), around, own));
						window.e2eWalked = [...(window.e2eWalked ?? []), el.className];
						return { control: shows ? '' : el.className, last: el.matches(last) };
					}`, last)
					require.NoError(t, err)
					got, ok := v.(map[string]any)
					require.True(t, ok, "the page did not describe the focused control: %v", v)
					if control, _ := got["control"].(string); control != "" {
						hidden = append(hidden, control)
					}
					if got["last"] == true {
						return hidden
					}
				}
				require.Fail(t, "Tab never reached "+last)
				return nil
			}

			require.NoError(t, frame.Locator(".auth-button").Click())
			waitVisible(t, frame.Locator(".auth-tabs-item").First())
			assert.Empty(t, walk(".auth-button", ".auth-tabs-radio"), "controls of the sign-in form above the choices")
			assert.Empty(t, walk(".auth-tabs-radio:checked", ".auth-submit"), "controls of the sign-in form below the choices")
			require.NoError(t, frame.Locator(".auth-button").Click())
			waitHidden(t, frame.Locator(".auth-dropdown"), "the button did not close the sign-in form")

			signInDev(t, page, frame)
			assert.Empty(t, walk(`[title="Open your profile"]`, ".select-element"), "controls from the reader's name to the sort picker")
			walked, err := frame.Locator("body").Evaluate(`() => window.e2eWalked.includes('markdown-toolbar-file-input')`, nil)
			require.NoError(t, err)
			assert.Equal(t, true, walked, "Tab did not pass the toolbar's file input")
		})
	}
}
