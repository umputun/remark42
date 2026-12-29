package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-pkgz/auth/v2/token"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
)

// TestPartitionedAuthCookies covers the middleware on its own: an expiry of one of the named
// cookies gains its partitioned form, whoever asks, and nothing else changes
func TestPartitionedAuthCookies(t *testing.T) {
	const (
		jwtLine      = "JWT=tkn; Path=/; Max-Age=720000; HttpOnly; Secure; SameSite=Lax"
		otherLine    = "other=v; Path=/"
		expiredLine  = "JWT=; Path=/; Expires=Thu, 01 Jan 1970 00:00:00 GMT; Max-Age=0; HttpOnly"
		expiredCopy  = "JWT=; Path=/; Expires=Thu, 01 Jan 1970 00:00:00 GMT; Max-Age=0; HttpOnly; Secure; SameSite=None; Partitioned"
		partitionedL = "JWT=; Path=/; Max-Age=0; HttpOnly; Secure; SameSite=None; Partitioned"
	)
	signIn := func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "JWT", Value: "tkn", Path: "/", MaxAge: 720000, HttpOnly: true,
			Secure: true, SameSite: http.SameSiteLaxMode})
		http.SetCookie(w, &http.Cookie{Name: "other", Value: "v", Path: "/"})
	}
	expire := func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "JWT", Path: "/", MaxAge: -1, Expires: time.Unix(0, 0), HttpOnly: true})
	}

	tbl := []struct {
		name    string
		header  string
		handler http.HandlerFunc
		want    []string
	}{
		{name: "a sign-in is left alone, framed", header: "1",
			handler: func(w http.ResponseWriter, r *http.Request) { signIn(w, r); w.WriteHeader(http.StatusOK) },
			want:    []string{jwtLine, otherLine}},
		{name: "an expiry written with a body", header: "",
			handler: func(w http.ResponseWriter, r *http.Request) { expire(w, r); _, _ = w.Write([]byte("ok")) },
			// the copy goes before the original, so a browser that reads both lines as one cookie
			// keeps the original
			want: []string{expiredCopy, expiredLine}},
		{name: "an expiry and a flush before anything is written", header: "1",
			handler: func(w http.ResponseWriter, r *http.Request) {
				expire(w, r)
				assert.NoError(t, http.NewResponseController(w).Flush())
			},
			want: []string{expiredCopy, expiredLine}},
		{name: "a cookie that is partitioned already is left alone", header: "",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				http.SetCookie(w, &http.Cookie{Name: "JWT", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true,
					SameSite: http.SameSiteNoneMode, Partitioned: true})
				w.WriteHeader(http.StatusOK)
			},
			want: []string{partitionedL}},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
			if tt.header != "" {
				req.Header.Set(partitionedCookieHeader, tt.header)
			}
			rec := httptest.NewRecorder()
			partitionedAuthCookies("JWT", "XSRF-TOKEN")(tt.handler).ServeHTTP(rec, req)
			assert.Equal(t, tt.want, rec.Result().Header.Values("Set-Cookie"))
		})
	}
}

// TestHeaderHook covers the hook on its own: before runs once, ahead of the headers, with the status
// they go out with, whichever of WriteHeader, Write and Flush comes first
func TestHeaderHook(t *testing.T) {
	flush := func(w http.ResponseWriter) { assert.NoError(t, http.NewResponseController(w).Flush()) }
	tbl := []struct {
		name   string
		write  func(w http.ResponseWriter)
		status int
	}{
		{name: "WriteHeader first", status: http.StatusFound, write: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusFound)
			_, _ = w.Write([]byte("body"))
			flush(w)
		}},
		{name: "Write first", status: http.StatusOK, write: func(w http.ResponseWriter) {
			_, _ = w.Write([]byte("body"))
			w.WriteHeader(http.StatusFound)
			flush(w)
		}},
		{name: "Flush first", status: http.StatusOK, write: func(w http.ResponseWriter) {
			flush(w)
			_, _ = w.Write([]byte("body"))
			flush(w)
		}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			var codes []int
			hook := &headerHook{ResponseWriter: rec, before: func(code int) {
				codes = append(codes, code)
				rec.Header().Set("X-Before", strconv.Itoa(code))
			}}
			tt.write(hook)
			assert.Equal(t, []int{tt.status}, codes, "before runs once, with the status")
			assert.Equal(t, tt.status, rec.Code)
			assert.Equal(t, strconv.Itoa(tt.status), rec.Result().Header.Get("X-Before"), "before runs ahead of the headers")
			assert.True(t, rec.Flushed, "flush reaches the writer below")
		})
	}

	t.Run("response controller reaches the writer below", func(t *testing.T) {
		dw := &deadlineWriter{ResponseWriter: httptest.NewRecorder()}
		hook := &headerHook{ResponseWriter: dw, before: func(int) {}}
		require.NoError(t, http.NewResponseController(hook).SetWriteDeadline(time.Now().Add(time.Minute)))
		assert.True(t, dw.set)
	})
}

// deadlineWriter is a response writer that supports a write deadline
type deadlineWriter struct {
	http.ResponseWriter
	set bool
}

func (d *deadlineWriter) SetWriteDeadline(time.Time) error {
	d.set = true
	return nil
}

// TestRest_ThirdPartyFrameCookies drives the real routes, since the cookies are only worth anything
// where the auth library writes them: at sign-in, when the auth middleware renews an expired token
// on an api route, and at sign-out. A widget framed by another host is given the embedded pair, in
// either header mode, and keeps to it; nobody else's response gains anything but expiries.
func TestRest_ThirdPartyFrameCookies(t *testing.T) {
	type response struct {
		status int
		header http.Header
	}
	headerMode := func(srv *Rest) {
		srv.SendJWTHeader = true
		srv.Authenticator.TokenService().SendJWTHeader = true
	}
	lines := func(resp response, name string) (res []string) {
		for _, line := range resp.header.Values("Set-Cookie") {
			if strings.HasPrefix(line, name+"=") {
				res = append(res, line)
			}
		}
		return res
	}
	get := func(t *testing.T, url string, headers map[string]string) response {
		req, err := http.NewRequest(http.MethodGet, url, http.NoBody)
		require.NoError(t, err)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return response{status: resp.StatusCode, header: resp.Header}
	}
	// expired but validly signed, which is what the auth middleware renews for a cookie
	expiredToken := func(t *testing.T, srv *Rest) string {
		tkn, err := srv.Authenticator.TokenService().Token(token.Claims{
			ID: "xsrf-id", Audience: jwt.ClaimStrings{"remark42"},
			Issuer: "remark42", ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute)),
			User: &token.User{ID: "anonymous_reader", Name: "reader"},
		})
		require.NoError(t, err)
		return tkn
	}
	live := func(t *testing.T, resp response, name string, partitioned bool) {
		t.Helper()
		got := lines(resp, name)
		require.Len(t, got, 1, "%s: %v", name, got)
		assert.NotContains(t, got[0], "Max-Age=0", name)
		assert.Equal(t, partitioned, strings.Contains(got[0], "; Partitioned"), "%s: %s", name, got[0])
	}
	expired := func(t *testing.T, resp response, name string, forms int) {
		t.Helper()
		got := lines(resp, name)
		require.Len(t, got, forms, "%s: %v", name, got)
		for _, line := range got {
			assert.Contains(t, line, "Max-Age=0", name)
		}
	}
	const login = "/auth/anonymous/login?user=reader&passwd=x&aud=remark42"
	frame := map[string]string{partitionedCookieHeader: "1"}

	for _, mode := range []struct {
		name   string
		hooks  []func(*Rest)
		header bool
	}{{name: "header mode off"}, {name: "header mode on", hooks: []func(*Rest){headerMode}, header: true}} {
		t.Run("sign-in from a third-party frame, "+mode.name, func(t *testing.T) {
			ts, _ := startupT(t, mode.hooks...)
			resp := get(t, ts.URL+login, frame)
			require.Equal(t, http.StatusOK, resp.status)
			live(t, resp, "JWT", false)
			live(t, resp, "XSRF-TOKEN", false)
			live(t, resp, embeddedJWTCookie, true)
			live(t, resp, embeddedXSRFCookie, true)
			assert.Contains(t, lines(resp, embeddedJWTCookie)[0], "; HttpOnly", "no token reaches script")
			assert.Equal(t, mode.header, resp.header.Get("X-JWT") != "", "the header only where it is on")
		})
	}

	t.Run("sign-in without the header", func(t *testing.T) {
		ts, _ := startupT(t, headerMode)
		resp := get(t, ts.URL+login, nil)
		require.Equal(t, http.StatusOK, resp.status)
		live(t, resp, "JWT", false)
		assert.Empty(t, lines(resp, embeddedJWTCookie))
	})

	t.Run("renewal on the embedded pair", func(t *testing.T) {
		ts, srv := startupT(t, headerMode)
		resp := get(t, ts.URL+"/api/v1/user?site=remark42", map[string]string{partitionedCookieHeader: "1",
			"Cookie": embeddedJWTCookie + "=" + expiredToken(t, srv) + "; " + embeddedXSRFCookie + "=xsrf-id", "X-XSRF-TOKEN": "xsrf-id"})
		require.Equal(t, http.StatusOK, resp.status)
		live(t, resp, embeddedJWTCookie, true)
		assert.Empty(t, lines(resp, "JWT"), "a renewal in the frame never writes the site's session")
		assert.Empty(t, resp.header.Get("X-JWT"))
	})

	t.Run("renewal from the site's session the frame sees", func(t *testing.T) {
		ts, srv := startupT(t)
		tkn := expiredToken(t, srv)
		resp := get(t, ts.URL+"/api/v1/user?site=remark42", map[string]string{partitionedCookieHeader: "1",
			"Cookie": "JWT=" + tkn + "; " + embeddedJWTCookie + "=" + tkn, "X-XSRF-TOKEN": "xsrf-id"})
		require.Equal(t, http.StatusOK, resp.status)
		live(t, resp, "JWT", false)
		expired(t, resp, embeddedJWTCookie, 1)
		expired(t, resp, embeddedXSRFCookie, 1)
	})

	for _, tc := range []struct {
		name    string
		headers map[string]string
	}{{"sign-out from a third-party frame", frame}, {"sign-out without the header", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			ts, _ := startupT(t)
			resp := get(t, ts.URL+"/auth/logout", tc.headers)
			require.Equal(t, http.StatusOK, resp.status)
			// the site's pair, its partitioned form from before, and the embedded pair
			expired(t, resp, "JWT", 2)
			expired(t, resp, "XSRF-TOKEN", 2)
			expired(t, resp, embeddedJWTCookie, 1)
			expired(t, resp, embeddedXSRFCookie, 1)
		})
	}

	t.Run("served over http", func(t *testing.T) {
		ts, _ := startupT(t, headerMode, func(srv *Rest) { srv.RemarkURL = "http://demo.remark42.com" })
		// a partitioned cookie has to be Secure, and a browser refuses a Secure cookie over http
		resp := get(t, ts.URL+login, frame)
		require.Equal(t, http.StatusOK, resp.status)
		live(t, resp, "JWT", false)
		assert.Empty(t, lines(resp, embeddedJWTCookie))
		resp = get(t, ts.URL+"/auth/logout", frame)
		expired(t, resp, "JWT", 1)
		assert.Empty(t, lines(resp, embeddedJWTCookie))
	})
}

// a site that sets its own XSRF-TOKEN on its parent domain gives the widget on a subdomain two
// cookies of the name. The widget sends both, and the request is let in on the one that is its
// session's, wherever it stands in the list, over http and https alike. A list without it, or a
// single foreign token, is still refused
func TestRest_XSRFTokenList(t *testing.T) {
	for _, remarkURL := range []string{"https://demo.remark42.com", "http://demo.remark42.com"} {
		t.Run(remarkURL, func(t *testing.T) {
			ts, srv := startupT(t, func(srv *Rest) { srv.RemarkURL = remarkURL })
			claims, err := srv.Authenticator.TokenService().Parse(devToken)
			require.NoError(t, err)
			id := claims.ID
			require.NotEmpty(t, id)

			client := http.Client{Timeout: 5 * time.Second}
			defer client.CloseIdleConnections()
			post := func(cookie, xsrf string) int {
				body := `{"text": "test 123", "locator":{"url": "https://radio-t.com/xsrf-list", "site": "remark42"}}`
				req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/comment?site=remark42", strings.NewReader(body))
				require.NoError(t, err)
				req.Header.Set("Cookie", cookie)
				req.Header.Set("X-XSRF-TOKEN", xsrf)
				resp, err := client.Do(req)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				return resp.StatusCode
			}

			past := func(id string) string {
				tooOld := claims
				tooOld.ID, tooOld.ExpiresAt = id, jwt.NewNumericDate(time.Now().Add(-srv.Authenticator.TokenService().CookieDuration-time.Minute))
				tkn, err := srv.Authenticator.TokenService().Token(tooOld)
				require.NoError(t, err)
				return "JWT=" + tkn
			}

			ours := "JWT=" + devToken
			for _, tc := range []struct {
				name, cookie, xsrf string
				want               int
			}{
				{"the site's token first", "XSRF-TOKEN=site; " + ours + "; XSRF-TOKEN=" + id, "site, " + id, http.StatusCreated},
				{"the site's token last", ours, id + ", site", http.StatusCreated},
				{"without spaces", ours, "site," + id, http.StatusCreated},
				{"the session's alone", ours, id, http.StatusCreated},
				{"a list without the session's", ours, "site, other", http.StatusUnauthorized},
				{"a foreign token alone", ours, "site", http.StatusUnauthorized},
				{"commas only", ours, ", ,", http.StatusUnauthorized},
				{"after an older copy of the session past the refresh limit", past(id) + "; " + ours, id, http.StatusCreated},
				{"after an older session past the refresh limit", past("old") + "; " + ours, "old, " + id, http.StatusCreated},
				{"a session past the refresh limit alone", past(id), id, http.StatusUnauthorized},
			} {
				assert.Equal(t, tc.want, post(tc.cookie, tc.xsrf), tc.name)
			}
		})
	}
}

func TestRest_ShownUser(t *testing.T) {
	ts, srv := startupT(t)
	tokens := srv.Authenticator.TokenService()
	session := func(id, xsrf string, expires time.Duration) string {
		tkn, err := tokens.Token(token.Claims{ID: xsrf, Audience: jwt.ClaimStrings{"remark42"}, Issuer: "remark42",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(expires)), User: &token.User{ID: id, Name: "name"}})
		require.NoError(t, err)
		return "JWT=" + tkn
	}
	client := http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	send := func(method, path, body, cookie, xsrf, shown string) (code int, resp string) {
		req, err := http.NewRequest(method, ts.URL+"/api/v1"+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Cookie", cookie)
		req.Header.Set("X-XSRF-TOKEN", xsrf)
		req.Header.Set("X-Remark42-User", shown)
		res, err := client.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		return res.StatusCode, string(data)
	}
	both := session("provider1_bob", "bob", -tokens.CookieDuration-time.Minute) + "; " + session("provider1_алиса", "alice", time.Hour)
	comment := func(shown string) (code int, resp string) {
		return send("POST", "/comment?site=remark42",
			`{"text": "test", "locator": {"url": "https://radio-t.com/shown", "site": "remark42"}}`, both, "bob, alice", shown)
	}

	code, body := comment("provider1_bob")
	assert.Equal(t, http.StatusForbidden, code)
	assert.JSONEq(t, `{"error": "another user is signed in", "details": "request rejected", "code": 23}`, body)
	count, err := srv.DataService.Count(store.Locator{URL: "https://radio-t.com/shown", SiteID: "remark42"})
	require.NoError(t, err)
	assert.Zero(t, count)

	for _, shown := range []string{url.PathEscape("provider1_алиса"), ""} {
		code, body = comment(shown)
		assert.Equal(t, http.StatusCreated, code, "%q: %s", shown, body)
	}
	code, _ = comment("provider1_%zz")
	assert.Equal(t, http.StatusForbidden, code)

	for _, tc := range []struct{ method, path string }{
		{"PUT", "/vote/1?site=remark42&url=https://radio-t.com/shown&vote=1"},
		{"POST", "/picture?site=remark42"},
		{"POST", "/deleteme?site=remark42"},
		{"PUT", "/admin/readonly?site=remark42&url=https://radio-t.com/shown&ro=1"},
	} {
		code, body = send(tc.method, tc.path, "", both, "bob, alice", "provider1_bob")
		assert.Equal(t, http.StatusForbidden, code, "%s %s: %s", tc.method, tc.path, body)
		assert.Contains(t, body, `"code":23`, "%s %s", tc.method, tc.path)
	}
	code, body = send("PUT", "/admin/readonly?site=remark42&url=https://radio-t.com/shown&ro=1", "", both, "bob, alice", "")
	assert.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, "Access denied\n", body)
	code, body = send("GET", "/user?site=remark42", "", both, "bob, alice", "provider1_bob")
	assert.Equal(t, http.StatusOK, code, body)
}

func TestPickXSRFToken(t *testing.T) {
	tokens := token.NewService(token.Opts{SecretReader: token.SecretFunc(func(string) (string, error) { return "secret", nil }),
		TokenDuration: time.Hour, CookieDuration: time.Hour})
	signUntil := func(id string, exp time.Time) string {
		tkn, err := tokens.Token(token.Claims{ID: id, Audience: jwt.ClaimStrings{"remark42"},
			ExpiresAt: jwt.NewNumericDate(exp), User: &token.User{ID: "u1", Name: "u"}})
		require.NoError(t, err)
		return tkn
	}
	sign := func(id string) string { return signUntil(id, time.Now().Add(time.Hour)) }

	var got []string
	h := pickXSRFToken(tokens)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Values("X-XSRF-TOKEN")
	}))
	run := func(cookie, xsrf string) []string {
		got = nil
		req := httptest.NewRequest(http.MethodPost, "/api/v1/comment", http.NoBody)
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		if xsrf != "" {
			req.Header.Set("X-XSRF-TOKEN", xsrf)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		return got
	}

	ours, embedded := sign("id-ours"), sign("id-embedded")
	assert.Equal(t, []string{"id-ours"}, run("JWT="+ours, "site, id-ours"))
	assert.Equal(t, []string{"id-ours"}, run("JWT="+ours, "id-ours, site"))
	assert.Equal(t, []string{"id-embedded"}, run(embeddedJWTCookie+"="+embedded, "site, id-embedded"),
		"the embedded session's token counts as well")
	assert.Equal(t, []string{"id-ours"}, run("JWT=garbage; JWT="+ours, "site, id-ours"),
		"a JWT cookie that does not parse is passed over")
	old := signUntil("id-old", time.Now().Add(-2*time.Hour))
	assert.Equal(t, []string{"id-ours"}, run("JWT="+old+"; JWT="+ours, "id-old, id-ours"),
		"a session past the refresh limit gives way to a live one")
	assert.Equal(t, []string{"id-old"}, run("JWT="+old, "site, id-old"), "with no live session it still counts")
	assert.Equal(t, []string{"site"}, run("JWT="+ours, "site, other"), "with no match the first is kept")
	assert.Equal(t, []string{"site"}, run("", "site, id-ours"), "with no session the first is kept")
	assert.Nil(t, run("JWT="+ours, " , "), "a list of nothing leaves no header")
	assert.Equal(t, []string{"just-one"}, run("JWT="+ours, "just-one"), "a single token is left as it is")
	assert.Nil(t, run("JWT="+ours, ""))

	// the list and the cookies read are bounded
	long := strings.Repeat("x, ", maxXSRFCandidates) + "id-ours"
	assert.Equal(t, []string{"x"}, run("JWT="+ours, long), "a token past the bound is not looked at")
	many := strings.Repeat("JWT=garbage; ", maxXSRFCandidates) + "JWT=" + ours
	assert.Equal(t, []string{"site"}, run(many, "site, id-ours"), "a JWT cookie past the bound is not read")
}

func TestEndPastLimit(t *testing.T) {
	keys := 0
	tokens := token.NewService(token.Opts{TokenDuration: time.Hour, CookieDuration: time.Hour,
		SecretReader: token.SecretFunc(func(string) (string, error) { keys++; return "secret", nil })})
	var sent string
	h := endPastLimit(tokens, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { sent = r.Header.Get("Cookie") }))

	for _, tc := range []struct {
		name    string
		expired time.Duration
		xsrf    string
		renewed bool
	}{
		{name: "live", expired: -time.Hour, xsrf: "id"},
		{name: "expired within the limit", expired: 30 * time.Minute, xsrf: "id"},
		{name: "past the limit", expired: 2 * time.Hour, xsrf: "id", renewed: true},
		{name: "past the limit, another id", expired: 2 * time.Hour, xsrf: "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tkn, err := tokens.Token(token.Claims{ID: "id", Audience: jwt.ClaimStrings{"remark42"},
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(-tc.expired)), User: &token.User{ID: "u1", Name: "u"}})
			require.NoError(t, err)
			for _, name := range []string{authJWTCookie, embeddedJWTCookie} {
				keys = 0
				req := httptest.NewRequest(http.MethodGet, "/auth/logout", http.NoBody)
				req.Header.Set("Cookie", name+"="+tkn)
				req.Header.Set("X-XSRF-TOKEN", tc.xsrf)
				h.ServeHTTP(httptest.NewRecorder(), req)
				if !tc.renewed {
					assert.Equal(t, name+"="+tkn, sent)
					assert.Zero(t, keys, "the key was asked for")
					continue
				}
				claims, err := tokens.Parse(strings.TrimPrefix(sent, name+"="))
				require.NoError(t, err)
				assert.Nil(t, claims.ExpiresAt)
				assert.Equal(t, "u1", claims.User.ID)
			}
		})
	}

	forged := token.NewService(token.Opts{SecretReader: token.SecretFunc(func(string) (string, error) { return "forged", nil })})
	tkn, err := forged.Token(token.Claims{ID: "id", Audience: jwt.ClaimStrings{"remark42"},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(-2 * time.Hour)), User: &token.User{ID: "u1", Name: "u"}})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, "/auth/logout", http.NoBody)
	req.Header.Set("Cookie", "JWT="+tkn)
	req.Header.Set("X-XSRF-TOKEN", "id")
	h.ServeHTTP(httptest.NewRecorder(), req)
	assert.Equal(t, "JWT="+tkn, sent, "a token signed with another key is left as it is")
}

// TestEmbedCookies_ResetKeepsTheSitesSession covers the expiries of a response: a reset by the
// auth library expires the session it was served from alone, a sign-out both
func TestEmbedCookies_ResetKeepsTheSitesSession(t *testing.T) {
	expire := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: authJWTCookie, Path: "/", MaxAge: -1, HttpOnly: true})
		http.SetCookie(w, &http.Cookie{Name: authXSRFCookie, Path: "/", MaxAge: -1})
		w.WriteHeader(http.StatusUnauthorized)
	})
	for _, tc := range []struct {
		on, logout         bool
		ordinary, embedded bool
	}{
		{on: true, logout: false, ordinary: false, embedded: true},
		{on: true, logout: true, ordinary: true, embedded: true},
		{on: false, logout: false, ordinary: true, embedded: false},
		{on: false, logout: true, ordinary: true, embedded: true},
	} {
		rec := httptest.NewRecorder()
		st := &frameState{on: tc.on, logout: tc.logout}
		w := &headerHook{ResponseWriter: rec, before: func(int) { embedCookies(st, rec.Header()) }}
		expire.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", http.NoBody))
		lines := rec.Result().Header.Values("Set-Cookie")
		names := make([]string, 0, len(lines))
		for _, line := range lines {
			c, err := http.ParseSetCookie(line)
			require.NoError(t, err)
			assert.Negative(t, c.MaxAge, line)
			names = append(names, c.Name)
		}
		assert.Equal(t, tc.embedded, slices.Contains(names, embeddedJWTCookie), "%+v: the frame's JWT expired", tc)
		assert.Equal(t, tc.embedded, slices.Contains(names, embeddedXSRFCookie), "%+v", tc)
		assert.Equal(t, tc.ordinary, slices.Contains(names, authJWTCookie), "%+v: the site's JWT expired", tc)
	}
}
