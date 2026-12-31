// Package api middleware: request-scoped HTTP middlewares used by the REST router.
package api

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/didip/tollbooth/v8"
	"github.com/didip/tollbooth/v8/limiter"
	"github.com/go-pkgz/auth/v2/token"
	log "github.com/go-pkgz/lgr"
	R "github.com/go-pkgz/rest"
	"github.com/go-pkgz/rest/realip"
	"golang.org/x/net/idna"

	"github.com/umputun/remark42/backend/app/rest"
	"github.com/umputun/remark42/backend/app/store"
)

// realIPMiddleware sets RemoteAddr to the client IP that per-IP controls (rate limiting, vote dedup,
// comment IP, anonymous id) and the request log key on. With trusted proxies configured, the address
// comes from the forwarding headers only when the direct peer is one of them, X-Real-IP ahead of
// X-Forwarded-For, and the headers are dropped from the request, see R.RealIPWithTrustedProxies; any
// other peer is known by its socket IP.
//
// With no trusted proxies configured it falls back to trusting the headers from any client (the
// historical behavior). That is spoofable by design, so operators running behind a reverse proxy
// should set --trusted-proxy to the proxy's address — see the "trusted proxy" docs.
func realIPMiddleware(trustedProxies []*net.IPNet) func(http.Handler) http.Handler {
	if len(trustedProxies) == 0 {
		return R.RealIP
	}
	// X-Real-IP first: behind nginx in Docker the proxy's own peer, the network gateway, is inside the trusted
	// range, and X-Forwarded-For alone would walk past it to whatever the client put in front
	return R.RealIPWithTrustedProxies(trustedProxies, realip.PreferXRealIP())
}

// TrustsAnyPeer reports whether the trusted-proxy list contains a catch-all (0.0.0.0/0, ::/0 or a
// v4-mapped one), which trusts forwarding headers from every client and re-opens the IP-spoofing bypass.
func TrustsAnyPeer(cidrs []*net.IPNet) bool {
	return realip.TrustsAnyPeer(cidrs)
}

// ParseTrustedProxies parses a list of trusted-proxy entries into CIDRs. Each entry may be a CIDR
// (e.g. 172.16.0.0/12) or a bare IP (treated as a single host). Blank entries are skipped; a
// malformed entry is a hard error so a typo can't silently disable proxy trust.
func ParseTrustedProxies(entries []string) ([]*net.IPNet, error) {
	return realip.ParseTrustedProxies(entries)
}

// corsMiddleware builds the CORS middleware for the public API. With AllowedOrigins
// "*" and credentials enabled, rest.CORS reflects the request Origin into
// Access-Control-Allow-Origin (rather than a literal "*"), which browsers require
// for credentialed cross-origin requests.
//
// That combination is refused by default upstream, so it has to be asked for by name with
// CorsUnsafeAnyOriginWithCredentials. The wildcard stays because the comment widget is embedded on
// arbitrary third-party sites, which makes the set of origins unknowable. The consequence it carries
// is that any site a signed-in user visits can read authenticated responses, so state-changing
// requests have to keep being protected by something other than the origin: X-XSRF-Token for
// cookie sessions, rejectCrossSiteBasicAuth for Basic auth.
func corsMiddleware() func(http.Handler) http.Handler {
	return R.CORS(
		R.CorsAllowedOrigins("*"),
		R.CorsAllowedMethods("GET", "POST", "PUT", "DELETE", "OPTIONS"),
		R.CorsAllowedHeaders("Accept", "Authorization", "Content-Type", "X-XSRF-Token", "X-JWT"),
		R.CorsExposedHeaders("Authorization"),
		R.CorsAllowCredentials(true),
		R.CorsUnsafeAnyOriginWithCredentials(true),
		R.CorsMaxAge(300),
	)
}

// rejectHead rejects HEAD requests with 405, advertising the given allowed methods in
// the Allow header. net/http.ServeMux routes HEAD to a "GET ..." handler, but per RFC
// 9110 GET/HEAD are safe methods; this guard is applied to the few GET routes whose
// handlers mutate state so they cannot be triggered by a (nominally side-effect-free)
// HEAD, preserving the pre-routegroup behavior. allow lists every method the resource
// supports (e.g. "GET" or "GET, POST") so the 405 Allow header is accurate.
func rejectHead(allow string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.Header().Set("Allow", allow)
				http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// rejectAnonUser is a middleware rejecting anonymous users
func rejectAnonUser(next http.Handler) http.Handler {
	fn := func(w http.ResponseWriter, r *http.Request) {
		user, err := rest.GetUserInfo(r)
		if err != nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		if strings.HasPrefix(user.ID, "anonymous_") {
			http.Error(w, "Access denied", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}
	return http.HandlerFunc(fn)
}

// shownUserHeader is what the widget sends with the id of the user it shows as signed in, percent-encoded
const shownUserHeader = "X-Remark42-User"

// matchShownUser is a middleware refusing a request authenticated as another user than the one its client shows.
// A browser can hold sessions of two accounts, and once one of them ends, a request of a tab that still shows its
// user is authenticated by the other. A client that sends no header is not checked
func matchShownUser(next http.Handler) http.Handler {
	fn := func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get(shownUserHeader)
		if header == "" {
			next.ServeHTTP(w, r)
			return
		}
		user, err := rest.GetUserInfo(r)
		if err != nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if shown, err := url.PathUnescape(header); err != nil || user.ID != shown {
			rest.SendErrorJSON(w, r, http.StatusForbidden, errors.New("another user is signed in"), "request rejected", rest.ErrUserMismatch)
			return
		}
		next.ServeHTTP(w, r)
	}
	return http.HandlerFunc(fn)
}

// adminOnly is a middleware refusing everybody but admins. It runs after matchShownUser, which tells a client that still
// shows an admin that somebody else is signed in, so it can't authenticate the request as Authenticator.AdminOnly does
func adminOnly(next http.Handler) http.Handler {
	fn := func(w http.ResponseWriter, r *http.Request) {
		user, err := rest.GetUserInfo(r)
		if err != nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if !user.Admin {
			http.Error(w, "Access denied", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}
	return http.HandlerFunc(fn)
}

// isBasicAuthAdmin tells the admin of every site, signed in with the password, from a user with the same name and ID
// whose token was issued for one site
func isBasicAuthAdmin(user store.User) bool {
	return user.Name == "admin" && user.ID == "admin" && user.SiteID == ""
}

// matchSiteID is a middleware rejecting users with mismatch between site param and and User.SiteID
func matchSiteID(next http.Handler) http.Handler {
	fn := func(w http.ResponseWriter, r *http.Request) {
		user, err := rest.GetUserInfo(r)
		if err != nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		// skip for basic auth user
		if isBasicAuthAdmin(user) {
			next.ServeHTTP(w, r)
			return
		}

		siteID := r.URL.Query().Get("site")
		// require an explicit site so the user.SiteID check below cannot be bypassed
		// by simply omitting the query parameter
		if siteID == "" || user.SiteID != siteID {
			http.Error(w, "Access denied", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}
	return http.HandlerFunc(fn)
}

// ownOrigin is remarkURL's origin as a browser writes it in an Origin header: an internationalised
// host in its ASCII form and the default port left out. Compare it with strings.EqualFold, since
// the host may be spelled in any case. Empty for a URL that names no host
func ownOrigin(remarkURL string) string {
	u, err := url.Parse(remarkURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String() // an IP address the way a browser writes it, as ::1 for 0:0:0:0:0:0:0:1
	} else if ascii, aerr := idna.Lookup.ToASCII(host); aerr == nil {
		host = ascii
	}
	defaultPort := (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80")
	if port := u.Port(); port != "" && !defaultPort {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") { // an IPv6 literal keeps its brackets
		host = "[" + host + "]"
	}
	return u.Scheme + "://" + host
}

// rejectCrossSiteBasicAuth refuses Basic-auth requests a browser marks as cross-site or sends
// from another origin. Basic auth skips the XSRF check, and the reflected CORS policy would let
// any page drive the API with credentials a browser has cached. CLI tools send neither header.
func (s *Rest) rejectCrossSiteBasicAuth(next http.Handler) http.Handler {
	own := ownOrigin(s.RemarkURL)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); !ok {
			next.ServeHTTP(w, r)
			return
		}
		origin := r.Header.Get("Origin")
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" || (origin != "" && !strings.EqualFold(origin, own)) {
			log.Printf("[WARN] cross-site basic auth request rejected, origin %q, %s %s", origin, r.Method, r.URL.Path)
			http.Error(w, "Access denied", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// cacheControl is a middleware setting cache expiration and a validator. The etag is built from the
// version, the url and the fingerprint of what the request is answered with, and a request whose
// fingerprint is empty gets no etag, since there is nothing to validate it against
func cacheControl(expiration time.Duration, version string, fingerprint func(*http.Request) string) func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", fmt.Sprintf("max-age=%d, no-cache", int(expiration.Seconds())))

			content := fingerprint(r)
			if content == "" {
				h.ServeHTTP(w, r)
				return
			}
			e := `"` + store.EncodeID(version+":"+r.URL.String()+":"+content) + `"`
			w.Header().Set("Etag", e)

			if match := r.Header.Get("If-None-Match"); match != "" {
				if strings.Contains(match, e) {
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
			h.ServeHTTP(w, r)
		}
		return http.HandlerFunc(fn)
	}
}

// apiCSPMiddleware overrides the global Content-Security-Policy on /api/v1 routes
// with a strict, default-deny policy. The global CSP (securityHeadersMiddleware) keeps
// 'self' 'unsafe-inline' for script-src/style-src because the widget HTML pages
// (/web/*.html) need inline bootstrap blocks. API responses serve JSON, XML/RSS, or
// images — none of those should ever execute scripts when rendered, so they get the
// strictest policy available as defense-in-depth against future trust-boundary bugs.
//
// Image-serving handlers (/api/v1/img, /api/v1/picture/{user}/{id}) re-apply the same
// rest.StrictImageCSP value at the handler level and additionally set Content-Disposition:
// inline; filename="image" (framing the response as a file rather than a renderable
// document) and X-Content-Type-Options: nosniff. The CSP re-apply is intentional belt-and-
// braces: if a future route refactor bypasses this middleware, the image handlers still
// emit the policy.
func apiCSPMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", rest.StrictImageCSP)
		next.ServeHTTP(w, r)
	})
}

// securityHeadersMiddleware sets security-related headers:
//   - Content-Security-Policy: controls which resources the browser is allowed to load
//   - Permissions-Policy: disables browser features (camera, mic, etc.) not needed by a comment widget
//   - X-Content-Type-Options: prevents browsers from MIME-sniffing responses away from the declared type,
//     stopping e.g. a user-uploaded image from being reinterpreted as executable HTML/JS
//   - Referrer-Policy: controls how much URL information leaks in the Referer header on cross-origin
//     requests; "strict-origin-when-cross-origin" sends only the origin (no path) to other domains
//     and nothing at all on HTTPS→HTTP downgrades
func securityHeadersMiddleware(imageProxyEnabled bool, allowedAncestors []string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			imgSrc := "*"
			if imageProxyEnabled {
				imgSrc = "'self'"
			}
			frameAncestors := "*"
			if len(allowedAncestors) > 0 {
				frameAncestors = strings.Join(allowedAncestors, " ")
			}
			// font-src is set to 'none' (no @font-face / no base64 fonts in the bundle).
			w.Header().Set("Content-Security-Policy", fmt.Sprintf("default-src 'none'; base-uri 'none'; form-action 'none'; connect-src 'self'; frame-src 'self' mailto:; img-src %s; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; font-src 'none'; object-src 'none'; frame-ancestors %s;", imgSrc, frameAncestors))
			w.Header().Set("Permissions-Policy", "accelerometer=(), autoplay=(), camera=(), cross-origin-isolated=(), display-capture=(), encrypted-media=(), fullscreen=(), geolocation=(), gyroscope=(), keyboard-map=(), magnetometer=(), microphone=(), midi=(), payment=(), picture-in-picture=(), publickey-credentials-get=(), screen-wake-lock=(), sync-xhr=(), usb=(), xr-spatial-tracking=(), clipboard-read=(), clipboard-write=(), gamepad=(), hid=(), idle-detection=(), interest-cohort=(), serial=(), unload=(), window-management=()")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
			next.ServeHTTP(w, r)
		})
	}
}

// subscribersOnly is a middleware rejecting users without a paid status that is still running
func subscribersOnly(enable bool) func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			if enable {
				user, err := token.GetUserInfo(r)
				if err != nil {
					http.Error(w, "Unauthorized", http.StatusUnauthorized)
					return
				}
				if !rest.PaidSubActive(user, time.Now()) {
					http.Error(w, "Access denied", http.StatusForbidden)
					return
				}
			}
			h.ServeHTTP(w, r)
		}
		return http.HandlerFunc(fn)
	}
}

// QueryTokenParam is the query parameter the auth library is told to read a token from. It has to
// be given a name, because left empty it falls back to "token", which carries the delete-me token.
// The library is also told not to read a token from the query at all (auth.Opts.DisableJWTQuery), so a
// token in a URL, where somebody else can put one, authenticates nothing.
const QueryTokenParam = "jwt"

// rejectEmbedded refuses a request the browser makes for an embedded resource: an image, a script,
// a stylesheet, a frame. Browsers name what a request is for in Sec-Fetch-Dest, "empty" for a call
// made from script and "document" for a page or a window, and those two are how the widget and the
// sign-in windows reach the auth routes. The routes answer a plain GET by setting or expiring the
// session cookies, so one of their URLs must not work as the source of an image in a comment.
// A client that does not send the header, as command-line tools do not, is let through.
func rejectEmbedded(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Sec-Fetch-Dest") {
		case "", "empty", "document":
			next.ServeHTTP(w, r)
		default:
			http.Error(w, "Access denied", http.StatusForbidden)
		}
	})
}

// authRoutePrefix is where the auth handler is mounted
const authRoutePrefix = "/auth/"

// isPlainEmail reports whether s is an email address and nothing else. net/mail parses a mailbox
// the way a mail header writes it, so it also takes a display name, a comment, a group and a
// quoted local part, and the free text of those would end up in the mail sent to the address
func isPlainEmail(s string) bool {
	addr, err := mail.ParseAddress(s)
	if err != nil || addr.Address != s {
		return false
	}
	// net/mail lets any non-ASCII rune into an address, spaces and invisible ones included
	return !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}

var errSiteNotEnabled = errors.New("site is not enabled")

// enabledSiteOnly is a middleware for auth endpoints. It refuses a sign-in when the site or the aud query parameter
// names a site that the admin store does not confirm to be enabled. A remote store can answer for an unknown site
// with an error, so an error refuses the sign-in too
func enabledSiteOnly(enabled func(siteID string) (bool, error)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/login") { // sign-out and the session probe work for any site
				next.ServeHTTP(w, r)
				return
			}
			for _, param := range []string{"site", "aud"} {
				site := r.URL.Query().Get(param)
				if site == "" {
					continue
				}
				ok, err := enabled(site)
				if err == nil && !ok {
					err = errSiteNotEnabled
				}
				if err != nil {
					rest.SendErrorJSONAs(w, r, http.StatusForbidden, err, errSiteNotEnabled, "sign-in refused", rest.ErrSiteNotFound)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// validEmailAuth is a middleware for auth endpoints for email method.
// it rejects login request if user, site or email are suspicious
func validEmailAuth() func(http.Handler) http.Handler {

	reSite := regexp.MustCompile(`^[a-zA-Z\d\s_.-]{1,64}$`)

	return func(h http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {

			if r.URL.Path != authRoutePrefix+"email/login" {
				// not email login, skip the check
				h.ServeHTTP(w, r)
				return
			}

			if u := r.URL.Query().Get("user"); u != "" {
				// the rule of anonymous login, without dots: the name goes into the confirmation mail to an
				// address nobody has confirmed yet, where a dotted name can be a domain a mail client links
				if store.CheckUserName(u) != nil || strings.Contains(u, ".") {
					log.Printf("[WARN] suspicious user rejected: %s", store.MaskForLog(u))
					http.Error(w, "Access denied", http.StatusForbidden)
					return
				}
			}

			if a := r.URL.Query().Get("address"); a != "" {
				if _, err := mail.ParseAddress(a); err != nil {
					log.Printf("[WARN] suspicious address rejected: %s", store.MaskForLog(err.Error())) // it can quote the input
					http.Error(w, "Access denied", http.StatusForbidden)
					return
				}
				if !isPlainEmail(a) {
					log.Print("[WARN] suspicious address rejected: more than an address")
					http.Error(w, "Access denied", http.StatusForbidden)
					return
				}
			}

			if s := r.URL.Query().Get("site"); s != "" {
				if !reSite.MatchString(s) {
					log.Printf("[WARN] suspicious site rejected: %s", store.MaskForLog(s))
					http.Error(w, "Access denied", http.StatusForbidden)
					return
				}
			}

			h.ServeHTTP(w, r)
		}
		return http.HandlerFunc(fn)
	}
}

// maxRequests is how many requests a port of the server handles at a time, the others get 503
const maxRequests = 1000

// getBodyTimeout is how long the body of a GET or HEAD request may take to arrive
const getBodyTimeout = 5 * time.Second

// limitRequests lets up to limit requests be handled at a time. No route uses the body of a GET or HEAD, so it is read
// and dropped here, and the request counts once it has arrived in full; 408 if that takes longer than getBodyTimeout
func limitRequests(limit int64) func(http.Handler) http.Handler {
	throttle := R.Throttle(limit) // one count for every handler it wraps
	return func(next http.Handler) http.Handler {
		counted := throttle(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// the length does not tell: an HTTP/2 request that declares 0 bytes can still leave its body open
			if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Body != http.NoBody {
				rc, deadline := http.NewResponseController(w), time.Now().Add(getBodyTimeout)
				_ = rc.SetReadDeadline(deadline)
				if r.ProtoMajor == 1 { // the first read can write "100 Continue"; over HTTP/2 this would end the stream without a 408
					_ = rc.SetWriteDeadline(deadline)
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					_ = r.Body.Close() // under the deadline, as the server reads the rest of an open body before it answers
					code := http.StatusBadRequest
					if !time.Now().Before(deadline) { // the error itself can be another one, as for a chunked body without its end
						code = http.StatusRequestTimeout
					}
					http.Error(w, "can't read request body", code)
					return
				}
				_ = rc.SetReadDeadline(time.Time{})
				_ = rc.SetWriteDeadline(time.Time{})
			}
			counted.ServeHTTP(w, r)
		})
	}
}

// rateLimiter creates a rate limiting middleware with proper IP lookup configuration.
// tollbooth v8 requires explicit IP lookup method to be set.
// keys on RemoteAddr, which realIPMiddleware sets to the client IP (from the forwarding
// headers for trusted proxies, otherwise the real socket IP).
//
// tollbooth echoes the client's address and X-Forwarded-For in X-Rate-Limit-Request-* headers on every
// response. The picture, avatar and image proxy responses are cacheable by shared caches, which would then
// hand one visitor's address to the next, so the two headers are removed: on a refused request before
// tollbooth writes the 429, on a passed one before the next handler runs.
//
// The requests a browser makes for a page of another site are counted apart from the rest, under the same limit, so
// that neither uses up the allowance of the other.
func rateLimiter(maxReq float64) func(http.Handler) http.Handler {
	own, foreign := clientLimiter(maxReq), clientLimiter(maxReq)
	return func(next http.Handler) http.Handler {
		ownNext, foreignNext := own(next), foreign(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" || site == "same-site" {
				foreignNext.ServeHTTP(w, r)
				return
			}
			ownNext.ServeHTTP(w, r)
		})
	}
}

// clientLimiter limits the requests of each client to maxReq a second
func clientLimiter(maxReq float64) func(http.Handler) http.Handler {
	lmt := tollbooth.NewLimiter(maxReq, nil)
	lmt.SetIPLookup(limiter.IPLookup{
		Name:           "RemoteAddr",
		IndexFromRight: 0,
	})
	dropClientAddr := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Del("X-Rate-Limit-Request-Remote-Addr")
		w.Header().Del("X-Rate-Limit-Request-Forwarded-For")
	}
	lmt.SetOnLimitReached(dropClientAddr)
	limit := tollbooth.HTTPMiddleware(lmt)
	// the buckets of clients gone quiet expire, but tollbooth reclaims an expired one only now and then as it adds a
	// new client, so after a spike of distinct clients they would stay in memory; the requests sweep them instead
	sweep := atMostEvery(bucketSweepInterval, lmt.DeleteExpiredTokenBuckets)
	return func(next http.Handler) http.Handler {
		return limit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sweep()
			dropClientAddr(w, r)
			next.ServeHTTP(w, r)
		}))
	}
}

// bucketSweepInterval is how often a rate limiter removes the expired buckets of its clients
const bucketSweepInterval = time.Minute

// atMostEvery returns a func that calls fn, unless fn was called less than interval ago, by this or a concurrent call
func atMostEvery(interval time.Duration, fn func()) func() {
	var last atomic.Int64 // unix nanoseconds of the last call of fn
	last.Store(time.Now().UnixNano())
	return func() {
		now, prev := time.Now().UnixNano(), last.Load()
		if now-prev < interval.Nanoseconds() || !last.CompareAndSwap(prev, now) {
			return
		}
		fn()
	}
}

// widgetLoadLimit is how many requests a second one client may make to each route a comment widget
// calls as it loads. A page can hold several widgets, and each makes these requests at once
const widgetLoadLimit = 20

// widgetLoadLimiter throttles a route group at limit requests a second per client and path, and
// GET requests to the given paths at widgetLoadLimit, or limit where that is higher. A refused
// request on those paths leaves a widget blank or shows a signed-in reader as signed out
func widgetLoadLimiter(limit float64, paths ...string) func(http.Handler) http.Handler {
	group, load := rateLimiter(limit), rateLimiter(max(limit, widgetLoadLimit))
	return func(next http.Handler) http.Handler {
		groupNext, loadNext := group(next), load(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && slices.Contains(paths, r.URL.Path) {
				loadNext.ServeHTTP(w, r)
				return
			}
			groupNext.ServeHTTP(w, r)
		})
	}
}

// authRateLimiter throttles the auth routes: sign-in, sign-out and the providers to 2 requests a
// second per client and path, and the session probe at /auth/status, which every widget makes as
// it loads, to widgetLoadLimit
func authRateLimiter() func(http.Handler) http.Handler {
	return widgetLoadLimiter(2, authRoutePrefix+"status")
}

// recoverer is the panic recovery middleware. Its first line carries the request URL, which holds the address
// during email sign-in, so that line is masked
func recoverer(l log.L) func(http.Handler) http.Handler {
	return R.Recoverer(panicLog{l: l})
}

// panicLog masks the recovery line and leaves the stack trace as it is: operators paste it into bug
// reports, and module paths in it can look like addresses. R.Recoverer logs the stack either as a bare
// string or as the only argument of "%s"
type panicLog struct {
	l log.L
}

// Logf writes the line to l, masked unless it is the stack trace
func (p panicLog) Logf(format string, args ...any) {
	if len(args) == 0 {
		p.l.Logf("%s", format)
		return
	}
	if format == "%s" {
		p.l.Logf(format, args...)
		return
	}
	rest.MaskedLog{L: p.l}.Logf(format, args...)
}

// AllowedHost is an ALLOWED_HOSTS entry that names a host. The entries are CSP sources: a host with an optional
// scheme, port and path
type AllowedHost struct {
	Name       string // as written, without the `*.` of a wildcard and without the brackets of an IPv6 address
	Subdomains bool   // written as `*.Name`, which in CSP stands for the subdomains of Name and not for Name itself
	Port       string // empty for any port
}

// ParseAllowedHosts reads the ALLOWED_HOSTS entries, spaces around one included. CSP keywords such as 'self', a
// lone `*` and a scheme alone, as `https:`, name no host and are left out; an entry it can't parse is left out with a
// warning
func ParseAllowedHosts(entries []string) []AllowedHost {
	var hosts []AllowedHost
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" || entry == "*" || entry == "self" || strings.HasPrefix(entry, "'") || strings.HasPrefix(entry, `"`) ||
			cspScheme.MatchString(entry) {
			continue
		}
		if !strings.Contains(entry, "://") {
			entry = "https://" + entry
		}
		u, err := url.Parse(cspAnyPort.ReplaceAllString(entry, "$1"))
		if err != nil || u.Hostname() == "" {
			log.Printf("[WARN] ALLOWED_HOSTS entry %q names no host, can't parse it", strings.TrimSpace(raw))
			continue
		}
		host := AllowedHost{Port: u.Port()}
		host.Name, host.Subdomains = strings.CutPrefix(u.Hostname(), "*.")
		hosts = append(hosts, host)
	}
	return hosts
}

// cspScheme is a CSP source of a scheme alone
var cspScheme = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*:$`)

// cspAnyPort is a CSP wildcard port, `:*`, ending the authority of a source, which url.Parse refuses
var cspAnyPort = regexp.MustCompile(`:\*(/|$)`)
