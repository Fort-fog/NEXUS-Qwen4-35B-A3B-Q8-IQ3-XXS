package web

import (
	"log/slog"
	"math"
	"net/http"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"

	"nexus/internal/config"
	"nexus/internal/ratelimit"
	"nexus/internal/store"
	"nexus/internal/web/authmiddleware"
)

// RouteInfo is the metadata recorded for every registered route. The route
// protection audit test walks it to prove that no /admin route is reachable
// without the administrator guard, and later admin API tasks reuse it for
// their own table-driven security tests.
type RouteInfo struct {
	// Method is the HTTP method (or "ANY" for method-less patterns).
	Method string
	// Path is the route pattern, e.g. "/admin/api/products/{id}".
	Path string
	// Handler is the Go function name serving the route (diagnostics).
	Handler string
	// Protected reports whether the administrator guard is applied.
	Protected bool
	// Role is the minimum administrator role required, empty for any role.
	Role string
	// CSRF reports whether state-changing requests to this route require a
	// synchroniser token (true for every guarded admin route).
	CSRF bool
}

// Pattern renders the route as a net/http mux pattern.
func (r RouteInfo) Pattern() string {
	if r.Method == "ANY" {
		return r.Path
	}
	return r.Method + " " + r.Path
}

// routeOption customises an admin route registration.
type routeOption func(*routeOptions)

type routeOptions struct {
	role string
}

// RequireRole demands a minimum administrator role for the route. Use it for
// destructive actions (deleting products, changing site settings).
func RequireRole(role string) routeOption {
	return func(o *routeOptions) { o.role = role }
}

// router binds handlers to a ServeMux while recording what was registered.
//
// The type exists so the admin surface cannot be registered accidentally
// without its guard: public() panics if a /admin pattern is passed to it, and
// admin()/adminOpen() are the only ways in.
type router struct {
	// site renders the customer-facing pages; it is nil until
	// registerStorefrontRoutes runs, so the catch-all falls back to the
	// plain error page.
	site    *storefront
	console *adminRenderer
	mux     *http.ServeMux
	guard   *authmiddleware.Guard
	st      *store.Store
	routes  []RouteInfo

	// authLimiter blunts brute-force attempts against the administrator
	// sign-in endpoint (the customer sign-in is limited inside shop.API).
	authLimiter *ratelimit.Limiter
	// searchLimiter blunts typeahead hammering; one bucket per IP.
	searchLimiter *ratelimit.Limiter
}

func newRouter(cfg config.Config, st *store.Store, guard *authmiddleware.Guard) *router {
	return &router{
		mux:     http.NewServeMux(),
		guard:   guard,
		st:      st,
		console: newAdminRenderer(cfg),
		authLimiter: ratelimit.New(ratelimit.Config{
			Capacity: 20, RefillInterval: time.Minute, MaxKeys: 2048,
		}),
		searchLimiter: ratelimit.New(ratelimit.Config{
			Capacity: 180, RefillInterval: time.Minute, MaxKeys: 4096,
		}),
	}
}

// limitByIP wraps a handler in a per-client token bucket. Denied requests get
// a 429 with a Retry-After header; the remaining budget is echoed back so
// clients can pace themselves.
func limitByIP(l *ratelimit.Limiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		res := l.Allow(ratelimit.ClientIP(r) + "|" + r.URL.Path)
		w.Header().Set("X-RateLimit-Limit", strconv.Itoa(res.Limit))
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(res.Remaining))
		if !res.Allowed {
			retry := int(math.Ceil(res.RetryAfter.Seconds()))
			if retry < 1 {
				retry = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(retry))
			w.Header().Set("Cache-Control", "no-store")
			slog.Warn("rate limit exceeded", "path", r.URL.Path,
				"ip", ratelimit.ClientIP(r), "retry_after_s", retry)
			if wantsJSON(r) {
				writeError(w, http.StatusTooManyRequests, "rate_limited",
					"Too many requests; please try again shortly.")
				return
			}
			renderErrorPage(w, http.StatusTooManyRequests)
			return
		}
		next(w, r)
	}
}

// Routes returns a snapshot of the registered routes in registration order.
func (rt *router) Routes() []RouteInfo {
	out := make([]RouteInfo, len(rt.routes))
	copy(out, rt.routes)
	return out
}

// Mux exposes the underlying ServeMux (used by the middleware chain tests).
func (rt *router) Mux() *http.ServeMux { return rt.mux }

// public registers a route on the public surface (storefront, health, static
// assets). Registering a /admin pattern here is a programming error.
func (rt *router) public(pattern string, h http.HandlerFunc) {
	method, path := splitPattern(pattern)
	if strings.HasPrefix(path, adminPrefix) {
		panic("web: /admin routes must use admin() or adminOpen() so the guard is applied: " + pattern)
	}
	rt.mux.HandleFunc(pattern, h)
	rt.record(method, path, h, false, "")
}

// adminOpen registers a route inside the admin surface that does not require
// a session: today only the sign-in endpoints. It is recorded with
// Protected=false so the route audit test can see the exception explicitly.
func (rt *router) adminOpen(pattern string, h http.HandlerFunc) {
	method, path := splitPattern(pattern)
	rt.mux.HandleFunc(pattern, h)
	rt.record(method, path, h, false, "")
}

// admin registers a guarded route: the administrator session (plus CSRF for
// state-changing methods) is verified before the handler runs.
func (rt *router) admin(pattern string, h http.HandlerFunc, opts ...routeOption) {
	method, path := splitPattern(pattern)
	if !strings.HasPrefix(path, adminPrefix) {
		panic("web: admin() is only for /admin routes: " + pattern)
	}
	var o routeOptions
	for _, opt := range opts {
		opt(&o)
	}
	var handler http.Handler = h
	if o.role != "" {
		handler = rt.guard.RequireRole(o.role, handler)
	} else {
		handler = rt.guard.RequireAdmin(handler)
	}
	rt.mux.Handle(pattern, handler)
	rt.record(method, path, h, true, o.role)
}

func (rt *router) record(method, path string, h any, protected bool, role string) {
	rt.routes = append(rt.routes, RouteInfo{
		Method:    method,
		Path:      path,
		Handler:   handlerName(h),
		Protected: protected,
		Role:      role,
		CSRF:      protected,
	})
}

// adminPrefix is the URL prefix of the whole administration surface.
const adminPrefix = "/admin"

// splitPattern splits a mux pattern such as "POST /admin/login" into its
// method and path. Patterns without a method yield method "ANY".
func splitPattern(pattern string) (method, path string) {
	pattern = strings.TrimSpace(pattern)
	if i := strings.IndexByte(pattern, ' '); i > 0 {
		return strings.ToUpper(pattern[:i]), pattern[i+1:]
	}
	return "ANY", pattern
}

// handlerName returns the short Go name of a handler for diagnostics.
func handlerName(h any) string {
	if h == nil {
		return "?"
	}
	fn := reflect.ValueOf(h)
	if fn.Kind() != reflect.Func {
		return "?"
	}
	name := runtime.FuncForPC(fn.Pointer()).Name()
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimPrefix(name, "nexus/internal/web.")
	return name
}
