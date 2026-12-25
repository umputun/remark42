//go:build e2e

package e2e

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestConfirm_InlineDialogAsksInPlace covers inline_confirm, which a site sets because iOS Safari blocks
// window.confirm inside an iframe and the comment actions then do nothing. The question is asked in the comment,
// the keyboard lands on Cancel and goes back to the control that asked, and only Confirm runs the action
func TestConfirm_InlineDialogAsksInPlace(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	// with inline_confirm the browser's own dialog must never open; playwright would dismiss it and the delete
	// would quietly not happen, which is the bug on iOS
	page.OnDialog(func(d playwright.Dialog) {
		t.Errorf("window.%s opened with inline_confirm set: %q", d.Type(), d.Message())
		_ = d.Dismiss()
	})
	embedConfig(t, page, map[string]any{"inline_confirm": true})
	frame := widget(t, page)
	signInAnon(t, page, frame, "confirmtester")

	text := "asked inline " + runID
	postComment(t, frame, text)

	deleteButton := actions(frame, text).Locator(`button:has-text("Delete")`)
	dialog := comment(frame, text).Locator(`.confirm-dialog[role="alertdialog"]`)
	focused := func(loc playwright.Locator) bool {
		res, err := loc.Evaluate(`(el) => el === el.ownerDocument.activeElement`, nil,
			playwright.LocatorEvaluateOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
		require.NoError(t, err)
		return res == true
	}

	require.NoError(t, deleteButton.Focus())
	require.NoError(t, deleteButton.Press("Enter"))
	waitVisible(t, dialog)
	label, err := dialog.GetAttribute("aria-labelledby")
	require.NoError(t, err)
	assert.Equal(t, "Do you really want to delete this comment?",
		mustText(t, frame.Locator("#"+label)), "the dialog is labeled by its question")
	assert.True(t, focused(dialog.Locator(`button:has-text("Cancel")`)), "the keyboard lands on Cancel")

	require.NoError(t, page.Keyboard().Press("Escape"))
	waitHidden(t, dialog, "Escape did not close the question")
	assert.True(t, focused(deleteButton), "the keyboard did not go back to Delete")
	waitVisible(t, comment(frame, text))

	require.NoError(t, deleteButton.Click())
	require.NoError(t, dialog.Locator(`button:has-text("Confirm")`).Click())
	// the page carries its remark_config only until it is reloaded, so the deletion is checked as the widget shows
	// it; that it holds after a reload is TestComment_DeleteRemovesTheText's
	waitVisible(t, comment(frame, "This comment was deleted"))
}

func mustText(t *testing.T, loc playwright.Locator) string {
	t.Helper()
	text, err := loc.TextContent(playwright.LocatorTextContentOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	return text
}

// TestConfirm_InlineDialogInPinnedBlock covers a question asked where the comment draws no actions row: the copy in
// the pinned block keeps its verification badge for an admin, and with inline_confirm its question has to be asked
// there too, or the click does nothing
func TestConfirm_InlineDialogInPinnedBlock(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	page.OnDialog(func(d playwright.Dialog) {
		t.Errorf("window.%s opened with inline_confirm set: %q", d.Type(), d.Message())
		_ = d.Dismiss()
	})
	embedConfig(t, page, map[string]any{"inline_confirm": true})
	frame := widget(t, page)
	signInDev(t, page, frame)

	text := "pinned inline " + runID
	postComment(t, frame, text)

	pinned := frame.Locator(".root-pinned-comments")
	require.NoError(t, actions(frame, text).Locator(`button:has-text("Pin")`).Click())
	require.NoError(t, comment(frame, text).Locator(`.confirm-dialog button:has-text("Confirm")`).Click())
	waitVisible(t, pinned.Locator("article", playwright.LocatorLocatorOptions{HasText: text}))

	badge := pinned.Locator(".comment-verification-button").First()
	require.NoError(t, badge.Click())
	dialog := pinned.Locator(`.confirm-dialog[role="alertdialog"]`)
	waitVisible(t, dialog)
	assert.Contains(t, mustText(t, dialog), "verify", "the pinned copy asks the verification question")
	require.NoError(t, dialog.Locator(`button:has-text("Cancel")`).Click())
	waitHidden(t, dialog, "Cancel did not close the question in the pinned block")
}

// TestConfirm_InlineDialogInTheSettings covers unblocking and blocking a user again in the settings with inline_confirm:
// each question is asked in the user's row, a change the server refused is reported there too, and the keyboard goes
// back to the action of the row. A window.confirm or window.alert there is one iOS Safari does not show, so an alert
// is left only for a failure that comes after the settings are closed
func TestConfirm_InlineDialogInTheSettings(t *testing.T) {
	t.Parallel()

	name := anonName("inlinesettings")
	text := "blocked inline " + runID
	author := newPage(t)
	embedConfig(t, author, map[string]any{})
	authorFrame := widget(t, author)
	signInAnon(t, author, authorFrame, name)
	postComment(t, authorFrame, text)

	admin := newPage(t)
	var settingsClosed atomic.Bool
	alerts := make(chan string, 1)
	admin.OnDialog(func(d playwright.Dialog) {
		if settingsClosed.Load() && d.Type() == "alert" {
			alerts <- d.Message()
		} else {
			t.Errorf("window.%s opened with inline_confirm set: %q", d.Type(), d.Message())
		}
		_ = d.Dismiss()
	})
	embedConfig(t, admin, map[string]any{"inline_confirm": true})
	frame := widget(t, admin)
	signInDev(t, admin, frame)

	_, err := actions(frame, text).Locator("select").SelectOption(playwright.SelectOptionValues{Values: &[]string{"1440m"}})
	require.NoError(t, err)
	require.NoError(t, comment(frame, text).Locator(`.confirm-dialog button:has-text("Confirm")`).Click())
	waitVisible(t, actions(frame, text).Locator(`button:has-text("Unblock")`))

	require.NoError(t, frame.Locator(`button:has-text("Show settings")`).Click())
	row := frame.Locator(`[role="region"][aria-label="Blocked users"] li`, playwright.FrameLocatorLocatorOptions{HasText: name})
	waitVisible(t, row)
	question := row.Locator(`.confirm-dialog[role="alertdialog"]`)
	confirm := question.Locator(`button:has-text("Confirm")`)
	unblock := row.GetByText("unblock", playwright.LocatorGetByTextOptions{Exact: new(true)})
	block := row.GetByText("block", playwright.LocatorGetByTextOptions{Exact: new(true)})

	// the first press of Confirm meets a server that fails, and every request is counted
	var requests atomic.Int32
	require.NoError(t, admin.Route("**/api/v1/admin/user/**", func(route playwright.Route) {
		if requests.Add(1) == 1 {
			fulfillJSON(t, route, http.StatusInternalServerError, `{"code":0,"details":"failed","error":"nope"}`)
			return
		}
		_ = route.Continue()
	}))

	require.NoError(t, unblock.Focus())
	require.NoError(t, unblock.Press("Space"))
	waitVisible(t, question)
	assert.Contains(t, mustText(t, question), "Do you want to unblock "+name+"?")
	assert.Equal(t, "in", focusIn(t, question.Locator(`button:has-text("Cancel")`)), "the keyboard does not land on Cancel")
	require.NoError(t, admin.Keyboard().Press("Escape"))
	waitHidden(t, question, "Escape did not close the question")
	assert.Equal(t, "in", focusIn(t, unblock), "the keyboard did not go back to the action of the row")
	assert.Zero(t, requests.Load(), "the user was unblocked without a confirmation")

	require.NoError(t, unblock.Click())
	require.NoError(t, confirm.Click())
	failure := row.Locator(`.settings-error[role="alert"]`)
	waitText(t, failure, "The change for "+name+" failed, try again.", "the failure in the row")
	waitVisible(t, unblock)

	require.NoError(t, unblock.Click())
	require.NoError(t, confirm.Click())
	waitVisible(t, block)
	waitHidden(t, failure, "the failure is still shown after the change worked")
	assert.Equal(t, "in", focusIn(t, block), "the keyboard did not go to the action that takes the change back")

	require.NoError(t, block.Click())
	waitVisible(t, question)
	assert.Contains(t, mustText(t, question), "Do you want to block "+name+" again until",
		"the question says until when the user is blocked again")
	require.NoError(t, confirm.Click())
	waitVisible(t, unblock)
	assert.EqualValues(t, 3, requests.Load(), "a failed unblock, an unblock and a block")

	// settings closed before the server answers have no row to report the failure in, so window.alert does
	answer := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(answer) }) }
	t.Cleanup(release)
	require.NoError(t, admin.Route("**/api/v1/admin/user/**", func(route playwright.Route) {
		go func() {
			<-answer
			fulfillJSON(t, route, http.StatusInternalServerError, `{"code":0,"details":"failed","error":"nope"}`)
		}()
	}))
	require.NoError(t, unblock.Click())
	require.NoError(t, confirm.Click())
	waitHidden(t, question, "Confirm did not close the question")
	require.NoError(t, frame.Locator(`button:has-text("Hide settings")`).Click())
	waitHidden(t, row, "the settings did not close")
	settingsClosed.Store(true)
	release()
	select {
	case message := <-alerts:
		assert.Equal(t, "The change for "+name+" failed, try again.", message)
	case <-time.After(waitTimeout):
		t.Error("a change that failed after the settings closed is reported nowhere")
	}
}
