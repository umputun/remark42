package cmd

import (
	"context"
	"crypto/sha1" //nolint:gosec // reproduces the unsalted anonymous ID the server must no longer issue
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-pkgz/auth/v2"
	"github.com/go-pkgz/auth/v2/provider"
	"github.com/go-pkgz/auth/v2/provider/sender"
	"github.com/go-pkgz/auth/v2/token"
	log "github.com/go-pkgz/lgr"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/internal/testserver"
	"github.com/umputun/remark42/backend/app/rest"
)

func TestServerApp_AnonMode(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Auth.Anonymous = true
		return o
	})
	port := app.Port

	providers := app.restSrv.Authenticator.Providers()
	require.Equal(t, 10+1, len(providers), "extra auth provider for anon")
	assert.Equal(t, "anonymous", providers[len(providers)-1].Name(), "anon auth provider")

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	// send ping
	resp, err := client.Get(fmt.Sprintf("http://localhost:%d/api/v1/ping", port))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "pong", string(body))

	// try to login with good name
	resp = getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/anonymous/login?user=blah123&aud=remark", port))
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// try to add a comment as good anonymous
	req, err := http.NewRequest("POST", fmt.Sprintf("http://localhost:%d/api/v1/comment?site=remark", port),
		strings.NewReader(`{"text": "test 123", "locator":{"url": "https://radio-t.com/blah1", "site": "remark"}}`))
	require.NoError(t, err)

	tkn, claims := getAuthFromCookie(t, app, resp)
	require.NotEmpty(t, tkn)
	assert.False(t, claims.User.BoolAttr("blocked"), "should not be blocked")
	req.Header.Add("X-JWT", tkn)
	resp, err = client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusCreated, resp.StatusCode)

	// a name the user name rule refuses; the rule itself is checked by TestCheckUserName
	resp = getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/anonymous/login?user=**blah123&aud=remark", port))
	defer resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	// try to login with admin name
	resp = getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/anonymous/login?user=umpUtun&aud=remark", port))
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// try to add a comment as anonymous with admin name
	req, err = http.NewRequest("POST", fmt.Sprintf("http://localhost:%d/api/v1/comment?site=remark", port),
		strings.NewReader(`{"text": "test 123", "locator":{"url": "https://radio-t.com/blah1", "site": "remark"}}`))
	require.NoError(t, err)

	tkn, claims = getAuthFromCookie(t, app, resp)
	require.NotEmpty(t, tkn)
	assert.True(t, claims.User.BoolAttr("blocked"), "should be blocked")
	req.Header.Add("X-JWT", tkn)
	resp, err = client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// checkAnonymousName accepts what store.CheckUserName accepts and refuses the rest; the rule itself is checked by
// TestCheckUserName
func TestCheckAnonymousName(t *testing.T) {
	tbl := []struct {
		name string
		ok   bool
	}{
		{strings.Repeat("Я", 33), true},
		{"Ян", false},
		{" abc", false}, // the name is checked as sent, not trimmed
		{"abc ", false},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			ok, err := checkAnonymousName(tt.name, "")
			require.NoError(t, err)
			assert.Equal(t, tt.ok, ok)
		})
	}
}

// TestServerCommand_AnonymousUserID signs in through the anonymous provider and reads the user ID out
// of the issued token. The ID is shown with every comment, and so is the name, so the ID must not be
// computable from the name and the client address without the shared secret.
func TestServerCommand_AnonymousUserID(t *testing.T) {
	login := func(t *testing.T, secret, name, addr string) string {
		t.Helper()
		s := ServerCommand{}
		s.SetCommon(CommonOpts{RemarkURL: "https://demo.remark42.com", SharedSecret: secret})
		_, err := flags.NewParser(&s, flags.Default).ParseArgs([]string{"--auth.anon"})
		require.NoError(t, err)
		authenticator := auth.NewService(auth.Opts{
			URL:          "https://demo.remark42.com",
			SecretReader: token.SecretFunc(func(string) (string, error) { return "jwt-secret", nil }),
		})
		_, err = s.addAuthProviders(authenticator)
		require.NoError(t, err)
		authHandler, _ := authenticator.Handlers()

		req := httptest.NewRequest(http.MethodGet, "/auth/anonymous/login?aud=remark&user="+url.QueryEscape(name), http.NoBody)
		req.RemoteAddr = addr // as realIPMiddleware leaves it: the bare client IP
		rr := httptest.NewRecorder()
		authHandler.ServeHTTP(rr, req)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		for _, c := range rr.Result().Cookies() {
			if c.Name == "JWT" {
				claims, err := authenticator.TokenService().Parse(c.Value)
				require.NoError(t, err)
				require.NotNil(t, claims.User)
				return claims.User.ID
			}
		}
		t.Fatalf("no JWT cookie after anonymous login of %q from %s", name, addr)
		return ""
	}

	id := login(t, "secret", "blah123", "203.0.113.5")
	assert.Regexp(t, `^anonymous_[0-9a-f]{40}$`, id)

	unsalted := "anonymous_" + fmt.Sprintf("%x", sha1.Sum([]byte("blah123203.0.113.5"))) //nolint:gosec // the old scheme
	assert.NotEqual(t, unsalted, id, "ID must not be the plain SHA-1 of name and address")
	assert.NotEqual(t, id, login(t, "another secret", "blah123", "203.0.113.5"),
		"ID must depend on the shared secret")

	assert.Equal(t, id, login(t, "secret", "blah123", "203.0.113.5"), "same name and address keep the ID")
	assert.NotEqual(t, id, login(t, "secret", "blah123", "203.0.113.6"), "another address gets another ID")
	assert.NotEqual(t, login(t, "secret", "abc1", "2.3.4.5"), login(t, "secret", "abc", "12.3.4.5"),
		"name and address must not run together")
}

// TestServerCommand_AddAuthProvidersCount checks the count that decides the "no auth providers defined"
// warning. Email and anonymous sign-in need no OAuth2 provider, so a setup with only them must not warn.
func TestServerCommand_AddAuthProvidersCount(t *testing.T) {
	tbl := []struct {
		name string
		args []string
		want int
	}{
		{name: "nothing enabled", args: nil, want: 0},
		{name: "email only", args: []string{"--auth.email.enable", "--auth.email.from=from@example.org"}, want: 1},
		{name: "email without a sender", args: []string{"--auth.email.enable"}, want: 0},
		{name: "anonymous only", args: []string{"--auth.anon"}, want: 1},
		{name: "email and anonymous", args: []string{"--auth.email.enable", "--auth.email.from=from@example.org", "--auth.anon"}, want: 2},
		{name: "oauth2 and anonymous", args: []string{"--auth.github.cid=cid", "--auth.github.csec=csec", "--auth.anon"}, want: 2},
		{name: "telegram only", args: []string{"--auth.telegram", "--telegram.token=token"}, want: 1},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			s := ServerCommand{}
			s.SetCommon(CommonOpts{RemarkURL: "https://demo.remark42.com", SharedSecret: "secret"})
			_, err := flags.NewParser(&s, flags.Default).ParseArgs(tt.args)
			require.NoError(t, err)
			authenticator := auth.NewService(auth.Opts{
				URL:          "https://demo.remark42.com",
				SecretReader: token.SecretFunc(func(string) (string, error) { return "jwt-secret", nil }),
			})
			_, err = s.makeTelegramAuth(authenticator) // registered before the others, as newServerApp does
			require.NoError(t, err)
			got, err := s.addAuthProviders(authenticator)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got, "providers counted for %v", tt.args)
		})
	}
}

func getAuthFromCookie(t *testing.T, app *serverApp, resp *http.Response) (tkn string, claims token.Claims) {
	var err error
	for _, c := range resp.Cookies() {
		if c.Name == "JWT" {
			tkn = c.Value
			claims, err = app.restSrv.Authenticator.TokenService().Parse(c.Value)
			require.NoError(t, err)
		}
	}
	return tkn, claims
}

// TestServerApp_ClaimsUpd covers the hook the authenticator runs on every token mint, refresh
// included: it stamps admin, blocked and email onto the claims and blocks impersonation of a
// restricted name. Calling the updater directly keeps it independent of when a token expires.
func TestServerApp_ClaimsUpd(t *testing.T) {
	// the app owns stores and services that only run closes, so it goes through the usual
	// lifecycle here rather than being built and abandoned
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Admin.Shared.Admins = append(o.Admin.Shared.Admins, "email_admin")
		return o
	})

	upd := app.restSrv.Authenticator.TokenService().ClaimsUpd
	require.NotNil(t, upd, "claims updater wired into the token service")

	claimsFor := func(id, name string) token.Claims {
		return token.Claims{
			Audience: jwt.ClaimStrings{"remark"},
			User:     &token.User{ID: id, Name: name},
		}
	}

	t.Run("plain user gets no attributes", func(t *testing.T) {
		res := upd.Update(claimsFor("provider1_dev", "developer"))
		assert.False(t, res.User.IsAdmin(), "not an admin")
		assert.False(t, res.User.BoolAttr("blocked"), "not blocked")
		assert.Empty(t, res.User.Email, "no email on file")
	})

	t.Run("admin from the admin store", func(t *testing.T) {
		res := upd.Update(claimsFor("id1", "admin one"))
		assert.True(t, res.User.IsAdmin(), "id1 is listed as admin")
	})

	t.Run("blocked user carries the blocked attribute", func(t *testing.T) {
		require.NoError(t, app.restSrv.DataService.SetBlock("remark", "blocked_user", true, time.Hour))
		res := upd.Update(claimsFor("blocked_user", "blocked"))
		assert.True(t, res.User.BoolAttr("blocked"), "block is reflected on refresh")
	})

	t.Run("email is read from the store", func(t *testing.T) {
		_, err := app.restSrv.DataService.SetUserEmail("remark", "with_email", "user@example.com")
		require.NoError(t, err)
		res := upd.Update(claimsFor("with_email", "someone"))
		assert.Equal(t, "user@example.com", res.User.Email)
	})

	t.Run("anonymous impersonating a restricted name is blocked", func(t *testing.T) {
		res := upd.Update(claimsFor("anonymous_x", " UmpUtun "))
		assert.True(t, res.User.BoolAttr("blocked"), "restricted name matched case and space insensitively")
	})

	t.Run("email user impersonating a restricted name is blocked", func(t *testing.T) {
		res := upd.Update(claimsFor("email_x", "bobuk"))
		assert.True(t, res.User.BoolAttr("blocked"))
	})

	t.Run("admin signed in by email keeps a restricted name", func(t *testing.T) {
		res := upd.Update(claimsFor("email_admin", "umputun"))
		require.True(t, res.User.IsAdmin())
		assert.False(t, res.User.BoolAttr("blocked"), "the name is their own")
	})

	// regression: the block was logged with the whole user, notification email included. The line is
	// checked through impersonationLogLine and not by capturing the log: the app's backup goroutine
	// logs on its own schedule, so replacing the global logger while the app runs is a data race.
	t.Run("impersonation is logged without the email", func(t *testing.T) {
		_, err := app.restSrv.DataService.SetUserEmail("remark", "email_y", "secret.person@example.com")
		require.NoError(t, err)
		res := upd.Update(claimsFor("email_y", "bobuk"))
		require.True(t, res.User.BoolAttr("blocked"))
		require.Equal(t, "secret.person@example.com", res.User.Email, "the blocked user carries the email")
		assert.Equal(t, "[INFO] blocked email_y (bobuk), attempt to impersonate (restricted names)",
			impersonationLogLine(res.User))
	})

	t.Run("regular user may carry a restricted name", func(t *testing.T) {
		res := upd.Update(claimsFor("provider1_someone", "umputun"))
		assert.False(t, res.User.BoolAttr("blocked"), "only anonymous and email logins are checked")
	})

	t.Run("claims without a user pass through", func(t *testing.T) {
		res := upd.Update(token.Claims{Audience: jwt.ClaimStrings{"remark"}})
		assert.Nil(t, res.User)
	})

	t.Run("claims without exactly one audience pass through", func(t *testing.T) {
		c := claimsFor("id1", "admin one")
		c.Audience = jwt.ClaimStrings{"remark", "second"}
		res := upd.Update(c)
		assert.False(t, res.User.IsAdmin(), "attributes need a single audience to resolve the site")
	})
}

func TestServerAuthHooks(t *testing.T) {
	app := startServerApp(t, nil)

	// make a token for user dev. nothing here checks expiry, so the lifetime only has to
	// outlast the whole test
	tkService := app.restSrv.Authenticator.TokenService()
	tkService.TokenDuration = time.Hour

	claims := token.Claims{
		Audience:  jwt.ClaimStrings{"remark"},
		Issuer:    "remark",
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		NotBefore: jwt.NewNumericDate(time.Now().Add(-1 * time.Minute)),
		User: &token.User{
			ID:   "github_dev",
			Name: "developer one",
		},
	}
	tk, err := tkService.Token(claims)
	require.NoError(t, err)

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	// do sends one request with the token, or with the admin's basic auth for tkn "admin", and
	// returns the status and the body
	do := func(method, path, body, tkn string) (int, string) {
		t.Helper()
		req, e := http.NewRequest(method, fmt.Sprintf("http://localhost:%d%s", app.Port, path), strings.NewReader(body))
		require.NoError(t, e)
		if tkn == "admin" {
			req.SetBasicAuth("admin", "password")
		} else {
			req.Header.Set("X-JWT", tkn)
		}
		resp, e := client.Do(req)
		require.NoError(t, e)
		b, e := io.ReadAll(resp.Body)
		require.NoError(t, e)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, string(b)
	}
	comment := func(postURL string) string {
		return `{"text": "test 123", "locator":{"url": "` + postURL + `", "site": "remark"}}`
	}
	const addComment = "/api/v1/comment?site=remark"

	status, body := do(http.MethodPost, addComment, comment("https://radio-t.com/p/2018/12/29/podcast-630/"), tk)
	assert.Equal(t, http.StatusCreated, status, "non-blocked user able to post, %s", body)

	// try to add comment with no-aud claim
	// the token service refuses to issue it, so sign it the way a holder of the secret could
	badClaimsNoAud := claims
	badClaimsNoAud.Audience = jwt.ClaimStrings{""}
	_, err = tkService.Token(badClaimsNoAud)
	require.Error(t, err, "token service must not issue a token with an empty audience")
	status, body = do(http.MethodPost, addComment, comment("https://radio-t.com/p/2018/12/29/podcast-631/"), signRawToken(t, badClaimsNoAud))
	assert.Equal(t, http.StatusUnauthorized, status, "user without aud claim rejected, %s", body)

	// a token for a site this instance does not serve is neither issued nor accepted
	badClaimsOtherSite := claims
	badClaimsOtherSite.Audience = jwt.ClaimStrings{"<b>other</b>"}
	_, err = tkService.Token(badClaimsOtherSite)
	require.Error(t, err, "token service must not issue a token for a site it does not serve")
	status, body = do(http.MethodGet, "/api/v1/user?site="+url.QueryEscape("<b>other</b>"), "", signRawToken(t, badClaimsOtherSite))
	assert.Equal(t, http.StatusUnauthorized, status, "token for a site not served rejected, %s", body)

	// the auth package matches audiences ignoring case, so it issues this token, but the bolt store
	// keys sites by the exact name and the session must not be accepted
	tkOtherCase, err := tkService.Token(func() token.Claims { c := claims; c.Audience = jwt.ClaimStrings{"REMARK"}; return c }())
	require.NoError(t, err)
	status, body = do(http.MethodGet, "/api/v1/user?site=REMARK", "", tkOtherCase)
	assert.Equal(t, http.StatusUnauthorized, status, "token for a differently cased site rejected, %s", body)

	// try to add comment with multiple auds
	badClaimsMultipleAud := claims
	badClaimsMultipleAud.Audience = jwt.ClaimStrings{"remark", "second_aud"}
	tkMultipleAuds, err := tkService.Token(badClaimsMultipleAud)
	require.NoError(t, err)
	status, body = do(http.MethodPost, addComment, comment("https://radio-t.com/p/2018/12/29/podcast-631/"), tkMultipleAuds)
	assert.Equal(t, http.StatusUnauthorized, status, "user with multiple auds claim rejected, %s", body)

	// try to add comment without user set
	badClaimsNoUser := claims
	badClaimsNoUser.User = nil
	tkNoUser, err := tkService.Token(badClaimsNoUser)
	require.NoError(t, err)
	status, body = do(http.MethodPost, addComment, comment("https://radio-t.com/p/2018/12/29/podcast-631/"), tkNoUser)
	assert.Equal(t, http.StatusUnauthorized, status, "user without user information rejected, %s", body)

	// a delete-me token, as the endpoint issues it, is a deletion request for the admin and not a session
	status, body = do(http.MethodPost, "/api/v1/deleteme?site=remark", "", tk)
	require.Equal(t, http.StatusOK, status, body)
	deleteMe := struct {
		Token string `json:"token"`
	}{}
	require.NoError(t, json.Unmarshal([]byte(body), &deleteMe))
	require.NotEmpty(t, deleteMe.Token)
	for _, probe := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/user?site=remark", ""},
		{http.MethodPost, addComment, comment("https://radio-t.com/p/2018/12/29/podcast-632/")},
	} {
		status, body = do(probe.method, probe.path, probe.body, deleteMe.Token)
		assert.Equal(t, http.StatusUnauthorized, status, "delete-me token rejected on %s %s, %s", probe.method, probe.path, body)
	}

	// block user github_dev as admin
	status, body = do(http.MethodPut, "/api/v1/admin/user/github_dev?site=remark&block=1&ttl=240h", "", "admin")
	assert.Equal(t, http.StatusOK, status, "user github_dev blocked, %s", body)

	// try add a comment with blocked user
	status, body = do(http.MethodPost, addComment, comment("https://radio-t.com/blah1"), tk)
	assert.Equal(t, http.StatusForbidden, status, "blocked user can't post, %s", body)
}

// TestServerApp_BlockEndsSessionWithExpiredToken covers a session cookie kept from before a block.
// The token in a cookie is refreshed when it has expired, and the block shows up only in the
// refreshed claims, so a request with the old cookie has to be refused on those
func TestServerApp_BlockEndsSessionWithExpiredToken(t *testing.T) {
	app := startServerApp(t, nil)

	// expiredToken signs a session token of the user that expired a minute ago, with id as its xsrf
	// token. It is signed as it is: the token service would bring the claims up to date first, and
	// the token has to say what one issued before the block or the restriction says
	expiredToken := func(id string, user token.User) string {
		t.Helper()
		return signRawToken(t, token.Claims{
			ID:        id,
			Audience:  jwt.ClaimStrings{"remark"},
			Issuer:    "remark42",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute)),
			NotBefore: jwt.NewNumericDate(time.Now().Add(-time.Hour)),
			User:      &user,
		})
	}

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	// getUser asks who the cookie's user is, as a client that never stores the refreshed cookie
	getUser := func(id, tkn string) (status int, body string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://localhost:%d/api/v1/user?site=remark", app.Port), http.NoBody)
		require.NoError(t, err)
		req.AddCookie(&http.Cookie{Name: "JWT", Value: tkn})
		req.Header.Set("X-XSRF-TOKEN", id)
		resp, err := client.Do(req)
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, string(b)
	}

	dev := token.User{ID: "github_dev", Name: "developer one"}
	refreshedBefore, neverRefreshed := expiredToken("id-1", dev), expiredToken("id-2", dev)

	status, body := getUser("id-1", refreshedBefore)
	require.Equal(t, http.StatusOK, status, "expired token of a user who is not blocked is refreshed, %s", body)
	status, body = getUser("id-1", refreshedBefore)
	require.Equal(t, http.StatusOK, status, "and once more, from the refresh cache, %s", body)
	_, cached := app.restSrv.Authenticator.Middleware().RefreshCache.Get(refreshedBefore)
	require.True(t, cached, "the refresh of the first cookie is cached")
	_, cached = app.restSrv.Authenticator.Middleware().RefreshCache.Get(neverRefreshed)
	require.False(t, cached, "the second cookie has not been refreshed")

	req, err := http.NewRequest(http.MethodPut,
		fmt.Sprintf("http://localhost:%d/api/v1/admin/user/github_dev?site=remark&block=1&ttl=240h", app.Port), http.NoBody)
	require.NoError(t, err)
	req.SetBasicAuth("admin", "password")
	resp, err := client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, "user github_dev blocked")

	status, body = getUser("id-1", refreshedBefore)
	assert.Equal(t, http.StatusUnauthorized, status, "cookie refreshed before the block, its refresh still cached, %s", body)
	status, body = getUser("id-2", neverRefreshed)
	assert.Equal(t, http.StatusUnauthorized, status, "cookie not seen since before the block, %s", body)
	status, body = getUser("id-2", neverRefreshed)
	assert.Equal(t, http.StatusUnauthorized, status, "the same cookie sent again, %s", body)

	// a token that says blocked stays refused, whatever the store says now, as it is before it expires
	wasBlocked := token.User{ID: "github_other", Name: "developer two"}
	wasBlocked.SetBoolAttr("blocked", true)
	status, body = getUser("id-5", expiredToken("id-5", wasBlocked))
	assert.Equal(t, http.StatusUnauthorized, status, "expired token issued during a block, the user not blocked any more, %s", body)

	// a name restricted after the cookie was issued is marked as blocked at the refresh only
	status, body = getUser("id-3", expiredToken("id-3", token.User{ID: "email_1234", Name: "Umputun"}))
	assert.Equal(t, http.StatusUnauthorized, status, "email user under a restricted name, %s", body)
	status, body = getUser("id-4", expiredToken("id-4", token.User{ID: "email_5678", Name: "somebody"}))
	assert.Equal(t, http.StatusOK, status, "email user under another name, %s", body)
}

func TestUpdatePaidSub(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	// user returns a Patreon user as the claims updater gets it: without the "blocked" attribute straight
	// from the provider at a sign-in, with it on a refresh
	user := func(paid, refresh bool, until time.Time) *token.User {
		u := &token.User{ID: "patreon_1234", Name: "subscriber"}
		u.SetPaidSub(paid)
		if refresh {
			u.SetBoolAttr("blocked", false)
		}
		if !until.IsZero() {
			rest.SetPaidSubUntil(u, until)
		}
		return u
	}

	tbl := []struct {
		name     string
		user     *token.User
		paid     bool
		paidTill time.Time // zero for no paid status
	}{
		{name: "sign-in as a subscriber", user: user(true, false, time.Time{}), paid: true, paidTill: now.Add(14 * 24 * time.Hour)},
		{name: "sign-in again restarts the period", user: user(true, false, now.Add(-time.Hour)), paid: true,
			paidTill: now.Add(14 * 24 * time.Hour)},
		{name: "sign-in without a subscription", user: user(false, false, time.Time{})},
		{name: "refresh within the period keeps its end", user: user(true, true, now.Add(time.Hour)), paid: true, paidTill: now.Add(time.Hour)},
		{name: "refresh at the end", user: user(true, true, now)},
		{name: "refresh after the end", user: user(true, true, now.Add(-time.Hour))},
		{name: "refresh of a token without an end", user: user(true, true, time.Time{})},
		{name: "refresh without a subscription", user: user(false, true, time.Time{})},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			updatePaidSub(tt.user, now)
			assert.Equal(t, tt.paid, tt.user.IsPaidSub(), "paid status")
			if tt.paidTill.IsZero() {
				assert.False(t, rest.PaidSubActive(*tt.user, now), "no paid status running")
				return
			}
			assert.True(t, rest.PaidSubActive(*tt.user, tt.paidTill.Add(-time.Second)), "paid status runs until its end")
			assert.False(t, rest.PaidSubActive(*tt.user, tt.paidTill), "and stops there")
		})
	}
}

// TestServerApp_PatreonPaidStatusPeriod covers the paid status in subscribers-only mode, which Patreon
// reports at the sign-in only: it counts for two weeks from then, also for a client that keeps sending a
// session cookie from before and never stores the refreshed one
func TestServerApp_PatreonPaidStatusPeriod(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.SubscribersOnly = true
		o.UpdateLimit = 100
		return o
	})

	// paidToken signs a Patreon subscriber's session token, issued and refreshed by remark42 before, so
	// with the "blocked" attribute; until is the end of the paid status, none when zero
	paidToken := func(id string, expires, until time.Time) string {
		t.Helper()
		u := token.User{ID: "patreon_" + id, Name: "subscriber " + id}
		u.SetPaidSub(true)
		u.SetBoolAttr("blocked", false)
		if !until.IsZero() {
			rest.SetPaidSubUntil(&u, until)
		}
		return signRawToken(t, token.Claims{
			ID: id, Audience: jwt.ClaimStrings{"remark"}, Issuer: "remark42",
			ExpiresAt: jwt.NewNumericDate(expires), NotBefore: jwt.NewNumericDate(time.Now().Add(-time.Hour)),
			User: &u,
		})
	}

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	// preview asks for a comment preview, which subscribers-only mode keeps for subscribers, as a client
	// that never stores the refreshed cookie, and returns the session token the response sets, if any
	preview := func(id, tkn string) (status int, refreshed string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://localhost:%d/api/v1/preview?site=remark", app.Port),
			strings.NewReader(`{"text": "test 123", "locator":{"url": "https://radio-t.com/p/1/", "site": "remark"}}`))
		require.NoError(t, err)
		req.AddCookie(&http.Cookie{Name: "JWT", Value: tkn})
		req.Header.Set("X-XSRF-TOKEN", id)
		resp, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		for _, c := range resp.Cookies() {
			if c.Name == "JWT" {
				refreshed = c.Value
			}
		}
		return resp.StatusCode, refreshed
	}

	expired, valid := time.Now().Add(-time.Minute), time.Now().Add(5*time.Minute)
	day := 24 * time.Hour

	// refreshedUnpaid checks that the response refreshed the cookie into one without a paid status
	refreshedUnpaid := func(refreshed, msg string) {
		t.Helper()
		require.NotEmpty(t, refreshed, "%s: the expired cookie is refreshed", msg)
		claims, err := app.restSrv.Authenticator.TokenService().Parse(refreshed)
		require.NoError(t, err)
		assert.False(t, claims.User.IsPaidSub(), "%s: the refreshed cookie has no paid status", msg)
	}

	// a subscriber's cookie from before the limit names no end and is refreshed as unpaid, however often it
	// comes: the first request refreshes the cookie, the others get the refresh from the cache and no new cookie
	beforeLimit := paidToken("1", expired, time.Time{})
	status, refreshed := preview("1", beforeLimit)
	assert.Equal(t, http.StatusForbidden, status, "cookie from before the limit")
	refreshedUnpaid(refreshed, "cookie from before the limit")
	for i := range 2 {
		status, _ = preview("1", beforeLimit)
		assert.Equal(t, http.StatusForbidden, status, "cookie from before the limit sent again, request %d", i+2)
	}

	status, refreshed = preview("2", paidToken("2", expired, time.Now().Add(-day)))
	assert.Equal(t, http.StatusForbidden, status, "expired cookie whose paid status ended a day ago")
	refreshedUnpaid(refreshed, "expired cookie whose paid status ended a day ago")

	running := time.Now().Add(day).Truncate(time.Second)
	status, refreshed = preview("3", paidToken("3", expired, running))
	require.Equal(t, http.StatusOK, status, "expired cookie whose paid status runs for another day")
	require.NotEmpty(t, refreshed, "the expired cookie is refreshed")
	claims, err := app.restSrv.Authenticator.TokenService().Parse(refreshed)
	require.NoError(t, err)
	assert.True(t, rest.PaidSubActive(*claims.User, running.Add(-time.Second)), "the refresh keeps the end it found")
	assert.False(t, rest.PaidSubActive(*claims.User, running), "and does not move it")

	// an unexpired token is not refreshed, the end of its paid status is checked against the clock
	status, _ = preview("4", paidToken("4", valid, time.Now().Add(-time.Second)))
	assert.Equal(t, http.StatusForbidden, status, "token whose paid status ended while it was valid")
	status, _ = preview("5", paidToken("5", valid, time.Now().Add(day)))
	assert.Equal(t, http.StatusOK, status, "token whose paid status runs")

	// a sign-in: the token service gets the user as the provider made it, without remark42's attributes
	signIn := token.User{ID: "patreon_6", Name: "subscriber 6"}
	signIn.SetPaidSub(true)
	tkn, err := app.restSrv.Authenticator.TokenService().Token(token.Claims{
		Audience: jwt.ClaimStrings{"remark"}, ExpiresAt: jwt.NewNumericDate(valid),
		User: &signIn,
	})
	require.NoError(t, err)
	claims, err = app.restSrv.Authenticator.TokenService().Parse(tkn)
	require.NoError(t, err)
	assert.True(t, rest.PaidSubActive(*claims.User, time.Now().Add(14*day-time.Minute)), "paid status for two weeks from the sign-in")
	assert.False(t, rest.PaidSubActive(*claims.User, time.Now().Add(14*day+time.Minute)), "and no longer")
}

// TestServerApp_PatreonPaidStatusWithoutSubscribersOnly covers an instance without subscribers-only mode,
// which sets no end to the paid status and leaves it as Patreon reported it
func TestServerApp_PatreonPaidStatusWithoutSubscribersOnly(t *testing.T) {
	app := startServerApp(t, nil)
	u := token.User{ID: "patreon_1", Name: "subscriber"}
	u.SetPaidSub(true)
	u.SetBoolAttr("blocked", false)
	tkn, err := app.restSrv.Authenticator.TokenService().Token(token.Claims{
		Audience: jwt.ClaimStrings{"remark"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
		User: &u,
	})
	require.NoError(t, err)
	claims, err := app.restSrv.Authenticator.TokenService().Parse(tkn)
	require.NoError(t, err)
	assert.True(t, claims.User.IsPaidSub(), "paid status kept on a refresh")
	assert.False(t, rest.PaidSubActive(*claims.User, time.Now()), "with no end set")
}

func TestTokenExpired(t *testing.T) {
	claims := func(exp *jwt.NumericDate) token.Claims {
		return token.Claims{ExpiresAt: exp, User: &token.User{ID: "user"}}
	}
	svc := token.NewService(token.Opts{SecretReader: token.SecretFunc(func(string) (string, error) { return "secret", nil })})

	for name, c := range map[string]token.Claims{
		"expired":   claims(jwt.NewNumericDate(time.Now().Add(-time.Minute))),
		"valid":     claims(jwt.NewNumericDate(time.Now().Add(time.Minute))),
		"no expiry": claims(nil),
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, svc.IsExpired(c), tokenExpired(c), "the same answer as the token service gives")
		})
	}
	assert.True(t, tokenExpired(claims(jwt.NewNumericDate(time.Now().Add(-time.Minute)))))
	assert.False(t, tokenExpired(claims(jwt.NewNumericDate(time.Now().Add(time.Minute)))))
	assert.False(t, tokenExpired(claims(nil)))
}

// a token in the query is not read at all, so a URL that carries one, requested by a reader's
// browser with that reader's cookies, can neither sign the reader out nor stand in for a session
func TestServerApp_QueryTokenIgnored(t *testing.T) {
	app := startServerApp(t, nil)

	tkService := app.restSrv.Authenticator.TokenService()
	tkService.TokenDuration = time.Hour
	sessionToken := func(id, tokenID string) string {
		tk, err := tkService.Token(token.Claims{
			ID:        tokenID,
			Audience:  jwt.ClaimStrings{"remark"},
			Issuer:    "remark",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
			NotBefore: jwt.NewNumericDate(time.Now().Add(-1 * time.Minute)),
			User:      &token.User{ID: id, Name: id},
		})
		require.NoError(t, err)
		return tk
	}
	reader, commenter := sessionToken("github_reader", "reader-token-id"), sessionToken("github_commenter", "commenter-token-id")

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	// do sends a request with the given headers and returns the status, the Set-Cookie lines and the body
	do := func(method, path string, headers map[string]string) (int, []string, string) {
		t.Helper()
		req, err := http.NewRequest(method, fmt.Sprintf("http://localhost:%d%s", app.Port, path), http.NoBody)
		require.NoError(t, err)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, resp.Header.Values("Set-Cookie"), string(b)
	}

	// the commenter's delete-me token is signed like a session and rejected by the validator
	status, _, body := do(http.MethodPost, "/api/v1/deleteme?site=remark", map[string]string{"X-JWT": commenter})
	require.Equal(t, http.StatusOK, status, body)
	deleteMe := struct {
		Token string `json:"token"`
	}{}
	require.NoError(t, json.Unmarshal([]byte(body), &deleteMe))
	require.NotEmpty(t, deleteMe.Token)

	// the reader's browser, asked for a URL that somebody else wrote
	asReader := map[string]string{"Cookie": "JWT=" + reader + "; XSRF-TOKEN=reader-token-id", "X-XSRF-TOKEN": "reader-token-id"}

	status, cookies, body := do(http.MethodGet, "/api/v1/user?site=remark", asReader)
	require.Equal(t, http.StatusOK, status, body)
	require.Contains(t, body, "github_reader")
	require.Empty(t, cookies)

	for _, path := range []string{"/api/v1/config?site=remark", "/api/v1/user?site=remark"} {
		status, cookies, body = do(http.MethodGet, path+"&jwt="+deleteMe.Token, asReader)
		assert.Equal(t, http.StatusOK, status, "%s: %s", path, body)
		assert.Empty(t, cookies, "%s: a rejected token in the query must not expire the reader's cookies", path)
	}

	status, _, body = do(http.MethodGet, "/api/v1/user?site=remark&jwt="+commenter, asReader)
	assert.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "github_reader", "the reader stays the reader, whatever token the URL carries")

	status, _, body = do(http.MethodGet, "/api/v1/user?site=remark&jwt="+commenter, nil)
	assert.Equal(t, http.StatusUnauthorized, status, "a token in the query is not a session, %s", body)

	// the sign-out of an OAuth provider wants the session it ends, and a token in the URL is not one
	status, cookies, body = do(http.MethodGet, "/auth/logout?jwt="+commenter, map[string]string{"Cookie": asReader["Cookie"]})
	assert.Equal(t, http.StatusForbidden, status, body)
	assert.Empty(t, cookies, "a sign-out request without the reader's XSRF header must not end the session")
}

// the auth handler takes the provider and the action from the end of the path unless it is told where it is
// mounted, and the auth routes' rate limiter and email checks go by the path, so each endpoint must answer at
// one path only
func TestServerApp_AuthEndpointsAtOnePath(t *testing.T) {
	app := startServerApp(t, nil)

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	get := func(path string) int {
		t.Helper()
		resp, err := client.Get(fmt.Sprintf("http://localhost:%d%s", app.Port, path))
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}

	assert.Equal(t, http.StatusOK, get("/auth/status"))
	for _, path := range []string{"/auth/x/status", "/auth/x/github/login?site=remark", "/auth/nosuch/login?site=remark",
		"/auth/nosuch/logout"} {
		assert.Equal(t, http.StatusNotFound, get(path), path)
	}
}

func TestServerCommand_parseSameSite(t *testing.T) {
	tbl := []struct {
		inp string
		res http.SameSite
	}{
		{"", http.SameSiteDefaultMode},
		{"default", http.SameSiteDefaultMode},
		{"blah", http.SameSiteDefaultMode},
		{"none", http.SameSiteNoneMode},
		{"lax", http.SameSiteLaxMode},
		{"strict", http.SameSiteStrictMode},
	}

	cmd := ServerCommand{}
	for i, tt := range tbl {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			assert.Equal(t, tt.res, cmd.parseSameSite(tt.inp))
		})
	}
}

func TestServerCommand_TelegramAuthAcceptsLoginBeforeFirstSharedPoll(t *testing.T) {
	telegramAPI := newTelegramAPITestServer(t)

	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	authAPI, err := provider.NewTelegramAPIWithBaseURL("stub-token", client, telegramAPI.URL)
	require.NoError(t, err)
	authHandler := &provider.TelegramHandler{ProviderName: "telegram", Telegram: authAPI, L: log.Default()}

	cmd := ServerCommand{}
	cmd.Telegram.Token = "stub-token"
	cmd.Telegram.Timeout = time.Second
	cmd.Telegram.APIURL = telegramAPI.URL

	ctx := t.Context()
	tg, err := cmd.startTelegramAuthAndNotify(ctx, authHandler)
	require.NoError(t, err)
	require.NotNil(t, tg, "telegram auth needs the shared update source even when notifications are off")

	recorder := httptest.NewRecorder()
	authHandler.LoginHandler(recorder, httptest.NewRequest(http.MethodGet, "/auth/telegram/login?site=remark", http.NoBody))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Token string `json:"token"`
		Bot   string `json:"bot"`
	}
	require.NoError(t, json.NewDecoder(recorder.Body).Decode(&response))
	assert.NotEmpty(t, response.Token)
	assert.Equal(t, "remark42_test_bot", response.Bot)
}

func Test_getAllowedRedirectHosts(t *testing.T) {
	tbl := []struct {
		name  string
		hosts []string
		want  []string
	}{
		{name: "empty", hosts: nil, want: []string{}},
		{name: "bare hostnames pass through", hosts: []string{"example.com", "admin.example.com"}, want: []string{"example.com", "admin.example.com"}},
		{name: "https scheme stripped", hosts: []string{"https://example.com"}, want: []string{"example.com"}},
		{name: "http scheme stripped", hosts: []string{"http://example.com"}, want: []string{"example.com"}},
		{name: "scheme with path strips path", hosts: []string{"https://example.com/embed"}, want: []string{"example.com"}},
		{name: "explicit port preserved as host:port", hosts: []string{"example.com:8080"}, want: []string{"example.com:8080"}},
		{name: "scheme with explicit port preserved", hosts: []string{"https://example.com:8443"}, want: []string{"example.com:8443"}},
		{name: "scheme without port stays bare host", hosts: []string{"https://example.com"}, want: []string{"example.com"}},
		{name: "self sentinel filtered", hosts: []string{"'self'", "self", `"self"`, "example.com"}, want: []string{"example.com"}},
		{name: "wildcards filtered", hosts: []string{"*", "*.example.com", "https://*.example.com", "example.com"}, want: []string{"example.com"}},
		{name: "any port and any path filtered", hosts: []string{"example.com:*", "https://example.com/*", "[2001:db8::1]:8080"}, want: []string{"[2001:db8::1]:8080"}},
		{name: "empty entries filtered", hosts: []string{"", "  ", "example.com"}, want: []string{"example.com"}},
		{name: "mixed real-world", hosts: []string{"'self'", "https://blog.example.com", "admin.example.com:8443", "*.cdn.example.com"},
			want: []string{"blog.example.com", "admin.example.com:8443"}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			s := ServerCommand{AllowedHosts: tt.hosts}
			assert.Equal(t, tt.want, s.getAllowedRedirectHosts())
		})
	}
}

// signRawToken signs claims with the shared secret prepServerApp configures, bypassing the token
// service and the checks it makes before issuing
func signRawToken(t *testing.T, claims token.Claims) string {
	t.Helper()
	tkn, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(testSharedSecret))
	require.NoError(t, err)
	return tkn
}

// with ALLOWED_HOSTS set, comments on pages of other hosts are held for approval
func TestServerApp_PremoderationPageHosts(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.AllowedHosts = []string{"'self'", "https://*.example.com"}
		return o
	})
	tkn, err := app.restSrv.Authenticator.TokenService().Token(token.Claims{
		Audience:  jwt.ClaimStrings{"remark"},
		Issuer:    "remark",
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		User:      &token.User{ID: "github_dev", Name: "developer one"},
	})
	require.NoError(t, err)
	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	for _, tt := range []struct {
		page string
		held bool
	}{{"https://blog.example.com/post", false}, {"https://demo.remark42.com/web/", false}, {"https://example.org/post", true}} {
		req, e := http.NewRequest(http.MethodPost, fmt.Sprintf("http://localhost:%d/api/v1/comment?site=remark", app.Port),
			// with a title in the request the server does not fetch the page for it
			strings.NewReader(`{"text": "test 123", "title": "page", "locator": {"url": "`+tt.page+`", "site": "remark"}}`))
		require.NoError(t, e)
		req.Header.Set("X-JWT", tkn)
		resp, e := client.Do(req)
		require.NoError(t, e)
		var comment struct {
			Title           string
			PendingApproval bool
		}
		e = json.NewDecoder(resp.Body).Decode(&comment)
		require.NoError(t, resp.Body.Close())
		require.NoError(t, e)
		require.Equal(t, http.StatusCreated, resp.StatusCode)
		assert.Equal(t, "page", comment.Title)
		assert.Equal(t, tt.held, comment.PendingApproval, tt.page)
	}
}

// TestServerApp_LoginRejectsUnknownSite covers the audience a user names at login: it ends up in
// the session token and is echoed back in responses, so a site the instance does not serve gets
// no session at all.
func TestServerApp_LoginRejectsUnknownSite(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Auth.Anonymous = true
		return o
	})
	port := app.Port

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	resp := getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/anonymous/login?user=blah123&aud=%s",
		port, url.QueryEscape("<b>other</b>")))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.NotEqual(t, http.StatusOK, resp.StatusCode, "login to a site not served must fail, %s", body)
	for _, c := range resp.Cookies() {
		assert.NotEqual(t, "JWT", c.Name, "no session cookie for a site not served")
	}

	// the configured site still signs in
	resp = getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/anonymous/login?user=blah123&aud=remark", port))
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

// TestServerApp_LoginEnabledSiteOnly asks every provider for a sign-in to a site that is not enabled, and every one
// except Twitter for a sign-in to the enabled site
func TestServerApp_LoginEnabledSiteOnly(t *testing.T) {
	smtpSrv := testserver.StartSMTP(t) // before the app, so it is closed after the app stops
	telegramAPI := newTelegramAPITestServer(t)
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.SMTP.Host, o.SMTP.Port = "127.0.0.1", smtpSrv.Port
		o.SMTP.Username, o.SMTP.Password = "", "" // the capture server offers no AUTH
		o.Auth.Anonymous, o.Auth.Telegram = true, true
		o.Telegram.Token, o.Telegram.Timeout, o.Telegram.APIURL = "stub-token", time.Second, telegramAPI.URL
		return o
	})
	client := http.Client{Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()

	type provider struct {
		query  string // the site goes to the end of it
		status int    // of a sign-in to the enabled site
	}
	own := map[string]provider{
		"anonymous": {"user=reader&aud=", http.StatusOK},
		"email":     {"user=reader&address=reader@example.org&site=", http.StatusOK},
		"telegram":  {"site=", http.StatusOK},
	}
	providers := app.restSrv.Authenticator.Providers()
	require.Len(t, providers, 12)
	for _, pr := range providers {
		t.Run(pr.Name(), func(t *testing.T) {
			p, ok := own[pr.Name()]
			if !ok {
				p = provider{"site=", http.StatusFound} // to the provider's own sign-in page
			}
			address := fmt.Sprintf("http://localhost:%d/auth/%s/login?%s", app.Port, pr.Name(), p.query)

			if pr.Name() != "twitter" { // the server asks Twitter for a token before the redirect
				resp := getRetryThrottled(t, &client, address+"remark")
				require.NoError(t, resp.Body.Close())
				assert.Equal(t, p.status, resp.StatusCode)
				assert.Equal(t, p.status == http.StatusFound, resp.Header.Get("Location") != "")
			}

			resp := getRetryThrottled(t, &client, address+"other")
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, http.StatusForbidden, resp.StatusCode)
			assert.JSONEq(t, `{"code":6,"details":"sign-in refused","error":"site is not enabled"}`, string(body))
			assert.Empty(t, resp.Cookies())
			if pr.Name() == "email" {
				assert.Len(t, smtpSrv.Messages(), 1, "a mail for the enabled site only")
			}
		})
	}
}

func TestServerApp_LoginKeepsPicture(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Auth.Anonymous = true
		return o
	})
	client := http.Client{Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()

	for path, status := range map[string]int{
		"github/login?site=remark":                 http.StatusFound,
		"anonymous/login?user=reader12&aud=remark": http.StatusOK,
	} {
		resp := getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/%s&noava=1", app.Port, path))
		require.NoError(t, resp.Body.Close())
		require.Equal(t, status, resp.StatusCode, path)
		tkn, claims := getAuthFromCookie(t, app, resp)
		require.NotEmpty(t, tkn, path)
		assert.False(t, claims.NoAva, path)
	}
}

func TestNewEmailSender_MasksRecipientInLog(t *testing.T) {
	var lines []string
	l := log.Func(func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })
	sndr := newEmailSender(sender.EmailParams{Host: "127.0.0.1", Port: 1, TimeOut: time.Second}, l)

	// the debug line is written before the connection is tried, so the send itself may fail
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.Error(t, sndr.SendContext(ctx, "user@example.com", "sign-in link"))

	require.NotEmpty(t, lines, "the sender logs the send")
	logged := strings.Join(lines, "\n")
	assert.NotContains(t, logged, "user@example.com", "the recipient's address stays out of the log")
	assert.Contains(t, logged, "message to ********", "the send is still logged, with the address masked")
}

func TestServerCommand_tokenAudiences(t *testing.T) {
	cmd := ServerCommand{Sites: []string{"remark", "other"}}
	cmd.Store.Type = "bolt"
	auds := cmd.tokenAudiences()
	require.NotNil(t, auds, "the bolt store knows its sites, so the audience is limited to them")
	got, err := auds.Get()
	require.NoError(t, err)
	assert.Equal(t, []string{"remark", "other"}, got)

	cmd.Sites[0] = "changed"
	got, err = auds.Get()
	require.NoError(t, err)
	assert.Equal(t, []string{"remark", "other"}, got, "the list is fixed when the authenticator is built")

	cmd.Store.Type = "rpc"
	assert.Nil(t, cmd.tokenAudiences(), "a remote store decides which sites exist, so any audience passes")
}

func TestServerCommand_servesAudience(t *testing.T) {
	cmd := ServerCommand{Sites: []string{"remark", "other"}}
	cmd.Store.Type = "bolt"
	assert.True(t, cmd.servesAudience([]string{"remark"}))
	assert.True(t, cmd.servesAudience([]string{"remark", "other"}))
	assert.False(t, cmd.servesAudience([]string{"Remark"}), "sites are compared exactly")
	assert.False(t, cmd.servesAudience([]string{"remark", "third"}), "every audience must be served")

	cmd.Store.Type = "rpc"
	assert.True(t, cmd.servesAudience([]string{"Remark"}), "a remote store decides which sites exist")
}

// TestServerApp_EmailLoginNeedsSender covers email login without a sender: its confirmation mail would
// fail on every send, so the provider is not offered
func TestServerApp_EmailLoginNeedsSender(t *testing.T) {
	hasEmail := func(app *serverApp) bool {
		for _, p := range app.restSrv.Authenticator.Providers() {
			if p.Name() == "email" {
				return true
			}
		}
		return false
	}
	app := startServerApp(t, nil)
	assert.True(t, hasEmail(app), "a sender is set in the shared setup")

	app = startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Auth.Email.From = " "
		return o
	})
	assert.False(t, hasEmail(app), "no email login without a sender")
}

func TestAuthRefreshCache_SetReplaces(t *testing.T) {
	c := newAuthRefreshCache()
	defer c.Close()

	c.Set("tkn", token.Claims{User: &token.User{ID: "first"}})
	c.Set("tkn", token.Claims{User: &token.User{ID: "second"}})
	got, ok := c.Get("tkn")
	require.True(t, ok)
	assert.Equal(t, "second", got.User.ID, "a later refresh of the same token replaces the cached one")
}
