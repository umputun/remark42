//go:build e2e

package e2e

import (
	"testing"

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
