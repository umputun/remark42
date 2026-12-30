//go:build e2e

package e2e

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/png" // registers the decoder image.Decode uses for screenshots
	"maps"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComment_PostRendersMarkdownAndSurvivesReload(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	// the marker has to be free of markdown syntax: the backend renders the comment, so a
	// filter on the raw source would never match the rendered text
	text := "hello from " + runID
	posted := postCommentMatching(t, frame, text+" with **bold**", text)

	// the backend renders the markdown, so a plain-text match would pass even if it stopped
	bold, err := posted.Locator(".raw-content strong").InnerText()
	require.NoError(t, err)
	assert.Equal(t, "bold", bold)

	frame = reload(t, page)
	posted = comment(frame, text)
	waitVisible(t, posted)
	// the rendered markup has to survive the round trip too, not just the words
	bold, err = posted.Locator(".raw-content strong").InnerText()
	require.NoError(t, err)
	assert.Equal(t, "bold", bold)
}

func TestComment_ReplyNestsUnderItsParent(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	parent := "parent " + runID
	postComment(t, frame, parent)

	require.NoError(t, actions(frame, parent).Locator(`button:has-text("Reply")`).Click())

	reply := "reply " + runID
	submitForm(t, replyForm(t, frame), reply)

	// nesting is the point: the reply has to live inside the parent's thread, not beside it
	parentThread := frame.Locator(`[role="listitem"]`, playwright.FrameLocatorLocatorOptions{HasText: parent}).First()
	waitVisible(t, parentThread.Locator("article", playwright.LocatorLocatorOptions{HasText: reply}))
}

func TestComment_EditWithinTheDeadline(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	original := "before edit " + runID
	postComment(t, frame, original)

	// the countdown only renders while the comment is still editable
	waitVisible(t, actions(frame, original).Locator(`[role="timer"]`))
	require.NoError(t, actions(frame, original).Locator(`button:has-text("Edit")`).Click())
	// the action becomes its own way out; leaving Edit in place strands a reader in the editor
	waitVisible(t, actions(frame, original).Locator(`button:has-text("Cancel")`))
	waitHidden(t, actions(frame, original).Locator(`button:has-text("Edit")`),
		"the Edit action stayed beside Cancel while the comment was being edited")

	edited := "after edit " + runID
	submitForm(t, replyForm(t, frame), edited)

	waitVisible(t, comment(frame, edited))
	// an edit replaces the comment instead of adding one, and counting is the only sound
	// way to say the old text is gone: a text filter cannot tell absent from not drawn yet
	assert.Equal(t, 1, articleCount(t, frame), "editing should not add a comment")
	txt, err := frame.Locator("article").First().InnerText()
	require.NoError(t, err)
	assert.NotContains(t, txt, original)

	// the DOM update comes from the response, so without a reload a handler that returned the
	// edited comment without storing it would pass
	frame = reload(t, page)
	waitVisible(t, comment(frame, edited))
	txt, err = frame.Locator("article").First().InnerText()
	require.NoError(t, err)
	assert.NotContains(t, txt, original, "the edit should have been stored, not just rendered")
}

// TestComment_EditExpiresAfterTheDeadline runs against the second instance, whose edit window
// is short enough to wait out and long enough that the setup fits inside it. That instance
// offers anonymous auth only, see compose-e2e-test.yml.
// editWindow mirrors EDIT_TIME on the short-edit instance in compose-e2e-test.yml
const editWindow = 15 * time.Second

func TestComment_EditExpiresAfterTheDeadline(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	url := threadURLOn(t, shortEditURL)
	frame := openURL(t, page, url)
	signInAnon(t, page, frame, "expirytester")

	text := "expires " + runID
	postComment(t, frame, text)

	editButton := actions(frame, text).Locator(`button:has-text("Edit")`)
	timer := actions(frame, text).Locator(`[role="timer"]`)
	waitVisible(t, editButton)
	waitVisible(t, timer)

	id, err := comment(frame, text).GetAttribute("id")
	require.NoError(t, err)
	commentID := strings.TrimPrefix(id, "remark42__comment-")

	// the countdown fires onTimePassed, which drops the edit affordance entirely. the wait has
	// to outlast the window itself, which started when the comment was posted
	expiry := playwright.LocatorWaitForOptions{
		State:   playwright.WaitForSelectorStateHidden,
		Timeout: new(float64((waitTimeout + editWindow).Milliseconds())),
	}
	require.NoError(t, editButton.WaitFor(expiry))
	require.NoError(t, timer.WaitFor(expiry))

	// with the edit window gone the author has no action past Reply left, and the block that
	// holds the others, which draws a bullet before them, should be gone with them
	n, err := actions(frame, text).Locator(".comment-actions-additional").Count()
	require.NoError(t, err)
	assert.Zero(t, n, "an empty block of further actions is left after Reply")

	// the button going away is only the widget being polite. the deadline is enforced by the
	// backend, and without asking it directly this test would still pass with that guard
	// removed, so put the request in from the signed-in page itself
	edit := fmt.Sprintf("%s/api/v1/comment/%s?site=remark&url=%s", shortEditURL, commentID, neturl.QueryEscape(url))
	status, body := pageFetch(t, page, "PUT", edit, map[string]string{"text": "edited after the deadline"})
	assert.Equal(t, 400, status, "the backend should refuse an edit past the deadline")
	assert.Contains(t, body, `"code":10`, "and say so with ErrCommentEditExpired")
}

func TestComment_DeleteRemovesTheText(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	// deliberately not the dev user: ADMIN_SHARED_ID makes that one an admin, and the widget
	// sends admins to the admin endpoint, so signing in there would leave the path every
	// ordinary reader takes untested
	signInAnon(t, page, frame, "deletetester")

	text := "doomed " + runID
	survivor := "survivor " + runID
	postComment(t, frame, text)
	postComment(t, frame, survivor)

	// delete is gated by window.confirm; without a handler playwright dismisses it and the
	// comment quietly survives
	page.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })

	require.NoError(t, actions(frame, text).Locator(`button:has-text("Delete")`).Click())

	// the widget does not remove the node, it swaps the text for a tombstone. asserting the
	// tombstone is present says more than asserting the old text is gone, which a thread drawn
	// again without the comment would also satisfy
	waitVisible(t, comment(frame, "This comment was deleted"))

	// and it stays gone instead of reappearing from cache on the next load. the survivor is
	// what makes this assertion mean anything: without it a thread that had not rendered yet
	// would satisfy "the deleted text is absent" just as well
	frame = reload(t, page)
	waitVisible(t, comment(frame, survivor))
	assert.Equal(t, 1, articleCount(t, frame), "the deleted comment should be gone from the thread")
}

// TestComment_ReplyTakesEditAndDeleteAway covers the author's own actions under a comment somebody answered: the
// server refuses to edit or delete it, so neither is offered until the reply is deleted
func TestComment_ReplyTakesEditAndDeleteAway(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	page.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("answered"))

	parent := "answered " + runID
	postComment(t, frame, parent)
	editParent := actions(frame, parent).Locator(`button:has-text("Edit")`)
	deleteParent := actions(frame, parent).Locator(`button:has-text("Delete")`)
	waitVisible(t, editParent)
	waitVisible(t, deleteParent)

	require.NoError(t, actions(frame, parent).Locator(`button:has-text("Reply")`).Click())
	reply := "the answer " + runID
	submitForm(t, replyForm(t, frame), reply)
	waitVisible(t, comment(frame, reply))
	waitHidden(t, editParent, "Edit is offered on a comment with a reply")
	waitHidden(t, deleteParent, "Delete is offered on a comment with a reply")

	require.NoError(t, actions(frame, reply).Locator(`button:has-text("Delete")`).Click())
	waitHidden(t, comment(frame, reply), "the reply was not deleted")
	waitVisible(t, editParent)
	id, err := comment(frame, parent).GetAttribute("id")
	require.NoError(t, err)
	// by the keyboard, which the redrawn row must not drop at the top of the page
	require.NoError(t, deleteParent.Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	waitHidden(t, comment(frame, parent), "the server refused to delete a comment whose only reply is deleted")

	deleted := frame.Locator("article#" + id)
	waitVisible(t, deleted.Locator(`text="This comment was deleted"`))
	waitHidden(t, deleted.Locator(`button:has-text("Edit")`), "Edit is offered on a deleted comment")
	assert.Contains(t, focused(t, frame), "button:Delete", "the keyboard lost its place")
}

// TestComment_OpenEditorKeepsCancel covers a reply that arrives while the author edits: the comment can't be edited any
// more, and the author still needs a way out of the form
func TestComment_OpenEditorKeepsCancel(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	author := newPage(t)
	frame := openURL(t, author, url)
	signInAnon(t, author, frame, anonName("editing"))
	text := "edited while answered " + runID
	postComment(t, frame, text)
	id, err := comment(frame, text).GetAttribute("id")
	require.NoError(t, err)
	own := frame.Locator("article#" + id + " .comment-actions").First()

	other := newPage(t)
	otherFrame := openURL(t, other, url)
	signInAnon(t, other, otherFrame, anonName("answering"))
	require.NoError(t, actions(otherFrame, text).Locator(`button:has-text("Reply")`).Click())

	require.NoError(t, own.Locator(`button:has-text("Edit")`).Click())
	waitVisible(t, own.Locator(`button:has-text("Cancel")`))
	answer := "the late answer " + runID
	submitForm(t, replyForm(t, otherFrame), answer)
	waitVisible(t, comment(otherFrame, answer))

	// another order loads the thread again, with the reply in it
	setSort(t, frame, sortOldestFirst)
	waitVisible(t, comment(frame, answer))
	require.NoError(t, own.Locator(`button:has-text("Cancel")`).Focus())
	require.NoError(t, author.Keyboard().Press("Enter"))
	waitVisible(t, comment(frame, text))
	waitHidden(t, own.Locator(`button:has-text("Edit")`), "Edit is offered on a comment with a reply")
	waitHidden(t, own.Locator(`button:has-text("Cancel")`), "Cancel did not close the editor")
	assert.Equal(t, "button:Reply in "+text, focused(t, frame), "the keyboard lost its place")
}

// TestComment_OpenEditorStaysWhileAnotherCommentChanges covers an editor that is open while a reply sent before it is
// answered, while another comment is deleted and while the post is closed. Each of them closed whatever form was open.
// An editor opened again while its first text is on the way keeps the second one too
func TestComment_OpenEditorStaysWhileAnotherCommentChanges(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	page.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	frame := openThread(t, page)
	signInDev(t, page, frame)
	answered, edited, deleted := "answered "+runID, "edited meanwhile "+runID, "deleted meanwhile "+runID
	for _, text := range []string{answered, edited, deleted} {
		postComment(t, frame, text)
	}

	release := holdRequests(t, page, "**/api/v1/comment?**")
	require.NoError(t, actions(frame, answered).Locator(`button:has-text("Reply")`).Click())
	reply := "a slow reply " + runID
	submitForm(t, replyForm(t, frame), reply)

	require.NoError(t, actions(frame, edited).Locator(`button:has-text("Edit")`).Click())
	editor := frame.Locator(`form[aria-label="Edit comment"] textarea`)
	waitVisible(t, editor)
	text := edited + " and not saved yet"
	require.NoError(t, editor.Fill(text))
	stays := func(when string) {
		t.Helper()
		n, err := editor.Count()
		require.NoError(t, err)
		require.Equal(t, 1, n, "the open editor closed %s", when)
		got, err := editor.InputValue()
		require.NoError(t, err)
		assert.Equal(t, text, got, "the open editor lost its text %s", when)
	}

	release()
	waitVisible(t, comment(frame, reply))
	stays("with the answer to a reply sent before it")

	require.NoError(t, actions(frame, deleted).Locator(`button:has-text("Delete")`).Click())
	waitHidden(t, comment(frame, deleted), "the comment was not deleted")
	stays("with the removal of another comment")

	require.NoError(t, frame.Locator(`button:text-is("Disable comments")`).Click())
	waitVisible(t, frame.Locator(`button:text-is("Enable comments")`))
	stays("as the post was closed for comments")
	require.NoError(t, frame.Locator(`button:text-is("Enable comments")`).Click())
	waitVisible(t, frame.Locator(`button:text-is("Disable comments")`))
	stays("as the post was opened for comments")

	save := frame.Locator(`form[aria-label="Edit comment"] button[type="submit"]`)
	release = holdRequests(t, page, "**/api/v1/comment/**")
	require.NoError(t, save.Click())
	require.NoError(t, actions(frame, edited).Locator(`button:text-is("Cancel")`).Click())
	waitHidden(t, editor, "Cancel did not close the editor")
	require.NoError(t, actions(frame, edited).Locator(`button:text-is("Edit")`).Click())
	waitVisible(t, editor)
	saved := text
	text = edited + " and written while the first edit was saved"
	require.NoError(t, editor.Fill(text))
	release()
	waitVisible(t, comment(frame, saved))
	stays("with the answer to an edit sent before it")

	require.NoError(t, save.Click())
	waitVisible(t, comment(frame, text))
	waitHidden(t, editor, "the editor stayed open after its own text was saved")

	require.NoError(t, actions(frame, edited).Locator(`button:text-is("Edit")`).Click())
	waitVisible(t, editor)
	text = edited + " and about to be deleted"
	require.NoError(t, editor.Fill(text))
	const removal = "**/api/v1/admin/comment/**"
	release = holdRequests(t, page, removal)
	_, err := page.ExpectRequest(removal, func() error {
		return actions(frame, edited).Locator(`button:text-is("Delete")`).Click()
	}, playwright.PageExpectRequestOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "Delete asked the server nothing")
	stays("while the server is asked to delete its comment")
	release()
	waitHidden(t, editor, "the editor stayed open under a deleted comment")
}

// TestComment_EditorDrawnAgainKeepsItsText covers an editor whose text is being saved when the thread is drawn again,
// here in another order. The new editor is open for typing, and the answer to the first text leaves it alone
func TestComment_EditorDrawnAgainKeepsItsText(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)
	edited := "edited and sorted " + runID
	postComment(t, frame, edited)
	require.NoError(t, actions(frame, edited).Locator(`button:text-is("Edit")`).Click())

	release := holdRequests(t, page, "**/api/v1/comment/**")
	form := frame.Locator(`form[aria-label="Edit comment"]`)
	saved := edited + " saved"
	submitForm(t, form, saved)
	setSort(t, frame, sortOldestFirst)
	// a field whose text is being saved takes no typing, so this waits for the new one
	text := edited + " and written after the sort"
	editor := form.Locator("textarea")
	require.NoError(t, editor.Fill(text))
	release()
	waitVisible(t, comment(frame, saved))
	got, err := editor.InputValue()
	require.NoError(t, err)
	assert.Equal(t, text, got, "the answer to the first text closed or changed the new editor")
	require.NoError(t, form.Locator(`button[type="submit"]`).Click())
	waitVisible(t, comment(frame, text))
	waitHidden(t, editor, "the editor stayed open after its own text was saved")
}

// TestComment_AnswerToAReplyLeavesTheNextDraft covers a reply form that is canceled while its text is on the way and
// opened again under the same comment. Both forms keep their draft in one place: the answer clears what was sent, and
// not what was written since
func TestComment_AnswerToAReplyLeavesTheNextDraft(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)
	parents := []string{"answered twice " + runID, "answered once " + runID}
	for _, text := range parents {
		postComment(t, frame, text)
	}
	next := "written while the first was on its way " + runID
	for i, parent := range parents {
		release := holdRequests(t, page, "**/api/v1/comment?**")
		require.NoError(t, actions(frame, parent).Locator(`button:text-is("Reply")`).Click())
		sent := fmt.Sprintf("sent and canceled %d %s", i, runID)
		submitForm(t, replyForm(t, frame), sent)
		require.NoError(t, actions(frame, parent).Locator(`button:text-is("Cancel")`).Click())
		if i == 0 {
			require.NoError(t, actions(frame, parent).Locator(`button:text-is("Reply")`).Click())
			require.NoError(t, replyForm(t, frame).Locator("textarea").Fill(next))
		}
		release()
		waitVisible(t, comment(frame, sent))
	}

	frame = reload(t, page)
	for i, want := range []string{next, ""} {
		require.NoError(t, actions(frame, parents[i]).Locator(`button:text-is("Reply")`).Click())
		got, err := replyForm(t, frame).Locator("textarea").InputValue()
		require.NoError(t, err)
		assert.Equal(t, want, got, "the draft of a reply to %q", parents[i])
		require.NoError(t, actions(frame, parents[i]).Locator(`button:text-is("Cancel")`).Click())
	}
}

// TestComment_ClosedPostLeavesDeleteToTheAuthor covers a reader's own comment on a post closed for comments: the server
// takes no edit there, and still lets them delete it
func TestComment_ClosedPostLeavesDeleteToTheAuthor(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	author := newPage(t)
	author.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	frame := openURL(t, author, url)
	signInAnon(t, author, frame, anonName("closedpost"))
	text := "on a closed post " + runID
	postComment(t, frame, text)
	waitVisible(t, actions(frame, text).Locator(`button:has-text("Edit")`))

	admin := newPage(t)
	adminFrame := openURL(t, admin, url)
	signInDev(t, admin, adminFrame)
	require.NoError(t, adminFrame.Locator(`button:has-text("Disable comments")`).Click())
	waitVisible(t, adminFrame.Locator(`button:has-text("Enable comments")`))

	// not the reload helper, which waits for the comment form
	_, err := author.Reload(playwright.PageReloadOptions{WaitUntil: playwright.WaitUntilStateDomcontentloaded})
	require.NoError(t, err)
	waitVisible(t, frame.Locator(`text="Comments disabled"`))
	remove := actions(frame, text).Locator(`button:has-text("Delete")`)
	waitVisible(t, remove)
	waitHidden(t, actions(frame, text).Locator(`button:has-text("Edit")`), "Edit is offered on a closed post")
	require.NoError(t, remove.Click())
	waitHidden(t, comment(frame, text), "the author could not delete their comment on a closed post")
}

// TestComment_EditKeepsTheOriginalSource covers what the widget puts back in the textarea when a
// comment is edited. The thread shows rendered html, so the form has to hold the source it was
// posted with: #2040 shipped a version that handed back the rendered text, and everything the
// author had written in entities or markup was lost on the next save
func TestComment_EditKeepsTheOriginalSource(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	// entities, markup and a character outside latin1, each of which a render-and-read-back
	// round trip mangles differently
	source := "5 &lt; 10 &amp; **bold** <b>tag</b> ю " + runID
	postCommentMatching(t, frame, source, runID)

	require.NoError(t, actions(frame, runID).Locator(`button:has-text("Edit")`).Click())
	form := replyForm(t, frame)

	got, err := form.Locator("textarea").InputValue()
	require.NoError(t, err)
	assert.Equal(t, source, got, "the edit form has to hold the source that was posted, not the rendered comment")

	submitForm(t, form, source+" edited")
	waitVisible(t, comment(frame, "edited"))

	frame = reload(t, page)
	require.NoError(t, actions(frame, runID).Locator(`button:has-text("Edit")`).Click())
	got, err = replyForm(t, frame).Locator("textarea").InputValue()
	require.NoError(t, err)
	assert.Equal(t, source+" edited", got, "the stored source has to survive the round trip through the backend")
}

// TestComment_DraftSurvivesReloadAndClearsAfterPost covers the local draft. A reader who reloads
// mid-sentence keeps what they typed, and a reader who posts does not get it handed back
func TestComment_DraftSurvivesReloadAndClearsAfterPost(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	draft := "half written " + runID
	require.NoError(t, frame.Locator(commentFormSel).First().Locator("textarea").Fill(draft))

	frame = reload(t, page)
	textarea := frame.Locator(commentFormSel).First().Locator("textarea")
	eventually(t, waitTimeout, "the draft was not restored after the reload", func() bool {
		v, err := textarea.InputValue()
		return err == nil && v == draft
	})

	postCommentMatching(t, frame, draft, draft)

	frame = reload(t, page)
	got, err := frame.Locator(commentFormSel).First().Locator("textarea").InputValue()
	require.NoError(t, err)
	assert.Empty(t, got, "a posted draft has to be cleared, or the reader is handed their own comment back")
}

func TestComment_EditKeepsItsTextUntilCancelOrSave(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	name := anonName("unsaved")
	signInAnon(t, page, frame, name)
	posted, unsaved := "posted "+runID, "not saved yet "+runID
	postComment(t, frame, posted)
	form := frame.Locator(`form[aria-label="Edit comment"]`)
	text := form.Locator("textarea")
	openEdit := func(shown, want, when string) {
		t.Helper()
		require.NoError(t, actions(frame, shown).Locator(`button:text-is("Edit")`).Click())
		waitValue(t, text, want, "the text of the edit "+when)
	}

	openEdit(posted, posted, "of a new comment")
	require.NoError(t, text.Fill(unsaved))
	setSort(t, frame, sortOldestFirst)
	waitValue(t, text, unsaved, "the text of the edit after a change of sort")
	pauseForAuthLimit()
	require.NoError(t, frame.Locator(`[title="Sign out"]`).Click())
	waitHidden(t, form, "the edit stays open after a sign-out")
	pauseForAuthLimit()
	signInAnon(t, page, frame, name)
	openEdit(posted, unsaved, "closed by a sign-out")

	require.NoError(t, actions(frame, posted).Locator(`button:text-is("Cancel")`).Click())
	openEdit(posted, posted, "after Cancel")

	require.NoError(t, text.Fill(unsaved))
	require.NoError(t, form.Locator(`button[type="submit"]`).Click())
	waitVisible(t, comment(frame, unsaved))
	openEdit(unsaved, unsaved, "after it was saved")
}

// TestComment_LimitCountsAsTheServerDoes covers a text longer than the server takes. The server counts characters, and
// the field counted most emoji twice and could cut one in half; and the draft was saved uncut, so a reload brought back
// more than the field takes, with a count below zero
func TestComment_LimitCountsAsTheServerDoes(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	rewritten := configWith(t, page, baseURL, probeURL, map[string]any{"max_comment_size": 10})
	frame := openThread(t, page)
	require.True(t, rewritten.Load(), "the widget loaded without asking for the config this case changes")
	form := frame.Locator(commentFormSel).First()
	field, left := form.Locator("textarea"), form.Locator(".comment-form-counter")
	holds := func(want, count, msg string) {
		t.Helper()
		eventually(t, waitTimeout, msg, func() bool {
			got, err := field.InputValue()
			return err == nil && got == want
		})
		waitText(t, left, count, "the number of characters left is not the server's")
	}

	require.NoError(t, field.Fill("twelve 😀😀"))
	holds("twelve 😀😀", "1", "a text of nine characters was changed")
	require.NoError(t, field.Fill("twelve 😀😀😀😀😀"))
	holds("twelve 😀😀😀", "0", "the text was not cut after its tenth character")

	frame = reload(t, page)
	form = frame.Locator(commentFormSel).First()
	field, left = form.Locator("textarea"), form.Locator(".comment-form-counter")
	holds("twelve 😀😀😀", "0", "the draft that came back is not the text the field held")
}

// TestComment_PostFailureKeepsTheText covers the path a reader hits when the server refuses the
// comment. The text is the only copy they have, so it has to stay in the form, and the failure has
// to say something instead of swallowing itself
func TestComment_PostFailureKeepsTheText(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	require.NoError(t, page.Route("**/api/v1/comment?**", func(route playwright.Route) {
		fulfillJSON(t, route, http.StatusBadRequest, `{"code":19,"details":"comment contains restricted words","error":"rejected"}`)
	}))

	text := "rejected " + runID
	form := frame.Locator(commentFormSel).First()
	submitForm(t, form, text)

	waitVisible(t, form.Locator(`p[role="alert"]`))

	got, err := form.Locator("textarea").InputValue()
	require.NoError(t, err)
	assert.Equal(t, text, got, "a refused comment has to stay in the form, it is the only copy the reader has")

	require.NoError(t, page.Unroute("**/api/v1/comment?**"))
	require.NoError(t, form.Locator(`button[type="submit"]`).Click())
	waitVisible(t, comment(frame, text))
}

// zeroEditWindow serves the page the instance's config with a zero edit window, which is what the
// widget reads the window from, and reports whether it did. No instance runs with EDIT_TIME=0
func zeroEditWindow(t *testing.T, page playwright.Page, instance, probe string) *atomic.Bool {
	t.Helper()
	return configWith(t, page, instance, probe, map[string]any{"edit_duration": 0})
}

// configWith serves the page the instance's own config with the given fields changed, and reports
// whether it did. The widget reads its server-side settings from that answer alone, so a setting
// no instance of the stack runs with is reached this way. instance is the address the page asks,
// probe the one this process reaches the same instance at
func configWith(t *testing.T, page playwright.Page, instance, probe string, fields map[string]any) *atomic.Bool {
	t.Helper()
	var rewritten atomic.Bool
	require.NoError(t, page.Route("**/api/v1/config?**", func(route playwright.Route) {
		// the fetch is made outside the browser, which is the only place the stack's name resolves
		resp, err := route.Fetch(playwright.RouteFetchOptions{
			URL: new(strings.Replace(route.Request().URL(), instance, probe, 1)),
		})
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
		maps.Copy(config, fields)
		changed, _ := json.Marshal(config)
		rewritten.Store(true)
		_ = route.Fulfill(playwright.RouteFulfillOptions{Response: resp, Body: string(changed)})
	}))
	return &rewritten
}

// TestComment_ZeroEditWindowOffersNoEdit covers EDIT_TIME=0, which disables editing: the reader's
// own comment, posted a moment ago, offers neither Edit nor Delete, since the server refuses both
func TestComment_ZeroEditWindowOffersNoEdit(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	rewritten := zeroEditWindow(t, page, baseURL, probeURL)
	frame := openThread(t, page)
	require.True(t, rewritten.Load(), "the widget loaded without asking for the config this case changes")
	signInAnon(t, page, frame, anonName("zeroedit"))
	text := "zero edit window " + runID
	postComment(t, frame, text)

	// the actions are drawn, Reply among them, so the two missing are missing from a drawn row
	waitVisible(t, actions(frame, text).Locator(`button:has-text("Reply")`))
	for _, name := range []string{"Edit", "Delete"} {
		n, err := actions(frame, text).Locator(`button:has-text("` + name + `")`).Count()
		require.NoError(t, err)
		assert.Zero(t, n, "a comment under a zero edit window offers %s", name)
	}
}

// TestComment_ShortcutSendsForASignedInReader is the half of the shortcut a reader uses: Ctrl+Enter
// in the field sends the comment, without the Send button
func TestComment_ShortcutSendsForASignedInReader(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("shortcut"))

	text := "sent with the shortcut " + runID
	field := frame.Locator(commentFormSel).First().Locator("textarea")
	require.NoError(t, field.Fill(text))
	require.NoError(t, field.Press("Control+Enter"))
	waitVisible(t, comment(frame, text))
}

// TestComment_ShortcutSendsNothingWhenTheWidgetShowsAGuest covers Ctrl+Enter in a form that offers
// no Send button. A guest has only the shortcut, and for one without a session the server refuses
// the request anyway. The case that tells is a widget showing a guest over a session that is still
// alive, which the host page's signout message produces: it clears the user in the widget and
// leaves the cookies alone, so a request the form sent would be accepted
func TestComment_ShortcutSendsNothingWhenTheWidgetShowsAGuest(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	var posts atomic.Int32
	page.OnRequest(func(r playwright.Request) {
		if u, err := neturl.Parse(r.URL()); err == nil && r.Method() == http.MethodPost && u.Path == "/api/v1/comment" {
			posts.Add(1)
		}
	})

	_, err := page.Evaluate(`() => {
		document.querySelector('#remark42 iframe').contentWindow.postMessage({ signout: true }, '*');
	}`)
	require.NoError(t, err)
	waitVisible(t, frame.Locator(".auth-button"))

	form := frame.Locator(commentFormSel).First()
	waitHidden(t, form.Locator(`button[type="submit"]`), "the form of a guest still offers a Send button")

	field := form.Locator("textarea")
	require.NoError(t, field.Fill("typed in a form that shows a guest "+runID))
	require.NoError(t, field.Press("Control+Enter"))

	// the message is waited for first and required last: the wait gives a request the time to
	// leave, and a failure then names the comment that was sent, not only the message that is missing
	alertErr := form.Locator(`[role="alert"]`, playwright.LocatorLocatorOptions{HasText: "Please sign in to do this."}).
		WaitFor(playwright.LocatorWaitForOptions{
			State:   playwright.WaitForSelectorStateVisible,
			Timeout: new(float64(waitTimeout.Milliseconds())),
		})
	assert.Zero(t, posts.Load(), "the shortcut sent the comment from a form that shows nobody signed in")
	require.NoError(t, alertErr, "the form did not ask the guest to sign in")
}

// TestComment_AdminPinsAndVerifies covers two moderator actions that change what every reader
// sees. Both are server-side, so the assertions come after a reload on a second reader's page
// and not from the moderator's own optimistic render
func TestComment_AdminPinsAndVerifies(t *testing.T) {
	t.Parallel()

	text := "moderated " + runID

	// verification is a property of the user and outlives the run in the stack's database, so a
	// fixed name is only verifiable once: the next run would toggle an already verified author
	// off and wait for a badge that is being taken away
	author := newPage(t)
	authorFrame := openThread(t, author)
	signInAnon(t, author, authorFrame, anonName("moderated"))
	postComment(t, authorFrame, text)

	admin := newPage(t)
	adminFrame := openURL(t, admin, threadURL(t))
	signInDev(t, admin, adminFrame)

	admin.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	require.NoError(t, actions(adminFrame, text).Locator(`button:has-text("Pin")`).Click())
	// pinning re-renders the thread, and a click that lands during that render is lost, so wait
	// for the pinned region to exist before touching the same comment again
	waitVisible(t, adminFrame.Locator(`[role="region"][aria-label="Pinned comments"]`))

	// the verification toggle sits in the comment header beside the author, not in the action bar
	// nothing marks an author verified until an admin says so, and the icon is what says it did
	waitHidden(t, comment(adminFrame, text).Locator(`[title="Verified user"]`).First(),
		"the author was shown as verified before anyone verified them")
	require.NoError(t, comment(adminFrame, text).Locator(`[title="Toggle verification"]`).First().Click())
	waitVisible(t, comment(adminFrame, text).Locator(`[title="Verified user"]`).First())

	reader := newPage(t)
	readerFrame := openURL(t, reader, threadURL(t))

	pinned := readerFrame.Locator(`[role="region"][aria-label="Pinned comments"]`)
	waitVisible(t, pinned)
	waitVisible(t, pinned.Locator("article", playwright.LocatorLocatorOptions{HasText: text}))
	waitVisible(t, comment(readerFrame, text).Locator(`[title="Verified user"]`).First())

	// unpinning has to reach every reader too, so the region goes away instead of merely
	// emptying on the moderator's own page
	require.NoError(t, actions(adminFrame, text).Locator(`button:has-text("Unpin")`).Click())

	readerFrame = reload(t, reader)
	waitHidden(t, readerFrame.Locator(`[role="region"][aria-label="Pinned comments"]`),
		"the comment was unpinned but readers still see the pinned region")
}

// TestComment_ImageUploadRendersAndRecovers covers the upload path end to end, which nothing
// exercised in a browser: the file input, the temporary markdown the form writes while the request
// is in flight, the final picture URL, and the image actually loading in the posted comment.
// The second half is the part a reader notices most, since a failed upload that leaves the
// placeholder behind corrupts what they were writing
func TestComment_ImageUploadRendersAndRecovers(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	// a 1x1 png, written out inline so the case does not depend on a fixture file
	png, err := base64.StdEncoding.DecodeString(
		"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
	require.NoError(t, err)

	path := filepath.Join(t.TempDir(), "pixel.png")
	require.NoError(t, os.WriteFile(path, png, 0o600))

	form := frame.Locator(commentFormSel).First()
	textarea := form.Locator("textarea")
	// the draft the widget keeps for a reader who comes back, which is what a reload puts into the field
	draft := func(t *testing.T) string {
		t.Helper()
		saved, derr := textarea.Evaluate(`() => {
			const drafts = Object.values(JSON.parse(localStorage.getItem('__remark_comment_value')) ?? {});
			return drafts.length === 1 ? drafts[0] : JSON.stringify(drafts);
		}`, nil, playwright.LocatorEvaluateOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
		require.NoError(t, derr)
		return fmt.Sprint(saved)
	}
	// refuseUploads answers each upload after the first `accepted` with an error, once it is let go
	refuseUploads := func(t *testing.T, accepted int32) (unblock func()) {
		t.Helper()
		release := make(chan struct{})
		var once sync.Once
		unblock = func() { once.Do(func() { close(release) }) }
		var uploads atomic.Int32
		handler := func(route playwright.Route) {
			if uploads.Add(1) <= accepted {
				_ = route.Continue()
				return
			}
			go func() {
				<-release
				fulfillJSON(t, route, http.StatusInternalServerError, `{"code":0,"details":"upload failed","error":"nope"}`)
			}()
		}
		require.NoError(t, page.Route("**/api/v1/picture**", handler))
		t.Cleanup(func() {
			// a request still held would otherwise be held for good
			unblock()
			_ = page.Unroute("**/api/v1/picture**", handler)
		})
		return unblock
	}

	t.Run("a failed upload leaves the text as it was", func(t *testing.T) {
		// held until the in-flight state has been seen: without it the placeholder comes and
		// goes inside one frame, and "the text is unchanged" would hold just as well for an
		// upload that never started
		unblock := refuseUploads(t, 0)

		written := "before the upload " + runID
		require.NoError(t, textarea.Fill(written))
		require.NoError(t, form.Locator(`input[type="file"]`).SetInputFiles(path))

		eventually(t, waitTimeout, "the form never showed the upload in progress", func() bool {
			v, verr := textarea.InputValue()
			return verr == nil && v != written
		})
		assert.Equal(t, written, draft(t), "the draft saved during an upload holds its placeholder")
		unblock()

		waitVisible(t, form.Locator(`p[role="alert"]`))
		eventually(t, waitTimeout, "the upload placeholder was left in the text after the failure", func() bool {
			v, verr := textarea.InputValue()
			return verr == nil && v == written
		})
		assert.Equal(t, written, draft(t), "the draft saved after a failed upload holds its placeholder")
	})

	t.Run("a failed upload after one that worked leaves that one in the draft", func(t *testing.T) {
		unblock := refuseUploads(t, 1)
		written := "two uploads " + runID
		require.NoError(t, textarea.Fill(written))
		require.NoError(t, form.Locator(`input[type="file"]`).SetInputFiles([]string{path, path}))

		eventually(t, waitTimeout, "the second upload never started", func() bool {
			v, verr := textarea.InputValue()
			return verr == nil && strings.Contains(v, "/api/v1/picture/") && strings.Contains(v, "]()")
		})
		during := draft(t)
		assert.Contains(t, during, written)
		assert.Contains(t, during, "/api/v1/picture/", "the draft lost the picture uploaded first")
		assert.NotContains(t, during, "]()", "the draft saved during an upload holds its placeholder")
		unblock()

		waitVisible(t, form.Locator(`p[role="alert"]`))
		eventually(t, waitTimeout, "the text does not hold the first picture alone", func() bool {
			v, verr := textarea.InputValue()
			return verr == nil && v == during
		})
		assert.Equal(t, during, draft(t), "the draft and the text differ after the second upload failed")
	})

	t.Run("undo during an upload leaves the draft and the errors as they were", func(t *testing.T) {
		unblock := refuseUploads(t, 0)
		tooBig := filepath.Join(t.TempDir(), "big.png")
		require.NoError(t, os.WriteFile(tooBig, make([]byte, 6*1024*1024), 0o600))
		written := "undone during the upload " + runID
		require.NoError(t, textarea.Fill(""))
		require.NoError(t, textarea.PressSequentially(written))
		require.NoError(t, form.Locator(`input[type="file"]`).SetInputFiles([]string{tooBig, path}))

		alerts := form.Locator(`p[role="alert"]`)
		waitVisible(t, alerts.Filter(playwright.LocatorFilterOptions{HasText: "big.png"}))
		eventually(t, waitTimeout, "the second image never started", func() bool {
			v, verr := textarea.InputValue()
			return verr == nil && strings.Contains(v, "]()")
		})
		during, err := textarea.InputValue()
		require.NoError(t, err)

		require.NoError(t, textarea.Press("ControlOrMeta+z"))
		after, err := textarea.InputValue()
		require.NoError(t, err)
		assert.Equal(t, during, after, "undo changed the text the placeholder waits in")
		assert.Equal(t, written, draft(t), "the draft saved during an upload holds its placeholder")
		n, err := alerts.Count()
		require.NoError(t, err)
		assert.Equal(t, 1, n, "the error of the image that was refused went before the reader changed the text")

		unblock()
		waitVisible(t, alerts.Filter(playwright.LocatorFilterOptions{HasText: "pixel.png"}))
		eventually(t, waitTimeout, "the field stayed read-only after the upload", func() bool {
			editable, eerr := textarea.IsEditable(playwright.LocatorIsEditableOptions{
				Timeout: new(float64(pollTimeout.Milliseconds())),
			})
			return eerr == nil && editable
		})
		n, err = alerts.Count()
		require.NoError(t, err)
		assert.Equal(t, 2, n, "the errors of both images have to stay until the reader changes the text")
		waitValue(t, textarea, written, "the text after the second image was refused")
	})

	t.Run("a reload during an upload brings back what was written", func(t *testing.T) {
		holdRequests(t, page, "**/api/v1/picture**")
		written := "left during the upload " + runID
		require.NoError(t, textarea.Fill(written))
		require.NoError(t, form.Locator(`input[type="file"]`).SetInputFiles(path))
		eventually(t, waitTimeout, "the form never showed the upload in progress", func() bool {
			v, verr := textarea.InputValue()
			return verr == nil && v != written
		})

		reload(t, page)
		waitValue(t, textarea, written, "the text after a reload during an upload")
	})

	t.Run("an uploaded image is posted and renders", func(t *testing.T) {
		require.NoError(t, textarea.Fill("with an image "+runID+" "))
		require.NoError(t, form.Locator(`input[type="file"]`).SetInputFiles(path))

		eventually(t, waitTimeout, "the upload never produced a picture url", func() bool {
			v, verr := textarea.InputValue()
			return verr == nil && strings.Contains(v, "/api/v1/picture/")
		})

		require.NoError(t, form.Locator(`button[type="submit"]`).Click())
		posted := comment(frame, "with an image "+runID)
		waitVisible(t, posted)

		img := posted.Locator(`img[src*="/api/v1/picture/"]`).First()
		waitVisible(t, img)

		// visible is not loaded: a broken src renders as an empty box, and naturalWidth is the
		// only thing that says the bytes came back
		eventually(t, waitTimeout, "the posted image never loaded", func() bool {
			w, jerr := img.Evaluate("el => el.naturalWidth", nil)
			n, ok := w.(int)
			return jerr == nil && ok && n > 0
		})
	})

	t.Run("no image is sent on the session of another reader", func(t *testing.T) {
		var uploads atomic.Int32
		require.NoError(t, page.Route("**/api/v1/picture**", func(route playwright.Route) {
			uploads.Add(1)
			require.NoError(t, route.Fallback())
		}))
		other := "another uploader " + runID
		sessionFor(t, page, "dev_uploader"+runID, other)
		require.NoError(t, form.Locator(`input[type="file"]`).SetInputFiles([]string{path, path}))

		waitText(t, frame.Locator(`[title="Open your profile"]`), other, "the widget does not show whose session it is")
		eventually(t, waitTimeout, "the field stayed read-only after the refusal", func() bool {
			editable, eerr := textarea.IsEditable(playwright.LocatorIsEditableOptions{
				Timeout: new(float64(pollTimeout.Milliseconds())),
			})
			return eerr == nil && editable
		})
		assert.EqualValues(t, 1, uploads.Load(), "the second image went out on another reader's session")
		require.NoError(t, page.Unroute("**/api/v1/picture**"))
	})

	t.Run("no image is sent once the session has ended", func(t *testing.T) {
		var uploads atomic.Int32
		require.NoError(t, page.Route("**/api/v1/picture**", func(route playwright.Route) {
			uploads.Add(1)
			fulfillJSON(t, route, http.StatusUnauthorized, `{"error":"Unauthorized"}`)
		}))
		written := "signed out during the upload " + runID
		require.NoError(t, textarea.Fill(written))
		require.NoError(t, form.Locator(`input[type="file"]`).SetInputFiles([]string{path, path}))

		waitVisible(t, form.Locator(`p[role="alert"]`))
		eventually(t, waitTimeout, "the field stayed read-only after the refusal", func() bool {
			editable, eerr := textarea.IsEditable(playwright.LocatorIsEditableOptions{
				Timeout: new(float64(pollTimeout.Milliseconds())),
			})
			return eerr == nil && editable
		})
		waitValue(t, textarea, written, "the text after the refusal")
		assert.EqualValues(t, 1, uploads.Load(), "the second image could go out on another account's session")
	})
}

// TestComment_BlockedAuthorCannotPost covers the refusal a blocked author meets. The backend
// answers with its own code, and the widget has to turn that into something the reader can read
// instead of swallowing it, which is the half no unit test can speak for
func TestComment_BlockedAuthorCannotPost(t *testing.T) {
	t.Parallel()

	text := "before the block " + runID

	// the block is permanent and the stack's database outlives the run, so a fixed name would
	// only be postable once: every later run would find the author already blocked
	author := newPage(t)
	authorFrame := openThread(t, author)
	signInAnon(t, author, authorFrame, anonName("blocked"))
	postComment(t, authorFrame, text)

	admin := newPage(t)
	adminFrame := openURL(t, admin, threadURL(t))
	signInDev(t, admin, adminFrame)

	var question atomic.Value
	admin.OnDialog(func(d playwright.Dialog) {
		question.Store(d.Message())
		_ = d.Accept()
	})
	_, err := actions(adminFrame, text).Locator("select").SelectOption(playwright.SelectOptionValues{
		Values: &[]string{"permanently"},
	})
	require.NoError(t, err)
	// a permanent block deletes the author's comments on the site, and the question says so
	eventually(t, waitTimeout, "the block was not asked about", func() bool { return question.Load() != nil })
	assert.Contains(t, question.Load(), "A permanent block deletes all of their comments on this site.",
		"the question for a permanent block did not say it deletes the comments")

	// the author's own page still believes it can post, which is the point: the refusal has to
	// come back from the server and be shown
	form := authorFrame.Locator(commentFormSel).First()
	submitForm(t, form, "after the block "+runID)

	// not scoped to the form: the widget re-renders the whole panel once the server reports the
	// author as blocked, so where the message lands is not the point, only that it is said
	waitVisible(t, authorFrame.Locator("text=blocked").First())
}

// TestComment_BlockedAuthorIsOfferedNoEdit covers a commenter blocked while the edit window is open: the server takes no
// edit from them and still lets them delete the comment, so Edit goes with the next load and Delete stays
func TestComment_BlockedAuthorIsOfferedNoEdit(t *testing.T) {
	t.Parallel()

	text := "no edit once blocked " + runID
	author := newPage(t)
	authorFrame := openThread(t, author)
	signInAnon(t, author, authorFrame, anonName("noedit"))
	postComment(t, authorFrame, text)
	waitVisible(t, actions(authorFrame, text).Locator(`button:has-text("Edit")`))

	admin := newPage(t)
	admin.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	adminFrame := openURL(t, admin, threadURL(t))
	signInDev(t, admin, adminFrame)
	moderation := actions(adminFrame, text)
	_, err := moderation.Locator("select").SelectOption(playwright.SelectOptionValues{Values: &[]string{"1440m"}})
	require.NoError(t, err)
	waitVisible(t, moderation.Locator(`button:has-text("Unblock")`))

	setSort(t, authorFrame, sortOldestFirst)
	// the badge of a blocked author, which only the thread as loaded again shows
	waitVisible(t, comment(authorFrame, text).Locator(".comment-status"))
	own := actions(authorFrame, text)
	waitVisible(t, own.Locator(`button:has-text("Delete")`))
	edits, err := own.Locator(`button:has-text("Edit")`).Count()
	require.NoError(t, err)
	assert.Zero(t, edits, "a blocked commenter is offered an edit the server refuses")
}

// TestComment_BlockAfterUnblockReachesTheSameUser covers changing the length of a block, which a
// moderator does by taking the block back and blocking again from the same comment. Unblock
// rewrites the author on that user's comments in the page, and the next block is sent for
// whoever that author is by then. Only a thread whose first comment belongs to somebody else
// tells the right author from the wrong one
func TestComment_BlockAfterUnblockReachesTheSameUser(t *testing.T) {
	t.Parallel()

	moderatedName, bystanderName := anonName("reblocked"), anonName("bystander")
	moderatedText := "to be moderated " + runID
	bystanderText := "nothing to moderate here " + runID

	moderated := newPage(t)
	moderatedFrame := openThread(t, moderated)
	signInAnon(t, moderated, moderatedFrame, moderatedName)
	postComment(t, moderatedFrame, moderatedText)

	bystander := newPage(t)
	bystanderFrame := openURL(t, bystander, threadURL(t))
	signInAnon(t, bystander, bystanderFrame, bystanderName)
	postComment(t, bystanderFrame, bystanderText)

	admin := newPage(t)
	adminFrame := openURL(t, admin, threadURL(t))
	signInDev(t, admin, adminFrame)

	// the newest thread comes first under the default sort. With the moderated comment on top
	// the case would pass whichever comment the author is taken from
	first, err := adminFrame.Locator("article").First().InnerText()
	require.NoError(t, err)
	require.Contains(t, first, bystanderText, "the bystander's comment is not the first on the page")

	var mu sync.Mutex
	var blockedUsers []string
	admin.OnRequest(func(r playwright.Request) {
		u, perr := neturl.Parse(r.URL())
		if perr != nil || r.Method() != http.MethodPut || !strings.HasPrefix(u.Path, "/api/v1/admin/user/") {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		blockedUsers = append(blockedUsers, strings.TrimPrefix(u.Path, "/api/v1/admin/user/"))
	})
	admin.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })

	moderation := actions(adminFrame, moderatedText)
	blockForADay := func() {
		t.Helper()
		_, serr := moderation.Locator("select").SelectOption(playwright.SelectOptionValues{Values: &[]string{"1440m"}})
		require.NoError(t, serr)
		waitVisible(t, moderation.Locator(`button:has-text("Unblock")`))
	}

	blockForADay()
	require.NoError(t, moderation.Locator(`button:has-text("Unblock")`).Click())
	waitVisible(t, moderation.Locator("select"))

	shown, err := comment(adminFrame, moderatedText).InnerText()
	require.NoError(t, err)
	assert.Contains(t, shown, moderatedName, "the unblocked user's comment no longer shows its author")
	assert.NotContains(t, shown, bystanderName, "the unblocked user's comment shows the author of the first comment")

	blockForADay()

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, blockedUsers, 3, "expected a block, an unblock and a block, got requests for %v", blockedUsers)
	assert.Equal(t, blockedUsers[0], blockedUsers[1], "the unblock went to another user than the block")
	assert.Equal(t, blockedUsers[0], blockedUsers[2], "the block after an unblock went to another user")
}

// sessionFor gives the page's browser a session of a user the server did not sign in itself, as a site
// that shares SECRET with remark42 and signs its own readers in does. The id is that site's own, but for
// its start: the server takes a session only of a user whose id starts with the name of a sign-in it has
func sessionFor(t *testing.T, page playwright.Page, id, name string) {
	t.Helper()

	xsrf := "e2e-" + runID
	claims, err := json.Marshal(map[string]any{
		"user": map[string]string{"id": id, "name": name},
		"aud":  "remark", "iss": "remark42", "jti": xsrf,
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	require.NoError(t, err)
	unsigned := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(claims)
	mac := hmac.New(sha256.New, []byte("12345")) // SECRET in compose-e2e-test.yml
	mac.Write([]byte(unsigned))
	jwt := unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	require.NoError(t, page.Context().AddCookies([]playwright.OptionalCookie{
		{Name: "JWT", Value: jwt, URL: new(baseURL)},
		{Name: "XSRF-TOKEN", Value: xsrf, URL: new(baseURL)},
	}))
}

// TestComment_ModeratesAnAuthorWithASlashInTheID covers a user id from outside the built-in sign-ins,
// which hash theirs: one with characters that mean something in an address has to reach the server as
// that user, or verifying and blocking them fails
func TestComment_ModeratesAnAuthorWithASlashInTheID(t *testing.T) {
	t.Parallel()

	id := "dev_team/member?" + runID
	text := "from an author with a slash " + runID
	author := newPage(t)
	sessionFor(t, author, id, "slashmember")
	authorFrame := openThread(t, author)
	postComment(t, authorFrame, text)

	admin := newPage(t)
	adminFrame := openURL(t, admin, threadURL(t))
	signInDev(t, admin, adminFrame)
	admin.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })

	// the user as the server has them, whatever the moderator's page shows
	type flags struct {
		ID       string `json:"id"`
		Block    bool   `json:"block"`
		Verified bool   `json:"verified"`
	}
	stored := func() (user flags) {
		t.Helper()
		status, body := pageFetch(t, admin, http.MethodGet,
			baseURL+"/api/v1/admin/user/"+neturl.PathEscape(id)+"?site=remark", nil)
		require.Equal(t, http.StatusOK, status, body)
		require.NoError(t, json.Unmarshal([]byte(body), &user))
		return user
	}

	toggle := comment(adminFrame, text).Locator(`[title="Toggle verification"]`).First()
	badge := comment(adminFrame, text).Locator(`[title="Verified user"]`).First()
	require.NoError(t, toggle.Click())
	waitVisible(t, badge)
	assert.Equal(t, flags{ID: id, Verified: true}, stored())
	require.NoError(t, badge.Click())
	waitHidden(t, badge, "the verification was not taken back")
	assert.Equal(t, flags{ID: id}, stored())

	moderation := actions(adminFrame, text)
	_, err := moderation.Locator("select").SelectOption(playwright.SelectOptionValues{Values: &[]string{"1440m"}})
	require.NoError(t, err)
	unblock := moderation.Locator(`button:has-text("Unblock")`)
	waitVisible(t, unblock)
	assert.Equal(t, flags{ID: id, Block: true}, stored())
	require.NoError(t, unblock.Click())
	waitVisible(t, moderation.Locator("select"))
	assert.Equal(t, flags{ID: id}, stored())
}

// TestComment_ReadOnlyThreadTakesTheFormAway covers the admin switch that closes a thread. A
// reader arriving afterwards has to find no way to post, and the state has to come from the
// server and not from the admin's own page
func TestComment_ReadOnlyThreadTakesTheFormAway(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	url := threadURL(t)
	frame := openURL(t, page, url)
	signInDev(t, page, frame)

	// a comment to hang the Reply action on. Without one the thread is empty and an assertion that
	// Reply is gone passes whether or not read-only has anything to do with it
	text := "locked thread reply " + runID
	postComment(t, frame, text)
	waitVisible(t, actions(frame, text).Locator(`button:has-text("Reply")`))

	// the admin panel swaps its own button instead of showing the read-only notice, which is
	// what an ordinary reader gets
	require.NoError(t, frame.Locator(`button:has-text("Disable comments")`).Click())
	waitVisible(t, frame.Locator(`button:has-text("Enable comments")`))

	// not openURL: it waits for a comment form, and a read-only thread is exactly the case with
	// no form to wait for
	reader := newPage(t)
	_, err := reader.Goto(url, playwright.PageGotoOptions{WaitUntil: playwright.WaitUntilStateDomcontentloaded})
	require.NoError(t, err)

	readerFrame := reader.FrameLocator("#remark42 iframe")
	// an exact match on the status: `text=` is a case-insensitive substring, so any comment whose
	// own text contains the phrase would satisfy it too, and two matches is a strict-mode failure
	waitVisible(t, readerFrame.Locator(`text="Comments disabled"`))
	waitHidden(t, readerFrame.Locator(commentFormSel).First(),
		"the thread is read-only but a reader is still shown a comment form")
	// the form and the per-comment Reply action are separate controls, and a thread that takes one
	// away has to take the other with it
	waitVisible(t, comment(readerFrame, text))
	waitHidden(t, readerFrame.Locator(`button:has-text("Reply")`).First(),
		"the thread is read-only but a reader is still offered Reply on a comment")

	require.NoError(t, frame.Locator(`button:has-text("Enable comments")`).Click())
	waitVisible(t, frame.Locator(commentFormSel).First())
}

// TestComment_AdminActionsKeepTheirOrder covers the order of the moderation actions, which nothing
// else asserts: every other case reaches one of them by name, so any arrangement passes.
//
// The order is what a moderator's hand learns, and Delete sits at the end of it deliberately. A
// reshuffle that moved Delete next to Hide would pass every other case in this file while making
// the destructive action the neighbor of a routine one. Approve follows Pin: both change the
// comment rather than act on its author, and it reads Disapprove here because this post keeps no
// premoderation, so the comment is approved from the start
func TestComment_AdminActionsKeepTheirOrder(t *testing.T) {
	t.Parallel()

	text := "admin action order " + runID
	author := newPage(t)
	authorFrame := openThread(t, author)
	signInAnon(t, author, authorFrame, anonName("actionorder"))
	postComment(t, authorFrame, text)

	admin := newPage(t)
	adminFrame := openURL(t, admin, threadURL(t))
	signInDev(t, admin, adminFrame)

	additional := comment(adminFrame, text).Locator(".comment-actions-additional").First()
	waitVisible(t, additional)

	labels, err := additional.Locator("> *").AllTextContents()
	require.NoError(t, err)
	require.Len(t, labels, 6, "the moderation menu no longer holds six actions: %v", labels)

	want := []string{"Hide user", "Copy", "Pin", "Disapprove", "Block", "Delete"}
	for i, expected := range want {
		assert.Contains(t, labels[i], expected,
			"the moderation actions are out of order, wanted %v, got %v", want, labels)
	}

	// what is copied is for TestComment_CopyWritesTheNameTheTimeAndTheShownText
	require.NoError(t, additional.Locator(`button:has-text("Copy")`).Click())
	waitVisible(t, additional.Locator(`button:has-text("Copied!")`))
}

// TestComment_CopyWritesTheNameTheTimeAndTheShownText covers what Copy puts on the clipboard, which the
// Copied! label does not tell: the author, the time as the header words it, and the text as the reader
// sees it, without its Markdown. A folded comment shows no text, and its copy has none. The clipboard and its
// items are stood in for: the suite's pages come over plain http, where a browser has neither
func TestComment_CopyWritesTheNameTheTimeAndTheShownText(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	require.NoError(t, page.AddInitScript(playwright.Script{Content: new(`
		window.ClipboardItem = class { constructor(parts) { this.parts = parts; } };
		Object.defineProperty(navigator, 'clipboard', { configurable: true, value: {
			write: async ([item]) => { window.copied = await item.parts['text/plain'].text(); },
		} });
	`)}))
	frame := openThread(t, page)
	signInDev(t, page, frame)

	text := "copied " + runID
	posted := postCommentMatching(t, frame, text+" with **bold** words", text)
	name, err := pollText(posted.Locator(".comment-username"))
	require.NoError(t, err)
	when, err := pollText(posted.Locator(".comment-time"))
	require.NoError(t, err)

	copied := func(article playwright.Locator, want, msg string) {
		t.Helper()
		require.NoError(t, article.Locator(`.comment-actions-additional button:has-text("Copy")`).Click())
		waitVisible(t, article.Locator(`button:has-text("Copied!")`))
		got, evalErr := article.Evaluate(`(el) => el.ownerDocument.defaultView.copied`, nil)
		require.NoError(t, evalErr)
		assert.Equal(t, want, strings.TrimSpace(fmt.Sprint(got)), msg)
	}
	copied(posted, name+" "+when+"\n"+text+" with bold words", "the copy of a comment")
	id, err := posted.GetAttribute("id")
	require.NoError(t, err)

	// only a comment with a reply folds
	require.NoError(t, actions(frame, text).Locator(`button:has-text("Reply")`).Click())
	reply := "answer to the copy " + runID
	submitForm(t, replyForm(t, frame), reply)
	waitVisible(t, comment(frame, reply))
	article := frame.Locator("article#" + id)
	require.NoError(t, frame.Locator(`[role="listitem"]:has(> article#`+id+`) > button.thread-collapse-button`).Click())
	waitVisible(t, article.Locator(".comment-collapsed-note"))
	// Copied! turns back to Copy after three seconds
	waitVisible(t, article.Locator(`.comment-actions-additional button:text-is("Copy")`))
	copied(article, name+" "+when, "the copy of a folded comment")
}

// TestComment_CopySaysCopiedOnlyWhenItWas covers a browser that refuses the clipboard to the widget's frame, as Chromium
// does on every https site: Copied! was shown with nothing copied. The text now goes through a selection, as over plain
// http, and Copied! waits for it
func TestComment_CopySaysCopiedOnlyWhenItWas(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	require.NoError(t, page.AddInitScript(playwright.Script{Content: new(`
		window.ClipboardItem = class {};
		Object.defineProperty(navigator, 'clipboard', { configurable: true, value: {
			write: async () => { throw new DOMException('blocked by a permissions policy', 'NotAllowedError'); },
		} });
		document.addEventListener('copy', () => { window.copied = getSelection().toString(); });
	`)}))
	frame := openThread(t, page)
	signInDev(t, page, frame)
	text := "copied without the clipboard API " + runID
	postComment(t, frame, text)
	article := comment(frame, text)
	button := article.Locator(`.comment-actions-additional button:has-text("Copy")`)

	allow := func(allowed bool) {
		t.Helper()
		_, err := article.Evaluate(`(el, allowed) => {
			const doc = el.ownerDocument;
			delete doc.execCommand;
			if (!allowed) doc.execCommand = () => false;
			doc.defaultView.copied = '';
		}`, allowed)
		require.NoError(t, err)
	}

	allow(false)
	require.NoError(t, button.Click())
	n, err := article.Locator(`button:has-text("Copied!")`).Count()
	require.NoError(t, err)
	assert.Zero(t, n, "the widget says Copied! with nothing copied")

	allow(true)
	require.NoError(t, button.Click())
	waitVisible(t, article.Locator(`button:has-text("Copied!")`))
	got, err := article.Evaluate(`(el) => el.ownerDocument.defaultView.copied`, nil)
	require.NoError(t, err)
	assert.Contains(t, fmt.Sprint(got), text, "the comment was not copied")
}

// TestComment_AdminViewWrapsCleanlyOnAPhone covers #746: on a 320px phone the moderation actions do not
// fit beside Reply, and they wrapped into a block of their own beside it, with Reply centered against the
// block and the bullet before its first line; the admin's switches above the form broke the same way, the
// second one starting its line with a bullet. Now the actions take lines of their own from Reply's edge,
// the switches move as one under the reader's name, and the bullet that would start a line is clipped.
// The switches' bullet is not looked for on the screen: their line starts at the frame's edge, which
// would hide it whether the widget clips it or not
//
// Touch emulation matters: a pointer that hovers hides the actions until it hovers over them, and the
// bullet checks would then pass on a blank row
func TestComment_AdminViewWrapsCleanlyOnAPhone(t *testing.T) {
	t.Parallel()

	text := "admin view on a phone " + runID
	author := newPage(t)
	authorFrame := openThread(t, author)
	signInAnon(t, author, authorFrame, anonName("phone"))
	postComment(t, authorFrame, text)

	admin := newPageInContext(t, browser, playwright.BrowserNewContextOptions{
		Viewport: &playwright.Size{Width: 320, Height: 800},
		IsMobile: new(true),
		HasTouch: new(true),
	})
	adminFrame := openURL(t, admin, threadURL(t))
	signInDev(t, admin, adminFrame)

	row := actions(adminFrame, text)
	first := row.Locator(".comment-actions-additional > *").First()
	waitVisible(t, first)
	// boxes and the screen are read in the viewport, which the comment sits below
	require.NoError(t, row.ScrollIntoViewIfNeeded())
	reply := box(t, row.Locator("> button").First())
	moved := box(t, first)
	assert.GreaterOrEqual(t, moved.Y, reply.Y+reply.Height,
		"the moderation actions should start a line under Reply on a 320px phone, Reply %+v, first action %+v",
		reply, moved)
	assert.InDelta(t, reply.X, moved.X, 1,
		"the line of moderation actions should start at Reply's edge, not indented beside it")
	assert.True(t, blank(t, admin, moved.X-14, moved.Y, 12, moved.Height),
		"a bullet is drawn before the line of moderation actions")

	panel := adminFrame.Locator(".auth-panel")
	require.NoError(t, panel.ScrollIntoViewIfNeeded())
	user := box(t, panel.Locator(".auth-panel-user"))
	switches := panel.Locator(".auth-panel-column_separated > *")
	waitVisible(t, switches.Nth(1))
	settings, readOnly := box(t, switches.Nth(0)), box(t, switches.Nth(1))
	assert.GreaterOrEqual(t, settings.Y, user.Y+user.Height,
		"the admin's switches should move under the reader's name when they do not fit beside it")
	assert.InDelta(t, settings.Y, readOnly.Y, 1,
		"the two switches should share a line, the second one at %+v broke away from the first at %+v",
		readOnly, settings)
}

// box is the element's place in the viewport, failing the test where it has none
func box(t *testing.T, loc playwright.Locator) playwright.Rect {
	t.Helper()
	b, err := loc.BoundingBox()
	require.NoError(t, err)
	require.NotNil(t, b, "the element is not laid out")
	return *b
}

// blank reports whether the page draws a single color across the rectangle, so nothing such as a bullet
// is drawn there. It reads the screen, since a bullet drawn in CSS has no element to find
func blank(t *testing.T, page playwright.Page, x, y, width, height float64) bool {
	t.Helper()
	shot, err := page.Screenshot(playwright.PageScreenshotOptions{
		Clip: &playwright.Rect{X: x, Y: y, Width: width, Height: height},
	})
	require.NoError(t, err)
	img, _, err := image.Decode(bytes.NewReader(shot))
	require.NoError(t, err)
	return uniform(img)
}

func uniform(img image.Image) bool {
	b := img.Bounds()
	r0, g0, b0, _ := img.At(b.Min.X, b.Min.Y).RGBA()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if r, g, bl, _ := img.At(x, y).RGBA(); r != r0 || g != g0 || bl != b0 {
				return false
			}
		}
	}
	return true
}

// TestComment_HeldCommentWithPremoderationOff covers a comment held before PREMODERATION was set to none,
// which stays held until an admin approves it. No instance of the stack runs with none, and the widget reads
// the mode from the config alone, so the pages are served a config with premoderation off while the stack's own
// links mode holds the comment, a link in it. With premoderation off the widget still marks the held comment for
// the admin and offers Approve on it, and only on it, and a guest sees the widget's sentence in place of its text
// and no mark. The mark is a label between the comment's header line and its text, for the author as for the admin
func TestComment_HeldCommentWithPremoderationOff(t *testing.T) {
	t.Parallel()

	held := "held before premoderation was off " + runID
	author := newPage(t)
	authorFrame := openThread(t, author)
	signInAnon(t, author, authorFrame, anonName("heldoff"))
	postCommentMatching(t, authorFrame, held+" [a link](https://example.com)", held)

	off := map[string]any{"premoderation": false}
	admin := newPage(t)
	rewritten := configWith(t, admin, baseURL, probeURL, off)
	adminFrame := openThread(t, admin)
	require.True(t, rewritten.Load(), "the widget loaded without asking for the config this case changes")
	signInDev(t, admin, adminFrame)

	approve := comment(adminFrame, held).Locator(".comment-actions-additional").First().Locator(`button:text-is("Approve")`)
	waitVisible(t, approve)
	assertPendingLabel(t, comment(adminFrame, held), "the admin")
	assertPendingLabel(t, comment(authorFrame, held), "the author")

	// an approved comment offers neither action with premoderation off
	approved := "approved reply " + runID
	require.NoError(t, actions(adminFrame, held).Locator(`button:has-text("Reply")`).Click())
	submitForm(t, replyForm(t, adminFrame), approved)
	approvedMenu := comment(adminFrame, approved).Locator(".comment-actions-additional").First()
	waitVisible(t, approvedMenu.Locator(`button:has-text("Pin")`))
	for _, name := range []string{"Approve", "Disapprove"} {
		n, err := approvedMenu.Locator(`button:text-is("` + name + `")`).Count()
		require.NoError(t, err)
		assert.Zero(t, n, "an approved comment offers %s with premoderation off", name)
	}

	// the reply keeps the held comment in a guest's thread, with the widget's sentence in place of its text
	guest := newPage(t)
	configWith(t, guest, baseURL, probeURL, off)
	guestFrame := openThread(t, guest)
	waitVisible(t, comment(guestFrame, approved))
	waitVisible(t, guestFrame.Locator("article", playwright.FrameLocatorLocatorOptions{HasText: "This comment is pending approval"}))
	marks, err := guestFrame.Locator(".comment-warning").Count()
	require.NoError(t, err)
	assert.Zero(t, marks, "a guest sees the pending label")

	reader := newPage(t)
	configWith(t, reader, baseURL, probeURL, off)
	readerFrame := openThread(t, reader)
	signInEmail(t, reader, readerFrame, anonName("heldreader"), "heldreader"+strings.ToLower(runID)+"@example.com")
	waitVisible(t, actions(readerFrame, approved).Locator(`button:has-text("Reply")`))
	masked := readerFrame.Locator("article", playwright.FrameLocatorLocatorOptions{HasText: "This comment is pending approval"})
	waitVisible(t, masked.Locator(".comment-votes_disabled"))
	n, err := masked.Locator(`button:has-text("Reply")`).Count()
	require.NoError(t, err)
	assert.Zero(t, n, "Reply is offered on a comment the reader may not see")

	require.NoError(t, approve.Click())
	waitHidden(t, approve, "Approve stayed on the comment it approved")
	waitHidden(t, comment(adminFrame, held).GetByText("Comment pending approval"),
		"the approved comment is still marked as pending")

	guestFrame = openThread(t, guest)
	waitVisible(t, comment(guestFrame, held))
}

// the server takes no reply to a held comment from a reader who may not see it, and deleting it leaves it held
func TestComment_HeldWhileItsReplyFormIsOpen(t *testing.T) {
	t.Parallel()

	text, answer := "held later "+runID, "the answer that keeps it "+runID
	author := newPage(t)
	authorFrame := openThread(t, author)
	signInAnon(t, author, authorFrame, anonName("heldlater"))
	postComment(t, authorFrame, text)

	admin := newPage(t)
	admin.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	adminFrame := openThread(t, admin)
	signInDev(t, admin, adminFrame)
	require.NoError(t, actions(adminFrame, text).Locator(`button:text-is("Reply")`).Click())
	submitForm(t, replyForm(t, adminFrame), answer)
	waitVisible(t, comment(adminFrame, answer))

	reader := newPage(t)
	frame := openThread(t, reader)
	signInEmail(t, reader, frame, anonName("replying"), "replying"+strings.ToLower(runID)+"@example.com")
	require.NoError(t, actions(frame, text).Locator(`button:text-is("Reply")`).Click())
	draft := "not sent yet " + runID
	require.NoError(t, replyForm(t, frame).Locator("textarea").Fill(draft))

	require.NoError(t, comment(adminFrame, text).Locator(`button:text-is("Disapprove")`).Click())
	waitVisible(t, comment(adminFrame, text).Locator(`button:text-is("Approve")`))

	setSort(t, frame, "+time")
	masked := frame.Locator("article", playwright.FrameLocatorLocatorOptions{HasText: "This comment is pending approval"})
	waitVisible(t, masked)
	got, err := replyForm(t, frame).Locator("textarea").InputValue()
	require.NoError(t, err)
	assert.Equal(t, draft, got, "the open form lost its text")
	require.NoError(t, masked.Locator(".comment-actions").First().Locator(`button:text-is("Cancel")`).Press("Enter"))
	waitHidden(t, masked.Locator("textarea"), "Cancel did not close the form")
	assert.Equal(t, "button:Reply in This comment is pending approval", focused(t, frame), "the keyboard lost its place")

	require.NoError(t, comment(adminFrame, text).Locator(`button:text-is("Delete")`).Click())
	waitVisible(t, adminFrame.Locator("article", playwright.FrameLocatorLocatorOptions{HasText: "This comment was deleted"}))
	frame = reload(t, reader)
	waitVisible(t, actions(frame, answer).Locator(`button:text-is("Reply")`))
	deleted := frame.Locator("article", playwright.FrameLocatorLocatorOptions{HasText: "This comment was deleted"})
	waitVisible(t, deleted)
	require.NoError(t, deleted.Locator(`button:text-is("Reply")`).Click(), "the unsent reply can't be opened")
	got, err = replyForm(t, frame).Locator("textarea").InputValue()
	require.NoError(t, err)
	assert.Equal(t, draft, got, "the unsent reply was not restored")

	require.NoError(t, replyForm(t, frame).Locator("textarea").Fill(""))
	setSort(t, frame, sortNewestFirst)
	require.NoError(t, deleted.Locator(".comment-actions").First().Locator(`button:text-is("Cancel")`).Press("Enter"),
		"an open form without a text lost its Cancel")
	waitHidden(t, deleted.Locator("textarea"), "Cancel did not close the form")
	assert.Equal(t, "button:Hide user in This comment was deleted", focused(t, frame), "the keyboard lost its place")
	n, err := deleted.Locator(`button:text-is("Reply")`).Count()
	require.NoError(t, err)
	assert.Zero(t, n, "Reply is offered on a held comment without an unsent reply")
}

// assertPendingLabel checks that the label of a held comment stands on a line of its own, under the author and
// the time and above the text, starts where the text does, and has a background of its own
func assertPendingLabel(t *testing.T, held playwright.Locator, viewer string) {
	t.Helper()
	label := held.Locator(".comment-warning", playwright.LocatorLocatorOptions{HasText: "Comment pending approval"}).First()
	waitVisible(t, label)
	require.NoError(t, label.ScrollIntoViewIfNeeded())
	info, mark, text := box(t, held.Locator(".comment-info").First()), box(t, label), box(t, held.Locator(".comment-text").First())
	assert.GreaterOrEqual(t, mark.Y, info.Y+info.Height, "the label shares a line with the author and the time for %s", viewer)
	assert.LessOrEqual(t, mark.Y+mark.Height, text.Y, "the label is not above the text for %s", viewer)
	assert.InDelta(t, text.X, mark.X, 1, "the label does not start where the text does for %s", viewer)
	background, err := label.Evaluate("el => getComputedStyle(el).backgroundColor", nil)
	require.NoError(t, err)
	assert.NotEqual(t, "rgba(0, 0, 0, 0)", background, "the label has no background for %s", viewer)
}

// TestComment_EditCountdownCountsDown covers what the countdown says, which nothing else reads.
// TestComment_EditWithinTheDeadline waits for the element and TestComment_EditExpiresAfterTheDeadline
// waits for it to go, so a timer rendering blank, showing the wrong unit, or frozen at its starting
// value passes both of them while telling the reader nothing about how long they have left.
//
// Runs against the short-edit instance so the window is small enough to watch a tick.
func TestComment_EditCountdownCountsDown(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openURL(t, page, threadURLOn(t, shortEditURL))
	signInAnon(t, page, frame, anonName("countdown"))

	text := "countdown " + runID
	postedAt := time.Now()
	postComment(t, frame, text)

	timer := actions(frame, text).Locator(`[role="timer"]`)
	waitVisible(t, timer)

	// the whole shape, not just the digits: trimming a suffix that is not there and parsing what
	// is left accepts a bare number, and the unit is part of what the reader is being told
	countdownShape := regexp.MustCompile(`^\d+s$`)
	seconds := func() int {
		t.Helper()
		// pollText and not TextContent: this runs inside eventually, and a bare read carries
		// playwright's own 30s default, which outlives the loop's budget and reports the wrong
		// failure
		shown, err := pollText(timer)
		require.NoError(t, err)
		trimmed := strings.TrimSpace(shown)
		require.Truef(t, countdownShape.MatchString(trimmed),
			"the countdown reads %q, which is not a number of seconds", shown)
		n, convErr := strconv.Atoi(strings.TrimSuffix(trimmed, "s"))
		require.NoError(t, convErr)
		return n
	}

	first := seconds()
	// bounded from below as well as above, or a countdown starting at 2s would satisfy the shape,
	// stay under the window and still decrease while telling the reader something wrong. The floor
	// comes from the time actually spent since the comment was posted rather than a fixed number,
	// since under -parallel 4 the setup can take seconds the scheduler decides
	spent := int(time.Since(postedAt).Seconds())
	assert.GreaterOrEqual(t, first, int(editWindow.Seconds())-spent-1,
		"the countdown started %ds below the edit window, having spent %ds getting there", int(editWindow.Seconds())-first, spent)
	// the widget rounds the remaining time up, so a fifteen second window reads 16 at the moment
	// the comment lands
	assert.LessOrEqual(t, first, int(editWindow.Seconds())+1,
		"the countdown starts above the edit window the instance was given")

	// it has to move, or a value hard-coded at the window would satisfy everything above
	eventually(t, waitTimeout, "the countdown never decreased", func() bool {
		return seconds() < first
	})
}

// TestComment_ActionsDependOnWhoseCommentItIs covers which moderation actions an ordinary reader is
// offered, which the rest of the suite only ever exercises as an admin:
// TestThread_HideUserLeavesALineAndTheReplies clicks Hide from a reader signed in with signInDev, and
// the stack gives that user ADMIN_SHARED_ID, so making either action admin-only would pass every
// other case here.
//
// One reader, two comments, so each half is the other's positive control: a rule that dropped both
// actions everywhere would satisfy an absence assertion on its own.
func TestComment_ActionsDependOnWhoseCommentItIs(t *testing.T) {
	t.Parallel()

	other := newPage(t)
	otherFrame := openThread(t, other)
	signInAnon(t, other, otherFrame, anonName("actorsforeign"))
	foreign := "foreign comment " + runID
	postComment(t, otherFrame, foreign)

	reader := newPage(t)
	readerFrame := openURL(t, reader, threadURL(t))
	signInAnon(t, reader, readerFrame, anonName("actorsown"))
	own := "own comment " + runID
	postComment(t, readerFrame, own)

	waitVisible(t, comment(readerFrame, foreign))

	// on their own comment the reader may delete but has nobody to hide
	waitVisible(t, actions(readerFrame, own).Locator(`button:has-text("Delete")`))
	waitHidden(t, actions(readerFrame, own).Locator(`button:has-text("Hide")`),
		"the widget offered to hide the reader's own author")

	// on another reader's comment the reverse: hideable, not deletable
	waitVisible(t, actions(readerFrame, foreign).Locator(`button:has-text("Hide")`))
	waitHidden(t, actions(readerFrame, foreign).Locator(`button:has-text("Delete")`),
		"the widget offered an ordinary reader the delete action on someone else's comment")
}

// TestComment_ReplyKeepsItsTextWhileTheCommentDrawsAgain opens a reply under someone else's comment,
// types into it and votes on the comment, in every engine. The vote draws the comment again with
// its new score, and the reply under it has to be the same field still, with the text and the
// selection the reader left in it. A form made again on every draw would bring the draft back from
// storage, so the text alone would not tell: the field carries a mark only the original has.
//
// Every engine has to reach the instance and sign in, so the thread is on the instance that takes
// anonymous votes, over its loopback address: only Chromium resolves the instances' names
func TestComment_ReplyKeepsItsTextWhileTheCommentDrawsAgain(t *testing.T) {
	t.Parallel()

	thread := threadURLOn(t, "http://"+parseServices(anonVoteURL)[0].loopback())
	text := "redraw target " + runID
	authorPage := newPage(t)
	authorFrame := openURL(t, authorPage, thread)
	signInAnon(t, authorPage, authorFrame, anonName("redrawauthor"))
	postComment(t, authorFrame, text)

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		engine := page.Context().Browser().BrowserType().Name()
		frame := openURL(t, page, thread)
		signInAnon(t, page, frame, anonName("redrawvoter"+engine))
		target := comment(frame, text)
		waitVisible(t, target)

		require.NoError(t, actions(frame, text).Locator(`button:has-text("Reply")`).Click())
		field := replyForm(t, frame).Locator("textarea")
		require.NoError(t, field.PressSequentially("half a reply"))
		_, err := field.Evaluate(`el => { el.setSelectionRange(5, 7); el.e2eKept = true; }`, nil)
		require.NoError(t, err)

		before, err := score(frame, text).InnerText()
		require.NoError(t, err)
		require.NoError(t, target.Locator(`button[title="Vote up"]`).Click())
		want, err := strconv.Atoi(strings.TrimSpace(before))
		require.NoError(t, err)
		waitText(t, score(frame, text), strconv.Itoa(want+1), "the vote did not count")
		// the score shows at once, before the answer; the comment draws again with the vote the
		// store keeps once the answer is in, which is the only state with Vote up unavailable and
		// Vote down available: both are unavailable while the vote is in flight. The two are read in one
		// call, so a change between two reads cannot pass for that state
		eventually(t, waitTimeout, "the stored vote did not draw the comment again", func() bool {
			drawn, evalErr := target.Evaluate(`el => {
				const up = el.querySelector('button[title="Vote up"]');
				const down = el.querySelector('button[title="Vote down"]');
				const off = (b) => b.getAttribute('aria-disabled') === 'true';
				return Boolean(up && down && off(up) && !off(down));
			}`, nil)
			return evalErr == nil && drawn == true
		})

		kept, err := field.Evaluate(`el => el.e2eKept === true`, nil)
		require.NoError(t, err)
		assert.Equal(t, true, kept, "the reply field was made again when its comment drew")
		got := readField(t, field)
		assert.Equal(t, "half a reply", got.Value, "the reply lost its text")
		assert.Equal(t, []int{5, 7}, []int{got.Start, got.End}, "the reply lost its selection")
	})
}

// TestComment_UnchangedEditSendsNothing covers saving an edit whose text was not changed: the form
// closes and no edit goes to the server, where it would count as an edit and could fail after the
// form that would show the failure is gone
func TestComment_UnchangedEditSendsNothing(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)
	text := "unchanged edit " + runID
	postComment(t, frame, text)

	var edits atomic.Int32
	page.OnRequest(func(r playwright.Request) {
		if r.Method() == http.MethodPut && strings.Contains(r.URL(), "/api/v1/comment/") {
			edits.Add(1)
		}
	})

	require.NoError(t, actions(frame, text).Locator(`button:has-text("Edit")`).Click())
	form := replyForm(t, frame)
	// a key typed and taken back leaves the text as it was
	field := form.Locator("textarea")
	require.NoError(t, field.Press("End"))
	require.NoError(t, field.PressSequentially("x"))
	require.NoError(t, field.Press("Backspace"))
	require.NoError(t, form.Locator(`button[type="submit"]`).Click())
	eventually(t, waitTimeout, "the edit form stayed open after saving it unchanged", func() bool {
		n, err := frame.Locator(commentFormSel).Count()
		return err == nil && n == 1
	})
	require.NoError(t, actions(frame, text).Locator(`button:has-text("Reply")`).Click())
	reply, err := replyForm(t, frame).Locator("textarea").InputValue()
	require.NoError(t, err)
	assert.Empty(t, reply, "the reply form opened with the text of the edit saved unchanged")
	require.NoError(t, actions(frame, text).Locator(`button:has-text("Cancel")`).Click())

	// a request the widget makes after the click reaches this process before the response to one
	// made later, and a reload makes one
	frame = reload(t, page)
	assert.Zero(t, edits.Load(), "saving an unchanged edit sent it to the server")
	waitVisible(t, comment(frame, text))
}

// TestComment_EditLeavesAReplyDraftAlone covers a reply drafted to one's own comment, which an edit of that comment, given up
// or saved, must neither replace nor clear
func TestComment_EditLeavesAReplyDraftAlone(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)
	text := "draft beside an edit " + runID
	postComment(t, frame, text)

	press := func(button string) {
		t.Helper()
		require.NoError(t, actions(frame, text).Locator(`button:has-text("`+button+`")`).Click())
	}
	draftKept := func(when string) {
		t.Helper()
		press("Reply")
		got, err := replyForm(t, frame).Locator("textarea").InputValue()
		require.NoError(t, err)
		assert.Equal(t, "a reply half written", got, "the reply draft is not the one left there, after %s", when)
		press("Cancel")
	}
	press("Reply")
	require.NoError(t, replyForm(t, frame).Locator("textarea").Fill("a reply half written"))
	press("Cancel")

	press("Edit")
	require.NoError(t, replyForm(t, frame).Locator("textarea").Fill(text+" given up"))
	press("Cancel")
	draftKept("an edit given up")

	press("Edit")
	submitForm(t, replyForm(t, frame), text+" saved")
	waitVisible(t, comment(frame, text+" saved"))
	draftKept("a saved edit")
}

// TestComment_AnonymousAuthorIsMarked checks the class a site's custom.css finds the comments of
// anonymous readers by: on a comment of one, and not on a comment of a reader with an account
func TestComment_AnonymousAuthorIsMarked(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	registered := "registered " + runID
	anonymous := "anonymous " + runID

	page := newPage(t)
	frame := openURL(t, page, url)
	signInDev(t, page, frame)
	postComment(t, frame, registered)

	page = newPage(t)
	frame = openURL(t, page, url)
	signInAnon(t, page, frame, anonName("anonauthor"))
	postComment(t, frame, anonymous)

	// as a third reader, signed in as neither
	page = newPage(t)
	frame = openURL(t, page, url)
	classOf := func(text string) []string {
		loc := comment(frame, text)
		waitVisible(t, loc)
		class, err := loc.GetAttribute("class")
		require.NoError(t, err)
		return strings.Fields(class)
	}
	assert.Contains(t, classOf(anonymous), "comment_anonymous", "the comment of an anonymous reader is not marked")
	assert.NotContains(t, classOf(registered), "comment_anonymous", "the comment of a reader with an account is marked")
}
