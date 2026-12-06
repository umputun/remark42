package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"text/template"
	"time"

	log "github.com/go-pkgz/lgr"
	ntf "github.com/go-pkgz/notify"

	"github.com/umputun/remark42/backend/app/store"
)

const (
	// an edit is announced with its text marked as edited
	webhookDefaultTemplate = `{"text": {{if .Edit}}{{printf "edited: %s" .Text | escapeJSONString}}{{else}}{{.Text | escapeJSONString}}{{end}}}`
)

// WebhookParams contain settings for webhook notifications
type WebhookParams struct {
	URL      string
	Template string
	Headers  []string
	Timeout  time.Duration
}

// Webhook implements notify.Destination for Webhook notifications
type Webhook struct {
	*ntf.Webhook
	noVerification

	url      string
	template *template.Template
}

// NewWebhook makes Webhook
func NewWebhook(params WebhookParams) (*Webhook, error) {
	res := &Webhook{
		Webhook: ntf.NewWebhook(ntf.WebhookParams{
			Timeout: params.Timeout,
			Headers: params.Headers,
		}),
		url: params.URL,
	}

	if res.url == "" {
		return nil, fmt.Errorf("webhook URL is required for webhook notifications")
	}

	if params.Template == "" {
		params.Template = webhookDefaultTemplate
	}

	payloadTmpl, err := template.New("webhook").Funcs(template.FuncMap{"escapeJSONString": escapeJSONString}).Parse(params.Template)
	if err != nil {
		return nil, fmt.Errorf("unable to parse webhook template: %w", err)
	}

	res.template = payloadTmpl

	log.Printf("[DEBUG] create new webhook notifier for %s", res.url)

	return res, nil
}

// Send sends Webhook notification
func (w *Webhook) Send(ctx context.Context, req Request) error {
	if !req.Audience.includesAdmins() {
		// the webhook is an admin destination, and a comment released from premoderation goes to users
		return nil
	}
	log.Printf("[DEBUG] send webhook notification, comment id %s", req.Comment.ID)
	var payload bytes.Buffer
	if req.Comment.PendingApproval {
		// a held comment is announced without its text, and its original text is dropped as well: a custom
		// template can render Orig, which is what the author typed and has not been shown on the site
		req.Comment.Text = pendingApprovalText
		req.Comment.Orig = pendingApprovalText
		req.Comment.PostTitle = "" // the commenter can set it, so it is held with the text
		// an edit that held the comment again carries the author's summary of it, which is held as the text is
		if req.Comment.Edit != nil {
			req.Comment.Edit = &store.Edit{Timestamp: req.Comment.Edit.Timestamp} // a copy, the caller's edit is shared
		}
	}
	err := w.template.Execute(&payload, req.Comment)
	if err != nil {
		return fmt.Errorf("unable to compile webhook template: %w", err)
	}

	return w.Webhook.Send(ctx, w.url, payload.String())
}

// String describes the webhook instance
func (w *Webhook) String() string {
	return fmt.Sprintf("%s to %s", w.Webhook.String(), w.url)
}

// escapeJSONString escapes string for JSON
func escapeJSONString(s string) (string, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
