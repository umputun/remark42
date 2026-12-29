// Package routegroup provides a way to group routes and applies middleware to them.
// Works with the standard library's http.ServeMux.
package routegroup

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Bundle represents a group of routes with associated middleware.
type Bundle struct {
	mux         *http.ServeMux                    // the underlying mux to register the routes to
	basePath    string                            // base path for the group
	middlewares []func(http.Handler) http.Handler // middlewares stack, without the root's in other bundles

	// optional custom 404 handler
	notFound http.HandlerFunc

	// chain returns the mux wrapped with the root middlewares, used on the root bundle only.
	// It is built on the first request, once for all of them, and again if Use adds a middleware later.
	chain func() http.Handler

	// root points to the root bundle for global middleware application.
	// for the root bundle, root == nil.
	root *Bundle

	// routesLocked indicates that routes have been registered on this bundle
	// and no further middlewares may be added to it.
	routesLocked bool
}

// New creates a new Group.
func New(mux *http.ServeMux) *Bundle {
	return Mount(mux, "")
}

// Mount creates a new group with a specified base path.
func Mount(mux *http.ServeMux, basePath string) *Bundle {
	b := &Bundle{mux: mux, basePath: basePath}
	b.chain = sync.OnceValue(b.wrapGlobal)
	return b
}

// inPatternKey is the context key of the pattern a request had before ServeHTTP set the matched one:
// empty, or the pattern of an outer mux. It holds the root bundle, since bundles may be nested.
type inPatternKey struct{ root *Bundle }

// ServeHTTP implements the http.Handler interface
func (b *Bundle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// resolve the root bundle (where global middlewares live).
	root := b
	if b.root != nil {
		root = b.root
	}

	orig := r

	// if a pattern was found, create a shallow copy of the request with the pattern set
	// this allows global middlewares to see the pattern before mux.ServeHTTP is called
	if _, pattern := b.mux.Handler(r); pattern != "" {
		r2 := r.WithContext(context.WithValue(r.Context(), inPatternKey{root}, r.Pattern))
		r2.Pattern = pattern
		r = r2
	} else if r.Pattern != "" || r.Context().Value(inPatternKey{root}) != nil {
		// matched before, by an outer mux or by this router. mux.ServeHTTP clears the match if the request
		// has no route, so it gets a copy
		r = r.WithContext(context.WithValue(r.Context(), inPatternKey{root}, r.Pattern))
	}

	// a handler parses the form on the copy, but http.Server removes the temp files of uploads through its own request
	defer func() { orig.Form, orig.PostForm, orig.MultipartForm = r.Form, r.PostForm, r.MultipartForm }()

	root.chain().ServeHTTP(w, r)
}

// serveMux lets the mux do its routing (including setting path parameters),
// but intercepts 404s to use the custom handler if provided. Called on the root bundle, after its middlewares.
func (b *Bundle) serveMux(w http.ResponseWriter, r *http.Request) {
	if b.notFound == nil {
		b.mux.ServeHTTP(w, r)
		return
	}

	// decide from the request as root middlewares left it, since they may rewrite its path
	handler, pattern := b.mux.Handler(r)
	if pattern != "" {
		b.mux.ServeHTTP(w, r)
		return
	}

	// no route matched, need to check if it's a true 404
	// probe the synthetic handler to see what status it would return
	probe := &statusRecorder{status: http.StatusOK}
	handler.ServeHTTP(probe, r)

	// let the mux handle redirects and method mismatches
	if probe.status != http.StatusNotFound {
		b.mux.ServeHTTP(w, r)
		return
	}

	// it's a true 404, use custom handler; a pattern set by ServeHTTP names a route rewritten away from.
	// if a middleware replaced the context, the incoming pattern is unknown and stays empty
	r.Pattern, _ = r.Context().Value(inPatternKey{b}).(string)
	b.notFound.ServeHTTP(w, r)
}

// Group creates a new group with the same middleware stack as the original on top of the existing bundle.
func (b *Bundle) Group() *Bundle {
	return b.clone() // copy the middlewares to avoid modifying the original
}

// Mount creates a new group with a specified base path on top of the existing bundle.
// A slash at the end of the base path and one at the start of a route count as one.
func (b *Bundle) Mount(basePath string) *Bundle {
	g := b.clone() // copy the middlewares to avoid modifying the original
	g.basePath = g.join(basePath)
	return g
}

// Use adds middleware(s) to the Group.
// Middlewares are executed in the order they are added.
// Note: Root-level middlewares (added to the root bundle) have access to the matched
// route pattern via r.Pattern, but execute before path parameters are parsed, so
// r.PathValue() does not return this router's values in them until they call next.ServeHTTP.
// If a root-level middleware changes the path, r.Pattern keeps its original value until the mux routes the request.
// Middlewares on bundles derived with Group, With or the Bundle's Mount execute after routing and have full
// access to path values. The package-level Mount makes a root bundle.
func (b *Bundle) Use(middleware func(http.Handler) http.Handler, more ...func(http.Handler) http.Handler) {
	// disallow adding middlewares after any routes have been registered on this bundle.
	if b.routesLocked {
		panic("routegroup: Use called after routes were registered on this bundle; add middlewares before registering routes or use Group/With for scoped middleware")
	}
	b.middlewares = append(b.middlewares, middleware)
	b.middlewares = append(b.middlewares, more...)
	if b.root == nil {
		b.chain = sync.OnceValue(b.wrapGlobal)
	}
}

// With adds new middleware(s) to the Group and returns a new Group with the updated middleware stack.
// The With method is similar to Use, but instead of modifying the current Group,
// it returns a new Group instance with the added middleware(s).
// This allows for creating chain of middleware without affecting the original Group.
func (b *Bundle) With(middleware func(http.Handler) http.Handler, more ...func(http.Handler) http.Handler) *Bundle {
	g := b.clone()
	g.Use(middleware, more...)
	return g
}

// Handle adds a new route to the Group's mux, applying all middlewares to the handler.
func (b *Bundle) Handle(pattern string, handler http.Handler) {
	method, path := splitPattern(pattern)
	if strings.HasSuffix(path, "/") { // a subtree, such as a file server's
		b.register(method, path, handler)
		return
	}
	b.HandleFunc(pattern, handler.ServeHTTP)
}

// HandleFiles is a helper to serve static files from a directory
func (b *Bundle) HandleFiles(pattern string, root http.FileSystem) {
	method, path := splitPattern(pattern)
	if !strings.HasSuffix(path, "/") {
		path += "/"
	}
	prefix := strings.TrimSuffix(b.join(path), "/")
	b.register(method, path, http.StripPrefix(prefix, http.FileServer(root)))
}

// HandleFunc registers the handler function for the given pattern to the Group's mux.
// The handler is wrapped with the Group's middlewares.
func (b *Bundle) HandleFunc(pattern string, handler http.HandlerFunc) {
	method, path := splitPattern(pattern)
	if path == "/" || b.join(path) == "/" {
		path = "/{$}" // handle the root request without becoming a catch-all
	}
	b.registerFunc(method, path, handler)
}

// Handler returns the handler and the pattern that matches the request.
// It always returns a non-nil handler, see http.ServeMux.Handler documentation for details.
func (b *Bundle) Handler(r *http.Request) (h http.Handler, pattern string) {
	return b.mux.Handler(r)
}

// DisableNotFoundHandler has no effect.
//
// Deprecated: this method has no effect.
func (b *Bundle) DisableNotFoundHandler() {}

// NotFoundHandler sets a custom handler for true 404 responses.
// Method mismatches and path-cleanup redirects are handled by http.ServeMux.
func (b *Bundle) NotFoundHandler(handler http.HandlerFunc) {
	// always set on the root bundle so custom 404 works regardless of which bundle serves.
	if b.root != nil {
		b.root.notFound = handler
		return
	}
	b.notFound = handler
}

// Route allows for configuring the Group inside the configureFn function.
// When called on the root bundle, it automatically creates a new group to avoid
// accidentally modifying the root bundle's middleware stack.
func (b *Bundle) Route(configureFn func(*Bundle)) {
	// if called on root bundle, auto-create a group for better UX
	if b.root == nil {
		child := b.Group()
		configureFn(child)
		// if child registered routes, lock root too to prevent Use() after routes
		if child.routesLocked {
			b.routesLocked = true
		}
		return
	}
	configureFn(b)
}

// HandleRoot adds a handler for the group's root path without trailing slash.
// This avoids the redirect that would occur with a "/" pattern.
// On a bundle without a base path, or mounted at "/", it handles the exact root "/" only, not every path.
// On any other base path that ends with a slash, such as "/api/", it handles every path under it.
// Method parameter can be empty to register for all HTTP methods.
func (b *Bundle) HandleRoot(method string, handler http.Handler) {
	b.register(method, b.rootPath(), handler)
}

// HandleRootFunc is like HandleRoot but takes a handler function.
func (b *Bundle) HandleRootFunc(method string, handler http.HandlerFunc) {
	b.registerFunc(method, b.rootPath(), handler)
}

// rootPath is the path of the group's root for route: nothing beside the base path, or, when the group's root
// is "/", the exact root, which is no catch-all
func (b *Bundle) rootPath() string {
	if b.basePath == "" || b.basePath == "/" {
		return "/{$}"
	}
	return ""
}

// matches non-space characters, spaces, then anything, i.e. "GET /path/to/resource"
var reGo122 = regexp.MustCompile(`^(\S+)\s+(.+)$`)

// splitPattern separates the optional method of a pattern from the path, i.e. "GET /path/to/resource"
func splitPattern(pattern string) (method, path string) {
	if matches := reGo122.FindStringSubmatch(pattern); matches != nil {
		return matches[1], matches[2]
	}
	return "", pattern
}

// register adds the handler for the path under the base path, wrapped with the bundle's middlewares
func (b *Bundle) register(method, path string, handler http.Handler) {
	b.mux.Handle(b.route(method, path), b.wrapMiddleware(handler))
}

// registerFunc is register for a function, a nil one fails the request and not the registration
func (b *Bundle) registerFunc(method, path string, handler http.HandlerFunc) {
	b.mux.HandleFunc(b.route(method, path), b.wrapMiddleware(handler).ServeHTTP)
}

// route makes the pattern the mux takes for the path under the base path, an empty method stands for all methods.
// From the first one on, no middleware can be added to the bundle.
func (b *Bundle) route(method, path string) string {
	b.routesLocked = true
	pattern := b.join(path)
	if method != "" {
		pattern = method + " " + pattern
	}
	return pattern
}

// join puts the path under the base path. The slash at the end of the base path and the one at the start of the path
// make one: with two, the mux takes the empty segment between them for a wildcard, so "//x" matches "/any/x" and not "/x".
func (b *Bundle) join(path string) string {
	if strings.HasSuffix(b.basePath, "/") {
		path = strings.TrimPrefix(path, "/")
	}
	return b.basePath + path
}

// wrapMiddleware applies the bundle's middlewares to a handler. The ones of the root bundle
// are not applied here, ServeHTTP applies them to every request.
func (b *Bundle) wrapMiddleware(handler http.Handler) http.Handler {
	if b.root == nil {
		return handler
	}
	for _, mw := range slices.Backward(b.middlewares) {
		handler = mw(handler)
	}
	return handler
}

// clone makes a bundle derived from b, with its own copy of b's middlewares. The root's middlewares
// are left out, see wrapMiddleware.
func (b *Bundle) clone() *Bundle {
	if b.root == nil {
		return &Bundle{mux: b.mux, basePath: b.basePath, root: b}
	}
	return &Bundle{mux: b.mux, basePath: b.basePath, root: b.root, middlewares: slices.Clone(b.middlewares)}
}

// Wrap directly wraps the handler with the provided middleware(s).
func Wrap(handler http.Handler, mw1 func(http.Handler) http.Handler, mws ...func(http.Handler) http.Handler) http.Handler {
	for _, mw := range slices.Backward(mws) {
		handler = mw(handler)
	}
	return mw1(handler) // apply the first middleware
}

// wrapGlobal applies the root bundle's middlewares to the mux.
func (b *Bundle) wrapGlobal() http.Handler {
	var handler http.Handler = http.HandlerFunc(b.serveMux)
	for _, v := range slices.Backward(b.middlewares) {
		handler = v(handler)
	}
	return handler
}

// statusRecorder is a minimal ResponseWriter that only records the status code.
// Used to probe what status the mux would return without actually writing a response.
type statusRecorder struct {
	status int
}

func (r *statusRecorder) Header() http.Header {
	return make(http.Header)
}

func (r *statusRecorder) Write([]byte) (int, error) {
	return 0, nil
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
}
