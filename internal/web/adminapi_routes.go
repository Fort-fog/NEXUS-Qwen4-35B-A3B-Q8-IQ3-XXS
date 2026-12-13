package web

import (
	"nexus/internal/adminapi"
	"nexus/internal/auth"
)

// registerAdminAPIRoutes mounts the administration JSON API.
//
// Every route goes through rt.admin (or rt.admin with a role requirement),
// which is what guarantees the two invariants of this surface: no request
// reaches a handler without a verified administrator session, and no
// state-changing request runs without a valid synchroniser token. The
// patterns come from adminapi.API.Routes() so the handler and the route
// audit can never drift apart.
func (rt *router) registerAdminAPIRoutes(api *adminapi.API) {
	for _, route := range api.Routes() {
		pattern := route.Pattern
		handler := route.Handler
		// Destructive operations demand the superadmin role: deleting
		// products or categories, suspending a shopper and rewriting site
		// settings must not be possible from a staff account.
		if needsSuperadmin(pattern) {
			rt.admin(pattern, handler, RequireRole(auth.RoleSuperadmin))
			continue
		}
		rt.admin(pattern, handler)
	}
}

// superadminPatterns are the routes reserved for the superadmin role.
var superadminPatterns = []string{
	"DELETE /admin/api/products/{id}",
	"POST /admin/api/products/{id}/restore",
	"POST /admin/api/products/bulk",
	"DELETE /admin/api/categories/{id}",
	"POST /admin/api/customers/{id}/lock",
	"PUT /admin/api/settings",
}

// needsSuperadmin reports whether a route pattern is role-restricted.
func needsSuperadmin(pattern string) bool {
	for _, p := range superadminPatterns {
		if p == pattern {
			return true
		}
	}
	return false
}
