// Package token wraps jwt-go library and provides higher level abstraction to work with JWT.
package token

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Service wraps jwt operations
// supports both header and cookie tokens
type Service struct {
	Opts
}

// Claims stores user info for token and state & from from login
type Claims struct {
	jwt.RegisteredClaims
	User         *User         `json:"user,omitempty"` // user info
	SessionOnly  bool          `json:"sess_only,omitempty"`
	Handshake    *Handshake    `json:"handshake,omitempty"`     // used for oauth handshake
	NoAva        bool          `json:"no-ava,omitempty"`        // disable avatar, always use identicon
	AuthProvider *AuthProvider `json:"auth_provider,omitempty"` // auth provider info
}

// Handshake used for oauth handshake
type Handshake struct {
	State string `json:"state,omitempty"`
	From  string `json:"from,omitempty"`
	ID    string `json:"id,omitempty"`

	// CodeVerifier is the PKCE code verifier of an oauth2 login, sent to the token endpoint on the callback
	CodeVerifier string `json:"code_verifier,omitempty"`
}

// AuthProvider stores attributes of provider which has created a JWT token
type AuthProvider struct {
	Name string `json:"name,omitempty"`
}

const (
	// default names for cookies and headers
	defaultJWTCookieName   = "JWT"
	defaultJWTCookieDomain = ""
	defaultJWTHeaderKey    = "X-JWT"
	defaultXSRFCookieName  = "XSRF-TOKEN"
	defaultXSRFHeaderKey   = "X-XSRF-TOKEN"

	defaultIssuer = "go-pkgz/auth"

	defaultTokenDuration  = time.Minute * 15
	defaultCookieDuration = time.Hour * 24 * 31

	defaultTokenQuery = "token"
)

var (
	defaultXSRFIgnoreMethods = []string{}
)

// Opts holds constructor params
type Opts struct {
	SecretReader   Secret
	ClaimsUpd      ClaimsUpdater
	SecureCookies  bool
	TokenDuration  time.Duration
	CookieDuration time.Duration
	DisableXSRF    bool
	DisableIAT     bool // disable IssuedAt claim
	// optional (custom) names for cookies and headers
	JWTCookieName     string
	JWTCookieDomain   string
	JWTHeaderKey      string
	XSRFCookieName    string
	XSRFHeaderKey     string
	XSRFIgnoreMethods []string
	JWTQuery          string
	DisableJWTQuery   bool          // never read a token from the query, JWTQuery is then unused
	AudienceReader    Audience      // allowed aud values
	Issuer            string        // optional value for iss claim, usually application name
	AudSecrets        bool          // uses different secret for differed auds. important: adds pre-parsing of unverified token
	SendJWTHeader     bool          // if enabled, also send JWT as a response header (in addition to the cookie)
	SameSite          http.SameSite // define a cookie attribute making it impossible for the browser to send this cookie cross-site
	// PartitionedCookies marks the auth cookies Partitioned (CHIPS), keying them to the embedding
	// top-level site as well as their own, so they survive the phase-out of unpartitioned
	// third-party cookies where the application is framed by another site.
	//
	// Requires SecureCookies: http.Cookie.Valid rejects Partitioned without Secure, and browsers
	// drop such a cookie. SameSite=None is separate and is what makes the cookie get sent from a
	// third-party frame at all, rather than what makes it accepted.
	//
	// Only helps where Set runs inside the frame, which is the direct, telegram and email-code
	// flows. It does NOT help OAuth: the partition key is the top-level site at the moment the
	// cookie is set, and an OAuth popup is its own top-level context, so a callback cookie is
	// keyed to the auth site and the framed application never sees it. Enabling this converts a
	// working OAuth session into an invisible one wherever unpartitioned third-party cookies are
	// still allowed. Making OAuth work in a frame needs document.requestStorageAccess, or the
	// popup handing a one-shot code to the frame to exchange so Set runs under the embedder's
	// partition; both are application-side work.
	PartitionedCookies bool
}

// NewService makes JWT service
func NewService(opts Opts) *Service {
	res := Service{Opts: opts}

	setDefault := func(fld *string, def string) {
		if *fld == "" {
			*fld = def
		}
	}

	setDefault(&res.JWTCookieName, defaultJWTCookieName)
	setDefault(&res.JWTHeaderKey, defaultJWTHeaderKey)
	setDefault(&res.XSRFCookieName, defaultXSRFCookieName)
	setDefault(&res.XSRFHeaderKey, defaultXSRFHeaderKey)
	setDefault(&res.JWTQuery, defaultTokenQuery)
	setDefault(&res.Issuer, defaultIssuer)
	setDefault(&res.JWTCookieDomain, defaultJWTCookieDomain)

	if opts.XSRFIgnoreMethods == nil {
		res.XSRFIgnoreMethods = defaultXSRFIgnoreMethods
	}

	if opts.TokenDuration == 0 {
		res.TokenDuration = defaultTokenDuration
	}

	if opts.CookieDuration == 0 {
		res.CookieDuration = defaultCookieDuration
	}

	return &res
}

// Token makes token with claims
func (j *Service) Token(claims Claims) (string, error) {
	tokenString, _, err := j.token(claims)
	return tokenString, err
}

// token makes token with claims and returns it with the claims it was signed with, after ClaimsUpd
func (j *Service) token(claims Claims) (string, Claims, error) {

	// make token for allowed aud values only, rejects others

	// update claims with ClaimsUpdFunc defined by consumer
	if j.ClaimsUpd != nil {
		claims = j.ClaimsUpd.Update(claims)
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, wireClaims(claims))

	if j.SecretReader == nil {
		return "", Claims{}, fmt.Errorf("secret reader not defined")
	}

	if err := j.checkAuds(&claims, j.AudienceReader); err != nil {
		return "", Claims{}, fmt.Errorf("aud rejected: %w", err)
	}

	if len(claims.Audience) == 0 {
		return "", Claims{}, fmt.Errorf("aud rejected: no audience provided")
	}

	secret, err := j.SecretReader.Get(claims.Audience[0]) // get secret via consumer defined SecretReader
	if err != nil {
		return "", Claims{}, fmt.Errorf("can't get secret: %w", err)
	}

	tokenString, err := token.SignedString([]byte(secret))
	if err != nil {
		return "", Claims{}, fmt.Errorf("can't sign token: %w", err)
	}
	return tokenString, claims, nil
}

// Parse token string and verify. Not checking for expiration
func (j *Service) Parse(tokenString string) (Claims, error) {
	parser := jwt.NewParser(jwt.WithoutClaimsValidation())

	if j.SecretReader == nil {
		return Claims{}, fmt.Errorf("secret reader not defined")
	}

	aud := "ignore"
	if j.AudSecrets {
		var err error
		aud, err = j.aud(tokenString)
		if err != nil {
			return Claims{}, fmt.Errorf("can't retrieve audience from the token")
		}
	}

	secret, err := j.SecretReader.Get(aud)
	if err != nil {
		return Claims{}, fmt.Errorf("can't get secret: %w", err)
	}

	token, err := parser.ParseWithClaims(tokenString, &Claims{}, func(token *jwt.Token) (any, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return []byte(secret), nil
	})
	if err != nil {
		return Claims{}, fmt.Errorf("can't parse token: %w", err)
	}

	claims, ok := token.Claims.(*Claims)
	if !ok {
		return Claims{}, fmt.Errorf("invalid token")
	}

	if err = j.checkAuds(claims, j.AudienceReader); err != nil {
		return Claims{}, fmt.Errorf("aud rejected: %w", err)
	}
	return *claims, j.validate(claims)
}

// aud pre-parse token and extracts aud from the claim
// important! this step ignores token verification, should not be used for any validations
func (j *Service) aud(tokenString string) (string, error) {
	parser := jwt.NewParser()
	token, _, err := parser.ParseUnverified(tokenString, &Claims{})
	if err != nil {
		return "", fmt.Errorf("can't pre-parse token: %w", err)
	}
	claims, ok := token.Claims.(*Claims)
	if !ok {
		return "", fmt.Errorf("invalid token")
	}

	if len(claims.Audience) == 0 {
		return "", fmt.Errorf("empty aud")
	}
	aud := claims.Audience[0]

	if strings.TrimSpace(aud) == "" {
		return "", fmt.Errorf("empty aud")
	}
	return aud, nil
}

func (j *Service) validate(claims *Claims) error {
	validator := jwt.NewValidator()
	err := validator.Validate(claims)

	if err == nil {
		return nil
	}

	// ignore "ErrTokenExpired" if it is the only error.
	if errors.Is(err, jwt.ErrTokenExpired) {
		if uw, ok := err.(interface{ Unwrap() []error }); ok && len(uw.Unwrap()) == 1 {
			return nil
		}
	}

	return err
}

// Set writes the JWT cookie and the XSRF cookie to w, also emitting the JWT as a
// response header when SendJWTHeader is enabled. Expiration is filled in from
// j.TokenDuration if claims.ExpiresAt is zero. The cookie is session-only (MaxAge 0)
// when claims.SessionOnly is true or claims contain a Handshake; otherwise it lasts
// j.CookieDuration. The cookies and the returned claims are those the token was signed
// with, after ClaimsUpd.
func (j *Service) Set(w http.ResponseWriter, claims Claims) (Claims, error) {
	nowUnix := time.Now().Unix()

	if claims.ExpiresAt == nil || claims.ExpiresAt.Unix() == 0 {
		claims.ExpiresAt = jwt.NewNumericDate(time.Unix(nowUnix, 0).Add(j.TokenDuration))
	}

	if claims.Issuer == "" {
		claims.Issuer = j.Issuer
	}

	if !j.DisableIAT {
		claims.IssuedAt = jwt.NewNumericDate(time.Unix(nowUnix, 0))
	}

	tokenString, claims, err := j.token(claims)
	if err != nil {
		return Claims{}, fmt.Errorf("failed to make token token: %w", err)
	}

	if j.SendJWTHeader {
		w.Header().Set(j.JWTHeaderKey, tokenString)
		// don't return here - fall through to also set cookies
		// cookies are needed for OAuth redirect flows where headers don't survive redirects
	}

	cookieExpiration := 0 // session cookie
	if !claims.SessionOnly && claims.Handshake == nil {
		cookieExpiration = int(j.CookieDuration.Seconds())
	}

	if j.PartitionedCookies {
		// a pair written before the option was turned on is a different cookie to the browser and
		// stays next to the partitioned one. It is sent first, and Get reads it whenever the XSRF header
		// carries its ID, as from a client that sends the first XSRF-TOKEN value, so the refresh in
		// middleware keeps writing fresh claims into a partitioned pair nothing reads, until the
		// legacy cookie runs out its CookieDuration. Expiring it moves the session over on the first
		// refresh. The expiry goes before the live pair: a browser without CHIPS ignores Partitioned,
		// so both address the same cookie there and the later header wins
		j.expireLegacyCookies(w)
	}

	jwtCookie := http.Cookie{Name: j.JWTCookieName, Value: tokenString, HttpOnly: true, Path: "/", Domain: j.JWTCookieDomain, //nolint:gosec // Secure and SameSite come from service config
		MaxAge: cookieExpiration, Secure: j.SecureCookies, SameSite: j.SameSite, Partitioned: j.PartitionedCookies}
	http.SetCookie(w, &jwtCookie)

	xsrfCookie := http.Cookie{Name: j.XSRFCookieName, Value: claims.ID, HttpOnly: false, Path: "/", Domain: j.JWTCookieDomain, //nolint:gosec // HttpOnly false by design, JS reads it for the X-XSRF-Token header
		MaxAge: cookieExpiration, Secure: j.SecureCookies, SameSite: j.SameSite, Partitioned: j.PartitionedCookies}
	http.SetCookie(w, &xsrfCookie)

	return claims, nil
}

// Get token from url, header or cookie, in that order; the url is skipped with DisableJWTQuery.
// When a user token is read from a cookie, XSRF protection requires the request header to match
// the token claim ID (the value Set also writes to the XSRF cookie), unless DisableXSRF is set,
// the request method is in XSRFIgnoreMethods, or the claims carry no user.
// With several JWT cookies, Get uses the one whose claim ID equals the XSRF header, or else the
// first that parses, out of the first eight.
func (j *Service) Get(r *http.Request) (Claims, string, error) {

	fromCookie := false
	tokenString := ""

	// try to get from "token" query param
	if !j.DisableJWTQuery {
		if tkQuery := r.URL.Query().Get(j.JWTQuery); tkQuery != "" {
			tokenString = tkQuery
		}
	}

	// try to get from JWT header
	if tokenHeader := r.Header.Get(j.JWTHeaderKey); tokenHeader != "" && tokenString == "" {
		tokenString = tokenHeader
	}

	// try to get from JWT cookie
	if tokenString == "" {
		fromCookie = true
		jc, err := j.jwtCookie(r)
		if err != nil {
			return Claims{}, "", fmt.Errorf("token cookie was not presented: %w", err)
		}
		tokenString = jc
	}

	claims, err := j.Parse(tokenString)
	if err != nil {
		return Claims{}, "", fmt.Errorf("failed to get token: %w", err)
	}

	// promote claim's aud to User.Audience
	if claims.User != nil {
		if len(claims.Audience) != 1 {
			return Claims{}, "", fmt.Errorf("aud is not of size 1")
		}
		claims.User.Audience = claims.Audience[0]
	}

	if !fromCookie && j.IsExpired(claims) {
		return Claims{}, "", fmt.Errorf("token expired")
	}

	if j.DisableXSRF || slices.Contains(j.XSRFIgnoreMethods, r.Method) {
		return claims, tokenString, nil
	}

	if fromCookie && claims.User != nil {
		xsrf := r.Header.Get(j.XSRFHeaderKey)
		if claims.ID != xsrf {
			return Claims{}, "", fmt.Errorf("xsrf mismatch")
		}
	}

	return claims, tokenString, nil
}

// maxJWTCookies caps how many cookies named JWTCookieName jwtCookie parses in one request
const maxJWTCookies = 8

// jwtCookie returns the value of the JWT cookie Get reads. A browser sends every cookie of that name
// it holds, so a cookie the site sets on its parent domain, or one a sibling subdomain sets there,
// can come before the one this service set. With more than one, jwtCookie parses the first
// maxJWTCookies and takes the one whose claim ID equals the XSRF header, or else the first that
// parses, so the XSRF check in Get still compares the header with the token it uses. When none
// parses it returns the first value, and Get reports its parse error as for a single cookie
func (j *Service) jwtCookie(r *http.Request) (string, error) {
	cookies := r.CookiesNamed(j.JWTCookieName)
	if len(cookies) == 0 {
		return "", http.ErrNoCookie
	}
	if len(cookies) == 1 {
		return cookies[0].Value, nil
	}

	xsrf := r.Header.Get(j.XSRFHeaderKey)
	parsed := ""
	for _, c := range cookies[:min(len(cookies), maxJWTCookies)] {
		claims, err := j.Parse(c.Value)
		if err != nil {
			continue
		}
		if xsrf != "" && claims.ID == xsrf {
			return c.Value, nil
		}
		if parsed == "" {
			parsed = c.Value
			if xsrf == "" {
				break
			}
		}
	}
	if parsed != "" {
		return parsed, nil
	}
	return cookies[0].Value, nil
}

// IsExpired returns true if claims expired
func (j *Service) IsExpired(claims Claims) bool {
	validator := jwt.NewValidator(jwt.WithExpirationRequired())
	err := validator.Validate(claims)
	return errors.Is(err, jwt.ErrTokenExpired)
}

// Reset token's cookies
func (j *Service) Reset(w http.ResponseWriter) {
	// HttpOnly as on the live cookie: a browser rejects an expiry for a __Http- prefixed name without it
	jwtCookie := http.Cookie{Name: j.JWTCookieName, Value: "", HttpOnly: true, Path: "/", Domain: j.JWTCookieDomain, //nolint:gosec // Secure and SameSite come from service config
		MaxAge: -1, Expires: time.Unix(0, 0), Secure: j.SecureCookies, SameSite: j.SameSite, Partitioned: j.PartitionedCookies}
	http.SetCookie(w, &jwtCookie)

	xsrfCookie := http.Cookie{Name: j.XSRFCookieName, Value: "", HttpOnly: false, Path: "/", Domain: j.JWTCookieDomain, //nolint:gosec // expired removal cookie, carries no value
		MaxAge: -1, Expires: time.Unix(0, 0), Secure: j.SecureCookies, SameSite: j.SameSite, Partitioned: j.PartitionedCookies}
	http.SetCookie(w, &xsrfCookie)

	if j.PartitionedCookies {
		// a partitioned expiry does not match an unpartitioned cookie, so any pair written before
		// the option was turned on survives this. The browser then sends both, sorted oldest
		// first, and Get can read the legacy one, which is expired but still validly signed, and
		// the refresh in middleware turns it back into a live session. Clearing both forms is what
		// actually signs the reader out
		j.expireLegacyCookies(w)
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
}

// expireLegacyCookies clears the unpartitioned JWT and XSRF cookies a browser may still hold from
// before PartitionedCookies was turned on. In a blocked third-party context the unpartitioned
// header is dropped, so it costs nothing there
func (j *Service) expireLegacyCookies(w http.ResponseWriter) {
	// HttpOnly as on the live cookie: a browser rejects an expiry for a __Http- prefixed name without it
	legacyJWT := http.Cookie{Name: j.JWTCookieName, Value: "", HttpOnly: true, Path: "/", Domain: j.JWTCookieDomain, //nolint:gosec // Secure and SameSite come from service config
		MaxAge: -1, Expires: time.Unix(0, 0), Secure: j.SecureCookies, SameSite: j.SameSite}
	http.SetCookie(w, &legacyJWT)

	legacyXSRF := http.Cookie{Name: j.XSRFCookieName, Value: "", HttpOnly: false, Path: "/", Domain: j.JWTCookieDomain, //nolint:gosec // expired removal cookie, carries no value
		MaxAge: -1, Expires: time.Unix(0, 0), Secure: j.SecureCookies, SameSite: j.SameSite}
	http.SetCookie(w, &legacyXSRF)
}

// checkAuds verifies if claims.Audience in the list of allowed by audReader
func (j *Service) checkAuds(claims *Claims, audReader Audience) error {
	// marshal the audience.
	if audReader == nil { // lack of any allowed means any
		return nil
	}

	if len(claims.Audience) == 0 {
		return fmt.Errorf("no audience provided")
	}
	claimsAudience := claims.Audience[0]

	auds, err := audReader.Get()
	if err != nil {
		return fmt.Errorf("failed to get auds: %w", err)
	}
	for _, a := range auds {
		if strings.EqualFold(a, claimsAudience) {
			return nil
		}
	}
	return fmt.Errorf("aud %q not allowed", claimsAudience)
}

// wireClaims is the form Claims take in a token. Its MarshalJSON writes a single audience as a string,
// the form v1 tokens use, and several audiences as an array, without setting the
// jwt.MarshalSingleStringAsArray package variable, so other code using golang-jwt in the same process
// keeps its own encoding. It is a separate type so that types embedding Claims keep their own encoding.
type wireClaims Claims

// MarshalJSON implements json.Marshaler
func (c wireClaims) MarshalJSON() ([]byte, error) {
	// registered repeats the fields of jwt.RegisteredClaims in their order, so the encoded claims keep
	// their key order; its fields take precedence over the same names promoted from the embedded claims
	type registered struct {
		Issuer    string           `json:"iss,omitempty"`
		Subject   string           `json:"sub,omitempty"`
		Audience  audience         `json:"aud,omitempty"`
		ExpiresAt *jwt.NumericDate `json:"exp,omitempty"`
		NotBefore *jwt.NumericDate `json:"nbf,omitempty"`
		IssuedAt  *jwt.NumericDate `json:"iat,omitempty"`
		ID        string           `json:"jti,omitempty"`
	}
	type plain Claims // has no MarshalJSON, so the encoder does not call this one again
	rc := c.RegisteredClaims
	return json.Marshal(struct {
		registered
		plain
	}{
		registered: registered{Issuer: rc.Issuer, Subject: rc.Subject, Audience: audience(rc.Audience),
			ExpiresAt: rc.ExpiresAt, NotBefore: rc.NotBefore, IssuedAt: rc.IssuedAt, ID: rc.ID},
		plain: plain(c),
	})
}

// audience encodes a single value as a string and several as an array
type audience []string

// MarshalJSON implements json.Marshaler
func (a audience) MarshalJSON() ([]byte, error) {
	if len(a) == 1 {
		return json.Marshal(a[0])
	}
	return json.Marshal([]string(a))
}

func (c Claims) String() string {
	b, err := json.Marshal(wireClaims(c))
	if err != nil {
		return fmt.Sprintf("%+v %+v", c.RegisteredClaims, c.User)
	}
	return string(b)
}

// Secret defines interface returning secret key for given id (aud)
type Secret interface {
	Get(aud string) (string, error) // aud matching is optional. Implementation may decide if supported or ignored
}

// SecretFunc type is an adapter to allow the use of ordinary functions as Secret. If f is a function
// with the appropriate signature, SecretFunc(f) is a Handler that calls f.
type SecretFunc func(aud string) (string, error)

// Get calls f()
func (f SecretFunc) Get(aud string) (string, error) {
	return f(aud)
}

// ClaimsUpdater defines interface adding extras to claims
type ClaimsUpdater interface {
	Update(claims Claims) Claims
}

// ClaimsUpdFunc type is an adapter to allow the use of ordinary functions as ClaimsUpdater. If f is a function
// with the appropriate signature, ClaimsUpdFunc(f) is a Handler that calls f.
type ClaimsUpdFunc func(claims Claims) Claims

// Update calls f(claims).
func (f ClaimsUpdFunc) Update(claims Claims) Claims {
	return f(claims)
}

// Validator defines interface to accept o reject claims with consumer defined logic
// It works with valid token and allows to reject some, based on token match or user's fields.
// When the middleware refreshes an expired token it calls Validate twice, on the claims as sent and on
// the refreshed claims, which ClaimsUpd has seen; token is the token string as sent both times
type Validator interface {
	Validate(token string, claims Claims) bool
}

// ValidatorFunc type is an adapter to allow the use of ordinary functions as Validator. If f is a function
// with the appropriate signature, ValidatorFunc(f) is a Validator that calls f.
type ValidatorFunc func(token string, claims Claims) bool

// Validate calls f(token, claims).
func (f ValidatorFunc) Validate(token string, claims Claims) bool {
	return f(token, claims)
}

// Audience defines interface returning list of allowed audiences
type Audience interface {
	Get() ([]string, error)
}

// AudienceFunc type is an adapter to allow the use of ordinary functions as Audience.
type AudienceFunc func() ([]string, error)

// Get calls f()
func (f AudienceFunc) Get() ([]string, error) {
	return f()
}

// AllowedHosts defines interface returning list of hostnames allowed in the
// "from" redirect parameter of OAuth and verify flows. The service's own host
// (derived from Opts.URL) is always allowed implicitly; this list is for
// additional hosts.
type AllowedHosts interface {
	Get() ([]string, error)
}

// AllowedHostsFunc adapter to allow ordinary functions to be used as AllowedHosts.
// Assigning a nil AllowedHostsFunc to an interface field (e.g.
// Opts.AllowedRedirectHosts) produces a typed-nil interface that would panic
// when Get is called; the provider-side validator recognizes this form and
// treats it as "no allowlist configured".
type AllowedHostsFunc func() ([]string, error)

// Get calls f()
func (f AllowedHostsFunc) Get() ([]string, error) {
	return f()
}
