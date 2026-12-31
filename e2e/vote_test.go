//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	neturl "net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// score reads the vote counter of the comment carrying the text. The counter is titled Score until
// a comment has votes both ways, and with its controversy from then on
func score(frame playwright.FrameLocator, text string) playwright.Locator {
	return comment(frame, text).Locator(`[title="Score"], [title^="Controversy:"]`).First()
}

// voteScenario posts a comment as one user and returns a second, signed-in user's page and
// its view of that comment. remark42 hides the vote buttons on your own comment, so the
// author and the voter cannot be the same person
func voteScenario(t *testing.T, author, text string) (playwright.Page, playwright.FrameLocator, playwright.Locator) {
	t.Helper()

	authorPage := newPage(t)
	authorFrame := openThread(t, authorPage)
	signInAnon(t, authorPage, authorFrame, author)
	postComment(t, authorFrame, text)

	voter := newPage(t)
	voterFrame := openThread(t, voter)
	signInDev(t, voter, voterFrame)

	target := comment(voterFrame, text)
	waitVisible(t, target)
	return voter, voterFrame, target
}

func TestVote_UpvoteCountsOnce(t *testing.T) {
	t.Parallel()

	text := "vote target " + runID
	voter, voterFrame, target := voteScenario(t, "voteauthor", text)

	// visibility is asserted beside every value read below, and separately from the text: the
	// score is read through innerText, which returns the text of an element that is not rendered
	// at all, so a display:none on the counter would satisfy every text assertion in this file
	// while the reader saw nothing
	waitVisible(t, score(voterFrame, text))

	require.NoError(t, target.Locator(`button[title="Vote up"]`).Click())

	waitText(t, score(voterFrame, text), "1", "score did not reach 1")
	waitVisible(t, score(voterFrame, text))

	// the vote is stored and not only reflected in local state
	voterFrame = reload(t, voter)
	waitText(t, score(voterFrame, text), "1", "score did not survive reload")

	// and the same voter cannot stack a second one. this has to come after the reload: for
	// 200ms after a click the button is disabled by the in-flight loading state, so checking
	// it earlier would pass without the caller's own vote ever coming back from /find
	disabled, err := comment(voterFrame, text).Locator(`button[title="Vote up"]`).IsDisabled()
	require.NoError(t, err)
	assert.True(t, disabled, "an already-cast upvote should not be repeatable")
}

// TestVote_SigningInShowsTheReadersEarlierVote covers #571: a reader who voted from one browser
// signs in from another, and the thread loaded before the sign-in carries the votes of nobody in
// particular. Signing in has to load it again with the reader's own vote and keep that vote, or
// the up button stays enabled for a vote the server refuses as already cast. The assertion runs
// before any reload, because a reload shows the vote either way.
//
// The thread has to stay on screen while it loads again. A preloader in its place shrinks the
// widget for the length of the request, and a reader far down a long thread is left at another
// place on the host page when the list comes back
func TestVote_SigningInShowsTheReadersEarlierVote(t *testing.T) {
	t.Parallel()

	text := "vote before sign-in " + runID
	_, voterFrame, target := voteScenario(t, "signinvoteauthor", text)
	require.NoError(t, target.Locator(`button[title="Vote up"]`).Click())
	eventually(t, waitTimeout, "the first browser's upvote did not register", func() bool {
		v, err := pollText(score(voterFrame, text))
		return err == nil && v == "1"
	})

	// a signed-out reader gets no vote buttons at all, so the second browser loads the thread
	// before signing in and the buttons appear only once it has. If the thread is not loaded
	// again, or the loaded vote is dropped, they appear enabled and stay that way
	other := newPage(t)
	otherFrame := openThread(t, other)
	// a node that stays in the document keeps what was written on it, and one that was taken
	// out and rendered again does not, so the mark tells the two apart after the reload
	waitVisible(t, comment(otherFrame, text))
	_, err := comment(otherFrame, text).Evaluate(`(el) => { el.dataset.keptThroughSignIn = 'yes'; }`, nil)
	require.NoError(t, err)

	signInDev(t, other, otherFrame)
	up := comment(otherFrame, text).Locator(`button[title="Vote up"]`)
	waitVisible(t, up)
	eventually(t, waitTimeout, "after signing in the reader's earlier upvote did not show", func() bool {
		d, derr := up.IsDisabled()
		return derr == nil && d
	})

	mark, err := comment(otherFrame, text).GetAttribute("data-kept-through-sign-in")
	require.NoError(t, err)
	assert.Equal(t, "yes", mark, "the thread was taken off screen while it loaded again after signing in")
}

// TestVote_FailureShowsAnErrorAndRestoresTheScore drives the catch branch in comment-votes.tsx.
// The score is optimistic, so a failed request has to put it back instead of leaving the
// reader believing a vote landed.
func TestVote_FailureShowsAnErrorAndRestoresTheScore(t *testing.T) {
	t.Parallel()

	text := "vote failure " + runID
	voter, voterFrame, target := voteScenario(t, "votefailauthor", text)

	// hold the response open. answering instantly would let the test pass with the optimistic
	// increment removed altogether, since the score would simply never leave 0
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	// on any failure below the handler would otherwise sit on <-release for the rest of the
	// process, with the intercepted request never answered
	defer unblock()
	require.NoError(t, voter.Route("**/api/v1/vote/**", func(route playwright.Route) {
		<-release
		// 409 and not 500: the widget maps a handful of statuses to copy of their own and
		// everything else to a generic "something went wrong", which is also what it shows when
		// error handling fails altogether. asserting a distinct string is what makes this
		// assertion mean anything. code 0 is the backend's ErrInternal, which leaves the status
		// to pick the copy; TestVote_RejectionShowsTheBackendsReason covers a code that does not
		fulfillJSON(t, route, http.StatusConflict, `{"code":0,"details":"vote rejected","error":"failed"}`)
	}))

	require.NoError(t, target.Locator(`button[title="Vote up"]`).Click())

	// while the request is in flight the widget shows the vote as though it had landed
	waitText(t, score(voterFrame, text), "1", "the score was never incremented optimistically")

	unblock()

	// the widget shows its own copy for the status, not the raw body
	waitVisible(t, target.Locator("text=This action cannot be completed right now."))

	waitText(t, score(voterFrame, text), "0", "the optimistic score was not rolled back")
}

// TestVote_RejectionShowsTheBackendsReason covers the code the backend puts in an error body. A
// reader who has voted in another tab still has the buttons enabled in this one, and the backend
// answers the second vote with 400 and ErrVoteDbl, which the widget used to show as the generic
// "something went wrong". The response is the backend's own for that case; a real second vote
// needs a second signed-in tab of the same reader, which is a sign-in flow and not what this covers
func TestVote_RejectionShowsTheBackendsReason(t *testing.T) {
	t.Parallel()

	text := "vote rejected " + runID
	voter, voterFrame, target := voteScenario(t, "voterejectauthor", text)

	require.NoError(t, voter.Route("**/api/v1/vote/**", func(route playwright.Route) {
		fulfillJSON(t, route, http.StatusBadRequest,
			`{"code":14,"details":"can't vote for comment","error":"user dev_user already voted"}`)
	}))

	require.NoError(t, target.Locator(`button[title="Vote up"]`).Click())

	waitVisible(t, target.Locator("text=You have already voted for the comment."))
	waitText(t, score(voterFrame, text), "0", "the optimistic score was not rolled back")
}

// TestVote_AnonymousVoterCounts covers ANON_VOTE, which the default configuration refuses:
// rest_private.go turns a vote down when the user id carries the anonymous prefix unless the
// setting is on, and it is only meaningful alongside VOTES_IP, which is what scopes it. Its own
// instance, since both are server flags. The vote and the author are separate anonymous users
// because remark42 hides the buttons on your own comment either way
func TestVote_AnonymousVoterCounts(t *testing.T) {
	t.Parallel()

	thread := threadURLOn(t, anonVoteURL)
	text := "anon vote target " + runID

	author := newPage(t)
	authorFrame := openURL(t, author, thread)
	signInAnon(t, author, authorFrame, "anonvoteauthor")
	postComment(t, authorFrame, text)

	voter := newPage(t)
	voterFrame := openURL(t, voter, thread)
	signInAnon(t, voter, voterFrame, "anonvoter")

	target := comment(voterFrame, text)
	waitVisible(t, target)
	require.NoError(t, target.Locator(`button[title="Vote up"]`).Click())

	waitText(t, score(voterFrame, text), "1", "the anonymous vote did not register")

	// stored, not merely reflected in the optimistic state the click set, which is the half a
	// refused vote would still satisfy
	voterFrame = reload(t, voter)
	waitText(t, score(voterFrame, text), "1", "the anonymous vote did not survive a reload")
}

// TestVote_OwnCommentCannotBeVotedOn covers the rule every other vote case has to work around:
// remark42 does not offer the buttons on your own comment, and the backend refuses the vote even
// when the buttons are put back. Both halves, since the widget hiding them is only politeness
func TestVote_OwnCommentCannotBeVotedOn(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("selfvoter"))

	text := "own comment " + runID
	posted := postCommentMatching(t, frame, text, text)

	buttons, err := posted.Locator(`button[title="Vote up"]`).Count()
	require.NoError(t, err)
	assert.Zero(t, buttons, "the widget offered a vote on the reader's own comment")

	id, err := posted.GetAttribute("id")
	require.NoError(t, err)
	commentID := strings.TrimPrefix(id, "remark42__comment-")

	// and the backend refuses it, which is what makes the absence above a courtesy and not the
	// rule itself
	vote := fmt.Sprintf("%s/api/v1/vote/%s?site=remark&url=%s&vote=1",
		baseURL, commentID, neturl.QueryEscape(threadURL(t)))
	status, body := pageFetch(t, page, "PUT", vote, nil)
	assert.GreaterOrEqual(t, status, http.StatusBadRequest,
		"the backend allowed a vote on the voter's own comment: %d %s", status, body)
}

// TestVote_DownvoteAndCorrection covers the other direction and the correction #728 asked for: a
// reader who changes their mind has to be able to, and the score has to end where the second vote
// leaves it. Nothing covered downvoting at all
func TestVote_DownvoteAndCorrection(t *testing.T) {
	t.Parallel()

	text := "downvote target " + runID
	voter, voterFrame, target := voteScenario(t, "downvoteauthor", text)

	require.NoError(t, target.Locator(`button[title="Vote down"]`).Click())
	// Asserting that the button is disabled once the vote is cast looks like it belongs here and
	// does not: it holds with the isDownvoted guard removed, both straight after the click, where
	// the in-flight guard disables the button anyway, and after the score settles. Nothing in the
	// browser separates the two, so the assertion would pass against a widget that had lost the
	// rule. comment-votes.spec.tsx keeps it.
	waitText(t, score(voterFrame, text), "-1", "the downvote did not register")
	// a negative score is styled differently from a positive one, so it is asserted visible on
	// its own and not inferred from the positive case
	waitVisible(t, score(voterFrame, text))

	// and it is the server's, not the optimistic state the click set
	voterFrame = reload(t, voter)
	waitText(t, score(voterFrame, text), "-1", "the downvote did not survive a reload")

	// then the reader changes their mind, which is what #728 asked for and #729 fixed: the
	// opposite vote has to be accepted and not refused as a repeat. It takes the vote back
	// instead of flipping it, so the score returns to zero and does not become +1. Asserted
	// after a reload as well, since a correction the server never recorded leaves the reader
	// looking at a number nobody else sees
	require.NoError(t, comment(voterFrame, text).Locator(`button[title="Vote up"]`).Click())
	waitText(t, score(voterFrame, text), "0", "the opposite vote did not take the downvote back")

	voterFrame = reload(t, voter)
	waitText(t, score(voterFrame, text), "0", "the correction did not survive a reload")
}

func TestVote_AnOldPageShowsTheVoteTheServerHas(t *testing.T) {
	t.Parallel()

	text := "voted in two tabs " + runID
	voter, voterFrame, target := voteScenario(t, "twotabsauthor", text)
	old, err := voter.Context().NewPage()
	require.NoError(t, err)
	oldFrame := openThread(t, old)
	waitVisible(t, comment(oldFrame, text))

	// the widget draws a vote before the server has it, so the answers order the two votes
	vote := func(page playwright.Page, button playwright.Locator) {
		resp, voteErr := page.ExpectResponse("**/api/v1/vote/**", func() error { return button.Click() },
			playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
		require.NoError(t, voteErr, "the vote was never sent")
		require.Equal(t, http.StatusOK, resp.Status(), "the server refused the vote")
	}
	vote(voter, target.Locator(`button[title="Vote up"]`))
	waitText(t, score(voterFrame, text), "1", "the upvote did not register")
	vote(old, comment(oldFrame, text).Locator(`button[title="Vote down"]`))
	waitText(t, score(oldFrame, text), "0", "the opposite vote did not take the upvote back")
	// the arrows stay disabled until the vote has settled
	for _, title := range []string{"Vote up", "Vote down"} {
		waitVisible(t, comment(oldFrame, text).Locator(`button[title="`+title+`"]:not([aria-disabled="true"])`))
	}
	marked, err := comment(oldFrame, text).Locator(".comment-votes-up_active, .comment-votes-down_active").Count()
	require.NoError(t, err)
	assert.Zero(t, marked, "a vote is marked that the server does not have")
}

// v1.19.0 answers a vote without the vote, and can serve the API to a newer widget while instances are updated
func TestVote_AnAnswerWithoutTheVote(t *testing.T) {
	t.Parallel()

	text := "voted on an older server " + runID
	voter, voterFrame, target := voteScenario(t, "olderserver", text)
	var stripped atomic.Int32
	require.NoError(t, voter.Route("**/api/v1/vote/**", func(route playwright.Route) {
		resp, err := route.Fetch(playwright.RouteFetchOptions{
			URL: new(strings.Replace(route.Request().URL(), baseURL, probeURL, 1)),
		})
		if err != nil {
			_ = route.Abort()
			return
		}
		var answer map[string]any
		if resp.JSON(&answer) == nil && answer["vote"] != nil {
			delete(answer, "vote")
			stripped.Add(1)
		}
		body, _ := json.Marshal(answer)
		_ = route.Fulfill(playwright.RouteFulfillOptions{Response: resp, Body: string(body)})
	}))

	require.NoError(t, target.Locator(`button[title="Vote up"]`).Click())
	waitVisible(t, target.Locator(".comment-votes-up_active"))
	require.NoError(t, target.Locator(`button[title="Vote down"]:not([aria-disabled="true"])`).Click())
	waitText(t, score(voterFrame, text), "0", "the opposite vote did not take the upvote back")
	waitVisible(t, target.Locator(`button[title="Vote up"]:not([aria-disabled="true"])`))
	waitHidden(t, target.Locator(".comment-votes-up_active, .comment-votes-down_active"), "a vote is marked after it was taken back")
	assert.EqualValues(t, 2, stripped.Load(), "the answers have to lose their vote")
}

// TestVote_WithoutTheXSRFHeaderIsRefused pins the mechanism that decides how the widget can be
// rendered at all. go-pkgz/auth rejects a cookie-borne token whose X-XSRF-TOKEN header does not
// match the jti in it, with no exemption by method, which is why a document navigation, an iframe
// src among them, is always anonymous and why the widget hydrates its user over XHR. Anyone
// designing around that needs it pinned, since nothing else here would notice the check going
func TestVote_WithoutTheXSRFHeaderIsRefused(t *testing.T) {
	t.Parallel()

	text := "xsrf vote " + runID
	voter, voterFrame, target := voteScenario(t, "xsrfauthor", text)

	// strip the header the widget attaches to every call, and let the rest of the request go as
	// it was: same cookie, same body, same origin
	require.NoError(t, voter.Route("**/api/v1/vote/**", func(route playwright.Route) {
		headers := route.Request().Headers()
		delete(headers, "x-xsrf-token")
		if err := route.Fallback(playwright.RouteFallbackOptions{Headers: headers}); err != nil {
			t.Errorf("forward vote without XSRF header: %v", err)
		}
	}))

	resp, err := voter.ExpectResponse("**/api/v1/vote/**", func() error {
		return target.Locator(`button[title="Vote up"]`).Click()
	}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
	require.NoError(t, err, "the vote was never sent")
	assert.GreaterOrEqual(t, resp.Status(), http.StatusBadRequest,
		"a vote without the XSRF header was accepted, so the check that forces anonymous-first "+
			"rendering is no longer there")

	// and the reader is not left believing it landed
	waitText(t, score(voterFrame, text), "0", "the optimistic score was not rolled back")
}

// TestVote_BothButtonsAreDisabledWhileTheVoteIsInFlight covers the window between the click and the
// server's answer, which nothing else in this suite observes: the other vote cases answer at once,
// so they pass whether or not the widget guards against a second vote landing on top of the first.
//
// Both buttons are asserted, not just the one clicked. Leaving the opposite one live is the more
// interesting defect, since a reader who changes their mind mid-request sends a correction against
// a score the server has not settled yet.
func TestVote_BothButtonsAreDisabledWhileTheVoteIsInFlight(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, title string }{
		{"upvote", "Vote up"},
		{"downvote", "Vote down"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := "vote inflight " + tc.name + " " + runID
			voter, _, target := voteScenario(t, "voteinflight"+tc.name, text)

			// held open so the in-flight state can be read; an instant answer leaves nothing to see
			release := make(chan struct{})
			// buffered, so the handler never blocks on a test that has already given up
			continued := make(chan error, 1)
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()

			require.NoError(t, voter.Route("**/api/v1/vote/**", func(route playwright.Route) {
				<-release
				continued <- route.Continue()
			}))

			require.NoError(t, target.Locator(`button[title="`+tc.title+`"]`).Click())

			for _, title := range []string{"Vote up", "Vote down"} {
				eventually(t, waitTimeout, title+" stayed live while a vote was in flight", func() bool {
					disabled, err := target.Locator(`button[title="` + title + `"]`).IsDisabled()
					return err == nil && disabled
				})
			}

			unblock()
			// Click returns while the request is still held, so cleanup can close the context
			// with the handler inside Continue. Waiting on the call itself is what settles that;
			// every state the widget shows is already true before the release, the optimistic
			// score included, so none of them can stand in for it
			select {
			case err := <-continued:
				require.NoError(t, err, "the held vote request could not be released")
			case <-time.After(waitTimeout):
				t.Fatal("the held vote request was never released")
			}
		})
	}
}

// TestVote_ArrowsAreDrawn covers the arrow icons, which no other case looks at: an svg element
// made outside the SVG namespace is laid out as an unknown element and draws nothing, while every
// click in the other vote cases still lands on the button around it. It also checks that neither
// arrow carries a class named undefined
func TestVote_ArrowsAreDrawn(t *testing.T) {
	t.Parallel()

	text := "vote arrows " + runID
	_, _, target := voteScenario(t, "votearrows", text)

	for _, title := range []string{"Vote up", "Vote down"} {
		button := target.Locator(`button[title="` + title + `"]`)
		waitVisible(t, button)
		got, err := button.Locator("svg").Evaluate(`svg => {
			const box = svg.getBoundingClientRect();
			const drawn = svg.querySelector('path').getBBox();
			const named = !(svg.getAttribute('class') ?? '').split(' ').includes('undefined');
			return svg.namespaceURI + ' ' + (box.width === 14 && box.height === 14) + ' ' + (drawn.width > 0 && drawn.height > 0) + ' ' + named;
		}`, nil)
		require.NoError(t, err, title)
		assert.Equal(t, "http://www.w3.org/2000/svg true true true", got,
			"%s: namespace, a 14px box, a path with an area, no class named undefined", title)
	}
}

// tallWindow is a window tall enough for a short thread to be in view whole
const tallWindow = 2400

// anonVoteLoopback is the instance that takes anonymous votes, at the address every engine reaches:
// only Chromium resolves the instances' names
func anonVoteLoopback() string {
	return "http://" + parseServices(anonVoteURL)[0].loopback()
}

// TestVote_ScoreThresholdsDimAndCollapseAComment covers LOW_SCORE and CRITICAL_SCORE, which decide
// how a reader sees a comment others voted down: one below the low score is dimmed, and one at the
// critical score or under it comes collapsed, its text and its replies put away until the reader
// opens it. No instance runs with thresholds one vote can reach, so each page is served the
// instance's config with one threshold moved next to a comment at -1. The comment beside it, at
// zero, is the control: without it a page that dimmed or collapsed everything would pass.
//
// It runs in every engine, since the dimming is the stylesheet's and the collapse the widget's
func TestVote_ScoreThresholdsDimAndCollapseAComment(t *testing.T) {
	t.Parallel()

	instance := anonVoteLoopback()
	thread := threadURLOn(t, instance)
	low := "voted down " + runID
	level := "left at zero " + runID
	reply := "under the one voted down " + runID

	author := newPage(t)
	authorFrame := openURL(t, author, thread)
	signInAnon(t, author, authorFrame, anonName("scoreauthor"))
	postComment(t, authorFrame, level)
	postComment(t, authorFrame, low)
	require.NoError(t, actions(authorFrame, low).Locator(`button:has-text("Reply")`).Click())
	submitForm(t, replyForm(t, authorFrame), reply)
	waitVisible(t, comment(authorFrame, reply))
	// by id from here on: a collapsed comment shows no text to find it by
	lowID, err := comment(authorFrame, low).First().GetAttribute("id")
	require.NoError(t, err)
	levelID, err := comment(authorFrame, level).GetAttribute("id")
	require.NoError(t, err)
	require.NotEmpty(t, lowID)
	require.NotEmpty(t, levelID)

	voter := newPage(t)
	voterFrame := openURL(t, voter, thread)
	signInAnon(t, voter, voterFrame, anonName("scorevoter"))
	require.NoError(t, voterFrame.Locator("#"+lowID).Locator(`button[title="Vote down"]`).Click())
	waitText(t, voterFrame.Locator("#"+lowID).Locator(`[title="Score"]`).First(), "-1", "the downvote did not register")
	voterFrame = reload(t, voter)
	waitText(t, voterFrame.Locator("#"+lowID).Locator(`[title="Score"]`).First(), "-1", "the downvote was not stored")

	// the least opacity between a comment's text and the comment itself: the dimming is on a part
	// of the comment, comment-body, so it is read as the reader sees it, whichever part dims
	const opacityJS = `el => {
		const text = el.querySelector('.raw-content');
		if (!text) return -1;
		let least = 1;
		for (let node = text; node && node !== el.parentElement; node = node.parentElement) {
			least = Math.min(least, parseFloat(getComputedStyle(node).opacity));
		}
		return least;
	}`
	opacity := func(frame playwright.FrameLocator, id string) float64 {
		got, evalErr := frame.Locator("#"+id).Evaluate(opacityJS, nil, playwright.LocatorEvaluateOptions{
			Timeout: new(float64(pollTimeout.Milliseconds())),
		})
		if evalErr != nil {
			return -1
		}
		switch v := got.(type) {
		case float64:
			return v
		case int:
			return float64(v)
		}
		return -1
	}
	toggleSel := func(id string) string {
		return fmt.Sprintf(`[role="listitem"]:has(> article#%s) > button[aria-expanded]`, id)
	}

	t.Run("low score", func(t *testing.T) {
		forEachEngine(t, func(t *testing.T, page playwright.Page) {
			stubSignedOut(t, page)
			require.NoError(t, page.SetViewportSize(1280, tallWindow))
			rewritten := configWith(t, page, instance, instance, map[string]any{"low_score": 0, "critical_score": -10})
			frame := openURL(t, page, thread)
			require.True(t, rewritten.Load(), "the widget loaded without asking for the config this case changes")
			waitVisible(t, frame.Locator("#"+lowID).Locator(".raw-content"))
			waitVisible(t, frame.Locator("#"+levelID).Locator(".raw-content"))

			// the opacity eases in, so the settled value is waited for
			eventually(t, waitTimeout, "the comment under the low score was not dimmed", func() bool {
				return opacity(frame, lowID) == 0.35
			})
			eventually(t, waitTimeout, "a comment at the low score itself was dimmed", func() bool {
				return opacity(frame, levelID) == 1
			})
			// dimmed, and still whole: the thread stays open with the reply under it
			expanded, aerr := pollAttr(frame.Locator(toggleSel(lowID)), "aria-expanded")
			require.NoError(t, aerr)
			assert.Equal(t, "true", expanded, "a comment over the critical score came collapsed")
			waitVisible(t, comment(frame, reply))
		})
	})

	t.Run("critical score", func(t *testing.T) {
		forEachEngine(t, func(t *testing.T, page playwright.Page) {
			stubSignedOut(t, page)
			require.NoError(t, page.SetViewportSize(1280, tallWindow))
			rewritten := configWith(t, page, instance, instance, map[string]any{"low_score": -5, "critical_score": -1})
			frame := openURL(t, page, thread)
			require.True(t, rewritten.Load(), "the widget loaded without asking for the config this case changes")
			waitVisible(t, frame.Locator("#"+levelID).Locator(".raw-content"))

			toggle := frame.Locator(toggleSel(lowID))
			eventually(t, waitTimeout, "the comment at the critical score did not come collapsed", func() bool {
				v, aerr := pollAttr(toggle, "aria-expanded")
				return aerr == nil && v == "false"
			})
			// counted, not found by text: the two comments are there and the reply is not drawn
			assert.Equal(t, 2, articleCount(t, frame), "a collapsed thread drew its replies")
			n, cerr := frame.Locator("#" + lowID).Locator(".raw-content").Count()
			require.NoError(t, cerr)
			assert.Zero(t, n, "a collapsed comment showed its text")
			// whole, and with nothing under it, so it has no control that folds it: only a folded
			// comment with no replies has one, to be opened with
			folds, cerr := frame.Locator(toggleSel(levelID)).Count()
			require.NoError(t, cerr)
			assert.Zero(t, folds, "a comment over the critical score came collapsed")

			// put away, not gone: the reader opens it and gets the text and the reply
			require.NoError(t, toggle.Click())
			waitText(t, frame.Locator("#"+lowID).Locator(".raw-content"), low, "opening the collapsed comment did not show its text")
			waitVisible(t, comment(frame, reply))

			// the same comment at -1 is over this page's low score of -5, so it is not dimmed: the
			// dimming follows the setting, not a fixed zero. The pointer is moved off the widget
			// first, since a dimmed comment under the pointer shows in full
			require.NoError(t, page.Mouse().Move(0, 0))
			eventually(t, waitTimeout, "a comment over the low score was dimmed", func() bool {
				return opacity(frame, lowID) == 1
			})
		})
	})
}

// TestVote_PositiveScoreKeepsTheDownvoteAboveZero covers POSITIVE_SCORE, under which no vote takes a
// score below zero. The server refuses a downvote on a comment at zero or under it, so the widget
// offers none there; above zero the downvote stays, which is also how a reader takes an upvote
// back, and pressing it lowers the score. The widget used to take the downvote away at every score
// from zero up, which left it nowhere.
//
// The page first loads with the instance's own config, where a comment at zero offers both votes,
// and then with the setting on; no instance runs with it. It runs in every engine, each with a
// comment of its own at +1, since the press takes that one down to zero
func TestVote_PositiveScoreKeepsTheDownvoteAboveZero(t *testing.T) {
	t.Parallel()

	instance := anonVoteLoopback()
	thread := threadURLOn(t, instance)
	zero := "left at zero under positive only " + runID

	author := newPage(t)
	authorFrame := openURL(t, author, thread)
	signInAnon(t, author, authorFrame, anonName("positiveauthor"))
	postComment(t, authorFrame, zero)

	// both buttons in one read, so a change between two reads cannot pass for a state
	buttons := func(frame playwright.FrameLocator, text string) string {
		got, err := comment(frame, text).Evaluate(`el => {
			const up = el.querySelector('button[title="Vote up"]');
			const down = el.querySelector('button[title="Vote down"]');
			if (!up || !down) return 'missing';
			const off = (b) => b.getAttribute('aria-disabled') === 'true';
			return (off(down) ? 'no down' : 'down') + ', ' + (off(up) ? 'no up' : 'up');
		}`, nil, playwright.LocatorEvaluateOptions{Timeout: new(float64(pollTimeout.Milliseconds()))})
		if err != nil {
			return "unread"
		}
		state, _ := got.(string)
		return state
	}
	// a vote the server has answered, so the reload after it reads the stored score
	vote := func(t *testing.T, page playwright.Page, frame playwright.FrameLocator, text, button string) {
		t.Helper()
		resp, err := page.ExpectResponse(regexp.MustCompile(`/api/v1/vote/`), func() error {
			return comment(frame, text).Locator(`button[title="` + button + `"]`).Click()
		}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
		require.NoError(t, err, "%s made no request", button)
		require.Equal(t, http.StatusOK, resp.Status(), "the server refused %s", button)
	}

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		engine := page.Context().Browser().BrowserType().Name()
		liked := "upvoted once for " + engine + " " + runID
		postComment(t, authorFrame, liked)
		liker := newPage(t)
		likerFrame := openURL(t, liker, thread)
		signInAnon(t, liker, likerFrame, anonName("positiveliker"+engine))
		waitVisible(t, comment(likerFrame, liked))
		vote(t, liker, likerFrame, liked, "Vote up")

		// the thread gains a comment for every engine, and the one at zero ends under them
		require.NoError(t, page.SetViewportSize(1280, tallWindow))
		frame := openURL(t, page, thread)
		signInAnon(t, page, frame, anonName("positivevoter"+engine))
		waitVisible(t, comment(frame, zero))
		waitText(t, score(frame, zero), "0", "the comment is not at zero, where the setting tells")
		eventually(t, waitTimeout, "the instance's own config offered no downvote at zero, so the setting would not tell", func() bool {
			return buttons(frame, zero) == "down, up"
		})

		rewritten := configWith(t, page, instance, instance, map[string]any{"positive_score": true})
		frame = reload(t, page)
		require.True(t, rewritten.Load(), "the widget loaded again without asking for the config this case changes")
		waitVisible(t, comment(frame, zero))
		waitVisible(t, comment(frame, liked))
		eventually(t, waitTimeout, "a comment at zero kept its downvote under a positive-only score", func() bool {
			return buttons(frame, zero) == "no down, up"
		})
		waitText(t, score(frame, liked), "1", "the upvoted comment is not at one")
		eventually(t, waitTimeout, "a comment above zero lost its downvote under a positive-only score", func() bool {
			return buttons(frame, liked) == "down, up"
		})

		vote(t, page, frame, liked, "Vote down")
		waitText(t, score(frame, liked), "0", "the downvote above zero did not lower the score")
		frame = reload(t, page)
		waitText(t, score(frame, liked), "0", "the downvote above zero was not stored")
	})
}
