package provider

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-pkgz/rest"
	"github.com/golang-jwt/jwt/v5"

	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/logger"
	"github.com/go-pkgz/auth/v2/token"
)

// VerifyHandler implements non-oauth2 provider authorizing users with some confirmation.
// can be email, IM or anything else implementing Sender interface
//
// Identity caveat: the local user id returned to the application is derived
// from the verified address (ProviderName + "_" + hex sha1 of the address). The
// confirmation round-trip proves current control of the address at login
// time; it does not guarantee a stable+unique identity over time. The owner
// of an address can change without the address changing — employer
// offboarding, lapsed free-mail accounts, and recycled domains all hand
// control of an address to the next person who claims it. Integrators that
// need stable identity should map the verified address to a server-side
// immutable user id at first successful verify and key their records on
// that id, not on the value returned here. See the "Email-as-identity
// caveat" section of the README for guidance.
type VerifyHandler struct {
	logger.L
	ProviderName string
	TokenService VerifTokenService
	Issuer       string
	AvatarSaver  AvatarSaver
	Sender       Sender
	Template     string
	UseGravatar  bool

	// URL is the service's own root URL; its host is always permitted as
	// a "from" redirect target. Optional but recommended.
	URL string
	// AllowedRedirectHosts lists additional hostnames permitted as "from"
	// redirect targets. Setting this field enables host validation: the
	// host of URL is always implicit, and any other host must appear
	// here. Nil disables validation and preserves legacy permissive
	// behavior — any non-empty "from" value is honored.
	AllowedRedirectHosts token.AllowedHosts

	// ConfirmationStore enforces one-shot consumption of confirmation tokens.
	// When non-nil, a token cannot be redeemed twice within its TTL window.
	// Leave nil to keep the legacy behavior (token replayable until expiry).
	ConfirmationStore VerifConfirmationStore
}

// VerifConfirmationStore tracks consumed confirmation tokens to prevent replay.
// Implementations must be safe for concurrent use.
type VerifConfirmationStore interface {
	// MarkUsed records key as consumed and returns alreadyUsed=true if it was
	// already recorded. The implementation MUST retain the marker for at
	// least the supplied ttl, or return a non-nil err if it cannot --
	// dropping a marker before its ttl while the underlying JWT is still
	// valid reopens the replay window the store is meant to close. err
	// signals a backend failure (network, disk, capacity, etc.); callers
	// MUST treat a non-nil err as fail-closed (reject the redemption).
	//
	// Adapter authors: do NOT embed key (or any caller-supplied data) in
	// returned errors. The handler logs err on the fail-closed branch, and
	// although key is only a SHA-256 of the signed part of the token, it
	// still uniquely identifies the live, unredeemed JWT in log
	// destinations. Wrap the underlying backend error with a generic
	// description (e.g. "redis SET failed: %w") instead.
	MarkUsed(key string, ttl time.Duration) (alreadyUsed bool, err error)
}

// VerifConfirmationStoreFunc is an adapter to use ordinary functions as
// VerifConfirmationStore, mirroring the SenderFunc / token.AllowedHostsFunc
// house pattern for closure-based config.
type VerifConfirmationStoreFunc func(key string, ttl time.Duration) (alreadyUsed bool, err error)

// MarkUsed calls f(key, ttl) to implement VerifConfirmationStore.
func (f VerifConfirmationStoreFunc) MarkUsed(key string, ttl time.Duration) (bool, error) {
	return f(key, ttl)
}

// NewInMemoryVerifStore returns a process-local default VerifConfirmationStore.
// Suitable for a single instance, but a restart empties it, so a token redeemed
// before the restart can be redeemed again until it expires. Multi-instance deployments behind
// a load balancer MUST supply a shared backend (e.g. Redis) -- otherwise an
// attacker who lands on a different instance from the legitimate user can
// replay the token there. The default's failure is silent: the request
// completes normally and no log indicates the protection was bypassed.
func NewInMemoryVerifStore() VerifConfirmationStore {
	return &inMemoryVerifStore{used: make(map[string]time.Time)}
}

type inMemoryVerifStore struct {
	mu          sync.Mutex
	used        map[string]time.Time // key -> expiry
	insertCount int
}

// inMemoryVerifStoreSweepEvery is the in-memory store's amortization cadence.
// Walking the whole map on every redemption is O(n) under a single mutex,
// which serializes the hot path. Sweeping every N inserts removes all
// entries expired by then, without holding the lock through a full walk on
// most calls. Declared as a var rather than a const so tests can lower it to exercise the sweep branch.
var inMemoryVerifStoreSweepEvery = 256

func (s *inMemoryVerifStore) MarkUsed(key string, ttl time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if exp, ok := s.used[key]; ok && exp.After(now) {
		return true, nil
	}
	// amortized eviction: walk the map only every Nth insert, not on every
	// hot-path call. The lookup above already rejects unexpired duplicates,
	// so worst-case staleness is bounded by N inserts between sweeps.
	s.insertCount++
	if s.insertCount >= inMemoryVerifStoreSweepEvery {
		s.insertCount = 0
		for k, exp := range s.used {
			if !exp.After(now) {
				delete(s.used, k)
			}
		}
	}
	s.used[key] = now.Add(ttl)
	return false, nil
}

// confirmationKey hashes the signed header.payload part of a parsed token, so the store key length
// is bounded and the map doesn't retain the token itself. The signature segment is left out: the
// base64 decoder ignores line breaks and the spare bits of the last character, so many spellings
// of one signature verify, while the signed part has to match byte for byte. Only a token of three
// segments is cut: a custom VerifTokenService may issue dotted tokens of another shape, and those
// would share a key whenever they differ only after the last dot.
func confirmationKey(rawToken string) string {
	signed := rawToken
	if strings.Count(rawToken, ".") == 2 {
		signed = rawToken[:strings.LastIndexByte(rawToken, '.')]
	}
	sum := sha256.Sum256([]byte(signed))
	return hex.EncodeToString(sum[:])
}

// scrubTokenFromRequest returns a shallow clone of r with the "token" query
// parameter replaced by "<redacted>". rest.SendErrorJSON logs r.URL, and the
// fail-closed branches in LoginHandler can fire while the confirmation JWT is
// still live (the store may not have recorded consumption) -- a single log line
// can equal an unredeemed magic link without this scrub.
func scrubTokenFromRequest(r *http.Request) *http.Request {
	if r == nil || r.URL == nil || r.URL.Query().Get("token") == "" {
		return r
	}
	rc := r.Clone(r.Context())
	q := rc.URL.Query()
	q.Set("token", "<redacted>")
	rc.URL.RawQuery = q.Encode()
	return rc
}

// Sender defines interface to deliver a verification message (email, IM, or anything else).
type Sender interface {
	Send(address, text string) error
}

// ContextSender is an optional extension of Sender. A Sender implementing it gets the request context,
// so the delivery is bound to the request instead of running until the transport times out on its own.
type ContextSender interface {
	SendContext(ctx context.Context, address, text string) error
}

// SenderFunc type is an adapter to allow the use of ordinary functions as Sender.
type SenderFunc func(address, text string) error

// Send calls f(address,text) to implement Sender interface
func (f SenderFunc) Send(address, text string) error {
	return f(address, text)
}

// send delivers the message, passing ctx to senders which accept it
func (e VerifyHandler) send(ctx context.Context, address, text string) error {
	if s, ok := e.Sender.(ContextSender); ok {
		return s.SendContext(ctx, address, text)
	}
	return e.Sender.Send(address, text)
}

// VerifTokenService defines interface accessing tokens
type VerifTokenService interface {
	Token(claims token.Claims) (string, error)
	Parse(tokenString string) (claims token.Claims, err error)
	IsExpired(claims token.Claims) bool
	Set(w http.ResponseWriter, claims token.Claims) (token.Claims, error)
	Reset(w http.ResponseWriter)
}

// VerifLinkTokenState marks the confirmation token a message template gets as {{.LinkToken}}, in the
// handshake state. It signs in like {{.Token}} and is redeemed apart from it, so a message can carry
// one token in a link and the other to be typed or pasted, and opening the link in some other browser
// does not use up the one the reader still has. Each is one-shot on its own, so a message carrying
// both allows a second sign-in until the unused one expires. An application serving the link can
// refuse every other token by this mark.
const VerifLinkTokenState = "link"

// Name of the handler
func (e VerifyHandler) Name() string { return e.ProviderName }

// LoginHandler gets name and address from query, makes confirmation token and sends it to user.
// In case if confirmation token presented in the query uses it to create auth token, see Redeem.
func (e VerifyHandler) LoginHandler(w http.ResponseWriter, r *http.Request) {
	if e.L == nil { // a handler built without AddVerifProvider may have none
		e.L = logger.NoOp
	}

	// GET /login?site=site&user=name&address=someone@example.com
	tkn := r.URL.Query().Get("token")
	if tkn == "" { // no token, ask confirmation via email
		e.sendConfirmation(w, r)
		return
	}

	// confirmation token presented
	// GET /login?token=confirmation-jwt&sess=1
	claims, from, fail := e.redeem(r.Context(), tkn, sessionOnlyFromRequest(r))
	if fail != nil {
		// the token can still be live, here or for what it was made for, so the logged URL goes without it
		rest.SendErrorJSON(w, scrubTokenFromRequest(r), e.L, fail.status, fail.err, fail.details)
		return
	}

	if _, err := e.TokenService.Set(w, claims); err != nil {
		rest.SendErrorJSON(w, scrubTokenFromRequest(r), e.L, http.StatusInternalServerError, err, "failed to set token")
		return
	}
	Params{L: e.L, URL: e.URL, AllowedRedirectHosts: e.AllowedRedirectHosts}.redirectBack(w, r, claims.User, from)
}

// ErrConfirmationRefused is what Redeem reports for a token that signs nobody in: malformed, expired, made for
// something else, used already, or impossible to check as the secret or the allowed audiences can't be read. Any
// other error of Redeem is a failure on this side, such as an avatar store that does not answer.
var ErrConfirmationRefused = errors.New("confirmation token refused")

// ErrConfirmationStore is what Redeem reports when the store of used confirmations fails.
var ErrConfirmationStore = errors.New("confirmation token store unavailable")

// Redeem uses up a confirmation token and returns the claims of the session it signs in to. It is for an application
// that takes the token on a page of its own; LoginHandler does the same for a token in the query. The session starts
// when the caller passes the claims to TokenService.Set. sessionOnly makes its cookies session cookies, the token
// expires as usual.
//
// ClaimsUpd has not run on the claims yet, Set applies it. To refuse a user by what ClaimsUpd sets, such as a
// blocked mark, check the claims Set returns before any of the headers it wrote reach the browser.
//
// The session-only choice and the "from" address stored in the token are neither used nor returned. TokenService.Parse
// gives both, but nothing has checked "from" against AllowedRedirectHosts.
//
// Consumption is final when ConfirmationStore is configured: the token is
// marked used before any further side effects (avatar fetch, token issuance),
// so a transient downstream failure burns the token and the user must request
// a new confirmation email rather than retry the same link. This trade-off
// keeps the replay check atomic with the security boundary.
func (e VerifyHandler) Redeem(ctx context.Context, confirmation string, sessionOnly bool) (token.Claims, error) {
	claims, _, fail := e.redeem(ctx, confirmation, sessionOnly)
	if fail != nil {
		return token.Claims{}, fail
	}
	return claims, nil
}

// confirmationError is why a confirmation token made no session, and what LoginHandler answers then
type confirmationError struct {
	status  int
	err     error
	details string
	kind    error // ErrConfirmationRefused or ErrConfirmationStore, nil for any other failure
}

func (c *confirmationError) Error() string { return fmt.Sprintf("%s: %v", c.details, c.err) }

func (c *confirmationError) Unwrap() error { return c.err }

// Is makes the error match its kind
func (c *confirmationError) Is(target error) bool { return c.kind != nil && target == c.kind }

// redeem is Redeem that also returns the address the login was asked to go back to, which nothing has checked yet
func (e VerifyHandler) redeem(ctx context.Context, confirmation string, sessionOnly bool) (session token.Claims, from string, fail *confirmationError) {
	refuse := func(status int, err error, details string) (token.Claims, string, *confirmationError) {
		return token.Claims{}, "", &confirmationError{status: status, err: err, details: details, kind: ErrConfirmationRefused}
	}
	failed := func(status int, err error, details string) (token.Claims, string, *confirmationError) {
		return token.Claims{}, "", &confirmationError{status: status, err: err, details: details}
	}

	confClaims, err := e.TokenService.Parse(confirmation)
	if err == nil {
		err = e.checkConfirmation(confClaims)
	}
	if err != nil {
		return refuse(http.StatusForbidden, err, "failed to verify confirmation token")
	}

	alreadyUsed, err := e.markUsed(confirmation, confClaims)
	if err != nil {
		// fail-closed: a backend outage must not let attackers replay tokens. The store may have failed
		// before or after recording the use, so the token can still be live
		return token.Claims{}, "", &confirmationError{status: http.StatusForbidden, err: err,
			details: "confirmation token store unavailable", kind: ErrConfirmationStore}
	}
	if alreadyUsed {
		return refuse(http.StatusForbidden, errors.New("token already used"), "confirmation token already consumed")
	}

	// the user name may contain the separator, the address follows its last occurrence
	user, address, found := cutLast(confClaims.Handshake.ID, "::")
	if !found {
		return refuse(http.StatusBadRequest, errors.New(confClaims.Handshake.ID), "invalid handshake token")
	}

	u := token.User{
		Name: user,
		// plain sha1, not token.HashID: HashID passes 40-hex input through, so an address spelling
		// the hash of another address would take that user's id
		ID: e.ProviderName + "_" + fmt.Sprintf("%x", sha1.Sum([]byte(address))),
	}
	// try to get gravatar for email
	if e.UseGravatar && strings.Contains(address, "@") { // TODO: better email check to avoid silly hits to gravatar api
		if picURL, e := avatar.GetGravatarURLContext(ctx, address); e == nil {
			u.Picture = picURL
		}
	}

	if u, err = setAvatar(ctx, e.AvatarSaver, u, &http.Client{Timeout: 5 * time.Second}); err != nil {
		return failed(http.StatusInternalServerError, err, "failed to save avatar to proxy")
	}

	claims, err := sessionClaims(&u, e.ProviderName, e.Issuer, confClaims.Audience)
	if err != nil {
		return failed(http.StatusInternalServerError, err, "can't make token id")
	}
	claims.SessionOnly = sessionOnly
	return claims, confClaims.Handshake.From, nil
}

// checkConfirmation tells why the claims of a valid token are no confirmation to sign in with
func (e VerifyHandler) checkConfirmation(claims token.Claims) error {
	if e.TokenService.IsExpired(claims) {
		return errors.New("expired")
	}

	// IsExpired reports only an exp in the past, and a token without one would stay redeemable each
	// time its one-minute replay marker lapsed
	if claims.ExpiresAt == nil {
		return errors.New("no expiry")
	}

	// only a handshake token carrying this provider's name may sign someone in. Other tokens are
	// signed with the same secret, including handshake tokens of the same user::address shape that
	// an application mails for its own purposes, and none of them prove the holder received this
	// provider's confirmation.
	if claims.Handshake == nil || claims.AuthProvider == nil || claims.AuthProvider.Name != e.ProviderName {
		return fmt.Errorf("not a %s confirmation token", e.ProviderName)
	}
	return nil
}

// markUsed records the confirmation token as used until it expires, and tells whether it was used before.
// Without a store every token counts as unused
func (e VerifyHandler) markUsed(confirmation string, claims token.Claims) (alreadyUsed bool, err error) {
	// a typed-nil VerifConfirmationStoreFunc is a non-nil interface wrapping a nil func, which
	// would panic at MarkUsed. Treat it as no store configured. Mirrors
	// the AllowedHostsFunc nil-guard in redirect.go.
	if fn, ok := e.ConfirmationStore.(VerifConfirmationStoreFunc); e.ConfirmationStore == nil || ok && fn == nil {
		return false, nil
	}
	ttl := time.Minute
	if remaining := time.Until(claims.ExpiresAt.Time); remaining > 0 {
		ttl = remaining
	}
	return e.ConfirmationStore.MarkUsed(confirmationKey(confirmation), ttl)
}

// GET /login?site=site&user=name&address=someone@example.com
func (e VerifyHandler) sendConfirmation(w http.ResponseWriter, r *http.Request) {

	user, address := r.URL.Query().Get("user"), r.URL.Query().Get("address")
	site := audienceFromRequest(r)

	if user == "" || address == "" {
		rest.SendErrorJSON(w, r, e.L, http.StatusBadRequest, fmt.Errorf("wrong request"), "can't get user and address")
		return
	}

	// the handshake id is user::address, split on its last separator, so only the user may contain one;
	// a leading colon in the address would also move the split
	if strings.Contains(":"+address, "::") {
		rest.SendErrorJSON(w, r, e.L, http.StatusBadRequest, fmt.Errorf("address contains \"::\" or starts with \":\""), "invalid address")
		return
	}

	claims := token.Claims{
		Handshake: &token.Handshake{
			State: "",
			ID:    user + "::" + address,
			// without copying "from" here the redirect validator at the
			// other end has nothing to validate or to redirect to. The
			// docs (and #275) advertise ?from=<url> on the verify login
			// path, but the original sendConfirmation never put it on
			// the handshake JWT, so production verify flows could never
			// honor from at all.
			From: r.URL.Query().Get("from"),
		},
		SessionOnly: sessionOnlyFromRequest(r),
		RegisteredClaims: jwt.RegisteredClaims{
			Audience:  []string{site},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(30 * time.Minute)),
			NotBefore: jwt.NewNumericDate(time.Now().Add(-1 * time.Minute)),
			Issuer:    e.Issuer,
		},
		AuthProvider: &token.AuthProvider{
			Name: e.ProviderName,
		},
	}

	tkn, err := e.TokenService.Token(claims)
	if err != nil {
		rest.SendErrorJSON(w, r, e.L, http.StatusForbidden, err, "failed to make login token")
		return
	}

	// a token for a link differs from the first only by its mark, which is enough for it to be
	// redeemed apart, since the confirmation store keys on the signed part of the token, which holds the mark
	linkClaims := claims
	linkHandshake := *claims.Handshake
	linkHandshake.State = VerifLinkTokenState
	linkClaims.Handshake = &linkHandshake
	linkTkn, err := e.TokenService.Token(linkClaims)
	if err != nil {
		rest.SendErrorJSON(w, r, e.L, http.StatusForbidden, err, "failed to make login token")
		return
	}

	tmpl := msgTemplate
	if e.Template != "" {
		tmpl = e.Template
	}
	emailTmpl, err := template.New("confirm").Parse(tmpl)
	if err != nil {
		rest.SendErrorJSON(w, r, e.L, http.StatusInternalServerError, err, "can't parse confirmation template")
		return
	}

	tmplData := struct {
		User      string
		Address   string
		Token     string
		LinkToken string
		Site      string
		URL       string
	}{
		User:      trim(user),
		Address:   trim(address),
		Token:     tkn,
		LinkToken: linkTkn,
		Site:      trim(site),
		URL:       strings.TrimSuffix(e.URL, "/"),
	}
	buf := bytes.Buffer{}
	if err = emailTmpl.Execute(&buf, tmplData); err != nil {
		rest.SendErrorJSON(w, r, e.L, http.StatusInternalServerError, err, "can't execute confirmation template")
		return
	}

	if err := e.send(r.Context(), address, buf.String()); err != nil {
		rest.SendErrorJSON(w, r, e.L, http.StatusInternalServerError, err, "failed to send confirmation")
		return
	}

	rest.RenderJSON(w, rest.JSON{"user": user, "address": address})
}

// AuthHandler is a no-op for verify login — the flow has no provider callback.
func (e VerifyHandler) AuthHandler(http.ResponseWriter, *http.Request) {}

// LogoutHandler - GET /logout
func (e VerifyHandler) LogoutHandler(w http.ResponseWriter, _ *http.Request) {
	e.TokenService.Reset(w)
}

var msgTemplate = `
Confirmation for {{.User}} {{.Address}}, site {{.Site}}

Token: {{.Token}}
`

func trim(inp string) string {
	res := strings.NewReplacer("\r", "", "\n", "").Replace(inp)
	res = strings.TrimSpace(res)
	if len(res) > 128 {
		return res[:128]
	}
	return res
}

// cutLast slices s around the last instance of sep, returning the text before and after it
func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}
