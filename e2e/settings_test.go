//go:build e2e

package e2e

import (
	"fmt"
	"net/http"
	neturl "net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSettings_BlockedUserIsUnblockedAndBlockedAgain covers the blocked users list in the
// settings, which no other case opens: the admin finds a user blocked from a comment there, with
// the period of the block, unblocks them and blocks them again from the same row. The row stays
// in the list after the unblock and its action turns into the way back, which gives the user back
// the block they had for the time it had left. The case reads the requests themselves: each one for
// the user the comment blocked, and each one answered with success
func TestSettings_BlockedUserIsUnblockedAndBlockedAgain(t *testing.T) {
	t.Parallel()

	name := anonName("settingsblock")
	text := "blocked from the settings " + runID

	author := newPage(t)
	authorFrame := openThread(t, author)
	signInAnon(t, author, authorFrame, name)
	postComment(t, authorFrame, text)

	admin := newPage(t)
	frame := openURL(t, admin, threadURL(t))
	signInDev(t, admin, frame)
	var mu sync.Mutex
	var dialogs []string // the questions asked, read only after the requests they lead to are seen
	admin.OnDialog(func(d playwright.Dialog) {
		mu.Lock()
		dialogs = append(dialogs, d.Message())
		mu.Unlock()
		_ = d.Accept()
	})

	// each request with the user it names and the status the server answered it with
	var sent []string
	admin.OnResponse(func(r playwright.Response) {
		u, err := neturl.Parse(r.URL())
		if err != nil || r.Request().Method() != http.MethodPut || !strings.HasPrefix(u.Path, "/api/v1/admin/user/") {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, fmt.Sprintf("%s block=%s ttl=%s %d", strings.TrimPrefix(u.Path, "/api/v1/admin/user/"),
			u.Query().Get("block"), u.Query().Get("ttl"), r.Status()))
	})
	requests := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), sent...)
	}

	moderation := actions(frame, text)
	_, err := moderation.Locator("select").SelectOption(playwright.SelectOptionValues{Values: &[]string{"1440m"}})
	require.NoError(t, err)
	waitVisible(t, moderation.Locator(`button:has-text("Unblock")`))

	require.NoError(t, frame.Locator(`button:has-text("Show settings")`).Click())
	blocked := frame.Locator(`[role="region"][aria-label="Blocked users"]`)
	waitVisible(t, blocked)
	// other cases block users on the same instance, so the row is found by this run's name
	row := blocked.Locator("li", playwright.LocatorLocatorOptions{HasText: name})
	waitVisible(t, row)
	shown, err := row.InnerText()
	require.NoError(t, err)
	assert.Contains(t, shown, "until", "a block for a day shows when it ends")

	// the actions of a row show on hover, and to the keyboard as soon as the focus is in the row
	opacity, err := row.GetByText("unblock", playwright.LocatorGetByTextOptions{Exact: new(true)}).Evaluate(
		`el => { el.focus(); return getComputedStyle(el).opacity; }`, nil)
	require.NoError(t, err)
	assert.Equal(t, "1", opacity, "the focused unblock action of the row is transparent")
	_, err = admin.Evaluate(`() => document.activeElement && document.activeElement.blur()`)
	require.NoError(t, err)

	press := func(action string, want int) {
		t.Helper()
		require.NoError(t, row.GetByText(action, playwright.LocatorGetByTextOptions{Exact: new(true)}).Click())
		eventually(t, waitTimeout, "the "+action+" press did not reach the server", func() bool {
			return len(requests()) == want
		})
	}
	press("unblock", 2)
	waitVisible(t, row.GetByText("block", playwright.LocatorGetByTextOptions{Exact: new(true)}))
	press("block", 3)
	waitVisible(t, row.GetByText("unblock", playwright.LocatorGetByTextOptions{Exact: new(true)}))

	got := requests()
	require.Len(t, got, 3)
	user := strings.Fields(got[0])[0]
	assert.Equal(t, []string{user + " block=1 ttl=1440m 200", user + " block=0 ttl= 200"}, got[:2],
		"a block for a day from the comment, then the unblock from the settings, both for that user")
	// a block given back for what was left of the day, a few seconds less than a day; never a permanent one,
	// which would delete the user's comments
	assert.Regexp(t, `^`+regexp.QuoteMeta(user)+` block=1 ttl=14[34]\dm 200$`, got[2])
	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, dialogs)
	assert.Contains(t, dialogs[len(dialogs)-1], "again until", "the question says until when the user is blocked again")
}

// TestSettings_ClosingAfterAnUnblockLoadsTheThreadAgain covers what closing the settings does once
// somebody was unblocked there: the thread is asked for again. The admin's page held the thread as
// it was before the block; the unblocked reader then posts, and that comment can reach the admin's
// page only with the thread loaded again, since the widget hears of no comment by itself
func TestSettings_ClosingAfterAnUnblockLoadsTheThreadAgain(t *testing.T) {
	t.Parallel()

	name := anonName("unblockreload")
	before := "before the block " + runID
	after := "after the unblock " + runID

	author := newPage(t)
	authorFrame := openThread(t, author)
	signInAnon(t, author, authorFrame, name)
	postComment(t, authorFrame, before)

	admin := newPage(t)
	frame := openThread(t, admin)
	signInDev(t, admin, frame)
	admin.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })

	moderation := actions(frame, before)
	_, err := moderation.Locator("select").SelectOption(playwright.SelectOptionValues{Values: &[]string{"1440m"}})
	require.NoError(t, err)
	waitVisible(t, moderation.Locator(`button:has-text("Unblock")`))

	require.NoError(t, frame.Locator(`button:has-text("Show settings")`).Click())
	blocked := frame.Locator(`[role="region"][aria-label="Blocked users"]`)
	waitVisible(t, blocked)
	row := blocked.Locator("li", playwright.LocatorLocatorOptions{HasText: name})
	waitVisible(t, row)

	// the unblock has to be the server's before the reader posts, or the comment is refused
	unblocked, err := admin.ExpectResponse(regexp.MustCompile(`/api/v1/admin/user/[^?]+\?.*block=0`), func() error {
		return row.GetByText("unblock", playwright.LocatorGetByTextOptions{Exact: new(true)}).Click()
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "the unblock press made no request")
	require.Equal(t, http.StatusOK, unblocked.Status(), "the server refused the unblock")

	postComment(t, authorFrame, after)

	// the settings take the thread's place while they are open, so there is no thread to look at
	// until they close
	_, err = admin.ExpectResponse(regexp.MustCompile(`/api/v1/find\?`), func() error {
		return frame.Locator(`button:has-text("Hide settings")`).Click()
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "closing the settings after an unblock did not ask for the thread again")
	// the newest comment leads the thread and the one from before the block is under it; both are
	// counted, so neither is taken for the other
	waitVisible(t, comment(frame, after))
	eventually(t, waitTimeout, "the thread loaded again did not hold both comments", func() bool {
		n, cerr := frame.Locator("article").Count()
		return cerr == nil && n == 2
	})
}

// TestSettings_SignedOutReaderKeepsTheHiddenUsersInTheSettings covers a reader who hides a user
// without signing in. They have no profile, so the widget's settings stay where they find the list
func TestSettings_SignedOutReaderKeepsTheHiddenUsersInTheSettings(t *testing.T) {
	t.Parallel()

	thread := threadURL(t)
	text := "hidden while signed out " + runID
	authorName := anonName("hiddenbyguest")
	author := newPage(t)
	authorFrame := openURL(t, author, thread)
	signInAnon(t, author, authorFrame, authorName)
	postComment(t, authorFrame, text)

	page := newPage(t)
	frame := openURL(t, page, thread)
	waitVisible(t, comment(frame, text))

	page.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	require.NoError(t, actions(frame, text).Locator(`button:has-text("Hide user")`).Click())
	waitHidden(t, comment(frame, text), "the comment of the user just hidden is still shown")

	require.NoError(t, frame.Locator(`button:has-text("Show settings")`).Click())
	hidden := frame.Locator(`[role="region"][aria-label="Hidden users"]`)
	waitVisible(t, hidden.GetByText(authorName, playwright.LocatorGetByTextOptions{Exact: new(true)}))
}

// TestSettings_SignedInReaderWithoutStorageKeepsTheHiddenUsersInTheSettings covers a signed-in
// reader whose browser refuses the widget its storage, as Firefox does with every third-party cookie
// blocked, or has no room left in it. The users they hide live in the page alone, the profile cannot
// read them, and the settings stay the place to show one again. The reader signs in with storage, and
// the reload that takes it away keeps the session, which is a cookie
func TestSettings_SignedInReaderWithoutStorageKeepsTheHiddenUsersInTheSettings(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, script string }{
		{"refused", `Object.defineProperty(window, 'localStorage', {
			get() { throw new DOMException('The operation is insecure.', 'SecurityError'); },
		});`},
		{"full", `for (let size = 1 << 22, n = 0; size > 0; n++) {
			try { localStorage.setItem('filler' + n, 'x'.repeat(size)); } catch { size >>= 1; }
		}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			hideWithoutStorage(t, tt.name, tt.script)
		})
	}
}

// hideWithoutStorage hides a user as a signed-in reader once script has taken the frame's storage away,
// and looks for that user in the settings
func hideWithoutStorage(t *testing.T, name, script string) {
	t.Helper()

	thread := threadURL(t)
	text := "hidden without storage " + runID
	authorName := anonName("hidden" + name)
	author := newPage(t)
	authorFrame := openURL(t, author, thread)
	signInAnon(t, author, authorFrame, authorName)
	postComment(t, authorFrame, text)

	page := newPage(t)
	frame := openURL(t, page, thread)
	signInAnon(t, page, frame, anonName("storage"+name))
	require.NoError(t, page.AddInitScript(playwright.Script{Content: new(
		`if (location.pathname.startsWith('/web/') && window !== window.top) { ` + script + ` }`)}))
	frame = reload(t, page)
	waitVisible(t, frame.Locator(`[title="Open your profile"]`))
	waitVisible(t, comment(frame, text))

	page.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	require.NoError(t, actions(frame, text).Locator(`button:has-text("Hide user")`).Click())
	waitHidden(t, comment(frame, text), "the comment of the user just hidden is still shown")

	require.NoError(t, frame.Locator(`button:has-text("Show settings")`).Click())
	hidden := frame.Locator(`[role="region"][aria-label="Hidden users"]`)
	waitVisible(t, hidden.GetByText(authorName, playwright.LocatorGetByTextOptions{Exact: new(true)}))
}

// TestSettings_SpacePressesAnActionOnce covers the actions above the comments worked from the keyboard: Space presses a
// button once, so the settings it opens stay open, and closing the post for comments is asked for once
func TestSettings_SpacePressesAnActionOnce(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	page.OnDialog(func(d playwright.Dialog) { _ = d.Accept() })
	frame := openThread(t, page)
	signInDev(t, page, frame)
	var asked atomic.Int32
	page.OnRequest(func(r playwright.Request) {
		if strings.Contains(r.URL(), "/api/v1/admin/readonly") {
			asked.Add(1)
		}
	})

	require.NoError(t, frame.Locator(`button:has-text("Disable comments")`).Press("Space"))
	waitVisible(t, frame.Locator(`button:has-text("Enable comments")`))
	assert.EqualValues(t, 1, asked.Load(), "one press asked to close the post more than once")

	require.NoError(t, frame.Locator(`button:has-text("Show settings")`).Press("Space"))
	waitVisible(t, frame.Locator(`button:has-text("Hide settings")`))
}

// TestSettings_ClosedBeforeTheyLoad covers an admin who closes the settings while the list of blocked users loads. The
// answer opened them all the same, under a button that said Show settings, and a failed request left the button saying
// Hide settings over the thread
func TestSettings_ClosedBeforeTheyLoad(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInDev(t, page, frame)
	show, hide := frame.Locator(`button:text-is("Show settings")`), frame.Locator(`button:text-is("Hide settings")`)
	blocked := frame.Locator(`[role="region"][aria-label="Blocked users"]`)
	thread := frame.Locator(commentFormSel).First()

	const list = "**/api/v1/admin/blocked**"
	release := holdRequests(t, page, list)
	require.NoError(t, show.Click())
	require.NoError(t, hide.Click())
	_, err := page.ExpectResponse(list, func() error {
		release()
		return nil
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "the settings never asked for the blocked users")
	// a request of the page itself, answered after the list, so the widget has had the time to draw it
	_, err = page.Evaluate(`() => fetch(location.href).then((r) => r.text())`)
	require.NoError(t, err)
	n, err := blocked.Count()
	require.NoError(t, err)
	assert.Zero(t, n, "the settings opened after they were closed")
	waitVisible(t, thread)
	waitVisible(t, show)

	require.NoError(t, page.Route(list, func(route playwright.Route) { _ = route.Abort() }))
	require.NoError(t, show.Click())
	waitVisible(t, show)
	waitVisible(t, thread)

	require.NoError(t, page.Unroute(list))
	require.NoError(t, show.Click())
	waitVisible(t, blocked)
	require.NoError(t, hide.Click())
	waitVisible(t, thread)
}
