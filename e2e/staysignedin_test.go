//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The email and anonymous forms carry a "Stay signed in on this device" checkbox, clear whenever
// the form appears. Left clear, the sign-in asks for session cookies; ticked, it keeps the
// lifetime the site configured, which the stack leaves at the default of AUTH_TTL_COOKIE

// cookieTTL is the default of AUTH_TTL_COOKIE, which compose-e2e-test.yml does not set
const cookieTTL = 200 * time.Hour

// stayBox is the checkbox, found by its role and its label as a screen reader finds it
func stayBox(frame playwright.FrameLocator) playwright.Locator {
	return frame.GetByRole(*playwright.AriaRoleCheckbox,
		playwright.FrameLocatorGetByRoleOptions{Name: "Stay signed in on this device", Exact: new(true)})
}

func assertStayChecked(t *testing.T, frame playwright.FrameLocator, want bool, msgAndArgs ...any) {
	t.Helper()
	box := stayBox(frame)
	waitVisible(t, box)
	checked, err := box.IsChecked()
	require.NoError(t, err)
	assert.Equal(t, want, checked, msgAndArgs...)
}

// openForm opens the dropdown on the tab of the given form provider and sets the checkbox there
func openForm(t *testing.T, frame playwright.FrameLocator, provider string, stay bool) {
	t.Helper()
	require.NoError(t, frame.Locator(".auth-button").Click())
	waitVisible(t, frame.Locator(".auth-dropdown"))
	require.NoError(t, frame.Locator(fmt.Sprintf(`label[for="form-provider-%s"]`, provider)).Click())
	assertStayChecked(t, frame, false, "the checkbox was ticked before the reader ticked it")
	require.NoError(t, stayBox(frame).SetChecked(stay))
}

// requestEmailStaying is requestSignInEmail with the checkbox set first. It returns the message
func requestEmailStaying(t *testing.T, frame playwright.FrameLocator, username, address string, stay bool) string {
	t.Helper()
	pauseForAuthLimit()
	openForm(t, frame, "email", stay)
	require.NoError(t, frame.Locator(".auth-input-username").Fill(username))
	require.NoError(t, frame.Locator(".auth-input-email").Fill(address))
	require.NoError(t, frame.Locator(".auth-submit").Click())
	waitVisible(t, frame.Locator(".auth-token-textarea"))
	n, err := stayBox(frame).Count()
	require.NoError(t, err)
	assert.Zero(t, n, "the token step offers the choice the code was already mailed with")
	return mailpitMessage(t, address)
}

// assertCookieLifetime checks the session pair the browser holds for the instance: session cookies
// unless the reader stayed signed in, and the configured lifetime from now if they did
func assertCookieLifetime(t *testing.T, page playwright.Page, base string, stay bool) {
	t.Helper()
	cookies, err := page.Context().Cookies(base)
	require.NoError(t, err)
	for _, name := range []string{"JWT", "XSRF-TOKEN"} {
		var found *playwright.Cookie
		for i := range cookies {
			if cookies[i].Name == name {
				found = &cookies[i]
			}
		}
		require.NotNil(t, found, "no %s cookie for %s: %v", name, base, cookieNames(cookies))
		if !stay {
			assert.InDelta(t, -1, found.Expires, 0, "%s outlives the browser session though the reader did not stay signed in", name)
			continue
		}
		want := float64(time.Now().Add(cookieTTL).Unix())
		assert.InDelta(t, want, found.Expires, 120, "%s does not last the configured %v though the reader stayed signed in", name, cookieTTL)
	}
}

// TestAuth_StaySignedInSetsTheCookieLifetime signs in each way the checkbox reaches, with it clear
// and ticked: the anonymous form, the token pasted from the email, and the link in the email,
// which keeps the choice of the form that asked for it
func TestAuth_StaySignedInSetsTheCookieLifetime(t *testing.T) {
	t.Parallel()

	for _, stay := range []bool{false, true} {
		choice := map[bool]string{false: "clear", true: "ticked"}[stay]

		t.Run("anonymous "+choice, func(t *testing.T) {
			t.Parallel()
			page := newPage(t)
			frame := openThread(t, page)

			pauseForAuthLimit()
			openForm(t, frame, "anonymous", stay)
			require.NoError(t, frame.Locator(".auth-input-username").Fill("stay-anon"))
			require.NoError(t, frame.Locator(".auth-submit").Click())
			assertSignedIn(t, page, frame)
			assertCookieLifetime(t, page, baseURL, stay)
		})

		t.Run("pasted token "+choice, func(t *testing.T) {
			t.Parallel()
			page := newPage(t)
			frame := openThread(t, page)

			address := fmt.Sprintf("stay-token-%s-%s-%d@example.com", choice, runID, os.Getpid())
			token := verificationToken(t, requestEmailStaying(t, frame, "stay-token", address, stay))
			require.NoError(t, frame.Locator(".auth-token-textarea").Fill(token))
			assertSignedIn(t, page, frame)
			assertCookieLifetime(t, page, baseURL, stay)
		})

		t.Run("link in the email "+choice, func(t *testing.T) {
			t.Parallel()
			page := newPage(t)
			frame := openThread(t, page)

			address := fmt.Sprintf("stay-link-%s-%s-%d@example.com", choice, runID, os.Getpid())
			link := signInLink(t, requestEmailStaying(t, frame, "stay-link", address, stay), baseURL)
			pressSignIn(t, openAsMailClient(t, page.Context(), link))
			waitVisible(t, frame.Locator(`[title="Sign out"]`))
			assertCookieLifetime(t, page, baseURL, stay)
		})
	}

	// closing the dropdown clears the checkbox, and the token step, which the toggle closes and
	// opens again, still signs in for as long as the reader chose when the code was mailed
	t.Run("pasted token after the dropdown closed and opened", func(t *testing.T) {
		t.Parallel()
		page := newPage(t)
		frame := openThread(t, page)

		address := fmt.Sprintf("stay-reopen-%s-%d@example.com", runID, os.Getpid())
		token := verificationToken(t, requestEmailStaying(t, frame, "stay-reopen", address, true))
		require.NoError(t, frame.Locator(".auth-button").Click())
		waitHidden(t, frame.Locator(".auth-dropdown"), "the toggle did not close the dropdown")
		require.NoError(t, frame.Locator(".auth-button").Click())
		waitVisible(t, frame.Locator(".auth-token-textarea"))
		require.NoError(t, frame.Locator(".auth-token-textarea").Fill(token))
		assertSignedIn(t, page, frame)
		assertCookieLifetime(t, page, baseURL, true)
	})

	// the token from an email signs in as that email was asked for, also after the reader went back
	// and asked for another one with the other choice: the server keeps the choice in the token, and
	// the link in the same email follows it as well
	t.Run("pasted token from an earlier email", func(t *testing.T) {
		t.Parallel()
		page := newPage(t)
		frame := openThread(t, page)

		address := fmt.Sprintf("stay-earlier-%s-%d@example.com", runID, os.Getpid())
		first := verificationToken(t, requestEmailStaying(t, frame, "stay-earlier", address, false))
		require.NoError(t, frame.Locator(".auth-back-button").Click())
		require.NoError(t, stayBox(frame).Check())
		pauseForAuthLimit()
		require.NoError(t, frame.Locator(".auth-submit").Click())
		waitVisible(t, frame.Locator(".auth-token-textarea"))
		require.NoError(t, frame.Locator(".auth-token-textarea").Fill(first))
		assertSignedIn(t, page, frame)
		assertCookieLifetime(t, page, baseURL, false)
	})

	// the instance renews its token every 15 seconds, and the renewed cookies have to stay
	// session cookies, or the choice would last only until the first renewal
	t.Run("session cookies after the token is renewed", func(t *testing.T) {
		t.Parallel()
		page := newPage(t)
		frame := openURL(t, page, threadURLOn(t, jwtHeaderURL))

		pauseForAuthLimit()
		require.NoError(t, frame.Locator(".auth-button").Click())
		waitVisible(t, frame.Locator(".auth-dropdown"))
		assertStayChecked(t, frame, false, "the checkbox was ticked before the reader ticked it")
		require.NoError(t, frame.Locator(".auth-input-username").Fill("stay-renewed"))
		require.NoError(t, frame.Locator(".auth-submit").Click())
		assertSignedIn(t, page, frame)
		assertCookieLifetime(t, page, jwtHeaderURL, false)
		before := cookieValue(t, page, jwtHeaderURL, "JWT")
		require.NotEmpty(t, before)

		// past the token's own expiry, counted from now, when it has been issued already, then a
		// fresh page load, whose requests carry only the cookie
		waitUntil(time.Now().Add(tokenLifetime(t, before) + time.Second))
		frame = openURL(t, page, threadURLOn(t, jwtHeaderURL))
		waitVisible(t, frame.Locator(`[title="Sign out"]`))
		eventually(t, waitTimeout, "the token was never renewed", func() bool {
			return cookieValue(t, page, jwtHeaderURL, "JWT") != before
		})
		assertCookieLifetime(t, page, jwtHeaderURL, false)
	})
}

func cookieValue(t *testing.T, page playwright.Page, base, name string) string {
	t.Helper()
	cookies, err := page.Context().Cookies(base)
	require.NoError(t, err)
	for _, c := range cookies {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

// TestAuth_StaySignedInStartsClear covers where the checkbox is and when it clears: on both forms
// above Confirm, cleared by a change of tab and by every way of closing the dropdown, and absent
// where no form is offered
func TestAuth_StaySignedInStartsClear(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)

	require.NoError(t, frame.Locator(".auth-button").Click())
	waitVisible(t, frame.Locator(".auth-dropdown"))
	for _, provider := range []string{"email", "anonymous"} {
		require.NoError(t, frame.Locator(fmt.Sprintf(`label[for="form-provider-%s"]`, provider)).Click())
		assertStayChecked(t, frame, false, "the checkbox starts ticked on the %s tab", provider)
		// directly above Confirm
		next, err := frame.Locator(".auth-stay + .auth-submit").Count()
		require.NoError(t, err)
		assert.Equal(t, 1, next, "the checkbox is not right above Confirm on the %s tab", provider)
	}

	// the label ticks it, as a reader clicking the words expects
	require.NoError(t, frame.Locator(".auth-stay").Click())
	assertStayChecked(t, frame, true, "clicking the label did not tick the checkbox")
	require.NoError(t, frame.Locator(`label[for="form-provider-email"]`).Click())
	assertStayChecked(t, frame, false, "the checkbox stayed ticked on another tab")

	require.NoError(t, stayBox(frame).Check())
	require.NoError(t, frame.Locator(".auth-button").Click())
	waitHidden(t, frame.Locator(".auth-dropdown"), "the toggle did not close the dropdown")
	require.NoError(t, frame.Locator(".auth-button").Click())
	assertStayChecked(t, frame, false, "the checkbox stayed ticked after the toggle closed the dropdown")

	require.NoError(t, stayBox(frame).Check())
	require.NoError(t, page.Mouse().Click(5, 5))
	waitHidden(t, frame.Locator(".auth-dropdown"), "a click outside the widget did not close the dropdown")
	require.NoError(t, frame.Locator(".auth-button").Click())
	assertStayChecked(t, frame, false, "the checkbox stayed ticked after a click outside closed the dropdown")

	// no form, no checkbox: Telegram only, and no provider at all
	for _, base := range []string{telegramURL, noAuthURL} {
		other := newPage(t)
		f := openURL(t, other, threadURLOn(t, base))
		require.NoError(t, f.Locator(".auth-button").Click())
		waitVisible(t, f.Locator(".auth-dropdown"))
		n, err := stayBox(f).Count()
		require.NoError(t, err)
		assert.Zero(t, n, "%s offers the checkbox with no email or anonymous form", base)
	}
}
