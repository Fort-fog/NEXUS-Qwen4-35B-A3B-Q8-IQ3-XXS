// Package authmiddleware holds the HTTP-layer administrator guards: session
// resolution and expiry checks, CSRF verification, role checks, session
// cookie helpers and the background purger for expired sessions.
//
// The guards are pure middleware: they never write to the database except to
// delete sessions that have expired, been revoked or belonged to a deleted
// account, and they never trust client input other than the session cookie.
package authmiddleware

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"nexus/internal/auth"
	"nexus/internal/store"
)

// Guard authenticates administrator requests.
type Guard struct {
	svc *auth.Service
}

// NewGuard builds a Guard for a service.
func NewGuard(svc *auth.Service) *Guard { return &Guard{svc: svc} }

// Service exposes the underlying authentication service (handlers need it to
// log in, log out and change passwords).
func (g *Guard) Service() *auth.Service { return g.svc }

// RequireAdmin wraps a handler so it only runs for a valid, unexpired
// administrator session. State-changing methods must also carry a matching
// CSRF token, and a minimum role can be required.
func (g *Guard) RequireAdmin(next http.Handler) http.Handler {
	return g.protect(next, "")
}

// RequireRole wraps a handler and additionally demands at least minRole
// (auth.RoleAdmin or auth.RoleSuperadmin). Use it for destructive actions
// such as deleting products or changing site settings.
func (g *Guard) RequireRole(minRole string, next http.Handler) http.Handler {
	return g.protect(next, minRole)
}

func (g *Guard) protect(next http.Handler, minRole string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessionID := SessionCookieValue(r, g.svc.CookieName())
		if sessionID == "" {
			g.denyUnauthenticated(w, r)
			return
		}

		principal, err := g.svc.Authenticate(r.Context(), sessionID)
		switch {
		case errors.Is(err, auth.ErrNoSession), errors.Is(err, auth.ErrSessionExpired):
			// Revoked or expired: drop the stale cookie and ask to sign in.
			ClearSessionCookie(w, g.svc.CookieName(), g.svc.SecureCookies())
			g.denyUnauthenticated(w, r)
			return
		case errors.Is(err, auth.ErrNotAdminSession):
			// A cart or customer session must never reach the admin surface.
			ClearSessionCookie(w, g.svc.CookieName(), g.svc.SecureCookies())
			slog.Warn("non-admin session on admin route",
				"path", r.URL.Path, "remote", r.RemoteAddr)
			g.deny(w, r, http.StatusForbidden, "forbidden",
				"This sign-in is not an administrator session.",
				"Administrator access required")
			return
		case err != nil:
			slog.Error("authenticate admin session", "path", r.URL.Path, "err", err)
			g.deny(w, r, http.StatusInternalServerError, "internal_error",
				"We could not verify your session. Please try again.",
				"Session check failed")
			return
		}

		if !auth.CanAct(principal, minRole) {
			slog.Warn("admin role refused",
				"admin", principal.Admin.Email, "role", principal.Admin.Role,
				"required", minRole, "path", r.URL.Path)
			g.deny(w, r, http.StatusForbidden, "forbidden_role",
				"Your administrator role is not allowed to perform this action.",
				"Not enough permissions")
			return
		}

		if !safeMethod(r.Method) {
			if !auth.VerifyCSRF(principal.Session, csrfTokenFromRequest(r)) {
				slog.Warn("csrf token rejected",
					"admin", principal.Admin.Email, "path", r.URL.Path, "remote", r.RemoteAddr)
				g.deny(w, r, http.StatusForbidden, "csrf_failed",
					"This form could not be verified because your sign-in expired or the "+
						"security token is stale. Return to the dashboard and try again.",
					"Security check failed")
				return
			}
		}

		next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
	})
}

// denyUnauthenticated answers a request without a usable administrator
// session: JSON clients get 401, browsers are redirected to the sign-in page
// with the original destination preserved.
func (g *Guard) denyUnauthenticated(w http.ResponseWriter, r *http.Request) {
	if wantsJSON(r) {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "Sign in to continue.")
		return
	}
	http.Redirect(w, r, "/admin/login?next="+safeNext(r), http.StatusSeeOther)
}

// deny writes either the JSON envelope or the friendly HTML page.
func (g *Guard) deny(w http.ResponseWriter, r *http.Request, status int, code, message, title string) {
	if wantsJSON(r) {
		writeError(w, status, code, message)
		return
	}
	renderDeniedPage(w, status, title, message)
}

// safeNext builds the ?next= value: only same-origin absolute paths are
// accepted, which prevents an open redirect after sign-in.
func safeNext(r *http.Request) string {
	next := r.URL.RequestURI()
	if next == "" || !sameOriginPath(next) {
		return "%2Fadmin"
	}
	return escapeQuery(next)
}

func sameOriginPath(uri string) bool {
	if len(uri) == 0 || uri[0] != '/' {
		return false
	}
	// Protocol-relative URLs ("//host/path") and backslash tricks are rejected.
	if len(uri) > 1 && (uri[1] == '/' || uri[1] == '\\') {
		return false
	}
	return true
}

func escapeQuery(s string) string {
	const hex = "0123456789ABCDEF"
	var b []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' || c == '/' {
			b = append(b, c)
			continue
		}
		b = append(b, '%', hex[c>>4], hex[c&0x0f])
	}
	return string(b)
}

// ---------------------------------------------------------------------------
// Request context
// ---------------------------------------------------------------------------

type ctxKey int

const ctxKeyPrincipal ctxKey = iota

func withPrincipal(ctx context.Context, p *auth.Principal) context.Context {
	return context.WithValue(ctx, ctxKeyPrincipal, p)
}

// PrincipalFromContext returns the authenticated administrator and session.
func PrincipalFromContext(ctx context.Context) (*auth.Principal, bool) {
	p, ok := ctx.Value(ctxKeyPrincipal).(*auth.Principal)
	return p, ok && p != nil
}

// AdminFromContext returns the authenticated administrator.
func AdminFromContext(ctx context.Context) (*store.Admin, bool) {
	p, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, false
	}
	return p.Admin, p.Admin != nil
}

// SessionFromContext returns the session row backing the request.
func SessionFromContext(ctx context.Context) (*store.Session, bool) {
	p, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, false
	}
	return p.Session, p.Session != nil
}

// CSRFTokenFromContext returns the synchroniser token for the request; pages
// embed it in forms and JSON clients send it as X-CSRF-Token.
func CSRFTokenFromContext(ctx context.Context) string {
	p, _ := PrincipalFromContext(ctx)
	return p.CSRFToken()
}
