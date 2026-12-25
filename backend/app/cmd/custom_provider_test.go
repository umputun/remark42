package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-pkgz/auth/v2/provider"
	"github.com/go-pkgz/auth/v2/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCustomProviderUser(t *testing.T) {
	cfg := CustomAuthGroup{IDField: "sub", EmailField: "email", NameField: "name", PictureField: "picture"}

	// user maps the user info the way a sign-in does: raw is the provider's answer, decoded as the auth library decodes it
	user := func(t *testing.T, raw string) token.User {
		t.Helper()
		data := provider.UserData{}
		require.NoError(t, json.Unmarshal([]byte(raw), &data))
		return customProviderUser("oidc", data, []byte(raw), cfg)
	}

	tbl := []struct {
		name   string
		raw    string
		wantID string // "oidc_" and the sha1 of the value the comment names
	}{
		{name: "string id", raw: `{"sub":"alice"}`, wantID: "oidc_522b276a356bdf39013dfabea2cd43e141ecc9e8"}, // alice
		{name: "id spelling the hash of another id is hashed like any other", // the 40 digits themselves
			raw: `{"sub":"522b276a356bdf39013dfabea2cd43e141ecc9e8"}`, wantID: "oidc_c7ce375e45f37b15ba20069e4c26e87af25a6523"},
		{name: "upper case of the same", raw: `{"sub":"522B276A356BDF39013DFABEA2CD43E141ECC9E8"}`,
			wantID: "oidc_b6220e9cb64f2e437618cfd856929546b09d8785"},
		{name: "number keeps the id its float64 format gave it", raw: `{"sub":1345027}`, // 1.345027e+06
			wantID: "oidc_47223acdc4a7f1be1a63d86170214b93687f3f78"},
		{name: "2^53, the last number in the exact range", raw: `{"sub":9007199254740992}`, // 9.007199254740992e+15
			wantID: "oidc_98edf1480c6e895258353c95a2d945fb7ebe7af2"},
		{name: "number beyond 2^53 is taken with all its digits", raw: `{"sub":1152921504606846977}`, // 1152921504606846977
			wantID: "oidc_ed2bdf22707789b16a97f0574256ba2efb391b92"},
		{name: "the next id, the same float64, gets an id of its own", raw: `{ "sub" : 1152921504606846980 }`, // 1152921504606846980
			wantID: "oidc_8be46ce66310773dbc100bb46a80509a1f8c21a0"},
		{name: "string of digits beyond 2^53 is a string", raw: `{"sub":"1152921504606846977"}`,
			wantID: "oidc_ed2bdf22707789b16a97f0574256ba2efb391b92"},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantID, user(t, tt.raw).ID)
		})
	}

	t.Run("fields", func(t *testing.T) {
		u := user(t, `{"sub":"alice","name":"Alice","email":"a@example.com","picture":"https://example.com/a.png"}`)
		assert.Equal(t, "Alice", u.Name)
		assert.Equal(t, "a@example.com", u.Email)
		assert.Equal(t, "https://example.com/a.png", u.Picture)
	})

	t.Run("no name", func(t *testing.T) {
		assert.Equal(t, "noname_522b", user(t, `{"sub":"alice"}`).Name)
	})

	t.Run("no id, the email identifies the user", func(t *testing.T) {
		// sha1 of the address, the id such a user had before
		u := user(t, `{"id":1,"login":"alice","name":"Alice","email":"a@example.com","picture":"https://example.com/a.png"}`)
		assert.Equal(t, "oidc_11a586cd1f7d573b856f94a619ae806a9a63f0a4", u.ID)
		assert.Equal(t, "Alice", u.Name)
		assert.Equal(t, "oidc_11a586cd1f7d573b856f94a619ae806a9a63f0a4", user(t, `{"sub":"a@example.com"}`).ID, "the same id as with the email set as the id field")
		// hashed as sent, spaces included, which is the id master gave
		assert.Equal(t, "oidc_35e6883040cada53512fa5182ffe9f47019099aa", user(t, `{"email":" a@example.com "}`).ID)
	})

	t.Run("no id and no email", func(t *testing.T) {
		for _, raw := range []string{
			`{"id":1,"login":"alice","name":"Alice","picture":"https://example.com/a.png"}`,
			`{"sub":null,"name":"Alice"}`, `{"sub":"","email":"","name":"Alice"}`, `{}`,
			// what a provider may send for a missing email is not one
			`{"email":null}`, `{"email":" "}`, `{"email":false}`, `{"email":0}`, `{"email":[]}`, `{"email":{}}`,
		} {
			assert.Equal(t, token.User{}, user(t, raw), "user info %s", raw)
		}
	})
}

func TestCustomProviderLargeInt(t *testing.T) {
	tbl := []struct {
		name string
		raw  string
		want string
	}{
		{name: "beyond 2^53", raw: `{"id":9007199254740993}`, want: "9007199254740993"},
		{name: "negative beyond 2^53", raw: `{"id":-9007199254740993}`, want: "-9007199254740993"},
		{name: "beyond int64", raw: `{"id":123456789012345678901234567890}`, want: "123456789012345678901234567890"},
		{name: "spaces around the value", raw: "{\"id\" :\n 9007199254740993 }", want: "9007199254740993"},
		{name: "2^53", raw: `{"id":9007199254740992}`, want: ""},
		{name: "small", raw: `{"id":42}`, want: ""},
		{name: "string", raw: `{"id":"9007199254740993"}`, want: ""},
		{name: "fraction", raw: `{"id":9007199254740993.5}`, want: ""},
		{name: "exponent", raw: `{"id":1e30}`, want: ""},
		{name: "null", raw: `{"id":null}`, want: ""},
		{name: "object", raw: `{"id":{"n":9007199254740993}}`, want: ""},
		{name: "another field", raw: `{"uid":9007199254740993}`, want: ""},
		{name: "not an object", raw: `[9007199254740993]`, want: ""},
		{name: "no user info", raw: ``, want: ""},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, customProviderLargeInt([]byte(tt.raw), "id"))
		})
	}
}

// TestServerApp_CustomOAuthProviderSignIn signs users in through the custom provider and checks the
// id each of them gets, as the session token carries it
func TestServerApp_CustomOAuthProviderSignIn(t *testing.T) {
	// internal is a service on a loopback address, where only the server reaches it
	var internalRequests atomic.Int32
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		internalRequests.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testPNG(t))
	}))
	defer internal.Close()

	idp := newCustomOAuthStub(t, map[string]string{
		"no-id":            `{"id":2,"login":"mallory","name":"Alice","picture":"https://example.com/alice.png"}`,
		"email-only":       `{"id":3,"login":"bob","name":"Bob","email":"alice@example.com"}`,
		"internal-picture": `{"sub":"eve","name":"Eve","picture":"` + internal.URL + `/camera.png"}`,
		"alice":            `{"sub":"alice","name":"Alice"}`,
		"hash-of-alice":    `{"sub":"522b276a356bdf39013dfabea2cd43e141ecc9e8","name":"Mallory"}`,
		"large-number":     `{"sub":1152921504606846977,"name":"Carol"}`,
		"the-next-number":  `{"sub":1152921504606846980,"name":"Dave"}`,
	})
	app := startCustomOAuthApp(t, idp, nil)

	t.Run("id is the hash of the provider's id", func(t *testing.T) {
		status, userID := customOAuthSignIn(t, app, "alice", "")
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, "oidc_522b276a356bdf39013dfabea2cd43e141ecc9e8", userID)
	})

	t.Run("id spelling another user's hash gets an id of its own", func(t *testing.T) {
		status, userID := customOAuthSignIn(t, app, "hash-of-alice", "")
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, "oidc_c7ce375e45f37b15ba20069e4c26e87af25a6523", userID)
	})

	t.Run("numbers a float64 can't tell apart get ids of their own", func(t *testing.T) {
		status, userID := customOAuthSignIn(t, app, "large-number", "")
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, "oidc_ed2bdf22707789b16a97f0574256ba2efb391b92", userID)

		status, userID = customOAuthSignIn(t, app, "the-next-number", "")
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, "oidc_8be46ce66310773dbc100bb46a80509a1f8c21a0", userID)
	})

	t.Run("no session without a value in the id field and without an email", func(t *testing.T) {
		status, userID := customOAuthSignIn(t, app, "no-id", "")
		assert.Equal(t, http.StatusServiceUnavailable, status)
		assert.Empty(t, userID, "user id of the session")
	})

	t.Run("email identifies a user without a value in the id field", func(t *testing.T) {
		status, userID := customOAuthSignIn(t, app, "email-only", "")
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, "oidc_fc2398a73dd54d6237c4fdb58fd7d75347cf5af3", userID) // sha1 of the address
	})

	t.Run("picture on a private address is not requested", func(t *testing.T) {
		status, userID := customOAuthSignIn(t, app, "internal-picture", "")
		require.Equal(t, http.StatusOK, status, "the user is signed in without the picture")
		assert.NotEmpty(t, userID)
		assert.Zero(t, internalRequests.Load(), "requests to the internal service")
	})

	t.Run("sends the user back to an allowed host only", func(t *testing.T) {
		status, userID := customOAuthSignIn(t, app, "alice", "&from="+url.QueryEscape("https://evil.example.com/"))
		assert.Equal(t, http.StatusOK, status, "no redirect to a host that is not allowed")
		assert.NotEmpty(t, userID)

		status, userID = customOAuthSignIn(t, app, "alice", "&from="+url.QueryEscape(fmt.Sprintf("http://localhost:%d/web/", app.Port)))
		assert.Equal(t, http.StatusSeeOther, status, "redirect to the instance's own host")
		assert.NotEmpty(t, userID)
	})
}

// newCustomOAuthStub starts an OAuth2 provider for the custom provider tests. users maps an
// authorization code to the user info answered for it: the token endpoint hands the code back as
// the access token, and the user info endpoint looks the user up by that token. A client other than
// the one of startCustomOAuthApp gets no token
func newCustomOAuthStub(t *testing.T, users map[string]string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if id, secret, _ := r.BasicAuth(); id != "custom-cid" || secret != "custom-csec" {
			http.Error(w, "unknown client", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer"}`, r.FormValue("code"))
	})
	mux.HandleFunc("GET /userinfo", func(w http.ResponseWriter, r *http.Request) {
		info, ok := users[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if !ok {
			http.Error(w, "unknown user", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, info)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// startCustomOAuthApp runs the app with the custom provider "oidc" pointed at idp. The app is served
// over plain http on its own address, so the sign-in cookies reach it from a cookie jar
func startCustomOAuthApp(t *testing.T, idp *httptest.Server, fn func(o ServerCommand) ServerCommand) *serverApp {
	t.Helper()
	return startServerApp(t, func(o ServerCommand) ServerCommand {
		o.RemarkURL = fmt.Sprintf("http://localhost:%d", o.Port)
		o.Auth.Custom.Name = "oidc"
		o.Auth.Custom.CID = "custom-cid" // not the one of the other providers
		o.Auth.Custom.CSEC = "custom-csec"
		o.Auth.Custom.Scopes = []string{"openid", "email"}
		o.Auth.Custom.AuthURL = idp.URL + "/authorize"
		o.Auth.Custom.TokenURL = idp.URL + "/token"
		o.Auth.Custom.InfoURL = idp.URL + "/userinfo"
		if fn != nil {
			o = fn(o)
		}
		return o
	})
}

// customOAuthSignIn signs in through the custom provider "oidc" with the given authorization code
// and returns the status of the callback and the user id in the session it issued, empty when it
// issued none. It does what a browser does, except for the visit to the provider: the callback is
// requested straight away with the state of the login redirect. loginQuery is added to the login
// request
func customOAuthSignIn(t *testing.T, app *serverApp, code, loginQuery string) (status int, userID string) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := http.Client{Timeout: 10 * time.Second, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	defer client.CloseIdleConnections()

	base := fmt.Sprintf("http://localhost:%d/auth/oidc", app.Port)
	resp := getRetryThrottled(t, &client, base+"/login?site=remark"+loginQuery)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusFound, resp.StatusCode, "login redirects to the provider")
	loc, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	state := loc.Query().Get("state")
	require.NotEmpty(t, state, "login redirect carries the state, %s", loc)
	assert.Equal(t, "custom-cid", loc.Query().Get("client_id"))
	assert.Equal(t, "openid email", loc.Query().Get("scope"))

	resp = getRetryThrottled(t, &client, base+"/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state))
	require.NoError(t, resp.Body.Close())
	if _, claims := getAuthFromCookie(t, app, resp); claims.User != nil {
		userID = claims.User.ID
	}
	return resp.StatusCode, userID
}

func TestServerApp_CustomOAuthProvider(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Auth.Custom.Name = "oidc"
		o.Auth.Custom.CID = "cid"
		o.Auth.Custom.CSEC = "csec"
		o.Auth.Custom.AuthURL = "https://example.com/oauth2/authorize"
		o.Auth.Custom.TokenURL = "https://example.com/oauth2/token"
		o.Auth.Custom.InfoURL = "https://example.com/oauth2/userinfo"
		return o
	})

	providers := app.restSrv.Authenticator.Providers()
	require.Equal(t, 10+1, len(providers), "extra auth provider")
	assert.Equal(t, "oidc", providers[len(providers)-2].Name(), "custom auth provider")
}

func TestIsReservedCustomProviderName(t *testing.T) {
	reserved := []string{
		"email", "anonymous", "google", "github", "facebook", "yandex", "twitter",
		"microsoft", "patreon", "discord", "telegram", "dev", "apple",
	}

	for _, name := range reserved {
		t.Run(name, func(t *testing.T) {
			assert.True(t, slices.Contains(reservedCustomProviderNames, name))
		})
	}

	assert.False(t, slices.Contains(reservedCustomProviderNames, "oidc"))
}

func TestIsValidCustomProviderName(t *testing.T) {
	valid := []string{"oidc", "codeberg", "provider_1", "provider-1", "a1"}
	for _, name := range valid {
		t.Run("valid_"+name, func(t *testing.T) {
			assert.True(t, validCustomProviderName.MatchString(name))
		})
	}

	invalid := []string{"", " has-space", "has space", "Uppercase", "provider!", "-provider", "_provider"}
	for _, name := range invalid {
		t.Run("invalid_"+strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			assert.False(t, validCustomProviderName.MatchString(name))
		})
	}
}

func TestCustomProviderSourceID(t *testing.T) {
	cfg := CustomAuthGroup{IDField: "sub", EmailField: "email", NameField: "name", PictureField: "picture"}

	assert.Equal(t, "user-1", customProviderSourceID(provider.UserData{"sub": "user-1", "email": "a@example.com"}, nil, cfg))
	assert.Equal(t, "0", customProviderSourceID(provider.UserData{"sub": float64(0)}, nil, cfg))

	// the email stands in for a missing id, and nothing else does
	assert.Equal(t, "a@example.com", customProviderSourceID(provider.UserData{"email": "a@example.com", "name": "alice",
		"picture": "https://example.com/avatar.png", "id": float64(1), "login": "alice"}, nil, cfg))
	assert.Equal(t, "a@example.com", customProviderSourceID(provider.UserData{"sub": "", "email": "a@example.com"}, nil, cfg))
	assert.Equal(t, " a@example.com ", customProviderSourceID(provider.UserData{"email": " a@example.com "}, nil, cfg), "as sent")
	assert.Empty(t, customProviderSourceID(provider.UserData{"name": "alice", "picture": "https://example.com/avatar.png",
		"id": float64(1), "login": "alice"}, nil, cfg))
	assert.Empty(t, customProviderSourceID(provider.UserData{"sub": nil, "name": "alice"}, nil, cfg))
	assert.Empty(t, customProviderSourceID(provider.UserData{"sub": "", "email": "", "name": "alice"}, nil, cfg))
	for _, notEmail := range []any{nil, " ", false, float64(0), []any{}, map[string]any{}} {
		assert.Empty(t, customProviderSourceID(provider.UserData{"email": notEmail, "name": "alice"}, nil, cfg), "email %#v", notEmail)
	}
	assert.Empty(t, customProviderSourceID(provider.UserData{}, nil, cfg))

	cfg.IDField = "id"
	assert.Equal(t, "1", customProviderSourceID(provider.UserData{"sub": "user-1", "id": float64(1)}, nil, cfg))
	assert.Empty(t, customProviderSourceID(provider.UserData{"sub": "user-1", "name": "alice"}, nil, cfg))

	cfg.EmailField = "mail"
	assert.Equal(t, "a@example.com", customProviderSourceID(provider.UserData{"mail": "a@example.com", "email": "b@example.com"}, nil, cfg))
	assert.Empty(t, customProviderSourceID(provider.UserData{"email": "b@example.com"}, nil, cfg))
}

func TestCustomProviderUser_Gravatar(t *testing.T) {
	cfg := CustomAuthGroup{IDField: "sub", EmailField: "email", NameField: "name", PictureField: "picture"}
	// md5 of "a@example.com", the hash Gravatar finds the picture by
	const gravatar = "https://www.gravatar.com/avatar/b418773a2c51fb9777a1648346fa7394?d=404&s=80"

	tbl := []struct {
		name     string
		data     provider.UserData
		disabled bool
		picture  string
	}{
		{name: "picture of the email", data: provider.UserData{"sub": "user-1", "email": "a@example.com"}, picture: gravatar},
		{name: "email trimmed and lower-cased", data: provider.UserData{"sub": "user-1", "email": " A@Example.COM "}, picture: gravatar},
		{name: "provider picture wins", data: provider.UserData{"sub": "user-1", "email": "a@example.com",
			"picture": "https://example.com/avatar.png"}, picture: "https://example.com/avatar.png"},
		{name: "option off", data: provider.UserData{"sub": "user-1", "email": "a@example.com"}, disabled: true},
		{name: "no email", data: provider.UserData{"sub": "user-1"}},
		{name: "not an email", data: provider.UserData{"sub": "user-1", "email": "not-an-email"}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			c := cfg
			c.Gravatar = !tt.disabled
			user := customProviderUser("oidc", tt.data, nil, c)
			assert.Equal(t, tt.picture, user.Picture)
		})
	}
}

func TestServerApp_InvalidCustomOAuthProviderName(t *testing.T) {
	tmp := t.TempDir()
	baseArgs := []string{
		"--store.bolt.path=" + tmp,
		"--backup=" + tmp,
		"--image.fs.path=" + tmp,
		"--avatar.fs.path=" + tmp,
		"--auth.custom.cid=123",
		"--auth.custom.csec=456",
		"--auth.custom.auth-url=https://example.com/oauth2/authorize",
		"--auth.custom.token-url=https://example.com/oauth2/token",
		"--auth.custom.info-url=https://example.com/oauth2/userinfo",
	}

	t.Run("reserved", func(t *testing.T) {
		opts := ServerCommand{}
		parseCmd(t, &opts, "https://demo.remark42.com", append(baseArgs, "--auth.custom.name=twitter")...)
		_, err := opts.newServerApp(context.Background())
		assert.EqualError(t, err, `failed to make authenticator: custom oauth provider name "twitter" is reserved`)
	})

	t.Run("not_url_safe", func(t *testing.T) {
		opts := ServerCommand{}
		parseCmd(t, &opts, "https://demo.remark42.com", append(baseArgs, "--auth.custom.name=bad name")...)
		_, err := opts.newServerApp(context.Background())
		assert.EqualError(t, err, `failed to make authenticator: custom oauth provider name "bad name" is invalid, expected pattern "^[a-z0-9][a-z0-9_-]*$"`)
	})
}
