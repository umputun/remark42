package service

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-pkgz/lcw/v2"
	log "github.com/go-pkgz/lgr"
	"golang.org/x/net/html"
)

const (
	teCacheMaxRecs = 1000
	teCacheTTL     = 15 * time.Minute
	teMaxPageSize  = 1024 * 1024 // how much of the page is read to find the title, in bytes after decompression
	teMaxHeadSize  = 256 * 1024  // where the title is looked for in a page html.Parse refuses
	teMaxTitleLen  = 512         // maximum length of the title, in runes
	teMaxRedirects = 10
)

// reTitleEnd matches the start of a closing title tag, up to the character that ends the tag name
var reTitleEnd = regexp.MustCompile(`(?i)</title[\t\n\f\r />]`)

var (
	reFormatting = regexp.MustCompile(`(?i)<(/?)((?:b|big|code|em|i|nobr|s|small|strike|strong|tt|u)[\t\n\f\r />])`)
	reLink       = regexp.MustCompile(`(?i)<(/?)((?:a|font)[\t\n\f\r />])`)
	reFontStyled = regexp.MustCompile(`(?i)<font(?:[\t\n\f\r /][^>]*)?[\t\n\f\r /"'](?:color|face|size)[\t\n\f\r =/>]`)
	reAttributes = regexp.MustCompile(`(?i)<(html|body|annotation-xml)([\t\n\f\r /])`)
	reAnnotation = regexp.MustCompile(`(?i)(<annotation-xml)(></y (?:[^>"']|"[^"]*"|'[^']*')*(?:[\t\n\f\r /]|"[^"]*"|'[^']*')encoding[\t\n\f\r ]*=[\t\n\f\r ]*["']?` +
		`(?:text/html|application/xhtml\+xml)["'\t\n\f\r />])`)
	reRenamed = regexp.MustCompile(`(?:<br fmt>)?(</?)(?:span|x|(?i:html|body|annotation-xml)(?: encoding=text/html)?></y) fmt-`)
)

// TitleExtractor gets html title from remote page, cached
type TitleExtractor struct {
	client         http.Client
	cache          lcw.LoadingCache[string]
	allowedDomains []string
}

// NewTitleExtractor makes extractor with cache. If memory cache failed, switching to no-cache.
// Titles are fetched from allowedDomains and their subdomains, and for one written as `*.example.com` from the
// subdomains only
func NewTitleExtractor(client http.Client, allowedDomains []string) *TitleExtractor {
	log.Printf("[DEBUG] creating extractor, allowed domains %+v", allowedDomains)
	res := TitleExtractor{
		client:         client,
		allowedDomains: allowedDomains,
	}
	var err error
	o := lcw.NewOpts[string]()
	res.cache, err = lcw.NewExpirableCache(o.TTL(teCacheTTL), o.MaxKeys(teCacheMaxRecs))
	if err != nil {
		log.Printf("[WARN] failed to make cache, caching disabled for titles, %v", err)
		res.cache = &lcw.Nop[string]{}
	}
	return &res
}

// Get page for url and return title
func (t *TitleExtractor) Get(pageURL string) (string, error) {
	// parse domain of the URL and check if it's in the allowed list
	u, err := url.Parse(pageURL)
	if err != nil {
		return "", fmt.Errorf("failed to parse url %s: %w", pageURL, err)
	}
	if !t.isAllowed(u) {
		return "", fmt.Errorf("domain %s is not allowed", u.Host)
	}
	client := http.Client{
		Timeout:   t.client.Timeout,
		Transport: t.client.Transport,
		// every redirect must lead to an allowed domain too
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= teMaxRedirects {
				return fmt.Errorf("stopped after %d redirects", teMaxRedirects)
			}
			if !t.isAllowed(req.URL) {
				return fmt.Errorf("redirect to domain %s is not allowed", req.URL.Host)
			}
			return nil
		},
	}
	defer client.CloseIdleConnections()
	b, err := t.cache.Get(pageURL, func() (string, error) {
		resp, e := client.Get(pageURL)
		if e != nil {
			return "", fmt.Errorf("failed to load page %s: %w", pageURL, e)
		}
		defer func() {
			if err = resp.Body.Close(); err != nil {
				log.Printf("[WARN] failed to close title extractor body, %v", err)
			}
		}()
		if resp.StatusCode != 200 {
			return "", fmt.Errorf("can't load page %s, code %d", pageURL, resp.StatusCode)
		}

		page, e := readHead(resp.Body)
		if e != nil {
			return "", fmt.Errorf("can't read page %s: %w", pageURL, e)
		}
		title, ok := t.getTitle(page)
		if !ok {
			return "", fmt.Errorf("can't get title for %s", pageURL)
		}
		return title, nil
	})

	// on error save result (empty string) to cache too, so the page is not requested again until it expires
	if err != nil {
		_, _ = t.cache.Get(pageURL, func() (string, error) { return "", nil })
		return "", err
	}
	// an empty title is a failure cached by an earlier call or a blank <title>, never a title to store
	if b == "" {
		return "", fmt.Errorf("no title for %s, the page failed to load or has a blank title", pageURL)
	}

	return b, nil
}

// isAllowed checks if the host of the url is one of the allowed domains or a subdomain of one of them; a domain
// written as `*.example.com` allows its subdomains and not example.com itself.
// An IP address has no subdomains and is allowed only by exact match; this also covers an IPv6 address
// with a zone, as the zone is free text and could end with an allowed domain. Names are compared
// without regard to the case of ASCII letters, as DNS compares them; any other letter is compared as it is,
// because a letter that only looks like an ASCII one makes a different name.
func (t *TitleExtractor) isAllowed(u *url.URL) bool {
	host := u.Hostname()
	if _, err := netip.ParseAddr(host); err == nil {
		return slices.Contains(t.allowedDomains, host)
	}
	host = lowerASCII(host)
	for _, domain := range t.allowedDomains {
		name, subdomainsOnly := strings.CutPrefix(lowerASCII(domain), "*.")
		// "example.com" matches "www.example.com" and not "notexample.com"
		if strings.HasSuffix(host, "."+name) || (host == name && !subdomainsOnly) {
			return true
		}
	}
	return false
}

// lowerASCII lower-cases the ASCII letters of s and leaves every other character as it is
func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// readHead reads the start of the page, teMaxPageSize bytes at most: the title is in the head. A longer page is
// cut right after the name of the last closing title tag inside the limit, so a title is found only when all
// of it was read, and never ends in a piece of text or of a tag the limit cut in two.
func readHead(r io.Reader) ([]byte, error) {
	page, err := io.ReadAll(io.LimitReader(r, teMaxPageSize+1))
	if err != nil {
		return nil, err
	}
	if len(page) <= teMaxPageSize {
		return page, nil
	}
	ends := reTitleEnd.FindAllIndex(page[:teMaxPageSize], -1)
	if len(ends) == 0 {
		return nil, nil
	}
	return page[:ends[len(ends)-1][1]], nil
}

// Close title extractor
func (t *TitleExtractor) Close() error {
	t.client.CloseIdleConnections()
	return t.cache.Close()
}

// getTitle returns the title of the page, the first non-empty <title> in document order. Renamed elements can make the
// tree deeper than html.Parse accepts, the title is then looked for at the start of the page only, up to the first
// closing tag of one
func (t *TitleExtractor) getTitle(page []byte) (string, bool) {
	page = renameTags(page)
	title, ok, err := firstTitle(page)
	if end := reTitleEnd.FindIndex(page[:min(len(page), teMaxHeadSize)]); err != nil && end != nil {
		title, ok, err = firstTitle(page[:end[1]])
	}
	if err != nil {
		log.Printf("[WARN] can't get header, %+v", err)
	}
	return title, ok
}

func firstTitle(page []byte) (title string, ok bool, err error) {
	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return "", false, err
	}
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode || n.Data != "title" || n.FirstChild == nil || n.FirstChild.Type != html.TextNode {
			continue // empty <title></title> is no title
		}
		return trimTitle(reRenamed.ReplaceAllString(n.FirstChild.Data, "$1")), true, nil
	}
	return "", false, nil
}

// renameTags keeps the tree and the time html.Parse takes in proportion to the page.
//
// Formatting elements left open are opened again in each new paragraph, with all their attributes, so they are renamed.
// The new names keep what the old ones do to an svg they are in: <span> and <br> end it, <x> does not, as <a> and a
// <font> without a color, a face or a size.
//
// The attributes of <html>, <body> and <annotation-xml> are gone through again for other tags, so they are moved to an
// end tag, where they are ignored. Only the encoding that makes the content of <annotation-xml> html is kept
func renameTags(page []byte) []byte {
	page = reFontStyled.ReplaceAll(page, []byte("<br fmt>$0"))
	page = reFormatting.ReplaceAll(page, []byte("<${1}span fmt-$2"))
	page = reLink.ReplaceAll(page, []byte("<${1}x fmt-$2"))
	page = reAttributes.ReplaceAll(page, []byte("<$1></y fmt-$1$2"))
	return reAnnotation.ReplaceAll(page, []byte("$1 encoding=text/html$2"))
}

// trimTitle makes one line of the title and cuts it to teMaxTitleLen runes. The result is a copy, so it doesn't keep
// the whole text in memory
func trimTitle(title string) string {
	title = strings.Join(strings.Fields(title), " ") // a line break in the title is a space, as in a browser
	runes := 0
	for i := range title {
		if runes == teMaxTitleLen {
			title = strings.TrimSpace(title[:i])
			break
		}
		runes++
	}
	return strings.Clone(title)
}
