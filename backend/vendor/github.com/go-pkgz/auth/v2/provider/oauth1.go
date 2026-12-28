package provider

import (
	"net/http"
	"time"

	"github.com/dghubble/oauth1"
	"github.com/go-pkgz/rest"

	"github.com/go-pkgz/auth/v2/logger"
	"github.com/go-pkgz/auth/v2/token"
)

// Oauth1Handler implements /login, /callback and /logout handlers for oauth1 flow
type Oauth1Handler struct {
	Params
	name    string
	infoURL string
	conf    oauth1.Config
	mapUser func(UserData, []byte) token.User // map info from InfoURL to User
}

// Name returns provider name
func (h Oauth1Handler) Name() string { return h.name }

// LoginHandler - GET /login?from=redirect-back-url&[site|aud]=siteID&session=1&noava=1
func (h Oauth1Handler) LoginHandler(w http.ResponseWriter, r *http.Request) {
	h.Logf("[DEBUG] login with %s", h.Name())

	// setting RedirectURL to {rootURL}/{routingPath}/{provider}/callback
	// e.g. http://localhost:8080/auth/twitter/callback
	h.conf.CallbackURL = h.makeRedirURL(r.URL.Path)
	h.conf.HTTPClient = tokenClient(r, h.conf.HTTPClient)

	requestToken, requestSecret, err := h.conf.RequestToken()
	if err != nil {
		rest.SendErrorJSON(w, r, h.L, http.StatusInternalServerError, err, "failed to get request token")
		return
	}

	// use requestSecret as a state in oauth2
	if _, ok := h.saveHandshake(w, r, h.name, token.Handshake{State: requestSecret}); !ok {
		return
	}

	authURL, err := h.conf.AuthorizationURL(requestToken)
	if err != nil {
		rest.SendErrorJSON(w, r, h.L, http.StatusInternalServerError, err, "failed to obtain oauth1 URL")
		return
	}

	http.Redirect(w, r, authURL.String(), http.StatusFound)
}

// AuthHandler fills user info and redirects to "from" url. This is callback url redirected locally by browser
// GET /callback
func (h Oauth1Handler) AuthHandler(w http.ResponseWriter, r *http.Request) {
	logReq := withoutQuery(r)
	oauthClaims, ok := h.loadHandshake(w, r, h.name)
	if !ok {
		return
	}

	requestToken, verifier, err := oauth1.ParseAuthorizationCallback(r)
	if err != nil {
		rest.SendErrorJSON(w, logReq, h.L, http.StatusInternalServerError, err, "failed to parse response from oauth1 server")
		return
	}

	h.conf.HTTPClient = tokenClient(r, h.conf.HTTPClient)
	accessToken, accessSecret, err := h.conf.AccessToken(requestToken, oauthClaims.Handshake.State, verifier)
	if err != nil {
		rest.SendErrorJSON(w, logReq, h.L, http.StatusInternalServerError, err, "failed to get accessToken and accessSecret")
		return
	}

	tok := oauth1.NewToken(accessToken, accessSecret)
	client := h.conf.Client(r.Context(), tok)

	u, ok := h.loadUser(w, r, client, h.infoURL, h.mapUser)
	if !ok || !h.saveAvatar(w, r, &u, oauthClaims.NoAva, &http.Client{Timeout: 5 * time.Second}) {
		return
	}

	if !h.startSession(w, r, h.name, &u, oauthClaims) {
		return
	}

	h.Logf("[DEBUG] user info %s", userLogSummary(u))

	h.redirectBack(w, r, &u, oauthClaims.Handshake.From)
}

// LogoutHandler - GET /logout
func (h Oauth1Handler) LogoutHandler(w http.ResponseWriter, r *http.Request) { h.logout(w, r) }

// initOauth1Handler makes oauth1 handler for given provider
func initOauth1Handler(p Params, service Oauth1Handler) Oauth1Handler {
	if p.L == nil {
		p.L = logger.NoOp
	}
	p.Logf("[INFO] init oauth1 service %s", service.name)
	service.Params = p
	service.conf.ConsumerKey = p.Cid
	service.conf.ConsumerSecret = p.Csecret

	p.Logf("[DEBUG] created %s oauth1, id=%s, redir=%s, endpoint=%s",
		service.name, service.Cid, service.makeRedirURL("/{route}/"+service.name+"/"), service.conf.Endpoint)
	return service
}

// tokenClient returns the client for the token requests of oauth1, whose calls take no context: when the request r
// has a deadline, the client's timeout ends with it
func tokenClient(r *http.Request, client *http.Client) *http.Client {
	deadline, ok := r.Context().Deadline()
	if !ok {
		return client
	}
	res := *http.DefaultClient // what oauth1 uses without a client
	if client != nil {
		res = *client
	}
	if remaining := time.Until(deadline); res.Timeout == 0 || remaining < res.Timeout {
		res.Timeout = max(remaining, time.Millisecond) // zero would mean no timeout at all
	}
	return &res
}
