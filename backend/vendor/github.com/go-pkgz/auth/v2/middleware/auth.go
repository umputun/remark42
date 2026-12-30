// Package middleware provides login middlewares:
// - Auth: adds auth from session and populates user info
// - Trace: populates user info if token presented
// - AdminOnly: restrict access to admin users only
package middleware

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/go-pkgz/auth/v2/logger"
	"github.com/go-pkgz/auth/v2/provider"
	"github.com/go-pkgz/auth/v2/token"
)

// Authenticator is top level auth object providing middlewares
type Authenticator struct {
	logger.L
	JWTService       TokenService
	Providers        []provider.Service
	Validator        token.Validator
	AdminPasswd      string
	BasicAuthChecker BasicAuthFunc
	RefreshCache     RefreshCache
	ErrorHandler     ErrorHandlerFunc // custom error handler for auth failures
}

// RefreshCache defines interface storing and retrieving refreshed tokens
type RefreshCache interface {
	Get(key string) (value token.Claims, ok bool)
	Set(key string, value token.Claims)
}

// TokenService defines interface accessing tokens. On a refresh the middleware passes the claims Set returns
// through JSON before the Validator and the handler see them, so attribute values have the types Get gives
// on a later request: float64 for a number, or json.Number when the claims Get returned for the expired
// token carry one. For a service whose Get decodes numbers as json.Number, a number ClaimsUpd adds to a
// token whose attributes hold none is float64 on the request that refreshes it
type TokenService interface {
	Parse(tokenString string) (claims token.Claims, err error)
	Set(w http.ResponseWriter, claims token.Claims) (token.Claims, error)
	Get(r *http.Request) (claims token.Claims, token string, err error)
	IsExpired(claims token.Claims) bool
	Reset(w http.ResponseWriter)
}

// BasicAuthFunc type is an adapter to allow the use of ordinary functions as BasicAuth.
// The second return parameter `User` need for add user claims into context of request.
// The middleware uses its Attributes map directly, and a map shared by requests can crash the process if one of them
// writes to it, so give each call its own copy. AdminOnly and RBAC call the function again and use the user it returns,
// so a role or a copied attribute changed by UpdateUser before them is lost: put such changes in the function itself.
type BasicAuthFunc func(user, passwd string) (ok bool, userInfo token.User, err error)

// ErrorHandlerFunc type is an adapter to allow custom error handling for auth failures.
// It receives the suggested HTTP status code and the error that caused the auth failure.
// The handler can respond with custom status codes, HTML pages, redirects, or JSON responses.
// Status codes are typically http.StatusUnauthorized (401) for auth failures
// or http.StatusForbidden (403) for permission denied.
type ErrorHandlerFunc func(w http.ResponseWriter, r *http.Request, statusCode int, err error)

// Auth middleware adds auth from session and populates user info
func (a *Authenticator) Auth(next http.Handler) http.Handler {
	return a.auth(true)(next)
}

// Trace middleware doesn't require valid user but if user info presented populates info
func (a *Authenticator) Trace(next http.Handler) http.Handler {
	return a.auth(false)(next)
}

// auth serves a request with its user in the context. A request authenticate refuses is answered by errResponse
// when reqAuth is true, with 401 unless ErrorHandler picks another answer, and served as it came when it is false
func (a *Authenticator) auth(reqAuth bool) func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			withUser, err := a.authenticate(w, r)
			if err == nil {
				h.ServeHTTP(w, withUser)
				return
			}
			if !reqAuth {
				h.ServeHTTP(w, r)
				return
			}
			a.Logf("[DEBUG] auth failed, %v", err)
			a.errResponse(w, r, http.StatusUnauthorized, err)
		})
	}
}

// authenticate returns the request with its user in the context, from basic auth or else from the token.
// It writes cookies to w when it refreshes an expired token. When it refuses the user of a token or can't refresh
// the token, it calls resetCookies, which decides whether the cookies are expired
func (a *Authenticator) authenticate(w http.ResponseWriter, r *http.Request) (*http.Request, error) {
	// use admin user basic auth if enabled but ignore when BasicAuthChecker defined
	if a.BasicAuthChecker == nil && a.basicAdminUser(r) {
		return withAdminUser(r), nil
	}

	// use custom basic auth if BasicAuthChecker defined
	if a.BasicAuthChecker != nil {
		if name, passwd, isBasicAuth := r.BasicAuth(); isBasicAuth {
			ok, user, err := a.BasicAuthChecker(name, passwd)
			if err != nil {
				return nil, fmt.Errorf("basic auth check failed: %w", err)
			}
			if !ok {
				return nil, errors.New("credentials are wrong for basic auth")
			}
			return token.SetUserInfo(r, user), nil
		}
	}

	claims, tkn, err := a.JWTService.Get(r)
	if err != nil {
		return nil, fmt.Errorf("can't get token: %w", err)
	}
	if claims.Handshake != nil { // handshake in token indicates special use cases, not for login
		return nil, fmt.Errorf("invalid kind of token")
	}
	if claims.User == nil {
		return nil, fmt.Errorf("no user info presented in the claim")
	}

	user, err := a.tokenUser(w, r, claims, tkn)
	if err != nil {
		a.resetCookies(w, r, tkn)
		return nil, err
	}
	return token.SetUserInfo(r, user), nil
}

// tokenUser returns the user of the claims Get returned for tkn, refreshed when the token is expired. The Validator
// and the list of providers check the claims as sent before that, so a refused user gets no new cookies, and
// refreshExpiredToken runs the Validator again on the refreshed claims. A failed refresh is an error too.
// A token from the query or a header is never refreshed. Get takes only an unexpired one from there, but it can
// expire while the Validator runs, and the request is then served with the claims as sent
func (a *Authenticator) tokenUser(w http.ResponseWriter, r *http.Request, claims token.Claims, tkn string) (token.User, error) {
	if a.isBlocked(tkn, claims) {
		return token.User{}, fmt.Errorf("user %s/%s blocked", claims.User.Name, claims.User.ID)
	}
	if !a.isProviderAllowed(&claims) {
		return token.User{}, fmt.Errorf("user %s/%s provider is not allowed", claims.User.Name, claims.User.ID)
	}
	if !a.JWTService.IsExpired(claims) || !a.isCookieToken(r) {
		return *claims.User, nil
	}

	refreshed, err := a.refreshExpiredToken(w, claims, tkn)
	if errors.Is(err, errRefreshRejected) {
		return token.User{}, fmt.Errorf("user %s/%s blocked", claims.User.Name, claims.User.ID)
	}
	if err != nil {
		return token.User{}, fmt.Errorf("can't refresh token: %w", err)
	}
	return *refreshed.User, nil
}

// isCookieToken reports whether Get reads the token of the request from a cookie: it takes one from the query or
// a header first. Where a TokenService other than token.Service reads it is unknown, and the result is then true
func (a *Authenticator) isCookieToken(r *http.Request) bool {
	svc, ok := a.JWTService.(*token.Service)
	if !ok {
		return true
	}
	fromQuery := !svc.DisableJWTQuery && r.URL.Query().Get(svc.JWTQuery) != ""
	return !fromQuery && r.Header.Get(svc.JWTHeaderKey) == ""
}

// isBlocked reports whether the Validator, when there is one, refuses the claims
func (a *Authenticator) isBlocked(tkn string, claims token.Claims) bool {
	return a.Validator != nil && !a.Validator.Validate(tkn, claims)
}

// isProviderAllowed checks if the provider named in the token is registered. Tokens made before their provider
// was removed are rejected this way.
//
// A token without a provider name is checked by the user ID, by its part before the first "_". If the name of the
// provider has "_" in it, this is only the start of the name.
func (a *Authenticator) isProviderAllowed(claims *token.Claims) bool {
	// TODO: remove this read when old tokens expire and all new tokens have a provider name in them
	name, _, _ := strings.Cut(claims.User.ID, "_")
	if claims.AuthProvider != nil && claims.AuthProvider.Name != "" {
		name = claims.AuthProvider.Name
	}
	for _, p := range a.Providers {
		if p.Name() == name {
			return true
		}
	}
	return false
}

// errRefreshRejected is returned by refreshExpiredToken when the Validator refuses the refreshed claims
var errRefreshRejected = errors.New("refreshed claims rejected")

// refreshExpiredToken makes a new token with passed claims. The refresh runs ClaimsUpd, which can change
// what the Validator decides, so the Validator checks the refreshed claims, with the token string of
// the request, before the new cookies reach w. Refused claims are neither written nor cached
func (a *Authenticator) refreshExpiredToken(w http.ResponseWriter, claims token.Claims, tkn string) (token.Claims, error) {

	if cached, ok, err := a.cachedClaims(tkn); ok || err != nil {
		return cached, err
	}

	claims.ExpiresAt = nil // this will cause now+duration for refreshed token
	hw := &headerWriter{header: w.Header().Clone()}
	if hw.header == nil {
		hw.header = http.Header{}
	}
	// how Get decodes numbers, read before Set, whose ClaimsUpd can change the user of claims in place
	numbers := hasNumber(claims)
	c, err := a.JWTService.Set(hw, claims) // set changes token
	if err != nil {
		return token.Claims{}, err
	}
	if c, err = decodedClaims(c, numbers); err != nil {
		return token.Claims{}, fmt.Errorf("can't read refreshed claims: %w", err)
	}
	if c.User == nil {
		return token.Claims{}, fmt.Errorf("no user info in the refreshed claims")
	}
	if len(c.Audience) == 1 { // as Get does for a token it reads
		c.User.Audience = c.Audience[0]
	}
	if a.isBlocked(tkn, c) {
		return token.Claims{}, errRefreshRejected
	}
	var stored token.Claims
	if a.RefreshCache != nil {
		// the cache keeps a copy apart from the one this request goes on with
		if stored, err = decodedClaims(c, numbers); err != nil {
			return token.Claims{}, fmt.Errorf("can't copy refreshed claims: %w", err)
		}
	}
	// the headers as Set left them, as if it had written to w
	dst := w.Header()
	clear(dst)
	maps.Copy(dst, hw.header)

	if a.RefreshCache != nil {
		a.RefreshCache.Set(tkn, stored)
	}

	a.Logf("[DEBUG] token refreshed for %s", claims.User.ID)
	return c, nil
}

// cachedClaims returns the claims an earlier request refreshed the same token to, which saves concurrent
// requests a refresh each. It is a copy per request, as UpdateUser and handlers change user attributes. ok is
// false without an entry and for an expired one, which is refreshed again
func (a *Authenticator) cachedClaims(tkn string) (claims token.Claims, ok bool, err error) {
	if a.RefreshCache == nil {
		return token.Claims{}, false, nil
	}
	stored, ok := a.RefreshCache.Get(tkn)
	if !ok || a.JWTService.IsExpired(stored) {
		return token.Claims{}, false, nil
	}
	if claims, err = decodedClaims(stored, hasNumber(stored)); err != nil {
		return token.Claims{}, false, fmt.Errorf("can't read cached claims: %w", err)
	}
	if a.isBlocked(tkn, claims) {
		return token.Claims{}, false, errRefreshRejected
	}
	return claims, true, nil
}

// decodedClaims returns the claims as a later request reads them from the token, through JSON. ClaimsUpd
// may have put in values of other types than JSON gives back, an int for a number or a []string for a
// list, and the Validator and the handler see the decoded types on every other request. With numbers set,
// a number is decoded as json.Number, for a TokenService whose Get gives attributes so; the caller sets it
// when the claims Get returned carry one, as the claims ClaimsUpd returns say nothing of how Get decodes.
// So for such a service a number ClaimsUpd adds to a token whose attributes hold none comes out as float64
// on the request that refreshes it. The result shares nothing with c, so a user ClaimsUpd shares is left alone
func decodedClaims(c token.Claims, numbers bool) (token.Claims, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return token.Claims{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if numbers {
		dec.UseNumber()
	}
	res := token.Claims{}
	if err = dec.Decode(&res); err != nil {
		return token.Claims{}, err
	}
	return res, nil
}

// hasNumber reports whether a user attribute of the claims holds a json.Number, at any depth. Only a
// TokenService that decodes numbers so, such as one parsing with jwt's UseJSONNumber, gives one
func hasNumber(c token.Claims) bool {
	if c.User == nil {
		return false
	}
	var walk func(v any) bool
	walk = func(v any) bool {
		switch v := v.(type) {
		case json.Number:
			return true
		case map[string]any:
			for _, e := range v {
				if walk(e) {
					return true
				}
			}
		case []any:
			if slices.ContainsFunc(v, walk) {
				return true
			}
		}
		return false
	}
	return walk(c.User.Attributes)
}

// headerWriter gives TokenService.Set a copy of the response headers, which replace the live ones only
// once the refreshed claims are accepted. Set writes headers only; a body or status written to it is dropped
type headerWriter struct {
	header http.Header
}

func (hw *headerWriter) Header() http.Header         { return hw.header }
func (hw *headerWriter) Write(b []byte) (int, error) { return len(b), nil }
func (hw *headerWriter) WriteHeader(int)             {}

// resetCookies expires the auth cookies before a rejection is answered, but only when the rejected
// token is the request's own session cookie. JWTService.Get reads the token from the query or a header
// before the cookie; a rejected token from there belongs to whoever made the link or the request, and
// clearing the cookies would sign out the user who merely followed it. A request can also carry several
// JWT cookies, as when a site on the parent domain sets its own, and Get can select a later one by the
// XSRF header. For a token Get read from those cookies, they are expired only when the rejected token is
// the first of them: a later one may belong to another site, and Reset would then end this service's
// session while the rejected cookie stays. When the later cookie is this service's own, the request is
// still rejected and its cookies stay. A rejected token from the query or a header that matches any cookie
// expires the cookies, and a TokenService other than token.Service is not checked for the order. Reset
// also sets a text/plain Content-Type, meant for logout responses; here the response belongs to the error
// handler or, under Trace, to the wrapped handler, so the header is put back as it was
func (a *Authenticator) resetCookies(w http.ResponseWriter, r *http.Request, tkn string) {
	fromCookie := false
	for _, c := range r.Cookies() {
		if c.Value != "" && c.Value == tkn {
			fromCookie = true
			break
		}
	}
	if !fromCookie {
		return
	}
	if svc, ok := a.JWTService.(*token.Service); ok && a.isCookieToken(r) {
		if jc := r.CookiesNamed(svc.JWTCookieName); len(jc) > 1 && jc[0].Value != tkn {
			return
		}
	}
	ct, had := w.Header()["Content-Type"]
	a.JWTService.Reset(w)
	if had {
		w.Header()["Content-Type"] = ct
		return
	}
	w.Header().Del("Content-Type")
}

// AdminOnly middleware allows access for admins only
// this handler internally wrapped with auth(true) to avoid situation if AdminOnly defined without prior Auth
func (a *Authenticator) AdminOnly(next http.Handler) http.Handler {
	fn := func(w http.ResponseWriter, r *http.Request) {
		user, err := token.GetUserInfo(r)
		if err != nil {
			a.errResponse(w, r, http.StatusUnauthorized, err)
			return
		}

		if !user.IsAdmin() {
			a.errResponse(w, r, http.StatusForbidden, fmt.Errorf("user %s is not admin", user.Name))
			return
		}
		next.ServeHTTP(w, r)
	}
	return a.auth(true)(http.HandlerFunc(fn)) // enforce auth
}

// adminAttrsKey is the context key of the admin's attribute map
type adminAttrsKey struct{}

// withAdminUser gives each request its own admin attributes.
// AdminOnly and RBAC run auth again, so the map stays with the request to keep what UpdateUser changed in it.
func withAdminUser(r *http.Request) *http.Request {
	attrs, ok := r.Context().Value(adminAttrsKey{}).(map[string]any)
	user := token.User{ID: "admin", Name: "admin", Attributes: attrs}
	if !ok {
		user.SetAdmin(true)
		r = r.WithContext(context.WithValue(r.Context(), adminAttrsKey{}, user.Attributes))
	}
	return token.SetUserInfo(r, user)
}

// basic auth for admin user
func (a *Authenticator) basicAdminUser(r *http.Request) bool {

	if a.AdminPasswd == "" {
		return false
	}

	user, passwd, ok := r.BasicAuth()
	if !ok {
		return false
	}

	// using ConstantTimeCompare to avoid timing attack
	if user != "admin" || subtle.ConstantTimeCompare([]byte(passwd), []byte(a.AdminPasswd)) != 1 {
		a.Logf("[WARN] admin basic auth failed for user %q", user)
		return false
	}

	return true
}

// errResponse calls ErrorHandler if set, otherwise returns default http error
func (a *Authenticator) errResponse(w http.ResponseWriter, r *http.Request, code int, err error) {
	if a.ErrorHandler != nil {
		a.ErrorHandler(w, r, code, err)
		return
	}
	// preserve original error messages for backward compatibility
	switch code {
	case http.StatusForbidden:
		http.Error(w, "Access denied", code)
	default:
		http.Error(w, "Unauthorized", code)
	}
}

// RBAC middleware allows role based control for routes
// this handler internally wrapped with auth(true) to avoid situation if RBAC defined without prior Auth
func (a *Authenticator) RBAC(roles ...string) func(http.Handler) http.Handler {

	f := func(h http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			user, err := token.GetUserInfo(r)
			if err != nil {
				a.errResponse(w, r, http.StatusUnauthorized, err)
				return
			}

			for _, role := range roles {
				if strings.EqualFold(role, user.Role) {
					h.ServeHTTP(w, r)
					return
				}
			}
			a.errResponse(w, r, http.StatusForbidden, fmt.Errorf("user %s role %s not in allowed roles", user.Name, user.Role))
		}
		return a.auth(true)(http.HandlerFunc(fn)) // enforce auth
	}
	return f
}
