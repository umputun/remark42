package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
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

	log.Printf("[DEBUG] create new webhook notifier for %s", res.logURL())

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

	if err := w.Webhook.Send(ctx, w.url, payload.String()); err != nil {
		return &webhookError{err: err, text: w.maskURL(err)}
	}
	return nil
}

// logURL is the webhook URL as it is safe to log: the scheme and the host. The path and the query stay out,
// as for many services they are the secret that lets anyone post to the hook
func (w *Webhook) logURL() string {
	u, err := url.Parse(w.url)
	if err != nil || u.Host == "" {
		return "the configured URL"
	}
	return u.Scheme + "://" + u.Host
}

// maskURL returns the error's text with the webhook URL replaced by logURL. A failed request names the URL it
// was sent to, which the http client writes as it parsed it, so both spellings are replaced, each also as %q
// writes it, which is how url.Error prints a URL with a character to escape, such as a trailing line break
func (w *Webhook) maskURL(err error) string {
	text := err.Error()
	spellings := []string{w.url}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.URL != "" {
		spellings = append(spellings, urlErr.URL)
	}
	for _, u := range spellings {
		quoted := strconv.Quote(u)
		text = strings.ReplaceAll(text, quoted[1:len(quoted)-1], w.logURL())
		text = strings.ReplaceAll(text, u, w.logURL())
	}
	return text
}

// webhookError is a failed webhook delivery with the webhook URL masked in its text
type webhookError struct {
	err  error
	text string
}

func (e *webhookError) Error() string { return e.text }
func (e *webhookError) Unwrap() error { return e.err }

// String describes the webhook instance
func (w *Webhook) String() string {
	return fmt.Sprintf("%s to %s", w.Webhook.String(), w.logURL())
}

// escapeJSONString escapes string for JSON
func escapeJSONString(s string) (string, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
