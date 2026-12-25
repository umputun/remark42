package api

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	log "github.com/go-pkgz/lgr"
	"golang.org/x/net/idna"

	"github.com/umputun/remark42/backend/app/rest"
)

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
