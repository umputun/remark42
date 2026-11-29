package notify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
)

func TestWebhook_NewWebhook(t *testing.T) {
	wh, err := NewWebhook(WebhookParams{
		URL:     "https://example.org/webhook",
		Headers: []string{"Authorization:Basic AXVubzpwQDU1dzByYM=="},
	})
	assert.NoError(t, err)
	assert.NotNil(t, wh)

	assert.Equal(t, "https://example.org/webhook", wh.url)
	assert.Equal(t, []string{"Authorization:Basic AXVubzpwQDU1dzByYM=="}, wh.Headers)
	assert.NotNil(t, wh.template)

	wh, err = NewWebhook(WebhookParams{})
	assert.Nil(t, wh)
	assert.Error(t, err)
	assert.Equal(t, "webhook URL is required for webhook notifications", err.Error())

	wh, err = NewWebhook(WebhookParams{URL: "https://example.org/webhook", Template: "{{.Text"})
	assert.Nil(t, wh)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unable to parse webhook template")
}

// https://github.com/umputun/remark42/issues/1791
func TestWebhook_ReceiveValidJSON(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		assert.Equal(t, r.URL.Path, "/webhook-notify")
		assert.Equal(t, "POST", r.Method)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		t.Log("received body", string(body))
		assert.JSONEq(t, `{"text": "<p>testme</p>\n"}`, string(body))
	}))
	defer ts.Close()

	wh, err := NewWebhook(WebhookParams{
		URL:     ts.URL + "/webhook-notify",
		Headers: []string{"Content-Type:application/json,text/plain"},
	})
	assert.NoError(t, err)
	assert.NotNil(t, wh)

	f := store.NewCommentFormatter()
	c := store.Comment{Text: f.FormatText("testme", false), ParentID: "1", ID: "999"}

	err = wh.Send(context.Background(), Request{Comment: c})
	assert.NoError(t, err)
}

func TestWebhook_Send(t *testing.T) {
	wh, err := NewWebhook(WebhookParams{
		URL:     "bad-url",
		Headers: []string{"Content-Type:application/json,text/plain", ""},
	})
	assert.NoError(t, err)
	assert.NotNil(t, wh)

	c := store.Comment{Text: "some text", ParentID: "1", ID: "999"}
	c.User.Name = "from"

	err = wh.Send(context.Background(), Request{Comment: c})
	assert.Error(t, err)

	wh, err = NewWebhook(WebhookParams{
		URL:      "https://example.org/webhook",
		Template: "{{.InvalidProperty}}",
	})
	assert.NoError(t, err)
	err = wh.Send(context.Background(), Request{Comment: c})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "webhook template")

	wh, err = NewWebhook(WebhookParams{URL: "https://example.org/webhook"})
	assert.NoError(t, err)
	err = wh.Send(nil, Request{Comment: c}) // nolint
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unable to create webhook request")

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close() // nothing listens at its address any more
	wh, err = NewWebhook(WebhookParams{URL: closed.URL})
	assert.NoError(t, err)
	err = wh.Send(context.Background(), Request{Comment: c})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "webhook request failed")
}

func TestWebhook_SendVerification(t *testing.T) {
	wh, err := NewWebhook(WebhookParams{URL: "https://example.org/webhook"})
	assert.NoError(t, err)
	assert.NotNil(t, wh)

	err = wh.SendVerification(context.Background(), VerificationRequest{})
	assert.NoError(t, err)
}

func TestWebhook_String(t *testing.T) {
	wh, err := NewWebhook(WebhookParams{URL: "https://example.org/webhook", Timeout: time.Minute * 5})
	assert.NoError(t, err)
	assert.NotNil(t, wh)

	str := wh.String()
	assert.Equal(t, "webhook notification with timeout 5m0s to https://example.org/webhook", str)
}

// a comment held for premoderation is announced without its text, and a custom template can't read the
// original text either
func TestWebhook_HeldComment(t *testing.T) {
	var got string
	ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		got = string(b)
	}))
	defer ts.Close()

	wh, err := NewWebhook(WebhookParams{URL: ts.URL, Template: `{"text": {{.Text | escapeJSONString}}, "orig": {{.Orig | escapeJSONString}}}`})
	require.NoError(t, err)

	c := store.Comment{ID: "999", Text: "<p>rendered</p>", Orig: "the text as typed", PendingApproval: true}
	require.NoError(t, wh.Send(context.Background(), Request{Comment: c, Audience: AudienceAdmins}))
	assert.JSONEq(t, `{"text": "comment is pending approval", "orig": "comment is pending approval"}`, got)

	// a user-only request reaches no webhook
	require.NoError(t, wh.Send(context.Background(), Request{Comment: store.Comment{ID: "1"}, Audience: AudienceUsers}))
	assert.JSONEq(t, `{"text": "comment is pending approval", "orig": "comment is pending approval"}`, got, "nothing sent")
}
