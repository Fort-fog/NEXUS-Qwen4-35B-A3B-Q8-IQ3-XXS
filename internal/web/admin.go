package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"nexus/internal/auth"
	"nexus/internal/store"
	"nexus/internal/web/authmiddleware"
)

// adminTemplates renders the administrator sign-in page and console.
//
//go:embed templates
var adminTemplateFS embed.FS

// The console renderer also owns the sign-in page: it is the only admin view
// that has no session, so it lives in its own template set with its own
// split-screen layout.
var loginTmpl = template.Must(template.New("adminlogin").Funcs(adminFuncs()).
	ParseFS(adminTemplateFS, "templates/admin/login.html"))

// renderLoginView writes the sign-in page.
func renderLoginView(w http.ResponseWriter, status int, v loginView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := loginTmpl.ExecuteTemplate(w, "admin/login", v); err != nil {
		slog.Error("render admin login", "err", err)
	}
}

// maxCredentialBody bounds credential request bodies (forms and JSON).
const maxCredentialBody = 1 << 20 // 1 MiB

// registerAdminRoutes wires the administrator surface. Every route under
// /admin goes through admin() (session + CSRF guard) except the sign-in
// endpoints, which are registered with adminOpen() and therefore visible in
// the route audit as the only deliberate exceptions.
func (rt *router) registerAdminRoutes(svc *auth.Service) {
	// Public: the sign-in endpoints. Nothing else in /admin is reachable
	// without a valid administrator session.
	rt.adminOpen("GET /admin/login", rt.handleAdminLogin)
	rt.adminOpen("POST /admin/login", limitByIP(rt.authLimiter, rt.handleAdminLoginSubmit))

	// Guarded console. Reading is open to every administrator; the destructive
	// endpoints additionally require the superadmin role.
	superadmin := auth.RoleSuperadmin
	rt.admin("GET /admin", rt.handleAdminConsole)
	rt.admin("POST /admin/logout", rt.handleAdminLogout)
	rt.admin("GET /admin/artwork", rt.handleAdminArtwork)

	rt.admin("GET /admin/products", rt.handleAdminProducts)
	rt.admin("POST /admin/products", rt.handleAdminProductCreate)
	rt.admin("POST /admin/products/bulk", rt.handleAdminProductBulk)
	rt.admin("GET /admin/products/new", rt.handleAdminProductNew)
	rt.admin("GET /admin/products/{id}/edit", rt.handleAdminProductEdit)
	rt.admin("POST /admin/products/{id}", rt.handleAdminProductUpdate)
	rt.admin("POST /admin/products/{id}/publish", rt.handleAdminProductPublish)
	rt.admin("POST /admin/products/{id}/delete", rt.handleAdminProductDelete,
		RequireRole(superadmin))

	rt.admin("GET /admin/categories", rt.handleAdminCategories)
	rt.admin("POST /admin/categories", rt.handleAdminCategoryCreate)
	rt.admin("POST /admin/categories/{id}", rt.handleAdminCategoryUpdate)
	rt.admin("POST /admin/categories/{id}/delete", rt.handleAdminCategoryDelete,
		RequireRole(superadmin))

	rt.admin("GET /admin/inventory", rt.handleAdminInventory)
	rt.admin("POST /admin/inventory/adjust", rt.handleAdminInventoryAdjust)

	rt.admin("GET /admin/orders", rt.handleAdminOrders)
	rt.admin("GET /admin/orders/{id}", rt.handleAdminOrder)
	rt.admin("POST /admin/orders/{id}/status", rt.handleAdminOrderStatus)
	rt.admin("POST /admin/orders/{id}/note", rt.handleAdminOrderNote)

	rt.admin("GET /admin/customers", rt.handleAdminCustomers)
	rt.admin("POST /admin/customers", rt.handleAdminCustomerCreate)
	rt.admin("GET /admin/customers/new", rt.handleAdminCustomerNew)
	rt.admin("GET /admin/customers/{id}", rt.handleAdminCustomer)
	rt.admin("GET /admin/customers/{id}/edit", rt.handleAdminCustomerEdit)
	rt.admin("POST /admin/customers/{id}", rt.handleAdminCustomerUpdate)
	rt.admin("POST /admin/customers/{id}/lock", rt.handleAdminCustomerLock)

	rt.admin("GET /admin/settings", rt.handleAdminSettings)
	rt.admin("POST /admin/settings", rt.handleAdminSettingsSave)

	rt.admin("GET /admin/account", rt.handleAdminAccount)
	rt.admin("POST /admin/account/password", rt.handleAdminPassword)
	rt.admin("GET /admin/api/session", rt.handleAdminSession)
}

// ---------------------------------------------------------------------------
// Views
// ---------------------------------------------------------------------------

type loginView struct {
	Error          string
	ErrorTitle     string
	LockoutUntil   string
	SubmittedEmail string
	Next           string
	Changed        bool
	Version        string
	StoreName      string
	SessionHours   int
	LockoutMinutes int
}

// renderLogin writes the sign-in page.
func (rt *router) renderLogin(w http.ResponseWriter, status int, v loginView) {
	if v.StoreName == "" {
		v.StoreName = rt.storeName()
	}
	if v.SessionHours == 0 {
		v.SessionHours = int(rt.guard.Service().SessionTTL().Hours())
	}
	if v.LockoutMinutes == 0 {
		v.LockoutMinutes = int(rt.guard.Service().LockoutWindow().Minutes())
	}
	if v.SessionHours <= 0 {
		v.SessionHours = 12
	}
	if v.LockoutMinutes <= 0 {
		v.LockoutMinutes = 15
	}
	if v.Version == "" {
		v.Version = assetVersion
	}
	renderLoginView(w, status, v)
}

// storeName reads the configured store name from settings, falling back to
// the compiled default.
func (rt *router) storeName() string {
	if rt.st == nil {
		return ""
	}
	if v, err := rt.st.GetSetting(context.Background(), store.SettingSiteName); err == nil {
		return v
	}
	return ""
}

func formatAdminTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.UTC().Format("02 Jan 2006 15:04 UTC")
}

// ---------------------------------------------------------------------------
// Sign in
// ---------------------------------------------------------------------------

func (rt *router) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	v := loginView{Next: safeNextPath(r.URL.Query().Get("next")), Changed: r.URL.Query().Get("changed") == "1"}

	// Already signed in? Go straight to the console instead of showing the
	// form again.
	if p, err := rt.guard.Service().Authenticate(r.Context(),
		authmiddleware.SessionCookieValue(r, rt.guard.Service().CookieName())); err == nil {
		_ = p
		http.Redirect(w, r, v.Next, http.StatusSeeOther)
		return
	}
	rt.renderLogin(w, http.StatusOK, v)
}

func (rt *router) handleAdminLoginSubmit(w http.ResponseWriter, r *http.Request) {
	var email, password string
	jsonClient := wantsJSON(r)

	r.Body = http.MaxBytesReader(w, r.Body, maxCredentialBody)
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		var body struct {
			Email    string `json:"email"`
			Password string `json:"password"`
			Next     string `json:"next"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			rt.respondLoginError(w, r, jsonClient, http.StatusBadRequest, "invalid_request",
				"The request body could not be read.")
			return
		}
		email, password = body.Email, body.Password
	} else {
		if err := r.ParseForm(); err != nil {
			rt.respondLoginError(w, r, jsonClient, http.StatusBadRequest, "invalid_request",
				"The form could not be read.")
			return
		}
		email = r.FormValue("email")
		password = r.FormValue("password")
	}

	if strings.TrimSpace(email) == "" || password == "" {
		rt.respondLoginError(w, r, jsonClient, http.StatusBadRequest, "invalid_request",
			"Email and password are both required.")
		return
	}

	// A session presented with the credentials is dropped first: that is the
	// session-fixation guard (a new session id is minted on every login).
	if old := authmiddleware.SessionCookieValue(r, rt.guard.Service().CookieName()); old != "" {
		if err := rt.guard.Service().Logout(r.Context(), old); err != nil {
			slog.Warn("drop pre-login session", "err", err)
		}
	}

	res, err := rt.guard.Service().Login(r.Context(), email, password,
		clientIP(r), r.UserAgent())
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrInvalidCredentials), errors.Is(err, auth.ErrAccountLocked):
			// One message for every failure mode: no account enumeration, no
			// lockout disclosure.
			rt.respondLoginError(w, r, jsonClient, http.StatusUnauthorized, "invalid_credentials",
				"Invalid email or password.")
		default:
			slog.Error("admin login failed", "err", err)
			rt.respondLoginError(w, r, jsonClient, http.StatusInternalServerError, "internal_error",
				"We could not process the sign-in. Please try again.")
		}
		return
	}

	authmiddleware.SetSessionCookie(w, rt.guard.Service().CookieName(), res.Session.ID,
		rt.guard.Service().SessionTTL(), rt.guard.Service().SecureCookies())

	next := safeNextPath(r.FormValue("next"))
	if jsonClient {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"redirect": next,
			"admin": map[string]any{
				"email": res.Admin.Email,
				"name":  res.Admin.Name,
				"role":  res.Admin.Role,
			},
		})
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (rt *router) respondLoginError(w http.ResponseWriter, r *http.Request, jsonClient bool,
	status int, code, message string) {
	if jsonClient {
		writeError(w, status, code, message)
		return
	}
	// The submitted email is deliberately not echoed back: identical answers
	// for "wrong password" and "unknown account" keep the endpoint free of
	// any account-existence signal (and avoid reflecting user input).
	rt.renderLogin(w, status, loginView{Error: message})
}

// ---------------------------------------------------------------------------
// Console
// ---------------------------------------------------------------------------

// handleAdminLogout destroys the session server-side.
func (rt *router) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	sess, _ := authmiddleware.SessionFromContext(r.Context())
	id := ""
	if sess != nil {
		id = sess.ID
	}
	if err := rt.guard.Service().Logout(r.Context(), id); err != nil {
		slog.Error("admin logout", "err", err)
	}
	authmiddleware.ClearSessionCookie(w, rt.guard.Service().CookieName(), rt.guard.Service().SecureCookies())
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "redirect": "/admin/login"})
		return
	}
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

// ---------------------------------------------------------------------------
// Password change
// ---------------------------------------------------------------------------

func (rt *router) handleAdminPassword(w http.ResponseWriter, r *http.Request) {
	admin, ok := authmiddleware.AdminFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "Sign in to continue.")
		return
	}
	jsonClient := wantsJSON(r)

	r.Body = http.MaxBytesReader(w, r.Body, maxCredentialBody)
	var current, next, confirm string
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		var body struct {
			CurrentPassword string `json:"current_password"`
			NewPassword     string `json:"new_password"`
			ConfirmPassword string `json:"confirm_password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			rt.respondPasswordError(w, r, admin, jsonClient, http.StatusBadRequest,
				"invalid_request", "The request body could not be read.")
			return
		}
		current, next, confirm = body.CurrentPassword, body.NewPassword, body.ConfirmPassword
	} else {
		if err := r.ParseForm(); err != nil {
			rt.respondPasswordError(w, r, admin, jsonClient, http.StatusBadRequest,
				"invalid_request", "The form could not be read.")
			return
		}
		current = r.FormValue("current_password")
		next = r.FormValue("new_password")
		confirm = r.FormValue("confirm_password")
	}

	if current == "" || next == "" {
		rt.respondPasswordError(w, r, admin, jsonClient, http.StatusBadRequest,
			"invalid_request", "The current and new password are both required.")
		return
	}
	if confirm != "" && confirm != next {
		rt.respondPasswordError(w, r, admin, jsonClient, http.StatusBadRequest,
			"password_mismatch", "The new password and its confirmation do not match.")
		return
	}

	err := rt.guard.Service().ChangePassword(r.Context(), admin.ID,
		sessionIDOf(r), current, next)
	switch {
	case err == nil:
		if jsonClient {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		http.Redirect(w, r, "/admin?changed=1", http.StatusSeeOther)
	case errors.Is(err, auth.ErrInvalidCredentials):
		rt.respondPasswordError(w, r, admin, jsonClient, http.StatusUnauthorized,
			"invalid_credentials", "The current password is incorrect.")
	case errors.Is(err, auth.ErrWeakPassword), errors.Is(err, auth.ErrPasswordUnchanged):
		rt.respondPasswordError(w, r, admin, jsonClient, http.StatusBadRequest,
			"weak_password", strings.TrimPrefix(err.Error(), "auth: password does not meet the policy: "))
	default:
		slog.Error("change admin password", "err", err)
		rt.respondPasswordError(w, r, admin, jsonClient, http.StatusInternalServerError,
			"internal_error", "The password could not be changed. Please try again.")
	}
}

// respondPasswordError answers a failed password change. The status code
// carries the outcome (401 for a wrong current password, 400 for a rejected
// new one) and HTML clients get the account page re-rendered with the message,
// so the form is not lost; JSON clients get a structured error instead.
func (rt *router) respondPasswordError(w http.ResponseWriter, r *http.Request, admin *store.Admin,
	jsonClient bool, status int, _, message string) {
	if jsonClient {
		writeError(w, status, "password_rejected", message)
		return
	}
	page := accountPage{
		adminBase: rt.adminContext(r, "Account", "account",
			adminCrumb{Label: "Dashboard", Href: "/admin"},
			adminCrumb{Label: "Account"}),
		PasswordError: message,
	}
	if admin != nil {
		page.Admin = admin
	}
	if activity, err := rt.st.ListAuditForActor(r.Context(), page.Admin.Email, 15); err == nil {
		page.Activity = activity
	}
	if page.Activity == nil {
		page.Activity = []store.AuditEntry{}
	}
	if n, err := rt.activeSessions(r.Context(), page.Admin.ID); err == nil {
		page.Sessions = n
	}
	rt.console.render(w, status, "account", page)
}

// ---------------------------------------------------------------------------
// Session API
// ---------------------------------------------------------------------------

func (rt *router) handleAdminSession(w http.ResponseWriter, r *http.Request) {
	admin, ok := authmiddleware.AdminFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "Sign in to continue.")
		return
	}
	sess, _ := authmiddleware.SessionFromContext(r.Context())
	out := map[string]any{
		"admin": map[string]any{
			"id":         admin.ID,
			"email":      admin.Email,
			"name":       admin.Name,
			"role":       admin.Role,
			"last_login": admin.LastLoginAt,
		},
		"csrf_token": authmiddleware.CSRFTokenFromContext(r.Context()),
	}
	if sess != nil {
		out["session"] = map[string]any{
			"created_at": sess.CreatedAt,
			"expires_at": sess.ExpiresAt,
			"ip":         sess.IP,
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// sessionIDOf returns the session id backing the request ("" outside a guard).
func sessionIDOf(r *http.Request) string {
	if sess, ok := authmiddleware.SessionFromContext(r.Context()); ok {
		return sess.ID
	}
	return ""
}

// safeNextPath validates a post-login redirect target: only same-origin
// absolute paths are allowed, which blocks open redirects.
func safeNextPath(next string) string {
	next = strings.TrimSpace(next)
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.HasPrefix(next, `/\\`) {
		return "/admin"
	}
	return next
}

// clientIP extracts the peer address without the port for audit records.
// Forwarded headers are deliberately ignored: the audit trail should record
// the address we actually accepted the connection from.
func clientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// currencyOf reads the store currency setting, falling back to USD.
func currencyOf(ctx context.Context, st *store.Store) string {
	if v, err := st.GetSetting(ctx, store.SettingCurrency); err == nil && v != "" {
		return strings.ToUpper(v)
	}
	return "USD"
}

// formatMoney renders integer cents as a currency string (no floats in storage,
// but presentation is allowed to format).
func formatMoney(cents int64, currency string) string {
	neg := cents < 0
	v := cents
	if neg {
		v = -v
	}
	whole := v / 100
	frac := v % 100
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	b.WriteString(symbolFor(currency))
	digits := []byte(fmt.Sprintf("%d", whole))
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(d)
	}
	fmt.Fprintf(&b, ".%02d", frac)
	return b.String()
}

func symbolFor(currency string) string {
	switch strings.ToUpper(currency) {
	case "EUR":
		return "€"
	case "GBP":
		return "£"
	case "JPY":
		return "¥"
	default:
		return "$"
	}
}

// drainBody is used by tests and handlers that must read but discard a body.
func drainBody(r *http.Request) {
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, maxCredentialBody))
}
