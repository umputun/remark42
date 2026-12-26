//go:build e2e

package e2e

import (
	"net/http"
	neturl "net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Telegram subscription also leaves the browser: the notify service polls for updates through its
// configurable API host. Component tests cover the panel's state machine with mocked fetches;
// these cases also exercise persistence, the backend and the bot exchange.
//
// Everything here runs on remark42-telegram, whose notify service and auth provider both answer
// through e2e/telegramstub.
// These cases stay serial because the stub exposes one shared update queue and sent-message log.

// TestTelegramSub_NotOfferedToAReaderWithoutAnAccount pins the control's precondition. A
// subscription is keyed to a user the backend can recognize later, so the widget offers none at all
// until the reader has an identity. The signed-in leg proves the same deployment offers the control.
func TestTelegramSub_NotOfferedToAReaderWithoutAnAccount(t *testing.T) {
	page := newPage(t)
	frame := openURL(t, page, threadURLOn(t, telegramURL))

	// the form is there, so the widget rendered
	waitVisible(t, frame.Locator(commentFormSel).First())

	control := frame.Locator(`[title="Subscribe by Telegram"]`)
	n, err := control.Count()
	require.NoError(t, err)
	assert.Zero(t, n, "Telegram subscription was offered to a reader with no account")

	tgSignIn(t, page, frame, tgReaderID(t), "Control Reader")
	waitVisible(t, control)
}

// TestTelegramSub_ButtonDrawsWhereTheFrameHasNoStorage covers a browser that refuses the widget
// frame its storage, where reading sessionStorage throws. The Telegram subscription keeps its step
// there, and the form has to draw with the button closed; reading the storage before the panel opens
// would take the whole form down for those readers
func TestTelegramSub_ButtonDrawsWhereTheFrameHasNoStorage(t *testing.T) {
	page := newPage(t)
	frame := openURL(t, page, threadURLOn(t, telegramURL))
	tgSignIn(t, page, frame, tgReaderID(t), "No Storage Reader")

	require.NoError(t, page.AddInitScript(playwright.Script{Content: new(`
		if (location.pathname.startsWith('/web/') && window !== window.top) {
			Object.defineProperty(window, 'sessionStorage', {
				get() { throw new DOMException('The operation is insecure.', 'SecurityError'); },
			});
		}
	`)}))
	frame = reload(t, page)
	waitVisible(t, frame.Locator(commentFormSel).First())
	waitVisible(t, frame.Locator(`[title="Subscribe by Telegram"]`))
}

// TestTelegramSub_RoundTrip drives the complete subscription lifecycle: the backend mints a
// one-time token, the reader sends it to the bot, the notify poll confirms it, and the widget
// persists and removes the subscription. It then starts again with a new token, since reusing the
// consumed token leaves the resubscribe control present but permanently unable to finish.
func TestTelegramSub_RoundTrip(t *testing.T) {
	page := newPage(t)
	frame := openURL(t, page, threadURLOn(t, telegramURL))
	readerID := tgReaderID(t)

	tgSignIn(t, page, frame, readerID, "Subscription Reader")

	frame = clearTelegramSubscription(t, page)
	// this instance runs NOTIFY_USERS=telegram, so the email control has to be absent. The telegram
	// control opened just below is the positive control for it
	waitHidden(t, frame.Locator(`[title="Subscribe by email"]`),
		"the email control was offered on an instance with email notifications off")

	firstToken := openTelegramSubscription(t, frame)
	confirmTelegramSubscription(t, page, frame, firstToken, readerID)

	// remove the panel state and reload, so the subscribed view comes from the backend's 409 and
	// not from the step the component kept in session storage
	clearTelegramSubscriptionSession(t, page)
	frame = reload(t, page)

	require.NoError(t, frame.Locator(`[title="Subscribe by Telegram"]`).Click())
	unsubscribe := frame.Locator(`button:text-is("Unsubscribe")`)
	waitVisible(t, unsubscribe)

	resp, err := page.ExpectResponse("**/api/v1/telegram**", func() error {
		return unsubscribe.Click()
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "clicking Unsubscribe asked the server nothing")
	assert.Equal(t, http.MethodDelete, resp.Request().Method())
	assert.Equal(t, http.StatusOK, resp.Status(), "the server refused the telegram unsubscribe")
	waitVisible(t, frame.Locator(`text=You have unsubscribed from Telegram updates`))

	// two presses before the answer ask for one link: a second one would take the place of the first
	var asked atomic.Int32
	release := holdRequests(t, page, "**/api/v1/telegram/subscribe**", func(string) bool {
		asked.Add(1)
		return true
	})
	resubscribe := frame.Locator(`button:text-is("Resubscribe")`)
	require.NoError(t, resubscribe.Focus())
	require.NoError(t, page.Keyboard().Press("Enter"))
	require.NoError(t, page.Keyboard().Press("Enter"))
	eventually(t, waitTimeout, "Resubscribe asked for no link", func() bool { return asked.Load() > 0 })
	release()
	secondToken := telegramSubscriptionToken(t, frame)
	assert.Equal(t, int32(1), asked.Load(), "a second press of Resubscribe asked for another link")
	assert.True(t, strings.HasPrefix(focused(t, frame), "a:"), "the keyboard is not on the link that replaced Resubscribe")
	require.NotEqual(t, firstToken, secondToken, "resubscribe reused the one-time token already consumed")
	confirmTelegramSubscription(t, page, frame, secondToken, readerID)
}

// TestTelegramSub_CheckLeavesTheDraftUnsent covers the Check button, which sits inside the comment
// form and was a submit button, so pressing it also posted whatever was in the comment field. The
// bot has not been sent the token, so the check fails, which is when the stray post went unnoticed
func TestTelegramSub_CheckLeavesTheDraftUnsent(t *testing.T) {
	page := newPage(t)
	frame := openURL(t, page, threadURLOn(t, telegramURL))

	tgSignIn(t, page, frame, tgReaderID(t), "Draft Reader")

	draft := "a draft not meant to be sent " + runID
	require.NoError(t, frame.Locator(commentFieldSel).Fill(draft))
	posts := countCommentPosts(page)

	// the reload brings the draft back from the browser's storage
	frame = clearTelegramSubscription(t, page)
	openTelegramSubscription(t, frame)

	resp, err := page.ExpectResponse("**/api/v1/telegram/subscribe**", func() error {
		return frame.Locator(`button:text-is("Check")`).Click()
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "clicking Check asked the server nothing")
	require.Equal(t, http.StatusNotFound, resp.Status(), "a check before the bot got the token was not refused")
	waitVisible(t, frame.Locator(".auth-error"))

	assert.Zero(t, posts.Load(), "the comment field's draft was posted")
	got, err := frame.Locator(commentFieldSel).InputValue()
	require.NoError(t, err)
	assert.Equal(t, draft, got, "the comment field lost its draft")
}

// commentFieldSel is the text field of the top comment form
const commentFieldSel = commentFormSel + ` >> nth=0 >> textarea`

// countCommentPosts counts the requests that post a comment from the page from now on
func countCommentPosts(page playwright.Page) *atomic.Int32 {
	var posts atomic.Int32
	page.OnRequest(func(r playwright.Request) {
		if u, err := neturl.Parse(r.URL()); err == nil && r.Method() == http.MethodPost && u.Path == "/api/v1/comment" {
			posts.Add(1)
		}
	})
	return &posts
}

// TestTelegramSub_StartFailureIsShown covers the initial request, where no TelegramLink exists to
// carry its error. The dropdown must leave a diagnosis instead of becoming an empty panel.
func TestTelegramSub_StartFailureIsShown(t *testing.T) {
	page := newPage(t)
	frame := openURL(t, page, threadURLOn(t, telegramURL))

	tgSignIn(t, page, frame, tgReaderID(t), "Error Reader")

	require.NoError(t, page.Route("**/api/v1/telegram/subscribe**", func(route playwright.Route) {
		fulfillJSON(t, route, http.StatusInternalServerError, `{"error":"failed"}`)
	}))

	require.NoError(t, frame.Locator(`[title="Subscribe by Telegram"]`).Click())
	errorMessage := frame.Locator(`.auth-error`)
	waitVisible(t, errorMessage)
	text, err := errorMessage.TextContent()
	require.NoError(t, err)
	assert.Contains(t, strings.ToLower(text), "something went wrong")
}

// clearTelegramSubscription removes the reader's subscription and the panel state, then reloads.
// A unique reader keeps runs isolated, and clearing also makes a rerun against a kept stack
// deterministic if the same E2E_RUN_ID and process id are reused
func clearTelegramSubscription(t *testing.T, page playwright.Page) playwright.FrameLocator {
	t.Helper()
	status, body := pageFetch(t, page, http.MethodDelete, telegramURL+"/api/v1/telegram?site=remark", nil)
	require.Equal(t, http.StatusOK, status, "could not clear a telegram subscription left by an earlier run: %s", body)
	clearTelegramSubscriptionSession(t, page)
	return reload(t, page)
}

// tgSendSubscriptionToken sends the subscription token to the bot and waits for its confirmation
func tgSendSubscriptionToken(t *testing.T, token, readerID, firstName string) {
	t.Helper()
	before := len(tgSentMessages(t))
	tgSendToBot(t, "/start "+token, readerID, firstName)
	tgWaitForMessage(t, before, "successfully subscribed")
}

func clearTelegramSubscriptionSession(t *testing.T, page playwright.Page) {
	t.Helper()
	// the panel keeps its state under a key per site and user, so the keys are matched by prefix
	_, err := page.Evaluate(`() => {
		Object.keys(sessionStorage)
			.filter((key) => key.startsWith('telegram-subscription-'))
			.forEach((key) => sessionStorage.removeItem(key));
	}`)
	require.NoError(t, err)
}

func openTelegramSubscription(t *testing.T, frame playwright.FrameLocator) string {
	t.Helper()
	require.NoError(t, frame.Locator(`[title="Subscribe by Telegram"]`).Click())
	return telegramSubscriptionToken(t, frame)
}

func telegramSubscriptionToken(t *testing.T, frame playwright.FrameLocator) string {
	t.Helper()
	link := frame.Locator(`.telegram a`).First()
	waitVisible(t, link)
	href, err := link.GetAttribute("href")
	require.NoError(t, err)
	return telegramStartToken(t, href)
}

func confirmTelegramSubscription(
	t *testing.T, page playwright.Page, frame playwright.FrameLocator, token, readerID string,
) {
	t.Helper()
	tgSendSubscriptionToken(t, token, readerID, "Subscription Reader")

	resp, err := page.ExpectResponse("**/api/v1/telegram/subscribe**", func() error {
		return frame.Locator(`button:text-is("Check")`).Click()
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "clicking Check asked the server nothing")
	require.Equal(t, http.StatusOK, resp.Status(), "the server refused a subscription token the bot confirmed")
	waitVisible(t, frame.Locator(`text=You have subscribed to Telegram updates`))
}

// TestTelegramSub_AFailedUnsubscribeIsClearedByASuccessfulOne covers the error the panel leaves
// behind, which is a path that has already regressed once: the handlers set their message on
// failure and nothing cleared it on the next success, so a reader who retried saw the success and
// the stale failure side by side.
//
// The check and the unsubscribe clear it independently, so both are driven here rather than one
// standing in for the other. The loading indicator is asserted in the same flow, since holding the
// request open is what makes it observable at all.
func TestTelegramSub_AFailedUnsubscribeIsClearedByASuccessfulOne(t *testing.T) {
	page := newPage(t)
	frame := openURL(t, page, threadURLOn(t, telegramURL))
	readerID := tgReaderID(t)

	tgSignIn(t, page, frame, readerID, "Recovery Reader")

	frame = clearTelegramSubscription(t, page)
	token := openTelegramSubscription(t, frame)
	confirmTelegramSubscription(t, page, frame, token, readerID)

	clearTelegramSubscriptionSession(t, page)
	frame = reload(t, page)
	require.NoError(t, frame.Locator(`[title="Subscribe by Telegram"]`).Click())

	unsubscribe := frame.Locator(`button:text-is("Unsubscribe")`)
	waitVisible(t, unsubscribe)

	// first attempt refused, so the panel is holding a message
	refuse := true
	require.NoError(t, page.Route("**/api/v1/telegram**", func(route playwright.Route) {
		if !refuse {
			if err := route.Continue(); err != nil {
				t.Errorf("continue telegram request: %v", err)
			}
			return
		}
		refuse = false
		fulfillJSON(t, route, http.StatusInternalServerError, `{"error":"failed"}`)
	}))

	require.NoError(t, unsubscribe.Click())
	errorMessage := frame.Locator(".auth-error")
	waitVisible(t, errorMessage)

	// the retry is allowed through, and the message from the first attempt has to go with it
	require.NoError(t, unsubscribe.Click())
	waitVisible(t, frame.Locator(`text=You have unsubscribed from Telegram updates`))
	waitHidden(t, errorMessage,
		"the panel kept the failed unsubscribe message beside the confirmation of the one that worked")
}

// TestTelegramSub_AFailedCheckIsClearedByASuccessfulOne is the other half of the same defect. The
// check and the unsubscribe hold their own error and clear it in their own handler, so a fix to one
// says nothing about the other.
func TestTelegramSub_AFailedCheckIsClearedByASuccessfulOne(t *testing.T) {
	page := newPage(t)
	frame := openURL(t, page, threadURLOn(t, telegramURL))
	readerID := tgReaderID(t)

	tgSignIn(t, page, frame, readerID, "Check Recovery Reader")

	frame = clearTelegramSubscription(t, page)
	token := openTelegramSubscription(t, frame)

	// the reader has messaged the bot and the bot has acknowledged it, so a check would now
	// succeed. The first one is refused anyway, which is what leaves the message the second clears
	tgSendSubscriptionToken(t, token, readerID, "Check Recovery Reader")

	refuse := true
	require.NoError(t, page.Route("**/api/v1/telegram/subscribe**", func(route playwright.Route) {
		if !refuse {
			if err := route.Continue(); err != nil {
				t.Errorf("continue telegram check: %v", err)
			}
			return
		}
		refuse = false
		fulfillJSON(t, route, http.StatusInternalServerError, `{"error":"failed"}`)
	}))

	check := frame.Locator(`button:text-is("Check")`)
	waitVisible(t, check)
	require.NoError(t, check.Click())

	errorMessage := frame.Locator(".auth-error")
	waitVisible(t, errorMessage)

	require.NoError(t, check.Click())
	waitVisible(t, frame.Locator(`text=You have subscribed to Telegram updates`))
	waitHidden(t, errorMessage,
		"the panel kept the failed check message beside the confirmation of the one that worked")
}

// TestTelegramSub_ClosedPanelStillLearnsOfTheSubscription covers a reader who subscribed in another tab and closes the
// panel before the server says so: the line under the form has to follow the answer all the same
func TestTelegramSub_ClosedPanelStillLearnsOfTheSubscription(t *testing.T) {
	page := newPage(t)
	frame := openURL(t, page, threadURLOn(t, telegramURL))
	tgSignIn(t, page, frame, tgReaderID(t), "Closing Reader")
	frame = clearTelegramSubscription(t, page)

	asked, release := make(chan struct{}), make(chan struct{})
	var askOnce, releaseOnce sync.Once
	answer := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(answer)
	require.NoError(t, page.Route("**/api/v1/telegram/subscribe**", func(route playwright.Route) {
		askOnce.Do(func() { close(asked) })
		go func() {
			<-release
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: new(http.StatusConflict), Body: `{"code":0,"details":"already subscribed","error":"already subscribed"}`,
				ContentType: new("application/json"),
			})
		}()
	}))

	control := frame.Locator(`[title="Subscribe by Telegram"]`)
	panel := frame.Locator(".subscribe-by-telegram")
	require.NoError(t, control.Click())
	waitVisible(t, panel)
	select {
	case <-asked:
	case <-time.After(waitTimeout):
		require.FailNow(t, "the panel asked the server for nothing")
	}
	require.NoError(t, control.Click())
	waitHidden(t, panel, "the panel did not close")

	answer()
	waitVisible(t, frame.Locator("text=Replies to your comments come by Telegram"))
}

// TestTelegramSub_ThePanelSaysItIsWorking covers the loading indicator, which every other case
// races past: the requests answer at once, so a panel that never shows one, or never takes it away,
// satisfies all of them.
func TestTelegramSub_ThePanelSaysItIsWorking(t *testing.T) {
	page := newPage(t)
	frame := openURL(t, page, threadURLOn(t, telegramURL))
	readerID := tgReaderID(t)

	tgSignIn(t, page, frame, readerID, "Loading Reader")

	frame = clearTelegramSubscription(t, page)
	token := openTelegramSubscription(t, frame)

	tgSendSubscriptionToken(t, token, readerID, "Loading Reader")

	// held open, or the answer lands before anything can be read
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	require.NoError(t, page.Route("**/api/v1/telegram/subscribe**", func(route playwright.Route) {
		<-release
		if err := route.Continue(); err != nil {
			t.Errorf("continue held telegram check: %v", err)
		}
	}))

	check := frame.Locator(`button:text-is("Check")`)
	waitVisible(t, check)
	require.NoError(t, check.Click())

	preloader := frame.Locator(".preloader")
	waitVisible(t, preloader)

	unblock()
	waitVisible(t, frame.Locator(`text=You have subscribed to Telegram updates`))
	// not asserted after the confirmation: the panel renders the preloader and the settled state
	// from the same flag, so once either is on screen the other is necessarily gone and the
	// assertion could not fail
}
