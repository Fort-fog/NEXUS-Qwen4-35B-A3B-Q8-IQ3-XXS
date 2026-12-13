package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nexus/internal/auth"
	"nexus/internal/config"
	"nexus/internal/web/authmiddleware"
)

// openAdminRoutes lists the only /admin endpoints that are intentionally
// reachable without a session. Anything else under /admin must be guarded, and
// this list is the single place where an exception would be declared.
var openAdminRoutes = map[string]bool{
	"GET /admin/login":  true,
	"POST /admin/login": true,
}

// TestRouteTableProtectsEveryAdminRoute walks the registered route table and
// fails if a single /admin route is reachable without the administrator
// guard. Later admin API tasks add routes here, so the audit keeps working as
// the surface grows.
func TestRouteTableProtectsEveryAdminRoute(t *testing.T) {
	env := newTestEnv(t)
	routes := env.srv.Routes()
	if len(routes) == 0 {
		t.Fatal("no routes registered")
	}

	guarded, open := 0, 0
	for _, r := range routes {
		if !strings.HasPrefix(r.Path, adminPrefix) {
			continue
		}
		if r.Protected {
			guarded++
			if !r.CSRF {
				t.Errorf("%s is guarded but does not enforce CSRF", r.Pattern())
			}
			continue
		}
		if !openAdminRoutes[r.Pattern()] {
			t.Errorf("route %s (%s) is not protected by the admin guard", r.Pattern(), r.Handler)
			continue
		}
		open++
	}

	if guarded < 4 {
		t.Errorf("guarded admin routes = %d, want at least 4 (login, dashboard, logout, password, session API)", guarded)
	}
	if open != len(openAdminRoutes) {
		t.Errorf("open admin routes = %d, want %d", open, len(openAdminRoutes))
	}
}

// TestEveryAdminRouteRefusesAnonymousRequests is the behavioural counterpart
// of the table audit: every guarded route is requested without a session and
// must refuse (401 for API clients, a redirect to sign-in for browsers).
func TestEveryAdminRouteRefusesAnonymousRequests(t *testing.T) {
	env := newTestEnv(t)

	probed := 0
	for _, r := range env.srv.Routes() {
		if !strings.HasPrefix(r.Path, adminPrefix) || !r.Protected {
			continue
		}
		probed++
		path := substituteParams(r.Path)

		// JSON/API clients get 401.
		req := httptest.NewRequest(r.method(), path, nil)
		req.Header.Set("Accept", "application/json")
		rec := env.serve(req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s anonymous (json) status = %d, want 401", r.Pattern(), rec.Code)
		}

		// Browsers get redirected to the sign-in page, never served content.
		req = httptest.NewRequest(r.method(), path, nil)
		rec = env.serve(req)
		if rec.Code == http.StatusOK || rec.Code == http.StatusCreated {
			t.Errorf("%s anonymous (browser) served content with %d", r.Pattern(), rec.Code)
		}
		if rec.Code != http.StatusSeeOther && rec.Code != http.StatusUnauthorized {
			t.Errorf("%s anonymous (browser) status = %d, want 303 or 401", r.Pattern(), rec.Code)
		}
	}
	if probed == 0 {
		t.Fatal("no guarded admin routes were probed")
	}
}

// TestGuardedRouteRequiresSessionEvenWithCSRFToken makes sure a forged or
// stale token cannot substitute for a session.
func TestGuardedRouteRequiresSessionEvenWithCSRFToken(t *testing.T) {
	env := newTestEnv(t)
	req := httptest.NewRequest(http.MethodPost, "/admin/logout", strings.NewReader("csrf_token=deadbeef"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := env.serve(req)
	if rec.Code == http.StatusOK || rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "/admin" {
		t.Errorf("state change without a session returned %d", rec.Code)
	}
	if rec.Code != http.StatusSeeOther {
		t.Errorf("status = %d, want 303 to the sign-in page", rec.Code)
	}
}

// TestPublicRoutesCannotClaimAdminPaths documents the structural guarantee:
// registering a /admin pattern as a public route is a programming error.
func TestPublicRoutesCannotClaimAdminPaths(t *testing.T) {
	defer func() {
		if rec := recover(); rec == nil {
			t.Error("expected public() to reject a /admin pattern")
		}
	}()
	st := testStore(t)
	rt := newRouter(config.Config{}, st, authmiddleware.NewGuard(auth.New(st, auth.Options{})))
	rt.public("GET /admin/sneaky", func(w http.ResponseWriter, r *http.Request) {})
}

// TestAdminRoutesCannotEscapeTheAdminPrefix is the mirror image check.
func TestAdminRoutesCannotEscapeTheAdminPrefix(t *testing.T) {
	defer func() {
		if rec := recover(); rec == nil {
			t.Error("expected admin() to reject a non-/admin pattern")
		}
	}()
	st := testStore(t)
	rt := newRouter(config.Config{}, st, authmiddleware.NewGuard(auth.New(st, auth.Options{})))
	rt.admin("GET /storefront", func(w http.ResponseWriter, r *http.Request) {})
}

// method returns the HTTP method for a probe request.
func (r RouteInfo) method() string {
	if r.Method == "" || r.Method == "ANY" {
		return http.MethodGet
	}
	return r.Method
}

// substituteParams replaces path parameters such as {id} with a placeholder
// value so recorded patterns can be probed as they will look in production.
func substituteParams(path string) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") {
			parts[i] = "1"
		}
	}
	return strings.Join(parts, "/")
}
