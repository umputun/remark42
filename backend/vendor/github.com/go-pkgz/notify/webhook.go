package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"time"
)

const webhookTimeOut = 5000 * time.Millisecond

// limits for the response body of the webhook request: how much of it is quoted in the error
// for non-OK responses, and how much is drained to make the connection reusable
const (
	webhookErrBodyLimit   = 16 * 1024
	webhookDrainBodyLimit = 64 * 1024
)

// WebhookParams contain settings for webhook notifications
type WebhookParams struct {
	Timeout time.Duration
	Headers []string // headers in format "header:value"
}

// Webhook notifications client
type Webhook struct {
	WebhookParams
	webhookClient webhookClient
}

// webhookClient defines an interface of client for webhook
type webhookClient interface {
	Do(*http.Request) (*http.Response, error)
}

// NewWebhook makes Webhook
func NewWebhook(params WebhookParams) *Webhook {
	res := &Webhook{WebhookParams: params}

	if res.Timeout == 0 {
		res.Timeout = webhookTimeOut
	}

	res.webhookClient = &http.Client{Timeout: res.Timeout, CheckRedirect: webhookCheckRedirect}

	return res
}

// webhookCheckRedirect applies the redirect rules of Send. The host name is compared exactly:
// some Go releases drop Authorization and Cookie on a redirect that changes only its letter case,
// and a Unicode case fold joins names that DNS keeps apart.
func webhookCheckRedirect(req *http.Request, via []*http.Request) error {
	switch {
	case req.Response.StatusCode != http.StatusTemporaryRedirect && req.Response.StatusCode != http.StatusPermanentRedirect:
	case req.URL.Hostname() != via[0].URL.Hostname():
	case via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https":
	case len(via) > 10: // via holds the first request and every redirect followed before this one
	default:
		return nil
	}
	return http.ErrUseLastResponse
}

// Send sends Webhook notification. Destination field is expected to have http:// or https:// schema.
// The text is sent as the body of a POST request. A response status outside 2xx is returned as an error.
// The error of a failed request names the scheme and the host of the destination only. The error for a status
// outside 2xx has the start of the response body in it, and the server can repeat the path there.
// A 307 or 308 to the same host name, spelled the same, is followed up to 10 times with the same body and
// Headers, on any port and from http to https, never from https to http; any other redirect is returned
// as an error.
//
// Example:
//
// - https://example.com/webhook
func (wh *Webhook) Send(ctx context.Context, destination, text string) error {
	payload := bytes.NewBufferString(text)
	httpReq, err := http.NewRequestWithContext(ctx, "POST", destination, payload)
	if err != nil {
		return fmt.Errorf("unable to create webhook request: %w", wh.hidePath(destination, err))
	}

	for _, h := range wh.Headers {
		name, value, ok := strings.Cut(h, ":")
		if !ok {
			continue
		}
		httpReq.Header.Set(strings.TrimSpace(name), strings.TrimSpace(value))
	}

	resp, err := wh.webhookClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("webhook request failed: %w", wh.hidePath(destination, err))
	}
	defer func() {
		// drain the remaining body to let the underlying connection be reused
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, webhookDrainBodyLimit))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		errMsg := fmt.Sprintf("webhook request failed with non-OK status code: %d", resp.StatusCode)
		respBody, e := io.ReadAll(io.LimitReader(resp.Body, webhookErrBodyLimit+1))
		if e != nil {
			return errors.New(errMsg)
		}
		if len(respBody) > webhookErrBodyLimit {
			return fmt.Errorf("%s, body: %s... (truncated)", errMsg, respBody[:webhookErrBodyLimit])
		}
		return fmt.Errorf("%s, body: %s", errMsg, respBody)
	}

	return nil
}

// hidePath leaves only the scheme and the host of the URL in a request error. The path or the query of a
// webhook often holds its key, and callers log the error.
func (wh *Webhook) hidePath(destination string, err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}
	res := &url.Error{Op: urlErr.Op, URL: "<redacted>", Err: wh.hideQuoted(urlErr.Err)}
	if u, e := url.Parse(destination); e == nil && u.Host != "" {
		res.URL = u.Scheme + "://" + u.Host
	}
	return res
}

// hideQuoted cuts the cause of a request error at its first quote. What it repeats from the URL or from the
// answer is in quotes, and the answer can have the path in it. Causes that can't have it stay as they are.
func (wh *Webhook) hideQuoted(cause error) error {
	// not errors.As: one deeper in the cause is of another request of the caller
	switch cause.(type) {
	case *net.OpError, *tls.CertificateVerificationError: // made before the request is sent or by the network stack
		return cause
	}
	text, _, quoted := strings.Cut(cause.Error(), `"`)
	switch {
	case quoted && errors.Is(cause, context.Canceled):
		return context.Canceled
	case quoted && errors.Is(cause, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case strings.HasPrefix(text, "net/http: invalid header "): // quotes the name of one of Headers
		return cause
	}
	// before Go 1.26.4 a malformed header line can be there without quotes
	if _, ok := errors.AsType[textproto.ProtocolError](cause); ok {
		return errors.New("malformed MIME header")
	}
	if quoted {
		return errors.New(strings.TrimRight(text, ": "))
	}
	return cause
}

// Schema returns the scheme supported by this client, without the colon
func (wh *Webhook) Schema() string {
	return "http"
}

// String describes the webhook instance
func (wh *Webhook) String() string {
	str := fmt.Sprintf("webhook notification with timeout %s", wh.Timeout)
	if len(wh.Headers) != 0 {
		// header values are not printed as they might contain secrets, like authorization tokens
		str += fmt.Sprintf(" and %d headers", len(wh.Headers))
	}
	return str
}
