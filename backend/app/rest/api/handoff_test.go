package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/go-pkgz/auth/v2"
	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/provider"
	"github.com/go-pkgz/auth/v2/token"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// browserJar is the cookies one storage partition of a browser holds: the popup's first-party jar,
// or the jar of the frame on another site. Only name and value matter to the server
type browserJar map[string]string

func (j browserJar) header() string {
	pairs := make([]string, 0, len(j))
	for k, v := range j {
		pairs = append(pairs, k+"="+v)
	}
	return strings.Join(pairs, "; ")
}

// take applies the Set-Cookie lines of a response and returns them parsed, by name
func (j browserJar) take(t *testing.T, hdr http.Header) map[string]*http.Cookie {
	t.Helper()
	set := map[string]*http.Cookie{}
	for _, line := range hdr.Values("Set-Cookie") {
		c, err := http.ParseSetCookie(line)
		require.NoError(t, err, line)
		set[c.Name] = c
		if c.MaxAge < 0 || c.Value == "" {
			delete(j, c.Name)
			continue
		}
		j[c.Name] = c.Value
	}
	return set
}

// fakeIDP is an OAuth2 provider on a third site. Its authorize step signs in whoever the test names
// with the "as" parameter, and passes that name on through the code and the access token. A token
// request waits for gate, when one is given
func fakeIDP(t *testing.T, gate ...<-chan struct{}) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {"c-" + q.Get("as")}, "state": {q.Get("state")}}.Encode(),
			http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		for _, g := range gate {
			<-g
		}
		require.NoError(t, r.ParseForm())
		assert.NotEmpty(t, r.PostForm.Get("code_verifier"), "the library keeps using PKCE")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":"at-%s","token_type":"bearer"}`, strings.TrimPrefix(r.PostForm.Get("code"), "c-"))
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer at-")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":%q,"name":%q}`, name, name)
	})
	idp := httptest.NewServer(mux)
	t.Cleanup(idp.Close)
	return idp
}

// handoffEnv is a remark42 with the fake provider registered as "fake", and a browser: the popup's
// first-party jar and the jar of a frame embedded on another site, which shares nothing with it
type handoffEnv struct {
	t     *testing.T
	ts    *httptest.Server
	srv   *Rest
	idp   *httptest.Server
	popup browserJar
	frame browserJar
	seq   int // requests sent, for the client address of the next one
}

func newHandoffEnv(t *testing.T, hooks ...func(srv *Rest)) *handoffEnv {
	t.Helper()
	return newHandoffEnvWith(t, fakeIDP(t), hooks...)
}

// newHandoffEnvWith is newHandoffEnv with a provider of the caller's
func newHandoffEnvWith(t *testing.T, idp *httptest.Server, hooks ...func(srv *Rest)) *handoffEnv {
	t.Helper()
	return newHandoffEnvMapping(t, idp, nil, hooks...)
}

// newHandoffEnvMapping is newHandoffEnvWith calling onMap, when not nil, as the provider's user is mapped
func newHandoffEnvMapping(t *testing.T, idp *httptest.Server, onMap func(), hooks ...func(srv *Rest)) *handoffEnv {
	t.Helper()
	hooks = append([]func(srv *Rest){func(srv *Rest) {
		srv.handoffWait = 50 * time.Millisecond
		srv.Authenticator.AddCustomProvider("fake", auth.Client{Cid: "cid", Csecret: "csecret"}, provider.CustomHandlerOpt{
			Endpoint: oauth2.Endpoint{AuthURL: idp.URL + "/authorize", TokenURL: idp.URL + "/token", AuthStyle: oauth2.AuthStyleInParams},
			InfoURL:  idp.URL + "/user",
			MapUserFn: func(data provider.UserData, _ []byte) token.User {
				if onMap != nil {
					onMap()
				}
				return token.User{ID: "fake_" + data.Value("id"), Name: data.Value("name")}
			},
		})
	}}, hooks...)
	ts, srv := startupT(t, hooks...)
	return &handoffEnv{t: t, ts: ts, srv: srv, idp: idp, popup: browserJar{}, frame: browserJar{}}
}

// local turns an absolute url on the configured remark42 address into one on the test server
func (e *handoffEnv) local(u string) string {
	if strings.HasPrefix(u, "/") {
		return e.ts.URL + u
	}
	return strings.Replace(u, e.srv.RemarkURL, e.ts.URL, 1)
}

// reply is what do keeps of a response, whose body it has read and closed
type reply struct {
	StatusCode int
	Header     http.Header
}

// do sends a request with the cookies of jar, applies what it sets, and does not follow redirects
func (e *handoffEnv) do(jar browserJar, method, u string, body any, hdr map[string]string) (resp reply, set map[string]*http.Cookie, text string) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(e.t, err)
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, e.local(u), rd)
	require.NoError(e.t, err)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c := jar.header(); c != "" {
		req.Header.Set("Cookie", c)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	// the auth routes take two requests a second from one address on a path, and a test asks faster
	// than that. Each request comes from an address of its own, which the server takes from X-Real-IP
	// with no trusted proxy configured, so none waits on the limiter
	e.seq++
	req.Header.Set("X-Real-IP", fmt.Sprintf("8.8.%d.%d", e.seq/250, e.seq%250+1))
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := client.Do(req)
	require.NoError(e.t, err)
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	require.NoError(e.t, err)
	require.NotEqual(e.t, http.StatusTooManyRequests, r.StatusCode, "%s %s", method, u)
	return reply{StatusCode: r.StatusCode, Header: r.Header}, jar.take(e.t, r.Header), string(b)
}

// verifier returns a fresh verifier and its S256 challenge, as the widget makes one per attempt
func newVerifier(t *testing.T) (verifier, challenge string) {
	t.Helper()
	b := make([]byte, 32)
	_, err := rand.Read(b)
	require.NoError(t, err)
	verifier = base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

const handoffFrom = "https://demo.remark42.com/web/iframe.html?selfClose"

// navigation is the fetch metadata of a top-level navigation, which the popup's request is
var navigation = map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}

var dataAttrRe = regexp.MustCompile(`data-([a-z]+)="([^"]*)"`)

// start opens the popup on the start page and returns its data attributes
func (e *handoffEnv) start(challenge string) map[string]string {
	e.t.Helper()
	resp, set, body := e.do(e.popup, "GET", "/auth/handoff/start?"+url.Values{"provider": {"fake"}, "site": {"remark42"},
		"from": {handoffFrom}, "challenge": {challenge}}.Encode(), nil, navigation)
	require.Equal(e.t, http.StatusOK, resp.StatusCode, body)
	data := map[string]string{}
	for _, m := range dataAttrRe.FindAllStringSubmatch(body, -1) {
		data[m[1]] = html.UnescapeString(m[2])
	}
	require.NotEmpty(e.t, data["txn"], body)
	require.Contains(e.t, set, e.srv.handoffsForTest().bindingName(data["txn"]), "the popup is bound to this browser")
	return data
}

// login runs an ordinary provider round in the popup from loginURL, signing in as user, and returns
// the callback's response
func (e *handoffEnv) login(loginURL, user string) (callback reply, set map[string]*http.Cookie) {
	e.t.Helper()
	resp, _, body := e.do(e.popup, "GET", loginURL, nil, nil)
	require.Equal(e.t, http.StatusFound, resp.StatusCode, body)
	authorize := resp.Header.Get("Location") + "&as=" + user
	resp, _, _ = e.do(browserJar{}, "GET", authorize, nil, nil) // the provider's own site has no remark42 cookie
	require.Equal(e.t, http.StatusFound, resp.StatusCode)
	callback, set, body = e.do(e.popup, "GET", resp.Header.Get("Location"), nil, nil)
	require.Equal(e.t, http.StatusSeeOther, callback.StatusCode, body)
	return callback, set
}

func (e *handoffEnv) status(txn, verifier string) (code int, status, user string) {
	e.t.Helper()
	resp, _, body := e.do(e.frame, "POST", "/auth/handoff/status", handoffRequest{Txn: txn, Verifier: verifier}, nil)
	var out struct{ Status, User string }
	if resp.StatusCode == http.StatusOK {
		require.NoError(e.t, json.Unmarshal([]byte(body), &out), body)
	}
	return resp.StatusCode, out.Status, out.User
}

// user asks /api/v1/user from jar as a widget framed by another host does, with the xsrf token of
// the cookie it reads. A header in hdr set to "" leaves it out
func (e *handoffEnv) user(jar browserJar, xsrfCookie string, hdr ...map[string]string) (code int, id string) {
	e.t.Helper()
	h := map[string]string{"X-XSRF-TOKEN": jar[xsrfCookie], partitionedCookieHeader: "1"}
	for _, m := range hdr {
		maps.Copy(h, m)
	}
	resp, _, body := e.do(jar, "GET", "/api/v1/user?site=remark42", nil, h)
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, ""
	}
	var u struct{ ID string }
	require.NoError(e.t, json.Unmarshal([]byte(body), &u), body)
	return resp.StatusCode, u.ID
}

// TestHandoff_CrossSite is the sign-in of a frame that sees none of remark42's own cookies: the
// popup signs in as usual, and the frame ends up with a session of its own for the same account
func TestHandoff_CrossSite(t *testing.T) {
	logs := captureLog(t)
	e := newHandoffEnv(t)
	verifier, challenge := newVerifier(t)

	data := e.start(challenge)
	assert.Equal(t, e.srv.RemarkURL+"/auth/fake/login?"+url.Values{"from": {handoffFrom}, "site": {"remark42"}}.Encode(),
		data["fallback"], "the fallback is the login the widget links to")
	next, err := url.Parse(data["next"])
	require.NoError(t, err)
	assert.Equal(t, "/auth/fake/login", next.Path)
	assert.Equal(t, e.srv.RemarkURL+"/auth/handoff/done?txn="+data["txn"], next.Query().Get("from"))

	code, status, _ := e.status(data["txn"], verifier)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "pending", status)

	resp, set := e.login(data["next"], "bob")
	assert.Equal(t, e.srv.RemarkURL+"/auth/handoff/done?txn="+data["txn"], resp.Header.Get("Location"))
	assert.Contains(t, set, "JWT", "the popup's own first-party session is written as before")
	require.Contains(t, set, e.srv.handoffsForTest().bindingName(data["txn"]))
	assert.Negative(t, set[e.srv.handoffsForTest().bindingName(data["txn"])].MaxAge, "the binding is spent")

	code, status, user := e.status(data["txn"], verifier)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "done", status)
	assert.Equal(t, "fake_bob", user)

	code, _ = e.user(e.frame, "XSRF-TOKEN")
	require.Equal(t, http.StatusUnauthorized, code, "the frame has no session of its own yet")

	resp, set, body := e.do(e.frame, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, nil)
	require.Equal(t, http.StatusNoContent, resp.StatusCode, body)
	for _, name := range []string{embeddedJWTCookie, embeddedXSRFCookie} {
		require.Contains(t, set, name)
		assert.True(t, set[name].Partitioned, name)
		assert.True(t, set[name].Secure, name)
		assert.Equal(t, http.SameSiteNoneMode, set[name].SameSite, name)
	}
	assert.True(t, set[embeddedJWTCookie].HttpOnly, "no token reaches script")
	assert.NotContains(t, set, "JWT", "the ordinary pair is not touched")
	assert.NotContains(t, set, "XSRF-TOKEN")
	assert.Empty(t, resp.Header.Get("X-JWT"))
	assert.NotEqual(t, e.popup["XSRF-TOKEN"], e.frame[embeddedXSRFCookie], "a session of its own, not the popup's")

	code, id := e.user(e.frame, embeddedXSRFCookie)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "fake_bob", id)

	resp, _, _ = e.do(e.frame, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, nil)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode, "a transaction hands out one session")
	assert.NotContains(t, logs.String(), verifier, "the verifier redeems a sign-in, it stays out of the log")
	assert.Contains(t, logs.String(), "/auth/handoff/redeem", "the requests are logged")
}

// TestHandoff_SessionsStayApart signs the site in as one account and the frame as another, in a
// browser that sends the frame both, as Chrome does with SameSite=None
func TestHandoff_SessionsStayApart(t *testing.T) {
	e := newHandoffEnv(t)

	// alice on remark42's own site, before anything else
	e.login("/auth/fake/login?"+url.Values{"from": {handoffFrom}, "site": {"remark42"}}.Encode(), "alice")
	code, id := e.user(e.popup, "XSRF-TOKEN")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "fake_alice", id)

	verifier, challenge := newVerifier(t)
	data := e.start(challenge)
	e.login(data["next"], "bob")
	resp, _, body := e.do(e.frame, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, nil)
	require.Equal(t, http.StatusNoContent, resp.StatusCode, body)

	// the popup's first-party write made the site bob, as it does today; alice signs in there again
	e.login("/auth/fake/login?"+url.Values{"from": {handoffFrom}, "site": {"remark42"}}.Encode(), "alice")

	both := browserJar{}
	maps.Copy(both, e.popup)
	maps.Copy(both, e.frame)
	code, id = e.user(both, embeddedXSRFCookie)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "fake_bob", id, "the frame stays bob next to the site's alice")
	code, _ = e.user(both, "XSRF-TOKEN")
	assert.NotEqual(t, http.StatusOK, code, "the site's xsrf token does not open the frame's session")

	code, id = e.user(e.popup, "XSRF-TOKEN")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "fake_alice", id, "and the site stays alice")

	t.Run("the frame's pair needs both its cookies", func(t *testing.T) {
		jar := browserJar{}
		maps.Copy(jar, both)
		xsrf := jar[embeddedXSRFCookie]

		// the JWT left behind by a sign-out the widget made and the server never saw: the widget
		// reads the site's xsrf cookie, the server serves the site's session to match and expires
		// the leftover
		delete(jar, embeddedXSRFCookie)
		code, id := e.user(jar, "XSRF-TOKEN")
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, "fake_alice", id)
		assert.NotContains(t, jar, embeddedJWTCookie, "the leftover JWT is expired")
		code, _ = e.user(jar, "", map[string]string{"X-XSRF-TOKEN": xsrf})
		assert.Equal(t, http.StatusUnauthorized, code, "the frame's xsrf token does not open the site's session")
	})

	t.Run("a JWT header of the site's session is not read either", func(t *testing.T) {
		alice := e.popup["JWT"]
		code, id := e.user(both, embeddedXSRFCookie, map[string]string{"X-JWT": alice})
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, "fake_bob", id, "the frame stays on its own session")
		code, id = e.user(browserJar{}, "", map[string]string{"X-JWT": alice})
		require.Equal(t, http.StatusOK, code, "the same header outside the embedded session")
		assert.Equal(t, "fake_alice", id)
	})

	// the auth handler serves the sign-out at its own path and at the path of each provider
	for _, path := range []string{"/auth/logout", "/auth/fake/logout"} {
		t.Run("signing the frame out ends both sessions it was sent, "+path, func(t *testing.T) {
			jar := maps.Clone(both)
			resp, set, body := e.do(jar, "GET", path, nil,
				map[string]string{"X-XSRF-TOKEN": jar[embeddedXSRFCookie], partitionedCookieHeader: "1"})
			require.Equal(t, http.StatusOK, resp.StatusCode, body)
			for _, name := range []string{embeddedJWTCookie, embeddedXSRFCookie, "JWT", "XSRF-TOKEN"} {
				require.Contains(t, set, name)
				assert.Negative(t, set[name].MaxAge, name)
			}
			assert.True(t, set[embeddedJWTCookie].Partitioned, "the expiry addresses the partitioned cookie")

			code, _ := e.user(jar, embeddedXSRFCookie)
			assert.Equal(t, http.StatusUnauthorized, code, "nothing is left to sign the frame back in")
		})
	}
}

// TestHandoff_EmbeddedRenewal renews an expired embedded token: the fresh one goes to the embedded
// pair, never the ordinary pair
func TestHandoff_EmbeddedRenewal(t *testing.T) {
	e := newHandoffEnv(t, func(srv *Rest) { srv.Authenticator.TokenService().SendJWTHeader = true })
	claims := token.Claims{User: &token.User{ID: "fake_bob", Name: "bob"},
		ID: "old-id", Audience: []string{"remark42"}, Issuer: "remark42",
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute)), IssuedAt: jwt.NewNumericDate(time.Now().Add(-2 * time.Minute))}
	tkn, err := e.srv.Authenticator.TokenService().Token(claims)
	require.NoError(t, err)
	jar := browserJar{embeddedJWTCookie: tkn, embeddedXSRFCookie: "old-id", "JWT": "ordinary", "XSRF-TOKEN": "x"}

	resp, set, body := e.do(jar, "GET", "/api/v1/user?site=remark42", nil,
		map[string]string{"X-XSRF-TOKEN": "old-id", partitionedCookieHeader: "1"})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Contains(t, set, embeddedJWTCookie, "renewed")
	assert.NotEqual(t, tkn, set[embeddedJWTCookie].Value)
	assert.True(t, set[embeddedJWTCookie].Partitioned)
	assert.NotContains(t, set, "JWT")
	assert.Equal(t, "ordinary", jar["JWT"])
	assert.Empty(t, resp.Header.Get("X-JWT"), "header mode hands no token to script in an embedded session")
}

func TestHandoff_SessionPastTheRefreshLimit(t *testing.T) {
	e := newHandoffEnv(t)
	tokens := e.srv.Authenticator.TokenService()
	tooOld := func(user, id string) string {
		tkn, err := tokens.Token(token.Claims{User: &token.User{ID: user}, ID: id, Audience: []string{"remark42"}, Issuer: "remark42",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(-tokens.CookieDuration - time.Minute))})
		require.NoError(t, err)
		return tkn
	}

	t.Run("the frame keeps its own session next to the site's old one", func(t *testing.T) {
		jar := browserJar{embeddedJWTCookie: e.frameToken(t, "fake_bob", "new"), embeddedXSRFCookie: "new",
			"JWT": tooOld("fake_bob", "old"), "XSRF-TOKEN": "old"}
		code, id := e.user(jar, embeddedXSRFCookie)
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, "fake_bob", id)
		assert.Contains(t, jar, embeddedJWTCookie)
	})

	t.Run("the frame is given a session next to the site's old one", func(t *testing.T) {
		verifier, challenge := newVerifier(t)
		data := e.start(challenge)
		e.login(data["next"], "bob")
		jar := browserJar{"JWT": tooOld("fake_bob", "old"), "XSRF-TOKEN": "old"}
		resp, set, body := e.do(jar, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier},
			map[string]string{partitionedCookieHeader: "1"})
		require.Equal(t, http.StatusNoContent, resp.StatusCode, body)
		assert.Contains(t, set, embeddedJWTCookie)
	})

	both := browserJar{embeddedJWTCookie: tooOld("fake_bob", "old"), embeddedXSRFCookie: "old",
		"JWT": e.frameToken(t, "fake_alice", "a"), "XSRF-TOKEN": "a"}

	t.Run("the frame's old session is not renewed", func(t *testing.T) {
		jar := maps.Clone(both)
		code, _ := e.user(jar, embeddedXSRFCookie)
		assert.Equal(t, http.StatusUnauthorized, code)
		assert.Equal(t, both["JWT"], jar["JWT"])
	})

	// the first provider serves every sign-out, and only an OAuth one checks the session
	e = newHandoffEnv(t, func(srv *Rest) {
		srv.Authenticator = auth.NewService(auth.Opts{SecretReader: tokens.SecretReader, AvatarStore: avatar.NewNoOp(),
			DisableJWTQuery: true, AuthRoutePath: "/auth"})
		srv.Authenticator.AddProvider("github", "cid", "csecret")
	})

	own := browserJar{"JWT": tooOld("fake_bob", "old"), "XSRF-TOKEN": "old",
		embeddedJWTCookie: e.frameToken(t, "fake_alice", "a"), embeddedXSRFCookie: "a"}

	e.srv.Authenticator.TokenService().ClaimsUpd = token.ClaimsUpdFunc(func(c token.Claims) token.Claims {
		t.Error("a sign-out asked the store about the user")
		return c
	})

	t.Run("signing the frame out ends both sessions", func(t *testing.T) {
		jar := maps.Clone(both)
		resp, set, body := e.do(jar, "GET", "/auth/logout", nil,
			map[string]string{"X-XSRF-TOKEN": "old", partitionedCookieHeader: "1"})
		require.Equal(t, http.StatusOK, resp.StatusCode, body)
		assert.Len(t, set, 4)
		assert.Empty(t, jar)
	})

	t.Run("a sign-out with another xsrf token is refused", func(t *testing.T) {
		jar := maps.Clone(both)
		resp, set, _ := e.do(jar, "GET", "/auth/logout", nil,
			map[string]string{"X-XSRF-TOKEN": "a", partitionedCookieHeader: "1"})
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		assert.Empty(t, set)
	})

	t.Run("signing out on remark42's own page ends both sessions", func(t *testing.T) {
		jar := maps.Clone(own)
		resp, _, body := e.do(jar, "GET", "/auth/logout", nil, map[string]string{"X-XSRF-TOKEN": "old"})
		require.Equal(t, http.StatusOK, resp.StatusCode, body)
		assert.Empty(t, jar)
	})

	t.Run("a sign-out on remark42's own page needs the session's xsrf token", func(t *testing.T) {
		noID := maps.Clone(own)
		noID["JWT"] = tooOld("fake_bob", "")
		for _, tc := range []struct {
			jar  browserJar
			xsrf string
		}{{own, "a"}, {own, ""}, {noID, ""}} {
			resp, set, _ := e.do(maps.Clone(tc.jar), "GET", "/auth/logout", nil, map[string]string{"X-XSRF-TOKEN": tc.xsrf})
			assert.Equal(t, http.StatusForbidden, resp.StatusCode)
			assert.Empty(t, set)
		}
	})
}

// TestHandoff_RecordsTheCallbacksAccount checks that the account a transaction records is the one
// its own callback signed in, whatever the browser's session is before or after
func TestHandoff_RecordsTheCallbacksAccount(t *testing.T) {
	e := newHandoffEnv(t)
	verifier, challenge := newVerifier(t)
	data := e.start(challenge)
	e.login(data["next"], "bob")

	// another tab signs the browser in as carol straight after
	e.login("/auth/fake/login?"+url.Values{"from": {handoffFrom}, "site": {"remark42"}}.Encode(), "carol")
	code, id := e.user(e.popup, "XSRF-TOKEN")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "fake_carol", id)

	_, status, user := e.status(data["txn"], verifier)
	assert.Equal(t, "done", status)
	assert.Equal(t, "fake_bob", user)
	resp, _, body := e.do(e.frame, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, nil)
	require.Equal(t, http.StatusNoContent, resp.StatusCode, body)
	_, id = e.user(e.frame, embeddedXSRFCookie)
	assert.Equal(t, "fake_bob", id)
}

// TestHandoff_BoundToTheBrowser runs the provider round of a transaction in a browser that did not
// start it, as a reader lured to a login link carrying someone else's transaction would
func TestHandoff_BoundToTheBrowser(t *testing.T) {
	e := newHandoffEnv(t)
	verifier, challenge := newVerifier(t)
	data := e.start(challenge)

	victim := &handoffEnv{t: t, ts: e.ts, srv: e.srv, idp: e.idp, popup: browserJar{}, frame: browserJar{}, seq: 500}
	resp, _ := victim.login(data["next"], "victim")
	assert.Equal(t, e.srv.RemarkURL+"/auth/handoff/done?txn="+data["txn"], resp.Header.Get("Location"))
	// and one whose binding cookie of that name is not the one the start page set
	forged := &handoffEnv{t: t, ts: e.ts, srv: e.srv, idp: e.idp, popup: browserJar{e.srv.handoffsForTest().bindingName(data["txn"]): "forged"}, seq: 1000}
	forged.login(data["next"], "forged")

	_, status, user := e.status(data["txn"], verifier)
	assert.Equal(t, "pending", status, "the victim's sign-in is not recorded for the transaction")
	assert.Empty(t, user)
	resp, _, _ = e.do(e.frame, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, nil)
	assert.Equal(t, http.StatusConflict, resp.StatusCode)
}

func TestHandoff_Verifier(t *testing.T) {
	e := newHandoffEnv(t)
	verifier, challenge := newVerifier(t)
	data := e.start(challenge)
	e.login(data["next"], "bob")

	other, _ := newVerifier(t)
	for _, v := range []string{"", other, challenge} {
		code, _, _ := e.status(data["txn"], v)
		assert.Equal(t, http.StatusForbidden, code, "verifier %q", v)
		resp, set, _ := e.do(e.frame, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: v}, nil)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, "verifier %q", v)
		assert.Empty(t, set)
	}
	code, _, _ := e.status("nope", verifier)
	assert.Equal(t, http.StatusNotFound, code)

	resp, _, body := e.do(e.frame, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, nil)
	assert.Equal(t, http.StatusNoContent, resp.StatusCode, body, "the wrong verifiers did not spend it")
}

// TestHandoff_FallsBackToTheOrdinaryLogin covers every way the start page leaves the handoff out
func TestHandoff_FallsBackToTheOrdinaryLogin(t *testing.T) {
	fallback := "https://demo.remark42.com/auth/fake/login?" + url.Values{"from": {handoffFrom}, "site": {"remark42"}}.Encode()
	startURL := func(challenge string) string {
		return "/auth/handoff/start?" + url.Values{"provider": {"fake"}, "site": {"remark42"}, "from": {handoffFrom},
			"challenge": {challenge}}.Encode()
	}

	t.Run("no challenge", func(t *testing.T) {
		e := newHandoffEnv(t)
		for _, c := range []string{"", "short", strings.Repeat("a", 42) + "!"} {
			resp, set, _ := e.do(e.popup, "GET", startURL(c), nil, navigation)
			require.Equal(t, http.StatusFound, resp.StatusCode, c)
			assert.Equal(t, fallback, resp.Header.Get("Location"), c)
			assert.Empty(t, set, c)
		}
	})

	t.Run("too many sign-ins under way", func(t *testing.T) {
		e := newHandoffEnv(t)
		_, challenge := newVerifier(t)
		e.start(challenge)
		h := e.srv.handoffsForTest()
		h.store.mu.Lock()
		h.store.max = len(h.store.recs)
		h.store.mu.Unlock()
		resp, _, _ := e.do(e.popup, "GET", startURL(challenge), nil, navigation)
		require.Equal(t, http.StatusFound, resp.StatusCode)
		assert.Equal(t, fallback, resp.Header.Get("Location"))
	})

	t.Run("anything but the popup's navigation", func(t *testing.T) {
		e := newHandoffEnv(t)
		_, challenge := newVerifier(t)
		for _, hdr := range []map[string]string{
			nil, // no fetch metadata at all
			{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty", "Origin": "https://evil.example"},
			{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"},
		} {
			resp, set, body := e.do(e.popup, "GET", startURL(challenge), nil, hdr)
			if hdr["Sec-Fetch-Dest"] == "iframe" {
				// a frame is refused ahead of the handler, as every auth route refuses one
				require.Equal(t, http.StatusForbidden, resp.StatusCode)
			} else {
				require.Equal(t, http.StatusFound, resp.StatusCode, "%v", hdr)
				assert.Equal(t, fallback, resp.Header.Get("Location"), "%v", hdr)
			}
			assert.Empty(t, set, "no transaction, no binding cookie: %v", hdr)
			assert.NotContains(t, body, "data-txn")
		}
	})

	t.Run("a site no sign-in can complete for", func(t *testing.T) {
		siteStart := func(site, challenge string) string {
			return "/auth/handoff/start?" + url.Values{"provider": {"fake"}, "site": {site}, "from": {handoffFrom},
				"challenge": {challenge}}.Encode()
		}
		siteFallback := func(site string) string {
			return "https://demo.remark42.com/auth/fake/login?" + url.Values{"from": {handoffFrom}, "site": {site}}.Encode()
		}
		refused := func(t *testing.T, e *handoffEnv, site string) {
			t.Helper()
			_, challenge := newVerifier(t)
			resp, set, body := e.do(e.popup, "GET", siteStart(site, challenge), nil, navigation)
			require.Equal(t, http.StatusFound, resp.StatusCode, "site of %d bytes", len(site))
			assert.Equal(t, siteFallback(site), resp.Header.Get("Location"))
			assert.Empty(t, set, "no transaction, no binding cookie")
			assert.NotContains(t, body, "data-txn")
			h := e.srv.handoffsForTest()
			h.store.mu.Lock()
			defer h.store.mu.Unlock()
			assert.Empty(t, h.store.recs, "nothing kept for it")
		}
		accepted := func(t *testing.T, e *handoffEnv, site string) {
			t.Helper()
			_, challenge := newVerifier(t)
			resp, set, body := e.do(e.popup, "GET", siteStart(site, challenge), nil, navigation)
			require.Equal(t, http.StatusOK, resp.StatusCode, "site of %d bytes", len(site))
			assert.Len(t, set, 1, "a binding cookie")
			assert.Contains(t, body, "data-txn")
		}

		t.Run("longer than the bound, with no list of sites", func(t *testing.T) {
			e := newHandoffEnv(t)
			refused(t, e, strings.Repeat("s", handoffMaxSite+1))
			refused(t, e, "")
			accepted(t, e, strings.Repeat("s", handoffMaxSite))
		})

		t.Run("not one of the configured sites", func(t *testing.T) {
			e := newHandoffEnv(t, func(srv *Rest) {
				srv.Authenticator.TokenService().AudienceReader = token.AudienceFunc(func() ([]string, error) {
					return []string{"remark42", "blog"}, nil
				})
			})
			refused(t, e, "other")
			refused(t, e, "Blog") // the bolt store keys sites by the exact name
			accepted(t, e, "blog")
		})

		t.Run("a configured site longer than the bound", func(t *testing.T) {
			long := strings.Repeat("s", 200) + "/" + strings.Repeat("s", 200) // a bolt site can name a path
			e := newHandoffEnv(t, func(srv *Rest) {
				srv.Authenticator.TokenService().AudienceReader = token.AudienceFunc(func() ([]string, error) {
					return []string{long}, nil
				})
			})
			accepted(t, e, long)
		})
	})

	t.Run("unknown provider", func(t *testing.T) {
		e := newHandoffEnv(t)
		_, challenge := newVerifier(t)
		resp, _, _ := e.do(e.popup, "GET", strings.Replace(startURL(challenge), "provider=fake", "provider=nope", 1), nil, navigation)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("the popup gives up and the frame learns of it", func(t *testing.T) {
		e := newHandoffEnv(t)
		verifier, challenge := newVerifier(t)
		data := e.start(challenge)

		resp, _, _ := e.do(browserJar{}, "POST", "/auth/handoff/cancel", handoffRequest{Txn: data["txn"]}, nil)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, "neither binding nor verifier")

		resp, _, body := e.do(e.popup, "POST", "/auth/handoff/cancel", handoffRequest{Txn: data["txn"]}, nil)
		require.Equal(t, http.StatusNoContent, resp.StatusCode, body)
		_, status, _ := e.status(data["txn"], verifier)
		assert.Equal(t, "canceled", status)

		// the popup went on to the ordinary login, and its callback records nothing
		e.login(data["fallback"], "bob")
		_, status, _ = e.status(data["txn"], verifier)
		assert.Equal(t, "canceled", status)
	})
}

func TestHandoff_Pages(t *testing.T) {
	e := newHandoffEnv(t)
	_, challenge := newVerifier(t)
	resp, _, body := e.do(e.popup, "GET", "/auth/handoff/start?"+url.Values{"provider": {"fake"}, "site": {`"><script>alert(1)</script>`},
		"from": {`javascript:alert(1)"'`}, "challenge": {challenge}}.Encode(), nil, navigation)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.NotContains(t, body, "<script>alert", "request data is never markup")
	csp := resp.Header.Get("Content-Security-Policy")
	assert.Contains(t, csp, "script-src 'sha256-")
	assert.Regexp(t, `(^|; )script-src 'sha256-[A-Za-z0-9+/]{43}='; `, csp, "no script but the page's own")
	assert.Contains(t, csp, "frame-ancestors 'none'")
	assert.Contains(t, body, "<script>"+handoffStartScript+"</script>", "the script is the fixed one, byte for byte")
	assert.Equal(t, handoffCSP(handoffStartScript), csp)

	resp, _, body = e.do(e.popup, "GET", "/auth/handoff/done?txn=x", nil, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, body, "<script>"+handoffDoneScript+"</script>")
	assert.Equal(t, handoffCSP(handoffDoneScript), resp.Header.Get("Content-Security-Policy"))
}

func TestHandoffStore(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s := newHandoffStore()
	s.now = func() time.Time { return now }
	verifier, challenge := newVerifier(t)
	bob := token.Claims{User: &token.User{ID: "bob"}}

	id, binding, err := s.create(challenge, "site")
	require.NoError(t, err)
	state, _, changed, err := s.status(id, verifier)
	require.NoError(t, err)
	assert.Equal(t, handoffPending, state)

	assert.False(t, s.complete(id, "other", bob), "another browser's callback")
	select {
	case <-changed:
		t.Fatal("woken by a callback that did not count")
	default:
	}
	assert.True(t, s.complete(id, binding, bob))
	select {
	case <-changed:
	default:
		t.Fatal("a waiting status request is not woken")
	}
	assert.False(t, s.complete(id, binding, token.Claims{User: &token.User{ID: "mallory"}}), "a replayed callback")
	_, user, _, err := s.status(id, verifier)
	require.NoError(t, err)
	assert.Equal(t, "bob", user)

	never := func(token.Claims) bool { return false }
	_, err = s.redeem(id, verifier, func(token.Claims) bool { return true })
	require.ErrorIs(t, err, errHandoffSeen)
	got, err := s.redeem(id, verifier, never)
	require.NoError(t, err, "a refused redeem keeps the transaction")
	assert.Equal(t, "bob", got.User.ID)
	_, err = s.redeem(id, verifier, never)
	assert.ErrorIs(t, err, errHandoffNotFound)

	t.Run("expiry", func(t *testing.T) {
		id, binding, err := s.create(challenge, "site")
		require.NoError(t, err)
		_, _, changed, err := s.status(id, verifier)
		require.NoError(t, err)
		now = now.Add(handoffTTL + time.Second)
		assert.False(t, s.complete(id, binding, bob))
		_, _, _, err = s.status(id, verifier)
		assert.ErrorIs(t, err, errHandoffNotFound)
		select {
		case <-changed:
		default:
			t.Fatal("a waiting status request is not woken by the expiry")
		}
	})

	t.Run("bounded", func(t *testing.T) {
		small := newHandoffStore()
		small.now = func() time.Time { return now }
		small.max = 2
		_, _, err := small.create(challenge, "site")
		require.NoError(t, err)
		_, _, err = small.create(challenge, "site")
		require.NoError(t, err)
		_, _, err = small.create(challenge, "site")
		require.ErrorIs(t, err, errHandoffFull)
		now = now.Add(handoffTTL + time.Second)
		_, _, err = small.create(challenge, "site")
		require.NoError(t, err, "expired ones make room")
		assert.Len(t, small.recs, 1)
	})

	t.Run("cancel", func(t *testing.T) {
		id, binding, err := s.create(challenge, "site")
		require.NoError(t, err)
		assert.ErrorIs(t, s.cancel(id, "", "wrong"), errHandoffDenied)
		require.NoError(t, s.cancel(id, "", binding))
		state, _, _, err := s.status(id, verifier)
		require.NoError(t, err)
		assert.Equal(t, handoffCanceled, state, "kept for the frame to see")
		assert.False(t, s.complete(id, binding, bob), "a canceled one records nothing")
		require.NoError(t, s.cancel(id, verifier, ""))
		_, _, _, err = s.status(id, verifier)
		assert.ErrorIs(t, err, errHandoffNotFound, "the frame's cancel removes it")
	})
}

func (s *Rest) handoffsForTest() *handoffs { return s.handoffs }

// TestHandoff_StartKeepsCopies checks the transaction keeps its own copies of the site and the
// challenge. Without escapes, both are slices of the request line, which a record would otherwise hold
// whole, up to the header limit, for as long as it lives
func TestHandoff_StartKeepsCopies(t *testing.T) {
	e := newHandoffEnv(t)
	h := e.srv.handoffsForTest()
	_, challenge := newVerifier(t)
	r := httptest.NewRequest(http.MethodGet, "/auth/handoff/start?"+url.Values{"provider": {"fake"}, "site": {"remark42"},
		"from": {handoffFrom}, "challenge": {challenge}, "padding": {strings.Repeat("p", 64<<10)}}.Encode(), http.NoBody)
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
	w := httptest.NewRecorder()
	h.startCtrl(w, r)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	line := r.URL.RawQuery
	start := uintptr(unsafe.Pointer(unsafe.StringData(line)))
	inLine := func(v string) bool {
		p := uintptr(unsafe.Pointer(unsafe.StringData(v)))
		return p >= start && p < start+uintptr(len(line))
	}
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	require.Len(t, h.store.recs, 1)
	for _, rec := range h.store.recs {
		assert.Equal(t, "remark42", rec.site)
		assert.Equal(t, challenge, rec.challenge)
		assert.False(t, inLine(rec.site), "the site points into the request line")
		assert.False(t, inLine(rec.challenge), "the challenge points into the request line")
	}
}

// TestHandoff_CallbackPastTheTimeout checks a callback still waiting on the provider when the auth routes'
// timeout passes completes nothing and stops calling the provider. The popup got a 504 and no session, so
// the frame must not be told it signed in: it would redeem a session of its own where the reader has none
func TestHandoff_CallbackPastTheTimeout(t *testing.T) {
	gate := make(chan struct{})
	exchanging := make(chan struct{})
	canceled := make(chan struct{})
	served := make(chan struct{})
	markExchanging := sync.OnceFunc(func() { close(exchanging) })
	markCanceled := sync.OnceFunc(func() { close(canceled) })
	markServed := sync.OnceFunc(func() { close(served) })
	idp := fakeIDP(t, gate)
	// registered after the provider's own cleanup, so it runs first: a test failing before the gate
	// opens would otherwise leave the provider's Close waiting on the parked token request for good
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	inner := idp.Config.Handler
	idp.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			// the form is read first, so the server notices when the client drops the request
			if err := r.ParseForm(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			markExchanging()
			select {
			case <-r.Context().Done():
				markCanceled()
				return
			case <-gate:
			}
		}
		inner.ServeHTTP(w, r)
		if r.URL.Path == "/user" {
			markServed()
		}
	})
	e := newHandoffEnvWith(t, idp, func(srv *Rest) { srv.authTimeout = 200 * time.Millisecond })

	// the timeout also bounds what the callback does before the code exchange, so on a slow machine it can
	// pass before the exchange starts: the sign-in then starts again until a callback waits in the exchange
	verifiers := map[string]string{} // the verifier of each sign-in started, by its transaction
	deadline := time.Now().Add(waitTimeout)
	for reached := false; !reached; {
		if time.Now().After(deadline) {
			t.Fatal("no callback reached the code exchange before its timeout")
		}
		verifier, challenge := newVerifier(t)
		data := e.start(challenge)
		verifiers[data["txn"]] = verifier
		resp, _, body := e.do(e.popup, "GET", data["next"], nil, nil)
		if resp.StatusCode == http.StatusGatewayTimeout {
			continue // the login itself ran past the timeout
		}
		require.Equal(t, http.StatusFound, resp.StatusCode, body)
		resp, _, _ = e.do(browserJar{}, "GET", resp.Header.Get("Location")+"&as=bob", nil, nil)
		require.Equal(t, http.StatusFound, resp.StatusCode)
		callback, set, _ := e.do(e.popup, "GET", resp.Header.Get("Location"), nil, nil)
		require.Equal(t, http.StatusGatewayTimeout, callback.StatusCode, "the callback waits on the provider past the timeout")
		assert.NotContains(t, set, "JWT", "the popup gets no session")
		select {
		case <-exchanging:
			reached = true
		default:
		}
	}

	// the callback stops calling the provider when its timeout passes: the code exchange is canceled, and the
	// provider is not asked for the user even once it answers
	select {
	case <-canceled:
	case <-time.After(waitTimeout):
		t.Fatal("the code exchange was not canceled when the callback's timeout passed")
	}
	release()
	require.Never(t, func() bool {
		select {
		case <-served:
			return true
		default:
			return false
		}
	}, 500*time.Millisecond, pollInterval, "the callback asked the provider for the user past the timeout")
	// a callback of an earlier attempt can be the one that goes on, so every sign-in started is checked
	h := e.srv.handoffsForTest()
	anySettled := func() bool {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		for txn := range verifiers {
			if rec, ok := h.store.recs[txn]; !ok || rec.state != handoffPending {
				return true
			}
		}
		return false
	}
	require.Never(t, anySettled, 500*time.Millisecond, pollInterval, "a callback the popup never got must leave every sign-in pending")
	for txn, verifier := range verifiers {
		code, status, _ := e.status(txn, verifier)
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, "pending", status)
	}
}

// TestHandoff_LateRedirectCompletesNothing checks a callback that writes its redirect after the auth routes'
// timeout completes nothing. The provider answers in time, and mapping its user, which the request's
// context does not bound, runs past the timeout. The popup got a 504 and no session, so the frame must not
// be told it signed in
func TestHandoff_LateRedirectCompletesNothing(t *testing.T) {
	gate := make(chan struct{})
	entered := make(chan struct{})
	mapped := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	onMap := sync.OnceFunc(func() {
		close(entered)
		<-gate
		close(mapped)
	})
	e := newHandoffEnvMapping(t, fakeIDP(t), onMap, func(srv *Rest) { srv.authTimeout = 200 * time.Millisecond })

	// the timeout also bounds the code exchange and the user request before the mapping, so on a slow machine
	// it can pass before the callback reaches the mapping: that attempt leaves its sign-in unmapped, and the
	// sign-in starts again until one callback waits in the mapping when its timeout passes
	verifiers := map[string]string{} // the verifier of each sign-in started, by its transaction
	deadline := time.Now().Add(waitTimeout)
	for reached := false; !reached; {
		if time.Now().After(deadline) {
			t.Fatal("no callback reached the user mapping before its timeout")
		}
		verifier, challenge := newVerifier(t)
		data := e.start(challenge)
		verifiers[data["txn"]] = verifier
		resp, _, body := e.do(e.popup, "GET", data["next"], nil, nil)
		if resp.StatusCode == http.StatusGatewayTimeout {
			continue // the login itself ran past the timeout
		}
		require.Equal(t, http.StatusFound, resp.StatusCode, body)
		resp, _, _ = e.do(browserJar{}, "GET", resp.Header.Get("Location")+"&as=bob", nil, nil)
		require.Equal(t, http.StatusFound, resp.StatusCode)
		callback, set, _ := e.do(e.popup, "GET", resp.Header.Get("Location"), nil, nil)
		require.Equal(t, http.StatusGatewayTimeout, callback.StatusCode, "the callback runs past the timeout")
		assert.NotContains(t, set, "JWT", "the popup gets no session")
		select {
		case <-entered:
			reached = true
		default:
		}
	}

	// the callback goes on once the user is mapped, and writes its redirect to a response already sent
	release()
	select {
	case <-mapped:
	case <-time.After(waitTimeout):
		t.Fatal("the callback never mapped the user")
	}
	require.Eventually(t, func() bool {
		e.srv.requests.mu.Lock()
		defer e.srv.requests.mu.Unlock()
		return e.srv.requests.n == 0
	}, waitTimeout, pollInterval, "the callback never finished after the mapping")
	// a callback of an earlier attempt can be the one that goes on, so every sign-in started is checked
	h := e.srv.handoffsForTest()
	anySettled := func() bool {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		for txn := range verifiers {
			if rec, ok := h.store.recs[txn]; !ok || rec.state != handoffPending {
				return true
			}
		}
		return false
	}
	require.Never(t, anySettled, 500*time.Millisecond, pollInterval, "a callback the popup never got must leave every sign-in pending")
	for txn, verifier := range verifiers {
		code, status, _ := e.status(txn, verifier)
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, "pending", status)
	}
}

// TestHandoff_WaitersAreCapped fills every waiting slot and checks a further status request answers
// at once instead of holding one more of the server's connections
func TestHandoff_WaitersAreCapped(t *testing.T) {
	e := newHandoffEnv(t, func(srv *Rest) { srv.handoffWait = waitTimeout })
	verifier, challenge := newVerifier(t)
	data := e.start(challenge)
	h := e.srv.handoffsForTest()
	for range cap(h.waiters) {
		h.waiters <- struct{}{}
	}
	t.Cleanup(func() {
		for range cap(h.waiters) {
			<-h.waiters
		}
	})
	started := time.Now()
	code, status, _ := e.status(data["txn"], verifier)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "pending", status)
	assert.Less(t, time.Since(started), waitTimeout/2, "answered without waiting")
}

// TestHandoff_RedeemRefusedWhereTheSessionIsSeen redeems from a frame that sends remark42's own
// session for the account: on the same site, or where the browser allows the site's cookies. An
// embedded pair set there would be the site's own, so it is refused and the transaction kept
func TestHandoff_RedeemRefusedWhereTheSessionIsSeen(t *testing.T) {
	e := newHandoffEnv(t)
	verifier, challenge := newVerifier(t)
	data := e.start(challenge)
	e.login(data["next"], "bob")

	shared := browserJar{"JWT": e.popup["JWT"], "XSRF-TOKEN": e.popup["XSRF-TOKEN"]}
	resp, set, body := e.do(shared, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, nil)
	assert.Equal(t, http.StatusConflict, resp.StatusCode, body)
	assert.Empty(t, set, "no embedded pair where the frame sees the site's session")

	// the site's session for another account is not this one: the frame gets its own
	carol := &handoffEnv{t: t, ts: e.ts, srv: e.srv, idp: e.idp, popup: browserJar{}, seq: 2000}
	carol.login("/auth/fake/login?"+url.Values{"from": {handoffFrom}, "site": {"remark42"}}.Encode(), "carol")
	jar := browserJar{"JWT": carol.popup["JWT"], "XSRF-TOKEN": carol.popup["XSRF-TOKEN"]}
	resp, set, body = e.do(jar, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, nil)
	require.Equal(t, http.StatusNoContent, resp.StatusCode, body, "the refusal kept the transaction")
	assert.Contains(t, set, embeddedJWTCookie)
}

// TestHandoff_RedeemRefusedWhileTheCallbackSettles redeems from a frame that shares the popup's cookies
// after the transaction completed but before the browser stored what the callback response sets: the
// session, and the binding cookie's expiry. The frame still sends the binding cookie and no session yet.
// It is refused, so its embedded pair does not land in the site's own partition, and the transaction
// stays for a frame that does not share those cookies
func TestHandoff_RedeemRefusedWhileTheCallbackSettles(t *testing.T) {
	e := newHandoffEnv(t)
	verifier, challenge := newVerifier(t)
	data := e.start(challenge)
	name := e.srv.handoffsForTest().bindingName(data["txn"])
	binding := e.popup[name]
	require.NotEmpty(t, binding)
	e.login(data["next"], "bob")

	settling := browserJar{name: binding}
	resp, set, body := e.do(settling, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, nil)
	assert.Equal(t, http.StatusConflict, resp.StatusCode, "%s", body)
	assert.Empty(t, set, "no embedded pair before the callback's session reached the browser")

	// a page of remark42's own site, which never reads the embedded pair, is refused and leaves it
	// to the frames that use it
	own := browserJar{name: binding, embeddedJWTCookie: e.frameToken(t, "fake_carol", "c"), embeddedXSRFCookie: "c"}
	resp, set, body = e.do(own, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, nil)
	require.Equal(t, http.StatusConflict, resp.StatusCode, "%s", body)
	assert.NotContains(t, set, embeddedJWTCookie)

	// a frame on an embedded session of another account that shares the popup's cookies is refused
	// as well, and loses that pair: once the callback's session arrives it is served from that one
	embedded := browserJar{name: binding, embeddedJWTCookie: e.frameToken(t, "fake_carol", "c"), embeddedXSRFCookie: "c"}
	resp, set, body = e.do(embedded, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, map[string]string{partitionedCookieHeader: "1"})
	require.Equal(t, http.StatusConflict, resp.StatusCode, "%s", body)
	require.Contains(t, set, embeddedJWTCookie)
	assert.Negative(t, set[embeddedJWTCookie].MaxAge)

	// the refusal kept the transaction for a frame that does not share those cookies
	resp, _, body = e.do(e.frame, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, nil)
	require.Equal(t, http.StatusNoContent, resp.StatusCode, "%s", body)
}

// TestHandoff_EmbeddedPairGivesWayToTheSitesSession sends a frame's embedded session together with
// the site's session for the same account, as a frame on the same site gets both after a sign-in in
// it. The frame sees the site's session, so it is served from that one, its embedded pair is
// expired, and a handoff redeem is refused, so the widget takes the session it sees
func TestHandoff_EmbeddedPairGivesWayToTheSitesSession(t *testing.T) {
	e := newHandoffEnv(t)
	verifier, challenge := newVerifier(t)
	data := e.start(challenge)
	e.login(data["next"], "bob")

	jar := browserJar{embeddedJWTCookie: e.popup["JWT"], embeddedXSRFCookie: e.popup["XSRF-TOKEN"],
		"JWT": e.popup["JWT"], "XSRF-TOKEN": e.popup["XSRF-TOKEN"]}
	resp, set, body := e.do(jar, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, map[string]string{partitionedCookieHeader: "1"})
	require.Equal(t, http.StatusConflict, resp.StatusCode, body)
	require.Contains(t, set, embeddedJWTCookie)
	assert.Negative(t, set[embeddedJWTCookie].MaxAge, "the frame's pair is expired")
	require.Contains(t, set, embeddedXSRFCookie)
	assert.Negative(t, set[embeddedXSRFCookie].MaxAge)
	assert.NotContains(t, jar, embeddedJWTCookie)

	code, id := e.user(jar, "XSRF-TOKEN")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "fake_bob", id)

	// the same account on another session, as a frame handed a session of its own gets once the
	// browser starts sending it the site's: the frame moves to the site's session, and the request
	// that still carries the embedded xsrf token is checked against the site's
	jar = browserJar{embeddedJWTCookie: e.frameToken(t, "fake_bob", "other-id"), embeddedXSRFCookie: "other-id",
		"JWT": e.popup["JWT"], "XSRF-TOKEN": e.popup["XSRF-TOKEN"]}
	code, id = e.user(jar, embeddedXSRFCookie)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "fake_bob", id)
	assert.NotContains(t, jar, embeddedJWTCookie, "the frame's pair is expired")
	code, _ = e.user(jar, "", map[string]string{"X-XSRF-TOKEN": "other-id"})
	assert.Equal(t, http.StatusUnauthorized, code, "the embedded token is no proof once the pair is gone")
	code, id = e.user(jar, "XSRF-TOKEN")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "fake_bob", id)

	// of another account, the embedded pair stays the frame's
	carol, err := e.srv.Authenticator.TokenService().Token(token.Claims{User: &token.User{ID: "fake_carol"},
		ID: "c", Audience: []string{"remark42"}, Issuer: "remark42"})
	require.NoError(t, err)
	jar[embeddedJWTCookie], jar[embeddedXSRFCookie] = carol, "c"
	code, id = e.user(jar, embeddedXSRFCookie)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "fake_carol", id)
}

// frameToken returns a token for user on the remark42 site with the session id id
func (e *handoffEnv) frameToken(t *testing.T, user, id string) string {
	t.Helper()
	tkn, err := e.srv.Authenticator.TokenService().Token(token.Claims{User: &token.User{ID: user},
		ID: id, Audience: []string{"remark42"}, Issuer: "remark42"})
	require.NoError(t, err)
	return tkn
}

// TestHandoff_RedeemFromAnotherEmbeddedSession redeems bob's sign-in from a frame still holding an
// embedded session of carol's, in a browser that sends it the site's session for bob, which the
// popup just wrote. The frame sees bob already, so it is refused and loses carol's pair, and its
// next request is served from the site's session
func TestHandoff_RedeemFromAnotherEmbeddedSession(t *testing.T) {
	e := newHandoffEnv(t)
	verifier, challenge := newVerifier(t)
	data := e.start(challenge)
	e.login(data["next"], "bob")

	jar := browserJar{embeddedJWTCookie: e.frameToken(t, "fake_carol", "c"), embeddedXSRFCookie: "c", "JWT": e.popup["JWT"], "XSRF-TOKEN": e.popup["XSRF-TOKEN"]}
	resp, set, body := e.do(jar, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier}, map[string]string{partitionedCookieHeader: "1"})
	require.Equal(t, http.StatusConflict, resp.StatusCode, body)
	require.Contains(t, set, embeddedJWTCookie)
	assert.Negative(t, set[embeddedJWTCookie].MaxAge, "carol's pair goes with the refusal")
	assert.NotContains(t, set, "JWT", "the site's session is left alone")

	code, id := e.user(jar, "XSRF-TOKEN")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "fake_bob", id)
}

// TestHandoff_PopupCancelLeavesTheFramesPair sends the cancel the popup makes when it has no frame to
// hand the sign-in to, from a browser holding the site's session and an embedded pair of the same
// account as ordinary cookies of the host, as one without Partitioned support does. The popup is a
// page of remark42's own site, not a frame, so the pair other frames use is left alone
func TestHandoff_PopupCancelLeavesTheFramesPair(t *testing.T) {
	e := newHandoffEnv(t)
	e.login("/auth/fake/login?"+url.Values{"from": {handoffFrom}, "site": {"remark42"}}.Encode(), "bob")
	_, challenge := newVerifier(t)
	data := e.start(challenge)
	e.popup[embeddedJWTCookie], e.popup[embeddedXSRFCookie] = e.popup["JWT"], e.popup["XSRF-TOKEN"]
	_, set, _ := e.do(e.popup, "POST", "/auth/handoff/cancel", handoffRequest{Txn: data["txn"]}, nil)
	assert.NotContains(t, set, embeddedJWTCookie)
	assert.NotContains(t, set, embeddedXSRFCookie)
}

// TestHandoff_NoCORS checks no other site may read a handoff response, whatever origin it names
func TestHandoff_NoCORS(t *testing.T) {
	e := newHandoffEnv(t)
	_, challenge := newVerifier(t)
	evil := map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}
	resp, _, _ := e.do(e.popup, "GET", "/auth/handoff/start?"+url.Values{"provider": {"fake"}, "site": {"remark42"},
		"from": {handoffFrom}, "challenge": {challenge}}.Encode(), nil, evil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Empty(t, resp.Header.Get("Access-Control-Allow-Origin"))
	assert.Empty(t, resp.Header.Get("Access-Control-Allow-Credentials"))
	resp, _, _ = e.do(e.frame, "POST", "/auth/handoff/status", handoffRequest{Txn: "x", Verifier: "y"},
		map[string]string{"Origin": "https://evil.example"})
	assert.Empty(t, resp.Header.Get("Access-Control-Allow-Origin"))

	// the rest of the api is as it was
	resp, _, _ = e.do(e.frame, "GET", "/api/v1/config?site=remark42", nil, map[string]string{"Origin": "https://evil.example"})
	assert.Equal(t, "https://evil.example", resp.Header.Get("Access-Control-Allow-Origin"), "the control: CORS is on elsewhere")
}

// TestHandoff_BadRequest sends what is not a sign-in request, and gets a 400, not a panic
func TestHandoff_BadRequest(t *testing.T) {
	e := newHandoffEnv(t)
	for _, body := range []any{map[string]string{}, map[string]string{"verifier": "v"}} {
		for _, path := range []string{"/auth/handoff/status", "/auth/handoff/redeem", "/auth/handoff/cancel"} {
			resp, _, text := e.do(e.frame, "POST", path, body, nil)
			assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "%s %v: %s", path, body, text)
			assert.Contains(t, text, "no txn", path)
		}
	}
}

// TestHandoff_BindingCookiePath checks the binding cookie reaches the provider callback wherever
// remark42 is served, and carries the __Host- prefix no other host can plant a cookie under
func TestHandoff_BindingCookiePath(t *testing.T) {
	for _, remarkURL := range []string{"https://demo.remark42.com", "https://example.com/remark42", "https://example.com/caf%C3%A9"} {
		h := &handoffs{remarkURL: remarkURL, tokens: &token.Service{}}
		c := h.bindingCookie("abc", "v", 60)
		assert.Equal(t, "__Host-remark42-handoff-abc", c.Name, remarkURL)
		assert.Equal(t, "/", c.Path, remarkURL)
		assert.True(t, c.Secure, remarkURL)
		assert.Empty(t, c.Domain)
		assert.Contains(t, c.String(), "; Path=/;", remarkURL)
	}
}

// TestHandoff_PlainHTTPGoesToTheLogin checks a remark42 on plain http sends the popup straight to the
// ordinary login: the frame's own session needs https, so there is nothing to hand over
func TestHandoff_PlainHTTPGoesToTheLogin(t *testing.T) {
	e := newHandoffEnv(t, func(srv *Rest) { srv.RemarkURL = "http://demo.remark42.com" })
	_, challenge := newVerifier(t)
	resp, set, body := e.do(e.popup, "GET", "/auth/handoff/start?"+url.Values{"provider": {"fake"}, "site": {"remark42"},
		"from": {handoffFrom}, "challenge": {challenge}}.Encode(), nil, navigation)
	require.Equal(t, http.StatusFound, resp.StatusCode, body)
	// relative to the start page, so the browser keeps the scheme and the path it reached it by: a
	// proxy may serve remark42 over https, and below a path, whatever REMARK_URL says
	loc, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	assert.False(t, loc.IsAbs(), loc.String())
	for _, page := range []string{"https://comments.example.com/auth/handoff/start", "https://example.com/remark42/auth/handoff/start"} {
		base, err := url.Parse(page)
		require.NoError(t, err)
		want := strings.Replace(page, "/handoff/start", "/fake/login?", 1) + url.Values{"from": {handoffFrom}, "site": {"remark42"}}.Encode()
		assert.Equal(t, want, base.ResolveReference(loc).String())
	}
	assert.Empty(t, set, "no transaction, no binding cookie")
	h := e.srv.handoffsForTest()
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	assert.Empty(t, h.store.recs)
}

// TestHandoff_JSONFromItsOwnOrigin sends the calls the way only another site would: a form's
// text/plain body that still parses as JSON, and a cross-site fetch. Both are refused, and the
// transaction is still there for the frame
func TestHandoff_JSONFromItsOwnOrigin(t *testing.T) {
	e := newHandoffEnv(t)
	verifier, challenge := newVerifier(t)
	data := e.start(challenge)
	e.login(data["next"], "bob")
	body := `{"txn":"` + data["txn"] + `","verifier":"` + verifier + `","p":"="}`
	for _, hdr := range []map[string]string{
		{"Content-Type": "text/plain", "Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"},
		{"Content-Type": "text/plain"},
		{"Content-Type": "application/x-www-form-urlencoded"},
		{"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site"},
		{"Content-Type": "application/json", "Sec-Fetch-Site": "same-site"},
		// a browser with no fetch metadata still names the origin of a cross-origin fetch
		{"Content-Type": "application/json", "Origin": "https://evil.example"},
	} {
		req, err := http.NewRequest("POST", e.ts.URL+"/auth/handoff/redeem", strings.NewReader(body))
		require.NoError(t, err)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		e.seq++
		req.Header.Set("X-Real-IP", fmt.Sprintf("8.8.%d.%d", e.seq/250, e.seq%250+1))
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%v", hdr)
		assert.Empty(t, resp.Header.Values("Set-Cookie"), "%v", hdr)
	}
	resp, _, text := e.do(e.frame, "POST", "/auth/handoff/redeem", handoffRequest{Txn: data["txn"], Verifier: verifier},
		map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "https://demo.remark42.com"})
	assert.Equal(t, http.StatusNoContent, resp.StatusCode, "the frame's own call: %s", text)
}

// TestHandoff_SeenInAnyJWTCookie redeems from a frame holding two ordinary JWT cookies: a stale one
// for another site first, as a partitioned copy from header mode can be, and the recorded
// account's after it. The frame sees the account, so the redeem is refused
func TestHandoff_SeenInAnyJWTCookie(t *testing.T) {
	e := newHandoffEnv(t)
	verifier, challenge := newVerifier(t)
	data := e.start(challenge)
	e.login(data["next"], "bob")
	stale, err := e.srv.Authenticator.TokenService().Token(token.Claims{User: &token.User{ID: "fake_bob"},
		ID: "s", Audience: []string{"other-site"}, Issuer: "remark42"})
	require.NoError(t, err)
	req, err := http.NewRequest("POST", e.ts.URL+"/auth/handoff/redeem",
		strings.NewReader(`{"txn":"`+data["txn"]+`","verifier":"`+verifier+`"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", "JWT="+stale+"; JWT="+e.popup["JWT"])
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusConflict, resp.StatusCode)
}

// TestHandoff_PlantedEmbeddedCookieIsIgnored sends the embedded JWT's name without the __Host-
// prefix, as a page on a sibling subdomain could plant it with a Domain attribute. It is not the
// embedded session, and the ordinary session is read as before
func TestHandoff_PlantedEmbeddedCookieIsIgnored(t *testing.T) {
	e := newHandoffEnv(t)
	e.login("/auth/fake/login?"+url.Values{"from": {handoffFrom}, "site": {"remark42"}}.Encode(), "alice")
	carol, err := e.srv.Authenticator.TokenService().Token(token.Claims{User: &token.User{ID: "fake_carol"},
		ID: "c", Audience: []string{"remark42"}, Issuer: "remark42"})
	require.NoError(t, err)
	jar := browserJar{"JWT": e.popup["JWT"], "XSRF-TOKEN": e.popup["XSRF-TOKEN"], "JWT-EMBEDDED": carol}
	code, id := e.user(jar, "XSRF-TOKEN")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "fake_alice", id)

	jar = browserJar{"JWT": e.popup["JWT"], "XSRF-TOKEN": e.popup["XSRF-TOKEN"], embeddedJWTCookie: carol, embeddedXSRFCookie: "c"}
	code, _ = e.user(jar, "XSRF-TOKEN")
	assert.Equal(t, http.StatusUnauthorized, code, "the control: the prefixed one does switch a frame")

	// remark42's own pages are not framed, and never read the embedded pair, which a browser
	// without Partitioned support sends them as an ordinary cookie of the host
	code, id = e.user(jar, "XSRF-TOKEN", map[string]string{partitionedCookieHeader: ""})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "fake_alice", id)
}

// TestHandoff_OwnOriginAsTheBrowserWritesIt runs the frame's own call against REMARK_URL spelled
// with the default port and capitals, which a browser leaves out and lowercases in Origin
func TestHandoff_OwnOriginAsTheBrowserWritesIt(t *testing.T) {
	for _, remarkURL := range []string{"https://Demo.Remark42.com:443", "https://demo.remark42.com"} {
		e := newHandoffEnv(t, func(srv *Rest) { srv.RemarkURL = remarkURL })
		// no fetch metadata, so the Origin is what the handler goes by
		resp, _, text := e.do(e.frame, "POST", "/auth/handoff/status", handoffRequest{Txn: "x", Verifier: "y"},
			map[string]string{"Origin": "https://demo.remark42.com"})
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, "%s: reaches the handler, %s", remarkURL, text)
		resp, _, _ = e.do(e.frame, "POST", "/auth/handoff/status", handoffRequest{Txn: "x", Verifier: "y"},
			map[string]string{"Origin": "https://evil.example"})
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, remarkURL)
	}

	// REMARK_URL says http, a proxy serves the page over https: the browser's own same-origin word
	// stands, where the Origin's scheme cannot match
	e := newHandoffEnv(t, func(srv *Rest) { srv.RemarkURL = "http://demo.remark42.com" })
	resp, _, text := e.do(e.frame, "POST", "/auth/handoff/status", handoffRequest{Txn: "x", Verifier: "y"},
		map[string]string{"Origin": "https://demo.remark42.com", "Sec-Fetch-Site": "same-origin"})
	assert.Equal(t, http.StatusNotFound, resp.StatusCode, "reaches the handler: %s", text)
}

// TestOwnOrigin checks the origin a browser would send for each way REMARK_URL can be written
func TestOwnOrigin(t *testing.T) {
	tbl := []struct{ remarkURL, want string }{
		{"https://demo.remark42.com", "https://demo.remark42.com"},
		{"https://Demo.Remark42.com:443", "https://demo.remark42.com"},
		{"https://demo.remark42.com:8443", "https://demo.remark42.com:8443"},
		{"http://demo.remark42.com:80/remark42", "http://demo.remark42.com"},
		{"http://demo.remark42.com:443", "http://demo.remark42.com:443"},
		{"https://комменты.example.com", "https://xn--e1ajgagc6a2e.example.com"},
		{"https://[::1]:443", "https://[::1]"},
		{"https://[::1]:8443", "https://[::1]:8443"},
		{"https://[0:0:0:0:0:0:0:1]:8443", "https://[::1]:8443"},
		{"https://127.0.0.1:443", "https://127.0.0.1"},
		{"not a url", ""},
	}
	for _, tt := range tbl {
		assert.Equal(t, tt.want, ownOrigin(tt.remarkURL), tt.remarkURL)
	}
}
