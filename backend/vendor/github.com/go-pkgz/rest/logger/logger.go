// Package logger implements logging middleware
package logger

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-pkgz/rest/internal/logtext"
	"github.com/go-pkgz/rest/internal/requestid"
	"github.com/go-pkgz/rest/internal/urlmask"
	"github.com/go-pkgz/rest/realip"
)

// Middleware is a logger for rest requests.
type Middleware struct {
	prefix         string
	logBody        bool
	maxBodySize    int
	ipFn           func(ip string) string
	userFn         func(r *http.Request) (string, error)
	subjFn         func(r *http.Request) (string, error)
	bodyFn         func(body string, truncated bool) string
	log            Backend
	apacheCombined bool
}

// Backend is logging backend
type Backend interface {
	Logf(format string, args ...any)
}

type logParts struct {
	duration   time.Duration
	rawURL     string
	method     string
	remoteIP   string
	statusCode int
	respSize   int
	host       string
	traceID    string
	user       string
	body       string
}

type stdBackend struct{}

func (s stdBackend) Logf(format string, args ...any) {
	log.Printf(format, args...)
}

// Logger is a default logger middleware with "REST" prefix
func Logger(next http.Handler) http.Handler {
	l := New(Prefix("REST"))
	return l.Handler(next)

}

// New makes rest logger with given options
func New(options ...Option) *Middleware {
	res := Middleware{
		prefix:      "",
		maxBodySize: 1024,
		log:         stdBackend{},
	}
	for _, opt := range options {
		opt(&res)
	}
	return &res
}

// Handler middleware prints http log
func (l *Middleware) Handler(next http.Handler) http.Handler {

	formater := l.formatDefault
	if l.apacheCombined {
		formater = l.formatApacheCombined
	}

	fn := func(w http.ResponseWriter, r *http.Request) {
		ww := newCustomResponseWriter(w)

		user := ""
		if l.userFn != nil {
			if u, err := l.userFn(r); err == nil {
				user = u
			}
		}

		body := l.getBody(r)
		t1 := time.Now()
		defer func() {
			t2 := time.Now()

			rawurl := logtext.OneLine(urlmask.Decoded(r.URL))

			remoteIP, err := realip.Get(r)
			if err != nil {
				remoteIP = "unknown ip"
			}
			if l.ipFn != nil { // mask ip with ipFn
				remoteIP = l.ipFn(remoteIP)
			}

			// a request id comes from the client or, when Trace generated one, from the request context
			// (Trace outside the logger) or the response headers (Trace inside it)
			traceID := r.Header.Get("X-Request-ID")
			if traceID == "" {
				traceID = requestid.From(r.Context())
			}
			if traceID == "" {
				traceID = ww.Header().Get("X-Request-ID")
			}
			// the handler can put anything in its response header, keep it on one line like the url and body
			traceID = logtext.OneLine(traceID)

			server := r.URL.Hostname()
			if server == "" {
				server = (&url.URL{Host: r.Host}).Hostname() // without the port and the brackets of an IPv6 address
			}

			p := &logParts{
				duration:   t2.Sub(t1),
				rawURL:     rawurl,
				method:     logtext.OneLine(r.Method),
				host:       logtext.OneLine(server),
				traceID:    traceID,
				remoteIP:   remoteIP,
				statusCode: ww.status,
				respSize:   ww.size,
				user:       logtext.OneLine(user),
				body:       body,
			}

			l.log.Logf("%s", formater(r, p))
		}()

		next.ServeHTTP(wrapResponseWriter(ww), r)
	}
	return http.HandlerFunc(fn)
}

// plainMethods can start a line of the default format as they are, without a prefix it quotes all others. The client
// picks the method, and loggers such as lgr read the level from the start of the line: a request with DEBUG could be
// missing from the log, and one with FATAL would end the process. This is not a list of levels, because the HTTP/2
// server accepts almost any text as a method.
var plainMethods = []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
	http.MethodDelete, http.MethodConnect, http.MethodOptions}

func (l *Middleware) formatDefault(r *http.Request, p *logParts) string {
	var bld strings.Builder
	if l.prefix != "" {
		_, _ = bld.WriteString(l.prefix)
		_, _ = bld.WriteString(" ")
	}

	method := p.method
	if l.prefix == "" && !slices.Contains(plainMethods, method) {
		method = strconv.Quote(method)
	}

	_, _ = fmt.Fprintf(&bld, "%s - %s - %s - %s - %d (%d) - %v",
		method, p.rawURL, p.host, p.remoteIP, p.statusCode, p.respSize, p.duration)

	if p.user != "" {
		_, _ = bld.WriteString(" - ")
		_, _ = bld.WriteString(p.user)
	}

	if l.subjFn != nil {
		if subj, err := l.subjFn(r); err == nil {
			_, _ = bld.WriteString(" - ")
			_, _ = bld.WriteString(logtext.OneLine(subj))
		}
	}

	if p.traceID != "" {
		_, _ = bld.WriteString(" - ")
		_, _ = bld.WriteString(p.traceID)
	}

	if p.body != "" {
		_, _ = bld.WriteString(" - ")
		_, _ = bld.WriteString(p.body)
	}
	return bld.String()
}

// apacheQuoted escapes text for a quoted field of the Apache format, where a quote as it is would end the field
var apacheQuoted = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// 127.0.0.1 - frank [10/Oct/2000:13:55:36 -0700] "GET /apache_pb.gif HTTP/1.0" 200 2326 "http://www.example.com/start.html" "Mozilla/4.08 [en] (Win98; I ;Nav)"
// nolint gosec
func (l *Middleware) formatApacheCombined(r *http.Request, p *logParts) string {
	username := "-"
	if p.user != "" {
		username = p.user
	}

	var bld strings.Builder
	bld.WriteString(p.remoteIP)
	bld.WriteString(" - ")
	bld.WriteString(username)
	bld.WriteString(" [")
	bld.WriteString(time.Now().Format("02/Jan/2006:15:04:05 -0700"))
	bld.WriteString(`] "`)
	bld.WriteString(apacheQuoted.Replace(p.method))
	bld.WriteString(" ")
	bld.WriteString(apacheQuoted.Replace(p.rawURL))
	bld.WriteString(" ")
	bld.WriteString(r.Proto)
	bld.WriteString(`" `)
	bld.WriteString(strconv.Itoa(p.statusCode))
	bld.WriteString(" ")
	bld.WriteString(strconv.Itoa(p.respSize))

	bld.WriteString(` "`)
	bld.WriteString(apacheQuoted.Replace(logtext.OneLine(urlmask.Text(r.Header.Get("Referer")))))
	bld.WriteString(`" "`)
	bld.WriteString(apacheQuoted.Replace(logtext.OneLine(r.Header.Get("User-Agent"))))
	bld.WriteString(`"`)
	return bld.String()
}

var reMultWhtsp = regexp.MustCompile(`[\s\p{Zs}]{2,}`)

func (l *Middleware) getBody(r *http.Request) string {
	if !l.logBody {
		return ""
	}

	reader, body, hasMore, err := peek(r.Body, int64(l.maxBodySize))

	// the handler reads the body from the replaying reader, which gives back the bytes read here, and the read
	// error if there was one, and closes the original body.
	// note that below assignment is not approved by the docs:
	// "Except for reading the body, handlers should not modify the provided Request."
	// https://golang.org/pkg/net/http/#Handler
	r.Body = struct {
		io.Reader
		io.Closer
	}{reader, r.Body}

	if err != nil {
		return ""
	}

	// the transform owns the logged body: it receives the body (capped at
	// maxBodySize) and a flag telling it whether more was dropped, and decides
	// how to render it - mask values, summarize, or emit a marker for a
	// truncated body. an empty body has nothing to transform, so it is left
	// alone. without a transform the body is logged as read, with the "..."
	// marker appended when it was truncated.
	switch {
	case l.bodyFn != nil && body != "":
		body = l.bodyFn(body, hasMore)
	case hasMore:
		body += "..."
	}

	// always collapse to a single line, regardless of the transform, so an
	// embedded line break in the body can't forge additional log lines.
	if body != "" {
		body = logtext.OneLine(body)
		body = reMultWhtsp.ReplaceAllString(body, " ")
	}

	return body
}

// peek the first n bytes as string. The returned reader gives the whole of r: the bytes peek read, then the rest.
// When reading r fails, it gives the bytes read before the failure, then the error.
func peek(r io.Reader, n int64) (reader io.Reader, s string, hasMore bool, err error) {
	if n < 0 {
		n = 0
	}
	if n == math.MaxInt64 { // n+1 would overflow
		n--
	}

	// io.Copy and not io.CopyN, which drops an error returned together with the last byte it needs
	buf := new(bytes.Buffer)
	written, err := io.Copy(buf, io.LimitReader(r, n+1))
	if err != nil {
		return io.MultiReader(buf, errorReader{err}), "", false, err
	}
	if written <= n {
		str := buf.String()
		return buf, str, false, nil
	}

	// one extra byte is successfully read
	s = buf.String()
	s = s[:len(s)-1]

	return io.MultiReader(buf, r), s, true, nil
}

// errorReader returns its error from every read
type errorReader struct{ err error }

func (e errorReader) Read([]byte) (int, error) { return 0, e.err }

// AnonymizeIP resets the last part of IPv4 to 0 and the low 80 bits of IPv6 to 0,
// keeping the /48 network: 123.212.12.78 becomes 123.212.12.0, 2001:db8:abcd:12::1 becomes 2001:db8:abcd::.
// An IPv4 address in IPv6 form keeps its form, ::ffff:808:404 becomes ::ffff:8.8.4.0. A port, square brackets
// and an IPv6 zone are dropped. A value that is not an IP address is reset after its last dot if it has
// four dot-separated parts, otherwise returned unchanged.
func AnonymizeIP(ip string) string {
	if ip == "" {
		return ""
	}

	addr, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(ip, "["), "]"))
	if err != nil {
		if addrPort, portErr := netip.ParseAddrPort(ip); portErr == nil {
			addr, err = addrPort.Addr(), nil
		}
	}
	if err == nil {
		bits := 24 // IPv4
		switch {
		case addr.Is4In6():
			bits = 96 + 24 // the IPv4 part sits in the low 32 bits
		case addr.Is6():
			bits = 48
		}
		if prefix, prefixErr := addr.Prefix(bits); prefixErr == nil {
			return prefix.Addr().String()
		}
	}

	parts := strings.Split(ip, ".")
	if len(parts) != 4 {
		return ip
	}

	return strings.Join(parts[:3], ".") + ".0"
}

// customResponseWriter is an HTTP response logger that keeps HTTP status code and
// the number of bytes written. The handler gets it through wrapResponseWriter, which offers
// http.Flusher and http.Hijacker only when the writer beneath does.
type customResponseWriter struct {
	http.ResponseWriter
	status     int
	headerSent bool // the client got the status, a later one is not sent
	size       int
}

func newCustomResponseWriter(w http.ResponseWriter) *customResponseWriter {
	return &customResponseWriter{
		ResponseWriter: w,
		status:         200,
	}
}

// WriteHeader implements http.ResponseWriter and saves the status the client gets
func (c *customResponseWriter) WriteHeader(status int) {
	c.ResponseWriter.WriteHeader(status)                                                       // first, net/http panics on an invalid status and sends nothing
	if !c.headerSent && (status >= http.StatusOK || status == http.StatusSwitchingProtocols) { // other 1xx are not final
		c.status, c.headerSent = status, true
	}
}

// Write implements http.ResponseWriter and tracks number of bytes written
func (c *customResponseWriter) Write(b []byte) (int, error) {
	c.headerSent = true
	size, err := c.ResponseWriter.Write(b)
	c.size += size
	return size, err
}

// FlushError is what http.ResponseController calls. Without it the controller would flush the writer beneath
// through Unwrap, and the sent header would go unnoticed.
func (c *customResponseWriter) FlushError() error {
	err := http.NewResponseController(c.ResponseWriter).Flush()
	if !errors.Is(err, http.ErrNotSupported) {
		c.headerSent = true
	}
	return err
}

// Unwrap exposes the underlying writer to http.ResponseController
func (c *customResponseWriter) Unwrap() http.ResponseWriter {
	return c.ResponseWriter
}

// the wrapper must offer exactly the optional interfaces the underlying writer has, otherwise a
// handler's type assertion succeeds and the call then does nothing, which is how a Flush under
// rest.Timeout (offering neither) would be silently lost
type flushWriter struct{ *customResponseWriter }

func (w flushWriter) Flush() { _ = w.FlushError() }

type hijackWriter struct{ *customResponseWriter }

func (w hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.ResponseWriter.(http.Hijacker).Hijack()
}

type flushHijackWriter struct{ *customResponseWriter }

func (w flushHijackWriter) Flush() { _ = w.FlushError() }

func (w flushHijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.ResponseWriter.(http.Hijacker).Hijack()
}

// wrapResponseWriter picks the variant matching the capabilities of the writer underneath
func wrapResponseWriter(c *customResponseWriter) http.ResponseWriter {
	_, isFlusher := c.ResponseWriter.(http.Flusher)
	_, isHijacker := c.ResponseWriter.(http.Hijacker)

	switch {
	case isFlusher && isHijacker:
		return flushHijackWriter{c}
	case isFlusher:
		return flushWriter{c}
	case isHijacker:
		return hijackWriter{c}
	}
	return c
}
