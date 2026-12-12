//go:build e2e

package e2e

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The offer of a subscription to replies, in a box under the comment a registered reader has just
// posted, and the line under the comment form that says whether replies come by email or Telegram.
//
// The cases on the main instance sign in by email, each with an address of its own: the dev user is
// shared by the whole suite, and its subscription, which other cases set and clear, decides whether
// the box is offered at all.

const offerSel = `[data-testid="subscription-offer"]`

// confirmWait outlasts the box's ten-second poll for the link in the email
const confirmWait = 30000

// offerAddress is an address of this run and process, for the reason anonName carries the pid
func offerAddress(name string) string {
	return fmt.Sprintf("offer-%s-%s-%d@example.com", name, runID, os.Getpid())
}

// countIn counts what the locator matches now. A box is drawn in the same change as the comment it
// belongs to, so once that comment is visible a count of zero says the box was not offered
func countIn(t *testing.T, loc playwright.Locator) int {
	t.Helper()
	n, err := loc.Count()
	require.NoError(t, err)
	return n
}

// TestOffer_OneClickForAnEmailSignIn covers the reader signed in by email whose address the browser
// still holds: one button subscribes them, with no confirmation mail, and the line under the form
// says so. A comment posted after that offers nothing.
func TestOffer_OneClickForAnEmailSignIn(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	address := offerAddress("oneclick")
	signInEmail(t, page, frame, anonName("oneclick"), address)

	// the line offers the subscription before the reader has one
	replies := frame.Locator(".comment-form-replies").First()
	waitText(t, replies, "Get replies to your comments by Email", "the line does not offer replies by email")

	posted := postCommentMatching(t, frame, "first comment of an email reader", "first comment of an email reader")
	offer := posted.Locator(offerSel)
	waitVisible(t, offer)
	button := offer.Locator(`button[type="submit"]`)
	waitText(t, button, "Notify me at "+address, "the box does not offer the address the reader signed in with")

	resp, err := page.ExpectResponse("**/api/v1/email/subscribe**", func() error { return button.Click() },
		playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "the button asked the server for nothing")
	assert.Equal(t, http.StatusOK, resp.Status())
	waitVisible(t, offer.Locator(`text=You will get replies by email`))

	status, body := pageFetch(t, page, http.MethodGet, baseURL+"/api/v1/email?site=remark", nil)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, address, "the server holds no subscription after the one click")

	// the state takes the place of the offer, with the tick before it
	waitText(t, replies, "Replies to your comments come by email", "the line does not say replies come by email")
	assert.Equal(t, 1, countIn(t, replies.Locator(".comment-form-replies-icon")), "the subscribed line has no tick")

	// a subscribed reader is not asked again, and the box that said so goes with the new comment
	next := postCommentMatching(t, frame, "second comment of an email reader", "second comment of an email reader")
	waitVisible(t, next)
	assert.Zero(t, countIn(t, frame.Locator(offerSel)), "a subscribed reader was offered a subscription")

	// a reload reads the state from the server, the field GET /user carries
	frame = reload(t, page)
	waitText(t, frame.Locator(".comment-form-replies").First(), "Replies to your comments come by email",
		"after a reload the line forgot the subscription")
}

// TestOffer_TypedAddressConfirmedByTheLink covers a reader whose address the browser does not hold:
// the box asks for one, says to check the inbox, and notices the link in the email being opened.
func TestOffer_TypedAddressConfirmedByTheLink(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInEmail(t, page, frame, anonName("typed"), offerAddress("signin"))
	// the browser forgets the sign-in address, as it does for every reader not signed in by email
	_, err := page.FrameLocator("#remark42 iframe").Locator("body").Evaluate(
		`() => localStorage.removeItem('__remarkEmail')`, nil)
	require.NoError(t, err)
	frame = reload(t, page)

	posted := postCommentMatching(t, frame, "a comment before typing an address", "a comment before typing an address")
	offer := posted.Locator(offerSel)
	field := offer.Locator(`input[type="email"]`)
	waitVisible(t, field)

	address := offerAddress("typed")
	require.NoError(t, field.Fill(address))
	require.NoError(t, offer.Locator(`button[type="submit"]`).Click())
	waitVisible(t, offer.Locator(`text=Check your inbox`))
	waitVisible(t, offer.Locator(fmt.Sprintf(`text=%s`, address)))

	link := regexp.MustCompile(regexp.QuoteMeta(baseURL) + `/email/subscribe\.html\?tkn=[A-Za-z0-9._-]+`).
		FindString(mailpitMessage(t, address))
	require.NotEmpty(t, link, "no confirmation link in the message")
	mail := newPage(t)
	_, err = mail.Goto(link)
	require.NoError(t, err)
	require.NoError(t, mail.Locator(`button:text-is("Confirm subscription")`).Click())

	// the box polls for the confirmation, so it gets the time of one poll and the request
	require.NoError(t, offer.Locator(`text=You will get replies by email`).WaitFor(playwright.LocatorWaitForOptions{
		State: playwright.WaitForSelectorStateVisible, Timeout: new(float64(confirmWait)),
	}), "the box did not notice the link in the email being opened")
	waitText(t, frame.Locator(".comment-form-replies").First(), "Replies to your comments come by email",
		"the line did not take the subscription the box noticed")
}

// TestOffer_CloseAndDecline covers the two ways out. The cross closes the box until the reader posts
// again, and the next comment takes it over; "Don't ask again" ends it on this site for this browser,
// across a reload.
func TestOffer_CloseAndDecline(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInEmail(t, page, frame, anonName("decline"), offerAddress("decline"))

	first := postCommentMatching(t, frame, "the first comment", "the first comment")
	waitVisible(t, first.Locator(offerSel))
	require.NoError(t, first.Locator(offerSel+` button[title="Not now"]`).Click())
	waitHidden(t, frame.Locator(offerSel), "the cross left the box in place")

	second := postCommentMatching(t, frame, "the second comment", "the second comment")
	waitVisible(t, second.Locator(offerSel))
	assert.Equal(t, 1, countIn(t, frame.Locator(offerSel)), "more than one box at a time")

	require.NoError(t, second.Locator(offerSel+` button:text-is("Don't ask again")`).Click())
	waitHidden(t, frame.Locator(offerSel), "Don't ask again left the box in place")

	frame = reload(t, page)
	third := postCommentMatching(t, frame, "the third comment", "the third comment")
	waitVisible(t, third)
	assert.Zero(t, countIn(t, frame.Locator(offerSel)), "the box came back after Don't ask again and a reload")
	// the line stays the way in
	waitVisible(t, frame.Locator(`[title="Subscribe by email"]`).First())
}

// TestOffer_NotForAnAnonymousReader covers the reader who cannot subscribe, and the line in a reply
// form, which the form of a new comment alone had before.
func TestOffer_NotForAnAnonymousReader(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("offeranon"))

	posted := postCommentMatching(t, frame, "an anonymous comment", "an anonymous comment")
	waitVisible(t, posted)
	assert.Zero(t, countIn(t, frame.Locator(offerSel)), "an anonymous reader was offered a subscription")

	require.NoError(t, actions(frame, "an anonymous comment").Locator(`button:text-is("Reply")`).Click())
	form := replyForm(t, frame)
	waitText(t, form.Locator(".comment-form-replies"), "Get replies to your comments by Email",
		"the reply form has no line about replies")
	// the feed of the page stays under the form of a new comment
	assert.Zero(t, countIn(t, form.Locator(".comment-form-feed")), "the reply form offers the page's feed")
}

// TestOffer_TurnedOffByTheParameter covers show_subscription_offer: false, which takes the box away
// and leaves the line.
func TestOffer_TurnedOffByTheParameter(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	embedConfig(t, page, map[string]any{"show_subscription_offer": false})
	frame := widget(t, page)
	signInEmail(t, page, frame, anonName("offeroff"), offerAddress("off"))

	posted := postCommentMatching(t, frame, "a comment on a page without the offer", "a comment on a page without the offer")
	waitVisible(t, posted)
	assert.Zero(t, countIn(t, frame.Locator(offerSel)), "show_subscription_offer=false left the box in place")
	waitVisible(t, frame.Locator(`[title="Subscribe by email"]`).First())
}

// TestOffer_TelegramOnly covers a site with Telegram alone: the box offers Telegram and nothing about
// email, subscribes through the bot, and the line then says replies come by Telegram, which the
// widget knows from telegram_subscription in GET /user. On remark42-telegram, serial with the other
// Telegram cases, as they share the bot stub.
func TestOffer_TelegramOnly(t *testing.T) {
	page := newPage(t)
	frame := openURL(t, page, threadURLOn(t, telegramURL))
	readerID := tgReaderID(t)
	tgSignIn(t, page, frame, readerID, "Offer Reader")
	frame = clearTelegramSubscription(t, page)

	posted := postCommentMatching(t, frame, "a comment on a Telegram site", "a comment on a Telegram site")
	offer := posted.Locator(offerSel)
	waitVisible(t, offer.Locator(`text=Get a Telegram message when someone replies?`))
	assert.Zero(t, countIn(t, offer.Locator(`input[type="email"]`)), "a Telegram-only site asked for an address")

	require.NoError(t, offer.Locator(`button:text-is("Get replies in Telegram")`).Click())
	link := offer.Locator(`.telegram a`).First()
	waitVisible(t, link)
	href, err := link.GetAttribute("href")
	require.NoError(t, err)
	tgSendSubscriptionToken(t, telegramStartToken(t, href), readerID, "Offer Reader")
	require.NoError(t, offer.Locator(`button:text-is("Check")`).Click())
	waitVisible(t, offer.Locator(`text=You will get replies in Telegram`))

	replies := frame.Locator(".comment-form-replies").First()
	waitText(t, replies, "Replies to your comments come by Telegram", "the line does not say replies come by Telegram")
	frame = reload(t, page)
	waitText(t, frame.Locator(".comment-form-replies").First(), "Replies to your comments come by Telegram",
		"after a reload the line forgot the Telegram subscription")

	status, body := pageFetch(t, page, http.MethodDelete, telegramURL+"/api/v1/telegram?site=remark", nil)
	assert.Equal(t, http.StatusOK, status, "could not clear the subscription: %s", body)
}

// TestOffer_EmailPanelInAReplyFormLeavesTheDraftUnsent covers the email panel in the line under a
// reply form, which a reply form did not have before. Its Submit button sits inside the comment form,
// and only the panel's own form keeps it from submitting the comment form: made a plain element, the
// panel sends the reply typed above it, as the Telegram Check button once did.
func TestOffer_EmailPanelInAReplyFormLeavesTheDraftUnsent(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInEmail(t, page, frame, anonName("replydraft"), offerAddress("replydraft"))

	parent := postCommentMatching(t, frame, "a comment to reply to", "a comment to reply to")
	require.NoError(t, parent.Locator(offerSel+` button[title="Not now"]`).Click())
	require.NoError(t, actions(frame, "a comment to reply to").Locator(`button:text-is("Reply")`).Click())
	form := replyForm(t, frame)
	draft := "a reply not meant to be sent " + runID
	require.NoError(t, form.Locator("textarea.comment-form-field").Fill(draft))
	posts := countCommentPosts(page)

	require.NoError(t, form.Locator(`[title="Subscribe by email"]`).Click())
	field := form.Locator(`input[placeholder="Email"]`)
	waitVisible(t, field)
	require.NoError(t, field.Fill(offerAddress("replydraft-panel")))
	resp, err := page.ExpectResponse("**/api/v1/email/subscribe**", func() error {
		return form.Locator(`button:text-is("Submit")`).Click()
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "the panel asked the server for nothing")
	require.Equal(t, http.StatusOK, resp.Status())

	assert.Zero(t, posts.Load(), "the reply form's draft was posted")
	// the panel's token field is a textarea inside the form too
	got, err := form.Locator("textarea.comment-form-field").InputValue()
	require.NoError(t, err)
	assert.Equal(t, draft, got, "the reply form lost its draft")
}

// TestOffer_LinkOpenedAfterTheBoxClosed covers a reader who closes the box while it waits for the
// link in the email, and opens the link afterwards: the widget still learns of the subscription, so
// the line says so and the next comment is not offered one again.
func TestOffer_LinkOpenedAfterTheBoxClosed(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInEmail(t, page, frame, anonName("closedwait"), offerAddress("closedwait-signin"))
	_, err := page.FrameLocator("#remark42 iframe").Locator("body").Evaluate(
		`() => localStorage.removeItem('__remarkEmail')`, nil)
	require.NoError(t, err)
	frame = reload(t, page)

	posted := postCommentMatching(t, frame, "a comment before closing the box", "a comment before closing the box")
	offer := posted.Locator(offerSel)
	address := offerAddress("closedwait")
	require.NoError(t, offer.Locator(`input[type="email"]`).Fill(address))
	require.NoError(t, offer.Locator(`button[type="submit"]`).Click())
	waitVisible(t, offer.Locator(`text=Check your inbox`))
	require.NoError(t, offer.Locator(`button[title="Not now"]`).Click())
	waitHidden(t, frame.Locator(offerSel), "the cross left the box in place")

	link := regexp.MustCompile(regexp.QuoteMeta(baseURL) + `/email/subscribe\.html\?tkn=[A-Za-z0-9._-]+`).
		FindString(mailpitMessage(t, address))
	require.NotEmpty(t, link, "no confirmation link in the message")
	mail := newPage(t)
	_, err = mail.Goto(link)
	require.NoError(t, err)
	require.NoError(t, mail.Locator(`button:text-is("Confirm subscription")`).Click())

	replies := frame.Locator(".comment-form-replies").First()
	eventually(t, confirmWait*time.Millisecond, "the widget did not learn of the subscription after the box closed",
		func() bool {
			got, terr := pollText(replies)
			return terr == nil && got == "Replies to your comments come by email"
		})
	next := postCommentMatching(t, frame, "a comment after the link", "a comment after the link")
	waitVisible(t, next)
	assert.Zero(t, countIn(t, frame.Locator(offerSel)), "a subscribed reader was offered a subscription")
}
