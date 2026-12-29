//go:build e2e

package e2e

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPreview_LateAnswerIsDropped covers the answer to a preview that comes after the text has changed: it belongs to
// a text the form no longer holds
func TestPreview_LateAnswerIsDropped(t *testing.T) {
	t.Parallel()

	const refused = `{"code":0,"details":"no preview","error":"bad"}`
	typeOn := func(t *testing.T, _ playwright.FrameLocator, form playwright.Locator, _ string) {
		t.Helper()
		require.NoError(t, form.Locator("textarea").Fill("other words"))
	}
	send := func(t *testing.T, frame playwright.FrameLocator, form playwright.Locator, text string) {
		t.Helper()
		require.NoError(t, form.Locator(`button[type="submit"]`).Click())
		waitVisible(t, comment(frame, text))
	}
	for _, tt := range []struct {
		name   string
		status int
		body   string
		change func(t *testing.T, frame playwright.FrameLocator, form playwright.Locator, text string)
	}{
		{"typed on", http.StatusOK, "<p>first words</p>", typeOn},
		{"typed on, refused", http.StatusBadRequest, refused, typeOn},
		{"sent", http.StatusOK, "<p>first words</p>", send},
		{"sent, refused", http.StatusBadRequest, refused, send},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			page := newPage(t)
			frame := openThread(t, page)
			signInAnon(t, page, frame, anonName("latepreview"))
			form := frame.Locator(commentFormSel).First()

			asked, release := make(chan struct{}), make(chan struct{})
			var askOnce, releaseOnce sync.Once
			answer := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(answer)
			require.NoError(t, page.Route("**/api/v1/preview**", func(route playwright.Route) {
				askOnce.Do(func() { close(asked) })
				go func() {
					<-release
					contentType := "text/html"
					if tt.status != http.StatusOK {
						contentType = "application/json"
					}
					_ = route.Fulfill(playwright.RouteFulfillOptions{
						Status: new(tt.status), Body: tt.body, ContentType: new(contentType),
					})
				}()
			}))

			text := "first words " + runID
			require.NoError(t, form.Locator("textarea").Fill(text))
			require.NoError(t, form.Locator(`button:has-text("Preview")`).Click())
			select {
			case <-asked:
			case <-time.After(waitTimeout):
				require.FailNow(t, "the form asked for no preview")
			}
			tt.change(t, frame, form, text)

			late, err := page.ExpectResponse("**/api/v1/preview**", func() error {
				answer()
				return nil
			}, playwright.PageExpectResponseOptions{Timeout: new(float64(waitTimeout.Milliseconds()))})
			require.NoError(t, err)
			require.NoError(t, late.Finished())
			// nothing on the page says that the answer was dropped. The frame gets its answers in order, so once a
			// request made after it is answered, the form has had the late one
			_, err = frame.Locator("body").Evaluate(`async () => {
				await (await fetch('/api/v1/config?site=remark')).text();
				await new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)));
			}`, nil)
			require.NoError(t, err)

			shown, err := form.Locator(".comment-form-preview, .comment-form-error").AllInnerTexts()
			require.NoError(t, err)
			assert.Empty(t, shown, "the answer about the text before is shown")
		})
	}
}

func TestPreview_FailureWhileSendingGoesWithTheComment(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	signInAnon(t, page, frame, anonName("previewsending"))
	form := frame.Locator(commentFormSel).First()

	release := make(chan struct{})
	answer := sync.OnceFunc(func() { close(release) })
	t.Cleanup(answer)
	require.NoError(t, page.Route("**/api/v1/preview**", func(route playwright.Route) {
		go func() {
			<-release
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: new(http.StatusBadRequest), Body: `{"code":0}`, ContentType: new("application/json"),
			})
		}()
	}))
	post := holdRequests(t, page, "**/api/v1/comment?**")

	text := "sent before its preview " + runID
	require.NoError(t, form.Locator("textarea").Fill(text))
	require.NoError(t, form.Locator(`button:has-text("Preview")`).Click())
	require.NoError(t, form.Locator(`button[type="submit"]`).Click())
	answer()
	failure := form.Locator(`p[role="alert"]`)
	waitVisible(t, failure)

	post()
	waitVisible(t, comment(frame, text))
	waitHidden(t, failure, "the failure of the preview stayed after the comment was posted")
}
