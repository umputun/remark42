package cmd

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-pkgz/auth/v2"
	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/provider"
	"github.com/go-pkgz/auth/v2/provider/sender"
	"github.com/go-pkgz/auth/v2/token"
	cache "github.com/go-pkgz/lcw/v2"
	log "github.com/go-pkgz/lgr"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2"

	"github.com/umputun/remark42/backend/app/rest"
	"github.com/umputun/remark42/backend/app/rest/api"
	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/service"
	"github.com/umputun/remark42/backend/app/templates"
)

// addAuthProviders registers the configured sign-in providers and returns how many the authenticator
// has in total, the Telegram one registered earlier by makeTelegramAuth included. The count is taken
// from the authenticator, so email and anonymous sign-in, which need no OAuth2 provider, count as well.
func (s *ServerCommand) addAuthProviders(authenticator *auth.Service) (int, error) {
	if s.Auth.Apple.CID != "" && s.Auth.Apple.TID != "" && s.Auth.Apple.KID != "" {
		err := authenticator.AddAppleProvider(
			provider.AppleConfig{
				ClientID: s.Auth.Apple.CID,
				TeamID:   s.Auth.Apple.TID,
				KeyID:    s.Auth.Apple.KID,
			},
			provider.LoadApplePrivateKeyFromFile(s.Auth.Apple.PrivateKeyFilePath),
		)
		if err != nil {
			return 0, err
		}
	}
	// registration order is the order of providers in /api/v1/config
	for _, p := range []struct{ name, cid, csec string }{
		{"google", s.Auth.Google.CID, s.Auth.Google.CSEC},
		{"github", s.Auth.Github.CID, s.Auth.Github.CSEC},
		{"facebook", s.Auth.Facebook.CID, s.Auth.Facebook.CSEC},
		{"microsoft", s.Auth.Microsoft.CID, s.Auth.Microsoft.CSEC},
		{"yandex", s.Auth.Yandex.CID, s.Auth.Yandex.CSEC},
		{"twitter", s.Auth.Twitter.CID, s.Auth.Twitter.CSEC},
		{"patreon", s.Auth.Patreon.CID, s.Auth.Patreon.CSEC},
		{"discord", s.Auth.Discord.CID, s.Auth.Discord.CSEC},
	} {
		if p.cid == "" || p.csec == "" {
			continue
		}
		switch p.name {
		case "microsoft":
			authenticator.AddMicrosoftProvider(p.cid, p.csec, s.Auth.Microsoft.Tenant)
		case "github":
			// the user ID is made from the numeric account ID and the login goes into an attribute, for
			// bindGithubAccount; the other parameters are the ones the authenticator gives its own providers
			authenticator.AddCustomHandler(provider.NewGithub(provider.Params{
				URL:                  s.authURL(),
				JwtService:           authenticator.TokenService(),
				Issuer:               authIssuer,
				AvatarSaver:          authenticator.AvatarProxy(),
				Cid:                  p.cid,
				Csecret:              p.csec,
				L:                    authLogger(),
				UserAttributes:       provider.UserAttributes{"login": githubLoginAttr},
				GithubNumericID:      true,
				AllowedRedirectHosts: s.allowedRedirectHosts(),
			}))
		default:
			authenticator.AddProvider(p.name, p.cid, p.csec)
		}
	}

	if s.Auth.Custom.isConfigured() {
		missing := s.Auth.Custom.missingRequired()
		if len(missing) > 0 {
			return 0, fmt.Errorf("custom oauth provider configuration is incomplete, missing: %s", strings.Join(missing, ", "))
		}

		customName := strings.ToLower(strings.TrimSpace(s.Auth.Custom.Name))
		if !validCustomProviderName.MatchString(customName) {
			return 0, fmt.Errorf("custom oauth provider name %q is invalid, expected pattern %q", customName, validCustomProviderName.String())
		}
		if slices.Contains(reservedCustomProviderNames, customName) {
			return 0, fmt.Errorf("custom oauth provider name %q is reserved", customName)
		}

		// registered as a handler of our own making and not with AddCustomProvider, which gives the
		// provider the avatar proxy as it is: the proxy requests any address the user info names as
		// the picture. The other parameters are the ones getAuthenticator gives the authenticator,
		// which hands them to the providers it makes itself
		params := provider.Params{
			URL:                  s.authURL(),
			JwtService:           authenticator.TokenService(),
			Issuer:               authIssuer,
			AvatarSaver:          customAvatarSaver{proxy: authenticator.AvatarProxy()},
			Cid:                  s.Auth.Custom.CID,
			Csecret:              s.Auth.Custom.CSEC,
			L:                    authLogger(),
			AllowedRedirectHosts: s.allowedRedirectHosts(),
		}
		authenticator.AddCustomHandler(provider.NewCustom(customName, params, provider.CustomHandlerOpt{
			Endpoint: oauth2.Endpoint{
				AuthURL:  s.Auth.Custom.AuthURL,
				TokenURL: s.Auth.Custom.TokenURL,
			},
			InfoURL: s.Auth.Custom.InfoURL,
			Scopes:  s.Auth.Custom.Scopes,
			MapUserFn: func(data provider.UserData, raw []byte) token.User {
				return customProviderUser(customName, data, raw, s.Auth.Custom)
			},
		}))
	}

	if s.Auth.Dev {
		log.Print("[INFO] dev access enabled")
		u, errURL := url.Parse(s.RemarkURL)
		if errURL != nil {
			return 0, fmt.Errorf("can't parse Remark42 URL: %w", errURL)
		}
		authenticator.AddDevProvider(u.Hostname(), 8084)
	}

	if s.Auth.Email.Enable && s.hasAuthEmailSender() { // without a sender every mail fails, checkEmailSenders reports it
		params := sender.EmailParams{
			Host:               s.SMTP.Host,
			Port:               s.SMTP.Port,
			HELOHost:           s.SMTP.HELOHost,
			SMTPUserName:       s.SMTP.Username,
			SMTPPassword:       s.SMTP.Password,
			TimeOut:            s.SMTP.TimeOut,
			StartTLS:           s.SMTP.StartTLS,
			LoginAuth:          s.SMTP.LoginAuth,
			TLS:                s.SMTP.TLS,
			InsecureSkipVerify: s.SMTP.InsecureSkipVerify,
			Charset:            "UTF-8",
			From:               s.Auth.Email.From,
			Subject:            s.Auth.Email.Subject,
			ContentType:        s.Auth.Email.ContentType,
		}
		sndr := newEmailSender(params, log.Default())
		tmpl, err := templates.Read(s.Auth.Email.MsgTemplate)
		if err != nil {
			return 0, err
		}
		authenticator.AddVerifProvider("email", string(tmpl), sndr)
	}

	if s.Auth.Anonymous {
		log.Print("[INFO] anonymous access enabled")
		authenticator.AddDirectProviderWithUserIDFunc("anonymous", provider.CredCheckerFunc(checkAnonymousName),
			anonymousUserID(s.SharedSecret))
	}

	return len(authenticator.Providers()), nil
}

// hasAuthEmailSender tells whether email login has the from address it needs to send a mail
func (s *ServerCommand) hasAuthEmailSender() bool { return strings.TrimSpace(s.Auth.Email.From) != "" }

// newEmailSender makes the sender of sign-in emails. Its debug line names the recipient, so the address is masked
func newEmailSender(params sender.EmailParams, l log.L) *sender.Email {
	return sender.NewEmailClient(params, rest.MaskedLog{L: l})
}

// anonymousUserID makes the user ID of an anonymous login from the name and the client address, so
// users with the same name coming from different addresses get different IDs. The ID is public and so
// is the name, so the value is an HMAC keyed by the shared secret: a plain hash of the two would give
// the address away to anyone trying every IPv4 address. The separator is a character a name can't
// contain, so a name ending in digits and a shorter address can't add up to another user's input.
// The result is 40 hex characters, which the auth library uses as is.
func anonymousUserID(secret string) func(user string, r *http.Request) string {
	return func(user string, r *http.Request) string {
		return store.HashValue(user+"|"+r.RemoteAddr, secret)
	}
}

// checkAnonymousName accepts a name for anonymous login by the rule of store.CheckUserName. A rejected name
// is logged through the mask, as an email address can be typed here
func checkAnonymousName(user, _ string) (bool, error) {
	if err := store.CheckUserName(user); err != nil {
		log.Printf("[WARN] anonymous login refused for %q: %v", store.MaskForLog(user), err)
		return false, nil
	}
	return true, nil
}

// creates and registers telegram auth, which we need separately from other auth providers
func (s *ServerCommand) makeTelegramAuth(authenticator *auth.Service) (*provider.TelegramHandler, error) {
	if !s.Auth.Telegram {
		return nil, nil
	}

	client := &http.Client{Timeout: s.Telegram.Timeout}

	// the public api unless an operator points it elsewhere. A bad base url stops the server because
	// every request carries the bot token in its path; a base that resolves somewhere unintended
	// ships the token there, and an operator who set the option meant it to be used
	tgAPI := provider.NewTelegramAPI(s.Telegram.Token, client)
	if s.Telegram.APIURL != "" {
		withBase, err := provider.NewTelegramAPIWithBaseURL(s.Telegram.Token, client, s.Telegram.APIURL)
		if err != nil {
			return nil, fmt.Errorf("failed to make telegram auth: %w", err)
		}
		tgAPI = withBase
	}

	telegram := &provider.TelegramHandler{
		ProviderName: "telegram",
		ErrorMsg:     "Authentication request was not found or expired.",
		SuccessMsg:   "✅ You have successfully authenticated, check the web!",
		Telegram:     tgAPI,
		L:            log.Default(),
		TokenService: authenticator.TokenService(),
		AvatarSaver:  authenticator.AvatarProxy(),
	}
	authenticator.AddCustomHandler(telegram)
	return telegram, nil
}

// authIssuer is the issuer of the tokens the authenticator and its providers sign
const authIssuer = "remark42"

// authURL returns the address the authenticator and its providers build their own links from
func (s *ServerCommand) authURL() string {
	return strings.TrimSuffix(s.RemarkURL, "/")
}

// allowedRedirectHosts returns the hosts a sign-in may send the user back to, besides the host of
// RemarkURL itself
func (s *ServerCommand) allowedRedirectHosts() token.AllowedHosts {
	return token.AllowedHostsFunc(func() ([]string, error) {
		return s.getAllowedRedirectHosts(), nil
	})
}

// getAllowedRedirectHosts returns the hosts of ALLOWED_HOSTS in the form go-pkgz/auth's redirect validator expects:
// host:port allows that port only, a host alone allows any. An entry with a `*` anywhere allows no redirect
func (s *ServerCommand) getAllowedRedirectHosts() []string {
	plain := slices.DeleteFunc(slices.Clone(s.AllowedHosts), func(entry string) bool { return strings.Contains(entry, "*") })
	hosts := []string{}
	for _, h := range api.ParseAllowedHosts(plain) {
		if h.Port != "" {
			hosts = append(hosts, net.JoinHostPort(h.Name, h.Port))
			continue
		}
		hosts = append(hosts, h.Name)
	}
	return hosts
}

// authLogger returns the logger of the authenticator and its providers. Their error lines carry
// the request url, which holds the address during email sign-in, so every line is masked
func authLogger() rest.MaskedLog {
	return rest.MaskedLog{L: log.Default()}
}

// getAuthenticator creates new authenticator service, which doesn't have any auth providers enabled
// getAuthenticator makes the auth service. confirmations, when not nil, records the redeemed email confirmations,
// otherwise the service keeps its own record in memory.
func (s *ServerCommand) getAuthenticator(ds *service.DataStore, avas avatar.Store, admns admin.Store, authRefreshCache *authRefreshCache,
	confirmations provider.VerifConfirmationStore) *auth.Service {
	// claimsUpd sets what the store and the options say about a user, on a new token and on a refresh
	claimsUpd := func(c token.Claims) token.Claims {
		if c.User == nil {
			return c
		}
		// audience is a slice but we set it to a single element, and situation when there is no audience or there are more than one is unexpected
		if len(c.Audience) != 1 {
			return c
		}
		audience := c.Audience[0]

		bindGithubAccount(c.User, audience, ds)
		if s.SubscribersOnly {
			updatePaidSub(c.User, time.Now())
		}
		c.User.SetAdmin(ds.IsAdmin(audience, c.User.ID))
		c.User.SetBoolAttr("blocked", ds.IsBlocked(audience, c.User.ID))
		var err error
		c.User.Email, err = ds.GetUserEmail(audience, c.User.ID)
		if err != nil {
			log.Printf("[WARN] can't read email for %s, %v", c.User.ID, err)
		}

		// don't allow anonymous and email with admins names
		// exclude admin from impersonation detection over email, it prevents a valid admin to login with RestrictedNames
		if strings.HasPrefix(c.User.ID, "anonymous_") || (strings.HasPrefix(c.User.ID, "email_") && !c.User.IsAdmin()) {
			for _, a := range s.RestrictedNames {
				if strings.EqualFold(strings.TrimSpace(c.User.Name), a) {
					c.User.SetBoolAttr("blocked", true)
					log.Print(impersonationLogLine(c.User))
					break
				}
			}
		}

		return c
	}

	return auth.NewService(auth.Opts{
		URL:            s.authURL(),
		Issuer:         authIssuer,
		TokenDuration:  s.Auth.TTL.JWT,
		CookieDuration: s.Auth.TTL.Cookie,
		SendJWTHeader:  s.Auth.SendJWTHeader,
		SameSiteCookie: s.parseSameSite(s.Auth.SameSite),
		SecureCookies:  strings.HasPrefix(s.RemarkURL, "https://"),
		// enable the `from` redirect allowlist in go-pkgz/auth v2.1.2+ — limits
		// post-auth redirects to RemarkURL's own host plus any configured
		// AllowedHosts. Prevents the OAuth open-redirect / phishing vector.
		AllowedRedirectHosts: s.allowedRedirectHosts(),
		SecretReader: token.SecretFunc(func(aud string) (string, error) { // get secret per site
			return admns.Key(aud)
		}),
		AudienceReader:         s.tokenAudiences(),
		VerifConfirmationStore: confirmations,
		ClaimsUpd:              token.ClaimsUpdFunc(claimsUpd),
		AdminPasswd:            s.AdminPasswd,
		Validator: token.ValidatorFunc(func(_ string, claims token.Claims) bool { // check on each auth call (in middleware)
			if claims.User == nil {
				return false
			}
			if claims.User.Audience == "" { // reject empty aud, made with old (pre 0.8.x) version of auth package
				return false
			}
			// a delete-me token names the user and is signed like a session, but it is handed to the
			// admin, so it must only ever work as the deletion request it is
			if claims.User.BoolAttr("delete_me") {
				return false
			}
			if !s.servesAudience(claims.Audience) {
				return false
			}
			if claims.User.BoolAttr("blocked") {
				return false
			}
			// the middleware checks the claims it refreshes an expired token to, but a refresh it has
			// cached carries the block state of the moment it was cached, so an expired token is also
			// judged here by the claims a refresh gives it now. A cookie refreshed before a block, sent
			// again and again, would otherwise pass while that refresh stays cached. The user is
			// copied, the claims in hand stay as they came
			if tokenExpired(claims) {
				user := *claims.User
				user.Attributes = maps.Clone(user.Attributes)
				claims.User = &user
				return !claimsUpd(claims).User.BoolAttr("blocked")
			}
			return true
		}),
		JWTQuery:            api.QueryTokenParam, // not the default "token", which carries the delete-me token
		DisableJWTQuery:     true,                // a token is never taken from a URL, where somebody else can put one
		AuthRoutePath:       "/auth",             // endpoints answer at one path, sign-out also per provider, see api.Rest.routes
		AvatarStore:         avas,
		AvatarResizeLimit:   s.Avatar.RszLmt,
		AvatarIdenticonSize: identiconSize,
		AvatarRoutePath:     api.AvatarRoutePath,
		Logger:              authLogger(),
		RefreshCache:        authRefreshCache,
		UseGravatar:         true,
		AudSecrets:          s.Admin.RPC.SecretPerSite,
	})
}

// impersonationLogLine makes the log line for a user blocked for taking a restricted name. It names
// the user's ID and name only: the user in the claims also carries the notification email, which
// must stay out of the log.
func impersonationLogLine(u *token.User) string {
	return fmt.Sprintf("[INFO] blocked %s (%s), attempt to impersonate (restricted names)", u.ID, store.MaskForLog(u.Name))
}

// updatePaidSub limits the paid status Patreon reports at a sign-in to rest.PaidSubPeriod, for subscribers-only
// mode. It has to run before the claims updater sets any attribute of its own: a user without the "blocked"
// attribute comes straight from the provider at a sign-in, the only time Patreon is asked, and the end of
// the paid status is counted from then. Every token remark42 has made carries that attribute, so a refresh
// keeps the end it finds, and a paid status that has ended or has no end, as in a token from before this
// limit, is dropped until the next sign-in with Patreon
func updatePaidSub(u *token.User, now time.Time) {
	if !u.IsPaidSub() {
		return
	}
	if _, refresh := u.Attributes["blocked"]; !refresh {
		rest.SetPaidSubUntil(u, now.Add(rest.PaidSubPeriod))
		return
	}
	if !rest.PaidSubActive(*u, now) {
		u.SetPaidSub(false)
	}
}

// tokenExpired reports whether the auth middleware takes the token of these claims for an expired
// one, which it then refreshes. It is the check of token.Service.IsExpired, made without the service
func tokenExpired(claims token.Claims) bool {
	return errors.Is(jwt.NewValidator(jwt.WithExpirationRequired()).Validate(claims), jwt.ErrTokenExpired)
}

// tokenAudiences limits the audience of issued and accepted tokens to the configured sites when
// remark42 keeps the data itself. The audience is the site a user names at login, and it is echoed
// back in responses and error messages, so a value nothing serves must not be accepted at all. A
// remote store decides which sites exist on its side, so with one any audience is let through.
func (s *ServerCommand) tokenAudiences() token.Audience {
	if s.Store.Type != "bolt" {
		return nil
	}
	sites := slices.Clone(s.Sites)
	return token.AudienceFunc(func() ([]string, error) { return sites, nil })
}

// servesAudience reports whether every audience in a token is a configured site, compared exactly.
// tokenAudiences restricts the auth package's own check, which ignores case, while the bolt store
// keys sites by the exact name
func (s *ServerCommand) servesAudience(auds []string) bool {
	if s.Store.Type != "bolt" {
		return true
	}
	for _, aud := range auds {
		if !slices.Contains(s.Sites, aud) {
			return false
		}
	}
	return true
}

func (s *ServerCommand) parseSameSite(ss string) http.SameSite {
	switch strings.ToLower(ss) {
	case "default":
		return http.SameSiteDefaultMode
	case "none":
		return http.SameSiteNoneMode
	case "lax":
		return http.SameSiteLaxMode
	case "strict":
		return http.SameSiteStrictMode
	default:
		return http.SameSiteDefaultMode
	}
}

// authRefreshCache used by authenticator to minimize repeatable token refreshes
type authRefreshCache struct {
	cache.LoadingCache[token.Claims]
}

func newAuthRefreshCache() *authRefreshCache {
	o := cache.NewOpts[token.Claims]()
	expirableCache, _ := cache.NewExpirableCache(o.TTL(5 * time.Minute))
	return &authRefreshCache{LoadingCache: expirableCache}
}

// Get implements cache getter with key converted to string
func (c *authRefreshCache) Get(key string) (token.Claims, bool) {
	return c.Peek(key)
}

// Set implements cache setter with key converted to string. It replaces an entry already there:
// the middleware sets the claims of a new refresh when the cached ones have expired
func (c *authRefreshCache) Set(key string, value token.Claims) {
	c.Delete(key)
	_, _ = c.LoadingCache.Get(key, func() (token.Claims, error) { return value, nil })
}
