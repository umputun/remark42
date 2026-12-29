package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-pkgz/rest"
	"github.com/golang-jwt/jwt/v5"

	"github.com/go-pkgz/auth/v2/token"
)

// The steps of a login that the oauth2, oauth1 and Apple handlers share. A step that fails answers the request
// itself and returns false, so its caller has nothing left to do but return.

// saveHandshake starts a login: it puts hs and what the request asks for into the JWT cookie, where the callback
// finds them, and returns the claims it set. The address to return to comes from the request too.
func (p Params) saveHandshake(w http.ResponseWriter, r *http.Request, provider string, hs token.Handshake) (token.Claims, bool) {
	cid, err := randToken()
	if err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, err, "failed to make claim's id")
		return token.Claims{}, false
	}

	hs.From = r.URL.Query().Get("from")
	claims := token.Claims{
		Handshake:   &hs,
		SessionOnly: sessionOnlyFromRequest(r),
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        cid,
			Audience:  []string{audienceFromRequest(r)},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(30 * time.Minute)),
			NotBefore: jwt.NewNumericDate(time.Now().Add(-1 * time.Minute)),
		},
		NoAva:        r.URL.Query().Get("noava") == "1",
		AuthProvider: &token.AuthProvider{Name: provider},
	}

	if _, err := p.JwtService.Set(w, claims); err != nil {
		rest.SendErrorJSON(w, r, p.L, http.StatusInternalServerError, err, "failed to set token")
		return token.Claims{}, false
	}
	return claims, true
}

// loadHandshake returns the claims saveHandshake left for the callback, only when the same provider started the login
func (p Params) loadHandshake(w http.ResponseWriter, r *http.Request, provider string) (token.Claims, bool) {
	logReq := withoutQuery(r)
	claims, err := handshakeFromCookie(p.JwtService, r, provider)
	if err != nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusInternalServerError, err, "failed to get token")
		return token.Claims{}, false
	}
	if !isHandshakeFor(claims, provider) {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusForbidden, nil, "invalid handshake token")
		return token.Claims{}, false
	}
	return claims, true
}

// loadUser requests the user info from infoURL and maps it to a user, who always has an ID
func (p Params) loadUser(w http.ResponseWriter, r *http.Request, client *http.Client, infoURL string,
	mapUser func(UserData, []byte) token.User) (token.User, bool) {
	logReq := withoutQuery(r)
	infoReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, infoURL, http.NoBody)
	if err != nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusInternalServerError, err, "failed to make user info request")
		return token.User{}, false
	}
	uinfo, err := client.Do(infoReq)
	if err != nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusServiceUnavailable, err, "failed to get client info")
		return token.User{}, false
	}
	defer func() {
		if e := uinfo.Body.Close(); e != nil {
			p.Logf("[WARN] failed to close response body, %s", e)
		}
	}()

	// an error body carries no identity fields, mapping it would hash empty values into a shared id
	if uinfo.StatusCode < http.StatusOK || uinfo.StatusCode >= http.StatusMultipleChoices {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusServiceUnavailable,
			fmt.Errorf("status %s", uinfo.Status), "failed to get user info")
		return token.User{}, false
	}

	data, err := io.ReadAll(uinfo.Body)
	if err != nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusInternalServerError, err, "failed to read user info")
		return token.User{}, false
	}

	jData := map[string]any{}
	if e := json.Unmarshal(data, &jData); e != nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusInternalServerError, e, "failed to unmarshal user info")
		return token.User{}, false
	}
	p.Logf("[DEBUG] got raw user info %s", userDataLogSummary(jData))

	u := mapUser(jData, data)
	// a user without id is the same user for everyone mapped this way
	if u.ID == "" {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusServiceUnavailable, fmt.Errorf("no user id"), "failed to get user info")
		return token.User{}, false
	}
	return u, true
}

// saveAvatar points the user to a saved copy of the picture, fetched with client. A login that asked for no avatar
// drops the picture of the provider first.
func (p Params) saveAvatar(w http.ResponseWriter, r *http.Request, u *token.User, noAva bool, client *http.Client) bool {
	if noAva {
		u.Picture = ""
	}
	res, err := setAvatar(r.Context(), p.AvatarSaver, *u, client)
	if err != nil {
		rest.SendErrorJSON(w, withoutQuery(r), p.L, http.StatusInternalServerError, err, "failed to save avatar to proxy")
		return false
	}
	*u = res
	return true
}

// startSession signs the user in: the session of u replaces the handshake in the JWT cookie
func (p Params) startSession(w http.ResponseWriter, r *http.Request, provider string, u *token.User, handshake token.Claims) bool {
	logReq := withoutQuery(r)
	claims, err := sessionClaims(u, provider, p.Issuer, handshake.Audience)
	if err != nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusInternalServerError, err, "failed to make claim's id")
		return false
	}
	claims.SessionOnly, claims.NoAva = handshake.SessionOnly, handshake.NoAva

	if _, err = p.JwtService.Set(w, claims); err != nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusInternalServerError, err, "failed to set token")
		return false
	}
	return true
}

// redirectBack finishes a login: it sends the browser to from, the address the login was started with, or answers
// with the user when there is none or its host is not allowed
func (p Params) redirectBack(w http.ResponseWriter, r *http.Request, u *token.User, from string) {
	if from == "" {
		rest.RenderJSON(w, u)
		return
	}
	if !isAllowedRedirect(from, p.URL, p.AllowedRedirectHosts) {
		p.Logf("[WARN] rejected redirect to disallowed host: %s", redirectHostForLog(from))
		rest.RenderJSON(w, u)
		return
	}
	// see-other makes the browser retrieve the target with GET whatever method the callback arrived with, so
	// Apple's form_post is not replayed as a POST onto the "from" page
	http.Redirect(w, r, from, http.StatusSeeOther) //nolint:gosec // isAllowedRedirect has checked the host if AllowedRedirectHosts is set
}

// logout drops the session of a request that has one
func (p Params) logout(w http.ResponseWriter, r *http.Request) {
	if _, _, err := p.JwtService.Get(r); err != nil {
		// the query can carry a token, which Get leaves unread with DisableJWTQuery
		rest.SendErrorJSON(w, withoutQuery(r), p.L, http.StatusForbidden, err, "logout not allowed")
		return
	}
	p.JwtService.Reset(w)
}

// makeRedirURL returns the callback URL for a login served at path, e.g. http://localhost:8080/auth/github/callback
// for /auth/github/login
func (p Params) makeRedirURL(path string) string {
	elems := strings.Split(path, "/")
	newPath := strings.Join(elems[:len(elems)-1], "/")

	return strings.TrimSuffix(p.URL, "/") + strings.TrimSuffix(newPath, "/") + urlCallbackSuffix
}

// sessionClaims makes the claims every provider but Telegram signs a user in with. SessionOnly and NoAva are left to
// the caller, as not every login has them.
func sessionClaims(u *token.User, provider, issuer string, audience jwt.ClaimStrings) (token.Claims, error) {
	cid, err := randToken()
	if err != nil {
		return token.Claims{}, err
	}
	return token.Claims{
		User: u,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:       cid,
			Issuer:   issuer,
			Audience: audience,
		},
		AuthProvider: &token.AuthProvider{Name: provider},
	}, nil
}

// audienceFromRequest reads the audience of the token a login asks for: "site", kept for back compat, or "aud"
func audienceFromRequest(r *http.Request) string {
	if site := r.URL.Query().Get("site"); site != "" {
		return site
	}
	return r.URL.Query().Get("aud")
}
