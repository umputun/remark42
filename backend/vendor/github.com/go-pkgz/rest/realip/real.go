// Package realip extracts a real IP address from the request.
package realip

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// nonPublicRanges are the networks rejected in addition to those net.IP checks. Other reserved ranges of the
// registry, such as 240.0.0.0/4 and the documentation networks, are accepted as public.
// reference: https://www.iana.org/assignments/iana-ipv4-special-registry/iana-ipv4-special-registry.xhtml
var nonPublicRanges = []*net.IPNet{
	{IP: net.IP{100, 64, 0, 0}, Mask: net.CIDRMask(10, 32)}, // shared address space (RFC 6598)
	{IP: net.IP{198, 18, 0, 0}, Mask: net.CIDRMask(15, 32)}, // benchmarking (RFC 2544)
}

// Get returns real IP from the given request.
// It checks headers in the following priority order:
//  1. X-Real-IP - trusted proxy (nginx/reproxy) sets this to actual client
//  2. CF-Connecting-IP - Cloudflare's header for original client
//  3. X-Forwarded-For - leftmost public IP (original client in CDN chain)
//  4. RemoteAddr - fallback for direct connections
//
// Only public IPs are accepted from headers; private/loopback/link-local IPs are skipped.
func Get(r *http.Request) (string, error) {
	// check X-Real-IP first (single value, set by trusted proxy)
	if xRealIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); xRealIP != "" {
		if ip := net.ParseIP(xRealIP); isPublicIP(ip) {
			return xRealIP, nil
		}
	}

	// check CF-Connecting-IP (Cloudflare's header)
	if cfIP := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cfIP != "" {
		if ip := net.ParseIP(cfIP); isPublicIP(ip) {
			return cfIP, nil
		}
	}

	// check X-Forwarded-For, find leftmost public IP
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		for addr := range strings.SplitSeq(xff, ",") {
			ip := strings.TrimSpace(addr)
			if parsedIP := net.ParseIP(ip); isPublicIP(parsedIP) {
				return ip, nil
			}
		}
	}

	// fall back to RemoteAddr
	return parseRemoteAddr(r.RemoteAddr)
}

// isPublicIP checks if Get accepts the IP from a header, which does not prove it is globally routable.
// IsGlobalUnicast leaves out loopback and link-local addresses, IsPrivate covers RFC 1918 and the IPv6 unique
// local addresses.
func isPublicIP(ip net.IP) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !contains(nonPublicRanges, ip)
}

// parseRemoteAddr extracts and validates IP from RemoteAddr (handles both "ip" and "ip:port" formats).
func parseRemoteAddr(remoteAddr string) (string, error) {
	if remoteAddr == "" {
		return "", fmt.Errorf("empty remote address")
	}

	// try to extract host from host:port format
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil {
		remoteAddr = host
	}

	// validate it's a proper IP address
	if netIP := net.ParseIP(remoteAddr); netIP == nil {
		return "", fmt.Errorf("no valid ip found in %q", remoteAddr)
	}

	return remoteAddr, nil
}
