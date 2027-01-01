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
// doesn't count
func (t *TitleExtractor) getTitle(r io.Reader) (string, bool) {
	z := html.NewTokenizer(r)
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			return "", false
		case html.StartTagToken, html.SelfClosingTagToken: // the slash of <title/> has no meaning in HTML
			switch name, _ := z.TagName(); string(name) {
			case "title":
				if z.Next() == html.TextToken { // empty <title></title> is no title
					return trimTitle(string(z.Text())), true
				}
			case "svg", "math":
				if tt == html.StartTagToken {
					skipForeign(z, string(name))
				}
			}
		}
	}
}

// skipForeign reads up to the closing tag of an inline svg or math, or to the end of the page if there is none. The text
// of a script or a style in it is skipped too, whatever tags it has; a self-closing one has no text there, unlike in HTML
func skipForeign(z *html.Tokenizer, name string) {
	z.AllowCDATA(true)
	defer z.AllowCDATA(false)
	for depth := 1; depth > 0; {
		tt := z.Next()
		if tt == html.ErrorToken {
			return
		}
		if tt == html.SelfClosingTagToken {
			z.NextIsNotRawText()
		}
		if tag, _ := z.TagName(); string(tag) != name {
			continue
		}
		switch tt {
		case html.StartTagToken:
			depth++
		case html.EndTagToken:
			depth--
		}
	}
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
