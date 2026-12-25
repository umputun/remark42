//go:build e2e

package e2e

import (
	"testing"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/require"
)

// TestBlock_LiftedElsewhereIsGoneWithTheNextLoad covers a block another admin takes back: the admin who set it
// sees that as soon as the thread is loaded again
func TestBlock_LiftedElsewhereIsGoneWithTheNextLoad(t *testing.T) {
	t.Parallel()

	text := "blocked for a while " + runID
	author := newPage(t)
	authorFrame := openThread(t, author)
	signInAnon(t, author, authorFrame, anonName("liftedblock"))
	postComment(t, authorFrame, text)

	openAsAdmin := func() (playwright.FrameLocator, playwright.Locator) {
		admin := newPage(t)
		admin.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
		frame := openURL(t, admin, threadURL(t))
		signInDev(t, admin, frame)
		return frame, actions(frame, text)
	}
	frame, moderation := openAsAdmin()
	unblock := moderation.Locator(`button:has-text("Unblock")`)
	_, err := moderation.Locator("select").SelectOption(playwright.SelectOptionValues{Values: &[]string{"1440m"}})
	require.NoError(t, err)
	waitVisible(t, unblock)

	// still shown after a load, which the server answers with the block
	setSort(t, frame, sortOldestFirst)
	waitVisible(t, unblock)

	_, other := openAsAdmin()
	require.NoError(t, other.Locator(`button:has-text("Unblock")`).Click())
	waitVisible(t, other.Locator("select"))

	setSort(t, frame, sortNewestFirst)
	waitVisible(t, moderation.Locator("select"))
	waitHidden(t, unblock, "the author is still shown as blocked after another admin unblocked them")
}
