## REST helpers and middleware [![Build Status](https://github.com/go-pkgz/rest/workflows/build/badge.svg)](https://github.com/go-pkgz/rest/actions) [![Go Report Card](https://goreportcard.com/badge/github.com/go-pkgz/rest)](https://goreportcard.com/report/github.com/go-pkgz/rest) [![Coverage Status](https://coveralls.io/repos/github/go-pkgz/rest/badge.svg?branch=master)](https://coveralls.io/github/go-pkgz/rest?branch=master) [![godoc](https://godoc.org/github.com/go-pkgz/rest?status.svg)](https://godoc.org/github.com/go-pkgz/rest)


## Install and update

`go get -u github.com/go-pkgz/rest`

## Middlewares 

| For | Middlewares |
|---|---|
| Logs and measurements | [Logger](#logger-middleware), [Trace](#trace-middleware), [Recoverer](#recoverer-middleware), [Benchmarks](#benchmarks-middleware) |
| Client address | [RealIP](#realip-middleware), [RealIPWithTrustedProxies](#realipwithtrustedproxies-middleware), [OnlyFrom](#onlyfrom-middleware) |
| Access | [BasicAuth](#basicauth-middleware-family), [CORS](#cors-middleware), [CSRF](#csrf-middleware), [Secure](#secure-middleware), [Reject](#reject-middleware), [BlackWords](#blackwords-middleware) |
| Limits | [Throttle](#throttle-middleware), [SizeLimit](#sizelimit-middleware), [Timeout](#timeout-middleware) |
| Caching and compression | [CacheControl](#cachecontrol-middleware), [NoCache](#nocache-middleware), [Gzip](#gzip-middleware) |
| Request path and headers | [Rewrite](#rewrite-middleware), [CleanPath](#cleanpath-middleware), [StripSlashes](#stripslashes-middleware), [Headers](#headers-middleware) |
| Response headers | [AppInfo](#appinfo-middleware), [Deprecation](#deprecation-middleware) |
| Ready-made endpoints | [Ping](#ping-pong-middleware), [Health](#health-middleware), [Metrics](#metrics-middleware), [Profiler](#profiler) |
| Applying another middleware on a condition | [Maybe](#maybe-middleware) |

Every middleware is a `func(http.Handler) http.Handler` or returns one, so it works with `net/http` alone, through `rest.Wrap`, and with
the `Use` method of routers such as chi, except that [Timeout](#timeout-middleware) has to go around a whole chi router. `Profiler` returns a handler to mount. The JSON, error and file server functions are under [Helpers](#helpers).

### Order of middlewares

The first middleware passed to `rest.Wrap` or `Use` is the outermost: it sees the request first and the response last.
A chain in an order that works:

```go
handler := rest.Wrap(mux,
    rest.RealIPWithTrustedProxies(trusted),
    rest.Trace,
    logger.New(logger.Log(backend)).Handler,
    rest.CORS(rest.CorsAllowedOrigins("https://app.example.com")),
    rest.Gzip(),
    rest.Timeout(10*time.Second),
    rest.Recoverer(backend),
    rest.BasicAuthWithUserPasswd("admin", "secret"),
)
```

What the order decides:

- `RealIP` or `RealIPWithTrustedProxies` goes outside everything that reads the client address, such as the logger and `OnlyFrom`.
- The logger goes outside `Timeout` and `Recoverer`, so it logs 504 for a request that timed out, and 500 for a panic that
  `Recoverer` answers. When `Recoverer` cuts a started response off, the log has the status set by then. Inside them it logs the status
  the handler had set by then, 200 if none.
- `Recoverer` goes inside `Timeout`, which runs the handler in a goroutine of its own. Outside, it logs a stack trace that does not name
  the function that panicked, and logs nothing for a panic after the deadline. `Gzip` and other middlewares that wrap the response writer
  don't go between the two: a panic after the handler's first write would then drop the connection in place of a 500.
- `CORS` goes outside authentication: browsers send preflight requests without credentials, so authentication would reject them.
- `NoCache` and `CacheControl` are not for the same route. With `NoCache` outside, it removes `If-None-Match` from the request, so there
  are no 304 answers, and `CacheControl` replaces its `Cache-Control` header.
- `CleanPath`, `StripSlashes` and `Rewrite` change the path, so they go around the router; on a single route they run after it was matched.
  `StripSlashes` does not fit an `http.ServeMux` with a route like `/images/` and none for `/images`: the mux redirects `/images` back to
  `/images/` every time.
- `Timeout` replaces a header set outside it if the handler sets the same one. `Vary` is the exception: the values of `CORS` and `Gzip`
  in the chain above stay, and those of the handler are added.
- Handlers that stream or hijack the connection stay out of `Timeout`, which buffers the response.

### AppInfo middleware

`rest.AppInfo(app, author, version string)` adds info to every response header:
- App-Name - application name
- App-Version - application version
- Author - author or organization
- Host - host name from instance-level `$MHOST` env, sent only when the variable is set

### Ping-Pong middleware

Responds with `pong` on `GET /ping`. Also, responds to anything with `/ping` suffix, like `/v2/ping`.

Example for both:

```
> http GET https://remark42.radio-t.com/ping

HTTP/1.1 200 OK
Date: Sun, 15 Jul 2018 19:40:31 GMT
Content-Type: text/plain
Content-Length: 4
Connection: keep-alive
App-Name: remark42
App-Version: master-ed92a0b-20180630-15:59:56
Author: umputun

pong
```

### Health middleware

Responds with the status 200 if all health checks passed, 503 if any failed. Both health path and check functions passed by consumer.
Only `GET` requests to the health path are answered; other methods are passed to the next handler.
For production usage this middleware should be used with throttler/limiter and, optionally, with some auth middlewares

Example of usage:

```go
    check1 := func(ctx context.Context) (name string, err error) {
        // do some check, for example check DB connection		
		return "check1", nil // all good, passed
    }
    check2 := func(ctx context.Context) (name string, err error) {
        // do some other check, for example ping an external service		
		return "check2", errors.New("some error") // check failed
    }

    router := chi.NewRouter()
	router.Use(rest.Health("/health", check1, check2))
```

example of the actual call and response:

```
> http GET https://example.com/health

HTTP/1.1 503 Service Unavailable
Date: Sun, 15 Jul 2018 19:40:31 GMT
Content-Type: application/json; charset=utf-8

[{"name":"check1","status":"ok"},{"name":"check2","status":"failed","error":"some error"}]
```

_this middleware is pretty basic, but can be used for simple health checks. For more complex cases, like async/cached health checks see [alexliesenfeld/health](https://github.com/alexliesenfeld/health)_

### Logger middleware

Logs request, request handling time and response. Log record fields in order of occurrence:

- Request's HTTP method
- Requested URL (with sanitized query)
- Host
- Remote IP
- Response's HTTP status code
- Response body size
- Request handling time
- Userinfo associated with the request (optional)
- Request subject (optional)
- Request ID, from the request's `X-Request-ID` header or, when there is none, from the ID `Trace` stored in the request context or the response's `X-Request-ID` header, so an ID generated by `Trace` is logged on either side of the logger, except when a `Timeout` between the logger and an inner `Trace` fires, or when a `Recoverer` directly inside that `Timeout`, with `Trace` inside it, discards the buffered response after a panic. Both discard the handler's headers. A value the handler sets in that response header is logged too.
- Request body (optional)

_remote IP can be masked with user defined function; the provided `logger.AnonymizeIP` resets the last octet of an IPv4 address, including one in IPv6 form such as `::ffff:8.8.4.4`, and the low 80 bits of an IPv6 address_

_request body can be transformed before logging with a user-defined function (`BodyFn`), e.g. to mask credentials. It only runs when body logging is on (`WithBody`), and receives the body along with a `truncated` flag that is set when the body exceeded `MaxBodySize` - the function can use it to emit a marker instead of logging a partial body it can't safely process_

example: `2026/11/23 05:36:37 [INFO] REST GET - /api/v1/find?site=remark - api.example.com - 8.8.4.4 - 200 (115) - 4.417µs - user1 - 8e228e9cfece`

The middleware lives in `github.com/go-pkgz/rest/logger`. `logger.Logger` is ready to use with the `REST` prefix, and `logger.New` builds one from options:

```go
l := logger.New(
    logger.Prefix("[INFO] REST"),
    logger.WithBody,
    logger.MaxBodySize(2048),
    logger.IPfn(logger.AnonymizeIP),
)
router.Use(l.Handler)
```

Options:
- `Log(backend)` - sets the `logger.Backend` (anything with `Logf(format string, args ...any)`), the standard `log` package by default
- `Prefix(prefix)` - text at the start of every line, empty by default. Without it, the default format puts methods other than `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `CONNECT` and `OPTIONS` in quotes, so a logger that reads the level from the start of the line can't take one for a level
- `WithBody` - logs the request body
- `MaxBodySize(n)` - the logged part of the body, 1024 bytes by default
- `IPfn(fn)` - transforms the remote IP, i.e. `logger.AnonymizeIP`
- `UserFn(fn)` and `SubjFn(fn)` - add the user and the request subject
- `BodyFn(fn)` - transforms the logged body, see above
- `ApacheCombined` - writes the Apache Combined Log Format, which has no prefix, subject, request ID or body. Quotes and backslashes in its quoted fields are escaped with a backslash

The query values of `password`, `passwd`, `secret`, `credentials` and `token` are logged as `********`. Only these exact names are masked, in any letter case; others, such as `access_token` or `api_key`, are not masked. If a query contains a masked parameter or a name that can't be decoded, its parameters are sorted by name, and the ones that can't be parsed are left out. Any other query keeps all its parameters and their order. The `Referer` in the Apache format, `rest.Recoverer`, `rest.SendErrorJSON` and `rest.ErrorLogger.Log` follow the same masking rules.

The request log, `rest.SendErrorJSON` and `rest.ErrorLogger.Log` print the URL decoded, so `/a%20b?q=x+y` is logged as `/a b?q=x y`. A broken escape, such as the `%` in `q=100%`, stays as it is. `rest.Recoverer` and the `Referer` don't decode it, but a query with a masked parameter is escaped anew, so `%20` in it becomes `+`.

The response writer the logger hands to the next handler offers `Flush` and `Hijack` only when the writer beneath it does, and exposes that writer to `http.ResponseController` through `Unwrap`.

### Recoverer middleware

`rest.Recoverer(l logger.Backend)` is a middleware that recovers from panics, logs the panic (and a backtrace), 
and returns an HTTP 500 (Internal Server Error) status if possible. 
It prevents server crashes in case of panic in one of the controllers.
The backend must not be nil: with a nil backend the logging call itself panics inside the recovery, so a nil-pointer panic escapes in place of the handler's and no 500 is sent.

A 500 is possible only until the response has started: a final status, a write or a flush. After that `Recoverer` logs
the panic and panics with `http.ErrAbortHandler`, so `net/http` cuts the response off, with no error text added to it. A
test that calls the handler directly, without a server, sees that panic. To know that the response has started,
`Recoverer` wraps the response writer. The wrapper offers `Flush` and `Hijack` only when the writer beneath it does, and
exposes that writer to `http.ResponseController` through `Unwrap`. `http.Pusher` and `http.CloseNotifier` are not
available through it.

Directly inside `Timeout` nothing is sent until the handler returns or the deadline passes. Until then `Recoverer` can
return the 500 even after a write. If `Timeout` has buffered a status, an informational one included, or a write,
`Recoverer` drops the buffered response with all headers set inside `Recoverer`. Otherwise these headers stay on the 500,
except those `http.Error` replaces, the same as without `Timeout`.

`http.ErrAbortHandler` is re-panicked untouched and neither logged nor turned into a 500, as `net/http`
relies on the sentinel reaching the server to abort the response and close the connection.

### OnlyFrom middleware

OnlyFrom middleware allows access from a limited list of source IPs.
Such IPs can be defined as complete ip (like 192.168.1.12), prefix (129.168.) or CIDR (192.168.0.0/16).
Complete IP rules use semantic address equality (so equivalent IPv6 spellings match), CIDRs use network containment,
and all other rules use literal textual prefix matching.
An empty rule matches nothing, so a list built by splitting an empty setting, such as `strings.Split("", ",")`, rejects every request
in `OnlyFrom`, `Metrics` and `Profiler` alike. Called with no rules at all, `OnlyFrom()` places no restriction, while `Metrics()` and
`Profiler()` reject every request.
The middleware will respond with `StatusForbidden` (403) if the request comes from a different IP. 
It supports both IPv4 and IPv6 and checks the usual headers like `X-Forwarded-For` and `X-Real-IP` and the remote address.
Addresses in headers are only taken when they are public (see RealIP), so rules for private, loopback and link-local ranges
can only match the direct peer's `RemoteAddr`, and only when no header carries a public address: behind a proxy on 127.0.0.1 that sets `X-Real-IP: 192.168.1.5`, the request
is checked as coming from 127.0.0.1, and `OnlyFrom("192.168.0.0/16")` rejects it. The same applies to `Metrics`.

_Note: headers should be trusted and set by a proxy, otherwise it is possible to spoof them._

### Metrics middleware

Metrics middleware responds to GET on any path ending in `/metrics`, in any letter case, with list of [expvar](https://golang.org/pkg/expvar/),
limited to a list of source ips, i.e. `rest.Metrics("127.0.0.1", "192.168.0.0/16")`.
Called without any ip, as `rest.Metrics()`, it rejects every request.
Because of the suffix match, an application route such as `/api/v1/metrics` behind it is answered by the middleware instead.

To serve the endpoint to everyone, ask for it explicitly with `rest.MetricsAllowAll()`. Note that expvar
publishes `cmdline`, which usually carries the flag values the process was started with, so only do this
where something else already keeps the endpoint private.

### BlackWords middleware

BlackWords middleware doesn't allow user-defined words in the request body.
A body containing one of the words, compared case-insensitively, gets `StatusForbidden` (403) with a JSON error.
`rest.BlackWordsFn(fn)` takes the list from a function, which is called once, when the middleware is created;
a list it would return later is not used.
It reads the whole body to inspect it and responds with `StatusBadRequest` (400) if the body can't be read.
The body is not capped on its own, so put `SizeLimit` in front of it to bound what a request can allocate:
`rest.Wrap(handler, rest.SizeLimit(1024*1024), rest.BlackWords("word1", "word2"))`.

### Throttle middleware

Limits the number of requests handled at the same time: with `rest.Throttle(100)`, a request arriving while 100
are in flight gets `StatusServiceUnavailable` (503). A limit of 0 or less disables it. All handlers wrapped by the
middleware from one `Throttle` call share its limit; for separate limits, call `Throttle` for each.

### SizeLimit middleware

SizeLimit middleware checks if body size is above the limit and returns `StatusRequestEntityTooLarge` (413) 

### Trace middleware

The `Trace` middleware is designed to add request tracing functionality. It looks for the `X-Request-ID` header in 
the incoming HTTP request. If not found, a random ID is generated. This trace ID is then set in the response headers
and added to the request's context, where handlers read it with `rest.GetTraceID(r)`.

### Deprecation middleware

`rest.Deprecation(version, date)` adds the HTTP Deprecation response header with the fields of
[draft-dalal-deprecation-header-00](https://datatracker.ietf.org/doc/html/draft-dalal-deprecation-header-00),
i.e. `Deprecation: version="v1", date="2026-01-02T03:04:05Z"`. The date is in the RFC 3339 format, while the draft has
an HTTP-date there. The draft predates [RFC 9745](https://www.rfc-editor.org/rfc/rfc9745), whose header carries a date
only, so clients written for the RFC will not parse it.

### BasicAuth middleware

BasicAuth middleware requires basic auth and matches user & passwd with client-provided checker. In case if no basic auth headers returns
`StatusUnauthorized`, in case if checker failed - `StatusForbidden`. The prompt variants answer `StatusUnauthorized` in both cases,
see [BasicAuth middleware family](#basicauth-middleware-family).

### Rewrite middleware

The `Rewrite` middleware is designed to rewrite the URL path based on a given rule, similar to how URL rewriting is done in nginx. It supports regular expressions for pattern matching and prevents multiple rewrites.

For example, `Rewrite("^/sites/(.*)/settings/$", "/sites/settings/$1")` will change request's URL from `/sites/id1/settings/` to `/sites/settings/id1`

The target can have a query. If it is not empty, it replaces the query of the request and is passed on as written; otherwise, as with `/new?`, the request keeps its own. Text taken from the request path, such as `$1`, stays text: an encoded `?`, `#` or `%` in it doesn't start a query and isn't decoded again. In the query of the target, `&`, `=` and `+` of that text keep their meaning, so `/search?$1` can take whole parameters from the path.

### CleanPath middleware

Cleans double slashes from URL path. For example, requests to `/users//1` or `//users////1` will be cleaned to `/users/1` before routing. Trailing slashes are preserved: `/api//v1/` becomes `/api/v1/`. Note: dot segments (`.` and `..`) are intentionally not cleaned to preserve routing semantics.

```go
router.Use(rest.CleanPath)
```

### StripSlashes middleware

Removes one trailing slash from URL path. For example, `/users/` becomes `/users`, and `/users//` becomes `/users/`. The root path `/` is preserved.

```go
router.Use(rest.StripSlashes)
```

### NoCache middleware

Sets a number of HTTP headers to prevent a router (handler's) response from being cached by an upstream proxy and/or client:
`Expires` (the Unix epoch), `Cache-Control: no-cache, no-store, no-transform, must-revalidate, private, max-age=0`,
`Pragma: no-cache` and `X-Accel-Expires: 0`. It also removes `ETag` and the conditional headers (`If-None-Match`,
`If-Modified-Since`, `If-Match`, `If-Unmodified-Since`, `If-Range`) from the request, so a handler that respects them, such as `http.ServeContent`, answers neither 304 Not Modified nor 412 Precondition Failed.

### CacheControl middleware

Sets `Cache-Control: max-age=N, no-cache`, with N the given expiration in seconds, and an `Etag` derived from the request URL plus a version,
either a fixed string (`CacheControl`) or one computed per request (`CacheControlDynamic`).
`no-cache` makes every cache revalidate a stored response before using it, so the expiration never lets a response be
reused unchecked; the gain is the `StatusNotModified` (304) answer to a matching `If-None-Match` described below.

```go
router.Use(rest.CacheControl(time.Hour, "v1"))
router.Use(rest.CacheControlDynamic(time.Hour, func(r *http.Request) string { return userVersion(r) }))
```

Conditional requests are handled for GET and HEAD only: an `If-None-Match` carrying the current etag gets a
`StatusNotModified` (304) and the handler is skipped. The header is parsed as a proper tag list, so
comma-separated values and the `W/` weak-validator prefix are understood and a tag only matches in full;
repeated `If-None-Match` fields count as one list, so a match in any of them is honoured.
Requests with other methods are passed to the handler untouched, since their preconditions need to know
whether the resource exists and this middleware can't answer that. The `*` wildcard is not matched for the
same reason, and a request also carrying `If-Match` or `If-Unmodified-Since` is left to the handler, since
those outrank `If-None-Match` and may call for a `StatusPreconditionFailed` (412) that a 304 would hide.

### Headers middleware

Sets headers (passed as key:value) to requests. I.e. `rest.Headers("X-Forwarded-Proto:https", "X-Upstream:http://10.0.0.1:8080")`.
Each entry is split on its first colon, so the value may contain colons; an entry without a colon is skipped.

### Gzip middleware

Compresses response with gzip. Adds `Vary: Accept-Encoding` to every response it handles, compressed or not,
so shared caches key on the encoding rather than serving gzip bytes to a client that never asked for them.

The decision is made on the **response** content type, either the one the handler set or, when it set none,
the type sniffed from the first chunk of the body. By default the common textual types are compressed
(`text/html`, `text/plain`, `text/css`, `text/xml`, `text/javascript`, `application/javascript`,
`application/x-javascript`, `application/json`); pass your own list to override, i.e. `rest.Gzip("text/html")`.

`Accept-Encoding` is parsed rather than substring-matched, so `gzip;q=0` is honoured as a refusal and a named
`gzip` entry outranks a `*` wildcard. Compression is skipped for responses that carry no body (204 and 304),
for responses the handler already encoded (`Content-Encoding` set), and for partial responses (206 or a
`Content-Range`), whose offsets describe the uncompressed representation. `Content-Length` is dropped when the
body is compressed, interim 1xx responses pass through without becoming the final status, and `Flush` and
`Hijack` pass through so streaming responses and protocol upgrades keep working. The wrapper offers `Hijack`
only when the writer directly beneath it does, and `Flush` also when a writer further down the `Unwrap` chain
can flush. Under `Timeout`, which offers neither, a handler is not left with a `Flush` that silently does
nothing.

One deviation is worth knowing about: when a handler calls `WriteHeader` without setting `Content-Type`, the
status waits for the first `Write`, `Flush` or `Hijack`, or for the handler to return, as the type is sniffed from
the body. Headers changed before that still reach the client, where `net/http` would have ignored them.

### RealIP middleware

RealIP is a middleware that sets a http.Request's RemoteAddr to the results of parsing various headers that contain the client's real IP address. It checks headers in the following priority order:

1. `X-Real-IP` - trusted proxy (nginx/reproxy) sets this to actual client
2. `CF-Connecting-IP` - Cloudflare's header for original client
3. `X-Forwarded-For` - leftmost public IP (original client in CDN/proxy chain)
4. `RemoteAddr` - fallback for direct connections

Only public IPs are accepted from headers; private/loopback/link-local IPs are skipped. This makes the middleware compatible with CDN setups like Cloudflare where the leftmost IP in `X-Forwarded-For` is the actual client.

The headers are read from any peer, nothing checks that the request came through a trusted proxy. This middleware should only be used if user can trust the headers sent with request: without a reverse proxy, or behind one that passes along header values from the client, a malicious client can set any of these headers and spoof its IP address, which also defeats `OnlyFrom`. The proxy must overwrite all three headers, `X-Real-IP`, `CF-Connecting-IP` and `X-Forwarded-For`, not only the one it uses: when it puts a private address in `X-Real-IP`, that header is skipped, and a client-supplied `X-Forwarded-For` it left in place wins. Behind a proxy you can name, use `RealIPWithTrustedProxies` instead, after checking its requirements below: the proxy has to append to `X-Forwarded-For` unless `PreferXRealIP` fits, and a Unix-socket listener gets no client address.

### RealIPWithTrustedProxies middleware

`RealIPWithTrustedProxies(trustedProxies)` sets `RemoteAddr` to the client's address, as `RealIP` does, but reads the forwarding headers only when the direct peer is one of the trusted proxies. Any other peer is known by its own address, without the port, whatever headers it sent. Build the list with `realip.ParseTrustedProxies`, which takes CIDRs and bare IPs and returns an error for a malformed entry; `realip.TrustsAnyPeer` reports a catch-all such as `0.0.0.0/0`, which trusts every client again. Keep only proxies in the list: any host in a trusted range can set the client address, so name the proxy itself, not the whole Docker address pool. A compose network includes its gateway, which can be the proxy's own peer, see below.

```go
trusted, err := realip.ParseTrustedProxies([]string{"172.18.0.5", "10.0.0.5"})
if err != nil {
	return err
}
router.Use(rest.RealIPWithTrustedProxies(trusted)) // ahead of the request logger
```

From a trusted peer the address comes from `X-Forwarded-For`, all its header lines as one list, read right to left: entries inside the trusted ranges are skipped and the first other entry is the client. If every entry is trusted, the leftmost one is. An empty or malformed entry stops the walk at the peer's address, and without the header the peer's own address is used. So a trusted proxy that sends no `X-Forwarded-For`, such as nginx with only `proxy_set_header X-Real-IP $remote_addr`, gives every request its own address, and an `OnlyFrom` or `Profiler` rule naming that address, such as `127.0.0.1` for a proxy on the same host, admits every client; a proxy that passes the client's `X-Forwarded-For` on without appending lets the client choose its address. Such a proxy has to append to `X-Forwarded-For`, or the middleware needs `PreferXRealIP` below. This is safe behind a proxy that appends its peer to `X-Forwarded-For`, as nginx with `$proxy_add_x_forwarded_for` and `httputil.NewSingleHostReverseProxy` do, as long as that peer is outside the trusted ranges; an `httputil.ReverseProxy` with a `Rewrite` function has to call `SetXForwarded`. When the proxy's peer is inside them, such as the gateway of a Docker network the proxy runs in, the walk passes that address and takes whatever the client put in front of it: trust only the proxy's own address, or use `PreferXRealIP` below. A CDN in front of the proxy goes into the trusted list, and has to append the visitor's address to `X-Forwarded-For`: a CDN that names the visitor only in a header of its own leaves the walk at whatever the client sent in `X-Forwarded-For`, or at the CDN's edge address when it drops that header, so it must stay out of the trusted list. `CF-Connecting-IP` is never read, since a proxy can pass it on from any client.

`realip.PreferXRealIP()`, passed as `rest.RealIPWithTrustedProxies(trusted, realip.PreferXRealIP())`, takes `X-Real-IP` from a trusted peer first, as sent, when the request carries exactly one such header and it is an IP address, private and trusted addresses included. It is for a proxy whose own peer address falls inside the trusted ranges, such as the gateway of a Docker network: there `X-Forwarded-For` alone walks past that address to whatever the client put in front of it. Use it only when every trusted proxy sets `X-Real-IP` itself and replaces the client's, as nginx does with `proxy_set_header X-Real-IP $remote_addr`. A proxy that passes the client's `X-Real-IP` on, as `httputil.ReverseProxy` does, lets any client choose its address, loopback included, and so pass `OnlyFrom` and `Profiler` rules.

The middleware removes `X-Real-IP`, `X-Forwarded-For` and `CF-Connecting-IP` from every request, so `realip.Get`, the request logger and `OnlyFrom` further down the chain see the address it chose, and a client's header cannot change it there. Mount it ahead of (outside) the request logger: the headers go from the map that request copies above it share, while `RemoteAddr` changes only on the request it is given, so a logger above it logs the proxy's address when a middleware in between copies the request, as `Trace` does. With no trusted proxies every request keeps its peer's address. `realip.GetTrusted(r, trustedProxies)` gives the same address without changing the request.

A peer whose address is not an IP, such as nginx in front of a Unix-socket listener, cannot be named in the trusted list: the headers are still removed and no client address is found, so the request logger writes `unknown ip` and `OnlyFrom` answers 500. The middleware does not fit that setup. An `httputil.ReverseProxy` mounted below the middleware gets a `RemoteAddr` without a port and no `X-Forwarded-For`, so it forwards no client address to its backend unless its `Rewrite` sets one: `pr.Out.Header.Set("X-Forwarded-For", pr.In.RemoteAddr)`, after any `pr.SetXForwarded()`.

### Timeout middleware

Timeout bounds a request to the given duration and responds with `StatusGatewayTimeout` (504) at the deadline if the handler has not finished — even for a handler that does not observe the context. The handler runs with a context deadline and its output is buffered. On success the buffered response is written through unchanged, except that its `Vary` values are appended to any set outside `Timeout`. If the deadline fires first, the buffered output is discarded, a 504 is sent, and further writes by the still-running handler return `http.ErrHandlerTimeout`. Because the response is buffered, `http.Flusher` and `http.Hijacker` are not available under `Timeout` (as with `net/http.TimeoutHandler`), so it is not suitable for streaming or connection-hijacking handlers. A non-positive duration disables the middleware (the handler is called directly).

```go
handler := rest.Wrap(router, rest.Timeout(5*time.Second))
```

With chi, wrap the whole router as above and don't pass `Timeout` to its `Use`: chi reuses the routing context of a request once the
504 is sent, so a handler that still runs can get the `chi.URLParam` of another request. The logger, `Gzip` and others that belong outside
`Timeout` then move from `Use` to the same `rest.Wrap`, before `Timeout`.

### CORS middleware

Handles Cross-Origin Resource Sharing, allowing controlled access from different origins.

```go
// allow all origins (default)
router.Use(rest.CORS())

// specific origins with credentials
router.Use(rest.CORS(
    rest.CorsAllowedOrigins("https://app.example.com", "https://admin.example.com"),
    rest.CorsAllowCredentials(true),
    rest.CorsMaxAge(86400),
))

// full configuration
router.Use(rest.CORS(
    rest.CorsAllowedOrigins("https://app.example.com"),
    rest.CorsAllowedMethods("GET", "POST", "PUT", "DELETE"),
    rest.CorsAllowedHeaders("Authorization", "Content-Type", "X-Custom-Header"),
    rest.CorsExposedHeaders("X-Request-Id", "X-Total-Count"),
    rest.CorsAllowCredentials(true),
    rest.CorsMaxAge(3600),
))
```

Features:
- Automatic preflight (OPTIONS) handling
- Origin validation with case-insensitive matching
- Credentials support (reflects the request origin instead of `*`)
- Configurable cache duration for preflight results
- Cache-correct `Vary` headers (`Vary: Origin` on every response, including one without `Origin` or for a disallowed origin, plus `Access-Control-Request-Method` and `Access-Control-Request-Headers` on preflight). They are added to the response headers, so a handler that replaces `Vary` with `Header().Set` drops them, unless it is behind a `Timeout` placed inside `CORS`

Available options:
- `CorsAllowedOrigins(origins...)` - allowed origins (default: `*`), can't include `*` with credentials enabled
- `CorsAllowedMethods(methods...)` - allowed HTTP methods (default: GET, POST, PUT, PATCH, DELETE, OPTIONS, HEAD)
- `CorsAllowedHeaders(headers...)` - allowed request headers (default: Accept, Content-Type, Authorization, X-Requested-With)
- `CorsExposedHeaders(headers...)` - headers exposed to client
- `CorsAllowCredentials(bool)` - enable credentials (cookies, auth headers)
- `CorsUnsafeAnyOriginWithCredentials(bool)` - allow `*` together with credentials, see below
- `CorsMaxAge(seconds)` - preflight cache duration

`CORS` panics if credentials are enabled while `*` is among the allowed origins, the default list included.
That combination reflects any origin back together with `Access-Control-Allow-Credentials: true`, which lets
any site a signed-in user visits read authenticated responses, so it should not be reached by accident.
Name the origins instead:

```go
router.Use(rest.CORS(
    rest.CorsAllowedOrigins("https://app.example.com"),
    rest.CorsAllowCredentials(true),
))
```

A service that genuinely has to accept credentialed requests from arbitrary third-party origins, such as an
embeddable widget, can opt back in explicitly. Do this only when state-changing requests are protected by
something other than the origin:

```go
router.Use(rest.CORS(
    rest.CorsAllowedOrigins("*"),
    rest.CorsAllowCredentials(true),
    rest.CorsUnsafeAnyOriginWithCredentials(true),
))
```

### Secure middleware

Adds security headers to responses. By default sets: `X-Frame-Options`, `X-Content-Type-Options`, `Referrer-Policy`, `X-XSS-Protection`, and `Strict-Transport-Security` (for HTTPS only).

```go
// with sensible defaults
router.Use(rest.Secure())

// with full security headers for web apps (adds CSP and Permissions-Policy)
router.Use(rest.Secure(rest.SecAllHeaders()))

// with custom options
router.Use(rest.Secure(
    rest.SecFrameOptions("SAMEORIGIN"),
    rest.SecReferrerPolicy("no-referrer"),
    rest.SecHSTS(86400, true, true),
    rest.SecContentSecurityPolicy("default-src 'self'"),
    rest.SecPermissionsPolicy("geolocation=(), camera=()"),
))
```

Default headers:
- `X-Frame-Options: DENY` - prevents clickjacking
- `X-Content-Type-Options: nosniff` - prevents MIME-type sniffing
- `Referrer-Policy: strict-origin-when-cross-origin` - controls referrer information
- `X-XSS-Protection: 1; mode=block` - enables XSS filtering (legacy browsers)
- `Strict-Transport-Security: max-age=31536000; includeSubDomains` - enforces HTTPS (only sent over HTTPS)

Available options:
- `SecFrameOptions(value)` - set X-Frame-Options (DENY, SAMEORIGIN)
- `SecContentTypeNosniff(enable)` - enable/disable nosniff
- `SecReferrerPolicy(policy)` - set Referrer-Policy
- `SecContentSecurityPolicy(policy)` - set Content-Security-Policy
- `SecPermissionsPolicy(policy)` - set Permissions-Policy
- `SecHSTS(maxAge, includeSubdomains, preload)` - configure HSTS
- `SecXSSProtection(value)` - set X-XSS-Protection
- `SecAllHeaders()` - convenience option that sets CSP and Permissions-Policy with restrictive defaults

### CSRF middleware

Provides Cross-Site Request Forgery protection using modern browser Fetch metadata headers (`Sec-Fetch-Site`, `Origin`).
The implementation is chosen by the version of the Go toolchain that builds the program, not by `go.mod`: a Go 1.25 or
newer toolchain wraps the stdlib's `http.CrossOriginProtection`, an older one uses a custom implementation.
The two differ in bypass patterns and letter case. On Go 1.25+ `AddBypassPattern` takes `http.ServeMux` patterns, such as
`"POST /hooks/github"` or `"/api/{id}/callback"`, and panics when a pattern conflicts with one added before, as adding
`"/oauth/"` twice does. Before Go 1.25 only exact paths and prefixes ending in `/`, such as `"/oauth/"`, are matched,
and a repeated pattern is accepted.

On Go 1.25+ the host part of `Origin` must match the request `Host` exactly for the same-host check to pass. Trusted
origins must match the full `Origin` exactly. Without `Sec-Fetch-Site`, a case difference between the hosts can therefore
cause a POST to be rejected. Before Go 1.25 letter case is ignored. `AddTrustedOrigin` lowercases the origin on both.

Basic protection:

```go
protection := rest.NewCrossOriginProtection()
router.Use(protection.Handler)
```

With trusted origins for cross-origin requests:

```go
protection := rest.NewCrossOriginProtection()
if err := protection.AddTrustedOrigin("https://mobile.example.com"); err != nil {
    log.Fatal(err)
}
if err := protection.AddTrustedOrigin("https://admin.example.com"); err != nil {
    log.Fatal(err)
}
router.Use(protection.Handler)
```

With bypass patterns for webhooks or OAuth:

```go
protection := rest.NewCrossOriginProtection()
protection.AddBypassPattern("/api/webhook")
protection.AddBypassPattern("/oauth/")
router.Use(protection.Handler)
```

With custom deny handler:

```go
protection := rest.NewCrossOriginProtection()
protection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    http.Error(w, "CSRF validation failed", http.StatusForbidden)
}))
router.Use(protection.Handler)
```

How it works:
- Safe methods (GET, HEAD, OPTIONS) are always allowed
- Checks `Sec-Fetch-Site` header for "same-origin" or "none"
- Falls back to comparing `Origin` header with request `Host`
- Requests without these headers are assumed same-origin (non-browser clients)

Available methods:
- `NewCrossOriginProtection()` - creates new CSRF protection middleware
- `AddTrustedOrigin(origin)` - adds origin allowed for cross-origin requests (format: "scheme://host[:port]")
- `AddBypassPattern(pattern)` - adds URL pattern that bypasses protection (for webhooks, OAuth, etc.), see above for the pattern syntax
- `SetDenyHandler(handler)` - sets custom handler for rejected requests (default: 403 Forbidden)
- `Check(request)` - manually validates a request, returns error if blocked; the deny handler is not called
- `Handler(handler)` - wraps an http.Handler with CSRF protection

### Maybe middleware

Maybe middleware allows changing the flow of the middleware stack execution depending on the return
value of maybeFn(request). This is useful, for example, to skip a middleware handler if a request does not satisfy the maybeFn logic.
The given middleware is called once, when the chain is built, so what it keeps, such as a counter, is shared by all requests.

### Reject middleware

Reject is a middleware that rejects requests with a given status code and message based on a user-defined function.
This is useful, for example, to reject requests to a particular resource based on a request header, 
or to implement a conditional request handler based on service parameters.

example with chi router:

```go
    router := chi.NewRouter()
	
	rejectFn := func(r *http.Request) (bool) {
        return r.Header.Get("X-Request-Id") == "" // reject if no X-Request-Id header
    }
	
	router.Use(rest.Reject(http.StatusBadRequest, "X-Request-Id header is required", rejectFn))
```

### BasicAuth middleware family

The package provides several BasicAuth middleware implementations for different authentication needs:

#### BasicAuth
The base middleware that requires basic auth and matches user & passwd with a client-provided checker function.
```go
checkFn := func(user, passwd string) bool {
    matchUser := subtle.ConstantTimeCompare([]byte(user), []byte("admin")) == 1
    matchPass := subtle.ConstantTimeCompare([]byte(passwd), []byte("secret")) == 1
    return matchUser && matchPass
}
router.Use(rest.BasicAuth(checkFn))
```

#### BasicAuthWithUserPasswd
A simpler version comparing user & password with provided values directly.
```go
router.Use(rest.BasicAuthWithUserPasswd("admin", "secret"))
```

#### BasicAuthWithBcryptHash
Matches username and bcrypt-hashed password. Useful when storing hashed passwords.
```go
hash, err := rest.GenerateBcryptHash("secret")
if err != nil {
    // handle error
}
router.Use(rest.BasicAuthWithBcryptHash("admin", hash))
```

#### BasicAuthWithArgon2Hash
Similar to bcrypt version but uses Argon2id hash with a separate salt. Both hash and salt are base64 encoded.
```go
hash, salt, err := rest.GenerateArgon2Hash("secret")
if err != nil {
    // handle error
}
router.Use(rest.BasicAuthWithArgon2Hash("admin", hash, salt))
```

#### BasicAuthWithPrompt
Similar to BasicAuthWithUserPasswd but adds browser's authentication prompt by setting the WWW-Authenticate header.
```go
router.Use(rest.BasicAuthWithPrompt("admin", "secret"))
```

#### BasicAuthWithBcryptHashAndPrompt
Similar to BasicAuthWithBcryptHash but adds browser's authentication prompt by setting the WWW-Authenticate header.
```go
hash, err := rest.GenerateBcryptHash("secret")
if err != nil {
    // handle error
}
router.Use(rest.BasicAuthWithBcryptHashAndPrompt("admin", hash))
```

`BasicAuth`, `BasicAuthWithUserPasswd`, `BasicAuthWithBcryptHash` and `BasicAuthWithArgon2Hash`:
- Return `StatusUnauthorized` (401) if no auth header provided
- Return `StatusForbidden` (403) if credentials check failed

`BasicAuthWithPrompt` and `BasicAuthWithBcryptHashAndPrompt` return `StatusUnauthorized` (401) with
`WWW-Authenticate: Basic realm="restricted", charset="UTF-8"` in both cases, so the browser asks for credentials again.

All BasicAuth middlewares add IsAuthorized flag to the request context, retrievable with `rest.IsAuthorized(r.Context())`.

The provided checkers compare with `subtle.ConstantTimeCompare`, and the hashed variants compute the hash for a wrong user name too,
so a wrong user name takes as long to reject as a wrong password. With `BasicAuth`, the checker is yours and should do the same.

The hashed variants compute a hash for every request with credentials, and each Argon2id hash takes 64 MiB of memory. Place
[Throttle](#throttle-middleware) before them, inside `Timeout` if there is one, with a limit that fits the memory available for these checks.

### Benchmarks middleware

Benchmarks middleware allows measuring the time of request handling, number of requests per second and report aggregated metrics. 
This middleware keeps track of the request in the memory, one data point per second for the last 15 minutes by default;
`rest.NewBenchmarks().WithTimeRange(d)` keeps `d` instead.

To retrieve the data user should call `Stats(d duration)` method. 
The `duration` is the time window for which the benchmark data should be returned. 
It can be any duration from 1s to the kept time range. Note: all the time data is in microseconds.

`RequestsSec` is the number of requests divided by the number of seconds from the first second with requests in the
window through the last, including any idle seconds in between, so it is the rate while requests were coming, not an
average over the whole window:
60 requests in a single second give 60 for a one-minute window.

example with chi router:

```go
    router := chi.NewRouter()
	bench := rest.NewBenchmarks()
	router.Use(bench.Handler)
	...
	router.Get("/bench", func(w http.ResponseWriter, r *http.Request) {
        resp := struct {
            OneMin     rest.BenchmarkStats `json:"1min"`
            FiveMin    rest.BenchmarkStats `json:"5min"`
            FifteenMin rest.BenchmarkStats `json:"15min"`
        }{
            bench.Stats(time.Minute),
            bench.Stats(time.Minute * 5),
            bench.Stats(time.Minute * 15),
        }
        rest.RenderJSON(w, resp)
    })
```

## Helpers

- `rest.Wrap` - converts a list of middlewares to nested handlers calls; the first middleware listed is the outermost and runs first
- `rest.JSON` - map alias, just for convenience `type JSON map[string]interface{}`
- `rest.RenderJSON` -  renders json response from `interface{}`
- `rest.RenderJSONFromBytes` - renders json response from `[]byte`
- `rest.RenderJSONWithHTML` -  renders json response with html tags and forced `charset=utf-8`
- `rest.SendErrorJSON` - sends `{"error": msg}` with the given status code and, when given a logger backend, logs `err`, the request and the caller; `err` is never sent to the client
- `rest.NewErrorLogger` - creates a struct providing shorter form of logger call
- `rest.NewFileServer(public, local, options...)` - creates a file server for static assets from the `local` directory under the `public` URL prefix, with directory listing disabled by default. Options: `rest.FsOptSPA` serves `/index.html` for a missing file, `rest.FsOptListing` turns directory listing on, `rest.FsOptCustom404(reader)` serves a custom 404 page, which is not used when listing is on. `rest.FileServer` and `rest.FileServerSPA` are deprecated shortcuts for it
- `realip.Get` - returns client's IP address
- `rest.ParseFromTo` - parses the "from" and "to" query params of the request, both required, in one of the formats `2006-01-02T15:04:05.000000000`, `2006-01-02T15:04:05`, `2006-01-02T15:04`, `20060102` or RFC 3339; values without a zone are UTC
- `rest.DecodeJSON` - decodes request body to the provided struct
- `rest.EncodeJSON` - encodes response body from the provided struct, sets `Content-Type` to `application/json` and sends the status code. The value is encoded before anything is written, so an encoding failure leaves the response uncommitted and the caller can still replace it with an error status. Write failures are reported too, by which point the response has already been committed

## Profiler

Profiler is a convenient sub-router used for mounting net/http/pprof, i.e.

```go
mux := http.NewServeMux()
mux.Handle("/debug/", http.StripPrefix("/debug", rest.Profiler("127.0.0.1")))
```

The handler expects paths starting at `/pprof/` and `/vars`, so mount it with the prefix stripped. The index is then at `/debug/pprof/`, with the trailing slash: a request for `/debug/pprof` is redirected to `/pprof/`, outside the mount.

It exposes a bunch of `/pprof/*` endpoints as well as `/vars`. Builtin support for `onlyIps` allows restricting access, which is important if it runs on a publicly exposed port. However, counting on IP check only is not that reliable way to limit request and for production use it would be better to add some sort of auth (for example provided `BasicAuth` middleware) or run with a separate http server, exposed to internal ip/port only.
Called without any address, `rest.Profiler()` rejects every request, as `rest.Metrics()` does: `/pprof/cmdline` and `/vars` publish the command line, which usually carries the flag values the process was started with.
To serve it to every source on purpose, use `rest.ProfilerAllowAll()`: it skips the ip check, so it also serves a Unix socket client, whose address is not an IP. Only do this where something else already keeps the endpoint private.

Importing `rest` registers the standard `/debug/pprof/*` and `/debug/vars` handlers on `http.DefaultServeMux`, through its `net/http/pprof` and `expvar` imports, even if you never call `Profiler`. On that mux they take precedence over a `/debug/` mount and bypass the Profiler's ip check, so pass a mux of your own, such as the `mux` in the example, as the server's `Handler`: a server with a nil `Handler` serves `http.DefaultServeMux`.
