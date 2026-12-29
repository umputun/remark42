package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	log "github.com/go-pkgz/lgr"
	"github.com/go-pkgz/repeater/v2"
	"github.com/microcosm-cc/bluemonday"
	"golang.org/x/net/html"
)

// TelegramParams contain settings for telegram notifications
type TelegramParams struct {
	Token                string        // token for telegram bot API interactions
	Timeout              time.Duration // http client timeout
	ErrorMsg, SuccessMsg string        // messages for unsuccessful and successful subscription requests to bot

	// APIURL points the client at something other than the public bot API, for a proxy standing in
	// front of Telegram or a test double answering as it. Empty means the public API. Every request
	// carries the bot token in its path, so this is validated rather than trusted: see
	// validateTelegramBaseURL for what is refused and why.
	APIURL string

	apiPrefix string // derived from APIURL, or the public API
}

// Telegram notifications client
type Telegram struct {
	TelegramParams

	// identifier of the first update to be requested.
	// should be equal to LastSeenUpdateID + 1
	// See https://core.telegram.org/bots/api#getupdates
	updateOffset           int
	apiPollInterval        time.Duration // interval to check updates from Telegram API and answer to users
	expiredCleanupInterval time.Duration // interval to check and clean up expired notification requests
	username               string        // bot username
	updates                struct {
		sync.RWMutex
		running bool // set while the Run goroutine is active, ProcessUpdate is not allowed then
	}
	requests struct {
		sync.Mutex
		data map[string]tgAuthRequest
	}
}

// telegramMsg is used to send message through Telegram bot API
type telegramMsg struct {
	Text      string `json:"text"`
	ParseMode string `json:"parse_mode,omitempty"`
}

// TelegramBotInfo structure contains information about telegram bot, which is used from whole telegram API response
type TelegramBotInfo struct {
	Username string `json:"username"`
}

const telegramTimeOut = 5000 * time.Millisecond
const telegramAPIPrefix = "https://api.telegram.org/bot"
const tgPollInterval = time.Second * 5
const tgCleanupInterval = time.Minute * 5

// NewTelegram makes telegram bot for notifications
func NewTelegram(params TelegramParams) (*Telegram, error) {
	res := Telegram{TelegramParams: params}

	switch {
	case res.APIURL != "":
		base, err := validateTelegramBaseURL(res.APIURL)
		if err != nil {
			return nil, err
		}
		// the "bot" literal belongs to the API's own shape rather than to the operator's base, so
		// it is appended here: a caller passes https://proxy.example.com and the URLs come out as
		// https://proxy.example.com/bot<token>/<method>, which is what Telegram itself serves
		res.apiPrefix = base + "/bot"
	case res.apiPrefix == "":
		res.apiPrefix = telegramAPIPrefix
	default:
		// a prefix set directly, which the package's own tests do
	}
	if res.Timeout == 0 {
		res.Timeout = telegramTimeOut
	}

	if res.SuccessMsg == "" {
		res.SuccessMsg = "✅ You have successfully authenticated, check the web!"
	}

	res.apiPollInterval = tgPollInterval
	res.expiredCleanupInterval = tgCleanupInterval
	log.Printf("[DEBUG] create new telegram notifier for api=%s, timeout=%s", res.apiPrefix, res.Timeout)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	botInfo, err := res.botInfo(ctx)
	if err != nil {
		return nil, fmt.Errorf("can't retrieve bot info from Telegram API: %w", err)
	}
	res.username = botInfo.Username

	res.requests.data = make(map[string]tgAuthRequest)

	return &res, nil
}

// Send sends provided message to Telegram chat, with `parseMode` parsed from destination field (Markdown by default,
// "none" for plain text) with "telegram:" schema same way "mailto:" schema is constructed.
//
// Example:
//
// - telegram:channel
// - telegram:chatID // chatID is a number, like `-1001480738202`
// - telegram:channel?parseMode=HTML
// - telegram:channel?parseMode=none
func (t *Telegram) Send(ctx context.Context, destination, text string) error {
	chatID, parseMode, err := t.parseDestination(destination)
	if err != nil {
		return fmt.Errorf("problem parsing destination: %w", err)
	}

	body := telegramMsg{Text: text, ParseMode: parseMode}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}

	url := fmt.Sprintf("sendMessage?chat_id=%s&disable_web_page_preview=true", chatID)
	return t.Request(ctx, url, b, &struct{}{})
}

// TelegramSupportedHTML returns HTML with only tags allowed in Telegram HTML message payload, also trims ending newlines.
// The end of a paragraph or a list item and a line break become a newline, h1-h3 become <b>, h4-h6 become <i><b> and
// <span class="tg-spoiler"> becomes <tg-spoiler>.
//
// https://core.telegram.org/bots/api#html-style, https://core.telegram.org/api/entities#allowed-entities
func TelegramSupportedHTML(htmlText string) string {
	adjustedHTMLText := adjustHTMLTags(htmlText)
	p := bluemonday.NewPolicy()
	p.AllowElements("b", "strong", "i", "em", "u", "ins", "s", "strike", "del", "a", "code", "pre", "tg-spoiler", "tg-emoji", "blockquote")
	p.AllowAttrs("href").OnElements("a")
	p.AllowAttrs("class").OnElements("code")
	p.AllowAttrs("title").OnElements("tg-spoiler")
	p.AllowNoAttrs().OnElements("tg-spoiler")
	p.AllowAttrs("emoji-id").OnElements("tg-emoji")
	p.AllowAttrs("language").OnElements("pre")
	return strings.TrimRight(p.Sanitize(adjustedHTMLText), "\n")
}

// EscapeTelegramText returns text sanitized of symbols not allowed inside other HTML tags in Telegram HTML message payload
//
// https://core.telegram.org/bots/api#html-style
func EscapeTelegramText(text string) string {
	// order is important
	text = strings.ReplaceAll(text, "&", "&amp;")
	text = strings.ReplaceAll(text, "<", "&lt;")
	text = strings.ReplaceAll(text, ">", "&gt;")
	return text
}

// telegramHeadings maps the heading tags telegram does not allow to the opening and closing tags replacing them
var telegramHeadings = map[string][2]string{
	"h1": {"<b>", "</b>"}, "h2": {"<b>", "</b>"}, "h3": {"<b>", "</b>"},
	"h4": {"<i><b>", "</b></i>"}, "h5": {"<i><b>", "</b></i>"}, "h6": {"<i><b>", "</b></i>"},
}

// telegram not allow h1-h6 tags
// replace these tags with a combination of <b> and <i> for visual distinction.
// telegram has no paragraphs, line breaks or lists either, and their tags are stripped, so the end of
// a paragraph or a list item and a line break are turned into a newline, unless the source already
// has one there.
func adjustHTMLTags(htmlText string) string {
	buff := strings.Builder{}
	tokenizer := html.NewTokenizer(strings.NewReader(htmlText))
	newlinePending := false // a block ended, the next text or opening tag starts on a new line
	var spans []string      // names of the tags for the open spans, tg-spoiler or span
	for {
		if tokenizer.Next() == html.ErrorToken {
			return buff.String()
		}
		token := tokenizer.Token()
		// the sanitizer can't keep <span class="tg-spoiler"> and drop other spans, so use the other tag of telegram for it
		if token.Data == "span" && token.Type == html.StartTagToken {
			if slices.Contains(token.Attr, html.Attribute{Key: "class", Val: "tg-spoiler"}) {
				token = html.Token{Type: html.StartTagToken, Data: "tg-spoiler"}
			}
			spans = append(spans, token.Data)
		}
		if token.Data == "span" && token.Type == html.EndTagToken && len(spans) > 0 {
			token.Data, spans = spans[len(spans)-1], spans[:len(spans)-1]
		}
		switch token.Type {
		case html.TextToken:
			// the tokenizer has already turned "\r\n" into "\n"
			if newlinePending && !strings.HasPrefix(token.Data, "\n") {
				_, _ = buff.WriteString("\n")
			}
			newlinePending = false
			_, _ = buff.WriteString(token.String())
		case html.StartTagToken, html.SelfClosingTagToken:
			if newlinePending {
				_, _ = buff.WriteString("\n")
			}
			newlinePending = token.Data == "br"
			_, _ = buff.WriteString(telegramTag(token))
		case html.EndTagToken:
			newlinePending = newlinePending || token.Data == "p" || token.Data == "li" || token.Data == "br"
			_, _ = buff.WriteString(telegramTag(token))
		default:
			_, _ = buff.WriteString(token.String())
		}
	}
}

// telegramTag returns a tag as it goes to the sanitizer: a heading replaced, a line break dropped, as
// adjustHTMLTags turns it into a newline, and anything else unchanged
func telegramTag(token html.Token) string {
	if token.Data == "br" {
		return ""
	}
	repl, ok := telegramHeadings[token.Data]
	switch {
	case ok && token.Type == html.StartTagToken:
		return repl[0]
	case ok && token.Type == html.EndTagToken:
		return repl[1]
	default:
		return token.String()
	}
}

// GetBotUsername returns bot username
func (t *Telegram) GetBotUsername() string {
	return t.username
}

// Schema returns the scheme supported by this client, without the colon
func (t *Telegram) Schema() string {
	return "telegram"
}

func (t *Telegram) String() string {
	return "telegram notifications destination"
}

// parses "telegram:" in a manner "mailto:" URL is parsed url and returns chatID and parseMode.
// if chatID is channel name and not a numerical ID, `@` will be	added to it
func (t *Telegram) parseDestination(destination string) (chatID, parseMode string, err error) {
	u, err := destinationURL(destination, t.Schema())
	if err != nil {
		return "", "", err
	}

	chatID = u.Opaque
	if _, err := strconv.ParseInt(chatID, 10, 64); err != nil {
		chatID = "@" + chatID // if chatID not a number enforce @ prefix
	}

	switch mode := u.Query().Get("parseMode"); {
	case strings.EqualFold(mode, "none"):
		parseMode = "" // plain text, parse_mode is left out of the request
	case mode != "":
		parseMode = mode
	default:
		parseMode = "Markdown"
	}

	return chatID, parseMode, nil
}

// botInfo returns info about configured bot
func (t *Telegram) botInfo(ctx context.Context) (*TelegramBotInfo, error) {
	var resp = struct {
		Result *TelegramBotInfo `json:"result"`
	}{}

	err := t.Request(ctx, "getMe", nil, &resp)
	if err != nil {
		return nil, err
	}
	if resp.Result == nil {
		return nil, errors.New("received empty result")
	}

	return resp.Result, nil
}

// validateTelegramBaseURL checks a caller-supplied API base and returns it without its trailing
// slash. Every request built from it carries the bot token in its path, so a base that resolves
// somewhere unintended ships the token there: "https://api.telegram.org@evil.tld" is a valid URL
// whose host is evil.tld, and a bare scheme or an opaque form silently produces a request to
// somewhere else again. A path prefix is allowed, for a proxy mounted under one.
//
// No rejection echoes the value. It is configuration that can carry credentials in its userinfo, a
// secret in its query or a password where the port belongs, and the error travels to whatever logs
// the constructor failure. The parse error is dropped for the same reason: *url.Error prints the
// URL it was given, and the inner error quotes the input back as well.
func validateTelegramBaseURL(baseURL string) (string, error) {
	baseURL = strings.TrimRight(baseURL, "/")

	u, err := neturl.Parse(baseURL)
	if err != nil {
		return "", errors.New("telegram api url is not a valid url")
	}

	switch {
	case u.Opaque != "":
		return "", errors.New("telegram api url must not be opaque")
	case u.Scheme != "http" && u.Scheme != "https":
		return "", fmt.Errorf("telegram api url must be http or https, got %q", u.Scheme)
	case u.Hostname() == "":
		// u.Host is non-empty for "http://:9000", which resolves to the local machine
		return "", errors.New("telegram api url must have a host")
	case u.User != nil:
		return "", errors.New("telegram api url must not carry userinfo")
	case u.RawQuery != "" || u.ForceQuery:
		return "", errors.New("telegram api url must not carry a query")
	case u.Fragment != "" || strings.HasSuffix(baseURL, "#"):
		return "", errors.New("telegram api url must not carry a fragment")
	}

	// rebuilt from what was checked, so the string validated is the string used
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

// errTelegramRedirect is the refusal of a redirect from the Telegram API, see Request
var errTelegramRedirect = errors.New("refusing to follow a telegram api redirect: the bot token travels in the URL")

// Request makes a request to the Telegram API and return the result.
//
// A non-nil b is sent as the JSON body of a POST. Without a body, a method that only reads, one whose
// name starts with "get", is sent as GET and any other method as POST with an empty body, its
// parameters in the query of method either way.
//
// Timeout applies to each attempt. A call is tried up to three times, 250ms apart, when the API answers
// with 429 or the TCP connection to it can't be opened, as when it is refused or the name does not
// resolve. A method that only reads, one whose name starts with "get" such as getMe and getUpdates, is
// also tried again after any other transport failure, including a timeout and one while the answer is
// read, and after a 5xx answer. Anything else is returned at once: once a request such as sendMessage
// may have reached Telegram, as after a timeout or a 5xx, another attempt could deliver the message
// twice. A failed connection through a proxy, or one cut short by Timeout, is not told apart from such
// a case.
//
// For an answer with status 200, it returns successfully as soon as it decodes the JSON, without
// waiting for the end of the body.
func (t *Telegram) Request(ctx context.Context, method string, b []byte, data any) error {
	methodName, _, _ := strings.Cut(method, "?")
	// telegram method names are case-insensitive, and the read-only ones are named get...
	readOnly := len(methodName) >= 3 && strings.EqualFold(methodName[:3], "get")

	retry := false // set by every attempt, read by the classifier right after it
	rpt := repeater.NewFixed(3, time.Millisecond*250)
	rpt.SetErrorClassifier(func(error) bool { return retry })
	return rpt.Do(ctx, func() error {
		retry = false
		url := fmt.Sprintf("%s%s/%s", t.apiPrefix, t.Token, method)

		// net/http itself sends a GET again when a reused connection closes before an answer, and a
		// repeated sendMessage delivers the message twice, so only a read-only method goes as GET
		var req *http.Request
		var err error
		switch {
		case b == nil && readOnly:
			req, err = http.NewRequestWithContext(ctx, "GET", url, http.NoBody)
		case b == nil:
			req, err = http.NewRequestWithContext(ctx, "POST", url, http.NoBody)
		default:
			req, err = http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(b))
		}
		if err != nil {
			return fmt.Errorf("failed to create request: %w", t.redactToken(err))
		}
		if b != nil {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
		}

		// refusing redirects: Go copies the previous URL into Referer on any hop that is not
		// https-to-http, and every URL here carries the bot token in its path, so following one
		// hands the destination the token, usually into its access log. Telegram does not redirect;
		// something standing in for it can
		client := http.Client{
			Timeout: t.Timeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return errTelegramRedirect
			},
		}
		resp, err := client.Do(req)
		if err != nil {
			// a refused redirect would be refused again, and a method that is not read-only is sent again
			// only when the connection could not be made, so the request never left
			retry = !errors.Is(err, errTelegramRedirect) && (readOnly || t.connectFailed(err))
			return fmt.Errorf("failed to send request: %w", t.redactToken(err))
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			// 429 means the request was not processed; a 5xx may come after a message was taken
			retry = resp.StatusCode == http.StatusTooManyRequests ||
				(readOnly && resp.StatusCode >= http.StatusInternalServerError)
			return t.redactToken(t.parseError(resp.Body, resp.StatusCode))
		}

		// a read failure is told apart from JSON that is not valid, which another attempt would not change
		body := &readErrKeeper{r: resp.Body}
		if err = json.NewDecoder(body).Decode(data); err == nil {
			return nil
		}
		if body.err != nil {
			retry = readOnly
			return fmt.Errorf("failed to decode json response: %w", t.redactToken(body.err))
		}
		return fmt.Errorf("failed to decode json response: %w", t.redactToken(err))
	})
}

// readErrKeeper keeps the error that ended the reading of r, unless it is the regular io.EOF
type readErrKeeper struct {
	r   io.Reader
	err error
}

func (k *readErrKeeper) Read(p []byte) (n int, err error) {
	n, err = k.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		k.err = err
	}
	return n, err
}

// connectFailed reports whether a request failed because the direct connection to the server could not
// be made, including the name lookup, so nothing of the request was sent. A failed dial to a proxy and a
// dial stopped by the client timeout come back as other errors and are not recognized.
func (t *Telegram) connectFailed(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

// botTokenRe finds a bot token as Telegram issues it, "<bot id>:<secret>", in the configured value, which can
// have a space, a quote or a comment next to it. None of its characters are escaped in the path of a URL.
var botTokenRe = regexp.MustCompile(`\d+:[A-Za-z0-9_-]{8,}`)

// redactToken removes the bot token from an error before it reaches a caller's log.
//
// The token is part of every API URL, so it is in the URL field of a transport error. The server has a say in
// the rest: the cause of a transport error can quote its answer, a redirect URL is the Location header as sent,
// and an API error, a failed read of the body or a failed decode of it can have its text in it. Something
// standing in for Telegram can echo the request there in whatever encoding it likes, so these texts are scrubbed
// of the token itself, and withheld if it may still be in them. See redactText.
//
// Returned unchanged are errors that quote nothing of the answer: network errors, errors wrapping
// context.Canceled and an invalid escape in the configured token or URL.
func (t *Telegram) redactToken(err error) error {
	if err == nil || t.Token == "" {
		return err
	}

	// not errors.As: one deeper in the cause is of another request of the caller
	if urlErr, ok := err.(*neturl.Error); ok {
		shown := strings.ReplaceAll(urlErr.URL, t.Token, "<redacted>")
		if token := botTokenRe.FindString(t.Token); token != "" {
			shown = strings.ReplaceAll(shown, token, "<redacted>")
		}
		if errors.Is(err, errTelegramRedirect) {
			// the URL is the Location header as the server sent it, the token can be in it in another spelling
			var ok bool
			if shown, ok = t.redactText(shown); !ok {
				shown = "<redacted>"
			}
		}
		// the cause can quote the answer, as when its Location header or its status line is malformed
		return &neturl.Error{Op: urlErr.Op, URL: shown, Err: t.redactToken(urlErr.Err)}
	}

	// these come from the local network stack or from the caller and quote nothing of the answer, and a percent
	// sign in them, as in the zone of an IPv6 address, is not an escape
	var opErr *net.OpError
	if errors.As(err, &opErr) || errors.Is(err, context.Canceled) {
		return err
	}
	// three characters of the request URL at most, and nothing was sent
	if _, ok := err.(neturl.EscapeError); ok {
		return err
	}

	msg, ok := t.redactText(err.Error())
	if !ok {
		msg = "unexpected telegram API error, text withheld: the bot token could not be ruled out of it"
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%s: %w", msg, context.DeadlineExceeded)
		}
		return errors.New(msg)
	}
	if msg == err.Error() {
		return err
	}
	return errors.New(msg)
}

// redactText replaces the bot token in a text the upstream has a say in. It returns false if the token can still
// be recovered from the result.
func (t *Telegram) redactText(msg string) (string, bool) {
	// the text scrub is for something that could actually be a bot token: blanking a short arbitrary
	// string out of a diagnostic corrupts more than it protects, a token of "404" would turn every
	// "status code 404" into "status code <redacted>". The URL-field redaction in redactToken stays
	// unconditional, since there the token is whatever the caller configured and the field is nothing
	// else
	token := botTokenRe.FindString(t.Token)
	if token == "" {
		return msg, true
	}

	for _, form := range []string{token, neturl.QueryEscape(token)} {
		msg = strings.ReplaceAll(msg, form, "<redacted>")
	}

	// substitution only catches encodings we thought of, and the upstream picks the encoding, so the
	// result is checked once more against a decoded copy. If the token is still recoverable by any
	// of those routes the text goes rather than the token stays
	return msg, !t.tokenRecoverable(msg, token)
}

// tokenRecoverable reports whether token can still be read out of msg after undoing the encodings
// an upstream might have applied to it.
//
// Fails closed: after a decode error, or after the cap runs out while the text is still changing,
// absence was never established, and withholding is the only answer that cannot leak. One stray "%"
// in whatever the upstream echoed is enough to reach that.
func (t *Telegram) tokenRecoverable(msg, token string) bool {
	lowered := strings.ToLower(token)
	seen := msg
	for range 5 {
		if strings.Contains(strings.ToLower(seen), lowered) {
			return true
		}
		next, err := neturl.QueryUnescape(seen)
		if err != nil {
			return true
		}
		if next == seen {
			// decoding has converged and every form has been examined, so the token is absent
			// rather than undecided
			return false
		}
		seen = next
	}
	return true
}

func (t *Telegram) parseError(r io.Reader, statusCode int) error {
	tgErr := struct {
		Description string `json:"description"`
	}{}
	if err := json.NewDecoder(r).Decode(&tgErr); err != nil {
		return fmt.Errorf("unexpected telegram API status code %d", statusCode)
	}
	return fmt.Errorf("unexpected telegram API status code %d, error: %q", statusCode, tgErr.Description)
}
