package service

import (
	"bytes"
	"crypto/rand"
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
	teMaxTitleEnds = 1000        // how many closing title tags, from the start, a page html.Parse refuses can be cut at
	teMaxTitleLen  = 512         // maximum length of the title, in runes
	teMaxRedirects = 10
)

// reTitleEnd matches the start of a closing title tag, up to the character that ends the tag name
var reTitleEnd = regexp.MustCompile(`(?i)</title[\t\n\f\r />]`)

// reRenamed matches the start of a tag renameTags changes, up to the character that ends the tag name
var reRenamed = regexp.MustCompile(`(?i)<(/?)(a|annotation-xml|b|big|body|code|em|font|html|i|nobr|s|small|strike|strong|tt|u)[\t\n\f\r />]`)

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
// tree deeper than html.Parse accepts. The title is then looked for up to the last closing title tag before the place
// where it stops
func (t *TitleExtractor) getTitle(page []byte) (string, bool) {
	mark := rand.Text()[:12] // the page can't have it, so the title gets back only what was renamed
	page = renameTags(page, mark)
	r := newTitleReader(page)
	doc, err := html.Parse(r)
	if err != nil && r.parsed > 0 {
		doc, err = html.Parse(bytes.NewReader(page[:r.parsed]))
	}
	if err != nil {
		log.Printf("[WARN] can't get header, %+v", err)
		return "", false
	}
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode || n.Data != "title" || n.FirstChild == nil || n.FirstChild.Type != html.TextNode {
			continue // empty <title></title> is no title
		}
		return trimTitle(restoreTags(n.FirstChild.Data, mark)), true
	}
	return "", false
}

// titleReader reads the page in pieces that end with the closing title tags. html.Parse asks for the next piece only
// when all complete tags before it are in the tree, so after an error the page up to parsed is known to parse without one
type titleReader struct {
	page        []byte
	ends        [][]int // where the closing title tags are, without those already read
	pos, parsed int
}

// newTitleReader makes a reader with a limited number of pieces, as html.Parse can go through all attributes of the tag
// it read last again for each of them
func newTitleReader(page []byte) *titleReader {
	return &titleReader{page: page, ends: reTitleEnd.FindAllIndex(page, teMaxTitleEnds)}
}

// Read implements io.Reader
func (r *titleReader) Read(p []byte) (int, error) {
	if r.pos == len(r.page) {
		return 0, io.EOF
	}
	if len(r.ends) > 0 && r.pos == r.ends[0][1] {
		r.parsed, r.ends = r.pos, r.ends[1:]
	}
	end := len(r.page)
	if len(r.ends) > 0 {
		end = r.ends[0][1]
	}
	n := copy(p, r.page[r.pos:end])
	r.pos += n
	return n, nil
}

// renameTags keeps the tree and the time html.Parse takes in proportion to the page.
//
// Formatting elements left open are opened again in each new paragraph, with all their attributes, so they are renamed.
// The new names keep what the old ones do to an svg they are in: <span> and <br> end it, <x> and <z> do not, as <a> and
// a <font> without a color, a face or a size.
//
// The attributes of <html>, <body> and <annotation-xml> are gone through again for other tags, so they are moved to an
// end tag, where they are ignored. For <annotation-xml>, the encoding that makes its content html and the slash that closes it
// are kept
func renameTags(page []byte, mark string) []byte {
	var res bytes.Buffer
	// an unclosed quote makes a tag run over the ones after it, the limit keeps the time to read them all in proportion
	limit := 16 * len(page)
	readTag := func(tag []byte, match func(key, val string) bool) (found, selfClosing bool) {
		if limit <= 0 {
			return false, false
		}
		z := html.NewTokenizer(bytes.NewReader(tag))
		selfClosing = z.Next() == html.SelfClosingTagToken
		limit -= len(z.Raw())
		for more := true; more && !found; {
			var key, val []byte
			key, val, more = z.TagAttr()
			found = match(string(key), string(val))
		}
		return found, selfClosing
	}

	for m := reRenamed.FindSubmatchIndex(page); m != nil; m = reRenamed.FindSubmatchIndex(page) {
		tag, open, name := page[m[0]:], string(page[m[0]:m[4]]), strings.ToLower(string(page[m[4]:m[5]]))
		noAttrs := open == "</" || tag[len(open+name)] == '>'
		res.Write(page[:m[0]])
		page = page[m[4]:]
		switch name {
		case "html", "body", "annotation-xml":
			if noAttrs {
				res.WriteString(open)
				continue
			}
			res.WriteString(open + name)
			if name == "annotation-xml" {
				isHTML, selfClosing := readTag(tag, isHTMLEncoding)
				if isHTML {
					res.WriteString(" encoding=text/html")
				}
				if selfClosing {
					res.WriteString(" /")
				}
			}
			res.WriteString("></y ")
		case "a":
			res.WriteString(open + "x ")
		case "font":
			if !noAttrs {
				if styled, _ := readTag(tag, isFontStyle); styled {
					res.WriteString("<br " + mark + ">")
				}
			}
			res.WriteString(open + "z ")
		default:
			res.WriteString(open + "span ")
		}
		res.WriteString(mark + "-")
	}
	res.Write(page)
	return res.Bytes()
}

// isHTMLEncoding tells if html.Parse reads the content of an <annotation-xml> with this attribute as html
func isHTMLEncoding(key, val string) bool {
	return key == "encoding" && (strings.EqualFold(val, "text/html") || strings.EqualFold(val, "application/xhtml+xml"))
}

// isFontStyle tells if a <font> with this attribute ends the svg it is in
func isFontStyle(key, _ string) bool { return key == "color" || key == "face" || key == "size" }

// restoreTags puts back the tags renameTags changed
func restoreTags(title, mark string) string {
	if !strings.Contains(title, mark) {
		return title
	}
	re := regexp.MustCompile(`(?:<br ` + mark + `>)?(</?)(?:span|x|z|(?:html|body|annotation-xml)(?: encoding=text/html)?(?: /)?></y) ` + mark + `-`)
	return re.ReplaceAllString(title, "$1")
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
