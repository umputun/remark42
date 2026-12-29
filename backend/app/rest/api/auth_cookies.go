package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-pkgz/auth/v2/token"
	"github.com/golang-jwt/jwt/v5"
)

// Cookies of a frame's embedded session, the session of a widget framed by another host that does
// not see remark42's own, see embeddedSession. They carry a session of the kind the auth library
// writes to JWT and XSRF-TOKEN, under names of their own so that a browser sending the frame both
// keeps them apart. The __Host- prefix makes a browser take them from this host alone, Secure and
// on the root path, so a page on a sibling subdomain or a forged plain-http response cannot plant
// one and turn a frame to a session of its choosing.
const (
	embeddedJWTCookie  = "__Host-JWT-EMBEDDED"
	embeddedXSRFCookie = "__Host-XSRF-TOKEN-EMBEDDED"

	authJWTCookie  = "JWT"
	authXSRFCookie = "XSRF-TOKEN"
	authJWTHeader  = "X-JWT"
	xsrfHeader     = "X-XSRF-TOKEN"
)

// authCookies wraps the groups where the auth library reads and writes its cookies: sign-in and sign-out under
// /auth, renewal and reset by the auth middleware under /api/v1, and the handoff's redeem. A request's xsrf
// tokens are narrowed to one first, see pickXSRFToken, and a sign-out ends a session too old to renew, see endPastLimit.
// Over https a framed widget gets a session of its own too; over http it has none, as a partitioned cookie has to
// be Secure. That holds with AUTH_SEND_JWT_HEADER on or off: the header only adds a copy of the token for script.
// The cookie names are the auth library's defaults, which the server does not override
func authCookies(tokens *token.Service, https bool) func(http.Handler) http.Handler {
	pickSession := func(next http.Handler) http.Handler { return pickXSRFToken(tokens)(endPastLimit(tokens, next)) }
	if !https {
		return pickSession
	}
	expirePartitioned := partitionedAuthCookies(authJWTCookie, authXSRFCookie)
	return func(next http.Handler) http.Handler {
		return pickSession(expirePartitioned(embeddedSession(tokens, next)))
	}
}

// embeddedKey is the context key of a request's frameState
type embeddedKey struct{}

// frameState is what embeddedSession decided for a request and its response
type frameState struct {
	on       bool     // served from the embedded pair: every auth cookie set goes out under its names
	issue    bool     // a framed sign-in on the ordinary session: the embedded pair goes out beside it
	drop     bool     // the response expires the embedded pair
	logout   bool     // a sign-out, which ends the site's session as well as the frame's
	held     bool     // the request came with an embedded JWT
	ordinary []string // the site's JWTs the request came with, before the embedded pair replaced them
}

func stateOf(r *http.Request) *frameState {
	st, _ := r.Context().Value(embeddedKey{}).(*frameState)
	return st
}

// cookieValues returns the value of every cookie of that name r came with. A frame can hold more
// than one JWT: the site's own and a partitioned copy from header mode
func cookieValues(r *http.Request, name string) []string {
	var out []string
	for _, c := range r.Cookies() {
		if c.Name == name {
			out = append(out, c.Value)
		}
	}
	return out
}

// siteSessions returns the site's JWTs r came with, which a request served from the embedded pair
// no longer carries
func siteSessions(r *http.Request) []string {
	if st := stateOf(r); st != nil && st.on {
		return st.ordinary
	}
	return cookieValues(r, authJWTCookie)
}

// dropEmbedded makes the response to r expire the embedded pair it came with
func dropEmbedded(r *http.Request) {
	if st := stateOf(r); st != nil && st.held {
		st.drop = true
	}
}

// setEmbedded makes the response to r set the embedded session instead of the ordinary one
func setEmbedded(r *http.Request) {
	if st := stateOf(r); st != nil {
		// the pair it hands out replaces any the frame held
		st.on, st.drop = true, false
	}
}

// framed reports whether r comes from a widget framed by another host, which says so with the
// header. The popup's pages and the cancel it sends are remark42's own site and do not
func framed(r *http.Request) bool {
	return r.Header.Get(partitionedCookieHeader) == "1"
}

// signingIn reports whether r is a sign-in at one of the providers
func signingIn(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, authRoutePrefix) && strings.HasSuffix(r.URL.Path, "/login")
}

// signingOut reports whether r is a sign-out, which the auth handler serves at its own path and at
// the path of each provider
func signingOut(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, authRoutePrefix) && strings.HasSuffix(r.URL.Path, "/logout")
}

// embeddedSession gives a widget framed by another host one set of cookies for its session, whichever
// sign-in made it: the embedded pair, Partitioned, so a browser that blocks third-party cookies
// keeps it, and under names of its own, so a browser that sends the frame remark42's own session as
// well keeps the two apart.
//
// A framed request is served from the embedded pair exactly when it does not carry remark42's own
// session for the same account, and carries the pair's xsrf cookie, which the widget reads to pick
// the session it sends the xsrf token of. Such a frame cannot see the site's session, so its own is the only
// one it has. A frame that does see the site's session, on the same site or in a browser that sends
// it the site's cookies, is served from that one, and the response expires its embedded pair: there
// it would land in the site's own partition, or be an ordinary cookie of the remark42 host.
//
// Served from the embedded pair, the request reaches the auth library with that pair under the
// ordinary names and nothing else to authenticate with, and every auth cookie the response sets is
// renamed back, so the library reads, renews and expires the frame's session alone. A renewal there
// never writes the site's session, so a copy left in a partition after the reader signed out
// elsewhere cannot sign them back in everywhere. No token goes out in the JWT header either.
//
// Moved to the site's session of the same account, a request that still carries the embedded
// pair's xsrf token, as the first one after the switch does, is checked against the site's: the
// two cookies are readable by remark42's own script alone, so either proves the same.
//
// Served from the ordinary session, a sign-in at a provider also gets the embedded pair beside the
// site's, and the browser keeps whichever it may. Every other response keeps to the ordinary
// session. A sign-out, framed or not, expires both pairs; a reset of the frame's session by the
// auth library expires the embedded pair alone. The redeem handler turns the embedded session on
// for the response that hands it out, through setEmbedded.
func embeddedSession(tokens *token.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := &frameState{logout: signingOut(r), ordinary: cookieValues(r, authJWTCookie)}
		if framed(r) {
			// remark42's own pages never read the embedded pair, and leave it alone but at sign-out
			st.held = hasCookie(r, embeddedJWTCookie)
			held, mine := embeddedClaims(tokens, r)
			site, seen := seesAccount(tokens, st.ordinary, held)
			// without its xsrf cookie the widget reads the site's, and the pair is a leftover of a
			// sign-out that did not reach the server: it is expired, as that sign-out would have
			st.on = mine && !seen && hasCookie(r, embeddedXSRFCookie)
			st.drop = !st.on && st.held
			st.issue = !st.on && signingIn(r)
			if seen && r.Header.Get(xsrfHeader) == held.ID && held.ID != site.ID {
				r = r.Clone(r.Context())
				r.Header.Set(xsrfHeader, site.ID)
			}
		}
		if st.on {
			r = asEmbedded(r)
		}
		r = r.WithContext(context.WithValue(r.Context(), embeddedKey{}, st))
		next.ServeHTTP(&headerHook{ResponseWriter: w, before: func(int) { embedCookies(st, w.Header()) }}, r)
	})
}

// embeddedClaims parses the embedded JWT r came with. mine is false when there is none or it is
// not a session this server issued
func embeddedClaims(tokens *token.Service, r *http.Request) (claims token.Claims, mine bool) {
	c, err := r.Cookie(embeddedJWTCookie)
	if err != nil {
		return token.Claims{}, false
	}
	claims, err = tokens.Parse(c.Value)
	if err != nil || claims.User == nil || claims.Handshake != nil {
		return token.Claims{}, false
	}
	return claims, true
}

// pastRefreshLimit reports whether claims are a user's and expired more than CookieDuration ago, when the auth
// library refuses the token instead of renewing it
func pastRefreshLimit(tokens *token.Service, claims token.Claims) bool {
	return claims.User != nil && claims.ExpiresAt != nil && time.Since(claims.ExpiresAt.Time) > tokens.CookieDuration
}

// endPastLimit lets a sign-out end a session past the refresh limit, or a later request is served from another one
// the browser holds. The JWT whose id is the request's xsrf token goes on without its expiry, which the auth library
// accepts. That token never leaves the server, so it is signed without ClaimsUpd, which asks the store about the user
// and would hold the sign-out for as long as a remote store does not answer
func endPastLimit(tokens *token.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		xsrf := r.Header.Get(xsrfHeader)
		if !signingOut(r) || xsrf == "" {
			next.ServeHTTP(w, r)
			return
		}
		signer := &token.Service{Opts: tokens.Opts}
		signer.ClaimsUpd = nil
		cookies := r.Cookies()
		kept := make([]string, 0, len(cookies))
		seen, changed := 0, false
		for _, c := range cookies {
			if (c.Name == authJWTCookie || c.Name == embeddedJWTCookie) && seen < maxXSRFCandidates {
				seen++
				if tkn, ok := withoutExpiry(tokens, signer, c.Value, xsrf); ok {
					c.Value, changed = tkn, true
				}
			}
			kept = append(kept, c.Name+"="+c.Value)
		}
		if changed {
			r = withCookies(r, kept)
		}
		next.ServeHTTP(w, r)
	})
}

// withoutExpiry returns the JWT without its expiry when its id is xsrf and it is past the refresh limit. Both are read
// before the signature is checked, as the key can come from a remote store, which a live session has no need to wait for
func withoutExpiry(tokens, signer *token.Service, tkn, xsrf string) (string, bool) {
	var read token.Claims
	if _, _, err := jwt.NewParser().ParseUnverified(tkn, &read); err != nil || read.ID != xsrf || !pastRefreshLimit(tokens, read) {
		return "", false
	}
	claims, err := tokens.Parse(tkn)
	if err != nil {
		return "", false
	}
	claims.ExpiresAt = nil
	tkn, err = signer.Token(claims)
	return tkn, err == nil
}

// withCookies returns r with the given cookies, each written as name=value, in place of its own
func withCookies(r *http.Request, cookies []string) *http.Request {
	r = r.Clone(r.Context())
	r.Header.Del("Cookie")
	if len(cookies) > 0 {
		r.Header.Set("Cookie", strings.Join(cookies, "; "))
	}
	return r
}

// seesAccount returns the first of the ordinary JWTs that is a session of the account and site of
// claims and that the auth library still takes: the frame sees remark42's own session for it
func seesAccount(tokens *token.Service, ordinary []string, claims token.Claims) (token.Claims, bool) {
	if claims.User == nil {
		return token.Claims{}, false
	}
	for _, tkn := range ordinary {
		got, err := tokens.Parse(tkn)
		if err == nil && got.Handshake == nil && got.User != nil && got.User.ID == claims.User.ID &&
			slices.Equal(got.Audience, claims.Audience) && !pastRefreshLimit(tokens, got) {
			return got, true
		}
	}
	return token.Claims{}, false
}

func hasCookie(r *http.Request, name string) bool {
	_, err := r.Cookie(name)
	return err == nil
}

// asEmbedded returns r with the embedded pair under the ordinary names and nothing else to
// authenticate with
func asEmbedded(r *http.Request) *http.Request {
	kept := make([]string, 0, 4)
	for _, c := range r.Cookies() {
		switch c.Name {
		case authJWTCookie, authXSRFCookie:
			continue
		case embeddedJWTCookie:
			c.Name = authJWTCookie
		case embeddedXSRFCookie:
			c.Name = authXSRFCookie
		}
		kept = append(kept, c.Name+"="+c.Value)
	}
	r = withCookies(r, kept)
	r.Header.Del(authJWTHeader)
	return r
}

// embedCookies writes the embedded pair a response needs
func embedCookies(st *frameState, hdr http.Header) {
	if st.on {
		hdr.Del(authJWTHeader)
	}
	lines := hdr.Values("Set-Cookie")
	out := make([]string, 0, len(lines)+2)
	expired, changed := false, false
	for _, line := range lines {
		c, err := http.ParseSetCookie(line)
		if err != nil || (c.Name != authJWTCookie && c.Name != authXSRFCookie) {
			out = append(out, line)
			continue
		}
		gone := c.Value == "" || c.MaxAge < 0
		switch {
		case gone && (st.logout || !st.on):
			// a sign-out ends the session the reader sees and the frame's alike; a reset of the
			// site's session by the auth library leaves the frame's alone
			out, expired = append(out, line), expired || st.logout
			continue
		case st.on:
			// the frame's own session renewed or reset: the site's is not touched
			changed = true
		case st.issue:
			out = append(out, line)
		default:
			out = append(out, line)
			continue
		}
		out = append(out, embeddedCookie(c).String())
	}
	if expired || (st.drop && !st.issue) {
		out = append(out, expiredEmbedded()...)
	}
	if len(out) != len(lines) || changed {
		hdr["Set-Cookie"] = out
	}
}

// embeddedCookie returns c under its embedded name, in the form a frame on another site keeps
func embeddedCookie(c *http.Cookie) *http.Cookie {
	out := *c //nolint:gosec // Secure and SameSite are set below, HttpOnly is the original's
	out.Name = embeddedXSRFCookie
	if c.Name == authJWTCookie {
		out.Name = embeddedJWTCookie
	}
	out.Domain, out.Path = "", "/"
	out.Partitioned, out.Secure, out.SameSite = true, true, http.SameSiteNoneMode
	return &out
}

// expiredEmbedded returns the lines that expire the embedded pair
func expiredEmbedded() []string {
	out := make([]string, 0, 2)
	for _, name := range []string{embeddedJWTCookie, embeddedXSRFCookie} {
		c := &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: name == embeddedJWTCookie, //nolint:gosec // Secure set below
			Secure: true, SameSite: http.SameSiteNoneMode, Partitioned: true}
		out = append(out, c.String())
	}
	return out
}

// partitionedCookieHeader is what a client sends, with the value "1", to be given the cookies of a
// framed widget, see embeddedSession. The widget sends it when the page framing it is on another host
const partitionedCookieHeader = "X-Remark42-Partitioned-Cookie"

// partitionedAuthCookies repeats every expiry of one of the named cookies in its partitioned form:
// Partitioned, Secure and SameSite=None. A widget framed by another host used to keep its session
// in partitioned cookies of the ordinary names, written by the widget itself in header mode. Their
// JWT is HttpOnly, so only the server can clear it, and left behind by a sign-out it is sent ahead
// of the cookie of the next session, which is then refused for as long as the stale one lasts. A
// partitioned cookie is also sent to a top-level page of the site it is keyed to, so the expiry goes
// out whoever asks. Nothing else in a response changes
func partitionedAuthCookies(names ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(&headerHook{ResponseWriter: w, before: func(int) { addPartitionedCopies(w.Header(), names) }}, r)
		})
	}
}

// addPartitionedCopies adds the partitioned form of every expiry of one of the named cookies
func addPartitionedCopies(hdr http.Header, names []string) {
	lines := hdr.Values("Set-Cookie")
	out := make([]string, 0, len(lines)*2)
	for _, line := range lines {
		c, err := http.ParseSetCookie(line)
		if err == nil && slices.Contains(names, c.Name) && !c.Partitioned && c.MaxAge < 0 {
			c.Partitioned, c.Secure, c.SameSite = true, true, http.SameSiteNoneMode
			out = append(out, c.String())
		}
		out = append(out, line)
	}
	if len(out) > len(lines) {
		hdr["Set-Cookie"] = out
	}
}

// maxXSRFCandidates bounds the xsrf tokens a request may offer, and the JWT cookies read to match them
const maxXSRFCandidates = 8

// pickXSRFToken narrows a request's list of xsrf tokens down to the token of its session. The widget
// reads the token from the xsrf cookie, and a site that sets a cookie of the same name on its parent
// domain gives a widget on a subdomain two of them, with nothing to tell which one is remark42's. It
// sends them all then, joined with commas, and this keeps the one that is the id of a JWT cookie the
// request carries, under the ordinary name or the embedded one, so everything after it sees a single
// token as before. A session past the refresh limit counts only when no other matches. The token is
// the id of a session this server signed, which a page on another site cannot read, so a list proves
// no less than a single token does. With no match the first is kept, which fails the check as the
// widget's first pick used to.
func pickXSRFToken(tokens *token.Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			offered := r.Header.Get(xsrfHeader)
			if !strings.Contains(offered, ",") {
				next.ServeHTTP(w, r)
				return
			}
			candidates := make([]string, 0, maxXSRFCandidates)
			for v := range strings.SplitSeq(offered, ",") {
				if v = strings.TrimSpace(v); v != "" {
					candidates = append(candidates, v)
				}
				if len(candidates) == maxXSRFCandidates {
					break
				}
			}
			pick := ""
			if len(candidates) > 0 {
				pick = candidates[0]
			}
			live, old := sessionIDs(r, tokens)
			for _, ids := range [][]string{live, old} {
				if i := slices.IndexFunc(candidates, func(c string) bool { return slices.Contains(ids, c) }); i >= 0 {
					pick = candidates[i]
					break
				}
			}
			r = r.Clone(r.Context())
			r.Header.Del(xsrfHeader)
			if pick != "" {
				r.Header.Set(xsrfHeader, pick)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// sessionIDs returns the ids of the correctly signed JWT cookies r carries, ordinary and embedded. Those past the
// refresh limit are in old
func sessionIDs(r *http.Request, tokens *token.Service) (live, old []string) {
	seen := 0
	for _, c := range r.Cookies() {
		if c.Name != authJWTCookie && c.Name != embeddedJWTCookie {
			continue
		}
		seen++
		if seen > maxXSRFCandidates {
			break
		}
		claims, err := tokens.Parse(c.Value)
		switch {
		case err != nil || claims.ID == "":
		case pastRefreshLimit(tokens, claims):
			old = append(old, claims.ID)
		default:
			live = append(live, claims.ID)
		}
	}
	return live, old
}

// headerHook runs before once, just before the headers of a response are sent, with the status they go out with
type headerHook struct {
	http.ResponseWriter
	before func(code int)
	done   bool
}

func (h *headerHook) run(code int) {
	if !h.done {
		h.done = true
		h.before(code)
	}
}

func (h *headerHook) WriteHeader(code int) {
	h.run(code)
	h.ResponseWriter.WriteHeader(code)
}

func (h *headerHook) Write(b []byte) (int, error) {
	h.run(http.StatusOK)
	return h.ResponseWriter.Write(b)
}

// Flush sends the headers when nothing was written before it, so before has to have run by then
func (h *headerHook) Flush() {
	h.run(http.StatusOK)
	_ = http.NewResponseController(h.ResponseWriter).Flush()
}

// Unwrap lets http.ResponseController reach the writer below
func (h *headerHook) Unwrap() http.ResponseWriter { return h.ResponseWriter }
