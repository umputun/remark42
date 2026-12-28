package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"regexp"
	"strings"
	"time"

	"github.com/go-pkgz/repeater/v2"

	"github.com/go-pkgz/auth/v2/logger"
)

// TelegramAPIBaseURL is the public Telegram bot API, used unless a caller supplies its own
const TelegramAPIBaseURL = "https://api.telegram.org"

// telegramUpdate contains update information, which is used from whole telegram API response.
// A chat ID can need more than 32 bits, so on a 32-bit platform decoding such an update into it fails;
// the handler reads updates as wideUpdate.
type telegramUpdate struct {
	Result []struct {
		UpdateID int `json:"update_id"`
		Message  struct {
			Chat struct {
				ID   int    `json:"id"`
				Name string `json:"first_name"`
				Type string `json:"type"`
			} `json:"chat"`
			Text string `json:"text"`
		} `json:"message"`
	} `json:"result"`
}

// wideUpdate is telegramUpdate with the chat ID in an int64, which holds every ID on every platform
type wideUpdate struct {
	Result []wideUpdateItem `json:"result"`
}

type wideUpdateItem struct {
	UpdateID int `json:"update_id"`
	Message  struct {
		Chat struct {
			ID   int64  `json:"id"`
			Name string `json:"first_name"`
			Type string `json:"type"`
		} `json:"chat"`
		Text string `json:"text"`
	} `json:"message"`
}

// wide returns the updates as wideUpdate
func (u *telegramUpdate) wide() *wideUpdate {
	res := &wideUpdate{Result: make([]wideUpdateItem, len(u.Result))}
	for i, item := range u.Result {
		res.Result[i].UpdateID = item.UpdateID
		res.Result[i].Message.Chat.ID = int64(item.Message.Chat.ID)
		res.Result[i].Message.Chat.Name = item.Message.Chat.Name
		res.Result[i].Message.Chat.Type = item.Message.Chat.Type
		res.Result[i].Message.Text = item.Message.Text
	}
	return res
}

// tgAPI implements TelegramAPI
type tgAPI struct {
	logger.L
	token   string
	client  *http.Client
	baseURL string
	// avatarClient is set only by NewTelegramAPIWithBaseURL. A caller who supplies a base URL is
	// pointing the whole API elsewhere, and its TLS material, redirect policy and proxy settings
	// live on the client it passed, so the avatar download has to use it too. Left nil by
	// NewTelegramAPI so existing callers keep the transport they have always had there.
	avatarClient *http.Client

	// identifier of the first update to be requested.
	// should be equal to LastSeenUpdateID + 1
	// See https://core.telegram.org/bots/api#getupdates
	updateOffset int
}

// NewTelegramAPI returns initialized TelegramAPI implementation
func NewTelegramAPI(token string, client *http.Client) TelegramAPI {
	// the default base is a constant and cannot fail validation; a nil client is what the
	// caller already had before, so this keeps its behavior rather than changing it
	return &tgAPI{client: client, token: token, baseURL: TelegramAPIBaseURL}
}

// NewTelegramAPIWithBaseURL makes a Telegram API client talking to baseURL instead of the public
// API. Intended for a proxy in front of Telegram and for tests that need to answer as Telegram;
// every request the client makes goes through it, avatar downloads included, so the production
// path stays the code under test. Both forms are derived from it, as baseURL/bot<token>/<method>
// and baseURL/file/bot<token>/<path>. A message is sent with POST, its parameters in the query, and
// every other request is a GET, so a proxy has to accept both.
//
// An empty baseURL, or one made only of slashes, falls back to the public API. Anything else has to
// be an absolute http or https URL with a host and no userinfo, query, fragment or opaque part,
// since every request carries the bot token in its path and a malformed base sends it somewhere
// else. A path prefix is allowed, for a proxy mounted under one.
//
// Redirects are refused by default, because Go copies the previous URL into Referer on any hop
// that is not https-to-http and every URL here carries the token. A client arriving with its own
// CheckRedirect keeps it: that hook is this caller's policy about a base they chose, and following
// a redirect under it hands the token to the destination unless the hook strips the header or
// refuses the hop itself.
func NewTelegramAPIWithBaseURL(token string, client *http.Client, baseURL string) (TelegramAPI, error) {
	if client == nil {
		return nil, fmt.Errorf("nil http client")
	}

	baseURL = strings.TrimRight(baseURL, "/")
	if baseURL == "" {
		baseURL = TelegramAPIBaseURL
	}

	u, err := validateTelegramBaseURL(baseURL)
	if err != nil {
		return nil, err
	}

	// rebuild from what was validated, so the string checked is the string used
	u.Path = strings.TrimRight(u.Path, "/")

	return &tgAPI{client: client, token: token, baseURL: u.String(), avatarClient: client}, nil
}

// validateTelegramBaseURL rejects anything that would send the bot token somewhere other than the
// host the caller meant. "https://api.telegram.org@evil.tld" parses to host evil.tld, which is the
// shape this exists for.
func validateTelegramBaseURL(baseURL string) (*neturl.URL, error) {
	u, err := neturl.Parse(baseURL)
	if err != nil {
		// the parse error is dropped rather than wrapped. *url.Error prints its URL field
		// verbatim, so a base that is both credentialed and malformed, which never reaches the
		// userinfo case below, would carry the credentials into the log; and the inner error is
		// no safer, since "invalid port \":s3cr3t\" after host" and the IPv6 zone path both
		// quote the input back
		return nil, errors.New("telegram api base url is not a valid url")
	}
	// no rejection echoes the value, here or in the parse branch above: it is configuration that
	// can carry credentials in its userinfo or a secret in its query or its port, and the error
	// travels to whatever logs the constructor failure. Naming the property that was wrong tells
	// the operator what to fix without that. A trailing "?" or "#" is refused as well: it would move
	// the whole "/bot<token>/method" into the query string, which is the part logs and referrers
	// capture most eagerly, or into a fragment that is never sent
	switch {
	case u.Opaque != "":
		return nil, errors.New("telegram api base url must not be opaque")
	case u.Scheme != "http" && u.Scheme != "https":
		// the scheme is not a secret, and knowing which one was read is what makes this fixable
		return nil, fmt.Errorf("telegram api base url must be http or https, got %q", u.Scheme)
	case u.Hostname() == "":
		// u.Host is non-empty for "http://:9000", which resolves to the local machine
		return nil, errors.New("telegram api base url must have a host")
	case u.User != nil:
		return nil, errors.New("telegram api base url must not carry userinfo")
	case u.RawQuery != "" || u.ForceQuery:
		return nil, errors.New("telegram api base url must not carry a query")
	case u.Fragment != "" || strings.HasSuffix(baseURL, "#"):
		return nil, errors.New("telegram api base url must not carry a fragment")
	}
	return u, nil
}

// GetUpdates fetches incoming updates
func (tg *tgAPI) GetUpdates(ctx context.Context) (*telegramUpdate, error) {
	var result telegramUpdate
	if err := tg.fetchUpdates(ctx, &result); err != nil {
		return nil, err
	}
	for _, u := range result.Result {
		tg.advanceOffset(u.UpdateID)
	}
	return &result, nil
}

func (tg *tgAPI) getUpdates64(ctx context.Context) (*wideUpdate, error) {
	var result wideUpdate
	if err := tg.fetchUpdates(ctx, &result); err != nil {
		return nil, err
	}
	for _, u := range result.Result {
		tg.advanceOffset(u.UpdateID)
	}
	return &result, nil
}

// fetchUpdates decodes the next batch into a telegramUpdate or wideUpdate.
func (tg *tgAPI) fetchUpdates(ctx context.Context, result any) error {
	url := `getUpdates?allowed_updates=["message"]`
	if tg.updateOffset != 0 {
		url += fmt.Sprintf("&offset=%d", tg.updateOffset)
	}
	if err := tg.request(ctx, url, result); err != nil {
		return fmt.Errorf("failed to fetch updates: %w", err)
	}
	return nil
}

func (tg *tgAPI) advanceOffset(id int) {
	if id >= tg.updateOffset {
		tg.updateOffset = id + 1
	}
}

// Send sends a message to telegram peer
func (tg *tgAPI) Send(ctx context.Context, id int, msg string) error {
	return tg.send64(ctx, int64(id), msg)
}

func (tg *tgAPI) send64(ctx context.Context, id int64, msg string) error {
	url := fmt.Sprintf("sendMessage?chat_id=%d&text=%s", id, neturl.QueryEscape(msg))
	return tg.request(ctx, url, &struct{}{})
}

// Avatar returns URL to user avatar
func (tg *tgAPI) Avatar(ctx context.Context, id int) (string, error) {
	return tg.avatar64(ctx, int64(id))
}

func (tg *tgAPI) avatar64(ctx context.Context, id int64) (string, error) {
	// get profile pictures
	url := fmt.Sprintf(`getUserProfilePhotos?user_id=%d`, id)

	var profilePhotos = struct {
		Result struct {
			Photos [][]struct {
				ID string `json:"file_id"`
			} `json:"photos"`
		} `json:"result"`
	}{}

	if err := tg.request(ctx, url, &profilePhotos); err != nil {
		return "", err
	}

	// user does not have profile picture set or it is hidden in privacy settings
	if len(profilePhotos.Result.Photos) == 0 || len(profilePhotos.Result.Photos[0]) == 0 {
		return "", nil
	}

	// get max possible picture size
	last := len(profilePhotos.Result.Photos[0]) - 1
	fileID := profilePhotos.Result.Photos[0][last].ID
	url = fmt.Sprintf(`getFile?file_id=%s`, fileID)

	var fileMetadata = struct {
		Result struct {
			Path string `json:"file_path"`
		} `json:"result"`
	}{}

	if err := tg.request(ctx, url, &fileMetadata); err != nil {
		return "", err
	}

	avatarURL := fmt.Sprintf("%s/file/bot%s/%s", tg.baseURL, tg.token, fileMetadata.Result.Path)

	return avatarURL, nil
}

// botInfo structure contains information about telegram bot, which is used from whole telegram API response
type botInfo struct {
	Username string `json:"username"`
}

// BotInfo returns info about configured bot
func (tg *tgAPI) BotInfo(ctx context.Context) (*botInfo, error) {
	var resp = struct {
		Result *botInfo `json:"result"`
	}{}

	err := tg.request(ctx, "getMe", &resp)
	if err != nil {
		return nil, err
	}
	if resp.Result == nil {
		return nil, fmt.Errorf("received empty result")
	}
	// LoginHandler returns this straight to an unauthenticated caller in its "bot" field, and with
	// a caller-supplied base the answer comes from whatever host that points at. An upstream free
	// to choose the string could put the request URI, and so the bot token, into it
	if !telegramUsername.MatchString(resp.Result.Username) {
		return nil, fmt.Errorf("telegram api returned an implausible bot username")
	}

	return resp.Result, nil
}

// request calls a method of the API, its parameters in the query, and decodes the answer into data. A method that
// only reads, one whose name starts with "get", is tried up to three times. sendMessage is tried again only when
// Telegram can't have taken the message, as after a lost answer another attempt would deliver it twice.
func (tg *tgAPI) request(ctx context.Context, method string, data any) error {
	readOnly := strings.HasPrefix(method, "get")
	httpMethod := http.MethodGet
	if !readOnly {
		httpMethod = http.MethodPost // net/http itself sends a GET again when a reused connection closes without an answer
	}

	retry := false // set by every attempt, read by the classifier right after it
	rpt := repeater.NewFixed(3, time.Millisecond*50)
	rpt.SetErrorClassifier(func(error) bool { return retry })
	err := rpt.Do(ctx, func() error {
		retry = readOnly
		url := fmt.Sprintf("%s/bot%s/%s", tg.baseURL, tg.token, method)

		req, err := http.NewRequestWithContext(ctx, httpMethod, url, http.NoBody)
		if err != nil {
			return fmt.Errorf("failed to create request: %w", tg.redactToken(redactBotURLInErr(err)))
		}

		resp, err := noRedirect(tg.client).Do(req)
		if err != nil {
			var opErr *net.OpError
			// not connected to Telegram or to the proxy, so nothing was sent
			retry = readOnly || (errors.As(err, &opErr) && (opErr.Op == "dial" || opErr.Op == "proxyconnect"))
			return fmt.Errorf("failed to send request: %w", tg.redactToken(redactBotURLInErr(err)))
		}
		defer resp.Body.Close() //nolint gosec // we don't care about response body

		if resp.StatusCode != http.StatusOK {
			retry = readOnly || resp.StatusCode == http.StatusTooManyRequests // 429 comes before the message is taken
			// the upstream controls this text, and a proxy standing in for the API can echo the
			// request URI straight back into it. Redaction by URL shape would not catch that, so
			// the token itself is scrubbed from whatever comes out
			return tg.redactToken(tg.parseError(resp.Body, resp.StatusCode))
		}

		if err = json.NewDecoder(resp.Body).Decode(data); err != nil {
			return fmt.Errorf("failed to decode json response: %w", err)
		}

		return nil
	})
	if err != nil && ctx.Err() != nil {
		return ctx.Err() // redaction turns the client's error into plain text, which errors.Is doesn't match
	}
	return err
}

// redactToken removes the bot token from an error before it reaches a log. The upstream decides
// the text of an API error, and a proxy answering for the API can echo the request URI into it,
// so scrubbing the token is what holds rather than matching a URL shape.
func (tg *tgAPI) redactToken(err error) error {
	if err == nil || tg.token == "" {
		return err
	}
	msg := err.Error()
	for _, form := range []string{tg.token, neturl.QueryEscape(tg.token), neturl.PathEscape(tg.token)} {
		msg = strings.ReplaceAll(msg, form, "<redacted>")
	}

	// substitution only catches encodings we thought of, and the upstream picks the encoding. So
	// the result is checked once more against a decoded, case-folded copy: if the token is still
	// recoverable from the text by any of those routes, the text goes rather than the token stays.
	// A proxy echoing "%2Fbot1234%3ASECRET%2FgetMe" defeats every ReplaceAll above and lands here
	if tokenRecoverable(msg, tg.token) {
		return fmt.Errorf("unexpected telegram API error, text withheld because it carried the bot token")
	}

	if msg == err.Error() {
		return err
	}
	return errors.New(msg)
}

// tokenRecoverable reports whether token can still be read out of msg after undoing the encodings
// an upstream might have applied to it
func tokenRecoverable(msg, token string) bool {
	lowered := strings.ToLower(token)
	// decode repeatedly, because one pass turns a double-encoded "%253A" into "%3A" and leaves the
	// token just as recoverable as it was. The cap stops a pathological input looping
	seen := msg
	for range 5 {
		if strings.Contains(strings.ToLower(seen), lowered) {
			return true
		}
		next, err := neturl.QueryUnescape(seen)
		if err != nil {
			if next, err = neturl.PathUnescape(seen); err != nil {
				// malformed escaping, so the text cannot be decoded and the token cannot be shown
				// absent from it. One stray "%" in whatever the upstream echoed reaches here, and
				// answering "not recoverable" would release a message that may still carry the
				// token in an encoding this never got to undo
				return true
			}
		}
		if next == seen {
			// decoding has converged and the loop has already examined this form, so the token is
			// absent from every encoding of the text rather than merely undecided
			return false
		}
		seen = next
	}
	// the cap ran out while the text was still changing, so the fully decoded form was never
	// examined. Same reasoning as the decode failure above: undecided means withhold
	return true
}

func (tg *tgAPI) parseError(r io.Reader, statusCode int) error {
	tgErr := struct {
		Description string `json:"description"`
	}{}
	if err := json.NewDecoder(r).Decode(&tgErr); err != nil {
		return fmt.Errorf("unexpected telegram API status code %d", statusCode)
	}
	return fmt.Errorf("unexpected telegram API status code %d, error: %q", statusCode, tgErr.Description)
}

func (tg *tgAPI) avatarHTTPClient() *http.Client { return tg.avatarClient }

// noRedirect returns a client that refuses redirects, as the default for a caller who expressed no
// policy of their own. Every URL here carries the bot token in its path, and Go copies the previous
// URL into Referer on any hop that is not https-to-http, so following a redirect hands the
// destination the token, usually into its access log. Telegram's own API does not redirect; a proxy
// standing in for it can, so refusing is the right default.
//
// A client that already carries a CheckRedirect is returned untouched. That hook is the operator's
// explicit policy about a base URL they chose themselves, and replacing it would override a
// decision this package is in no position to second-guess. It is their responsibility from there:
// see NewTelegramAPIWithBaseURL on what a permitted redirect exposes.
//
// The refusing copy is shallow, so the caller's client is untouched and its Transport is shared:
// custom CA, client certificates and proxy settings all survive
func noRedirect(c *http.Client) *http.Client {
	if c == nil {
		return nil
	}
	if c.CheckRedirect != nil {
		return c
	}
	cp := *c
	cp.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return errors.New("refusing to follow a telegram api redirect: the bot token travels in the URL")
	}
	return &cp
}

// telegramUsername is the shape Telegram allows: 5 to 32 of [A-Za-z0-9_]
var telegramUsername = regexp.MustCompile(`^[A-Za-z0-9_]{5,32}$`)

// botTokenInURLPath matches the bot-token segment of a Telegram URL anchored
// between path slashes ("/botTOKEN/..."). The leading and trailing slashes
// avoid matching unrelated identifiers that happen to start with "bot" (e.g.
// the username "botFather" appearing elsewhere in a log line). Replacement
// preserves the slashes via "/bot<redacted>/" to keep surrounding URL
// structure intact for diagnostics.
var botTokenInURLPath = regexp.MustCompile(`/bot[A-Za-z0-9:_-]+/`)

// redactBotURLInErr returns the error with any embedded Telegram bot-token
// segment in URL paths replaced by "bot<redacted>". net/http's *url.Error
// stringifies as `Op "URL": Err`, so a transport failure on a URL like
// https://api.telegram.org/file/bot<TOKEN>/... otherwise prints the token
// verbatim.
func redactBotURLInErr(err error) error {
	if err == nil {
		return nil
	}
	redacted := botTokenInURLPath.ReplaceAllString(err.Error(), "/bot<redacted>/")
	if redacted == err.Error() {
		return err
	}
	return errors.New(redacted)
}
