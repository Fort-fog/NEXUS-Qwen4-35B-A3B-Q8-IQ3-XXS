package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"nexus/internal/auth"
	"nexus/internal/store"
	"nexus/internal/web/authmiddleware"
)

const testEmail = "admin@nexus.dev"

// ---------------------------------------------------------------------------
// Sign-in page and login flow
// ---------------------------------------------------------------------------

func TestLoginPageRendersForAnonymous(t *testing.T) {
	env := newTestEnv(t)
	rec := env.get("/admin/login")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"NEXUS", `name="email"`, `name="password"`, `action="/admin/login"`} {
		if !strings.Contains(body, want) {
			t.Errorf("login page missing %q", want)
		}
	}
}

func TestLoginSuccessSetsCookieAndSession(t *testing.T) {
	env := newTestEnv(t)
	admin := env.addAdmin(t, testEmail, testAdminPassword, auth.RoleSuperadmin)

	rec := env.login(t, testEmail, testAdminPassword)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want %d (body: %.200s)", rec.Code, http.StatusSeeOther, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/admin" {
		t.Errorf("Location = %q, want /admin", loc)
	}

	cookie := sessionCookie(t, rec)
	if !cookie.HttpOnly {
		t.Error("session cookie is not HttpOnly")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite = %v, want Lax", cookie.SameSite)
	}
	if cookie.Path != "/admin" {
		t.Errorf("Path = %q, want /admin", cookie.Path)
	}
	if cookie.MaxAge <= 0 {
		t.Errorf("MaxAge = %d, want a positive lifetime", cookie.MaxAge)
	}

	// The session really exists server-side, bound to the admin, with a fresh
	// CSRF token.
	sess, err := env.st.GetSession(context.Background(), cookie.Value)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if sess.Kind != store.SessionKindAdmin || sess.AdminID == nil || *sess.AdminID != admin.ID {
		t.Errorf("session = kind %q admin %v, want admin session for %d", sess.Kind, sess.AdminID, admin.ID)
	}
	if len(sess.CSRFToken) != 64 {
		t.Errorf("csrf token length = %d, want 64 hex chars", len(sess.CSRFToken))
	}

	// last_login_at recorded, failure counter cleared.
	fresh, err := env.st.GetAdmin(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("GetAdmin: %v", err)
	}
	if fresh.LastLoginAt == nil {
		t.Error("last_login_at not recorded")
	}
	if fresh.FailedAttempts != 0 {
		t.Errorf("failed_attempts = %d, want 0", fresh.FailedAttempts)
	}

	// Audit trail.
	assertAuditAction(t, env, testEmail, auth.ActionLoginSuccess)

	// The dashboard is reachable with the new cookie and carries the token.
	dash := env.serve(withCookie(t, httptest.NewRequest(http.MethodGet, "/admin", nil), cookie))
	if dash.Code != http.StatusOK {
		t.Fatalf("dashboard status = %d, want 200", dash.Code)
	}
	if !strings.Contains(dash.Body.String(), sess.CSRFToken) {
		t.Error("dashboard does not expose the session CSRF token")
	}
	if !strings.Contains(dash.Body.String(), testEmail) {
		t.Error("dashboard does not show the signed-in administrator")
	}
}

func TestLoginAcceptsJSONAndReturnsRedirectTarget(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)

	body := `{"email":"` + testEmail + `","password":"` + testAdminPassword + `","next":"/admin"}`
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := env.serve(req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	var out struct {
		OK       bool           `json:"ok"`
		Redirect string         `json:"redirect"`
		Admin    map[string]any `json:"admin"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.OK || out.Redirect != "/admin" {
		t.Errorf("body = %+v, want ok with redirect /admin", out)
	}
	if out.Admin["email"] != testEmail {
		t.Errorf("admin email = %v", out.Admin["email"])
	}
	sessionCookie(t, rec)
}

func TestLoginOpenRedirectBlocked(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)

	form := url.Values{"email": {testEmail}, "password": {testAdminPassword}, "next": {"//evil.example.com"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := env.serve(req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/admin" {
		t.Errorf("Location = %q, want /admin (open redirect blocked)", loc)
	}
}

func TestLoginWrongPasswordReturns401WithoutLeaking(t *testing.T) {
	env := newTestEnv(t)
	admin := env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)

	wrong := env.login(t, testEmail, "definitely-not-the-password")
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", wrong.Code)
	}
	unknown := env.login(t, "nobody@nexus.dev", "definitely-not-the-password")
	if unknown.Code != http.StatusUnauthorized {
		t.Fatalf("unknown account status = %d, want 401", unknown.Code)
	}

	// Both answers are byte-identical: no account enumeration.
	if wrong.Body.String() != unknown.Body.String() {
		t.Error("responses differ between wrong password and unknown account")
	}
	body := wrong.Body.String()
	if !strings.Contains(body, "Invalid email or password.") {
		t.Errorf("generic message missing: %.200s", body)
	}
	for _, leak := range []string{admin.PasswordHash, "$2", testEmail, "not found", "locked"} {
		if strings.Contains(body, leak) {
			t.Errorf("response leaks %q", leak)
		}
	}

	// JSON clients get the same generic envelope in both cases.
	jsonWrong := env.loginJSON(t, testEmail, "nope")
	jsonUnknown := env.loginJSON(t, "nobody@nexus.dev", "nope")
	if jsonWrong.Code != http.StatusUnauthorized || jsonUnknown.Code != http.StatusUnauthorized {
		t.Fatalf("json statuses = %d/%d, want 401/401", jsonWrong.Code, jsonUnknown.Code)
	}
	if jsonWrong.Body.String() != jsonUnknown.Body.String() {
		t.Error("json responses differ between wrong password and unknown account")
	}

	// Both failures are audited, and the known account got one failed attempt.
	assertAuditAction(t, env, testEmail, auth.ActionLoginFailed)
	fresh, err := env.st.GetAdmin(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("GetAdmin: %v", err)
	}
	// One failure from the form attempt above plus the JSON attempt.
	if fresh.FailedAttempts != 2 {
		t.Errorf("failed_attempts = %d, want 2", fresh.FailedAttempts)
	}
}

func TestLoginRequiresBothFields(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)

	rec := env.login(t, "", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "required") {
		t.Error("missing-field message not shown")
	}
}

func TestLoginRotatesCSRFTokenPerSession(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)

	first := sessionCookie(t, env.login(t, testEmail, testAdminPassword))
	second := sessionCookie(t, env.login(t, testEmail, testAdminPassword))
	if first.Value == second.Value {
		t.Fatal("login reused the same session id")
	}
	t1 := env.csrfToken(t, first)
	t2 := env.csrfToken(t, second)
	if t1 == t2 {
		t.Error("CSRF token was not rotated on login")
	}
}

// ---------------------------------------------------------------------------
// Lockout policy
// ---------------------------------------------------------------------------

func TestAccountLockedAfterFiveFailures(t *testing.T) {
	env := newTestEnv(t)
	admin := env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)

	for i := 1; i <= auth.DefaultMaxFailedAttempts; i++ {
		rec := env.login(t, testEmail, "wrong-password")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status = %d, want 401", i, rec.Code)
		}
	}

	fresh, err := env.st.GetAdmin(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("GetAdmin: %v", err)
	}
	if fresh.FailedAttempts != auth.DefaultMaxFailedAttempts {
		t.Errorf("failed_attempts = %d, want %d", fresh.FailedAttempts, auth.DefaultMaxFailedAttempts)
	}
	if fresh.LockedUntil == nil {
		t.Fatal("locked_until not set after the threshold")
	}
	until := fresh.LockedUntil.Sub(env.clock.Now())
	if until < 14*time.Minute || until > 16*time.Minute {
		t.Errorf("lock window = %s, want ~15m", fresh.LockedUntil.Sub(env.clock.Now()))
	}
	assertAuditAction(t, env, testEmail, auth.ActionLoginLocked)

	// The correct password is refused while locked.
	if rec := env.login(t, testEmail, testAdminPassword); rec.Code != http.StatusUnauthorized {
		t.Errorf("locked login status = %d, want 401", rec.Code)
	}
	for _, s := range env.sessions(t) {
		if s.Kind == store.SessionKindAdmin {
			t.Fatal("locked account obtained a session")
		}
	}
}

func TestLockExpiresAndLetsTheAdminBackIn(t *testing.T) {
	env := newTestEnv(t)
	admin := env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)

	for i := 0; i < auth.DefaultMaxFailedAttempts; i++ {
		env.login(t, testEmail, "wrong-password")
	}
	if rec := env.login(t, testEmail, testAdminPassword); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status while locked = %d, want 401", rec.Code)
	}

	// Move past the lockout window without sleeping.
	env.clock.Advance(auth.DefaultLockoutWindow + time.Minute)
	rec := env.login(t, testEmail, testAdminPassword)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status after lock expiry = %d, want 303 (body: %.200s)", rec.Code, rec.Body.String())
	}
	sessionCookie(t, rec)

	fresh, err := env.st.GetAdmin(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("GetAdmin: %v", err)
	}
	if fresh.FailedAttempts != 0 || fresh.LockedUntil != nil {
		t.Errorf("counter/lock not cleared: attempts=%d locked=%v", fresh.FailedAttempts, fresh.LockedUntil)
	}
}

// ---------------------------------------------------------------------------
// Guard behaviour: session, CSRF, roles
// ---------------------------------------------------------------------------

func TestDashboardRejectsAnonymousRequests(t *testing.T) {
	env := newTestEnv(t)
	rec := env.get("/admin")

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/admin/login") {
		t.Errorf("Location = %q, want the sign-in page", loc)
	}
	if !strings.Contains(loc, "next=") {
		t.Errorf("Location = %q, should preserve the original destination", loc)
	}
}

func TestAdminAPIRejectsAnonymousWithJSON(t *testing.T) {
	env := newTestEnv(t)
	req := httptest.NewRequest(http.MethodGet, "/admin/api/session", nil)
	req.Header.Set("Accept", "application/json")
	rec := env.serve(req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	var body errorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Error.Code != "unauthenticated" {
		t.Errorf("code = %q, want unauthenticated", body.Error.Code)
	}
}

func TestCSRFTokenMissingOrMismatchedIsRejected(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)
	cookie, token := env.loginAndCookie(t, testEmail)

	cases := []struct {
		name    string
		mutate  func(req *http.Request, token string)
		wantLen int
	}{
		{"missing header", func(req *http.Request, _ string) {}, 0},
		{"mismatched header", func(req *http.Request, _ string) {
			req.Header.Set("X-CSRF-Token", strings.Repeat("0", len(token)))
		}, 0},
		{"missing form field", func(_ *http.Request, _ string) {}, 0},
		{"mismatched form field", func(req *http.Request, token string) {
			form := url.Values{"csrf_token": {strings.Repeat("f", len(token))}, "current_password": {"x"}, "new_password": {"y"}}
			req.PostForm = form
		}, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/admin/account/password",
				strings.NewReader(url.Values{"current_password": {"x"}, "new_password": {"y"}}.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.AddCookie(cookie)
			if tc.name == "missing form field" || tc.name == "mismatched form field" {
				// The form cases carry no header at all; the mismatch case sets
				// a wrong field instead of a wrong header.
				req.ParseForm()
			} else {
				tc.mutate(req, token)
			}
			rec := env.serve(req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 (body: %.200s)", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "Security check failed") {
				t.Errorf("friendly page missing: %.200s", rec.Body.String())
			}
		})
	}

	// API clients get JSON instead of HTML.
	req := httptest.NewRequest(http.MethodPost, "/admin/account/password",
		strings.NewReader(`{"current_password":"x","new_password":"y"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec := env.serve(req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("json status = %d, want 403", rec.Code)
	}
	var body errorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Error.Code != "csrf_failed" {
		t.Errorf("code = %q, want csrf_failed", body.Error.Code)
	}
}

func TestCSRFTokenFromHeaderIsAccepted(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)
	cookie, token := env.loginAndCookie(t, testEmail)

	body := `{"current_password":"` + testAdminPassword + `","new_password":"BrandNewPassphrase!9"}`
	req := httptest.NewRequest(http.MethodPost, "/admin/account/password", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", token)
	req.AddCookie(cookie)
	rec := env.serve(req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
}

func TestLogoutRevokesSessionServerSide(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)
	cookie, token := env.loginAndCookie(t, testEmail)

	form := url.Values{"csrf_token": {token}}
	req := httptest.NewRequest(http.MethodPost, "/admin/logout", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec := env.serve(req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/admin/login" {
		t.Errorf("Location = %q, want /admin/login", loc)
	}
	var cleared *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultCookieName {
			cleared = c
		}
	}
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Errorf("session cookie was not cleared: %+v", cleared)
	}

	// The row is gone: the cookie no longer works.
	if _, err := env.st.GetSession(context.Background(), cookie.Value); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("session lookup err = %v, want ErrNotFound", err)
	}
	after := env.serve(withCookie(t, httptest.NewRequest(http.MethodGet, "/admin", nil), cookie))
	if after.Code == http.StatusOK {
		t.Error("revoked session still reaches the dashboard")
	}
	assertAuditAction(t, env, testEmail, auth.ActionLogout)
}

func TestExpiredSessionIsRejectedAndPurged(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)
	cookie, _ := env.loginAndCookie(t, testEmail)

	env.clock.Advance(13 * time.Hour) // session TTL is 12h
	rec := env.serve(withCookie(t, httptest.NewRequest(http.MethodGet, "/admin", nil), cookie))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 to the sign-in page", rec.Code)
	}
	if _, err := env.st.GetSession(context.Background(), cookie.Value); !errors.Is(err, store.ErrNotFound) {
		t.Error("expired session row was not deleted")
	}
}

func TestRevokedSessionIsRejected(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)
	cookie, _ := env.loginAndCookie(t, testEmail)

	if err := env.st.DeleteSession(context.Background(), cookie.Value); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	rec := env.serve(withCookie(t, httptest.NewRequest(http.MethodGet, "/admin", nil), cookie))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
}

func TestNonAdminSessionIsRejectedOnAdminRoutes(t *testing.T) {
	env := newTestEnv(t)
	cust, err := env.st.CreateCustomer(context.Background(), store.CustomerInput{
		Email: "shopper@example.com", Name: "Demo Shopper", PasswordHash: "x",
	})
	if err != nil {
		t.Fatalf("CreateCustomer: %v", err)
	}
	sess, err := env.st.CreateSession(context.Background(), store.SessionKindCustomer, nil, &cust.ID,
		time.Hour, "127.0.0.1", "test")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.AddCookie(&http.Cookie{Name: auth.DefaultCookieName, Value: sess.ID})
	rec := env.serve(req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Administrator access required") {
		t.Errorf("body = %.200s", rec.Body.String())
	}
}

func TestRoleHookBlocksNonSuperadminDestructiveRoutes(t *testing.T) {
	env := newTestEnv(t)
	plain := env.addAdmin(t, "plain@nexus.dev", testAdminPassword, auth.RoleAdmin)
	super := env.addAdmin(t, "root@nexus.dev", testAdminPassword, auth.RoleSuperadmin)

	// A route that demands superadmin, wired exactly like the destructive admin
	// API routes of later tasks will be.
	env.srv.router.admin("DELETE /admin/test/destructive",
		func(w http.ResponseWriter, r *http.Request) {
			admin, ok := authmiddleware.AdminFromContext(r.Context())
			if !ok {
				t.Error("admin missing from request context")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(admin.Email))
		}, RequireRole(auth.RoleSuperadmin))

	plainCookie, plainToken := env.loginAndCookieAs(t, plain.Email)
	del := func(cookie *http.Cookie, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/admin/test/destructive", nil)
		req.Header.Set("X-CSRF-Token", token)
		req.AddCookie(cookie)
		return env.serve(req)
	}
	rec := del(plainCookie, plainToken)
	if rec.Code != http.StatusForbidden {
		t.Errorf("plain admin status = %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Not enough permissions") {
		t.Errorf("body = %.200s", rec.Body.String())
	}

	superCookie, superToken := env.loginAndCookieAs(t, super.Email)
	rec = del(superCookie, superToken)
	if rec.Code != http.StatusOK {
		t.Errorf("superadmin status = %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != super.Email {
		t.Errorf("handler saw admin %q, want %q", got, super.Email)
	}
}

// ---------------------------------------------------------------------------
// Password change
// ---------------------------------------------------------------------------

func TestPasswordChangeRequiresCurrentPasswordAndStrength(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)
	cookie, token := env.loginAndCookie(t, testEmail)

	post := func(current, next string) *httptest.ResponseRecorder {
		form := url.Values{"csrf_token": {token}, "current_password": {current},
			"new_password": {next}, "confirm_password": {next}}
		req := httptest.NewRequest(http.MethodPost, "/admin/account/password", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		return env.serve(req)
	}

	if rec := post("not-the-current-password", "BrandNewPassphrase!9"); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong current password status = %d, want 401", rec.Code)
	}
	if rec := post(testAdminPassword, "short"); rec.Code != http.StatusBadRequest {
		t.Errorf("weak password status = %d, want 400", rec.Code)
	}
	if rec := post(testAdminPassword, "BrandNewPassphrase!9"); rec.Code != http.StatusSeeOther {
		t.Errorf("valid change status = %d, want 303 (body: %.200s)", rec.Code, rec.Body.String())
	} else if loc := rec.Header().Get("Location"); loc != "/admin?changed=1" {
		t.Errorf("Location = %q, want /admin?changed=1", loc)
	}
	assertAuditAction(t, env, testEmail, auth.ActionPasswordChanged)

	// The new password works, the old one no longer does, and the CSRF token
	// was rotated by the change.
	newToken := env.csrfToken(t, cookie)
	if newToken == token {
		t.Error("CSRF token was not rotated after the password change")
	}
	if rec := env.login(t, testEmail, "BrandNewPassphrase!9"); rec.Code != http.StatusSeeOther {
		t.Errorf("login with new password status = %d, want 303", rec.Code)
	}
	if rec := env.login(t, testEmail, testAdminPassword); rec.Code != http.StatusUnauthorized {
		t.Errorf("login with old password status = %d, want 401", rec.Code)
	}
}

func TestPasswordChangeRejectsMismatchedConfirmation(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)
	cookie, token := env.loginAndCookie(t, testEmail)

	form := url.Values{"csrf_token": {token}, "current_password": {testAdminPassword},
		"new_password": {"BrandNewPassphrase!9"}, "confirm_password": {"DifferentPassphrase!9"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/account/password", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec := env.serve(req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "do not match") {
		t.Errorf("body = %.300s", rec.Body.String())
	}
}

// ---------------------------------------------------------------------------
// Session API and public surface
// ---------------------------------------------------------------------------

func TestSessionEndpointReturnsAdminAndCSRFToken(t *testing.T) {
	env := newTestEnv(t)
	admin := env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)
	cookie, token := env.loginAndCookie(t, testEmail)

	rec := env.serve(withCookie(t, httptest.NewRequest(http.MethodGet, "/admin/api/session", nil), cookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body struct {
		Admin struct {
			ID    int64  `json:"id"`
			Email string `json:"email"`
			Role  string `json:"role"`
		} `json:"admin"`
		CSRFToken string `json:"csrf_token"`
		Session   struct {
			ExpiresAt time.Time `json:"expires_at"`
		} `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Admin.ID != admin.ID || body.Admin.Email != testEmail || body.Admin.Role != auth.RoleAdmin {
		t.Errorf("admin payload = %+v", body.Admin)
	}
	if body.CSRFToken != token {
		t.Error("csrf_token mismatch")
	}
	if body.Session.ExpiresAt.IsZero() {
		t.Error("session expiry missing")
	}
}

func TestAlreadySignedInSkipsTheLoginPage(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, testEmail, testAdminPassword, auth.RoleAdmin)
	cookie, _ := env.loginAndCookie(t, testEmail)

	rec := env.serve(withCookie(t, httptest.NewRequest(http.MethodGet, "/admin/login", nil), cookie))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin" {
		t.Errorf("status/Location = %d/%q, want 303 /admin", rec.Code, rec.Header().Get("Location"))
	}
}

func TestPublicSurfaceStillServed(t *testing.T) {
	env := newTestEnv(t)
	for _, path := range []string{"/", "/healthz", "/readyz"} {
		rec := env.get(path)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200", path, rec.Code)
		}
	}
}

// ---------------------------------------------------------------------------
// Assertions and helpers
// ---------------------------------------------------------------------------

// assertAuditAction fails unless the audit log holds an entry for actor+action.
func assertAuditAction(t *testing.T, env *testEnv, actor, action string) {
	t.Helper()
	entries, err := env.st.ListAuditForActor(context.Background(), actor, 50)
	if err != nil {
		t.Fatalf("ListAuditForActor: %v", err)
	}
	for _, e := range entries {
		if e.Action == action {
			return
		}
	}
	actions := make([]string, 0, len(entries))
	for _, e := range entries {
		actions = append(actions, e.Action)
	}
	t.Errorf("audit log has no %q for %s (has %v)", action, actor, actions)
}

// loginJSON posts credentials as JSON.
func (e *testEnv) loginJSON(t *testing.T, email, password string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"email":"` + email + `","password":"` + password + `"}`
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return e.serve(req)
}

// loginAndCookieAs signs in as a specific account.
func (e *testEnv) loginAndCookieAs(t *testing.T, email string) (*http.Cookie, string) {
	t.Helper()
	rec := e.login(t, email, testAdminPassword)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login %s status = %d, want 303", email, rec.Code)
	}
	cookie := sessionCookie(t, rec)
	return cookie, e.csrfToken(t, cookie)
}
