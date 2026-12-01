// Package auth provides "social login" with Github, Google, Facebook, Microsoft, Yandex and Battle.net as well as custom auth providers.
package auth

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-pkgz/rest"

	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/logger"
	"github.com/go-pkgz/auth/v2/middleware"
	"github.com/go-pkgz/auth/v2/provider"
	"github.com/go-pkgz/auth/v2/token"
)

// Client is a type of auth client
type Client struct {
	Cid     string
	Csecret string
}

// Service provides higher level wrapper allowing to construct everything and get back token middleware
type Service struct {
	logger                logger.L
	opts                  Opts
	jwtService            *token.Service
	providers             []provider.Service
	authMiddleware        middleware.Authenticator
	avatarProxy           *avatar.Proxy
	issuer                string
	useGravatar           bool
	verifConfirmStore     provider.VerifConfirmationStore
	verifConfirmStoreOnce sync.Once
}

// Opts is a full set of all parameters to initialize Service
type Opts struct {
	SecretReader   token.Secret        // reader returns secret for given site id (aud), required
	ClaimsUpd      token.ClaimsUpdater // updater for jwt to add/modify values stored in the token
	SecureCookies  bool                // makes jwt cookie secure
	TokenDuration  time.Duration       // token's TTL, refreshed automatically, default 15 minutes
	CookieDuration time.Duration       // cookie's TTL. This cookie stores JWT token, default 31 days

	DisableXSRF bool // disable XSRF protection, useful for testing/debugging
	DisableIAT  bool // disable IssuedAt claim

	// optional (custom) names for cookies and headers
	JWTCookieName     string        // default "JWT"
	JWTCookieDomain   string        // default empty
	JWTHeaderKey      string        // default "X-JWT"
	XSRFCookieName    string        // default "XSRF-TOKEN"
	XSRFHeaderKey     string        // default "X-XSRF-TOKEN"
	XSRFIgnoreMethods []string      // disable XSRF protection for the specified request methods (ex. []string{"GET", "POST")}, default empty
	JWTQuery          string        // default "token"
	SendJWTHeader     bool          // if enabled, also send JWT as a response header (in addition to the cookie)
	SameSiteCookie    http.SameSite // limit cross-origin requests with SameSite cookie attribute

	// DisableJWTQuery stops the middleware and the logout handlers from reading a token from the query parameter
	// named by JWTQuery, so a token is taken from the JWTHeaderKey header or the cookie only. A URL is where
	// somebody else can put a token, for example as the source of an image a page shows its readers.
	// The verified and Telegram logins read their own confirmation token from a "token" parameter either way.
	DisableJWTQuery bool

	// PartitionedCookies marks auth cookies Partitioned (CHIPS) so they survive third-party cookie
	// blocking when the application is framed by another site.
	//
	// Requires SecureCookies, since browsers reject Partitioned without Secure, and wants
	// SameSiteCookie set to http.SameSiteNoneMode so the cookie is sent from a third-party frame.
	//
	// Only helps where the cookie is set from inside the frame: direct, telegram and email-code.
	// OAuth sessions are keyed to the auth site, because a popup is its own top-level context, so
	// they will not reach the frame and enabling this makes an otherwise working OAuth session
	// invisible to it. See token.Opts.PartitionedCookies for the detail.
	PartitionedCookies bool

	Issuer string // optional value for iss claim, usually the application name, default "go-pkgz/auth"

	URL       string          // root url for the rest service, i.e. http://blah.example.com, required
	Validator token.Validator // validator allows to reject some valid tokens with user-defined logic

	// AuthRoutePath is the path the handler from Handlers is mounted at, as the handler sees it, i.e.
	// "/auth" or "/api/v1/auth". When set, the handler answers only <path>/list, <path>/logout, <path>/user,
	// <path>/status, and <path>/<provider>/login, <path>/<provider>/callback and <path>/<provider>/logout of a
	// registered provider, so a middleware in front of it that goes by the path sees no made-up paths. Any other
	// path gets 404, a route element with an escape in it and a provider name that is not registered included.
	// The path is compared as written, so keep its segments to ASCII letters, digits and "-._~": a
	// segment with other characters can get 404, as clients escape them differently, and one that has to be
	// escaped in a URL, such as "café", always does. A middleware in front that removes a prefix has to trim
	// RawPath along with Path, as http.StripPrefix does; otherwise a request whose removed part carries a
	// character such as "(" or "!" unescaped gets 404. Empty (the default) takes the route from the last two
	// elements of any path.
	AuthRoutePath string

	// AllowedRedirectHosts lists hostnames accepted in the "from" query
	// parameter of OAuth/verify login flows. Setting this field enables
	// host validation: the host of URL is always implicit, and any other
	// host must appear here. Nil (the default) disables validation and
	// preserves legacy permissive behavior — any non-empty "from" value
	// is honored. Hardening is opt-in; to restrict to the service host
	// only, pass a getter returning an empty slice.
	AllowedRedirectHosts token.AllowedHosts

	// nil AvatarStore disables the avatar proxy and keeps the provider's picture URL (Telegram leaves it empty);
	// avatar.NoOp stores nothing and leaves Picture pointing at an empty avatar path
	AvatarStore         avatar.Store // store to save/load avatars, optional
	AvatarResizeLimit   int          // resize avatar's limit in pixels
	AvatarIdenticonSize int          // size of generated identicon avatars in pixels, default 300
	AvatarRoutePath     string       // avatar routing prefix, i.e. "/api/v1/avatar", default `/avatar`
	UseGravatar         bool         // for email based auth (verified provider) use gravatar service

	AdminPasswd      string                      // if presented, allows basic auth with user admin and given password
	BasicAuthChecker middleware.BasicAuthFunc    // custom checker for basic auth; when set, AdminPasswd is bypassed entirely
	AudienceReader   token.Audience              // allowed aud values; nil (default) allows any, an empty list rejects every token
	AudSecrets       bool                        // allow multiple secrets (secret per aud)
	Logger           logger.L                    // logger interface, default is no logging at all
	RefreshCache     middleware.RefreshCache     // optional cache to keep refreshed tokens
	ErrorHandler     middleware.ErrorHandlerFunc // custom error handler for auth failures

	// VerifConfirmationStore enforces one-shot consumption of email
	// confirmation tokens issued by the verify provider. The default
	// (nil) installs an in-memory store on first use of AddVerifProvider —
	// fine for a single instance, but it lives in process memory, so a restart
	// forgets redeemed tokens until they expire. Multi-instance deployments
	// MUST supply a shared backend (e.g. Redis) implementing
	// provider.VerifConfirmationStore, otherwise replay rejection works
	// only on the instance that consumed the token.
	VerifConfirmationStore provider.VerifConfirmationStore
}

// NewService initializes everything
func NewService(opts Opts) (res *Service) {
	res = &Service{
		opts:   opts,
		logger: opts.Logger,
		authMiddleware: middleware.Authenticator{
			Validator:        opts.Validator,
			AdminPasswd:      opts.AdminPasswd,
			BasicAuthChecker: opts.BasicAuthChecker,
			RefreshCache:     opts.RefreshCache,
			ErrorHandler:     opts.ErrorHandler,
		},
		issuer:      opts.Issuer,
		useGravatar: opts.UseGravatar,
	}

	if opts.Issuer == "" {
		res.issuer = "go-pkgz/auth"
	}

	if opts.Logger == nil {
		res.logger = logger.NoOp
	}

	jwtService := token.NewService(token.Opts{
		SecretReader:       opts.SecretReader,
		ClaimsUpd:          opts.ClaimsUpd,
		SecureCookies:      opts.SecureCookies,
		TokenDuration:      opts.TokenDuration,
		CookieDuration:     opts.CookieDuration,
		DisableXSRF:        opts.DisableXSRF,
		DisableIAT:         opts.DisableIAT,
		JWTCookieName:      opts.JWTCookieName,
		JWTCookieDomain:    opts.JWTCookieDomain,
		JWTHeaderKey:       opts.JWTHeaderKey,
		XSRFCookieName:     opts.XSRFCookieName,
		XSRFHeaderKey:      opts.XSRFHeaderKey,
		XSRFIgnoreMethods:  opts.XSRFIgnoreMethods,
		SendJWTHeader:      opts.SendJWTHeader,
		JWTQuery:           opts.JWTQuery,
		DisableJWTQuery:    opts.DisableJWTQuery,
		Issuer:             res.issuer,
		AudienceReader:     opts.AudienceReader,
		AudSecrets:         opts.AudSecrets,
		SameSite:           opts.SameSiteCookie,
		PartitionedCookies: opts.PartitionedCookies,
	})

	if opts.SecretReader == nil {
		jwtService.SecretReader = token.SecretFunc(func(string) (string, error) {
			return "", fmt.Errorf("secrets reader not available")
		})
		res.logger.Logf("[WARN] no secret reader defined")
	}

	if opts.PartitionedCookies && !opts.SecureCookies {
		// http.Cookie.Valid rejects this pairing, but SetCookie writes through String and never
		// calls Valid, so the header goes out, browsers drop both cookies, Set returns no error
		// and the login silently produces no session. Warn rather than force: overriding an
		// explicit SecureCookies: false on a published field would be worse
		res.logger.Logf("[WARN] PartitionedCookies requires SecureCookies, browsers will reject the cookie")
	}

	res.jwtService = jwtService
	res.authMiddleware.JWTService = jwtService
	res.authMiddleware.L = res.logger

	if opts.AvatarStore != nil {
		res.avatarProxy = &avatar.Proxy{
			Store:         opts.AvatarStore,
			URL:           opts.URL,
			RoutePath:     opts.AvatarRoutePath,
			ResizeLimit:   opts.AvatarResizeLimit,
			IdenticonSize: opts.AvatarIdenticonSize,
			L:             res.logger,
		}
		if res.avatarProxy.RoutePath == "" {
			res.avatarProxy.RoutePath = "/avatar"
		}
	}

	return res
}

// Handlers gets http.Handler for all providers and avatars
func (s *Service) Handlers() (authHandler, avatarHandler http.Handler) {

	// user and status report what the Auth middleware accepts: they run the same checks through Trace,
	// so a user rejected by the Validator, or from a provider no longer registered, is not logged in.
	// Only a user Trace itself put into the request counts, not one set by a middleware in front of it
	traced := func(next func(w http.ResponseWriter, user token.User, ok bool)) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, outer *http.Request) {
			// Trace passes the same request on when it sets no user, and a new one when it does
			s.authMiddleware.Trace(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, err := token.GetUserInfo(r)
				next(w, user, err == nil && r != outer)
			})).ServeHTTP(w, outer)
		})
	}
	userHandler := traced(func(w http.ResponseWriter, user token.User, ok bool) {
		if !ok {
			_ = rest.EncodeJSON(w, http.StatusUnauthorized, rest.JSON{"error": "unauthorized"})
			return
		}
		rest.RenderJSON(w, user)
	})
	statusHandler := traced(func(w http.ResponseWriter, user token.User, ok bool) {
		if !ok {
			rest.RenderJSON(w, rest.JSON{"status": "not logged in"})
			return
		}
		rest.RenderJSON(w, rest.JSON{"status": "logged in", "user": user.Name})
	})

	ah := func(w http.ResponseWriter, r *http.Request) {
		// with AuthRoutePath only the documented paths right under it answer
		strict := s.opts.AuthRoutePath != ""
		var provName, action string
		if strict {
			var ok bool
			if provName, action, ok = s.routeUnder(r); !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
		} else {
			elems := strings.Split(r.URL.Path, "/")
			if len(elems) < 2 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			provName, action = elems[len(elems)-2], elems[len(elems)-1]
		}
		// list, user and status have no provider element under AuthRoutePath
		ownPath := !strict || provName == ""

		// list all providers
		if action == "list" && ownPath {
			list := []string{}
			for _, p := range s.providers {
				list = append(list, p.Name())
			}
			rest.RenderJSON(w, list)
			return
		}

		// allow logout without specifying provider, or with a registered one
		if action == "logout" && (ownPath || s.isRegistered(provName)) {
			if len(s.providers) == 0 {
				_ = rest.EncodeJSON(w, http.StatusBadRequest, rest.JSON{"error": "providers not defined"})
				return
			}
			s.providers[0].Handler(w, r)
			return
		}

		// show user info
		if action == "user" && ownPath {
			userHandler.ServeHTTP(w, r)
			return
		}

		// status of logged-in user
		if action == "status" && ownPath {
			statusHandler.ServeHTTP(w, r)
			return
		}

		if strict && (provName == "" || action != "login" && action != "callback" || !s.isRegistered(provName)) {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		// regular auth handlers
		p, err := s.Provider(provName)
		if err != nil {
			_ = rest.EncodeJSON(w, http.StatusBadRequest, rest.JSON{"error": fmt.Sprintf("provider %s not supported", provName)})
			return
		}
		p.Handler(w, r)
	}

	if s.avatarProxy == nil { // no avatar store configured, avatar route has nothing to serve
		return withSecurityHeaders(http.HandlerFunc(ah)), withSecurityHeaders(http.NotFoundHandler())
	}

	return withSecurityHeaders(http.HandlerFunc(ah)), withSecurityHeaders(http.HandlerFunc(s.avatarProxy.Handler))
}

// routeUnder splits a request path under Opts.AuthRoutePath into the provider and the action:
// "<path>/list" gives an empty provider, "<path>/github/login" gives github and login. The route elements
// are read from the escaped path, as chi and http.ServeMux see them, and an element with any escape is
// refused: provider names and actions never need one, and a router keeps "direct%2Flogin" in one element
// and may not match "%64irect" with "direct". A RawPath that is not a valid escaping of Path is refused as
// well: EscapedPath then rebuilds the path from the decoded Path, where "%6Cogin" reads as "login", while a
// router matching on RawPath saw another path. ok is false for a path outside AuthRoutePath, with fewer or
// more route elements, or with an empty or escaped one
func (s *Service) routeUnder(r *http.Request) (provName, action string, ok bool) {
	routePath := strings.TrimSuffix(s.opts.AuthRoutePath, "/")
	if !strings.HasPrefix(routePath, "/") {
		routePath = "/" + routePath
	}
	prefix := strings.Split(strings.TrimSuffix(routePath, "/"), "/")
	escaped := r.URL.EscapedPath()
	if r.URL.RawPath != "" && r.URL.RawPath != escaped {
		return "", "", false
	}
	elems := strings.Split(escaped, "/")
	if len(elems) <= len(prefix) || len(elems) > len(prefix)+2 {
		return "", "", false
	}
	for i, want := range prefix { // as written, so "/%61uth" is not "/auth"
		if elems[i] != want {
			return "", "", false
		}
	}
	route := elems[len(prefix):]
	for _, elem := range route {
		if elem == "" || strings.Contains(elem, "%") {
			return "", "", false
		}
	}
	if len(route) == 1 {
		return "", route[0], true
	}
	return route[0], route[1], true
}

// isRegistered reports whether a provider of that name is registered
func (s *Service) isRegistered(name string) bool {
	_, err := s.Provider(name)
	return err == nil
}

// withSecurityHeaders wraps a handler to set Content-Security-Policy
// "default-src 'none'; sandbox; frame-ancestors 'none'" and X-Content-Type-Options
// "nosniff" on every response. Safe to apply unconditionally because go-pkgz/auth
// only emits JSON (auth routes) and images (avatar route).
//
// CONSUMER NOTE: custom providers registered through AddCustomHandler / AddProvider
// are wrapped too. A provider that renders HTML (login form, JS flow, custom server
// login page, etc.) will be blocked by this CSP — default-src 'none' plus sandbox
// stop scripts, styles, forms, and images even when served from 'self'. Such
// providers must override the CSP on their own response (call w.Header().Set before
// writing — Set replaces the wrapper's value) and relax only the directives needed.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

// Middleware returns auth middleware
func (s *Service) Middleware() middleware.Authenticator {
	return s.authMiddleware
}

// AddProviderWithUserAttributes adds provider with user attributes mapping
func (s *Service) AddProviderWithUserAttributes(name, cid, csecret string, userAttributes provider.UserAttributes) {
	p := provider.Params{
		URL:                  s.opts.URL,
		JwtService:           s.jwtService,
		Issuer:               s.issuer,
		AvatarSaver:          s.avatarProxy,
		Cid:                  cid,
		Csecret:              csecret,
		L:                    s.logger,
		UserAttributes:       userAttributes,
		AllowedRedirectHosts: s.opts.AllowedRedirectHosts,
	}
	s.addProviderByName(name, p)
}

func (s *Service) addProviderByName(name string, p provider.Params) {
	var prov provider.Provider
	switch strings.ToLower(name) {
	case "github":
		prov = provider.NewGithub(p)
	case "google":
		prov = provider.NewGoogle(p)
	case "facebook":
		prov = provider.NewFacebook(p)
	case "yandex":
		prov = provider.NewYandex(p)
	case "battlenet":
		prov = provider.NewBattlenet(p)
	case "microsoft":
		prov = provider.NewMicrosoft(p)
	case "twitter":
		prov = provider.NewTwitter(p)
	case "twitter_v2":
		prov = provider.NewTwitterV2(p)
	case "patreon":
		prov = provider.NewPatreon(p)
	case "discord":
		prov = provider.NewDiscord(p)
	case "dev":
		prov = provider.NewDev(p)
	default:
		// apple, telegram and custom providers have their own registration methods
		s.logger.Logf("[ERROR] unknown provider %q, nothing registered", name)
		return
	}

	s.addProvider(prov)
}

func (s *Service) addProvider(prov provider.Provider) {
	if !s.isValidProviderName(prov.Name()) {
		return
	}
	s.providers = append(s.providers, provider.NewService(prov))
	s.authMiddleware.Providers = s.providers
}

func (s *Service) isValidProviderName(name string) bool {
	if strings.TrimSpace(name) == "" {
		s.logger.Logf("[ERROR] provider has been ignored because its name is empty")
		return false
	}

	formatForbidden := func(name string) string {
		return fmt.Sprintf("provider has been ignored because its name contains forbidden characters: '%s'", name)
	}

	path, err := url.PathUnescape(name)
	if err != nil || path != name {
		s.logger.Logf("[ERROR] %s", formatForbidden(name))
		return false
	}
	if name != url.PathEscape(name) {
		s.logger.Logf("[ERROR] %s", formatForbidden(name))
		return false
	}
	// net/url package does not escape everything (https://github.com/golang/go/issues/5684)
	// It is better to reject all reserved characters from https://datatracker.ietf.org/doc/html/rfc3986#section-2.2
	if regexp.MustCompile(`[:/?#\[\]@!$&'\(\)*+,;=]`).MatchString(name) {
		s.logger.Logf("[ERROR] %s", formatForbidden(name))
		return false
	}

	return true
}

// AddProvider adds provider for given name
func (s *Service) AddProvider(name, cid, csecret string) {
	p := provider.Params{
		URL:                  s.opts.URL,
		JwtService:           s.jwtService,
		Issuer:               s.issuer,
		AvatarSaver:          s.avatarProxy,
		Cid:                  cid,
		Csecret:              csecret,
		L:                    s.logger,
		UserAttributes:       map[string]string{},
		AllowedRedirectHosts: s.opts.AllowedRedirectHosts,
	}
	s.addProviderByName(name, p)
}

// AddMicrosoftProvider adds microsoft provider with a configurable tenant.
// If tenant is empty, "common" is used. For single-tenant Entra ID apps,
// pass the directory (tenant) ID or domain name.
// For advanced configuration (e.g., UserAttributes), construct provider.Params directly.
func (s *Service) AddMicrosoftProvider(cid, csecret, tenant string) {
	p := provider.Params{
		URL:                  s.opts.URL,
		JwtService:           s.jwtService,
		Issuer:               s.issuer,
		AvatarSaver:          s.avatarProxy,
		Cid:                  cid,
		Csecret:              csecret,
		L:                    s.logger,
		UserAttributes:       map[string]string{},
		MicrosoftTenant:      tenant,
		AllowedRedirectHosts: s.opts.AllowedRedirectHosts,
	}
	s.addProvider(provider.NewMicrosoft(p))
}

// AddGithubProviderWithNumericID adds github provider deriving the user id from the immutable
// numeric account id instead of the login. Logins are released on rename or account removal and
// can be claimed by someone else, so an id derived from login may be inherited by the next holder
// of the name. This changes the id of every existing github user, see README for the migration note.
// If the response carries no usable numeric id the login-derived id is kept.
// For advanced configuration (e.g., UserAttributes), construct provider.Params directly.
func (s *Service) AddGithubProviderWithNumericID(cid, csecret string) {
	p := provider.Params{
		URL:                  s.opts.URL,
		JwtService:           s.jwtService,
		Issuer:               s.issuer,
		AvatarSaver:          s.avatarProxy,
		Cid:                  cid,
		Csecret:              csecret,
		L:                    s.logger,
		UserAttributes:       map[string]string{},
		GithubNumericID:      true,
		AllowedRedirectHosts: s.opts.AllowedRedirectHosts,
	}
	s.addProvider(provider.NewGithub(p))
}

// AddDevProvider with a custom host and port
func (s *Service) AddDevProvider(host string, port int) {
	p := provider.Params{
		URL:                  s.opts.URL,
		JwtService:           s.jwtService,
		Issuer:               s.issuer,
		AvatarSaver:          s.avatarProxy,
		L:                    s.logger,
		Port:                 port,
		Host:                 host,
		AllowedRedirectHosts: s.opts.AllowedRedirectHosts,
	}
	s.addProvider(provider.NewDev(p))
}

// AddAppleProvider allow SignIn with Apple ID
func (s *Service) AddAppleProvider(appleConfig provider.AppleConfig, privKeyLoader provider.PrivateKeyLoaderInterface) error {
	p := provider.Params{
		URL:                  s.opts.URL,
		JwtService:           s.jwtService,
		Issuer:               s.issuer,
		AvatarSaver:          s.avatarProxy,
		L:                    s.logger,
		AllowedRedirectHosts: s.opts.AllowedRedirectHosts,
	}

	// error checking at create need for catch one when apple private key init
	appleProvider, err := provider.NewApple(p, appleConfig, privKeyLoader)
	if err != nil {
		return fmt.Errorf("an AppleProvider creating failed: %w", err)
	}

	s.addProvider(appleProvider)
	return nil
}

// AddCustomProvider adds custom provider (e.g. https://gopkg.in/oauth2.v3)
func (s *Service) AddCustomProvider(name string, client Client, copts provider.CustomHandlerOpt) {
	p := provider.Params{
		URL:                  s.opts.URL,
		JwtService:           s.jwtService,
		Issuer:               s.issuer,
		AvatarSaver:          s.avatarProxy,
		Cid:                  client.Cid,
		Csecret:              client.Csecret,
		L:                    s.logger,
		AllowedRedirectHosts: s.opts.AllowedRedirectHosts,
	}
	s.addProvider(provider.NewCustom(name, p, copts))
}

// AddDirectProvider adds provider with direct check against data store
// it doesn't do any handshake and uses provided credChecker to verify user and password from the request
func (s *Service) AddDirectProvider(name string, credChecker provider.CredChecker) {
	dh := provider.DirectHandler{
		L:            s.logger,
		ProviderName: name,
		Issuer:       s.issuer,
		TokenService: s.jwtService,
		CredChecker:  credChecker,
		AvatarSaver:  s.avatarProxy,
	}
	s.addProvider(dh)
}

// AddDirectProviderWithUserIDFunc adds provider with direct check against data store and sets custom UserIDFunc allows
// to modify user's ID on the client side.
// it doesn't do any handshake and uses provided credChecker to verify user and password from the request
func (s *Service) AddDirectProviderWithUserIDFunc(name string, credChecker provider.CredChecker, ufn provider.UserIDFunc) {
	dh := provider.DirectHandler{
		L:            s.logger,
		ProviderName: name,
		Issuer:       s.issuer,
		TokenService: s.jwtService,
		CredChecker:  credChecker,
		AvatarSaver:  s.avatarProxy,
		UserIDFunc:   ufn,
	}
	s.addProvider(dh)
}

// AddVerifProvider adds provider user's verification sent by sender
func (s *Service) AddVerifProvider(name, msgTmpl string, sender provider.Sender) {
	s.verifConfirmStoreOnce.Do(func() {
		store := s.opts.VerifConfirmationStore
		// guard against a typed-nil VerifConfirmationStoreFunc: a non-nil
		// interface wrapping a nil func would survive the != nil check below
		// and silently disable replay protection (the handler-level guard
		// at LoginHandler then normalizes it to nil).
		if fn, ok := store.(provider.VerifConfirmationStoreFunc); ok && fn == nil {
			store = nil
		}
		if store != nil {
			s.verifConfirmStore = store
			return
		}
		s.verifConfirmStore = provider.NewInMemoryVerifStore()
	})
	dh := provider.VerifyHandler{
		L:                    s.logger,
		ProviderName:         name,
		Issuer:               s.issuer,
		TokenService:         s.jwtService,
		AvatarSaver:          s.avatarProxy,
		Sender:               sender,
		Template:             msgTmpl,
		UseGravatar:          s.useGravatar,
		URL:                  s.opts.URL,
		AllowedRedirectHosts: s.opts.AllowedRedirectHosts,
		ConfirmationStore:    s.verifConfirmStore,
	}
	s.addProvider(dh)
}

// AddCustomHandler adds user-defined self-implemented handler of auth provider
func (s *Service) AddCustomHandler(p provider.Provider) {
	s.addProvider(p)
}

// DevAuth makes dev oauth2 server, for testing and development only!
func (s *Service) DevAuth() (*provider.DevAuthServer, error) {
	p, err := s.Provider("dev") // peek dev provider
	if err != nil {
		return nil, fmt.Errorf("dev provider not registered: %w", err)
	}
	// make and start dev auth server
	return &provider.DevAuthServer{Provider: p.Provider.(provider.Oauth2Handler), L: s.logger}, nil
}

// Provider gets provider by name
func (s *Service) Provider(name string) (provider.Service, error) {
	for _, p := range s.providers {
		if p.Name() == name {
			return p, nil
		}
	}
	return provider.Service{}, fmt.Errorf("provider %s not found", name)
}

// Providers gets all registered providers
func (s *Service) Providers() []provider.Service {
	return s.providers
}

// TokenService returns token.Service
func (s *Service) TokenService() *token.Service {
	return s.jwtService
}

// AvatarProxy returns the avatar.Proxy configured on the service, or nil if no AvatarStore was set.
func (s *Service) AvatarProxy() *avatar.Proxy {
	return s.avatarProxy
}
