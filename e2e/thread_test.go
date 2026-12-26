//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	neturl "net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	controlSel := fmt.Sprintf(`[role="listitem"]:has(> article#%s) > button[aria-expanded]`, id)

	control := frame.Locator(controlSel)
	expanded, err := pollAttr(control, "aria-expanded")
	require.NoError(t, err)
	require.Equal(t, "true", expanded)

	require.NoError(t, control.Click())

	eventually(t, waitTimeout, "thread did not collapse", func() bool {
		v, aerr := pollAttr(control, "aria-expanded")
		return aerr == nil && v == "false"
	})
	// collapsing the parent takes the reply's article out of the list, so the articles are counted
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

// TestThread_FoldedCommentSaysItIsFolded covers what a folded comment shows in place of its text.
// Its text is hidden, and without a line saying so a folded comment with no replies reads as an
// empty one. The line counts the replies the fold hides and opens the thread on a click.
func TestThread_FoldedCommentSaysItIsFolded(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	parent := "folded parent " + runID
	postComment(t, frame, parent)
	require.NoError(t, actions(frame, parent).Locator(`button:has-text("Reply")`).Click())
	reply := "folded reply " + runID
	submitForm(t, replyForm(t, frame), reply)
	waitVisible(t, comment(frame, reply))
	single := "folded single " + runID
	postComment(t, frame, single)

	parentID, err := comment(frame, parent).GetAttribute("id")
	require.NoError(t, err)
	singleID, err := comment(frame, single).GetAttribute("id")
	require.NoError(t, err)
	parentNote := frame.Locator("article#" + parentID + " .comment-collapsed-note")
	folded, err := frame.Locator(".comment-collapsed-note").Count()
	require.NoError(t, err)
	assert.Equal(t, 0, folded, "no comment is folded yet")

	control := frame.Locator(fmt.Sprintf(`[role="listitem"]:has(> article#%s) > button[aria-expanded]`, parentID))
	require.NoError(t, control.Click())
	waitVisible(t, parentNote)
	text, err := pollText(parentNote)
	require.NoError(t, err)
	assert.Equal(t, "Collapsed. Show the comment and its replies (1)", text)
	hidden, err := parentNote.GetAttribute("aria-hidden")
	require.NoError(t, err)
	assert.Equal(t, "true", hidden, "the thread's button speaks for the fold, the line is for the pointer")

	// a comment with no replies has no fold control until it is folded, which a stored fold does,
	// as one made in an earlier version of the widget did
	_, err = frame.Locator("body").Evaluate(`(_body, id) => {
		const stored = JSON.parse(localStorage.getItem('__remarkCollapsed'));
		const site = Object.keys(stored)[0];
		const url = Object.keys(stored[site])[0];
		stored[site][url].push(id);
		localStorage.setItem('__remarkCollapsed', JSON.stringify(stored));
	}`, strings.TrimPrefix(singleID, "remark42__comment-"))
	require.NoError(t, err)
	frame = reload(t, page)
	parentNote = frame.Locator("article#" + parentID + " .comment-collapsed-note")
	singleNote := frame.Locator("article#" + singleID + " .comment-collapsed-note")
	waitVisible(t, singleNote)
	text, err = pollText(singleNote)
	require.NoError(t, err)
	assert.Equal(t, "Collapsed. Show the comment", text)
	waitVisible(t, parentNote)

	require.NoError(t, singleNote.Click())
	waitVisible(t, comment(frame, single))
	waitHidden(t, singleNote, "the line stays after the comment is opened")

	require.NoError(t, parentNote.Click())
	waitVisible(t, comment(frame, reply))
	waitHidden(t, parentNote, "the line stays after the thread is opened")
}

// TestThread_LinkOpensTheFoldedThreadsAroundTheComment covers a link to a reply inside a thread the
// reader folded, followed on the open page and on a page opened at the link. The widget opens the
// thread to show the reply, for this view only: the fold is the reader's, and a later visit finds
// it as they left it
func TestThread_LinkOpensTheFoldedThreadsAroundTheComment(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)

	parent := "folded parent " + runID
	postComment(t, frame, parent)
	require.NoError(t, actions(frame, parent).Locator(`button:has-text("Reply")`).Click())
	reply := "linked reply " + runID
	submitForm(t, replyForm(t, frame), reply)
	waitVisible(t, comment(frame, reply))
	parentID, err := comment(frame, parent).GetAttribute("id")
	require.NoError(t, err)
	replyID, err := comment(frame, reply).GetAttribute("id")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(replyID, "remark42__comment-"), "unexpected comment id %q", replyID)

	control := func(frame playwright.FrameLocator) playwright.Locator {
		return frame.Locator(fmt.Sprintf(`[role="listitem"]:has(> article#%s) > button[aria-expanded]`, parentID))
	}
	folded := func(frame playwright.FrameLocator, want string) {
		t.Helper()
		eventually(t, waitTimeout, "the parent's toggle did not read aria-expanded="+want, func() bool {
			v, aerr := pollAttr(control(frame), "aria-expanded")
			return aerr == nil && v == want
		})
	}
	highlighted := func(frame playwright.FrameLocator) {
		t.Helper()
		eventually(t, waitTimeout, "the linked reply was not shown and highlighted", func() bool {
			class, cerr := pollAttr(frame.Locator("#"+replyID), "class")
			return cerr == nil && strings.Contains(class, "comment_highlighting")
		})
	}

	require.NoError(t, control(frame).Click())
	folded(frame, "false")
	waitHidden(t, frame.Locator("#"+replyID), "the reply stayed after its thread was folded")

	// followed on the open page
	_, err = page.Evaluate(`id => { window.location.hash = '#' + id; }`, replyID)
	require.NoError(t, err)
	highlighted(frame)
	folded(frame, "true")

	// the page opened at the link, which the address still holds, with the fold still stored
	frame = reload(t, page)
	highlighted(frame)
	folded(frame, "true")

	// and opened without it: the reader's fold is as they left it
	frame = openURL(t, page, threadURL(t))
	folded(frame, "false")
}

// TestThread_LinkOpensTheLinkedReply covers a link to a reply that is folded itself, by the reader or by
// its score. The reader lands on it to read it, so its text is shown, in every place it can be linked from:
// on the open page, on a page opened at the link, and with the thread above it folded as well. The fold
// is opened for that view only, and a later visit finds it as it was
func TestThread_LinkOpensTheLinkedReply(t *testing.T) {
	t.Parallel()

	instance := anonVoteLoopback()
	thread := threadURLOn(t, instance)
	top := "top of the linked reply " + runID
	linked := "folded and linked reply " + runID
	under := "under the linked reply " + runID

	author := newPage(t)
	authorFrame := openURL(t, author, thread)
	signInAnon(t, author, authorFrame, anonName("linkauthor"))
	postComment(t, authorFrame, top)
	require.NoError(t, actions(authorFrame, top).Locator(`button:has-text("Reply")`).Click())
	submitForm(t, replyForm(t, authorFrame), linked)
	waitVisible(t, comment(authorFrame, linked))
	require.NoError(t, actions(authorFrame, linked).Locator(`button:has-text("Reply")`).Click())
	submitForm(t, replyForm(t, authorFrame), under)
	waitVisible(t, comment(authorFrame, under))
	// by id from here on: a folded comment shows no text to find it by
	topID, err := comment(authorFrame, top).GetAttribute("id")
	require.NoError(t, err)
	linkedID, err := comment(authorFrame, linked).GetAttribute("id")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(linkedID, "remark42__comment-"), "unexpected comment id %q", linkedID)

	toggle := func(frame playwright.FrameLocator, id string) playwright.Locator {
		return frame.Locator(fmt.Sprintf(`[role="listitem"]:has(> article#%s) > button[aria-expanded]`, id))
	}
	waitFolded := func(t *testing.T, frame playwright.FrameLocator, id string) {
		t.Helper()
		eventually(t, waitTimeout, "the comment is not folded", func() bool {
			v, aerr := pollAttr(toggle(frame, id), "aria-expanded")
			return aerr == nil && v == "false"
		})
	}
	follow := func(t *testing.T, page playwright.Page) {
		t.Helper()
		_, evalErr := page.Evaluate(`id => { window.location.hash = '#' + id; }`, linkedID)
		require.NoError(t, evalErr)
	}
	waitRead := func(t *testing.T, frame playwright.FrameLocator) {
		t.Helper()
		eventually(t, waitTimeout, "the linked reply was not highlighted", func() bool {
			class, cerr := pollAttr(frame.Locator("#"+linkedID), "class")
			return cerr == nil && strings.Contains(class, "comment_highlighting")
		})
		waitText(t, frame.Locator("#"+linkedID).Locator(".raw-content"), linked, "the link ended on a reply with its text hidden")
		waitVisible(t, comment(frame, under))
	}

	t.Run("folded by the reader", func(t *testing.T) {
		page := newPage(t)
		frame := openURL(t, page, thread)
		waitVisible(t, frame.Locator("#"+linkedID))
		require.NoError(t, toggle(frame, linkedID).Click())
		waitFolded(t, frame, linkedID)

		follow(t, page)
		waitRead(t, frame)
		frame = reload(t, page) // the address still holds the link
		waitRead(t, frame)

		frame = openURL(t, page, thread)
		waitFolded(t, frame, linkedID)
		require.NoError(t, toggle(frame, topID).Click())
		waitHidden(t, frame.Locator("#"+linkedID), "the reply stayed after the thread above it was folded")
		follow(t, page)
		waitRead(t, frame)

		frame = openURL(t, page, thread)
		waitFolded(t, frame, topID)
		require.NoError(t, toggle(frame, topID).Click())
		waitFolded(t, frame, linkedID)
	})

	t.Run("folded by its score", func(t *testing.T) {
		voter := newPage(t)
		voterFrame := openURL(t, voter, thread)
		signInAnon(t, voter, voterFrame, anonName("linkvoter"))
		require.NoError(t, voterFrame.Locator("#"+linkedID).Locator(`button[title="Vote down"]`).Click())
		waitText(t, voterFrame.Locator("#"+linkedID).Locator(`[title="Score"]`).First(), "-1", "the downvote did not register")

		page := newPage(t)
		// no instance has a critical score one vote can reach
		rewritten := configWith(t, page, instance, instance, map[string]any{"low_score": -5, "critical_score": -1})
		frame := openURL(t, page, thread)
		require.True(t, rewritten.Load(), "the widget loaded without asking for the config this case changes")
		waitFolded(t, frame, linkedID)

		follow(t, page)
		waitRead(t, frame)
		frame = reload(t, page)
		waitRead(t, frame)

		frame = openURL(t, page, thread)
		waitFolded(t, frame, linkedID)

		// opened at the link in a window too short to show the reply without a scroll
		short := newPage(t)
		require.NoError(t, short.SetViewportSize(800, 300))
		configWith(t, short, instance, instance, map[string]any{"low_score": -5, "critical_score": -1})
		frame = openURL(t, short, thread+"#"+linkedID)
		waitRead(t, frame)
		eventually(t, waitTimeout, "the page did not scroll to the linked reply", func() bool {
			box, berr := frame.Locator("#" + linkedID).BoundingBox()
			return berr == nil && box != nil && box.Y >= 0 && box.Y < 300
		})
	})
}

// TestThread_HideUserLeavesALineAndTheReplies covers hiding an author, which is a reader-side
// setting and not a moderator action. Each comment of theirs becomes one line saying so, with
// nothing of the comment in it, and a reply someone else wrote under it stays where it was. That
// has to hold twice: right after the click, for the comments already on screen, and after a reload,
// for those that load with the list already in the browser. The list persists there and not on the
// server, and has to be undone from the settings panel, which shows the comments again once it
// closes. One of the hidden author's comments is pinned, since a hidden comment stays in the loaded
// thread and the pinned block must still leave it out. Another sits seven comments deep with a
// reply under it: below the sixth indent a thread draws its replies as one flat list, by code of
// its own. The second author is what makes it a test of hiding one person and not of emptying the
// thread
func TestThread_HideUserLeavesALineAndTheReplies(t *testing.T) {
	t.Parallel()

	first := "hidden first " + runID
	second := "hidden second " + runID
	kept := "kept author " + runID
	reply := "reply to hidden " + runID
	deepHidden := "hidden deep " + runID
	deepReply := "reply to deep " + runID
	const line = "Comment by a user you have hidden"
	// the comments the thread holds once it is seeded: the hidden author's three, the other
	// author's top-level one with five replies one under another, and the two replies to the
	// hidden author
	const seeded = 11

	// the thread is drawn anew after a reload and after the settings close, so the articles are
	// counted before one is used or looked at: want is how many there have to be
	waitArticles := func(frame playwright.FrameLocator, want int, when string) {
		t.Helper()
		eventually(t, waitTimeout, fmt.Sprintf("%s: the thread does not hold %d articles", when, want), func() bool {
			n, err := frame.Locator("article").Count()
			return err == nil && n == want
		})
	}

	author := newPage(t)
	authorFrame := openThread(t, author)
	signInAnon(t, author, authorFrame, "hidetarget")
	postComment(t, authorFrame, first)
	postComment(t, authorFrame, second)

	other := newPage(t)
	otherFrame := openURL(t, other, threadURL(t))
	signInAnon(t, other, otherFrame, "hidekeeper")
	postComment(t, otherFrame, kept)
	// posts text as a reply to the comment carrying parent, in a thread of count articles
	replyTo := func(frame playwright.FrameLocator, parent, text string, count int) {
		t.Helper()
		waitArticles(frame, count, "before the reply to "+parent)
		require.NoError(t, actions(frame, parent).Locator(`button:has-text("Reply")`).Click())
		submitForm(t, replyForm(t, frame), text)
		waitVisible(t, comment(frame, text))
	}
	replyTo(otherFrame, first, reply, 3)
	// five replies one under another take the thread to the sixth indent
	parent := kept
	for i := range 5 {
		text := fmt.Sprintf("deep %d %s", i+1, runID)
		replyTo(otherFrame, parent, text, 4+i)
		parent = text
	}
	authorFrame = reload(t, author)
	replyTo(authorFrame, parent, deepHidden, 9)
	otherFrame = reload(t, other)
	replyTo(otherFrame, deepHidden, deepReply, 10)

	reader := newPage(t)
	frame := openURL(t, reader, threadURL(t))
	signInDev(t, reader, frame)
	waitArticles(frame, seeded, "before hiding")

	// pinning and hiding both ask for confirmation
	reader.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	require.NoError(t, actions(frame, second).Locator(`button:has-text("Pin")`).Click())
	pinned := func(frame playwright.FrameLocator) playwright.Locator {
		return frame.Locator(`[role="region"][aria-label="Pinned comments"]`)
	}
	waitVisible(t, pinned(frame).Locator("article", playwright.LocatorLocatorOptions{HasText: second}))

	// what the thread has to look like while the author is hidden
	hiddenAuthorIsALine := func(frame playwright.FrameLocator, when string) {
		t.Helper()
		// a line is drawn whether or not the viewport has reached it. The text is what is looked
		// for and not the article around it, which has a size of its own with nothing in it
		lines := frame.Locator(`[role="list"] article`).GetByText(line, playwright.LocatorGetByTextOptions{
			Exact: new(true),
		})
		eventually(t, waitTimeout, when+": the three comments of the hidden author are not three lines", func() bool {
			n, err := lines.Count()
			return err == nil && n == 3
		})
		for i := range 3 {
			shown, err := lines.Nth(i).IsVisible()
			require.NoError(t, err)
			assert.True(t, shown, when+": a line for a hidden comment is on the page but cannot be seen")
		}
		waitHidden(t, pinned(frame), when+": the pinned comment of the hidden author is still in the pinned block")
		// every comment keeps its place in the thread, and the pinned copy is gone
		waitArticles(frame, seeded, when)
		waitVisible(t, comment(frame, kept))
		waitHidden(t, comment(frame, first), when+": the first comment of the hidden author is still shown")
		waitHidden(t, comment(frame, second), when+": the second comment of the hidden author is still shown")
		waitHidden(t, comment(frame, deepHidden), when+": the deep comment of the hidden author is still shown")
		waitHidden(t, frame.Locator("article", playwright.FrameLocatorLocatorOptions{HasText: "hidetarget"}),
			when+": the name of the hidden author is still shown")

		// the reply is in the list of replies of a thread whose own comment is such a line
		underLine := frame.Locator(`[role="listitem"]:has(> article:has-text("`+line+`")) > [role="list"] article`,
			playwright.FrameLocatorLocatorOptions{HasText: reply})
		eventually(t, waitTimeout, when+": the reply to the hidden author's comment is not under its line", func() bool {
			visible, err := underLine.IsVisible()
			return err == nil && visible
		})
		// the reply below the sixth indent, where the replies are one flat list, is drawn too
		waitVisible(t, comment(frame, deepReply))
	}

	require.NoError(t, actions(frame, first).Locator(`button:has-text("Hide")`).Click())
	hiddenAuthorIsALine(frame, "after the click")

	// hiding is stored in the browser, so it survives a reload
	frame = reload(t, reader)
	hiddenAuthorIsALine(frame, "after a reload")

	require.NoError(t, frame.Locator(`button:has-text("Show settings")`).Click())
	// the restore control is a span and not a button, and "show" appears in the settings
	// toggle as well, so match it exactly and only inside the hidden users region
	hiddenUsers := frame.Locator(`[role="region"][aria-label="Hidden users"]`)
	waitVisible(t, hiddenUsers)
	var loads atomic.Int32
	reader.OnRequest(func(r playwright.Request) {
		if strings.Contains(r.URL(), "/api/v1/find?") {
			loads.Add(1)
		}
	})
	require.NoError(t, hiddenUsers.GetByText("show", playwright.LocatorGetByTextOptions{
		Exact: new(true),
	}).Click())

	// restoring the author brings their comments back as the settings close, pinned one included,
	// and they stay after a reload
	authorIsBack := func(frame playwright.FrameLocator, when string) {
		t.Helper()
		// every comment and the pinned copy of one
		waitArticles(frame, seeded+1, when)
		waitVisible(t, comment(frame, kept))
		waitVisible(t, comment(frame, first))
		waitVisible(t, comment(frame, deepHidden))
		waitVisible(t, pinned(frame).Locator("article", playwright.LocatorLocatorOptions{HasText: second}))
		inThread := frame.Locator(`[role="list"] article`, playwright.FrameLocatorLocatorOptions{HasText: second})
		waitVisible(t, inThread)
		waitHidden(t, frame.Locator("article", playwright.FrameLocatorLocatorOptions{HasText: line}),
			when+": a line for a hidden comment is left after the author was restored")
	}
	require.NoError(t, frame.Locator(`button:has-text("Hide settings")`).Click())
	authorIsBack(frame, "after the settings closed")
	assert.Zero(t, loads.Load(), "the thread was loaded again to show the comments of the author restored")

	frame = reload(t, reader)
	authorIsBack(frame, "after a reload")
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
	return seedPosted(t, url, text, pid).ID
}

// seeded is what the server answers a post with, as far as the tests read it
type seeded struct {
	ID   string `json:"id"`
	Time string `json:"time"`
}

// seedPosted posts a comment as seedComment does and returns the server's id and time for it. All
// the posts the tests send through the API come from one address and share the instance's limit on
// posts, which two tests seeding a hundred comments each at once go past, so a post the limiter
// refuses is sent again until waitTimeout runs out
func seedPosted(t *testing.T, url, text, pid string) seeded {
	t.Helper()
	body, err := json.Marshal(map[string]any{"text": text, "pid": pid, "locator": map[string]string{"site": "remark", "url": url}})
	require.NoError(t, err)
	post := func() *http.Response {
		req, rerr := http.NewRequest(http.MethodPost, probeURL+"/api/v1/comment?site=remark", bytes.NewReader(body))
		require.NoError(t, rerr)
		req.Header.Set("Content-Type", "application/json")
		req.SetBasicAuth("admin", "password")
		resp, rerr := probeClient.Do(req)
		require.NoError(t, rerr)
		return resp
	}
	resp := post()
	for deadline := time.Now().Add(waitTimeout); resp.StatusCode == http.StatusTooManyRequests && time.Now().Before(deadline); {
		_ = resp.Body.Close()
		time.Sleep(100 * time.Millisecond)
		resp = post()
	}
	defer resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode, "could not post %q", text)
	var posted seeded
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&posted))
	return posted
}

// TestThread_LoadsInPages covers the paging of /find behind the thread (#782). The widget asks for
// 100 comments at a time, and a page holds whole top-level threads, stopping before one that would
// overflow it. The thread gets 102 top-level comments and one reply, on the third oldest, so newest
// first the 99 newest threads hold 99 comments, the next one with its reply would make 101, and the
// first page stops before it. Show more brings the last four. A page
// that still passes the removed comments_page_size option gets the same pages. A link to the oldest
// comment, which is on the second page, has to load it, scroll the page to it and highlight it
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
	// a short window, so the comment is out of sight unless the page scrolls to it
	require.NoError(t, linked.SetViewportSize(800, 300))
	embedConfigOn(t, linked, "/web/privacy.html#"+oldest, map[string]any{"url": url, "default_sort": sortNewestFirst})
	linkedFrame := widget(t, linked)
	waitVisible(t, comment(linkedFrame, text(0)))
	waitHidden(t, showMore(linkedFrame), "the link loaded the rest of the thread and still offered more")
	// every comment is drawn when it loads, so its text says nothing of the link being followed:
	// the highlight and the scroll do
	target := linkedFrame.Locator("#" + oldest)
	eventually(t, waitTimeout, "the comment on the second page was not highlighted", func() bool {
		class, cerr := pollAttr(target, "class")
		return cerr == nil && strings.Contains(class, "comment_highlighting")
	})
	// the box is measured in the page's own window, so the comment has to be scrolled into it
	eventually(t, waitTimeout, "the page did not scroll to the comment on the second page", func() bool {
		box, berr := target.BoundingBox()
		return berr == nil && box != nil && box.Y >= 0 && box.Y < 300
	})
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

		// the lowest comment, whichever the sort made it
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

// TestThread_FailedFirstLoadOffersARetry covers a first load of the comments that fails: the
// preloader has to give way to a message the reader can read, with a button that asks again, and
// asking again has to bring the thread
func TestThread_FailedFirstLoadOffersARetry(t *testing.T) {
	t.Parallel()

	poster := newPage(t)
	posterFrame := openThread(t, poster)
	signInDev(t, poster, posterFrame)
	text := "first load " + runID
	postComment(t, posterFrame, text)

	// a guest, for whom the requests for the thread fail, as a server error the widget has a
	// message for, until the test lets them through
	page := newPage(t)
	var failed, failing atomic.Bool
	failing.Store(true)
	require.NoError(t, page.Route("**/api/v1/find?**", func(route playwright.Route) {
		if failing.Load() {
			failed.Store(true)
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:      new(http.StatusInternalServerError),
				ContentType: new("application/json"),
				Body:        `{"code":0,"error":"can't load the thread","details":"can't load the thread"}`,
			})
			return
		}
		_ = route.Continue()
	}))

	frame := openURL(t, page, threadURL(t))
	alert := frame.Locator(`[role="alert"]`, playwright.FrameLocatorLocatorOptions{HasText: "Something went wrong"})
	waitVisible(t, alert)
	require.True(t, failed.Load(), "the request for the thread did not fail, so the message is about something else")
	waitHidden(t, frame.Locator(".preloader"), "the preloader stayed after the load failed")

	// a comment the reader posts meanwhile does not stand for the thread: the message stays
	reader := anonName("firstload")
	signInAnon(t, page, frame, reader)
	own := "posted meanwhile " + runID
	postComment(t, frame, own)
	waitVisible(t, alert)

	failing.Store(false)
	require.NoError(t, frame.Locator(`button:has-text("Retry")`).Click())
	waitVisible(t, comment(frame, text))
	waitVisible(t, comment(frame, own))
	waitHidden(t, alert, "the message stayed after the thread loaded")

}

// TestThread_FailedSortChangeSaysSo covers a change of sort order that fails: the comments stay, the picker goes back to
// their order and keeps the keyboard, and the reason shows between the two, until the next change starts. There is no
// Retry, since the picker is the way to ask again
func TestThread_FailedSortChangeSaysSo(t *testing.T) {
	t.Parallel()

	thread := threadURL(t)
	older, newer := "sort fails older "+runID, "sort fails newer "+runID
	seedComment(t, thread, older, "")
	seedComment(t, thread, newer, "")

	page := newPage(t)
	stubSignedOut(t, page)
	var failing atomic.Bool
	require.NoError(t, page.Route("**/api/v1/find?**", func(route playwright.Route) {
		if failing.Load() {
			fulfillJSON(t, route, http.StatusInternalServerError, `{"code":0,"error":"no","details":"no"}`)
			return
		}
		_ = route.Continue()
	}))
	embedConfigOn(t, page, "/web/privacy.html", map[string]any{"url": thread, "default_sort": sortNewestFirst})
	frame := widget(t, page)
	waitVisible(t, comment(frame, older))

	sort := frame.Locator(".sort-picker select")
	alert := frame.Locator(`[role="alert"]`)
	require.NoError(t, sort.Focus())
	// every time the message appears, for a screen reader to read, and every time it goes
	_, err := frame.Locator("body").Evaluate(`() => {
		window.alerts = [];
		let last = '';
		new MutationObserver(() => {
			const text = document.querySelector('[role="alert"]')?.textContent ?? '';
			if (text !== last) window.alerts.push(last = text);
		}).observe(document.body, { subtree: true, childList: true, characterData: true });
	}`, nil)
	require.NoError(t, err)

	failing.Store(true)
	for range 2 {
		setSort(t, frame, sortOldestFirst)
		waitText(t, alert, "Something went wrong.", "a failed change of sort order gave no reason")
		v, inputErr := sort.InputValue()
		require.NoError(t, inputErr)
		assert.Equal(t, sortNewestFirst, v, "the picker did not go back to the order on screen")
		top, textErr := firstCommentText(frame)
		require.NoError(t, textErr)
		assert.Contains(t, top, newer, "the comments did not stay as they were")
		assert.Equal(t, "in", focusIn(t, sort), "the picker lost the keyboard")
	}
	between, err := alert.Evaluate(`(el) => {
		const after = (a, b) => Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
		return after(document.querySelector('.sort-picker'), el) && after(el, document.querySelector('article'));
	}`, nil)
	require.NoError(t, err)
	assert.Equal(t, true, between, "the message is not between the picker and the first comment")
	retries, err := frame.Locator(`button:has-text("Retry")`).Count()
	require.NoError(t, err)
	assert.Zero(t, retries, "a thread that is on screen offers a Retry")

	failing.Store(false)
	setSort(t, frame, sortOldestFirst)
	waitHidden(t, alert, "the message stayed after the order changed")
	eventually(t, waitTimeout, "the order did not change once the server answered", func() bool {
		top, textErr := firstCommentText(frame)
		return textErr == nil && strings.Contains(top, older)
	})
	said, err := frame.Locator("body").Evaluate(`() => window.alerts.map((t) => (t ? 'shown' : 'gone')).join(' ')`, nil)
	require.NoError(t, err)
	assert.Equal(t, "shown gone shown gone", said, "each failure is to be read out once, the second one too")
}

// TestThread_SortChangedWhileTheThreadLoads covers a sort picked while the first page is on its way: the first page answers
// first, in the order the reader has left, and must not take the preloader away or show in place of the order chosen
func TestThread_SortChangedWhileTheThreadLoads(t *testing.T) {
	t.Parallel()

	thread := threadURL(t)
	older, newer := "sort waits older "+runID, "sort waits newer "+runID
	seedComment(t, thread, older, "")
	seedComment(t, thread, newer, "")

	page := newPage(t)
	stubSignedOut(t, page)
	find := func(order string) string { return "**/api/v1/find?**sort=" + neturl.QueryEscape(order) + "**" }
	releaseFirst, releaseChosen := holdRequests(t, page, find(sortNewestFirst)), holdRequests(t, page, find(sortOldestFirst))
	var asked atomic.Int32
	page.OnRequest(func(r playwright.Request) {
		if strings.Contains(r.URL(), "/api/v1/find?") && strings.Contains(r.URL(), "sort="+neturl.QueryEscape(sortOldestFirst)) {
			asked.Add(1)
		}
	})
	embedConfigOn(t, page, "/web/privacy.html", map[string]any{"url": thread, "default_sort": sortNewestFirst})
	frame := widget(t, page)
	waitVisible(t, frame.Locator(".sort-picker select"))
	setSort(t, frame, sortOldestFirst)
	eventually(t, waitTimeout, "the widget did not ask for the order chosen", func() bool { return asked.Load() == 1 })

	_, err := page.ExpectResponse("**/api/v1/find?**", func() error {
		releaseFirst()
		return nil
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err)
	// the page would show as soon as it had come
	_, err = frame.Locator("body").Evaluate(`() => new Promise((resolve) => setTimeout(resolve, 500))`, nil)
	require.NoError(t, err)
	assert.Zero(t, articleCount(t, frame), "the first page shows under the order chosen after it")
	waitVisible(t, frame.Locator(".root-threads .preloader"))

	releaseChosen()
	eventually(t, waitTimeout, "the order chosen did not show", func() bool {
		top, textErr := firstCommentText(frame)
		return textErr == nil && strings.Contains(top, older)
	})
	assert.Equal(t, int32(1), asked.Load(), "the order chosen was asked for again, which keeps the reader waiting")
}

// TestThread_RetryFollowsALinkToAComment covers a page opened at a link to a comment whose first
// load fails: the widget looks for the comment once that load ends and finds no thread, so the
// load that Retry brings has to follow the link. The page's clock is moved past the widget's own
// last look, half a second after the failure, before Retry is pressed, as a reader would take
// longer than that to press it
func TestThread_RetryFollowsALinkToAComment(t *testing.T) {
	t.Parallel()

	poster := newPage(t)
	posterFrame := openThread(t, poster)
	signInDev(t, poster, posterFrame)
	text := "retry link " + runID
	id, err := postCommentMatching(t, posterFrame, text, text).GetAttribute("id")
	require.NoError(t, err)
	require.NotEmpty(t, id, "the comment has no id to link to")

	// the first request for the thread is held until the link has reached the widget's frame, and
	// then fails
	page := newPage(t)
	require.NoError(t, page.Clock().Install())
	release := make(chan struct{})
	var calls atomic.Int32
	require.NoError(t, page.Route("**/api/v1/find?**", func(route playwright.Route) {
		if calls.Add(1) == 1 {
			select {
			case <-release:
			case <-time.After(waitTimeout):
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:      new(http.StatusInternalServerError),
				ContentType: new("application/json"),
				Body:        `{"code":0,"error":"can't load the thread","details":"can't load the thread"}`,
			})
			return
		}
		_ = route.Continue()
	}))
	_, err = page.Goto(threadURL(t)+"#"+id, playwright.PageGotoOptions{WaitUntil: playwright.WaitUntilStateDomcontentloaded})
	require.NoError(t, err)
	frame := page.FrameLocator("#remark42 iframe")
	eventually(t, waitTimeout, "the link never reached the widget's frame", func() bool {
		v, evalErr := frame.Locator("body").Evaluate(`() => location.hash`, nil)
		return evalErr == nil && v == "#"+id
	})
	close(release)

	alert := frame.Locator(`[role="alert"]`, playwright.FrameLocatorLocatorOptions{HasText: "Something went wrong"})
	waitVisible(t, alert)
	require.NoError(t, page.Clock().FastForward("00:02"))
	require.NoError(t, frame.Locator(`button:has-text("Retry")`).Click())
	waitVisible(t, comment(frame, text))
	waitVisible(t, frame.Locator("#"+id+".comment_highlighting"))
}

// TestThread_ReplacedLinkLoadsNothing covers a link to a comment that is not loaded yet, replaced by another while
// the widget asks whether that comment is of this thread: nobody waits for the comment any more, so the answer must not
// load the rest of the thread for it
func TestThread_ReplacedLinkLoadsNothing(t *testing.T) {
	t.Parallel()

	thread := threadURL(t)
	text := func(i int) string { return fmt.Sprintf("replaced link %d %s", i, runID) }
	ids := make([]string, 3)
	for i := range ids {
		ids[i] = seedComment(t, thread, text(i), "")
	}

	page := newPage(t)
	stubSignedOut(t, page)
	var rests atomic.Int32
	require.NoError(t, page.Route("**/api/v1/find?**", func(route playwright.Route) {
		u, err := neturl.Parse(route.Request().URL())
		if err != nil {
			_ = route.Continue()
			return
		}
		q := u.Query()
		if q.Has("offset_id") {
			rests.Add(1)
		}
		if q.Has("limit") {
			q.Set("limit", "1")
			u.RawQuery = q.Encode()
		}
		_ = route.Continue(playwright.RouteContinueOptions{URL: new(u.String())})
	}))
	lookup := "**/api/v1/id/" + ids[0] + "**"
	release := holdRequests(t, page, lookup)
	embedConfigOn(t, page, "/web/privacy.html", map[string]any{"url": thread, "default_sort": sortNewestFirst})
	frame := widget(t, page)
	waitVisible(t, comment(frame, text(2)))
	require.Equal(t, 1, articleCount(t, frame), "the comment the first link leads to is loaded already")
	follow := func(id string) error {
		_, err := page.Evaluate(`id => { window.location.hash = '#remark42__comment-' + id; }`, id)
		return err
	}
	timeout := new(float64(waitTimeout.Milliseconds()))

	_, err := page.ExpectRequest(lookup, func() error { return follow(ids[0]) }, playwright.PageExpectRequestOptions{Timeout: timeout})
	require.NoError(t, err, "the widget did not look up the comment of the first link")
	require.NoError(t, follow(ids[2]))
	waitVisible(t, frame.Locator("#remark42__comment-"+ids[2]+".comment_highlighting"))
	_, err = page.ExpectResponse(lookup, func() error {
		release()
		return nil
	}, playwright.PageExpectResponseOptions{Timeout: timeout})
	require.NoError(t, err)

	// the rest was asked for as soon as the answer had come
	_, err = frame.Locator("body").Evaluate(`() => new Promise((resolve) => setTimeout(resolve, 500))`, nil)
	require.NoError(t, err)
	assert.Zero(t, rests.Load(), "the link that was replaced loaded the rest of the thread")
}

// regression: a sort change during a link's rest-of-thread load left the link unfollowed
func TestThread_LinkFollowedAfterASortDropsItsPage(t *testing.T) {
	t.Parallel()

	thread := threadURL(t)
	text := func(i int) string { return fmt.Sprintf("sorted link %d %s", i, runID) }
	ids := make([]string, 3)
	for i := range ids {
		ids[i] = seedComment(t, thread, text(i), "")
	}

	page := newPage(t)
	stubSignedOut(t, page)
	held := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	var rests atomic.Int32
	var secondOffset atomic.Value
	require.NoError(t, page.Route("**/api/v1/find?**", func(route playwright.Route) {
		u, err := neturl.Parse(route.Request().URL())
		if err != nil {
			_ = route.Continue()
			return
		}
		q := u.Query()
		switch {
		case q.Has("limit"):
			q.Set("limit", "1")
			u.RawQuery = q.Encode()
			_ = route.Continue(playwright.RouteContinueOptions{URL: new(u.String())})
		case q.Has("offset_id") && rests.Add(1) == 1:
			close(held)
			go func() {
				<-release
				_ = route.Continue()
			}()
		case q.Has("offset_id"):
			secondOffset.CompareAndSwap(nil, q.Get("offset_id"))
			_ = route.Continue()
		default:
			_ = route.Continue()
		}
	}))

	embedConfigOn(t, page, "/web/privacy.html#remark42__comment-"+ids[1],
		map[string]any{"url": thread, "default_sort": sortNewestFirst})
	frame := widget(t, page)
	select {
	case <-held:
	case <-time.After(waitTimeout):
		require.FailNow(t, "the widget did not ask for the rest of the thread for the link")
	}
	waitVisible(t, comment(frame, text(2)))
	setSort(t, frame, sortOldestFirst)
	waitVisible(t, comment(frame, text(0)))
	close(release)

	eventually(t, waitTimeout, "the widget did not ask for the rest of the thread after the new first page", func() bool {
		v, _ := secondOffset.Load().(string)
		return v == ids[0]
	})
	target := frame.Locator("#remark42__comment-" + ids[1])
	eventually(t, waitTimeout, "the linked comment was not highlighted", func() bool {
		class, cerr := pollAttr(target, "class")
		return cerr == nil && strings.Contains(class, "comment_highlighting")
	})
}
