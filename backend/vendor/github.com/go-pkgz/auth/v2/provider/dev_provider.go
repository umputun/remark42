package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/logger"
	"github.com/go-pkgz/auth/v2/token"
)

const (
	defDevAuthPort = 8084
	defDevAuthHost = "127.0.0.1"
)

// DevAuthServer is a fake oauth server for development
// it provides stand-alone server running on its own port and pretending to be the real oauth2. It also provides
// Dev Provider the same way as normal providers do, i.e. like github, google and others.
// can run in interactive and non-interactive mode. In interactive mode login attempts will show login form to select
// desired user name, this is the mode used for development. Non-interactive mode for tests only.
type DevAuthServer struct {
	logger.L
	Provider   Oauth2Handler
	Automatic  bool
	GetEmailFn func(string) string
	username   string // the user of automatic mode, set by Run
	httpServer *http.Server
	lock       sync.Mutex
}

// Run oauth2 dev server on Provider.Port, 8084 if not set
func (d *DevAuthServer) Run(ctx context.Context) { // nolint (gocyclo)
	if d.Provider.Port == 0 {
		d.Provider.Port = defDevAuthPort
	}
	if d.Provider.Host == "" {
		d.Provider.Host = defDevAuthHost
	}

	d.username = "dev_user"
	d.Logf("[INFO] run local oauth2 dev server on %d, redirect url=%s", d.Provider.Port, d.Provider.conf.RedirectURL)
	d.lock.Lock()

	userFormTmpl, tmplErr := template.New("page").Parse(devUserFormTmpl)
	if tmplErr != nil {
		d.Logf("[WARN] can't parse user form template, %s", tmplErr)
		return
	}

	d.httpServer = &http.Server{
		Addr:              localBindAddr(d.Provider.Host, fmt.Sprintf("%d", d.Provider.Port)),
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			d.Logf("[DEBUG] dev oauth request %s %s %+v", r.Method, r.URL, r.Header)
			switch {

			case strings.HasPrefix(r.URL.Path, "/login/oauth/authorize"):

				// first time it will be called without username and will ask for one
				if !d.Automatic && (r.ParseForm() != nil || r.Form.Get("username") == "") {
					formData := struct{ Query template.URL }{Query: template.URL(r.URL.RawQuery)} //nolint:gosec // query is safe
					if err := userFormTmpl.Execute(w, formData); err != nil {
						d.Logf("[WARN] can't write, %s", err)
					}
					return
				}

				username := d.username
				if !d.Automatic {
					username = r.Form.Get("username")
				}

				// the name travels in the code, then in the access token, so overlapping logins keep their own names
				state := r.URL.Query().Get("state")
				callbackURL := fmt.Sprintf("%s?code=%s&state=%s", d.Provider.conf.RedirectURL, devCode(username), state)
				d.Logf("[DEBUG] callback url=%s", callbackURL)
				w.Header().Add("Location", callbackURL)
				w.WriteHeader(http.StatusFound)

			case strings.HasPrefix(r.URL.Path, "/login/oauth/access_token"):
				_ = r.ParseForm() // a code that can't be read gives the automatic mode user
				//nolint:gosec // the fake server's own token, carrying the user name
				res, _ := json.Marshal(map[string]any{ // a map of strings and a number always marshals
					"access_token":  r.Form.Get("code"),
					"token_type":    "bearer",
					"expires_in":    3600,
					"refresh_token": "IwOGYzYTlmM2YxOTQ5MGE3YmNmMDFkNTVk",
					"scope":         "create",
					"state":         "12345678",
				})
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				if _, err := w.Write(res); err != nil {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}

			case strings.HasPrefix(r.URL.Path, "/user"):
				username, ok := devUsername(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
				if !ok {
					username = d.username
				}
				ava := fmt.Sprintf("http://%s:%d/avatar?user=%s", d.Provider.Host, d.Provider.Port, url.QueryEscape(username))
				info := map[string]string{"id": username, "name": username, "picture": ava}
				if d.GetEmailFn != nil {
					info["email"] = d.GetEmailFn(username)
				}
				res, _ := json.Marshal(info) // a map of strings always marshals

				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				if _, err := w.Write(res); err != nil {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}

			case strings.HasPrefix(r.URL.Path, "/avatar"):
				user := r.URL.Query().Get("user")
				b, e := avatar.GenerateAvatar(user)
				if e != nil {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "image/png")
				if _, err := w.Write(b); err != nil { //nolint:gosec // generated identicon png, not reflected markup
					w.WriteHeader(http.StatusInternalServerError)
					return
				}

			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}),
	}
	d.lock.Unlock()

	stop := context.AfterFunc(ctx, func() {
		d.Logf("[DEBUG] cancellation via context, %v", ctx.Err())
		d.Shutdown()
	})
	defer stop()

	err := d.httpServer.ListenAndServe()
	d.Logf("[WARN] dev oauth2 server terminated, %s", err)
}

// devCode makes the authorization code of a dev login, which carries the user name
func devCode(username string) string {
	return "dev-" + base64.RawURLEncoding.EncodeToString([]byte(username))
}

// devUsername returns the user name a dev login's code or access token carries
func devUsername(code string) (string, bool) {
	enc, ok := strings.CutPrefix(code, "dev-")
	if !ok {
		return "", false
	}
	name, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return "", false
	}
	return string(name), true
}

// Shutdown oauth2 dev server
func (d *DevAuthServer) Shutdown() {
	d.Logf("[WARN] shutdown oauth2 dev server")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	d.lock.Lock()
	if d.httpServer != nil {
		if err := d.httpServer.Shutdown(ctx); err != nil {
			d.Logf("[DEBUG] oauth2 dev shutdown error, %s", err)
		}
	}
	d.Logf("[DEBUG] shutdown dev oauth2 server completed")
	d.lock.Unlock()
}

// NewDev makes a dev oauth2 provider intended for local development only.
func NewDev(p Params) Oauth2Handler {
	if p.Port == 0 {
		p.Port = defDevAuthPort
	}
	if p.Host == "" {
		p.Host = defDevAuthHost
	}
	oh := initOauth2Handler(p, Oauth2Handler{
		name: "dev",
		endpoint: oauth2.Endpoint{
			AuthURL:  fmt.Sprintf("http://%s:%d/login/oauth/authorize", p.Host, p.Port),
			TokenURL: fmt.Sprintf("http://%s:%d/login/oauth/access_token", p.Host, p.Port),
		},
		scopes:  []string{"user:email"},
		infoURL: fmt.Sprintf("http://%s:%d/user", p.Host, p.Port),
		mapUser: func(data UserData, _ []byte) token.User {
			userInfo := token.User{
				ID:      data.Value("id"),
				Name:    data.Value("name"),
				Picture: data.Value("picture"),
				Email:   data.Value("email"),
			}
			return userInfo
		},
	})

	oh.conf.RedirectURL = p.URL + "/auth/dev/callback"
	return oh
}

var devUserFormTmpl = `<!DOCTYPE html>
<html lang="en">
	<head>
		<meta charset="utf-8">
		<meta name="viewport" content="width=device-width, initial-scale=1">
		<title>Dev OAuth</title>
		<style>
			body {
				text-align: center;
			}

			a {
				color: hsl(200, 50%, 50%);
				text-decoration-color: hsla(200, 50%, 50%, 0.5);
			}

			a:hover {
				color: hsl(200, 50%, 70%);
				text-decoration-color: hsla(200, 50%, 70%, 0.5);
			}

			form {
				font-family: Helvetica, Arial, sans-serif;
				margin: 100px auto;
				display: inline-block;
				padding: 1em;
				box-shadow: 0 0 0.1rem rgba(0, 0, 0, 0.2), 0 0 0.4rem rgba(0, 0, 0, 0.1);
			}

			.form-header {
				text-align: center;
			}

			.form-header h1 {
				margin: 0;
			}

			.form-header h1 a:not(:hover) {
				text-decoration: none;
			}

			.form-header p {
				opacity: 0.6;
				margin-top: 0;
				margin-bottom: 2rem;
			}

			.username-label {
				opacity: 0.6;
				font-size: 0.8em;
			}

			.username-input {
				font-size: inherit;
				margin: 0;
				width: 100%;
				text-align: inherit;
				box-sizing: border-box;
			}

			.form-submit {
				border: none;
				background: hsl(200, 50%, 40%);
				color: white;
				font: inherit;
				padding: 0.4em 0.8em 0.3em 0.8em;
				border-radius: 0.2em;
				width: 100%;
			}

			.form-submit:hover,
			.form-submit:focus {
				background-color: hsl(200, 50%, 32%);
			}

			.form-submit:active {
				background-color: hsl(200, 80%, 25%);
			}

			.username-label,
			.username-input,
			.form-submit {
				display: block;
				margin-bottom: 0.4rem;
			}

			.notice {
				margin: 0;
				margin-top: 2rem;
				font-size: 0.8em;
				opacity: 0.6;
			}
		</style>
	</head>
	<body>
		<form action="/login/oauth/authorize?{{.Query}}" method="post">
			<header class="form-header">
				<h1><a href="https://github.com/go-pkgz/auth">GO-PKGZ/AUTH</a></h1>
				<p>Dev Provider</p>
			</header>
			<label>
				<span class="username-label">Username</span>
				<input
					class="username-input"
					type="text"
					name="username"
					value="dev_user"
					autofocus
				/>
			</label>
			<input type="submit" class="form-submit" value="Authorize" />
			<p class="notice">Not for production use</p>
		</form>
		<script>
			var input = document.querySelector(".username-input");
			input.focus();
			input.setSelectionRange(0, input.value.length)
		</script>
	</body>
</html>
`
