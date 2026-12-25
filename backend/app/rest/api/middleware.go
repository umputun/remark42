// Package api middleware: request-scoped HTTP middlewares used by the REST router.
package api

import (
	"fmt"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/didip/tollbooth/v8"
	"github.com/didip/tollbooth/v8/limiter"
	"github.com/go-pkgz/auth/v2/token"
	log "github.com/go-pkgz/lgr"
	R "github.com/go-pkgz/rest"
	"github.com/go-pkgz/rest/realip"
	"github.com/umputun/remark42/backend/app/rest"
	"github.com/umputun/remark42/backend/app/store"
	"golang.org/x/net/idna"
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

// matchSiteID is a middleware rejecting users with mismatch between site param and and User.SiteID
func matchSiteID(next http.Handler) http.Handler {
	fn := func(w http.ResponseWriter, r *http.Request) {
		user, err := rest.GetUserInfo(r)
		if err != nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		// skip for basic auth user
		if user.Name == "admin" && user.ID == "admin" {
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

// rateLimiter creates a rate limiting middleware with proper IP lookup configuration.
// tollbooth v8 requires explicit IP lookup method to be set.
// keys on RemoteAddr, which realIPMiddleware sets to the client IP (from the forwarding
// headers for trusted proxies, otherwise the real socket IP).
//
// tollbooth echoes the client's address and X-Forwarded-For in X-Rate-Limit-Request-* headers on every
// response. The picture, avatar and image proxy responses are cacheable by shared caches, which would then
// hand one visitor's address to the next, so the two headers are removed: on a refused request before
// tollbooth writes the 429, on a passed one before the next handler runs.
func rateLimiter(maxReq float64) func(http.Handler) http.Handler {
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

// panicLog masks the recovery line and leaves the stack trace, logged as a bare string, as it is:
// operators paste it into bug reports, and module paths in it can look like addresses
type panicLog struct {
	l log.L
}

// Logf writes the line to l, masked when it is formatted from arguments
func (p panicLog) Logf(format string, args ...any) {
	if len(args) == 0 {
		p.l.Logf("%s", format)
		return
	}
	rest.MaskedLog{L: p.l}.Logf(format, args...)
}

// maxXSRFCandidates bounds the xsrf tokens a request may offer, and the JWT cookies read to match them
const maxXSRFCandidates = 8

// pickXSRFToken narrows a request's list of xsrf tokens down to the token of its session. The widget
// reads the token from the xsrf cookie, and a site that sets a cookie of the same name on its parent
// domain gives a widget on a subdomain two of them, with nothing to tell which one is remark42's. It
// sends them all then, joined with commas, and this keeps the one that is the id of a JWT cookie the
// request carries, under the ordinary name or the embedded one, so everything after it sees a single
// token as before. The token is the id of a session this server signed, which a page on another site
// cannot read, so a list proves no less than a single token does. With no match the first is kept,
// which fails the check as the widget's first pick used to.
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
			ids := sessionIDs(r, tokens)
			for _, c := range candidates {
				if slices.Contains(ids, c) {
					pick = c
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

// sessionIDs returns the ids of the JWT cookies r carries that tokens accepts, ordinary and embedded
func sessionIDs(r *http.Request, tokens *token.Service) []string {
	var ids []string
	seen := 0
	for _, c := range r.Cookies() {
		if c.Name != authJWTCookie && c.Name != embeddedJWTCookie {
			continue
		}
		seen++
		if seen > maxXSRFCandidates {
			break
		}
		if claims, err := tokens.Parse(c.Value); err == nil && claims.ID != "" {
			ids = append(ids, claims.ID)
		}
	}
	return ids
}

// refuseHotlinks, when on, refuses a request for an uploaded picture from a web page of another host with 403:
// one with an http or https referer whose host is neither the host of remarkURL nor one of allowedHosts, the
// ALLOWED_HOSTS entries, where `*.example.com` stands for the subdomains of example.com as in CSP. The comments
// frame, which remark42 serves from the remarkURL host, is where pictures are shown: the last comments widget
// shows the text of a comment only, and notifications leave pictures out. A request without a referer passes, as
// an image opened on its own or one from a browser that hides the referer has none, and so does a referer of
// another scheme, such as a mobile app's. The answer depends on the referer, so a cache in front is told to keep
// them apart.
func refuseHotlinks(on bool, remarkURL string, allowedHosts []string) func(http.Handler) http.Handler {
	if !on {
		return func(next http.Handler) http.Handler { return next }
	}
	hosts := pictureHosts(remarkURL, allowedHosts)
	return func(next http.Handler) http.Handler {
		if len(hosts) == 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Vary", "Referer")
			if host, ok := hotlinkHost(r.Header.Get("Referer"), hosts); ok {
				log.Printf("[DEBUG] refused picture %s to a page on %s", r.URL.Path, host)
				w.Header().Set("Cache-Control", "no-store")
				rest.SendErrorJSONFromHelper(w, r, http.StatusForbidden, fmt.Errorf("referer %s not allowed", host),
					"picture refused to a page of another site", rest.ErrActionRejected)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// AllowedHost is an ALLOWED_HOSTS entry that names a host. The entries are CSP sources: a host with an optional
// scheme, port and path
type AllowedHost struct {
	Name       string // as written, without the `*.` of a wildcard and without the brackets of an IPv6 address
	Subdomains bool   // written as `*.Name`, which in CSP stands for the subdomains of Name and not for Name itself
	Port       string // empty for any port
}

// ParseAllowedHosts reads the ALLOWED_HOSTS entries, spaces around one included. CSP keywords such as 'self', and a
// lone `*`, name no host and are left out; an entry it can't parse is left out with a warning
func ParseAllowedHosts(entries []string) []AllowedHost {
	var hosts []AllowedHost
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" || entry == "*" || entry == "self" || strings.HasPrefix(entry, "'") || strings.HasPrefix(entry, `"`) {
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

// cspAnyPort is a CSP wildcard port, `:*`, ending the authority of a source, which url.Parse refuses
var cspAnyPort = regexp.MustCompile(`:\*(/|$)`)

// pictureHosts returns the hosts whose pages get uploaded pictures, in the form canonicalHost gives: the host of
// remarkURL and those of allowedHosts on any port, with `*.` before a host that stands for its subdomains
func pictureHosts(remarkURL string, allowedHosts []string) []string {
	var hosts []string
	if own := ownHost(remarkURL); own != "" {
		hosts = append(hosts, own)
	}
	for _, h := range ParseAllowedHosts(allowedHosts) {
		name := canonicalHost(h.Name)
		if h.Subdomains {
			name = "*." + name
		}
		hosts = append(hosts, name)
	}
	return hosts
}

// hotlinkHost returns the host of a web page referer that none of hosts covers, and whether it is one. A host of
// the form `*.example.com` covers the subdomains of example.com
func hotlinkHost(referer string, hosts []string) (string, bool) {
	u, err := url.Parse(referer)
	if referer == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", false
	}
	host := canonicalHost(u.Hostname())
	for _, h := range hosts {
		if base, ok := strings.CutPrefix(h, "*."); ok {
			if strings.HasSuffix(host, "."+base) {
				return "", false
			}
			continue
		}
		if host == h {
			return "", false
		}
	}
	return host, true
}

// ownHost is the host of remarkURL as a browser writes it in a referer, see canonicalHost. Empty for a URL
// that names no host
func ownHost(remarkURL string) string {
	u, err := url.Parse(remarkURL)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return canonicalHost(u.Hostname())
}

// canonicalHost is a host name the way a browser writes it: an internationalised name in its ASCII form, an IP
// address in its shortest form, as ::1 for 0:0:0:0:0:0:0:1, in lower case and without a trailing dot
func canonicalHost(host string) string {
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// partitionedCookieHeader is what a client sends, with the value "1", to be given the cookies of a
// framed widget, see handoffs.sessions. The widget sends it when the page framing it is on another host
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

// writeStallTimeout is how long one chunk of a response may take to leave: a client that reads nothing for that
// long loses the connection, while a response the client keeps reading is written for as long as it takes, as an
// export is. On Linux, unsentLimit lets a blocked write return as the client reads: over loopback, at 8 KB a second,
// a write blocked for about 16 seconds, one per 128 KiB
const writeStallTimeout = 30 * time.Second

// writeStallChunk is the most a single write sends under one deadline, so a large write is timed by its progress
const writeStallChunk = 16 * 1024

// http2StreamWait is how many times writeStallTimeout a chunk of an HTTP/2 stream may take to leave. The streams of a
// connection share it, so a chunk of one waits behind those of the others: streams of equal urgency, which covers
// every client that sends no priority, take turns a frame at a time, and higher-urgency streams go first. Five minutes
// is about six times what 24 streams at 8 KiB a second need, while the connection itself must still make progress
// within writeStallTimeout; a client that withholds a stream's flow control credit holds its R.Throttle slot that long
const http2StreamWait = 10

// stalledWriteLimit cuts a response the client stops reading. Every request holds a slot of R.Throttle until its
// response is written, and the server has no write timeout, as an export can take minutes, so clients that never
// read their responses could otherwise hold all the slots. Each chunk of a response has timeout to leave, streamTimeout
// on HTTP/2, and the clock is stopped between writes, so a handler may take as long as it needs between them. The rest
// of the response, buffered when the handler returns, gets the same time: over HTTP/1.1 under the connection's write
// deadline, over HTTP/2 flushed here
func stalledWriteLimit(timeout, streamTimeout time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rc := http.NewResponseController(w)
			if r.ProtoMajor == 2 {
				sw := &stallWriter{ResponseWriter: w, d: &streamWatch{rc: rc, timeout: streamTimeout}}
				next.ServeHTTP(sw, r)
				if sw.err == nil {
					sw.Flush() // the stream must not be touched once the handler is done
				}
				return
			}
			d := &connDeadline{rc: rc, timeout: timeout, body: r.ContentLength != 0}
			d.disarm() // a deadline left by the previous request on this connection must not cut this one
			defer d.armWrite()
			next.ServeHTTP(&stallWriter{ResponseWriter: w, d: d}, r)
		})
	}
}

// writeClock times a chunk of a response, from arm to disarm
type writeClock interface {
	arm()
	disarm()
}

// connDeadline times a chunk with the connection's write deadline, which over HTTP/1.1 also covers what the server
// writes after the handler returns.
//
// For a request that declares a body, each chunk also gets the same time to read. Before the first chunk leaves with
// the headers, the server reads what the handler left of the body, and a client that never sends it would block that
// write on a read with no deadline. Both deadlines are cleared together, so the handler's own reads of the body stay
// untimed. After the handler returns only the write deadline is set, as the request no longer holds an R.Throttle slot
type connDeadline struct {
	rc      *http.ResponseController
	timeout time.Duration
	body    bool // the request declares a body, of a length or chunked
}

func (c *connDeadline) arm() {
	deadline := time.Now().Add(c.timeout)
	if c.body {
		_ = c.rc.SetReadDeadline(deadline)
	}
	_ = c.rc.SetWriteDeadline(deadline)
}

// armWrite sets the write deadline alone, for what the server writes after the handler returns
func (c *connDeadline) armWrite() { _ = c.rc.SetWriteDeadline(time.Now().Add(c.timeout)) }

func (c *connDeadline) disarm() {
	if c.body {
		_ = c.rc.SetReadDeadline(time.Time{})
	}
	_ = c.rc.SetWriteDeadline(time.Time{})
}

// streamWatch times a chunk of an HTTP/2 stream on a clock of its own and, when it runs out, resets the stream with
// a deadline already passed, which resets it at once. A deadline set ahead would start a timer of Go's server, and one
// set on a stream that has just closed is never stopped and holds the connection until it fires
type streamWatch struct {
	rc      *http.ResponseController
	timeout time.Duration
	mu      sync.Mutex
	gen     int // moves on with every arm and disarm, so a timer that fires after its chunk does nothing
	timer   *time.Timer
}

func (s *streamWatch) arm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	gen := s.gen
	s.timer = time.AfterFunc(s.timeout, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.gen == gen {
			_ = s.rc.SetWriteDeadline(time.Now().Add(-time.Second))
		}
	})
}

func (s *streamWatch) disarm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
}

// stallWriter times each chunk of a response
type stallWriter struct {
	http.ResponseWriter
	d   writeClock
	err error // the first failed write; the connection or the stream is gone after it
}

func (s *stallWriter) WriteHeader(code int) {
	s.d.arm()
	s.ResponseWriter.WriteHeader(code)
	s.d.disarm()
}

func (s *stallWriter) Write(b []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	written := 0
	for len(b) > 0 {
		chunk := b[:min(len(b), writeStallChunk)]
		s.d.arm()
		n, err := s.ResponseWriter.Write(chunk)
		s.d.disarm()
		written += n
		if err != nil {
			s.err = err
			return written, err
		}
		b = b[len(chunk):]
	}
	return written, nil
}

// Flush sends what is buffered, timed as a chunk
func (s *stallWriter) Flush() {
	s.d.arm()
	_ = http.NewResponseController(s.ResponseWriter).Flush()
	s.d.disarm()
}

// Unwrap lets http.ResponseController reach the writer below
func (s *stallWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }
