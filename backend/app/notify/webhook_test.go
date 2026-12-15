package notify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	assert.Equal(t, "webhook notification with timeout 5m0s to https://example.org", str, "the path stays out")
}

// the path and the query of a webhook URL are often its secret, so neither the name of the destination nor the
// error of a failed delivery, both of which are logged, carries them
func TestWebhook_URLSecretNotLogged(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	host := ts.URL
	ts.Close() // a request to it fails, and the http client's error names the URL

	for _, tt := range []struct{ hookURL, shown string }{
		{host + "/services/T000/B000/secret-in-path?token=secret-in-query", host},
		{host + "/services/secret in path?token=secret in query", host},       // the client spells this one differently
		{host + "/services/secret-in-path?token=secret\"in-query", host},      // and the error quotes this one
		{host + "/services/T000/B000/secret-in-path\n", "the configured URL"}, // as read from a file, it can't be parsed
	} {
		wh, err := NewWebhook(WebhookParams{URL: tt.hookURL})
		require.NoError(t, err)
		assert.Equal(t, "webhook notification with timeout 5s to "+tt.shown, wh.String(), tt.hookURL)

		err = wh.Send(context.Background(), Request{Comment: store.Comment{Text: "test"}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), tt.shown, "what is shown tells which destination failed")
		assert.NotContains(t, err.Error(), "secret")
		assert.NotContains(t, err.Error(), "token")
		var urlErr *url.Error
		assert.ErrorAs(t, err, &urlErr, "the cause stays reachable")
	}

	wh, err := NewWebhook(WebhookParams{URL: "::not a url/secret"})
	require.NoError(t, err)
	assert.NotContains(t, wh.String(), "secret")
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

	// an edit that held a published comment again leaves out the summary the author gave it, which is not shown either,
	// and keeps the time of the edit, while an edit of a published comment keeps both
	wh, err = NewWebhook(WebhookParams{URL: ts.URL,
		Template: `{"summary": {{.Edit.Summary | escapeJSONString}}, "time": {{.Edit.Timestamp.Format "2006-01-02" | escapeJSONString}}}`})
	require.NoError(t, err)
	edit := &store.Edit{Timestamp: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Summary: "the summary as typed"}
	c.Edit = edit
	require.NoError(t, wh.Send(context.Background(), Request{Comment: c, Audience: AudienceAdmins}))
	assert.JSONEq(t, `{"summary": "", "time": "2026-12-01"}`, got, "a held edit")
	assert.Equal(t, "the summary as typed", edit.Summary, "the caller's edit is left as it is")

	c.PendingApproval = false
	require.NoError(t, wh.Send(context.Background(), Request{Comment: c, Audience: AudienceAdmins}))
	assert.JSONEq(t, `{"summary": "the summary as typed", "time": "2026-12-01"}`, got, "a published edit")

	// the post title, which the commenter can set, is held with the text, and shown once the comment is published
	titled, err := NewWebhook(WebhookParams{URL: ts.URL, Template: `{"title": {{.PostTitle | escapeJSONString}}}`})
	require.NoError(t, err)
	tc := store.Comment{ID: "999", Text: "<p>rendered</p>", PostTitle: "the title as sent", PendingApproval: true}
	require.NoError(t, titled.Send(context.Background(), Request{Comment: tc, Audience: AudienceAdmins}))
	assert.JSONEq(t, `{"title": ""}`, got, "a held comment's title")
	tc.PendingApproval = false
	require.NoError(t, titled.Send(context.Background(), Request{Comment: tc, Audience: AudienceAdmins}))
	assert.JSONEq(t, `{"title": "the title as sent"}`, got, "a published comment's title")
}

// the default template marks the text of an edit, and leaves that of a new comment as it is
func TestWebhook_DefaultTemplateMarksEdit(t *testing.T) {
	var got string
	ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		got = string(b)
	}))
	defer ts.Close()

	wh, err := NewWebhook(WebhookParams{URL: ts.URL})
	require.NoError(t, err)

	c := store.Comment{ID: "999", Text: "<p>new \"text\"</p>"}
	require.NoError(t, wh.Send(context.Background(), Request{Comment: c, Audience: AudienceAdmins}))
	assert.JSONEq(t, `{"text": "<p>new \"text\"</p>"}`, got)

	c.Edit = &store.Edit{Summary: "fix"}
	require.NoError(t, wh.Send(context.Background(), Request{Comment: c, Audience: AudienceAdmins}))
	assert.JSONEq(t, `{"text": "edited: <p>new \"text\"</p>"}`, got)
}
