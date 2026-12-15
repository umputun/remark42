package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-pkgz/rest"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2"

	"github.com/go-pkgz/auth/v2/logger"
	"github.com/go-pkgz/auth/v2/token"
)

// Oauth2Handler implements /login, /callback and /logout handlers from aouth2 flow
type Oauth2Handler struct {
	Params

	// all of these fields specific to particular oauth2 provider
	name            string
	infoURL         string
	endpoint        oauth2.Endpoint
	scopes          []string
	mapUser         func(UserData, []byte) token.User // map info from InfoURL to User
	bearerTokenHook BearerTokenHook                   // a way to get a Bearer token received from oauth2-provider
	conf            oauth2.Config
}

// Params to make initialized and ready to use provider
type Params struct {
	logger.L
	URL            string
	JwtService     TokenService
	Cid            string
	Csecret        string
	Issuer         string
	AvatarSaver    AvatarSaver
	UserAttributes UserAttributes

	// AllowedRedirectHosts lists hostnames accepted in the "from" query
	// parameter. Setting this field enables host validation: the host of
	// URL is always implicit, and any other host must appear here. Nil
	// disables validation and preserves legacy permissive behavior — any
	// non-empty "from" value is honored. See isAllowedRedirect for the
	// full policy.
	AllowedRedirectHosts token.AllowedHosts

	Port int    // relevant for providers supporting port customization, for example dev oauth2
	Host string // relevant for providers supporting host customization, for example dev oauth2

	MicrosoftTenant string // tenant for microsoft provider, default "common"

	// GithubNumericID makes github provider derive the user id from the immutable numeric account id
	// instead of the login. Logins are released on rename or account removal and can be claimed by
	// someone else, so an id derived from login may be inherited by the next holder of the name.
	// Enabling this changes the id of every existing github user, see README for the migration note.
	// Best-effort: if the response carries no usable numeric id the login-derived id is kept.
	GithubNumericID bool
}

// UserData is type for user information returned from oauth2 providers /info API method
type UserData map[string]any

// Value returns value for key or empty string if not found
func (u UserData) Value(key string) string {
	// json.Unmarshal converts json "null" value to go's "nil", in this case return empty string
	if val, ok := u[key]; ok && val != nil {
		return fmt.Sprintf("%v", val)
	}
	return ""
}

// BearerTokenHook accepts provider name, user and token, received during oauth2 authentication
type BearerTokenHook func(provider string, user token.User, token oauth2.Token)

// initOauth2Handler makes oauth2 handler for given provider
func initOauth2Handler(p Params, service Oauth2Handler) Oauth2Handler {
	if p.L == nil {
		p.L = logger.NoOp
	}
	p.Logf("[INFO] init oauth2 service %s", service.name)
	service.Params = p
	service.conf = oauth2.Config{
		ClientID:     service.Cid,
		ClientSecret: service.Csecret,
		Scopes:       service.scopes,
		Endpoint:     service.endpoint,
	}

	p.Logf("[DEBUG] created %s oauth2, id=%s, redir=%s, endpoint=%s",
		service.name, service.Cid, service.makeRedirURL("/{route}/"+service.name+"/"), service.endpoint)
	return service
}

// Name returns provider name
func (p Oauth2Handler) Name() string { return p.name }

// LoginHandler - GET /login?from=redirect-back-url&[site|aud]=siteID&session=1&noava=1
func (p Oauth2Handler) LoginHandler(w http.ResponseWriter, r *http.Request) {

	p.Logf("[DEBUG] login with %s", p.Name())
	// make state (random) and store in session
	state, err := randToken()
	if err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, err, "failed to make oauth2 state")
		return
	}

	cid, err := randToken()
	if err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, err, "failed to make claim's id")
		return
	}

	// PKCE (RFC 7636), sent to every server: one without PKCE support ignores the parameters
	verifier := oauth2.GenerateVerifier()

	aud := r.URL.Query().Get("site") // legacy, for back compat
	if aud == "" {
		aud = r.URL.Query().Get("aud")
	}

	claims := token.Claims{
		Handshake: &token.Handshake{
			State:        state,
			From:         r.URL.Query().Get("from"),
			CodeVerifier: verifier,
		},
		SessionOnly: sessionOnlyFromRequest(r),
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        cid,
			Audience:  []string{aud},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(30 * time.Minute)),
			NotBefore: jwt.NewNumericDate(time.Now().Add(-1 * time.Minute)),
		},
		NoAva: r.URL.Query().Get("noava") == "1",
		AuthProvider: &token.AuthProvider{
			Name: p.name,
		},
	}

	if _, err := p.JwtService.Set(w, claims); err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, err, "failed to set token")
		return
	}

	// setting RedirectURL to rootURL/routingPath/provider/callback
	// e.g. http://localhost:8080/auth/github/callback
	p.conf.RedirectURL = p.makeRedirURL(r.URL.Path)

	// return login url
	loginURL := p.conf.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))
	// claims print as JSON, so log a copy without the verifier
	logged, hs := claims, *claims.Handshake
	hs.CodeVerifier = ""
	logged.Handshake = &hs
	p.Logf("[DEBUG] login url %s, claims=%+v", loginURL, logged)

	http.Redirect(w, r, loginURL, http.StatusFound)
}

// AuthHandler fills user info and redirects to "from" url. This is callback url redirected locally by browser
// GET /callback
func (p Oauth2Handler) AuthHandler(w http.ResponseWriter, r *http.Request) {
	oauthClaims, err := handshakeFromCookie(p.JwtService, r)
	if err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, err, "failed to get token")
		return
	}

	if oauthClaims.Handshake == nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusForbidden, nil, "invalid handshake token")
		return
	}

	retrievedState := oauthClaims.Handshake.State
	if retrievedState == "" || retrievedState != r.URL.Query().Get("state") {
		rest.SendErrorJSON(w, r, p.L, http.StatusForbidden, nil, "unexpected state")
		return
	}

	p.conf.RedirectURL = p.makeRedirURL(r.URL.Path)

	p.Logf("[DEBUG] token with state %s", retrievedState)
	var exchangeOpts []oauth2.AuthCodeOption
	if v := oauthClaims.Handshake.CodeVerifier; v != "" { // empty for a login started before PKCE support
		exchangeOpts = append(exchangeOpts, oauth2.VerifierOption(v))
	}
	// the exchange and the user info request end with the callback request, so a sign-in the caller has given up
	// on stops calling the provider
	tok, err := p.conf.Exchange(r.Context(), r.URL.Query().Get("code"), exchangeOpts...)
	if err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, err, "exchange failed")
		return
	}

	client := p.conf.Client(r.Context(), tok)
	infoReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, p.infoURL, http.NoBody)
	if err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, err, "failed to make user info request")
		return
	}
	uinfo, err := p.infoClient(client).Do(infoReq)
	if err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusServiceUnavailable, err, "failed to get client info")
		return
	}

	defer func() {
		if e := uinfo.Body.Close(); e != nil {
			p.Logf("[WARN] failed to close response body, %s", e)
		}
	}()

	// an error body carries no identity fields, mapping it would hash empty values into a shared id
	if uinfo.StatusCode < http.StatusOK || uinfo.StatusCode >= http.StatusMultipleChoices {
		rest.SendErrorJSON(w, r, p.L, http.StatusServiceUnavailable,
			fmt.Errorf("status %s", uinfo.Status), "failed to get user info")
		return
	}

	data, err := io.ReadAll(uinfo.Body)
	if err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, err, "failed to read user info")
		return
	}

	jData := map[string]any{}
	if e := json.Unmarshal(data, &jData); e != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, e, "failed to unmarshal user info")
		return
	}
	p.Logf("[DEBUG] got raw user info %s", userDataLogSummary(jData))
	u := p.mapUser(jData, data)
	// a user without id is the same user for everyone mapped this way
	if u.ID == "" {
		rest.SendErrorJSON(w, r, p.L, http.StatusServiceUnavailable, fmt.Errorf("no user id"), "failed to get user info")
		return
	}
	if oauthClaims.NoAva {
		u.Picture = "" // reset picture on no avatar request
	}
	u, err = setAvatar(r.Context(), p.AvatarSaver, u, p.avatarClient(client))
	if err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, err, "failed to save avatar to proxy")
		return
	}

	cid, err := randToken()
	if err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, err, "failed to make claim's id")
		return
	}
	claims := token.Claims{
		User: &u,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:   p.Issuer,
			ID:       cid,
			Audience: oauthClaims.Audience,
		},
		SessionOnly: oauthClaims.SessionOnly,
		NoAva:       oauthClaims.NoAva,
		AuthProvider: &token.AuthProvider{
			Name: p.name,
		},
	}

	if _, err = p.JwtService.Set(w, claims); err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, err, "failed to set token")
		return
	}

	if p.bearerTokenHook != nil && tok != nil {
		p.Logf("[DEBUG] pass bearer token %s, %s", p.Name(), tok.TokenType)
		p.bearerTokenHook(p.Name(), u, *tok)
	}

	p.Logf("[DEBUG] user info %s", userLogSummary(u))

	// redirect to back url if presented in login query params
	if oauthClaims.Handshake != nil && oauthClaims.Handshake.From != "" {
		if !isAllowedRedirect(oauthClaims.Handshake.From, p.URL, p.AllowedRedirectHosts) {
			p.Logf("[WARN] rejected redirect to disallowed host: %s", redirectHostForLog(oauthClaims.Handshake.From))
			rest.RenderJSON(w, &u)
			return
		}
		// see-other keeps the redirect a GET whatever method the callback arrived with
		http.Redirect(w, r, oauthClaims.Handshake.From, http.StatusSeeOther)
		return
	}
	rest.RenderJSON(w, &u)
}

// infoClient returns a copy of the oauth2 client for the user info request. The oauth2 transport adds the
// access token to every redirect hop, so the copy stops at a redirect off the scheme, host and port of the
// user info URL, or past ten hops when the client has no redirect policy of its own, and returns that
// redirect response, which the caller answers with 503 and logs by status only, keeping a signed
// Location out of the log. The check runs after the client's own redirect policy, which may rewrite the
// request. With a non-ASCII info host no redirect is followed.
func (p Oauth2Handler) infoClient(authed *http.Client) *http.Client {
	origin := ""
	if info, err := url.Parse(p.infoURL); err == nil {
		origin = urlOrigin(info)
	}
	ic := *authed
	next := authed.CheckRedirect
	ic.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if next != nil {
			if err := next(req, via); err != nil {
				return err
			}
		}
		if (next == nil && len(via) >= 10) || origin == "" || urlOrigin(req.URL) != origin {
			return http.ErrUseLastResponse
		}
		return nil
	}
	return &ic
}

// avatarClient returns the client the avatar saver fetches the user's picture with. It sends the access
// token only with requests to the scheme, host and port of the user info URL, so a picture served by the
// provider's own API, like the Microsoft Graph photo, still loads, while a picture on any other host,
// including one reached by a redirect, is fetched without the token. Both kinds of request go through
// the base transport of the oauth2 client and follow its redirect policy.
func (p Oauth2Handler) avatarClient(authed *http.Client) *http.Client {
	plain := http.DefaultTransport
	if ot, ok := authed.Transport.(*oauth2.Transport); ok && ot.Base != nil {
		plain = ot.Base
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: plain, CheckRedirect: authed.CheckRedirect}
	info, err := url.Parse(p.infoURL)
	if err != nil {
		return client
	}
	if origin := urlOrigin(info); origin != "" {
		client.Transport = &infoOriginTransport{origin: origin, authed: authed.Transport, plain: plain}
	}
	return client
}

// infoOriginTransport sends requests to origin with the authed transport and all others with the plain one
type infoOriginTransport struct {
	origin string
	authed http.RoundTripper
	plain  http.RoundTripper
}

// RoundTrip picks the transport per request, so every redirect hop is checked on its own
func (t *infoOriginTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if o := urlOrigin(r.URL); o != "" && o == t.origin {
		return t.authed.RoundTrip(r)
	}
	return t.plain.RoundTrip(r)
}

// urlOrigin returns scheme://host:port in lower case, with the default port filled in. It returns an empty
// string for a URL without a host and for a host with non-ASCII characters, which net/http converts to
// punycode before dialing, so lowercasing them could make a different host look like the info host.
func urlOrigin(u *url.URL) string {
	host := u.Hostname()
	if host == "" {
		return ""
	}
	for i := 0; i < len(host); i++ {
		if host[i] >= utf8.RuneSelf {
			return ""
		}
	}
	scheme, port := strings.ToLower(u.Scheme), u.Port()
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return scheme + "://" + net.JoinHostPort(strings.ToLower(host), port)
}

// LogoutHandler - GET /logout
func (p Oauth2Handler) LogoutHandler(w http.ResponseWriter, r *http.Request) {
	if _, _, err := p.JwtService.Get(r); err != nil {
		// the query can carry a token, which Get leaves unread with DisableJWTQuery
		rest.SendErrorJSON(w, withoutQuery(r), p.L, http.StatusForbidden, err, "logout not allowed")
		return
	}
	p.JwtService.Reset(w)
}

func (p Oauth2Handler) makeRedirURL(path string) string {
	elems := strings.Split(path, "/")
	newPath := strings.Join(elems[:len(elems)-1], "/")

	return strings.TrimSuffix(p.URL, "/") + strings.TrimSuffix(newPath, "/") + urlCallbackSuffix
}
