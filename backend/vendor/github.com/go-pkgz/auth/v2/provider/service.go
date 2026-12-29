package provider

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/token"
)

// localBindAddr returns the listen address for the dev oauth and custom-server
// helpers. Both servers are intended for local development and embedded
// flows; the historical default ":port" listened on every interface, which
// silently exposed the dev OAuth UI to anyone on the LAN. Default the bind
// to 127.0.0.1; callers that explicitly want a non-loopback bind can pass
// a hostname (e.g. "0.0.0.0" or a specific IP) via Provider.Host (dev) or
// the URL host (custom-server).
func localBindAddr(host, port string) string {
	if host == "" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

const (
	urlLoginSuffix    = "/login"
	urlCallbackSuffix = "/callback"
	urlLogoutSuffix   = "/logout"
)

// Service represents oauth2 provider. Adds Handler method multiplexing login, auth and logout requests
type Service struct {
	Provider
}

// NewService makes service for given provider
func NewService(p Provider) Service {
	return Service{Provider: p}
}

// AvatarSaver defines minimal interface to save avatar
type AvatarSaver interface {
	Put(u token.User, client *http.Client) (avatarURL string, err error)
}

// TokenService defines interface accessing tokens
type TokenService interface {
	Parse(tokenString string) (claims token.Claims, err error)
	Set(w http.ResponseWriter, claims token.Claims) (token.Claims, error)
	Get(r *http.Request) (claims token.Claims, token string, err error)
	Reset(w http.ResponseWriter)
}

// Provider defines interface for auth handler
type Provider interface {
	Name() string
	LoginHandler(w http.ResponseWriter, r *http.Request)
	AuthHandler(w http.ResponseWriter, r *http.Request)
	LogoutHandler(w http.ResponseWriter, r *http.Request)
}

// Handler dispatches login, callback, and logout requests to the underlying provider.
func (p Service) Handler(w http.ResponseWriter, r *http.Request) {

	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if strings.HasSuffix(r.URL.Path, urlLoginSuffix) {
		p.LoginHandler(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, urlCallbackSuffix) {
		p.AuthHandler(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, urlLogoutSuffix) {
		p.LogoutHandler(w, r)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func userDataLogSummary(data UserData) string {
	keys := slices.Sorted(maps.Keys(data))
	return fmt.Sprintf("keys=%v", keys)
}

func userLogSummary(u token.User) string {
	attrs := slices.Sorted(maps.Keys(u.Attributes))
	return fmt.Sprintf("id=%q name=%q picture=%t email=%t attrs=%v role=%t audience=%t",
		u.ID, u.Name, u.Picture != "", u.Email != "", attrs, u.Role != "", u.Audience != "")
}

// setAvatar saves avatar and puts proxied URL to u.Picture. When ctx has a deadline, fetching the picture may take
// half of the time left, so the sign-in it is part of can finish within the deadline with an identicon instead.
func setAvatar(ctx context.Context, ava AvatarSaver, u token.User, client *http.Client) (token.User, error) {
	if ava == nil || ava == (*avatar.Proxy)(nil) {
		return u, nil // empty AvatarSaver ok, just skipped
	}
	if deadline, ok := ctx.Deadline(); ok {
		budget := max(time.Until(deadline)/2, time.Millisecond) // zero would mean no timeout at all
		if client == nil {
			client = http.DefaultClient
		}
		if client.Timeout == 0 || budget < client.Timeout {
			c := *client
			c.Timeout = budget
			client = &c
		}
	}
	avatarURL, e := ava.Put(u, client)
	if e != nil {
		return u, fmt.Errorf("failed to save avatar for: %w", e)
	}
	u.Picture = avatarURL
	return u, nil
}

func sessionOnlyFromRequest(r *http.Request) bool {
	return sessionOnlyFromQuery(r.URL.Query())
}

// sessionOnlyFromQuery honors both "session" and its legacy alias "sess".
func sessionOnlyFromQuery(query url.Values) bool {
	for _, name := range []string{"session", "sess"} {
		if v := query.Get(name); v != "" {
			return v != "0"
		}
	}
	return false
}

// withoutQuery returns a copy of r without the query, to log a request whose query can carry credentials
func withoutQuery(r *http.Request) *http.Request {
	cr := *r
	u := *r.URL
	u.RawQuery = ""
	cr.URL = &u
	return &cr
}

// maxHandshakeCookies caps how many JWT cookies handshakeFromCookie reads one by one in one request
const maxHandshakeCookies = 8

// handshakeFromCookie reads the handshake token from the JWT cookie only, ignoring the JWT query
// parameter and header that TokenService.Get would otherwise prefer. With several JWT cookies Get can
// return a session that hides the handshake of the named provider behind it, so token.Service, whose
// cookie name is known, is then asked for each cookie alone. Without such a handshake the first answer
// of Get stands, and the caller has to check the claims with isHandshakeFor
func handshakeFromCookie(svc TokenService, r *http.Request, provider string) (token.Claims, error) {
	cr := r.Clone(r.Context())
	cr.URL.RawQuery = ""
	cr.Header = http.Header{"Cookie": r.Header.Values("Cookie")}
	claims, err := unexpiredClaims(svc, cr)
	if err == nil && isHandshakeFor(claims, provider) {
		return claims, nil
	}

	ts, ok := svc.(*token.Service)
	if !ok {
		return claims, err
	}
	cookies := r.CookiesNamed(ts.JWTCookieName)
	for _, c := range cookies[:min(len(cookies), maxHandshakeCookies)] {
		cr.Header = http.Header{}
		cr.AddCookie(c)
		if single, e := unexpiredClaims(ts, cr); e == nil && isHandshakeFor(single, provider) {
			return single, nil
		}
	}
	return claims, err
}

// unexpiredClaims returns the claims of Get. Get accepts an expired handshake from a cookie, so an
// expired token is rejected here; a token without exp is accepted
func unexpiredClaims(svc TokenService, r *http.Request) (token.Claims, error) {
	claims, _, err := svc.Get(r)
	if err != nil {
		return token.Claims{}, err
	}
	if exp := claims.ExpiresAt; exp != nil && exp.Unix() > 0 && exp.Before(time.Now()) {
		return token.Claims{}, errors.New("handshake token expired")
	}
	return claims, nil
}

// isHandshakeFor reports whether claims carry a handshake started by the named provider. The state does not prove
// it: the provider that got the state can send the browser to the callback of another one.
func isHandshakeFor(claims token.Claims, name string) bool {
	return name != "" && claims.Handshake != nil && claims.AuthProvider != nil && claims.AuthProvider.Name == name
}

func randToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("can't get random: %w", err)
	}
	s := sha1.New()
	if _, err := s.Write(b); err != nil {
		return "", fmt.Errorf("can't write randoms to sha1: %w", err)
	}
	return fmt.Sprintf("%x", s.Sum(nil)), nil
}
