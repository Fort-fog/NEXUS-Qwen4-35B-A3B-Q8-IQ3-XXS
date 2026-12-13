package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"nexus/internal/auth"
	"nexus/internal/config"
	"nexus/internal/store"
	"nexus/internal/web/authmiddleware"
)

func init() {
	// Request logging is noise in test output; raise the level unless the run
	// asks for it explicitly.
	if _, set := os.LookupEnv("NEXUS_TEST_LOG"); !set {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
}

// testAdminPassword is the demo credential used throughout the HTTP tests.
const testAdminPassword = "NexusAdmin!2024"

// testClock is the frozen clock every web test runs on.
type testClock = auth.FixedClock

// testEnv bundles a temporary store, a frozen clock and the wired server.
type testEnv struct {
	st    *store.Store
	clock *auth.FixedClock
	srv   *Server
}

// newTestEnv builds a server on a temporary database with a frozen clock.
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	// The clock starts at the real current time (the store stamps rows with
	// time.Now) and is then advanced explicitly, which is how expiry and
	// lockout windows are tested without sleeping.
	return newTestEnvWithClock(t, auth.NewFixedClock(time.Now().UTC()))
}

func newTestEnvWithClock(t *testing.T, clock *auth.FixedClock) *testEnv {
	t.Helper()
	st := testStore(t)
	cfg := config.Config{Addr: ":0", DBPath: "data/test.db", SessionTTL: 12 * time.Hour}
	srv := NewServerWithOptions(cfg, st, auth.Options{Clock: clock})
	return &testEnv{st: st, clock: clock, srv: srv}
}

// testStore opens a migrated database in a temporary directory.
func testStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// addAdmin creates an administrator with a deliberately cheap bcrypt hash:
// the production cost is exercised by the seed test, while HTTP tests stay fast.
func (e *testEnv) addAdmin(t *testing.T, email, password, role string) *store.Admin {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt: %v", err)
	}
	admin, err := e.st.CreateAdmin(context.Background(), email, "Test Administrator", string(hash), role)
	if err != nil {
		t.Fatalf("CreateAdmin: %v", err)
	}
	return admin
}

// serve performs a request against the server handler.
func (e *testEnv) serve(r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, r)
	return rec
}

// get issues a GET request.
func (e *testEnv) get(path string) *httptest.ResponseRecorder {
	return e.serve(httptest.NewRequest(http.MethodGet, path, nil))
}

// login posts the demo credentials as a form and returns the response.
func (e *testEnv) login(t *testing.T, email, password string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"email": {email}, "password": {password}}
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return e.serve(req)
}

// sessionCookie returns the administrator session cookie from a response.
func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultCookieName {
			return c
		}
	}
	t.Fatalf("session cookie %q not set (cookies: %v)", auth.DefaultCookieName, rec.Result().Cookies())
	return nil
}

// withCookie returns a request carrying the session cookie.
func withCookie(t *testing.T, req *http.Request, c *http.Cookie) *http.Request {
	t.Helper()
	req.AddCookie(c)
	return req
}

// loginAndCookie signs in and returns the session cookie plus CSRF token.
func (e *testEnv) loginAndCookie(t *testing.T, email string) (*http.Cookie, string) {
	t.Helper()
	rec := e.login(t, email, testAdminPassword)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d, want %d (body: %.200s)", rec.Code, http.StatusSeeOther, rec.Body.String())
	}
	cookie := sessionCookie(t, rec)
	token := e.csrfToken(t, cookie)
	return cookie, token
}

// csrfToken reads the current CSRF token for a session straight from the store.
func (e *testEnv) csrfToken(t *testing.T, cookie *http.Cookie) string {
	t.Helper()
	sess, err := e.st.GetSession(context.Background(), cookie.Value)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	return sess.CSRFToken
}

// sessions returns every session row (test helper for revocation checks).
func (e *testEnv) sessions(t *testing.T) []store.Session {
	t.Helper()
	rows, err := e.st.DB().QueryContext(context.Background(),
		`SELECT id, kind, csrf_token, expires_at FROM sessions ORDER BY id`)
	if err != nil {
		t.Fatalf("query sessions: %v", err)
	}
	defer rows.Close()
	var out []store.Session
	for rows.Next() {
		var s store.Session
		var expires string
		if err := rows.Scan(&s.ID, &s.Kind, &s.CSRFToken, &expires); err != nil {
			t.Fatalf("scan session: %v", err)
		}
		out = append(out, s)
	}
	return out
}

// adminInContext renders the authenticated admin through the guard so tests can
// assert what the request context carries.
func adminInContext(t *testing.T, e *testEnv, cookie *http.Cookie) *store.Admin {
	t.Helper()
	var got *store.Admin
	h := e.guard().RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		admin, ok := authmiddleware.AdminFromContext(r.Context())
		if ok {
			got = admin
		}
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/admin/api/session", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("guarded probe status = %d, want 200", rec.Code)
	}
	return got
}

func (e *testEnv) guard() *authmiddleware.Guard { return e.srv.Guard() }
