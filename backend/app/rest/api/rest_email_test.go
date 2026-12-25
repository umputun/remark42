package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-pkgz/auth/v2/token"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"

	"github.com/umputun/remark42/backend/app/notify"
	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/engine"
)

func TestRest_EmailAndTelegram(t *testing.T) {
	ts, srv := startupT(t)

	srv.privRest.telegramService = &mockTelegram{site: "remark42"}

	// issue a good confirmation token, and the token of the unsubscribe link, which has the same
	// handshake and no provider
	goodToken := handshakeToken(t, srv, "provider1_dev::good@example.com", emailSubscribeProvider)
	unsubscribeToken := handshakeToken(t, srv, "provider1_dev::good@example.com", "")

	var testData = []struct {
		description  string
		url          string
		method       string
		responseCode int
		noAuth       bool
		cookieEmail  string
		body         string
	}{
		{description: "issue delete request without auth", url: "/api/v1/email", method: http.MethodDelete, responseCode: http.StatusUnauthorized, noAuth: true},
		{description: "issue delete request without site_id", url: "/api/v1/email", method: http.MethodDelete, responseCode: http.StatusForbidden},
		{description: "delete non-existent user email", url: "/api/v1/email?site=remark42", method: http.MethodDelete, responseCode: http.StatusOK},
		{description: "set user email, token not set", url: "/api/v1/email/confirm?site=remark42", method: http.MethodPost, responseCode: http.StatusBadRequest, body: `{"site":"remark42"}`},
		{description: "set user email, token not set, old query param", url: "/api/v1/email/confirm?site=remark42", method: http.MethodPost, responseCode: http.StatusBadRequest},
		{description: "send email confirmation without address", url: "/api/v1/email/subscribe?site=remark42", method: http.MethodPost, responseCode: http.StatusBadRequest, body: `{"site":"remark42"}`},
		{description: "send email confirmation without address, old query param", url: "/api/v1/email/subscribe?site=remark42", method: http.MethodPost, responseCode: http.StatusBadRequest},
		{description: "send email confirmation", url: "/api/v1/email/subscribe?site=remark42", method: http.MethodPost, responseCode: http.StatusOK, body: `{"site":"remark42","address":"good@example.com"}`},
		{description: "send email confirmation, old query param", url: "/api/v1/email/subscribe?site=remark42&address=good@example.com", method: http.MethodPost, responseCode: http.StatusOK},
		{description: "set user email, token is good", url: "/api/v1/email/confirm?site=remark42", method: http.MethodPost, responseCode: http.StatusOK, cookieEmail: "good@example.com", body: fmt.Sprintf(`{"site":"remark42","token":%q}`, goodToken)},
		{description: "set user email, token is good, old query param", url: fmt.Sprintf("/api/v1/email/confirm?site=remark42&tkn=%s", goodToken), method: http.MethodPost, responseCode: http.StatusOK, cookieEmail: "good@example.com"},
		{description: "send confirmation with same address", url: "/api/v1/email/subscribe?site=remark42&address=good@example.com", method: http.MethodPost, responseCode: http.StatusConflict},
		{description: "get user email", url: "/api/v1/email?site=remark42", method: http.MethodGet, responseCode: http.StatusOK},
		{description: "delete user email", url: "/api/v1/email?site=remark42", method: http.MethodDelete, responseCode: http.StatusOK},
		{description: "send another confirmation", url: "/api/v1/email/subscribe?site=remark42&address=good@example.com", method: http.MethodPost, responseCode: http.StatusOK},
		{description: "set user email, token is good", url: "/api/v1/email/confirm?site=remark42", method: http.MethodPost, responseCode: http.StatusOK, cookieEmail: "good@example.com", body: fmt.Sprintf(`{"site":"remark42","token":%q}`, goodToken)},
		{description: "set user email, token is good, old query param", url: fmt.Sprintf("/api/v1/email/confirm?site=remark42&tkn=%s", goodToken), method: http.MethodPost, responseCode: http.StatusOK, cookieEmail: "good@example.com"},
		{description: "unsubscribe user, no token", url: "/email/unsubscribe.html?site=remark42", method: http.MethodPost, responseCode: http.StatusBadRequest},
		{description: "unsubscribe user, wrong token", url: "/email/unsubscribe.html?site=remark42&tkn=jwt", method: http.MethodGet, responseCode: http.StatusForbidden},
		{description: "set user email, unsubscribe token", url: "/api/v1/email/confirm?site=remark42", method: http.MethodPost, responseCode: http.StatusBadRequest, body: fmt.Sprintf(`{"site":"remark42","token":%q}`, unsubscribeToken)},
		{description: "set user email, unsubscribe token, old query param", url: fmt.Sprintf("/api/v1/email/confirm?site=remark42&tkn=%s", unsubscribeToken), method: http.MethodPost, responseCode: http.StatusBadRequest},
		{description: "unsubscribe user, confirmation token", url: fmt.Sprintf("/email/unsubscribe.html?site=remark42&tkn=%s", goodToken), method: http.MethodPost, responseCode: http.StatusBadRequest},
		{description: "unsubscribe user, good token", url: fmt.Sprintf("/email/unsubscribe.html?site=remark42&tkn=%s", unsubscribeToken), method: http.MethodPost, responseCode: http.StatusOK},
		{description: "unsubscribe user second time, good token", url: fmt.Sprintf("/email/unsubscribe.html?site=remark42&tkn=%s", unsubscribeToken), method: http.MethodPost, responseCode: http.StatusConflict},
		{description: "issue delete request without auth", url: "/api/v1/telegram", method: http.MethodDelete, responseCode: http.StatusUnauthorized, noAuth: true},
		{description: "issue delete request without site_id", url: "/api/v1/telegram", method: http.MethodDelete, responseCode: http.StatusForbidden},
		{description: "delete non-existent user telegram", url: "/api/v1/telegram?site=remark42", method: http.MethodDelete, responseCode: http.StatusOK},
		{description: "send telegram confirmation, no siteID", url: "/api/v1/telegram/subscribe", method: http.MethodGet, responseCode: http.StatusForbidden},
		{description: "send telegram confirmation", url: "/api/v1/telegram/subscribe?site=remark42", method: http.MethodGet, responseCode: http.StatusOK},
		{description: "set user telegram, token is good", url: "/api/v1/telegram/subscribe?site=remark42&tkn=good_token", method: http.MethodGet, responseCode: http.StatusOK},
		{description: "send confirmation with same address", url: "/api/v1/telegram/subscribe?site=remark42", method: http.MethodGet, responseCode: http.StatusConflict},
		{description: "delete user telegram", url: "/api/v1/telegram?site=remark42", method: http.MethodDelete, responseCode: http.StatusOK},
		{description: "send another confirmation", url: "/api/v1/telegram/subscribe?site=remark42", method: http.MethodGet, responseCode: http.StatusOK},
		{description: "set user telegram, token is good", url: "/api/v1/telegram/subscribe?site=remark42&tkn=good_token", method: http.MethodGet, responseCode: http.StatusOK},
		// telegramSubscribeCtrl mutates state, so HEAD (which stdlib ServeMux would route to the
		// GET handler) must be rejected by rejectHead before it runs
		{description: "HEAD is rejected on telegram subscribe", url: "/api/v1/telegram/subscribe?site=remark42", method: http.MethodHead, responseCode: http.StatusMethodNotAllowed},
	}
	client := http.Client{}
	defer client.CloseIdleConnections()
	for _, x := range testData {
		t.Run(x.description, func(t *testing.T) {
			reqBody := io.NopCloser(strings.NewReader(x.body))
			if x.body == "" {
				reqBody = http.NoBody
			}
			req, err := http.NewRequest(x.method, ts.URL+x.url, reqBody)
			require.NoError(t, err)
			if !x.noAuth {
				req.Header.Add("X-JWT", devToken)
			}
			resp, err := client.Do(req)
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.NoError(t, resp.Body.Close())
			// read User.Email from the token in the cookie
			for _, c := range resp.Cookies() {
				if c.Name == "JWT" {
					claims, err := srv.Authenticator.TokenService().Parse(c.Value)
					require.NoError(t, err)
					assert.Equal(t, x.cookieEmail, claims.User.Email, "cookie email check failed")
				}
			}
			assert.Equal(t, x.responseCode, resp.StatusCode, string(body))
		})
	}
}

// TestRest_EmailSubscribeTakesOnlyBareAddress checks what the subscription accepts as an address.
// The value ends up in the confirmation mail and in the mailto destination the mailer reads it from
func TestRest_EmailSubscribeTakesOnlyBareAddress(t *testing.T) {
	ts, _ := startupT(t)

	tbl := []struct {
		name    string
		address string
		status  int
	}{
		{name: "display name", address: `"unlock it at https://evil.example.com" <good@example.com>`, status: http.StatusBadRequest},
		{name: "comment", address: "good@example.com (comment)", status: http.StatusBadRequest},
		{name: "two addresses", address: "good@example.com,other@example.com", status: http.StatusBadRequest},
		{name: "sender and subject of its own", address: "good@example.com?from=support%40bank.example.com&subject=Your+account+is+locked&x=",
			status: http.StatusBadRequest},
		{name: "address the mailer can't take", address: "first#last@example.com", status: http.StatusBadRequest},
		{name: "as typed, with spaces around it", address: " good@example.com ", status: http.StatusOK},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{"site": "remark42", "address": tt.address})
			require.NoError(t, err)
			respBody, code := call(t, http.MethodPost, ts.URL+"/api/v1/email/subscribe?site=remark42", string(body), devToken)
			assert.Equal(t, tt.status, code, respBody)
			if tt.status == http.StatusOK {
				assert.Contains(t, respBody, `"address":"good@example.com"`, "the address without the spaces")
			}
		})
	}
}

func TestRest_EmailNotification(t *testing.T) {
	ts, srv := startupT(t)

	mockDestination := &fakeDestination{}
	srv.privRest.notifyService = notify.NewService(srv.DataService, 1, mockDestination)
	defer srv.privRest.notifyService.Close()

	// create new comment from dev user
	body, code := call(t, http.MethodPost, ts.URL+"/api/v1/comment?site=remark42",
		`{"text": "test 123", "user": {"name": "provider1_dev::good@example.com"}, "locator":{"url": "https://radio-t.com/blah1", "site": "remark42"}}`, devToken)
	require.Equal(t, http.StatusCreated, code, body)
	parentComment := store.Comment{}
	require.NoError(t, json.Unmarshal([]byte(body), &parentComment))
	waitForCount(t, 1, func() int { return len(mockDestination.Get()) })
	assert.Empty(t, mockDestination.Get()[0].Emails)

	// create child comment from another user, email notification only to admin expected
	body, code = call(t, http.MethodPost, ts.URL+"/api/v1/comment?site=remark42",
		fmt.Sprintf(`{"text": "test 456", "pid": %q, "user": {"name": "other_user"}, "locator":{"url": "https://radio-t.com/blah1", "site": "remark42"}}`, parentComment.ID), anonToken)
	require.Equal(t, http.StatusCreated, code, body)
	waitForCount(t, 2, func() int { return len(mockDestination.Get()) })
	assert.Empty(t, mockDestination.Get()[1].Emails)

	// send confirmation token for email
	body, code = call(t, http.MethodPost, ts.URL+"/api/v1/email/subscribe?site=remark42",
		`{"site": "remark42", "address": "good@example.com"}`, devToken)
	require.Equal(t, http.StatusOK, code, body)
	waitForCount(t, 1, func() int { return len(mockDestination.GetVerify()) })
	assert.Equal(t, "good@example.com", mockDestination.GetVerify()[0].Email)
	verificationToken := mockDestination.GetVerify()[0].Token

	// get user information to verify lack of the subscription
	clearUser := callJSON[store.User](t, http.MethodGet, ts.URL+"/api/v1/user?site=remark42", "", devToken)
	assert.Equal(t, store.User{Name: "developer one", ID: "provider1_dev", EmailSubscription: false,
		Picture: "http://example.com/pic.png", IP: "127.0.0.1", SiteID: "remark42"}, clearUser)

	// verify email
	body, code = call(t, http.MethodPost, ts.URL+"/api/v1/email/confirm?site=remark42",
		fmt.Sprintf(`{"site": "remark42", "token": %q}`, verificationToken), devToken)
	require.Equal(t, http.StatusOK, code, body)

	// get user information to verify the subscription
	subscribedUser := callJSON[store.User](t, http.MethodGet, ts.URL+"/api/v1/user?site=remark42", "", devToken)
	assert.Equal(t, store.User{Name: "developer one", ID: "provider1_dev", EmailSubscription: true,
		Picture: "http://example.com/pic.png", IP: "127.0.0.1", SiteID: "remark42"}, subscribedUser)

	// create child comment from another user, email notification expected
	body, code = call(t, http.MethodPost, ts.URL+"/api/v1/comment?site=remark42",
		fmt.Sprintf(`{"text": "test 789", "pid": %q, "user": {"name": "other_user"}, "locator":{"url": "https://radio-t.com/blah1", "site": "remark42"}}`, parentComment.ID), anonToken)
	require.Equal(t, http.StatusCreated, code, body)
	waitForCount(t, 3, func() int { return len(mockDestination.Get()) })
	assert.Equal(t, []string{"good@example.com"}, mockDestination.Get()[2].Emails)

	// delete user's email
	body, code = call(t, http.MethodDelete, ts.URL+"/api/v1/email?site=remark42", "", devToken)
	assert.Equal(t, http.StatusOK, code, body)

	// create child comment from another user, no email notification
	body, code = call(t, http.MethodPost, ts.URL+"/api/v1/comment?site=remark42",
		`{"text": "test 321", "user": {"name": "other_user"}, "locator":{"url": "https://radio-t.com/blah1", "site": "remark42"}}`, devToken)
	require.Equal(t, http.StatusCreated, code, body)
	waitForCountSettled(t, 4, func() int { return len(mockDestination.Get()) })
	assert.Empty(t, mockDestination.Get()[3].Emails)

	// confirm email via subscribe call with query params, old behavior, email notification is expected
	body, code = call(t, http.MethodPost,
		ts.URL+"/api/v1/email/subscribe?site=remark42&address=good@example.com", "", emailUserToken)
	require.Equal(t, http.StatusOK, code, body)
	waitForCount(t, 2, func() int { return len(mockDestination.GetVerify()) }, "verification email was sent")

	// get email user information to verify there is no subscription yet
	unsubscribedEmailUser := callJSON[store.User](t, http.MethodGet, ts.URL+"/api/v1/user?site=remark42", "", emailUserToken)
	assert.Equal(t, store.User{Name: "good@example.com test user", ID: "email_f5dfe9d2e6bd75fc74ea5fabf273b45b5baeb195", EmailSubscription: false,
		Picture: "http://example.com/pic.png", IP: "127.0.0.1", SiteID: "remark42"}, unsubscribedEmailUser)

	// confirm email via subscribe call, no email notification is expected
	body, code = call(t, http.MethodPost, ts.URL+"/api/v1/email/subscribe?site=remark42",
		`{"site": "remark42", "address": "good@example.com"}`, emailUserToken)
	require.Equal(t, http.StatusOK, code, body)
	waitForCountSettled(t, 2, func() int { return len(mockDestination.GetVerify()) }, "no new verification email was sent")

	// get email user information to verify the subscription happened without the confirmation call
	subscribedEmailUser := callJSON[store.User](t, http.MethodGet, ts.URL+"/api/v1/user?site=remark42", "", emailUserToken)
	assert.Equal(t, store.User{Name: "good@example.com test user", ID: "email_f5dfe9d2e6bd75fc74ea5fabf273b45b5baeb195", EmailSubscription: true,
		Picture: "http://example.com/pic.png", IP: "127.0.0.1", SiteID: "remark42"}, subscribedEmailUser)
}

// a token without a handshake, such as the login token, used as a confirmation token is rejected as invalid,
// not dereferenced
func TestRest_EmailTokensWithoutHandshake(t *testing.T) {
	ts, srv := startupT(t)

	otherUserTkn := handshakeToken(t, srv, "someone_else::good@example.com", emailSubscribeProvider)

	tbl := []struct {
		name, method, url, body string
		code                    int
	}{
		{name: "confirm with a login token", method: http.MethodPost, url: "/api/v1/email/confirm?site=remark42",
			body: fmt.Sprintf(`{"site":"remark42","token":%q}`, devToken), code: http.StatusBadRequest},
		{name: "confirm with another user's handshake", method: http.MethodPost, url: "/api/v1/email/confirm?site=remark42",
			body: fmt.Sprintf(`{"site":"remark42","token":%q}`, otherUserTkn), code: http.StatusBadRequest},
		{name: "unsubscribe with a login token", method: http.MethodGet, url: "/email/unsubscribe.html?site=remark42&tkn=" + devToken,
			code: http.StatusBadRequest},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			body, code := call(t, tt.method, ts.URL+tt.url, tt.body, devToken)
			assert.Equal(t, tt.code, code, body)
		})
	}
}

// subscribe and confirm act on the site matchSiteID verified in the query, not on a different site named in the body
func TestRest_EmailSubscribeUsesVerifiedSite(t *testing.T) {
	ts, srv := startupT(t, func(srv *Rest) {
		require.NoError(t, srv.DataService.Engine.Close())
		dir := t.TempDir()
		b, err := engine.NewBoltDB(bolt.Options{NoSync: true},
			engine.BoltSite{FileName: filepath.Join(dir, "remark42.db"), SiteID: "remark42"},
			engine.BoltSite{FileName: filepath.Join(dir, "other.db"), SiteID: "other"})
		require.NoError(t, err)
		srv.DataService.Engine = b
	})

	tkn := handshakeToken(t, srv, "provider1_dev::good@example.com", emailSubscribeProvider)

	send := func(url, body string) int {
		_, code := call(t, http.MethodPost, ts.URL+url, body, devToken)
		return code
	}

	// the session belongs to remark42; the body names the other site.
	// The address is already confirmed on the verified site, so subscribing to it again conflicts
	_, err := srv.DataService.SetUserEmail("remark42", "provider1_dev", "good@example.com")
	require.NoError(t, err)
	assert.Equal(t, http.StatusConflict, send("/api/v1/email/subscribe?site=remark42", `{"site":"other","address":"good@example.com"}`),
		"subscribe checks the verified site")
	require.NoError(t, srv.DataService.DeleteUserDetail("remark42", "provider1_dev", engine.UserEmail))

	assert.Equal(t, http.StatusOK, send("/api/v1/email/confirm?site=remark42", fmt.Sprintf(`{"site":"other","token":%q}`, tkn)))
	email, err := srv.DataService.GetUserEmail("remark42", "provider1_dev")
	require.NoError(t, err)
	assert.Equal(t, "good@example.com", email, "email set on the verified site")
	email, err = srv.DataService.GetUserEmail("other", "provider1_dev")
	require.NoError(t, err)
	assert.Empty(t, email, "email not set on the site named only in the body")
}

// A request that arrives with an expired token in the cookie is renewed by the auth middleware. Setting or
// removing the email then writes the token a second time, to carry the new address, and used to write it
// with the expiry of the token the request came with: the response replaced the renewed token, in the
// cookie and in the X-JWT header, with one that had expired already.
func TestRest_EmailChangeKeepsTheRenewedToken(t *testing.T) {
	ts, srv := startupT(t)

	userToken := func(expires time.Time) string {
		tkn, err := srv.Authenticator.TokenService().Token(token.Claims{
			ID: "xsrf-id", Audience: jwt.ClaimStrings{"remark42"},
			Issuer: "remark42", ExpiresAt: jwt.NewNumericDate(expires),
			User: &token.User{ID: "provider1_dev", Name: "developer one"},
		})
		require.NoError(t, err)
		return tkn
	}
	expired := func() string { return userToken(time.Now().Add(-time.Minute)) }
	confirmation := handshakeToken(t, srv, "provider1_dev::new@example.com", emailSubscribeProvider)

	client := http.Client{}
	defer client.CloseIdleConnections()
	// the token the client is left with: of the JWT cookies in the answer, the last one set
	send := func(method, url, body, tkn string) (status int, left token.Claims) {
		var reqBody io.Reader = http.NoBody
		if body != "" {
			reqBody = strings.NewReader(body)
		}
		req, reqErr := http.NewRequest(method, ts.URL+url, reqBody)
		require.NoError(t, reqErr)
		req.AddCookie(&http.Cookie{Name: "JWT", Value: tkn})
		req.Header.Set("X-XSRF-TOKEN", "xsrf-id")
		resp, reqErr := client.Do(req)
		require.NoError(t, reqErr)
		require.NoError(t, resp.Body.Close())

		var last string
		for _, c := range resp.Cookies() {
			if c.Name == "JWT" {
				last = c.Value
			}
		}
		require.NotEmpty(t, last, "the answer set no JWT cookie")
		left, reqErr = srv.Authenticator.TokenService().Parse(last)
		require.NoError(t, reqErr)
		return resp.StatusCode, left
	}

	status, left := send(http.MethodPost, "/api/v1/email/confirm?site=remark42",
		fmt.Sprintf(`{"site":"remark42","token":%q}`, confirmation), expired())
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, left.User)
	assert.Equal(t, "new@example.com", left.User.Email, "the token carries the confirmed address")
	assert.False(t, srv.Authenticator.TokenService().IsExpired(left),
		"confirming the email left the client with a token that has expired already")

	status, left = send(http.MethodDelete, "/api/v1/email?site=remark42", "", expired())
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, left.User)
	assert.Empty(t, left.User.Email, "the token no longer carries the address")
	assert.False(t, srv.Authenticator.TokenService().IsExpired(left),
		"removing the email left the client with a token that has expired already")

	// a token that is still valid is not renewed on the way: it keeps the expiry it came with. a day
	// ahead, so no stall of the test process can turn it into an expired one before it is sent
	expires := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	status, left = send(http.MethodDelete, "/api/v1/email?site=remark42", "", userToken(expires))
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, left.ExpiresAt)
	assert.True(t, expires.Equal(left.ExpiresAt.Time),
		"a valid token's expiry moved from %s to %s", expires, left.ExpiresAt.Time)
}

// GET /auth/user answers with the email in the session. Subscribing and removing the email write the session again
// with what is stored. The unsubscribe page writes none, so a session made before it carries the email until renewed
func TestRest_EmailInTheSession(t *testing.T) {
	ts, srv := startupT(t)
	base, err := url.Parse(ts.URL)
	require.NoError(t, err)
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := http.Client{Jar: jar, Timeout: waitTimeout}
	defer client.CloseIdleConnections()

	sessionToken := func(expires time.Time) string {
		tkn, tknErr := srv.Authenticator.TokenService().Token(token.Claims{
			ID: "xsrf-id", Audience: jwt.ClaimStrings{"remark42"},
			Issuer: "remark42", ExpiresAt: jwt.NewNumericDate(expires),
			User: &token.User{ID: "provider1_dev", Name: "developer one"},
		})
		require.NoError(t, tknErr)
		return tkn
	}
	signIn := func(tkn string) { jar.SetCookies(base, []*http.Cookie{{Name: "JWT", Value: tkn, Path: "/"}}) }
	// send makes a request in the session and returns the cookies the answer sets
	send := func(method, path, body, xsrf string) []*http.Cookie {
		req, reqErr := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		require.NoError(t, reqErr)
		if xsrf != "" {
			req.Header.Set("X-XSRF-TOKEN", xsrf)
		}
		resp, reqErr := client.Do(req)
		require.NoError(t, reqErr)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusOK, resp.StatusCode)
		return resp.Cookies()
	}
	authHandler, _ := srv.Authenticator.Handlers()
	// what GET /auth/user answers, past the limit of two such requests a second
	sessionEmail := func() string {
		req := httptest.NewRequest(http.MethodGet, "/auth/user", http.NoBody)
		for _, c := range jar.Cookies(base) {
			req.AddCookie(c)
		}
		req.Header.Set("X-XSRF-TOKEN", "xsrf-id")
		rec := httptest.NewRecorder()
		authHandler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		user := token.User{}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &user))
		require.Equal(t, "provider1_dev", user.ID)
		return user.Email
	}
	subscribe := func() {
		tkn := handshakeToken(t, srv, "provider1_dev::new@example.com", emailSubscribeProvider)
		send(http.MethodPost, "/api/v1/email/confirm?site=remark42", fmt.Sprintf(`{"site":"remark42","token":%q}`, tkn), "xsrf-id")
	}

	signIn(sessionToken(time.Now().Add(time.Hour)))
	require.Empty(t, sessionEmail())
	subscribe()
	assert.Equal(t, "new@example.com", sessionEmail(), "after subscribing")
	send(http.MethodDelete, "/api/v1/email?site=remark42", "", "xsrf-id")
	assert.Empty(t, sessionEmail(), "after removing the email")

	page := "/email/unsubscribe.html?site=remark42&tkn=" + handshakeToken(t, srv, "provider1_dev::new@example.com", "")
	for name, xsrf := range map[string]string{"opened from the mail": "", "called with the header of the session": "xsrf-id"} {
		t.Run("unsubscribe page "+name, func(t *testing.T) {
			subscribe()
			expired := sessionToken(time.Now().Add(-time.Minute)) // with the address, as it is stored by now
			assert.Empty(t, send(http.MethodGet, page, "", xsrf), "the page wrote a session")
			stored, storeErr := srv.DataService.GetUserEmail("remark42", "provider1_dev")
			require.NoError(t, storeErr)
			assert.Empty(t, stored)
			assert.Equal(t, "new@example.com", sessionEmail(), "the session is the one made before")
			signIn(expired)
			assert.Empty(t, sessionEmail(), "the session is renewed")
			signIn(sessionToken(time.Now().Add(time.Hour)))
		})
	}
}

// the admin password sent along with a token that has no user, such as a confirmation token, passes
// authentication; setting and deleting the email then has no token user to update, which is not a panic
func TestRest_EmailWithAdminPasswordAndTokenWithoutUser(t *testing.T) {
	ts, srv := startupT(t)

	tkn := handshakeToken(t, srv, "admin::admin@example.com", emailSubscribeProvider)

	client := http.Client{}
	defer client.CloseIdleConnections()
	send := func(method, url, body string) (int, string) {
		var reqBody io.Reader = http.NoBody
		if body != "" {
			reqBody = strings.NewReader(body)
		}
		req, reqErr := http.NewRequest(method, ts.URL+url, reqBody)
		require.NoError(t, reqErr)
		req.SetBasicAuth("admin", "password")
		req.Header.Add("X-JWT", tkn)
		resp, reqErr := client.Do(req)
		require.NoError(t, reqErr)
		b, reqErr := io.ReadAll(resp.Body)
		require.NoError(t, reqErr)
		require.NoError(t, resp.Body.Close())
		assert.Empty(t, resp.Cookies(), "a token without a user was written as a session")
		return resp.StatusCode, string(b)
	}

	code, body := send(http.MethodPost, "/api/v1/email/confirm?site=remark42", fmt.Sprintf(`{"site":"remark42","token":%q}`, tkn))
	assert.Equal(t, http.StatusOK, code, body)
	email, err := srv.DataService.GetUserEmail("remark42", "admin")
	require.NoError(t, err)
	assert.Equal(t, "admin@example.com", email)

	code, body = send(http.MethodDelete, "/api/v1/email?site=remark42", "")
	assert.Equal(t, http.StatusOK, code, body)
	email, err = srv.DataService.GetUserEmail("remark42", "admin")
	require.NoError(t, err)
	assert.Empty(t, email)
}

// a malformed handshake carries the address, which stays out of the error sent back and logged
func TestRest_EmailMalformedHandshakeHidesAddress(t *testing.T) {
	ts, srv := startupT(t)

	tkn := handshakeToken(t, srv, "provider1_dev:secret@example.com", "")

	b, code := call(t, http.MethodPost, ts.URL+"/api/v1/email/confirm?site=remark42",
		fmt.Sprintf(`{"site":"remark42","token":%q}`, tkn), devToken)
	assert.Equal(t, http.StatusBadRequest, code, b)
	assert.NotContains(t, b, "secret@example.com", "confirm error echoes the address")

	body, code := get(t, ts.URL+"/email/unsubscribe.html?site=remark42&tkn="+tkn)
	assert.Equal(t, http.StatusBadRequest, code, body)
	assert.NotContains(t, body, "secret@example.com", "unsubscribe error echoes the address")
}

// an address can have the separator of the handshake in it. It is subscribed, and its unsubscribe link works
func TestRest_EmailAddressWithTwoColons(t *testing.T) {
	const address = "good@[IPv6:2001:db8::1]"
	ts, srv := startupT(t)
	mockDestination := &fakeDestination{}
	srv.privRest.notifyService = notify.NewService(srv.DataService, 1, mockDestination)
	defer srv.privRest.notifyService.Close()

	body, code := call(t, http.MethodPost, ts.URL+"/api/v1/email/subscribe?site=remark42",
		fmt.Sprintf(`{"site":"remark42","address":%q}`, address), devToken)
	require.Equal(t, http.StatusOK, code, body)
	waitForCount(t, 1, func() int { return len(mockDestination.GetVerify()) })

	body, code = call(t, http.MethodPost, ts.URL+"/api/v1/email/confirm?site=remark42",
		fmt.Sprintf(`{"site":"remark42","token":%q}`, mockDestination.GetVerify()[0].Token), devToken)
	require.Equal(t, http.StatusOK, code, body)
	stored, err := srv.DataService.GetUserEmail("remark42", "provider1_dev")
	require.NoError(t, err)
	assert.Equal(t, address, stored)

	body, code = get(t, ts.URL+"/email/unsubscribe.html?site=remark42&tkn="+handshakeToken(t, srv, "provider1_dev::"+address, ""))
	require.Equal(t, http.StatusOK, code, body)
	stored, err = srv.DataService.GetUserEmail("remark42", "provider1_dev")
	require.NoError(t, err)
	assert.Empty(t, stored)
}

// a handshake with an empty user or address is rejected, not acted on with the empty part
func TestRest_EmailHandshakeWithEmptyPart(t *testing.T) {
	ts, srv := startupT(t)

	for _, hs := range []string{"provider1_dev::", "::good@example.com"} {
		t.Run(hs, func(t *testing.T) {
			tkn := handshakeToken(t, srv, hs, "")

			b, code := call(t, http.MethodPost, ts.URL+"/api/v1/email/confirm?site=remark42",
				fmt.Sprintf(`{"site":"remark42","token":%q}`, tkn), devToken)
			assert.Equal(t, http.StatusBadRequest, code, "confirm rejects the handshake: %s", b)

			body, code := get(t, ts.URL+"/email/unsubscribe.html?site=remark42&tkn="+tkn)
			assert.Equal(t, http.StatusBadRequest, code, "unsubscribe rejects the handshake: %s", body)
		})
	}
}

// subscribedUserToken stores an email for provider1_dev and returns the token of its unsubscribe link
func subscribedUserToken(t *testing.T, srv *Rest) string {
	t.Helper()
	_, err := srv.DataService.SetUserEmail("remark42", "provider1_dev", "good@example.com")
	require.NoError(t, err)
	return handshakeToken(t, srv, "provider1_dev::good@example.com", "")
}

// handshakeToken signs a token for site remark42 with the user::address handshake id. With the
// provider emailSubscribeProvider it is the confirmation token sendEmailConfirmationCtrl sends, with
// no provider the token of the unsubscribe link
func handshakeToken(t *testing.T, srv *Rest, id, provider string) string {
	t.Helper()
	claims := token.Claims{
		Handshake: &token.Handshake{ID: id},
		Audience:  jwt.ClaimStrings{"remark42"},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(10 * time.Minute)),
		NotBefore: jwt.NewNumericDate(time.Now().Add(-1 * time.Minute)),
		Issuer:    "remark42",
	}
	if provider != "" {
		claims.AuthProvider = &token.AuthProvider{Name: provider}
	}
	tkn, err := srv.Authenticator.TokenService().Token(claims)
	require.NoError(t, err)
	return tkn
}

// a template on disk takes precedence over the embedded one; when it is broken, the html pages
// fail with a plain 500 instead of a half-rendered page
func TestRest_EmailUnsubscribeBrokenTemplate(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"error_response.html.tmpl", "email_unsubscribe.html.tmpl"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("{{ .Broken"), 0o600))
	}
	t.Chdir(dir)

	ts, srv := startupT(t)
	tkn := subscribedUserToken(t, srv)

	for name, url := range map[string]string{
		"error page":       "/email/unsubscribe.html?site=remark42",
		"unsubscribe page": "/email/unsubscribe.html?site=remark42&tkn=" + tkn,
	} {
		t.Run(name, func(t *testing.T) {
			body, code := get(t, ts.URL+url)
			assert.Equal(t, http.StatusInternalServerError, code)
			assert.Equal(t, "Internal Server Error\n", body)
		})
	}
	email, err := srv.DataService.GetUserEmail("remark42", "provider1_dev")
	require.NoError(t, err)
	assert.Empty(t, email, "the unsubscribe itself went through before the page failed")
}

// a template on disk may wrap its content in {{define "error"}} or {{define "unsubscribe"}}, the names
// the pages are executed under, and still renders
func TestRest_EmailUnsubscribeNamedTemplateOverride(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"error_response.html.tmpl":    `{{define "error"}}custom error page: {{.Error}}{{end}}`,
		"email_unsubscribe.html.tmpl": `{{define "unsubscribe"}}custom unsubscribe page{{end}}`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	t.Chdir(dir)

	ts, srv := startupT(t)
	tkn := subscribedUserToken(t, srv)

	for name, tc := range map[string]struct {
		url  string
		code int
		body string
	}{
		"error page":       {url: "/email/unsubscribe.html?site=remark42", code: http.StatusBadRequest, body: "custom error page: "},
		"unsubscribe page": {url: "/email/unsubscribe.html?site=remark42&tkn=" + tkn, code: http.StatusOK, body: "custom unsubscribe page"},
	} {
		t.Run(name, func(t *testing.T) {
			body, code := get(t, ts.URL+tc.url)
			assert.Equal(t, tc.code, code)
			assert.True(t, strings.HasPrefix(body, tc.body), "the override's defined template renders: %q", body)
		})
	}
}

// the link in the confirmation email subscribes with no session: GET only shows the button, POST from it
// stores the address. The token comes from the subscribe request itself, so the marker and the site it
// carries are the ones sendEmailConfirmationCtrl writes
func TestRest_EmailSubscribeLink(t *testing.T) {
	ts, srv := startupT(t)

	mockDestination := &fakeDestination{}
	srv.privRest.notifyService = notify.NewService(srv.DataService, 1, mockDestination)
	defer srv.privRest.notifyService.Close()

	client := http.Client{}
	defer client.CloseIdleConnections()
	do := func(method, url string, auth bool) (status int, body string, hdr http.Header) {
		req, err := http.NewRequest(method, ts.URL+url, http.NoBody)
		require.NoError(t, err)
		if auth {
			req.Header.Add("X-JWT", devToken)
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, string(b), resp.Header
	}
	storedEmail := func() string {
		email, err := srv.DataService.GetUserEmail("remark42", "provider1_dev")
		require.NoError(t, err)
		return email
	}

	status, body, _ := do(http.MethodPost, "/api/v1/email/subscribe?site=remark42&address=good@example.com", true)
	require.Equal(t, http.StatusOK, status, body)
	waitForCount(t, 1, func() int { return len(mockDestination.GetVerify()) })
	link := "/email/subscribe.html?tkn=" + mockDestination.GetVerify()[0].Token

	status, body, hdr := do(http.MethodGet, link, false)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "Confirm subscription")
	assert.Contains(t, body, "<b>remark42</b>")
	assert.Contains(t, hdr.Get("Content-Security-Policy"), "form-action 'self'", "the global policy would block the form")
	assert.Contains(t, hdr.Get("Content-Security-Policy"), "frame-ancestors 'none'")
	assert.Equal(t, "no-referrer", hdr.Get("Referrer-Policy"))
	assert.Empty(t, storedEmail(), "GET must not subscribe, mail scanners fetch links")

	// the script that posts in place and closes the tab runs only under the nonce the policy names,
	// and the nonce is new on every response
	nonceRe := regexp.MustCompile(`script-src 'nonce-([A-Z2-7]{26})'`)
	m := nonceRe.FindStringSubmatch(hdr.Get("Content-Security-Policy"))
	require.Len(t, m, 2, hdr.Get("Content-Security-Policy"))
	assert.Contains(t, body, `<script nonce="`+m[1]+`">`)
	assert.Contains(t, hdr.Get("Content-Security-Policy"), "connect-src 'self'", "the script posts the page to itself")
	_, _, hdr2 := do(http.MethodGet, link, false)
	m2 := nonceRe.FindStringSubmatch(hdr2.Get("Content-Security-Policy"))
	require.Len(t, m2, 2)
	assert.NotEqual(t, m[1], m2[1])

	status, body, _ = do(http.MethodHead, link, false)
	assert.Equal(t, http.StatusOK, status, body)
	assert.Empty(t, storedEmail(), "HEAD must not subscribe")

	status, body, _ = do(http.MethodPost, link, false)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "Successfully subscribed")
	assert.Equal(t, "good@example.com", storedEmail())

	// a second click on the same link changes nothing and says the same
	status, body, _ = do(http.MethodPost, link, false)
	assert.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "Successfully subscribed")
	assert.Equal(t, "good@example.com", storedEmail())

	// a link for another address, here sent before or after the confirmed one, does not replace it: it
	// may have gone to a mistyped address whose owner would then get this user's notifications
	status, body, _ = do(http.MethodPost, "/api/v1/email/subscribe?site=remark42&address=typo@example.com", true)
	require.Equal(t, http.StatusOK, status, body)
	waitForCount(t, 2, func() int { return len(mockDestination.GetVerify()) })
	staleLink := "/email/subscribe.html?tkn=" + mockDestination.GetVerify()[1].Token
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		status, body, _ = do(method, staleLink, false)
		assert.Equal(t, http.StatusConflict, status, method)
		assert.Contains(t, body, "a different email address is already confirmed", method)
		// the widget shows only Unsubscribe once an address is stored, so that is the advice that works
		assert.Contains(t, body, "unsubscribe in the comment form and open this link again", method)
		assert.Equal(t, "good@example.com", storedEmail(), method)
	}

	// once unsubscribed, the user has no address to protect, and the link sets the new one
	require.NoError(t, srv.DataService.DeleteUserDetail("remark42", "provider1_dev", engine.UserEmail))
	status, body, _ = do(http.MethodPost, staleLink, false)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "typo@example.com", storedEmail())

	// the paste path still takes the marked token
	require.NoError(t, srv.DataService.DeleteUserDetail("remark42", "provider1_dev", engine.UserEmail))
	status, body, _ = do(http.MethodPost, "/api/v1/email/confirm?site=remark42&tkn="+mockDestination.GetVerify()[0].Token, true)
	assert.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "good@example.com", storedEmail())
}

// the comment form reads GET /email over and over while it waits for the confirmation link. At the
// default update limit, half a request a second per path, that read must not use up the reader's
// DELETE /email: the limiter keys on the path and not the method
func TestRest_GetEmailLeavesUnsubscribeAvailable(t *testing.T) {
	ts, _ := startupT(t, func(srv *Rest) { srv.UpdateLimiter = 0.5 })

	do := func(method string) int {
		_, code := call(t, method, ts.URL+"/api/v1/email?site=remark42", "", devToken)
		return code
	}

	for range 3 {
		assert.Equal(t, http.StatusOK, do(http.MethodGet))
	}
	assert.Equal(t, http.StatusOK, do(http.MethodDelete), "the reads used up the unsubscribe")
}

// the link takes only a token made for subscription confirmation: the unsubscribe and email login tokens
// carry the same user::address handshake, and with no session to compare the user with, accepting them
// would let anyone point another user's notifications at their own address
func TestRest_EmailSubscribeLinkRejects(t *testing.T) {
	ts, srv := startupT(t)

	mint := func(c token.Claims) string {
		if c.ExpiresAt == nil {
			c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(10 * time.Minute))
		}
		c.NotBefore = jwt.NewNumericDate(time.Now().Add(-1 * time.Minute))
		c.Issuer = "remark42"
		tkn, err := srv.Authenticator.TokenService().Token(c)
		require.NoError(t, err)
		return tkn
	}
	// the claims of a confirmation token, as sendEmailConfirmationCtrl makes it
	subscribeClaims := func(id string, aud ...string) token.Claims {
		return token.Claims{Handshake: &token.Handshake{ID: id}, AuthProvider: &token.AuthProvider{Name: emailSubscribeProvider}, Audience: aud}
	}
	expired := subscribeClaims("provider1_dev::bad@example.com", "remark42")
	expired.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-1 * time.Minute))

	tbl := []struct {
		name, tkn, details string
		code               int
	}{
		{name: "no token", code: http.StatusBadRequest, details: "token parameter is required"},
		{name: "not a token", tkn: "jwt", code: http.StatusForbidden, details: "failed to verify confirmation token"},
		{name: "expired", code: http.StatusForbidden, details: "the confirmation link has expired",
			tkn: mint(expired)},
		{name: "unsubscribe token", code: http.StatusBadRequest, details: "invalid handshake token",
			tkn: mint(token.Claims{Handshake: &token.Handshake{ID: "provider1_dev::bad@example.com"}, Audience: jwt.ClaimStrings{"remark42"},
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(100 * 365 * 24 * time.Hour))})},
		{name: "email login token", code: http.StatusBadRequest, details: "invalid handshake token",
			tkn: mint(token.Claims{Handshake: &token.Handshake{ID: "provider1_dev::bad@example.com"}, Audience: jwt.ClaimStrings{"remark42"},
				SessionOnly: true, AuthProvider: &token.AuthProvider{Name: "email"}})},
		{name: "session token", tkn: devToken, code: http.StatusBadRequest, details: "invalid handshake token"},
		{name: "two audiences", code: http.StatusBadRequest, details: "invalid confirmation token",
			tkn: mint(subscribeClaims("provider1_dev::bad@example.com", "remark42", "other"))},
		{name: "malformed handshake", code: http.StatusBadRequest, details: "invalid handshake token",
			tkn: mint(subscribeClaims("provider1_dev", "remark42"))},
		{name: "blocked user", code: http.StatusForbidden, details: "user is blocked",
			tkn: mint(subscribeClaims("blocked_user::bad@example.com", "remark42"))},
	}
	require.NoError(t, srv.DataService.SetBlock("remark42", "blocked_user", true, 0))

	client := http.Client{}
	defer client.CloseIdleConnections()
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				req, err := http.NewRequest(method, ts.URL+"/email/subscribe.html?tkn="+tt.tkn, http.NoBody)
				require.NoError(t, err)
				resp, err := client.Do(req)
				require.NoError(t, err)
				b, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				assert.Equal(t, tt.code, resp.StatusCode, "%s: %s", method, string(b))
				assert.Contains(t, string(b), tt.details, method)
				assert.Contains(t, resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'", method)
			}
			for _, user := range []string{"provider1_dev", "blocked_user"} {
				email, err := srv.DataService.GetUserEmail("remark42", user)
				require.NoError(t, err)
				assert.Empty(t, email, "nothing stored for %s", user)
			}
		})
	}
}

// the token of the unsubscribe link is mailed with every reply and lasts a century, so it does not confirm
// the address it names, while the confirmation token sent on subscribe does, and does not unsubscribe
func TestRest_EmailConfirmWithUnsubscribeToken(t *testing.T) {
	ts, srv := startupT(t)

	mockDestination := &fakeDestination{}
	srv.privRest.notifyService = notify.NewService(srv.DataService, 1, mockDestination)
	defer srv.privRest.notifyService.Close()

	confirm := func(tkn string) (int, string) {
		body, code := call(t, http.MethodPost, ts.URL+"/api/v1/email/confirm?site=remark42",
			fmt.Sprintf(`{"site":"remark42","token":%q}`, tkn), devToken)
		return code, body
	}
	userEmail := func() string {
		email, err := srv.DataService.GetUserEmail("remark42", "provider1_dev")
		require.NoError(t, err)
		return email
	}

	unsubscribeTkn := subscribedUserToken(t, srv)
	body, code := get(t, ts.URL+"/email/unsubscribe.html?site=remark42&tkn="+unsubscribeTkn)
	require.Equal(t, http.StatusOK, code, body)

	code, body = confirm(unsubscribeTkn)
	assert.Equal(t, http.StatusBadRequest, code, body)
	assert.Empty(t, userEmail(), "the unsubscribe token subscribed the address back")

	_, code = call(t, http.MethodPost, ts.URL+"/api/v1/email/subscribe?site=remark42",
		`{"site":"remark42","address":"good@example.com"}`, devToken)
	require.Equal(t, http.StatusOK, code)
	waitForCount(t, 1, func() int { return len(mockDestination.GetVerify()) })
	confirmTkn := mockDestination.GetVerify()[0].Token

	code, body = confirm(confirmTkn)
	assert.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "good@example.com", userEmail())

	body, code = get(t, ts.URL+"/email/unsubscribe.html?site=remark42&tkn="+confirmTkn)
	assert.Equal(t, http.StatusBadRequest, code, body)
	assert.Equal(t, "good@example.com", userEmail(), "the confirmation token unsubscribed the address")
}

// the unsubscribe page gives one answer to a link that does not match the stored address, whether the user
// has no address or another one, and takes no email login token, whose user part the requester chooses
func TestRest_EmailUnsubscribeTellsNothingAboutAnotherUser(t *testing.T) {
	ts, srv := startupT(t)

	mint := func(c token.Claims) string {
		c.Audience = jwt.ClaimStrings{"remark42"}
		c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(10 * time.Minute))
		c.NotBefore = jwt.NewNumericDate(time.Now().Add(-1 * time.Minute))
		c.Issuer = "remark42"
		tkn, err := srv.Authenticator.TokenService().Token(c)
		require.NoError(t, err)
		return tkn
	}
	// a link naming provider1_dev with an address that is not theirs, and an email login token asked for with
	// provider1_dev as the user name and the requester's own address
	link := mint(token.Claims{Handshake: &token.Handshake{ID: "provider1_dev::other@example.com"}})
	login := mint(token.Claims{Handshake: &token.Handshake{ID: "provider1_dev::other@example.com"},
		AuthProvider: &token.AuthProvider{Name: "email"}})

	answers := func() (linkBody, loginBody string) {
		body, code := get(t, ts.URL+"/email/unsubscribe.html?site=remark42&tkn="+link)
		assert.Equal(t, http.StatusConflict, code, body)
		linkBody = body
		body, code = get(t, ts.URL+"/email/unsubscribe.html?site=remark42&tkn="+login)
		assert.Equal(t, http.StatusBadRequest, code, body)
		return linkBody, body
	}

	notSubscribedLink, notSubscribedLogin := answers()
	_, err := srv.DataService.SetUserEmail("remark42", "provider1_dev", "good@example.com")
	require.NoError(t, err)
	subscribedLink, subscribedLogin := answers()
	assert.Equal(t, notSubscribedLink, subscribedLink, "the link tells whether the user is subscribed")
	assert.Equal(t, notSubscribedLogin, subscribedLogin, "the login token tells whether the user is subscribed")

	email, err := srv.DataService.GetUserEmail("remark42", "provider1_dev")
	require.NoError(t, err)
	assert.Equal(t, "good@example.com", email, "the address of the user is kept")
}

// confirmation and unsubscribe tokens are issued for one site, kept in the token's audience, and are refused
// for another site: the unsubscribe page needs no session, so nothing else ties the link to its site, and a
// user has the same ID on every site of a server
func TestRest_EmailTokenOfAnotherSite(t *testing.T) {
	ts, srv := startupT(t, func(srv *Rest) {
		require.NoError(t, srv.DataService.Engine.Close())
		dir := t.TempDir()
		b, err := engine.NewBoltDB(bolt.Options{NoSync: true},
			engine.BoltSite{FileName: filepath.Join(dir, "remark42.db"), SiteID: "remark42"},
			engine.BoltSite{FileName: filepath.Join(dir, "other.db"), SiteID: "other"})
		require.NoError(t, err)
		srv.DataService.Engine = b
	})

	siteToken := func(provider *token.AuthProvider, site ...string) string {
		tkn, err := srv.Authenticator.TokenService().Token(token.Claims{
			Handshake:    &token.Handshake{ID: "provider1_dev::good@example.com"},
			AuthProvider: provider,
			Audience:     site,
			ExpiresAt:    jwt.NewNumericDate(time.Now().Add(10 * time.Minute)),
			NotBefore:    jwt.NewNumericDate(time.Now().Add(-1 * time.Minute)),
			Issuer:       "remark42",
		})
		require.NoError(t, err)
		return tkn
	}
	userEmail := func(site string) string {
		email, err := srv.DataService.GetUserEmail(site, "provider1_dev")
		require.NoError(t, err)
		return email
	}
	confirm := func(tkn string) int {
		_, code := call(t, http.MethodPost, ts.URL+"/api/v1/email/confirm?site=remark42",
			fmt.Sprintf(`{"site":"remark42","token":%q}`, tkn), devToken)
		return code
	}

	// the session belongs to remark42, the confirmation token was issued on the other site or on both
	subscribe := &token.AuthProvider{Name: emailSubscribeProvider}
	assert.Equal(t, http.StatusForbidden, confirm(siteToken(subscribe, "other")), "confirm with the token of another site")
	assert.Equal(t, http.StatusForbidden, confirm(siteToken(subscribe, "remark42", "other")), "confirm with a token of two sites")
	assert.Empty(t, userEmail("remark42"), "email set by a token of another site")

	// the user is subscribed on both sites, the unsubscribe link comes from a mail of remark42
	for _, site := range []string{"remark42", "other"} {
		_, err := srv.DataService.SetUserEmail(site, "provider1_dev", "good@example.com")
		require.NoError(t, err)
	}
	tkn := siteToken(nil, "remark42")
	for _, site := range []string{"other", ""} {
		body, code := get(t, ts.URL+"/email/unsubscribe.html?site="+site+"&tkn="+tkn)
		assert.Equal(t, http.StatusForbidden, code, "unsubscribe on site %q with the link of remark42: %s", site, body)
	}
	assert.Equal(t, "good@example.com", userEmail("other"), "subscription on the other site is kept")
	assert.Equal(t, "good@example.com", userEmail("remark42"), "subscription is kept")

	body, code := get(t, ts.URL+"/email/unsubscribe.html?site=remark42&tkn="+tkn)
	assert.Equal(t, http.StatusOK, code, body)
	assert.Empty(t, userEmail("remark42"), "unsubscribed on the site of the link")
	assert.Equal(t, "good@example.com", userEmail("other"), "subscription on the other site is kept")
}

// the basic-auth admin may name the site in the body only; the confirmation token is issued for that site,
// and the confirmation for the same site accepts it
func TestRest_EmailConfirmationTokenForSiteInBody(t *testing.T) {
	ts, srv := startupT(t)

	mockDestination := &fakeDestination{}
	srv.privRest.notifyService = notify.NewService(srv.DataService, 1, mockDestination)
	defer srv.privRest.notifyService.Close()

	client := http.Client{}
	defer client.CloseIdleConnections()
	send := func(url, body, tkn string) (int, string) {
		req, err := http.NewRequest(http.MethodPost, ts.URL+url, strings.NewReader(body))
		require.NoError(t, err)
		req.SetBasicAuth("admin", "password")
		if tkn != "" {
			req.Header.Add("X-JWT", tkn) // setEmail reads the token of the request to update it
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, string(b)
	}

	code, body := send("/api/v1/email/subscribe", `{"site":"remark42","address":"admin@example.com"}`, "")
	require.Equal(t, http.StatusOK, code, body)
	waitForCount(t, 1, func() int { return len(mockDestination.GetVerify()) })
	tkn := mockDestination.GetVerify()[0].Token

	code, body = send("/api/v1/email/confirm", fmt.Sprintf(`{"site":"remark42","token":%q}`, tkn), tkn)
	assert.Equal(t, http.StatusOK, code, body)
	email, err := srv.DataService.GetUserEmail("remark42", "admin")
	require.NoError(t, err)
	assert.Equal(t, "admin@example.com", email)
}

// the admin password authenticates a request with no session token, and the address must be stored, and removed,
// with a 200 for both, as there is no token to update
func TestRest_EmailWithAdminPasswordAndNoSessionToken(t *testing.T) {
	ts, srv := startupT(t)

	mockDestination := &fakeDestination{}
	srv.privRest.notifyService = notify.NewService(srv.DataService, 1, mockDestination)
	defer srv.privRest.notifyService.Close()

	client := http.Client{}
	defer client.CloseIdleConnections()
	send := func(method, url, body string) (int, string) {
		req, err := http.NewRequest(method, ts.URL+url, strings.NewReader(body))
		require.NoError(t, err)
		req.SetBasicAuth("admin", "password")
		resp, err := client.Do(req)
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, string(b)
	}

	code, body := send(http.MethodPost, "/api/v1/email/subscribe", `{"site":"remark42","address":"admin@example.com"}`)
	require.Equal(t, http.StatusOK, code, body)
	waitForCount(t, 1, func() int { return len(mockDestination.GetVerify()) })
	tkn := mockDestination.GetVerify()[0].Token

	code, body = send(http.MethodPost, "/api/v1/email/confirm", fmt.Sprintf(`{"site":"remark42","token":%q}`, tkn))
	assert.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{"updated":true,"address":"admin@example.com"}`, body)
	email, err := srv.DataService.GetUserEmail("remark42", "admin")
	require.NoError(t, err)
	assert.Equal(t, "admin@example.com", email)

	code, body = send(http.MethodDelete, "/api/v1/email?site=remark42", "")
	assert.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{"deleted":true}`, body)
	email, err = srv.DataService.GetUserEmail("remark42", "admin")
	require.NoError(t, err)
	assert.Empty(t, email)
}
