package proxy

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	log "github.com/go-pkgz/lgr"
	"github.com/go-pkgz/repeater/v2"
	nethtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/idna"

	"github.com/umputun/remark42/backend/app/rest"
	"github.com/umputun/remark42/backend/app/safehttp"
	"github.com/umputun/remark42/backend/app/store/image"
)

// errInvalidUpstreamContentType is returned by downloadImage when the upstream's
// Content-Type header is not image/*. The handler checks via errors.Is to convert
// it into a 400 (input rejected) instead of the generic 404 (fetch failed).
var errInvalidUpstreamContentType = errors.New("invalid upstream content type")

// Image extracts image src from comment's html and provides proxy for them
// this is needed to keep remark42 running behind of HTTPS serve all images via https
type Image struct {
	RemarkURL     string
	RoutePath     string
	HTTP2HTTPS    bool
	CacheExternal bool
	Timeout       time.Duration
	ImageService  *image.Service
	// Secret keys the signatures of proxied image urls. Without it no url is signed and the handler serves none
	Secret string
	// Transport, if non-nil, is used as-is for outbound image fetches and is the
	// caller's responsibility to make SSRF-safe. When nil, safehttp.Transport()
	// is installed, which refuses any private/reserved target, also through an
	// outbound proxy, and resolves hostnames to defeat DNS rebinding.
	Transport http.RoundTripper
}

// Convert img src links to proxied links depends on enabled options.
// The src is set on the parsed element: in the html text it is escaped (& is &amp;) and can occur outside src,
// so searching the text for it would miss some images and rewrite text that isn't one.
func (p Image) Convert(commentHTML string) string {
	toHTTPS := p.HTTP2HTTPS && !strings.HasPrefix(p.RemarkURL, "http://")
	if !p.CacheExternal && !toHTTPS {
		return commentHTML
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(commentHTML))
	if err != nil {
		// the parser refuses html nested too deep, and the images in it can't be found, so none is left in
		log.Printf("[WARN] can't parse comment to proxy its images, returned it escaped: %v", err)
		return html.EscapeString(commentHTML)
	}
	changed := false
	doc.Find("img").Each(func(_ int, s *goquery.Selection) {
		src, ok := s.Attr("src")
		if !ok || !p.proxied(src, toHTTPS) {
			return
		}
		s.SetAttr("src", p.RemarkURL+p.RoutePath+"?src="+base64.URLEncoding.EncodeToString([]byte(src)))
		changed = true
	})
	if !changed {
		return commentHTML
	}
	resHTML, err := doc.Find("body").Html()
	if err != nil {
		log.Printf("[WARN] can't render comment with proxied images, returned it escaped: %v", err)
		return html.EscapeString(commentHTML)
	}
	return resHTML
}

// proxied reports whether an image src goes through the proxy: any image not served by remark42 itself when
// external images are cached, and a plain http image when they are served over https
func (p Image) proxied(src string, toHTTPS bool) bool {
	if src == "" {
		return false
	}
	if toHTTPS && len(src) >= len("http://") && strings.EqualFold(src[:len("http://")], "http://") {
		return true
	}
	// the slash keeps https://remark42.example.com.attacker.example and https://remark42.example.com@attacker.example out
	return p.CacheExternal && !strings.HasPrefix(src, p.RemarkURL+"/")
}

// etagVersionPrefix is the security-version tag bumped whenever cached responses for the
// same src need to be invalidated. Pre-fix responses were served as text/html and cached
// by browsers/proxies under ETag `"<base64(src)>"`; the prefix invalidates those validators
// so revalidating clients get a fresh 200 instead of letting the cached HTML 304.
//
// LIMITATION: with the 30-day max-age below, browsers serve pre-fix bytes from their
// local cache without contacting the server until that TTL expires or the cache is
// evicted under memory pressure. The prefix only helps clients that revalidate during
// the cached lifetime (Ctrl+R, intermediaries, post-expiry use). Operators running a
// CDN/edge cache in front of remark42 should purge /api/v1/img after deploy. The
// realistic exposure is narrow: cache carryover only affects users who navigated
// top-level to an attacker URL pre-fix and still have that URL cached — the normal
// <img> embed path cached text/html but never executed it.
const etagVersionPrefix = "v2:"

// Handler returns http handler respond to proxied request
func (p Image) Handler(w http.ResponseWriter, r *http.Request) {
	rest.SetImageDefenseHeaders(w)

	query := r.URL.Query()
	srcParam := query.Get("src")
	// the handler serves only the urls remark42 signed in the comments and previews it returned, see SignURLs
	valid, ttl := p.checkSignature(query, time.Now())
	if !valid {
		sendImageProxyError(w, r, http.StatusForbidden, errors.New("missing, invalid or expired signature"),
			"image url is not signed", rest.ErrAssetNotFound)
		return
	}
	// a response to a url whose signature expires is cached no longer than the signature is valid
	cacheControl := "max-age=2592000" // 30 days
	if ttl > 0 {
		cacheControl = "max-age=" + strconv.Itoa(int(min(ttl, 30*24*time.Hour)/time.Second))
	}
	src, err := base64.URLEncoding.DecodeString(srcParam)
	if err != nil {
		sendImageProxyError(w, r, http.StatusBadRequest, err, "can't decode image url", rest.ErrDecode)
		return
	}

	imgURL := string(src)
	imgID, err := image.CachedImgID(imgURL)
	if err != nil {
		sendImageProxyError(w, r, http.StatusBadRequest, fmt.Errorf("invalid image url"), "can't parse image url", rest.ErrAssetNotFound)
		return
	}

	// compute the current-version etag once. We don't set it as a response header yet
	// because error paths below must NOT inherit it — otherwise transient failures
	// (4xx) would get cached alongside the 30-day Cache-Control of the success path.
	// The etag (and Cache-Control) are set only on the 304 short-circuit and the
	// validated 200 path.
	etag := `"` + etagVersionPrefix + srcParam + `"`
	// short-circuit revalidation before any cache lookup or upstream fetch: a matching
	// current-version If-None-Match means the client already has bytes from a prior
	// successful (post-fix, validated) 200, so a bodyless 304 is safe and avoids
	// upstream DoS amplification on hot comment pages without CacheExternal.
	if match := r.Header.Get("If-None-Match"); match != "" && rest.EtagMatches(match, etag) {
		w.Header().Set("Etag", etag)
		w.Header().Set("Cache-Control", cacheControl)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	// a stored copy is there when CacheExternal is on and a posted comment shows the image, see
	// image.Service.SubmitExternal. A request alone never stores an image, even a signed one: a preview's url is
	// signed too, and the image service decides what a comment keeps
	img, _ := p.ImageService.Load(imgID)
	if img == nil {
		img, err = p.downloadImage(r.Context(), imgURL)
		if err != nil {
			log.Printf("[WARN] failed to download image: %v", err)
			if errors.Is(err, errInvalidUpstreamContentType) {
				sendImageProxyError(w, r, http.StatusBadRequest, fmt.Errorf("invalid content type"), "invalid content type", rest.ErrImgNotFound)
				return
			}
			sendImageProxyError(w, r, http.StatusNotFound, fmt.Errorf("failed to fetch"), "can't get image", rest.ErrAssetNotFound)
			return
		}
	}

	// validate body bytes are actually an image — never trust upstream Content-Type or cache
	contentType, err := rest.SafeImgContentType(img)
	if err != nil {
		log.Printf("[WARN] rejecting non-image content from %s: %v", imgURL, err)
		sendImageProxyError(w, r, http.StatusUnsupportedMediaType, err, "invalid image content", rest.ErrImgNotFound)
		return
	}

	// success path: long-lived client cache with etag for cheap revalidation. 30-day
	// TTL keeps the proxy efficient for hot pages; when clients DO revalidate
	// (Ctrl+R, intermediaries, post-expiry), the versioned etag ensures pre-fix
	// poisoned validators don't match and a fresh validated 200 is returned. See
	// etagVersionPrefix godoc for the limitation on browser-local caches.
	w.Header().Set("Etag", etag)
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("Content-Type", contentType)
	_, err = io.Copy(w, bytes.NewReader(img))
	if err != nil {
		log.Printf("[WARN] can't copy image stream, %s", err)
	}
}

// the query parameters of a proxied image url holding its signature and, for a signature that expires, the unix
// time it expires at
const (
	sigParam = "sig"
	expParam = "exp"
)

// signingKey derives the key of image url signatures from Secret, so that a signature is never a value
// signed with Secret itself for some other use, such as an auth token
func (p Image) signingKey() []byte {
	mac := hmac.New(sha256.New, []byte(p.Secret))
	mac.Write([]byte("remark42 image proxy url"))
	return mac.Sum(nil)
}

// signature returns the signature of a proxied image url by its src query parameter, one that expires at the
// unix time exp or, for a zero exp, never. The two kinds sign differently prefixed messages, so neither can
// pass for the other
func (p Image) signature(src string, exp int64) string {
	msg := "p:" + src
	if exp != 0 {
		msg = "e:" + strconv.FormatInt(exp, 10) + ":" + src
	}
	mac := hmac.New(sha256.New, p.signingKey())
	mac.Write([]byte(msg))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

// checkSignature reports whether the query of a proxied image request carries a valid signature of its src,
// and, for one that expires, how long before it does. Nothing is valid without Secret
func (p Image) checkSignature(q url.Values, now time.Time) (valid bool, ttl time.Duration) {
	src, sig := q.Get("src"), q.Get(sigParam)
	if p.Secret == "" || src == "" || sig == "" {
		return false, 0
	}
	var exp int64
	if e := q.Get(expParam); e != "" {
		var err error
		if exp, err = strconv.ParseInt(e, 10, 64); err != nil || exp <= now.Unix() {
			return false, 0
		}
		ttl = time.Unix(exp, 0).Sub(now)
	}
	return hmac.Equal([]byte(sig), []byte(p.signature(src, exp))), ttl
}

// SignURLs adds a signature that never expires to every image of commentHTML served by the proxy of this
// remark42, the signature Handler requires, and to a link to one of those images, which comments stored by
// earlier releases may hold. It runs as a comment is read, so the stored text keeps the urls without it and
// the images of comments stored before signing are signed too. A src under either scheme of RemarkURL counts,
// as remark42 may have moved from http to https, and so does one naming the scheme's default port or omitting
// it. A signature already in a src is replaced. The text is returned as it is when it has no such image or
// can't be parsed
func (p Image) SignURLs(commentHTML string) string {
	return p.signURLs(commentHTML, 0)
}

// SignURLsUntil is SignURLs with signatures that expire at until, for the images of a comment preview, which
// is not posted and so must not hand out a signature for good
func (p Image) SignURLsUntil(commentHTML string, until time.Time) string {
	return p.signURLs(commentHTML, until.Unix())
}

// htmlPart is a piece of tokenized html: a start tag, with its token, or anything else as it is in the text
type htmlPart struct {
	raw string
	tok *nethtml.Token
}

func (p Image) signURLs(commentHTML string, exp int64) string {
	if p.Secret == "" || !strings.Contains(commentHTML, p.RoutePath+"?") {
		return commentHTML
	}
	own, err := url.Parse(p.RemarkURL + p.RoutePath)
	if err != nil {
		return commentHTML
	}
	var parts []htmlPart
	shown := map[string]bool{} // src parameters of the proxied images the comment shows
	z := nethtml.NewTokenizer(strings.NewReader(commentHTML))
	for {
		tt := z.Next()
		if tt == nethtml.ErrorToken {
			if !errors.Is(z.Err(), io.EOF) {
				return commentHTML // keep the text as it is instead of writing out part of it
			}
			break
		}
		part := htmlPart{raw: string(z.Raw())}
		if tt == nethtml.StartTagToken || tt == nethtml.SelfClosingTagToken {
			tok := z.Token()
			part.tok = &tok
			if tok.DataAtom == atom.Img {
				if _, src, ok := ownProxied(attrVal(tok, "src"), own); ok {
					shown[src] = true
				}
			}
		}
		parts = append(parts, part)
	}
	if len(shown) == 0 {
		return commentHTML
	}
	var b strings.Builder
	for _, part := range parts {
		if part.tok == nil || !p.signTagURL(part.tok, own, shown, exp) {
			b.WriteString(part.raw)
			continue
		}
		b.WriteString(part.tok.String())
	}
	return b.String()
}

// signTagURL signs the src of an <img> token or the href of an <a> or <area> token pointing at the proxy own for one of
// the images shown, reporting whether the token changed. A link is signed only for an image the comment shows,
// so a link to the proxy alone gets no signature. The signed url keeps only the src query parameter of the
// original besides the signature
func (p Image) signTagURL(tok *nethtml.Token, own *url.URL, shown map[string]bool, exp int64) bool {
	key := ""
	switch tok.DataAtom {
	case atom.Img:
		key = "src"
	case atom.A, atom.Area:
		key = "href"
	default:
		return false
	}
	for i, attr := range tok.Attr {
		if attr.Key != key {
			continue
		}
		u, src, ok := ownProxied(attr.Val, own)
		if !ok || !shown[src] {
			return false
		}
		q := "src=" + queryValue(src)
		if exp != 0 {
			q += "&" + expParam + "=" + strconv.FormatInt(exp, 10)
		}
		u.RawQuery = q + "&" + sigParam + "=" + p.signature(src, exp)
		u.Fragment, u.RawFragment = "", ""
		tok.Attr[i].Val = u.String()
		return true
	}
	return false
}

// ownProxied parses link as a url of the proxy own and returns it with its src query parameter. The scheme may
// be http or https and the default port of the link's scheme may be named or left out
func ownProxied(link string, own *url.URL) (u *url.URL, src string, ok bool) {
	if link == "" {
		return nil, "", false
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		hostKey(u) != hostKey(own) || u.Path != own.Path {
		return nil, "", false
	}
	if src = u.Query().Get("src"); src == "" {
		return nil, "", false
	}
	return u, src, true
}

// hostKey is the host of u in one spelling, so that two spellings of the same host match: an IP address in its
// canonical form, a domain name in its ASCII form, which a Unicode name and its Punycode spelling share. The port
// follows, without the default port of u's scheme
func hostKey(u *url.URL) string {
	port := u.Port()
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	host := u.Hostname()
	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.String()
	} else if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii
	}
	return strings.ToLower(host) + ":" + port
}

// attrVal returns the value of the attribute key of tok, empty when it has none
func attrVal(tok nethtml.Token, key string) string {
	for _, attr := range tok.Attr {
		if attr.Key == key {
			return attr.Val
		}
	}
	return ""
}

// queryValue escapes v for a url query, keeping a base64 value, as the proxy's src is, as it is
func queryValue(v string) string {
	if strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_=") == "" {
		return v
	}
	return url.QueryEscape(v)
}

// sendImageProxyError writes a no-store error response so a transient failure (4xx)
// cannot inherit the success path's 30-day Cache-Control or the versioned ETag, which
// would otherwise pin the error in the browser/intermediary cache for that TTL.
// Defense headers from SetImageDefenseHeaders at the top of the handler survive.
func sendImageProxyError(w http.ResponseWriter, r *http.Request, status int, err error, details string, errCode int) {
	w.Header().Set("Cache-Control", "no-store")
	rest.SendErrorJSONFromHelper(w, r, status, err, details, errCode)
}

// Download fetches an external image for storing, with the limits and checks the proxy applies to it
func (p Image) Download(ctx context.Context, imgURL string) ([]byte, error) {
	return p.downloadImage(ctx, imgURL)
}

// transport returns Transport, or when it is nil safehttp.Transport() without compression: an image is read up
// to the size limit as it was sent, and asking for gzip would let a site send a few kilobytes that unpack into
// a full-size image
func (p Image) transport() http.RoundTripper {
	if p.Transport != nil {
		return p.Transport
	}
	t := safehttp.Transport()
	t.DisableCompression = true
	return t
}

// download an image.
func (p Image) downloadImage(ctx context.Context, imgURL string) ([]byte, error) {
	log.Printf("[DEBUG] downloading image %s", imgURL)

	timeout := 60 * time.Second // default
	if p.Timeout > 0 {
		timeout = p.Timeout
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := http.Client{
		Timeout:   30 * time.Second,
		Transport: p.transport(),
	}
	defer client.CloseIdleConnections()
	var resp *http.Response
	rep := repeater.NewFixed(5, time.Second)
	// a refused address stays refused, and a name the resolver doesn't know stays unknown (the resolver retries
	// on its own); retrying either only delays the failure, and a delay that differs between the two would tell
	// a visitor which internal host names exist
	rep.SetErrorClassifier(func(err error) bool {
		var dnsErr *net.DNSError
		return !errors.Is(err, safehttp.ErrPrivateAddress) && !errors.As(err, &dnsErr)
	})
	err := rep.Do(ctx, func() error {
		var e error
		// SSRF safety: client.Transport is safehttp.Transport() when p.Transport is nil
		// (see Image.Transport contract above); when caller supplies a transport they
		// own SSRF safety for that path.
		req, e := http.NewRequest("GET", imgURL, http.NoBody) //nolint:gosec // see comment above
		if e != nil {
			return fmt.Errorf("failed to make request for %s: %w", imgURL, e)
		}
		resp, e = client.Do(req.WithContext(ctx)) //nolint:bodyclose,gosec // body closed in defer; transport contract above
		return e
	})
	if err != nil {
		return nil, fmt.Errorf("can't download image %s: %w", imgURL, err)
	}
	defer resp.Body.Close() //nolint gosec // we don't care about response body

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("got unsuccessful response status %d while fetching %s", resp.StatusCode, imgURL)
	}

	contentType := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(contentType, "image/") {
		return nil, fmt.Errorf("%w: %s", errInvalidUpstreamContentType, contentType)
	}

	maxSize := 5 * 1024 * 1024 // 5MB default
	if p.ImageService != nil && p.ImageService.MaxSize > 0 {
		maxSize = p.ImageService.MaxSize
	}
	lr := io.LimitReader(resp.Body, int64(maxSize)+1)
	imgData, err := io.ReadAll(lr)
	if err != nil {
		return nil, fmt.Errorf("unable to read image body: %w", err)
	}
	if len(imgData) > maxSize {
		return nil, fmt.Errorf("image is too large")
	}
	return imgData, nil
}
