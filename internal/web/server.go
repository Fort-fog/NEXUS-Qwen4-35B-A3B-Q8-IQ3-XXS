// Package web contains the HTTP server: routing, middleware chain,
// handlers and rendering helpers.
package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"io/fs"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"nexus/internal/adminapi"
	"nexus/internal/auth"
	"nexus/internal/catalog"
	"nexus/internal/config"
	"nexus/internal/shop"
	"nexus/internal/store"
	"nexus/internal/web/authmiddleware"
)

// staticFS holds the embedded, self-contained site assets.
//
//go:embed static
var staticFS embed.FS

// securityCSP is a restrictive Content-Security-Policy. Inline styles are
// allowed because the design uses inline animation keyframes; scripts are
// limited to 'self'.
const securityCSP = "default-src 'self'; " +
	"script-src 'self'; " +
	"style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; " +
	"font-src 'self'; " +
	"connect-src 'self'; " +
	"frame-ancestors 'self'; " +
	"base-uri 'self'; " +
	"form-action 'self'"

// gzipMinSize is the smallest text response body we compress.
const gzipMinSize = 1024

// Server bundles everything the running application needs: configuration,
// store, authentication service, catalogue, route table, admin guard and the
// session janitor. Handlers are built once and served forever.
type Server struct {
	cfg      config.Config
	st       *store.Store
	auth     *auth.Service
	guard    *authmiddleware.Guard
	catalog  *catalog.Service
	api      *catalog.API
	shop     *shop.Service
	commerce *shop.API
	router   *router
	janitor  *authmiddleware.Janitor
	handler  http.Handler
}

// NewServer builds the application with the default authentication options
// (session lifetime and cookie security come from the configuration).
func NewServer(cfg config.Config, st *store.Store) *Server {
	return NewServerWithOptions(cfg, st, auth.Options{})
}

// NewServerWithOptions builds the application with explicit authentication
// options. Fields left zero fall back to the configuration and then to the
// package defaults, which keeps tests able to inject a fixed clock.
func NewServerWithOptions(cfg config.Config, st *store.Store, opt auth.Options) *Server {
	if opt.SessionTTL <= 0 && cfg.SessionTTL > 0 {
		opt.SessionTTL = cfg.SessionTTL
	}
	if opt.CookieName == "" {
		opt.CookieName = auth.DefaultCookieName
	}
	if !opt.SecureCookies {
		opt.SecureCookies = cfg.CookieSecure
	}

	svc := auth.New(st, opt)
	guard := authmiddleware.NewGuard(svc)
	cat := catalog.New(st)
	shopsvc := shop.New(st, shop.ServiceOptions{SecureCookies: cfg.CookieSecure})
	commerce := shop.NewAPI(shopsvc, shop.WithSecureCookies(cfg.CookieSecure))
	rt := newRouter(cfg, st, guard)
	rt.registerPublicRoutes(cfg)
	rt.registerCatalogRoutes(cat)
	rt.registerCommerceRoutes(commerce)
	rt.registerStorefrontRoutes(newStorefront(cfg, st, cat, shopsvc))
	rt.registerAdminRoutes(svc)
	rt.registerAdminAPIRoutes(adminapi.New(st))

	return &Server{
		cfg:      cfg,
		st:       st,
		auth:     svc,
		guard:    guard,
		catalog:  cat,
		api:      catalog.NewAPI(cat),
		shop:     shopsvc,
		commerce: commerce,
		router:   rt,
		janitor:  authmiddleware.NewJanitor(svc, authmiddleware.DefaultPurgeInterval),
		handler:  rt.chain(),
	}
}

// Handler returns the fully wired HTTP handler.
func (s *Server) Handler() http.Handler { return s.handler }

// Routes returns the registered route table (see RouteInfo).
func (s *Server) Routes() []RouteInfo { return s.router.Routes() }

// Auth exposes the authentication service (handlers and tests need it).
func (s *Server) Auth() *auth.Service { return s.auth }

// Guard exposes the administrator guard middleware.
func (s *Server) Guard() *authmiddleware.Guard { return s.guard }

// Janitor exposes the background session purger. Start it with a context that
// is cancelled at shutdown.
func (s *Server) Janitor() *authmiddleware.Janitor { return s.janitor }

// Store exposes the database for handlers and the smoke test.
func (s *Server) Store() *store.Store { return s.st }

// Catalog exposes the public catalogue service.
func (s *Server) Catalog() *catalog.Service { return s.catalog }

// Shop exposes the commerce service (carts, checkout, orders, accounts).
func (s *Server) Shop() *shop.Service { return s.shop }

// Commerce exposes the commerce JSON API (handlers and rate limiter).
func (s *Server) Commerce() *shop.API { return s.commerce }

// Close releases catalogue resources (it drains the buffered product-view
// recorder). Call it during graceful shutdown, before the store is closed.
func (s *Server) Close() error { return s.catalog.Close() }

// NewHandler builds the complete HTTP handler: routes wrapped in the
// middleware chain (request logging with request id, panic recovery,
// security headers, gzip for text responses).
func NewHandler(cfg config.Config, st *store.Store) http.Handler {
	return NewServer(cfg, st).Handler()
}

// registerPublicRoutes registers the storefront, health and static routes.
func (rt *router) registerPublicRoutes(cfg config.Config) {
	static := staticHandler(cfg)
	rt.public("GET /healthz", handleHealthz)
	rt.public("GET /readyz", handleReadyz)
	// The homepage itself is registered by registerStorefrontRoutes; only the
	// asset directory and the health probes belong to the bootstrap.
	// The asset server keys its cache on the full URL path, so it is mounted
	// directly instead of behind StripPrefix.
	rt.public("GET /static/", static.ServeHTTP)
	// Catch-all: anything not matched above is a 404 (the stdlib ServeMux
	// routes unmatched requests here because "/" is the least specific
	// pattern).
	rt.public("/", rt.handleNotFound)
}

// registerCatalogRoutes mounts the public catalogue surface: the generated
// artwork family and the JSON API used by the storefront (catalog, search,
// product pages, typeahead).
func (rt *router) registerCatalogRoutes(cat *catalog.Service) {
	api := catalog.NewAPI(cat)
	rt.public("GET /api/products", api.ListProducts)
	rt.public("GET /api/products/{slug}", api.ShowProduct)
	rt.public("GET /api/products/{slug}/related", api.RelatedProducts)
	rt.public("GET /api/categories", api.ListCategories)
	rt.public("GET /api/categories/{slug}/products", api.CategoryProducts)
	rt.public("GET /api/search/suggest", limitByIP(rt.searchLimiter, api.SuggestHandler))

	// The artwork family is mounted as one pattern because the Go mux cannot
	// express a wildcard inside a segment ("/img/product/{slug}.svg"): the
	// handler parses the path, validates the subject and applies the cache
	// policy for all four kinds itself.
	img := api.Images()
	rt.public("GET /img/", img.ServeHTTP)
}

// mustSub returns a sub-filesystem of the embedded assets, panicking only if
// the build is broken.
func mustSub(fsys embed.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// chain applies the middleware stack. Order matters:
// security headers outermost (always present), then logging (records the
// final status), then panic recovery (inside logging so panics are logged
// with their real status), then gzip closest to the handlers.
func chain(h http.Handler) http.Handler {
	return chainWith(h, nil)
}

// errorRenderer writes the HTML page for an error status. The router supplies
// one backed by the storefront so a panic on a public page still arrives in the
// site's own visual language.
type errorRenderer func(w http.ResponseWriter, r *http.Request, status int)

// chainWith builds the middleware stack with an explicit error page renderer.
func chainWith(h http.Handler, onError errorRenderer) http.Handler {
	h = withSecurityHeaders(h)
	h = withLogging(h)
	h = withRecovery(h, onError)
	h = withGzip(h)
	return h
}

// chain wraps the mux with the standard middleware stack and gives the recovery
// middleware a renderer that uses the storefront pages when they are mounted.
func (rt *router) chain() http.Handler {
	return chainWith(rt.Mux(), func(w http.ResponseWriter, r *http.Request, status int) {
		if wantsJSON(r) {
			writeError(w, status, "internal_error", "internal server error")
			return
		}
		if rt.site != nil {
			rt.site.errorPage(w, r, status)
			return
		}
		renderErrorPage(w, status)
	})
}

// start is used by /readyz to report uptime.
var start = time.Now()

func handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func handleReadyz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ready",
		"uptime": int64(time.Since(start).Seconds()),
	})
}

// staticHandler serves embedded assets, optionally overridden by a directory
// on disk for development (NEXUS_STATIC_DIR). The embedded assets are served
// from memory with a strong ETag, a public max-age and gzip (see assetServer).
func staticHandler(cfg config.Config) http.Handler {
	return newStaticHandler(cfg)
}

// wantsJSON reports whether the client expects a JSON response: the public
// and admin JSON APIs always do, and any client that asks with Accept,
// X-Requested-With or a JSON content type gets JSON errors too.
func wantsJSON(r *http.Request) bool {
	switch {
	case strings.HasPrefix(r.URL.Path, "/api/"), strings.HasPrefix(r.URL.Path, adminPrefix+"/api"):
		return true
	case strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Requested-With")), "xmlhttprequest"):
		return true
	case strings.Contains(r.Header.Get("Accept"), "application/json"):
		return true
	default:
		ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
		return strings.HasPrefix(ct, "application/json")
	}
}

// ---------------------------------------------------------------------------
// Middleware
// ---------------------------------------------------------------------------

type ctxKey int

const ctxKeyRequestID ctxKey = iota

// requestID returns the request id stored in the context, if any.
func requestID(ctx context.Context) string {
	if v, ok := ctx.Value(ctxKeyRequestID).(string); ok {
		return v
	}
	return ""
}

func newRequestID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// withLogging assigns each request an id, echoes it back in X-Request-Id and
// logs method, path, status and duration.
func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newRequestID()
		ctx := context.WithValue(r.Context(), ctxKeyRequestID, id)
		r = r.WithContext(ctx)
		w.Header().Set("X-Request-Id", id)

		lw := &loggingWriter{ResponseWriter: w, status: http.StatusOK}
		t0 := time.Now()
		defer func() {
			slog.Info("request",
				"request_id", id,
				"method", r.Method,
				"path", r.URL.Path,
				"status", lw.status,
				"bytes", lw.bytes,
				"duration_ms", float64(time.Since(t0).Microseconds())/1000.0,
				"remote", r.RemoteAddr,
			)
		}()
		next.ServeHTTP(lw, r)
	})
}

type loggingWriter struct {
	http.ResponseWriter
	status      int
	bytes       int
	wroteHeader bool
}

func (l *loggingWriter) WriteHeader(status int) {
	if !l.wroteHeader {
		l.status = status
		l.wroteHeader = true
	}
	l.ResponseWriter.WriteHeader(status)
}

func (l *loggingWriter) Write(b []byte) (int, error) {
	if !l.wroteHeader {
		l.wroteHeader = true
	}
	n, err := l.ResponseWriter.Write(b)
	l.bytes += n
	return n, err
}

// withRecovery converts panics into a 500 response without leaking stack
// traces to clients. The stack is logged server-side only.
func withRecovery(next http.Handler, onError errorRenderer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			slog.Error("panic recovered",
				"request_id", requestID(r.Context()),
				"method", r.Method,
				"path", r.URL.Path,
				"panic", rec,
				"stack", string(debug.Stack()),
			)
			if wantsJSON(r) {
				writeError(w, http.StatusInternalServerError, "internal_error",
					"internal server error")
				return
			}
			if onError != nil {
				onError(w, r, http.StatusInternalServerError)
				return
			}
			renderErrorPage(w, http.StatusInternalServerError)
		}()
		next.ServeHTTP(w, r)
	})
}

// withSecurityHeaders sets baseline hardening headers on every response.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Content-Security-Policy", securityCSP)
		next.ServeHTTP(w, r)
	})
}

// withGzip compresses text/* responses of at least gzipMinSize bytes for
// clients that accept gzip. The response body is buffered so the size can be
// measured before the headers are committed; if nothing at all was written,
// the response is left untouched (the net/http server then applies its own
// defaults, and an outer panic recovery can still take over).
func withGzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{ResponseWriter: w}
		defer gw.finish()
		next.ServeHTTP(gw, r)
	})
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		if strings.EqualFold(strings.TrimSpace(part), "gzip") {
			return true
		}
	}
	return false
}

type gzipWriter struct {
	http.ResponseWriter
	buf     bytes.Buffer
	status  int
	wrote   bool // handler called WriteHeader or Write
	finishd bool
}

func (g *gzipWriter) WriteHeader(status int) {
	if !g.wrote {
		g.wrote = true
		g.status = status
	}
	// The real WriteHeader is deferred to finish() so we can still set
	// Content-Encoding based on the final body size.
}

func (g *gzipWriter) Write(b []byte) (int, error) {
	if !g.wrote {
		g.wrote = true
		g.status = http.StatusOK
	}
	return g.buf.Write(b)
}

// finish commits the buffered response, compressing it when worthwhile.
func (g *gzipWriter) finish() {
	if g.finishd {
		return
	}
	g.finishd = true
	if !g.wrote {
		// Nothing written: let the net/http server apply its defaults and
		// leave room for an outer recovery handler.
		return
	}
	status := g.status
	if status == 0 {
		status = http.StatusOK
	}
	body := g.buf.Bytes()

	// A handler may compress the body itself and advertise it (assetServer
	// gzips its text assets before writing them). Wrapping such a body again
	// would hand the client a second gzip stream on top of the first, so the
	// buffered bytes are flushed untouched and the Content-Length the handler
	// computed for the compressed body is kept.
	if enc := strings.TrimSpace(g.Header().Get("Content-Encoding")); enc != "" && !strings.EqualFold(enc, "identity") {
		g.ResponseWriter.WriteHeader(status)
		_, _ = g.ResponseWriter.Write(body)
		return
	}

	if isTextish(g.Header().Get("Content-Type")) && len(body) >= gzipMinSize {
		g.Header().Set("Content-Encoding", "gzip")
		if !hasVaryEncoding(g.Header()) {
			g.Header().Add("Vary", "Accept-Encoding")
		}
		g.Header().Del("Content-Length")
		g.ResponseWriter.WriteHeader(status)
		zw := gzip.NewWriter(g.ResponseWriter)
		_, _ = zw.Write(body)
		_ = zw.Close()
		return
	}

	if _, err := strconv.Atoi(g.Header().Get("Content-Length")); err != nil {
		// Keep Content-Length in sync with the buffered body.
		g.Header().Set("Content-Length", strconv.Itoa(len(body)))
	}
	g.ResponseWriter.WriteHeader(status)
	_, _ = g.ResponseWriter.Write(body)
}

// hasVaryEncoding reports whether a Vary header already covers the request
// encoding, so the middleware does not announce it twice.
func hasVaryEncoding(h http.Header) bool {
	for _, v := range h.Values("Vary") {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "Accept-Encoding") {
				return true
			}
		}
	}
	return false
}

func isTextish(contentType string) bool {
	ct := strings.ToLower(contentType)
	return strings.HasPrefix(ct, "text/") ||
		strings.Contains(ct, "json") ||
		strings.Contains(ct, "javascript") ||
		strings.Contains(ct, "xml") ||
		strings.Contains(ct, "svg")
}
