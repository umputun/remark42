package service

import (
	"bytes"
	"cmp"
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
	"golang.org/x/net/html/atom"
)

const (
	teCacheMaxRecs = 1000
	teCacheTTL     = 15 * time.Minute
	teMaxPageSize  = 1024 * 1024 // how much of the page is read to find the title, in bytes after decompression
	teMaxTitleLen  = 512         // maximum length of the title, in runes
	teMaxRedirects = 10
)

// reTitleEnd matches the start of a closing title tag, up to the character that ends the tag name
var reTitleEnd = regexp.MustCompile(`(?i)</title[\t\n\f\r />]`)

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
		title, ok := t.getTitle(bytes.NewReader(page))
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

// get title from body reader, the first non-empty <title> in document order. The page is read token by token,
// without building a tree of it, up to the title. The title of an inline svg or math is the label of a picture and
// doesn't count, unless nobody closed the svg: then it can be the title of the page
func (t *TitleExtractor) getTitle(r io.Reader) (string, bool) {
	z := html.NewTokenizer(r)
	levels := openLevels{{open: map[string]int{}}}
	label := ""      // the title in an svg that is open
	unclosed := ""   // the title in an svg that ended without its closing tag
	inLabel := false // the last token is the start tag of a title in an svg
	for len(levels) <= maxLevels {
		if len(levels) == 1 {
			unclosed = cmp.Or(unclosed, label)
		}
		z.AllowCDATA(len(levels) > 1)
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			title := cmp.Or(unclosed, label)
			return title, title != ""
		case html.TextToken:
			if inLabel && label == "" {
				label = trimTitle(string(z.Text()))
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			tag, _ := z.TagName()
			name := atom.String(tag)
			if levels.start(z, name, tt == html.SelfClosingTagToken) {
				z.NextIsNotRawText() // a title, a script or a style has tags inside there, unlike in HTML
				inLabel = name == "title" && tt == html.StartTagToken
				continue
			}
			if name == "title" && len(levels) > 1 { // in the HTML inside an svg
				inLabel = true
				continue
			}
			if name == "title" && z.Next() == html.TextToken { // empty <title></title> is no title
				return trimTitle(string(z.Text())), true
			}
		case html.EndTagToken:
			tag, _ := z.TagName()
			if levels.end(atom.String(tag)) && len(levels) == 1 {
				label = ""
			}
		}
		inLabel = false
	}
	return "", false
}

// maxLevels limits the work for a closing tag, which is looked up on each level
const maxLevels = 64

// openLevels tell the elements of an inline svg or math from those of HTML. The first level is the page, each next one
// is an svg or a math, or the HTML inside an element of these. An element closed by another one, as <li> is by the next
// <li>, still counts as open: at worst an svg ends at a closing tag html.Parse ignores.
type openLevels []openLevel

type openLevel struct {
	foreign string         // "svg" or "math", empty for HTML
	open    map[string]int // number of open elements by name
}

var (
	// HTML elements that end an svg or a math nobody closed
	endsForeign = strings.Fields(`b big blockquote body br center code dd div dl dt em embed h1 h2 h3 h4 h5 h6 head hr i img
		li listing menu meta nobr ol p pre ruby s small span strong strike sub sup table tt u ul var`)

	// HTML elements without a closing tag
	void = strings.Fields("area base br col embed hr img input link meta source track wbr")

	// elements of svg and math with HTML inside
	htmlInForeign = strings.Fields("svg/desc svg/foreignobject svg/title math/mi math/mn math/mo math/ms math/mtext")
)

// start takes the start tag z has read and reports whether it is an element of svg or math
func (l *openLevels) start(z *html.Tokenizer, name string, selfClosing bool) bool {
	last := (*l)[len(*l)-1]
	if last.foreign != "" && (slices.Contains(endsForeign, name) || name == "font" && hasAttr(z, isFontAttr)) {
		last = l.leaveForeign()
	}
	isRoot := name == "svg" || name == "math"
	if last.foreign == "" && !isRoot {
		if !slices.Contains(void, name) {
			last.open[name]++ // with or without a slash at the end, it has no meaning in HTML
		}
		return false
	}
	switch {
	case selfClosing:
	case isRoot:
		*l = append(*l, openLevel{foreign: name, open: map[string]int{name: 1}})
	default:
		last.open[name]++
		if slices.Contains(htmlInForeign, last.foreign+"/"+name) ||
			last.foreign == "math" && name == "annotation-xml" && hasAttr(z, isHTMLEncoding) {
			*l = append(*l, openLevel{open: map[string]int{}})
		}
	}
	return true
}

// end takes a closing tag and reports whether it is the one of an svg or a math. It closes the levels inside the
// element too. One in the HTML inside an svg doesn't close an element of the HTML around the svg
func (l *openLevels) end(name string) bool {
	inHTML := false
	for i := len(*l) - 1; i >= 0; i-- {
		level := (*l)[i]
		if level.open[name] == 0 || inHTML && level.foreign == "" {
			inHTML = inHTML || level.foreign == ""
			continue
		}
		*l = (*l)[:i+1]
		level.open[name]--
		if name == level.foreign {
			*l = (*l)[:i]
			return true
		}
		return false
	}
	if name == "p" || name == "br" { // without an open one, these closing tags open an element
		l.leaveForeign()
	}
	return false
}

// leaveForeign closes an svg or a math up to the HTML around it
func (l *openLevels) leaveForeign() openLevel {
	for (*l)[len(*l)-1].foreign != "" {
		*l = (*l)[:len(*l)-1]
	}
	return (*l)[len(*l)-1]
}

// hasAttr tells if the tag z has read has an attribute that matches
func hasAttr(z *html.Tokenizer, match func(key, val string) bool) bool {
	for {
		key, val, more := z.TagAttr()
		if match(string(key), string(val)) {
			return true
		}
		if !more {
			return false
		}
	}
}

// isFontAttr tells if the attribute makes <font> an element of HTML
func isFontAttr(key, _ string) bool { return key == "color" || key == "face" || key == "size" }

// isHTMLEncoding tells if the attribute says that the content of <annotation-xml> is HTML
func isHTMLEncoding(key, val string) bool {
	return key == "encoding" && (strings.EqualFold(val, "text/html") || strings.EqualFold(val, "application/xhtml+xml"))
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
