//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/require"
)

// waitForVisit waits until the widget has stored a visit to the thread at url. the widget's frame
// is on the instance's origin, as the host pages these tests open are, so the host page reads the
// same localStorage
func waitForVisit(t *testing.T, page playwright.Page, url string) {
	t.Helper()
	eventually(t, waitTimeout, "the widget stored no visit to the thread", func() bool {
		raw, err := page.Evaluate(`() => localStorage.getItem('__remarkLastVisit')`)
		s, ok := raw.(string)
		if err != nil || !ok {
			return false
		}
		var visits [][]string
		if json.Unmarshal([]byte(s), &visits) != nil {
			return false
		}
		return slices.ContainsFunc(visits, func(v []string) bool {
			return len(v) == 3 && v[0] == "remark" && v[1] == url
		})
	})
}

// isMarkedNew says whether the comment carrying the text has the class of a comment posted since
// the last visit, waiting for the comment itself first
func isMarkedNew(t *testing.T, frame playwright.FrameLocator, text string) bool {
	t.Helper()
	c := comment(frame, text)
	waitVisible(t, c)
	class, err := pollAttr(c, "class")
	require.NoError(t, err)
	return slices.Contains(strings.Fields(class), "comment_new")
}

// TestVisits_MarksTheCommentsPostedSinceTheLastVisit opens a thread three times in one browser. The
// first visit marks nothing, as it has no visit before it. The reader posts a comment, and someone
// else posts one after the visit: on the second visit only that one is marked, and on the third,
// with both read, nothing is. The marks are drawn once the reader is known, so the panel showing
// the signed-in reader is what an absence is checked after
func TestVisits_MarksTheCommentsPostedSinceTheLastVisit(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	older := "before the first visit " + runID
	seedComment(t, url, older, "")

	page := newPage(t)
	frame := openThread(t, page)
	waitVisible(t, comment(frame, older))
	waitForVisit(t, page, url)
	// signing in loads the thread again, and that load moves the stored visit too: it has to be over
	// before the comment that is to be new is posted, or it can take that comment as read
	_, err := page.ExpectResponse("**/api/v1/find**", func() error {
		signInAnon(t, page, frame, anonName("visitor"))
		return nil
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	require.False(t, isMarkedNew(t, frame, older), "a comment was marked new on the first visit")

	own := "posted by the reader " + runID
	postComment(t, frame, own)
	newer := "after the first visit " + runID
	seedComment(t, url, newer, "")

	frame = reload(t, page)
	assertSignedIn(t, page, frame)
	require.True(t, isMarkedNew(t, frame, newer), "the comment posted since the last visit was not marked")
	require.False(t, isMarkedNew(t, frame, older), "a comment read on the last visit was marked")
	require.False(t, isMarkedNew(t, frame, own), "the reader's own comment was marked")

	frame = reload(t, page)
	assertSignedIn(t, page, frame)
	waitVisible(t, comment(frame, newer))
	n, err := frame.Locator("article.comment_new").Count()
	require.NoError(t, err)
	require.Zero(t, n, "comments read on the last visit were marked again")
}

// TestVisits_MarksANewCommentOnALaterPage covers a mark on a page of the thread loaded after the
// first. The thread has 101 top-level comments, oldest first, so the widget's first page of 100
// leaves the last one to Show more. One more comment, posted after the visit, is on that second
// page too, and has to be marked there while the old comment beside it is not
func TestVisits_MarksANewCommentOnALaterPage(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	text := func(i int) string { return fmt.Sprintf("paged visit %d %s", i, runID) }
	for i := range 101 {
		seedComment(t, url, text(i), "")
	}

	page := newPage(t)
	stubSignedOut(t, page)
	open := func() playwright.FrameLocator {
		embedConfig(t, page, map[string]any{"url": url, "default_sort": sortOldestFirst})
		return widget(t, page)
	}
	frame := open()
	waitVisible(t, comment(frame, text(0)))
	waitForVisit(t, page, url)

	newer := "after the visit, on the second page " + runID
	seedComment(t, url, newer, "")

	frame = open()
	waitVisible(t, frame.Locator(".auth-button"))
	require.False(t, isMarkedNew(t, frame, text(0)), "a comment on the first page was marked")
	more := frame.GetByRole(*playwright.AriaRoleButton, playwright.FrameLocatorGetByRoleOptions{Name: "Show more"})
	waitVisible(t, more)
	require.NoError(t, more.Click())
	require.True(t, isMarkedNew(t, frame, newer), "the new comment on the second page was not marked")
	require.False(t, isMarkedNew(t, frame, text(100)), "the old comment on the second page was marked")
}

// TestVisits_ShowMoreKeepsTheMarkOfTheFirstLoad covers a reply posted while the reader pages through
// a long thread. The thread has 201 top-level comments, oldest first, so Show more brings the second
// page with one comment still to come. A reply to the first comment, posted after the first page was
// drawn, is newer than every comment of the second page, and the widget does not draw it. The page
// Show more brings tells the post's newest comment, the reply; storing that would make the reply read
// on the next visit. It has to be marked there
func TestVisits_ShowMoreKeepsTheMarkOfTheFirstLoad(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	text := func(i int) string { return fmt.Sprintf("long visit %d %s", i, runID) }
	first := ""
	for i := range 201 {
		id := seedComment(t, url, text(i), "")
		if i == 0 {
			first = id
		}
	}

	page := newPage(t)
	stubSignedOut(t, page)
	open := func() playwright.FrameLocator {
		embedConfig(t, page, map[string]any{"url": url, "default_sort": sortOldestFirst})
		return widget(t, page)
	}
	frame := open()
	waitVisible(t, comment(frame, text(0)))
	waitForVisit(t, page, url)

	reply := "a reply while the reader pages through " + runID
	seedComment(t, url, reply, first)

	more := frame.GetByRole(*playwright.AriaRoleButton, playwright.FrameLocatorGetByRoleOptions{Name: "Show more"})
	waitVisible(t, more)
	require.NoError(t, more.Click())
	waitVisible(t, comment(frame, text(150)))
	n, err := comment(frame, reply).Count()
	require.NoError(t, err)
	require.Zero(t, n, "the reply was drawn on this visit, so the case is not the one covered")

	frame = open()
	waitVisible(t, frame.Locator(".auth-button"))
	require.True(t, isMarkedNew(t, frame, reply), "the reply posted while the reader paged through was not marked")
	require.False(t, isMarkedNew(t, frame, text(0)), "a comment read on the last visit was marked")
}
