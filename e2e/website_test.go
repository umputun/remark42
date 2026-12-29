//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The website of a user is stored for everybody who is signed in, and a page shows it only with
// show_user_website. The cases here read it where a reader meets it, in the profile frame, which gets
// the option from the page through the address of its own document.

const (
	websiteLink   = ".profile-website"
	websiteToggle = ".profile-website-toggle"
	websiteForm   = ".profile-website-form"
)

// TestWebsite_NothingWithoutTheOption covers a page that does not set show_user_website, which is
// every page there was before the option: the profile of an owner with a stored website shows neither
// the link nor the form, and the widget never asks the server for it. The same reader on a page with
// the option is the control, so a selector or a request filter that stopped matching fails here
func TestWebsite_NothingWithoutTheOption(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	asked := countWebsiteLookups(page)
	embedConfig(t, page, map[string]any{})
	frame := widget(t, page)
	_, website := signInWebsiteOwner(t, page, frame, "off")
	postComment(t, frame, "website off "+runID)

	profile := profileFrame(t, page, frame)
	waitVisible(t, profileSignout(page))
	waitVisible(t, profile.Locator("article").First())
	assert.Zero(t, countIn(t, profile.Locator(websiteLink)), "the website is shown without show_user_website")
	assert.Zero(t, countIn(t, profile.Locator(websiteToggle)), "the form is offered without show_user_website")
	assert.Zero(t, asked.Load(), "the widget asked for a website the page does not show")

	embedConfig(t, page, map[string]any{"show_user_website": true})
	profile = profileFrame(t, page, widget(t, page))
	waitText(t, profile.Locator(websiteLink), strings.TrimPrefix(website, "https://"), "the website of the profile")
	waitText(t, profile.Locator(websiteToggle), "Edit website", "the owner's control")
	assert.Equal(t, int32(1), asked.Load(), "one opened profile asks for the website once")
}

// TestWebsite_OwnerSetsAndRemovesIt walks the owner's form: an address the server refuses keeps the form
// open and says so, an accepted one becomes the link everybody else sees in the owner's profile, and
// removing it takes the link away
func TestWebsite_OwnerSetsAndRemovesIt(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	embedConfig(t, page, map[string]any{"show_user_website": true})
	frame := widget(t, page)
	owner := websiteReader("sets")
	signInEmail(t, page, frame, owner, owner+"@example.com")
	text := "website of the owner " + runID
	postComment(t, frame, text)

	profile := profileFrame(t, page, frame)
	toggle, input := profile.Locator(websiteToggle), profile.Locator(websiteForm+" input")
	save := profile.Locator(websiteForm + ` button[type="submit"]`)
	waitText(t, toggle, "Add your website", "the control of an owner without a website")
	require.NoError(t, toggle.Click())

	require.NoError(t, input.Fill("http://localhost"))
	require.NoError(t, save.Click())
	waitText(t, profile.Locator(".profile-website-error"), "Enter a website address such as https://example.com",
		"the reason the address was refused")
	invalid, err := input.GetAttribute("aria-invalid")
	require.NoError(t, err)
	assert.Equal(t, "true", invalid, "the refused field is not marked")

	host := strings.ReplaceAll(owner, "_", "-") + ".example.com"
	require.NoError(t, input.Fill(host))
	// while the answer is on its way nothing more can be typed, as it would be lost with the form
	release := holdRequests(t, page, "**/api/v1/website**")
	require.NoError(t, save.Click())
	eventually(t, waitTimeout, "the address can be edited while it is being saved", func() bool {
		editable, eerr := input.IsEditable()
		return eerr == nil && !editable
	})
	require.NoError(t, profile.Locator(websiteForm+` button:has-text("Cancel")`).Click(playwright.LocatorClickOptions{Force: new(true)}))
	waitVisible(t, input)
	release()
	waitText(t, profile.Locator(websiteLink), host, "the saved website")
	waitText(t, toggle, "Edit website", "the control of an owner with a website")

	// somebody else, signed in nowhere, opens the owner's profile from the comment
	visitor := newPage(t)
	embedConfig(t, visitor, map[string]any{"show_user_website": true})
	seen := authorProfile(t, visitor, widget(t, visitor), text)
	link := seen.Locator(websiteLink)
	waitText(t, link, host, "the website a visitor sees")
	for name, want := range map[string]string{
		"href": "https://" + host + "/", "rel": "nofollow ugc noopener noreferrer", "target": "_blank",
	} {
		got, aerr := link.GetAttribute(name)
		require.NoError(t, aerr)
		assert.Equal(t, want, got, "%s of the website link", name)
	}
	assert.Zero(t, countIn(t, seen.Locator(websiteToggle)), "a visitor was offered a change of somebody's website")

	require.NoError(t, toggle.Click())
	require.NoError(t, profile.Locator(websiteForm+` button:has-text("Remove website")`).Click())
	waitText(t, toggle, "Add your website", "the control after the owner removed the website")
	assert.Zero(t, countIn(t, profile.Locator(websiteLink)), "the removed website is still shown")
}

// TestWebsite_AnonymousReaderIsNotOfferedIt covers an identity anybody can claim by typing the name: with the
// option on, an anonymous reader finds no form in their own profile. TestWebsite_NothingWithoutTheOption finds
// the same control for a registered reader
func TestWebsite_AnonymousReaderIsNotOfferedIt(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	asked := countWebsiteLookups(page)
	embedConfig(t, page, map[string]any{"show_user_website": true})
	frame := widget(t, page)
	signInAnon(t, page, frame, anonName("websiteanon"))
	postComment(t, frame, "website anon "+runID)

	profile := profileFrame(t, page, frame)
	waitVisible(t, profileSignout(page))
	waitVisible(t, profile.Locator("article").First())
	assert.Zero(t, countIn(t, profile.Locator(websiteToggle)), "an anonymous reader was offered a website")
	assert.Zero(t, asked.Load(), "the widget asked for the website of an anonymous user, who can have none")
}

// TestWebsite_AdminRemovesIt covers the admin's control in somebody else's profile: it asks first, Cancel changes
// nothing, and after Confirm the website is gone for everybody
func TestWebsite_AdminRemovesIt(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	embedConfig(t, page, map[string]any{"show_user_website": true})
	frame := widget(t, page)
	id, website := signInWebsiteOwner(t, page, frame, "moderated")
	text := "website to remove " + runID
	postComment(t, frame, text)
	lookup := fmt.Sprintf("%s/api/v1/website?site=remark&user=%s", baseURL, url.QueryEscape(id))

	admin := newPage(t)
	embedConfig(t, admin, map[string]any{"show_user_website": true, "inline_confirm": true})
	adminFrame := widget(t, admin)
	signInDev(t, admin, adminFrame)
	profile := authorProfile(t, admin, adminFrame, text)
	link := profile.Locator(websiteLink)
	remove := profile.Locator(websiteToggle)
	question := profile.Locator(`.confirm-dialog[role="alertdialog"]`)
	waitText(t, link, strings.TrimPrefix(website, "https://"), "the website the admin sees")
	waitText(t, remove, "Remove website", "the admin's control")

	require.NoError(t, remove.Click())
	waitVisible(t, question)
	assert.Contains(t, mustText(t, question), "Remove this user's website?")
	require.NoError(t, question.Locator(`button:has-text("Cancel")`).Click())
	waitHidden(t, question, "Cancel did not close the question")
	assert.Equal(t, "in", focusIn(t, remove), "the keyboard did not go back to the control that asked")
	waitVisible(t, link)
	status, body := pageFetch(t, admin, http.MethodGet, lookup, nil)
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, website, "the website was removed before the admin confirmed it")

	require.NoError(t, remove.Click())
	require.NoError(t, question.Locator(`button:has-text("Confirm")`).Click())
	waitHidden(t, link, "the removed website is still shown to the admin")
	waitHidden(t, remove, "the admin is offered the removal of a website that is gone")
	status, body = pageFetch(t, admin, http.MethodGet, lookup, nil)
	require.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, `{"website":""}`, body, "the website outlived its removal")
}

// TestWebsite_ProfileClosesWhenTheReaderSignsOutElsewhere covers a profile left open with its form while another tab
// signs the reader out: the next one to sign in there would have their own website changed by this form, under the
// name of the reader before
func TestWebsite_ProfileClosesWhenTheReaderSignsOutElsewhere(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	embedConfig(t, page, map[string]any{"show_user_website": true})
	frame := widget(t, page)
	signInWebsiteOwner(t, page, frame, "elsewhere")

	other := newPageInContextOf(t, page)
	embedConfig(t, other, map[string]any{"show_user_website": true})
	signout := widget(t, other).Locator(`[title="Sign out"]`)
	waitVisible(t, signout)

	profile := profileFrame(t, page, frame)
	toggle := profile.Locator(websiteToggle)
	waitText(t, toggle, "Edit website", "the owner's control")
	require.NoError(t, toggle.Click())
	waitVisible(t, profile.Locator(websiteForm))

	require.NoError(t, signout.Click())
	waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "the profile of a reader who signed out stayed open")
	waitVisible(t, frame.Locator(".auth-button"))
}

func TestWebsite_TypedAddressStaysWhenTheSessionEnds(t *testing.T) {
	t.Parallel()

	for _, elsewhere := range []bool{false, true} {
		t.Run(fmt.Sprintf("elsewhere %t", elsewhere), func(t *testing.T) {
			t.Parallel()

			page := newPage(t)
			embedConfig(t, page, map[string]any{"show_user_website": true})
			frame := widget(t, page)
			owner := websiteReader(fmt.Sprintf("stays%t", elsewhere))
			signInEmail(t, page, frame, owner, owner+"@example.com")
			postComment(t, frame, "listed "+runID)
			other := newPageInContextOf(t, page)
			signout := openThread(t, other).Locator(`[title="Sign out"]`)
			waitVisible(t, signout)

			profile := profileFrame(t, page, frame)
			listed := profile.Locator("article")
			waitVisible(t, listed)
			require.NoError(t, profile.Locator(websiteToggle).Click())
			input, address := profile.Locator(websiteForm+" input"), "typed.example.com"
			require.NoError(t, input.Fill(address))
			save := profile.Locator(websiteForm + ` button[type="submit"]`)
			if elsewhere {
				require.NoError(t, signout.Click())
			} else {
				require.NoError(t, page.Route("**/api/v1/website**", func(route playwright.Route) {
					fulfillJSON(t, route, http.StatusUnauthorized, `{"error":"Unauthorized"}`)
				}))
				require.NoError(t, save.Click())
			}

			waitText(t, profile.Locator(".profile-website-error"), "Please sign in to do this.", "the form does not say why")
			waitVisible(t, frame.Locator(".auth-button").First())
			waitHidden(t, signout, "the other tab still shows the reader")
			waitHidden(t, listed, "the profile still lists the reader's comments")
			waitValue(t, input, address, "the typed address")

			var sent atomic.Int32
			page.OnRequest(func(r playwright.Request) {
				if r.Method() != http.MethodGet || strings.Contains(r.URL(), "/logout") {
					sent.Add(1)
				}
			})
			for _, action := range []playwright.Locator{save, profile.Locator(`button:has-text("Request deletion of my data")`), profile.Locator(".profile-signout")} {
				disabled, err := action.GetAttribute("aria-disabled")
				require.NoError(t, err)
				assert.Equal(t, "true", disabled)
				require.NoError(t, action.Click(playwright.LocatorClickOptions{Force: new(true)}))
			}
			require.NoError(t, input.Press("Escape"))
			waitHidden(t, page.Locator(`iframe[src*="page=profile"]`), "Escape did not close the profile")
			assert.Zero(t, sent.Load(), "a profile whose reader has gone sent something")
		})
	}
}

func TestWebsite_LateDeletionAnswerSignsNobodyOut(t *testing.T) {
	t.Parallel()

	for i, tc := range []struct {
		name    string
		typed   bool
		presses int
	}{
		{name: "address typed", typed: true, presses: 1},
		{name: "profile closing", presses: 1},
		{name: "pressed twice", presses: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			page := newPage(t)
			embedConfig(t, page, map[string]any{"show_user_website": true})
			frame := widget(t, page)
			owner := websiteReader(fmt.Sprintf("late%d", i))
			signInEmail(t, page, frame, owner, owner+"@example.com")
			asked, answer := make(chan struct{}, tc.presses), make(chan struct{}, tc.presses)
			require.NoError(t, page.Route("**/api/v1/deleteme**", func(route playwright.Route) {
				asked <- struct{}{}
				go func() {
					<-answer
					fulfillJSON(t, route, http.StatusOK, `{"user_id":"`+owner+`","link":"`+baseURL+`"}`)
				}()
			}))
			var logouts atomic.Int32
			page.OnRequest(func(r playwright.Request) {
				if strings.Contains(r.URL(), "/auth/logout") {
					logouts.Add(1)
				}
			})

			profile := profileFrame(t, page, frame)
			require.NoError(t, profile.Locator(websiteToggle).Click())
			input, address := profile.Locator(websiteForm+" input"), "typed.example.com"
			if tc.typed {
				require.NoError(t, input.Fill(address))
			} else {
				// a tab in the background draws no frames, and a closed profile stays in it until it does
				_, err := page.Evaluate(`() => { window.requestAnimationFrame = () => 0; }`)
				require.NoError(t, err)
			}
			for range tc.presses {
				require.NoError(t, profile.Locator(`button:has-text("Request deletion of my data")`).Click())
				select {
				case <-asked:
				case <-time.After(waitTimeout):
					t.Fatal("the profile sent no deletion request")
				}
			}
			for range tc.presses - 1 {
				answer <- struct{}{}
				waitVisible(t, frame.Locator(".auth-button").First())
			}
			own := logouts.Load()

			other := "another reader " + runID
			sessionFor(t, page, fmt.Sprintf("dev_late%d%s", i, runID), other)
			_, err := frame.Locator("body").Evaluate(`() => new BroadcastChannel('remark42-reader').postMessage('signin')`, nil)
			require.NoError(t, err)
			waitText(t, frame.Locator(`[title="Open your profile"]`), other, "the widget does not show who is signed in")

			_, err = page.ExpectResponse("**/api/v1/deleteme**", func() error {
				answer <- struct{}{}
				return nil
			}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
			require.NoError(t, err)
			require.Never(t, func() bool { return logouts.Load() > own }, 2*time.Second, 200*time.Millisecond,
				"the answer to the reader before signed the next one out")
			if tc.typed {
				waitText(t, profile.Locator(".profile-website-error"), "Please sign in to do this.", "the profile does not say its reader has gone")
				waitValue(t, input, address, "the typed address")
			}
		})
	}
}

// websiteReader is the name of a registered reader of this run, which is a part of their address as well
func websiteReader(tag string) string {
	return strings.ToLower(anonName("website" + tag))
}

// signInWebsiteOwner signs a registered reader in and stores a website for them through the API, as their own
// session, and returns their id and the website. The page may be one that shows no websites
func signInWebsiteOwner(t *testing.T, page playwright.Page, frame playwright.FrameLocator, tag string) (id, website string) {
	t.Helper()

	name := websiteReader(tag)
	signInEmail(t, page, frame, name, name+"@example.com")
	website = "https://" + strings.ReplaceAll(name, "_", "-") + ".example.com"
	status, body := pageFetch(t, page, http.MethodPut, baseURL+"/api/v1/website?site=remark", map[string]string{"website": website})
	require.Equal(t, http.StatusOK, status, "the server did not store the website: %s", body)

	status, body = pageFetch(t, page, http.MethodGet, baseURL+"/api/v1/user?site=remark", nil)
	require.Equal(t, http.StatusOK, status, "the server did not say who is signed in: %s", body)
	var user struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &user))
	return user.ID, website
}

// authorProfile opens the profile of the author of a comment, by the name above it
func authorProfile(t *testing.T, page playwright.Page, frame playwright.FrameLocator, text string) playwright.FrameLocator {
	t.Helper()

	require.NoError(t, comment(frame, text).Locator(".comment-username").First().Click())
	waitVisible(t, page.Locator(`iframe[src*="page=profile"]`).First())
	return page.FrameLocator(`iframe[src*="page=profile"]`)
}

// countWebsiteLookups counts the times any frame of the page asks the server for a website
func countWebsiteLookups(page playwright.Page) *atomic.Int32 {
	var n atomic.Int32
	page.OnRequest(func(r playwright.Request) {
		if r.Method() == http.MethodGet && strings.Contains(r.URL(), "/api/v1/website") {
			n.Add(1)
		}
	})
	return &n
}
