package provider

//go:generate moq --out telegram_moq_test.go . TelegramAPI

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-pkgz/rest"
	"github.com/golang-jwt/jwt/v5"

	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/logger"
	authtoken "github.com/go-pkgz/auth/v2/token"
)

// TelegramHandler implements login via telegram
type TelegramHandler struct {
	logger.L

	ProviderName         string
	ErrorMsg, SuccessMsg string

	// ChatIDAttribute, when set, makes a fresh login store the user's Telegram chat ID as a string
	// attribute under this key, so the app can message the user through the bot. Empty leaves it out.
	ChatIDAttribute string

	// RequireCode makes the bot add a one-time code to SuccessMsg, and the site has to send it as the "code" parameter
	// of the check. Without it, anyone with the token can sign in as the user who presses START, also when that user
	// got the link from somebody else.
	RequireCode bool

	TokenService TokenService
	AvatarSaver  AvatarSaver
	Telegram     TelegramAPI

	// IgnoreToken, when set, is called with the token of every private /start message before the login request
	// is looked up. If it returns true, the handler skips the message without an answer. Set it when the bot also
	// takes tokens for something else, such as subscriptions to notifications: without it a token the handler
	// does not know is answered with ErrorMsg. The goroutine of Run, or the caller of ProcessUpdate, waits for it,
	// so it must be safe for concurrent use and return quickly. Run discards a skipped message. If another part of
	// the application needs it, receive the updates there and pass them to that part and to ProcessUpdate.
	IgnoreToken func(token string) bool

	run atomic.Int32 // non-zero if Run goroutine has started
	bot struct {
		sync.Mutex
		username string
	}
	requests tgAuthRequests
}

type tgAuthRequest struct {
	expires time.Time
	user    *authtoken.User // nil until the user confirms the request
	code    string          // sent to the user by the bot, empty without RequireCode
	wrong   int             // number of wrong codes received
}

// tgAuthRequests keeps the login requests by token. It takes none until Run or ProcessUpdate has made the map
type tgAuthRequests struct {
	sync.RWMutex
	data    map[string]tgAuthRequest
	cleaned time.Time // when removeExpired ran last
}

func (r *tgAuthRequests) get(token string) (req tgAuthRequest, ok bool) {
	r.RLock()
	defer r.RUnlock()
	req, ok = r.data[token]
	return req, ok
}

// set stores the request and reports false if the map is still nil. It removes the expired requests if that was not done
// for expiredCleanupInterval, as ProcessUpdate does it only when an update comes
func (r *tgAuthRequests) set(token string, req tgAuthRequest) bool {
	r.Lock()
	defer r.Unlock()
	if r.data == nil {
		return false
	}
	if now := time.Now(); now.Sub(r.cleaned) >= expiredCleanupInterval {
		r.removeExpiredLocked(now)
	}
	r.data[token] = req
	return true
}

// confirm marks a waiting request as confirmed by the user and returns the code the site has to send for it.
// It reports false for a request that is gone: a user who sent the message twice may have logged in while the
// picture was fetched for the second one, and a request put back then would let the same token log in again.
// With a code, an expired request counts as gone too.
func (r *tgAuthRequests) confirm(token string, user *authtoken.User, code string) (validCode string, ok bool) {
	r.Lock()
	defer r.Unlock()
	req, ok := r.data[token]
	if !ok || (code != "" && time.Now().After(req.expires)) {
		return code, false
	}
	if req.code != "" && req.user.ID == user.ID {
		code = req.code // the second message must not make the code from the first one invalid
	}
	req.user, req.code = user, code
	r.data[token] = req
	return code, true
}

// matchCode compares the code with the one of the request, and removes the request after maxWrongCodes wrong ones
func (r *tgAuthRequests) matchCode(token, code string) (match, found bool) {
	r.Lock()
	defer r.Unlock()
	req, found := r.data[token]
	if !found {
		return false, false
	}
	if req.code != "" && subtle.ConstantTimeCompare([]byte(code), []byte(req.code)) == 1 {
		return true, true
	}
	req.wrong++
	r.data[token] = req
	if req.wrong >= maxWrongCodes {
		delete(r.data, token)
	}
	return false, true
}

// take removes the request and returns it, so of simultaneous calls only one gets it
func (r *tgAuthRequests) take(token string) (req tgAuthRequest, ok bool) {
	r.Lock()
	defer r.Unlock()
	req, ok = r.data[token]
	delete(r.data, token)
	return req, ok
}

func (r *tgAuthRequests) removeExpired() {
	now := time.Now()
	r.Lock()
	defer r.Unlock()
	r.removeExpiredLocked(now)
}

func (r *tgAuthRequests) removeExpiredLocked(now time.Time) {
	r.cleaned = now
	for token, req := range r.data {
		if now.After(req.expires) {
			delete(r.data, token)
		}
	}
}

// TelegramAPI is used for interacting with telegram API
type TelegramAPI interface {
	GetUpdates(ctx context.Context) (*telegramUpdate, error)
	Avatar(ctx context.Context, userID int) (string, error)
	Send(ctx context.Context, id int, text string) error
	BotInfo(ctx context.Context) (*botInfo, error)
}

// changed in tests
var apiPollInterval = time.Second * 5        // interval to check updates from Telegram API and answer to users
var expiredCleanupInterval = time.Minute * 5 // interval to check and clean up expired login requests

// Run starts processing login requests sent in Telegram
// Blocks caller
func (th *TelegramHandler) Run(ctx context.Context) error {
	// initialization
	th.run.Add(1)
	defer th.run.Add(-1) // also after a failed BotInfo, so ProcessUpdate can be used instead
	info, err := th.Telegram.BotInfo(ctx)
	if err != nil {
		return fmt.Errorf("failed to fetch bot info: %w", err)
	}
	th.bot.Lock()
	th.bot.username = info.Username
	th.bot.Unlock()

	th.requests.Lock()
	th.requests.data = make(map[string]tgAuthRequest)
	th.requests.Unlock()

	processUpdatedTicker := time.NewTicker(apiPollInterval)
	cleanupTicker := time.NewTicker(expiredCleanupInterval)

	for {
		select {
		case <-ctx.Done():
			processUpdatedTicker.Stop()
			cleanupTicker.Stop()
			return ctx.Err()
		case <-processUpdatedTicker.C:
			updates, err := th.getUpdates(ctx)
			if err != nil {
				th.Logf("Error while getting telegram updates: %v", err)
				continue
			}
			th.processUpdates(ctx, updates)
		case <-cleanupTicker.C:
			th.requests.removeExpired()
		}
	}
}

// ProcessUpdate is alternative to Run, it processes provided plain text update from Telegram
// so that caller could get updates and send it not only there but to multiple sources
func (th *TelegramHandler) ProcessUpdate(ctx context.Context, textUpdate string) error {
	if th.run.Load() != 0 {
		return fmt.Errorf("Run goroutine should not be used with ProcessUpdate")
	}
	// as Run goroutine is not running, clean up old requests on each update
	// even if we hit json decode error
	defer th.requests.removeExpired()
	// initialize requests.data as usually it's initialized in Run
	th.requests.Lock()
	if th.requests.data == nil {
		th.requests.data = make(map[string]tgAuthRequest)
	}
	th.requests.Unlock()
	var updates wideUpdate
	if err := json.Unmarshal([]byte(textUpdate), &updates); err != nil {
		return fmt.Errorf("failed to decode provided telegram update: %w", err)
	}
	th.processUpdates(ctx, &updates)
	return nil
}

// processUpdates processes a batch of updates from telegram servers. Offset
// tracking for subsequent polls is handled inside TelegramAPI.GetUpdates.
func (th *TelegramHandler) processUpdates(ctx context.Context, updates *wideUpdate) {
	for _, update := range updates.Result {
		if update.Message.Chat.Type != "private" {
			continue
		}

		if !strings.HasPrefix(update.Message.Text, "/start ") {
			continue
		}

		token := strings.TrimPrefix(update.Message.Text, "/start ")
		if th.IgnoreToken != nil && th.IgnoreToken(token) {
			continue
		}

		authRequest, ok := th.requests.get(token)
		// an expired request stays in the map until the next cleanup, and the site's check refuses it
		if !ok || time.Now().After(authRequest.expires) {
			err := th.send(ctx, update.Message.Chat.ID, th.ErrorMsg)
			if err != nil {
				th.Logf("failed to notify telegram peer: %v", err)
			}
			continue
		}

		// a missing picture does not block the login, the user gets an identicon instead
		avatarURL, err := th.avatar(ctx, update.Message.Chat.ID)
		if err != nil {
			th.Logf("[WARN] failed to get user avatar, confirming the login without it: %v", err)
			avatarURL = ""
		}

		id := th.ProviderName + "_" + authtoken.HashID(sha1.New(), fmt.Sprint(update.Message.Chat.ID))

		// avatarURL embeds the bot token in its path
		// (https://api.telegram.org/file/bot{TOKEN}/...). Never store it in
		// User.Picture: it would leak through avatar.Proxy.Put logs and, when
		// no avatar saver is configured, into the JWT and on to the client.
		// Fetch the bytes here and hand them to the avatar store directly.
		picture := th.saveTelegramAvatar(ctx, id, avatarURL)

		user := &authtoken.User{
			ID:      id,
			Name:    update.Message.Chat.Name,
			Picture: picture,
		}
		if th.ChatIDAttribute != "" {
			user.SetStrAttr(th.ChatIDAttribute, strconv.FormatInt(update.Message.Chat.ID, 10))
		}

		msg, code := th.SuccessMsg, ""
		if th.RequireCode {
			if code, err = randCode(); err != nil {
				th.Logf("[WARN] failed to make a login code: %v", err)
				continue
			}
		}

		code, ok = th.requests.confirm(token, user, code)
		if th.RequireCode {
			msg = strings.TrimSpace(msg + "\n" + code)
			if !ok { // the request ended meanwhile, a code for it is of no use
				msg = th.ErrorMsg
			}
		}

		if err = th.send(ctx, update.Message.Chat.ID, msg); err != nil {
			reason := err.Error() // of a failed request, it has the address with the text of the message
			if code != "" {
				reason = strings.ReplaceAll(reason, code, "<redacted>")
			}
			th.Logf("failed to notify telegram peer: %s", reason)
		}
	}
}

// botUsername returns the bot's username, asking Telegram for it when Run has not. Concurrent callers wait for
// one answer, and a failed lookup is tried again by the next caller.
func (th *TelegramHandler) botUsername(ctx context.Context) (string, error) {
	th.bot.Lock()
	defer th.bot.Unlock()
	if th.bot.username != "" {
		return th.bot.username, nil
	}
	info, err := th.Telegram.BotInfo(ctx)
	if err != nil {
		return "", err
	}
	th.bot.username = info.Username
	return info.Username, nil
}

// telegramAPI64 is TelegramAPI's GetUpdates, Send and Avatar with 64-bit IDs, which the built-in client implements.
// A Telegram chat ID can need more than 32 bits, more than int holds on a 32-bit platform.
type telegramAPI64 interface {
	getUpdates64(ctx context.Context) (*wideUpdate, error)
	send64(ctx context.Context, id int64, text string) error
	avatar64(ctx context.Context, userID int64) (string, error)
}

// getUpdates fetches the updates, at full width when the client supports it
func (th *TelegramHandler) getUpdates(ctx context.Context) (*wideUpdate, error) {
	if api, ok := th.Telegram.(telegramAPI64); ok {
		return api.getUpdates64(ctx)
	}
	updates, err := th.Telegram.GetUpdates(ctx)
	if err != nil {
		return nil, err
	}
	return updates.wide(), nil
}

// send sends text to the chat id, at full width when the client supports it
func (th *TelegramHandler) send(ctx context.Context, id int64, text string) error {
	if api, ok := th.Telegram.(telegramAPI64); ok {
		return api.send64(ctx, id, text)
	}
	if int64(int(id)) != id {
		return fmt.Errorf("chat id %d doesn't fit int", id)
	}
	return th.Telegram.Send(ctx, int(id), text)
}

// avatar returns the url of the user's picture, at full width when the client supports it
func (th *TelegramHandler) avatar(ctx context.Context, userID int64) (string, error) {
	if api, ok := th.Telegram.(telegramAPI64); ok {
		return api.avatar64(ctx, userID)
	}
	if int64(int(userID)) != userID {
		return "", fmt.Errorf("user id %d doesn't fit int", userID)
	}
	return th.Telegram.Avatar(ctx, int(userID))
}

// addToken adds token
func (th *TelegramHandler) addToken(token string, expires time.Time) error {
	if !th.requests.set(token, tgAuthRequest{expires: expires}) {
		return fmt.Errorf("run goroutine is not running")
	}
	return nil
}

// maxWrongCodes is the number of wrong codes that ends a login request
const maxWrongCodes = 5

// checkCode compares the code from the site with the one the bot sent. A missing code doesn't count as a wrong one,
// as the site checks the token without it until the user confirms the login.
func (th *TelegramHandler) checkCode(token, code string) (status int, err error) {
	if !th.RequireCode {
		return http.StatusOK, nil
	}
	if code == "" {
		return http.StatusForbidden, errors.New("code is required")
	}

	match, found := th.requests.matchCode(token, code)
	if !found {
		return http.StatusNotFound, errors.New("request is not found")
	}
	if !match {
		return http.StatusForbidden, errors.New("wrong code")
	}
	return http.StatusOK, nil
}

// randCode makes a code of six digits
func randCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", fmt.Errorf("can't get random: %w", err)
	}
	return fmt.Sprintf("%06d", n), nil
}

// checkToken returns the confirmed user for a known token, or an error if the
// request is missing, expired, or has not been verified yet.
func (th *TelegramHandler) checkToken(token string) (*authtoken.User, error) {
	authRequest, ok := th.requests.get(token)
	if !ok {
		return nil, fmt.Errorf("request is not found")
	}

	if time.Now().After(authRequest.expires) {
		th.requests.take(token)
		return nil, fmt.Errorf("request expired")
	}

	if authRequest.user == nil {
		return nil, fmt.Errorf("request is not verified yet")
	}

	return authRequest.user, nil
}

// Logf logs with the handler's logger, a handler built without one logs nothing
func (th *TelegramHandler) Logf(format string, args ...any) {
	if th.L != nil {
		th.L.Logf(format, args...)
	}
}

// Name of the provider
func (th *TelegramHandler) Name() string { return th.ProviderName }

// String representation of the provider
func (th *TelegramHandler) String() string { return th.Name() }

// Default token lifetime. Changed in tests
var tgAuthRequestLifetime = time.Minute * 10

// LoginHandler generates and verifies login requests
func (th *TelegramHandler) LoginHandler(w http.ResponseWriter, r *http.Request) {
	queryToken := r.URL.Query().Get("token")
	if queryToken == "" {
		// GET /login (No token supplied)
		// generate and send token
		token, err := randToken()
		if err != nil {
			rest.SendErrorJSON(w, r, th.L, http.StatusInternalServerError, err, "failed to generate code")
			return
		}

		err = th.addToken(token, time.Now().Add(tgAuthRequestLifetime))
		if err != nil {
			rest.SendErrorJSON(w, r, th.L, http.StatusInternalServerError, err, "failed to process login request")
			return
		}

		// the username is not set yet if Run was not used
		username, err := th.botUsername(r.Context())
		if err != nil {
			rest.SendErrorJSON(w, r, th.L, http.StatusInternalServerError, err, "failed to fetch bot username")
			return
		}

		rest.RenderJSON(w, struct {
			Token string `json:"token"`
			Bot   string `json:"bot"`
		}{token, username})

		return
	}

	// GET /login?token=blah
	authUser, err := th.checkToken(queryToken)
	if err != nil {
		rest.SendErrorJSON(w, r, nil, http.StatusNotFound, err, err.Error())
		return
	}
	status, err := th.checkCode(queryToken, r.URL.Query().Get("code"))
	if err != nil {
		rest.SendErrorJSON(w, r, nil, status, err, err.Error())
		return
	}

	// when saveTelegramAvatar already populated Picture with a local proxy
	// URL, skip the URL-fetching avatar pipeline. Letting setAvatar run
	// here would have it call Proxy.Put which re-fetches Picture; in
	// split-DNS / unreachable-internal-Opts.URL deployments that fetch
	// fails and the identicon fallback would silently overwrite the
	// stored Telegram bytes with an identicon at the same store path.
	u := *authUser
	if u.Picture == "" {
		u, err = setAvatar(r.Context(), th.AvatarSaver, *authUser, &http.Client{Timeout: 5 * time.Second})
		if err != nil {
			rest.SendErrorJSON(w, withoutQuery(r), th.L, http.StatusInternalServerError, err, "failed to save avatar to proxy")
			return
		}
	}

	claims := authtoken.Claims{
		User: &u,
		RegisteredClaims: jwt.RegisteredClaims{
			Audience:  []string{r.URL.Query().Get("site")},
			ID:        queryToken,
			Issuer:    th.ProviderName,
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(30 * time.Minute)),
			NotBefore: jwt.NewNumericDate(time.Now().Add(-1 * time.Minute)),
		},
		SessionOnly: false, // TODO review?
		AuthProvider: &authtoken.AuthProvider{
			Name: th.ProviderName,
		},
	}

	// remove the request before the sign-in and not after it, so only one of simultaneous calls gets it
	authRequest, ok := th.requests.take(queryToken)
	if !ok {
		err := errors.New("request is not found")
		rest.SendErrorJSON(w, r, nil, http.StatusNotFound, err, err.Error())
		return
	}

	// a failed Set puts the same user back, so ClaimsUpd must not change its attributes in place
	u.Attributes = maps.Clone(u.Attributes)
	if _, err := th.TokenService.Set(w, claims); err != nil {
		th.requests.set(queryToken, authRequest) // the browser can try again
		rest.SendErrorJSON(w, withoutQuery(r), th.L, http.StatusInternalServerError, err, "failed to set token")
		return
	}

	rest.RenderJSON(w, claims.User)
}

// AuthHandler does nothing since we don't have any callbacks
func (th *TelegramHandler) AuthHandler(_ http.ResponseWriter, _ *http.Request) {}

// LogoutHandler - GET /logout
func (th *TelegramHandler) LogoutHandler(w http.ResponseWriter, _ *http.Request) {
	th.TokenService.Reset(w)
}

// telegramAvatarClientProvider is the optional capability that lets the avatar download reuse the
// client the API was built with, rather than a default one that would drop custom CA, client
// certificates, redirect policy and proxy settings.
type telegramAvatarClientProvider interface {
	avatarHTTPClient() *http.Client
}

// avatarContentSaver matches the optional method on AvatarSaver implementations
// that can store already-fetched bytes (avatar.Proxy provides one). Used by the
// Telegram provider to avoid passing a bot-token-bearing URL through the
// URL-fetching avatar pipeline.
type avatarContentSaver interface {
	PutContent(userID string, content io.Reader) (string, error)
}

// saveTelegramAvatar fetches the avatar bytes from a bot-token-bearing Telegram
// URL and stores them via th.AvatarSaver, returning a clean local proxy URL.
// The bot URL is consumed entirely inside this function so it never reaches
// User.Picture, JWT claims, or any debug log of the user object. Returns ""
// when the avatar cannot be saved (no URL, no compatible saver, or fetch
// failure) — the caller treats that as "no picture" and the avatar pipeline
// falls back to identicon as usual.
func (th *TelegramHandler) saveTelegramAvatar(ctx context.Context, userID, avatarURL string) string {
	if avatarURL == "" {
		return ""
	}
	// guard against typed-nil *avatar.Proxy. auth.go skips initializing
	// res.avatarProxy when Opts.AvatarStore is unset, so AvatarSaver can be
	// a non-nil interface wrapping a nil *avatar.Proxy. The type assertion
	// below would still succeed (interface satisfaction is structural), but
	// PutContent on a nil receiver panics on the first p.Store deref.
	if th.AvatarSaver == nil || th.AvatarSaver == (*avatar.Proxy)(nil) {
		th.Logf("[WARN] telegram avatar dropped: AvatarSaver is not configured")
		return ""
	}
	saver, ok := th.AvatarSaver.(avatarContentSaver)
	if !ok {
		// fallback intentionally drops the picture rather than expose the bot
		// token; warn so operators can wire a content-aware saver if they want
		// telegram avatars saved
		th.Logf("[WARN] telegram avatar dropped: configured AvatarSaver does not support direct content save")
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, avatarURL, http.NoBody)
	if err != nil {
		th.Logf("[WARN] telegram avatar fetch request build failed: %v", redactBotURLInErr(err))
		return ""
	}
	client := &http.Client{Timeout: 5 * time.Second}
	// only an API pointed at a caller-supplied base carries a client for this. NewTelegramAPI
	// leaves it nil and keeps the default above, which is the transport those callers have always
	// had here; *tgAPI satisfies the interface either way, so the nil is the signal, not the
	// assertion
	if provider, ok := th.Telegram.(telegramAvatarClientProvider); ok {
		if supplied := provider.avatarHTTPClient(); supplied != nil {
			client = supplied
		}
	}
	// the cap is applied through the context so the client's Transport, CheckRedirect and Jar
	// survive, which building a fresh http.Client with a Timeout would discard
	avatarCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resp, err := noRedirect(client).Do(req.WithContext(avatarCtx))
	if err != nil {
		th.Logf("[WARN] telegram avatar fetch failed: %v", redactBotURLInErr(err))
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		th.Logf("[WARN] telegram avatar fetch returned status %d", resp.StatusCode)
		return ""
	}
	// cap body size to protect PutContent from an unbounded upstream response.
	// Telegram caps photos at 5 MiB; 10 MiB is generous headroom while still
	// bounding worst-case memory.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTelegramAvatarSize+1))
	if err != nil {
		th.Logf("[WARN] telegram avatar read failed: %v", err)
		return ""
	}
	if int64(len(body)) > maxTelegramAvatarSize {
		th.Logf("[WARN] telegram avatar dropped: body exceeds %d bytes", maxTelegramAvatarSize)
		return ""
	}
	picture, err := saver.PutContent(userID, bytes.NewReader(body))
	if err != nil {
		th.Logf("[WARN] telegram avatar save failed: %v", err)
		return ""
	}
	return picture
}

const maxTelegramAvatarSize = 10 << 20
