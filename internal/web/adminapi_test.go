package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"nexus/internal/auth"
	"nexus/internal/store"
)

// ---------------------------------------------------------------------------
// Harness
// ---------------------------------------------------------------------------

// adminTestEnv is a seeded server plus a signed-in administrator client.
type adminTestEnv struct {
	env    *testEnv
	client *adminClient
}

// apiEnvelope mirrors the JSON envelope every admin endpoint answers with.
type apiEnvelope struct {
	Data  json.RawMessage `json:"data"`
	Meta  *apiMeta        `json:"meta"`
	Error *apiError       `json:"error"`
}

type apiMeta struct {
	Total      int            `json:"total"`
	Page       int            `json:"page"`
	PerPage    int            `json:"per_page"`
	TotalPages int            `json:"total_pages"`
	Filters    map[string]any `json:"filters"`
}

type apiError struct {
	Code     string            `json:"code"`
	Message  string            `json:"message"`
	Fields   map[string]string `json:"fields"`
	Resource string            `json:"resource"`
	ID       string            `json:"id"`
}

// adminClient performs authenticated admin API calls.
type adminClient struct {
	t      *testing.T
	env    *testEnv
	cookie *http.Cookie
	token  string
}

// seededAdminEnv builds a temporary database, loads the demo dataset and
// signs in the seeded superadmin.
func seededAdminEnv(t *testing.T) *adminTestEnv {
	t.Helper()
	env := newTestEnv(t)
	if _, err := env.st.SeedIfEmpty(t.Context()); err != nil {
		t.Fatalf("SeedIfEmpty: %v", err)
	}
	cookie, token := env.loginAndCookie(t, store.SeedAdminEmail)
	return &adminTestEnv{env: env, client: &adminClient{
		t: t, env: env, cookie: cookie, token: token,
	}}
}

// request performs one authenticated call. body may be nil (no body), a
// string (sent raw) or any value (marshalled as JSON).
func (c *adminClient) request(method, path string, body any) *httptest.ResponseRecorder {
	c.t.Helper()
	var reader *strings.Reader
	switch v := body.(type) {
	case nil:
		reader = strings.NewReader("")
	case string:
		reader = strings.NewReader(v)
	case []byte:
		reader = strings.NewReader(string(v))
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			c.t.Fatalf("marshal request body: %v", err)
		}
		reader = strings.NewReader(string(raw))
	}
	req := httptest.NewRequest(method, path, reader)
	req.AddCookie(c.cookie)
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("X-CSRF-Token", c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.env.serve(req)
}

// do performs a call and returns the status plus the decoded envelope.
func (c *adminClient) do(method, path string, body any) (int, apiEnvelope) {
	c.t.Helper()
	rec := c.request(method, path, body)
	var env apiEnvelope
	if len(rec.Body.Bytes()) > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			c.t.Fatalf("decode response for %s %s: %v (body: %.300s)",
				method, path, err, rec.Body.String())
		}
	}
	return rec.Code, env
}

// mustOK performs a call that has to succeed. Without expected statuses it
// accepts any 2xx response; pass explicit codes to pin an exact status.
func (c *adminClient) mustOK(method, path string, body any, want ...int) apiEnvelope {
	c.t.Helper()
	status, env := c.do(method, path, body)
	ok := false
	if len(want) == 0 {
		ok = status >= 200 && status < 300
	} else {
		for _, code := range want {
			if status == code {
				ok = true
			}
		}
	}
	if !ok {
		c.t.Fatalf("%s %s: status = %d, want %v (body: %.400s)",
			method, path, status, want, env.raw())
	}
	return env
}

// mustFail performs a call that has to be rejected and returns the envelope.
func (c *adminClient) mustFail(method, path string, body any, status int) apiEnvelope {
	c.t.Helper()
	got, env := c.do(method, path, body)
	if got != status {
		c.t.Fatalf("%s %s: status = %d, want %d (body: %.400s)",
			method, path, got, status, env.raw())
	}
	if env.Error == nil {
		c.t.Fatalf("%s %s: expected an error envelope, got %.300s", method, path, env.raw())
	}
	return env
}

// raw exposes the response body for tests that need the exact bytes.
func (e apiEnvelope) raw() string {
	if e.Data != nil {
		return string(e.Data)
	}
	if e.Error != nil {
		raw, _ := json.Marshal(e.Error)
		return string(raw)
	}
	return ""
}

// data decodes the data block of an envelope into out.
func (c *adminClient) data(t *testing.T, env apiEnvelope, out any) {
	t.Helper()
	if env.Data == nil {
		t.Fatalf("response carries no data block: %.300s", env.raw())
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		t.Fatalf("decode data: %v (data: %.300s)", err, string(env.Data))
	}
}

// productRow is the admin product representation used in assertions.
type productRow struct {
	ID          int64           `json:"id"`
	Slug        string          `json:"slug"`
	SKU         string          `json:"sku"`
	Name        string          `json:"name"`
	Brand       string          `json:"brand"`
	CategoryID  int64           `json:"category_id"`
	Stock       int             `json:"stock"`
	StockState  string          `json:"stock_state"`
	PriceCents  int64           `json:"price_cents"`
	IsPublished bool            `json:"is_published"`
	IsDeleted   bool            `json:"is_deleted"`
	Specs       map[string]any  `json:"specs"`
	ImageSpec   json.RawMessage `json:"image_spec"`
	LowStockAt  int             `json:"low_stock_threshold"`
}

type listResponse struct {
	Rows []productRow `json:"-"`
}

// ---------------------------------------------------------------------------
// Security: every route is guarded and state-changing routes need CSRF
// ---------------------------------------------------------------------------

func TestAdminAPIRoutesRequireAdminSession(t *testing.T) {
	env := seededAdminEnv(t)
	routes := env.env.srv.Routes()

	var apiRoutes int
	for _, route := range routes {
		if !strings.HasPrefix(route.Path, "/admin/api/") {
			continue
		}
		apiRoutes++
		if !route.Protected {
			t.Errorf("%s is not registered behind the administrator guard", route.Pattern())
		}
		if route.Method != http.MethodGet && !route.CSRF {
			t.Errorf("%s does not require a CSRF token", route.Pattern())
		}
	}
	if apiRoutes < 25 {
		t.Fatalf("expected the full admin API surface, found %d routes", apiRoutes)
	}

	// Table driven probe: without a session every endpoint answers 401.
	for _, route := range routes {
		if !strings.HasPrefix(route.Path, "/admin/api/") {
			continue
		}
		req := httptest.NewRequest(route.Method, renderPath(route.Path), nil)
		rec := env.env.serve(req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without a session: status = %d, want 401", route.Pattern(), rec.Code)
		}
	}
}

func TestAdminAPICSRFTokenIsEnforced(t *testing.T) {
	env := seededAdminEnv(t)
	c := env.client

	// A valid session but no token: every state-changing route is refused.
	for _, probe := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/admin/api/products", map[string]any{"name": "Probe"}},
		{http.MethodPost, "/admin/api/products/bulk", map[string]any{"ids": []int64{1}, "action": "publish"}},
		{http.MethodPatch, "/admin/api/categories/1", map[string]any{"name": "Probe"}},
		{http.MethodPut, "/admin/api/settings", map[string]any{"settings": map[string]string{"site.name": "Probe"}}},
	} {
		req := httptest.NewRequest(probe.method, probe.path, strings.NewReader(mustJSON(probe.body)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(c.cookie)
		rec := env.env.serve(req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without a CSRF token: status = %d, want 403 (body: %.200s)",
				probe.method, probe.path, rec.Code, rec.Body.String())
		}
	}

	// A wrong token is refused too.
	rec := c.request(http.MethodPost, "/admin/api/products/bulk",
		map[string]any{"ids": []int64{1}, "action": "publish"})
	_ = rec
	req := httptest.NewRequest(http.MethodPost, "/admin/api/products/bulk",
		strings.NewReader(`{"ids":[1],"action":"publish"}`))
	req.AddCookie(c.cookie)
	req.Header.Set("X-CSRF-Token", "not-the-token")
	if got := env.env.serve(req); got.Code != http.StatusForbidden {
		t.Errorf("stale CSRF token: status = %d, want 403", got.Code)
	}

	// The read-only endpoints work without a token (safe methods).
	if status, _ := c.do(http.MethodGet, "/admin/api/products", nil); status != http.StatusOK {
		t.Errorf("GET products with a session: status = %d, want 200", status)
	}
}

func TestAdminAPIRejectsNonAdminSessions(t *testing.T) {
	env := seededAdminEnv(t)
	// An administrator account created with the staff role still reaches the
	// API, but the superadmin-only routes must refuse it.
	staff := env.env.addAdmin(t, "staff@nexus.dev", "StaffPass!2024", auth.RoleAdmin)
	_ = staff
	cookie, token := loginAs(t, env.env, "staff@nexus.dev", "StaffPass!2024")

	for _, probe := range []struct {
		method, path string
		body         any
	}{
		{http.MethodDelete, "/admin/api/products/1", nil},
		{http.MethodPut, "/admin/api/settings", map[string]any{"settings": map[string]string{"site.name": "Staff Name"}}},
		{http.MethodPost, "/admin/api/customers/1/lock", map[string]any{"locked": true, "reason": "probe"}},
	} {
		req := httptest.NewRequest(probe.method, probe.path, strings.NewReader(mustJSON(probe.body)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", token)
		if got := env.env.serve(req); got.Code != http.StatusForbidden {
			t.Errorf("staff %s %s: status = %d, want 403", probe.method, probe.path, got.Code)
		}
	}
}

// loginAs signs in as an arbitrary administrator and returns the session
// cookie plus a CSRF token.
func loginAs(t *testing.T, env *testEnv, email, password string) (*http.Cookie, string) {
	t.Helper()
	form := strings.NewReader(url.Values{"email": {email}, "password": {password}}.Encode())
	req := httptest.NewRequest(http.MethodPost, "/admin/login", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := env.serve(req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login as %s: status = %d, want 303 (body: %.200s)", email, rec.Code, rec.Body.String())
	}
	cookie := sessionCookie(t, rec)
	return cookie, env.csrfToken(t, cookie)
}

// renderPath substitutes the route pattern's placeholders with a live id so
// the security probes hit a registered route instead of a 404.
func renderPath(pattern string) string {
	out := pattern
	out = strings.ReplaceAll(out, "{id}", "1")
	return out
}

func mustJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(raw)
}
