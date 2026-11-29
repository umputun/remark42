//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	neturl "net/url"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// firstCommentText returns the text of the topmost comment in the thread. it returns the
// error instead of failing, because every caller polls it while the list re-renders and a
// momentarily empty list has to be retried, not fail the test
func firstCommentText(frame playwright.FrameLocator) (string, error) {
	return pollText(frame.Locator("article").First())
}

const (
	sortOldestFirst = "+time"
	sortNewestFirst = "-time"
)

func setSort(t *testing.T, frame playwright.FrameLocator, value string) {
	t.Helper()
	_, err := frame.Locator(".sort-picker select").SelectOption(playwright.SelectOptionValues{
		Values: &[]string{value},
	})
	require.NoError(t, err)
}

func TestThread_SortChangeReordersComments(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	first := "sort first " + runID
	second := "sort second " + runID
	postComment(t, frame, first)
	postComment(t, frame, second)

	setSort(t, frame, sortOldestFirst)
	eventually(t, waitTimeout, "oldest-first did not put the first comment on top", func() bool {
		txt, err := firstCommentText(frame)
		return err == nil && strings.Contains(txt, first)
	})

	setSort(t, frame, sortNewestFirst)
	eventually(t, waitTimeout, "newest-first did not put the second comment on top", func() bool {
		txt, err := firstCommentText(frame)
		return err == nil && strings.Contains(txt, second)
	})

	// the choice is kept in localStorage and re-applied on the next load. it has to be the
	// oldest-first one: the default is -active, which orders two reply-free comments exactly
	// as -time does, so persisting newest-first would be indistinguishable from not
	// persisting anything at all
	setSort(t, frame, sortOldestFirst)
	eventually(t, waitTimeout, "oldest-first did not take effect before reload", func() bool {
		txt, err := firstCommentText(frame)
		return err == nil && strings.Contains(txt, first)
	})

	frame = reload(t, page)
	eventually(t, waitTimeout, "sort choice did not survive reload", func() bool {
		txt, err := firstCommentText(frame)
		return err == nil && strings.Contains(txt, first)
	})
}

func TestThread_CollapsePersistsAcrossReload(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	parent := "collapse parent " + runID
	postComment(t, frame, parent)

	require.NoError(t, actions(frame, parent).Locator(`button:has-text("Reply")`).Click())
	reply := "collapse reply " + runID
	submitForm(t, replyForm(t, frame), reply)
	waitVisible(t, comment(frame, reply))

	// anchor on the comment's own id, not its text: collapsing hides the text, which
	// would make a hasText filter stop matching the element under test. the control that
	// collapses the thread is a direct child of its list item and carries aria-expanded
	id, err := comment(frame, parent).GetAttribute("id")
	require.NoError(t, err)
	require.NotEmpty(t, id)
	controlSel := fmt.Sprintf(`[role="listitem"]:has(> article#%s) > [role="button"]`, id)

	control := frame.Locator(controlSel)
	expanded, err := pollAttr(control, "aria-expanded")
	require.NoError(t, err)
	require.Equal(t, "true", expanded)

	require.NoError(t, control.Click())

	eventually(t, waitTimeout, "thread did not collapse", func() bool {
		v, aerr := pollAttr(control, "aria-expanded")
		return aerr == nil && v == "false"
	})
	// counting instead of filtering on the reply's text, which an off-screen comment would
	// satisfy just as well as a collapsed one
	eventually(t, waitTimeout, "the reply was still rendered after collapsing", func() bool {
		n, err := frame.Locator("article").Count()
		return err == nil && n == 1
	})

	// collapse is client-only state, kept in localStorage and not on the server
	frame = reload(t, page)
	control = frame.Locator(controlSel)
	eventually(t, waitTimeout, "collapse did not survive reload", func() bool {
		v, aerr := pollAttr(control, "aria-expanded")
		return aerr == nil && v == "false"
	})

	assert.Equal(t, 1, articleCount(t, frame), "a collapsed thread should not render its replies after reload")
}

// TestThread_HideUserRemovesTheirCommentsOnly covers hiding an author, which is a reader-side
// setting and not a moderator action: it patches every comment already on screen, persists in the
// browser and not on the server, and has to be undone from the settings panel. The second author
// is what makes it a test of hiding one person and not of emptying the thread
func TestThread_HideUserRemovesTheirCommentsOnly(t *testing.T) {
	t.Parallel()

	hidden := "hidden author " + runID
	kept := "kept author " + runID

	author := newPage(t)
	authorFrame := openThread(t, author)
	signInAnon(t, author, authorFrame, "hidetarget")
	postComment(t, authorFrame, hidden)
	postComment(t, authorFrame, hidden+" second")

	other := newPage(t)
	otherFrame := openURL(t, other, threadURL(t))
	signInAnon(t, other, otherFrame, "hidekeeper")
	postComment(t, otherFrame, kept)

	reader := newPage(t)
	frame := openURL(t, reader, threadURL(t))
	signInDev(t, reader, frame)
	before := articleCount(t, frame)
	require.Equal(t, 3, before, "the three seeded comments have to be on screen before hiding one author")

	reader.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	require.NoError(t, actions(frame, hidden).Locator(`button:has-text("Hide")`).Click())

	eventually(t, waitTimeout, "hiding the author did not remove both of their comments", func() bool {
		return articleCount(t, frame) == before-2
	})
	waitVisible(t, comment(frame, kept))

	frame = reload(t, reader)
	assert.Equal(t, before-2, articleCount(t, frame), "hiding has to survive a reload, it is stored in the browser")
	waitVisible(t, comment(frame, kept))

	require.NoError(t, frame.Locator(`button:has-text("Show settings")`).Click())
	// the restore control is a span and not a button, and "show" appears in the settings
	// toggle as well, so match it exactly and only inside the hidden users region
	hiddenUsers := frame.Locator(`[role="region"][aria-label="Hidden users"]`)
	waitVisible(t, hiddenUsers)
	require.NoError(t, hiddenUsers.GetByText("show", playwright.LocatorGetByTextOptions{
		Exact: new(true),
	}).Click())

	frame = reload(t, reader)
	assert.Equal(t, before, articleCount(t, frame), "restoring the author has to bring their comments back")
}

// TestThread_WidgetDocumentServesItsOwnChunks covers the widget document loaded directly on the
// instance's origin, which is how a reader's browser loads it and how nothing else here does:
// TestWidgets_EveryLocaleLoadsAndRenders injects a config of its own into a plain page, so it
// exercises the translations and not the delivery.
//
// The distinction is the point. The bundle addresses the host the build was substituted with and
// its CSP is `self`, so a mismatch between the two blocks the widget's own chunks with nothing in
// the page to say why. A locale is the payload because it is the one thing loaded as a separate
// chunk after boot, so it fails when the origin is wrong and renders English instead of throwing.
func TestThread_WidgetDocumentServesItsOwnChunks(t *testing.T) {
	t.Parallel()

	page := newPage(t)

	// the widget document, not the demo page, since nothing there can pass a locale. it has to
	// be opened on the instance's own origin: the bundle addresses the host the build was
	// substituted with, and its CSP is `self`, so a mismatched origin blocks its own chunk
	_, err := page.Goto(fmt.Sprintf("%s/web/iframe.html?site_id=remark&locale=ru&url=%s",
		baseURL, neturl.QueryEscape(threadURL(t))))
	require.NoError(t, err)

	// two strings, not one, and both from the chunk and not from the code's own
	// defaults: the sort label is always present, and the sign-in button only while signed out
	waitVisible(t, page.Locator("text=Сортировать по"))
	waitVisible(t, page.Locator(`text=Войти`))
}

// seedComment posts a comment as the admin through the API, for a case that needs more comments
// than it is worth typing, and returns its id. pid makes it a reply
func seedComment(t *testing.T, url, text, pid string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"text": text, "pid": pid, "locator": map[string]string{"site": "remark", "url": url}})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, probeURL+"/api/v1/comment?site=remark", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth("admin", "password")
	resp, err := probeClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode, "could not post %q", text)
	var posted struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&posted))
	return posted.ID
}

// TestThread_LoadsInPages covers the paging of /find behind the thread (#782). The widget asks for
// 100 comments at a time, and a page holds whole top-level threads, stopping before one that would
// overflow it. The thread gets 102 top-level comments and one reply, on the third oldest, so newest
// first the 99 newest threads hold 99 comments, the next one with its reply would make 101, and the
// first page stops before it. Show more brings the last four. A page
// that still passes the removed comments_page_size option gets the same pages. A link to the oldest
// comment, which is on the second page, has to bring it on screen in one go
func TestThread_LoadsInPages(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	text := func(i int) string { return fmt.Sprintf("paged %d %s", i, runID) }
	var oldest, replied string
	for i := range 102 {
		id := seedComment(t, url, text(i), "")
		switch i {
		case 0:
			oldest = "remark42__comment-" + id
		case 2:
			replied = id
		}
	}
	seedComment(t, url, "reply to paged 2 "+runID, replied)

	showMore := func(f playwright.FrameLocator) playwright.Locator {
		return f.GetByRole(*playwright.AriaRoleButton, playwright.FrameLocatorGetByRoleOptions{Name: "Show more"})
	}
	articles := func(f playwright.FrameLocator, want int, msg string) {
		t.Helper()
		eventually(t, waitTimeout, msg, func() bool {
			n, err := f.Locator("article").Count()
			return err == nil && n == want
		})
	}

	// a number the widget no longer reads: the pages are the widget's own, whatever the page passes
	paged := newPage(t)
	stubSignedOut(t, paged)
	embedConfig(t, paged, map[string]any{"url": url, "comments_page_size": 2, "default_sort": sortNewestFirst})
	pagedFrame := widget(t, paged)
	more := showMore(pagedFrame)
	waitVisible(t, more)
	articles(pagedFrame, 99, "the first page did not stop before the thread that would overflow it")

	require.NoError(t, more.Click())
	articles(pagedFrame, 103, "Show more did not bring the rest of the thread")
	waitHidden(t, more, "Show more stayed with the whole thread loaded")

	linked := newPage(t)
	stubSignedOut(t, linked)
	embedConfigOn(t, linked, "/web/privacy.html#"+oldest, map[string]any{"url": url, "default_sort": sortNewestFirst})
	linkedFrame := widget(t, linked)
	waitVisible(t, comment(linkedFrame, text(0)))
	waitHidden(t, showMore(linkedFrame), "the link loaded the rest of the thread and still offered more")
}

// TestThread_LinkToACommentScrollsToItAndHighlightsIt opens a page on a link to a comment of its
// thread, as a reader following one does. The widget has the page scroll to the comment and marks
// that comment, and only that one, for a few seconds.
func TestThread_LinkToACommentScrollsToItAndHighlightsIt(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	embedConfig(t, page, map[string]any{})
	frame := widget(t, page)
	signInAnon(t, page, frame, anonName("link"))
	text := func(i int) string { return fmt.Sprintf("linked %d %s", i, runID) }
	for i := range 4 {
		postComment(t, frame, text(i))
	}
	id, err := comment(frame, text(0)).GetAttribute("id")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(id, "remark42__comment-"), "unexpected comment id %q", id)

	linked := newPage(t)
	stubSignedOut(t, linked)
	// a short window, so the comment is out of sight until the page scrolls to it
	require.NoError(t, linked.SetViewportSize(800, 300))
	embedConfigOn(t, linked, "/web/privacy.html#"+id, map[string]any{})
	linkedFrame := widget(t, linked)

	target := linkedFrame.Locator("#" + id)
	eventually(t, waitTimeout, "the linked comment was not highlighted", func() bool {
		class, cerr := target.GetAttribute("class")
		return cerr == nil && strings.Contains(class, "comment_highlighting")
	})
	n, err := linkedFrame.Locator("article.comment_highlighting").Count()
	require.NoError(t, err)
	assert.Equal(t, 1, n, "more than the linked comment was highlighted")
	// the box is measured in the page's own window, so the comment has to be scrolled into it, not
	// merely the widget's top
	eventually(t, waitTimeout, "the page did not scroll to the linked comment", func() bool {
		box, berr := target.BoundingBox()
		return berr == nil && box != nil && box.Y >= 0 && box.Y < 300
	})
	eventually(t, waitTimeout, "the highlight stayed on the linked comment", func() bool {
		class, cerr := target.GetAttribute("class")
		return cerr == nil && !strings.Contains(class, "comment_highlighting")
	})
}

// TestThread_HashSetAfterLoadScrollsToTheCommentAndHighlightsIt is the same link followed on a page
// that is already open, which is what a link to a comment in the page's own text does: the address
// gains the comment's hash and nothing loads again. The host script hears the change and passes it
// to the frame, the frame's document takes it for its own address, and the widget answers as it
// does for a page opened on the link. It runs in every engine, since the chain is the browsers' own
// hashchange and message events; the thread is on the loopback address, which all of them reach.
//
// The engines differ in who moves the page. Chromium and WebKit bring the target of a frame's own
// address into the window by themselves, across the frame's edge; Firefox leaves the page where it
// is, and there it moves only on the position the widget sends. With that position sent as zero the
// scroll assertion fails in Firefox alone
func TestThread_HashSetAfterLoadScrollsToTheCommentAndHighlightsIt(t *testing.T) {
	t.Parallel()

	thread := renderURL(t)
	author := newPage(t)
	authorFrame := openURL(t, author, thread)
	signInAnon(t, author, authorFrame, anonName("hashlink"))
	text := func(i int) string { return fmt.Sprintf("hash target %d %s", i, runID) }
	for i := range 4 {
		postComment(t, authorFrame, text(i))
	}

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		stubSignedOut(t, page)
		// a short window, so the comment is out of sight until the page scrolls to it
		require.NoError(t, page.SetViewportSize(800, 300))
		frame := openURL(t, page, thread)
		eventually(t, waitTimeout, "the thread did not load its four comments", func() bool {
			n, err := frame.Locator("article").Count()
			return err == nil && n == 4
		})

		// the lowest comment, whichever the sort made it; one out of view is still an article with
		// its id on it
		target := frame.Locator("article").Last()
		id, err := target.GetAttribute("id")
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(id, "remark42__comment-"), "unexpected comment id %q", id)
		target = frame.Locator("#" + id)
		box, err := target.BoundingBox()
		require.NoError(t, err)
		require.NotNil(t, box)
		require.GreaterOrEqual(t, box.Y, 300.0, "the comment is in the window before the link is followed, so a scroll would not show")
		n, err := frame.Locator("article.comment_highlighting").Count()
		require.NoError(t, err)
		require.Zero(t, n, "a comment is highlighted before any link is followed")

		_, err = page.Evaluate(`id => { window.location.hash = '#' + id; }`, id)
		require.NoError(t, err)

		eventually(t, waitTimeout, "the linked comment was not highlighted", func() bool {
			class, cerr := pollAttr(target, "class")
			return cerr == nil && strings.Contains(class, "comment_highlighting")
		})
		n, err = frame.Locator("article.comment_highlighting").Count()
		require.NoError(t, err)
		assert.Equal(t, 1, n, "more than the linked comment was highlighted")
		// the box is measured in the page's own window, so the comment has to be scrolled into it
		eventually(t, waitTimeout, "the page did not scroll to the linked comment", func() bool {
			box, berr := target.BoundingBox()
			return berr == nil && box != nil && box.Y >= 0 && box.Y < 300
		})
		eventually(t, waitTimeout, "the highlight stayed on the linked comment", func() bool {
			class, cerr := pollAttr(target, "class")
			return cerr == nil && !strings.Contains(class, "comment_highlighting")
		})
	})
}
