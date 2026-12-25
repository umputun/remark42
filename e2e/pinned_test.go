//go:build e2e

package e2e

import (
	"testing"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/require"
)

// TestPinned_CopyOfAFoldedCommentKeepsItsText covers a pinned comment whose thread the reader folds: the thread hides
// its text, and the copy in the pinned block, which has no fold of its own, still shows it
func TestPinned_CopyOfAFoldedCommentKeepsItsText(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	page.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	frame := openThread(t, page)
	signInDev(t, page, frame)

	text := "pinned and folded " + runID
	postComment(t, frame, text)
	require.NoError(t, actions(frame, text).Locator(`button:has-text("Reply")`).Click())
	reply := "folded away " + runID
	submitForm(t, replyForm(t, frame), reply)
	waitVisible(t, comment(frame, reply))
	require.NoError(t, actions(frame, text).Locator(`button:has-text("Pin")`).Click())
	pinned := frame.Locator(".root-pinned-comments .comment-text", playwright.FrameLocatorLocatorOptions{HasText: text})
	waitVisible(t, pinned)

	require.NoError(t, frame.Locator(".thread-collapse-button").First().Click())
	waitHidden(t, comment(frame, reply), "the thread was not folded")
	waitVisible(t, pinned)
}
