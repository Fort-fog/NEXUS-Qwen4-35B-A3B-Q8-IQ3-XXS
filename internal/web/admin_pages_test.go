package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"nexus/internal/auth"
	"nexus/internal/store"
)

// newConsoleEnv builds a server on a seeded demo database with a signed-in
// superadmin. The seeded dataset (6 categories, 29 products, 5 customers, 16
// orders) is what the console pages are expected to render.
func newConsoleEnv(t *testing.T) *testEnv {
	t.Helper()
	env := newTestEnv(t)
	if err := env.st.Seed(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	return env
}

// consoleGet logs in as the seeded administrator and GETs a path.
func consoleGet(t *testing.T, env *testEnv, path string) *httptest.ResponseRecorder {
	t.Helper()
	cookie, _ := env.loginAndCookieAs(t, store.SeedAdminEmail)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(cookie)
	return env.serve(req)
}

// ---------------------------------------------------------------------------
// Authentication gate
// ---------------------------------------------------------------------------

func TestConsolePagesRedirectAnonymousVisitorsToLogin(t *testing.T) {
	env := newConsoleEnv(t)
	for _, path := range []string{
		"/admin", "/admin/products", "/admin/products/new", "/admin/categories",
		"/admin/inventory", "/admin/orders", "/admin/orders/1", "/admin/customers",
		"/admin/customers/1", "/admin/settings", "/admin/account", "/admin/artwork",
	} {
		rec := env.get(path)
		if rec.Code != http.StatusSeeOther {
			t.Errorf("GET %s status = %d, want 303", path, rec.Code)
			continue
		}
		loc := rec.Header().Get("Location")
		if !strings.HasPrefix(loc, "/admin/login") {
			t.Errorf("GET %s redirects to %q, want /admin/login", path, loc)
		}
		if !strings.Contains(url.QueryEscape(loc), "next") && !strings.Contains(loc, "next=") {
			t.Errorf("GET %s redirect %q does not carry a next parameter", path, loc)
		}
	}
}

func TestConsoleMutationsRejectAnonymousVisitors(t *testing.T) {
	env := newConsoleEnv(t)
	form := url.Values{"name": {"Ghost"}, "price": {"10.00"}, "category_id": {"1"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/products", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := env.serve(req)
	if rec.Code != http.StatusSeeOther && rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want a redirect", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/admin/login") {
		t.Errorf("Location = %q, want /admin/login", loc)
	}
	stats, err := env.st.CatalogStats(context.Background())
	if err != nil {
		t.Fatalf("CatalogStats: %v", err)
	}
	if stats.Products != 29 {
		t.Errorf("product count = %d, want the seeded 29 (nothing may be written anonymously)", stats.Products)
	}
}

// ---------------------------------------------------------------------------
// Page rendering
// ---------------------------------------------------------------------------

func TestConsolePagesRenderForSignedInAdmin(t *testing.T) {
	cases := []struct {
		path string
		want []string
	}{
		{"/admin", []string{"Revenue", "data-chart", "Dashboard", "csrf-token", "sidebar", "Average order"}},
		{"/admin?window=7d", []string{"Last 7 days", "range-switch", "is-active"}},
		{"/admin/products", []string{"Products", "SKU", "data-product-row", "Pagination", "bulk"}},
		{"/admin/products?state=draft", []string{"Draft", "data-filter-form"}},
		{"/admin/products/new", []string{"New product", "data-product-form", "slug", "Add specification"}},
		{"/admin/categories", []string{"Categories", "sort_order", "New category"}},
		{"/admin/inventory", []string{"Inventory", "Restock", "Movement"}},
		{"/admin/orders", []string{"Orders", "status", "Export CSV"}},
		{"/admin/orders/1", []string{"Order", "Items", "Internal notes"}},
		{"/admin/customers", []string{"Customers", "Lifetime"}},
		{"/admin/customers/1", []string{"Orders", "Lock"}},
		{"/admin/settings", []string{"Branding", "Commerce", "Save settings"}},
		{"/admin/account", []string{"Change password", "Live sessions"}},
	}

	for _, tc := range cases {
		env := newConsoleEnv(t)
		rec := consoleGet(t, env, tc.path)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200 (body: %.200s)", tc.path, rec.Code, rec.Body.String())
			continue
		}
		body := rec.Body.String()
		for _, want := range tc.want {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s body missing %q", tc.path, want)
			}
		}
		// Every console page shares the shell: sidebar, topbar, CSRF meta and
		// the console script.
		for _, shell := range []string{"data-console", `name="csrf-token"`, "/static/js/admin.js", "/static/css/admin.css"} {
			if !strings.Contains(body, shell) {
				t.Errorf("GET %s body missing shell marker %q", tc.path, shell)
			}
		}
	}
}

func TestDashboardShowsSeededNumbersAndChartSeries(t *testing.T) {
	env := newConsoleEnv(t)
	rec := consoleGet(t, env, "/admin")
	body := rec.Body.String()

	// The seeded dataset has 29 products and 6 categories: the catalog panel
	// must report the real counts, not placeholders.
	for _, want := range []string{"29", "6", `data-chart-kind="area"`, `data-chart-kind="donut"`, `data-chart-kind="bars"`} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
	// The series payload is real: it carries the day labels and revenue figures.
	if !strings.Contains(body, `data-chart-series=`) {
		t.Error("dashboard area chart has no series payload")
	}
	if strings.Contains(body, "TODO") || strings.Contains(body, "Lorem ipsum") {
		t.Error("dashboard contains placeholder content")
	}
}

func TestDashboardPeriodSelectorSwitchesWindow(t *testing.T) {
	env := newConsoleEnv(t)
	short := consoleGet(t, env, "/admin?window=7d").Body.String()
	long := consoleGet(t, env, "/admin?window=120d").Body.String()
	if short == long {
		t.Fatal("the 7d and 120d dashboards are identical")
	}
	if !strings.Contains(short, "Last 7 days") {
		t.Error("the 7d dashboard does not mark the selected window")
	}
	if !strings.Contains(long, "Last 120 days") {
		t.Error("the 120d dashboard does not mark the selected window")
	}
}

func TestChartsAPIFeedsTheDashboard(t *testing.T) {
	env := newConsoleEnv(t)
	cookie, token := env.loginAndCookieAs(t, store.SeedAdminEmail)

	series := env.serve(withCookie(t, httptest.NewRequest(http.MethodGet,
		"/admin/api/charts/series?metric=revenue&range=30d", nil), cookie))
	if series.Code != http.StatusOK {
		t.Fatalf("series status = %d, want 200", series.Code)
	}
	if !strings.Contains(series.Body.String(), `"revenue"`) {
		t.Errorf("series payload = %.200s", series.Body.String())
	}

	dash := env.serve(withCookie(t, httptest.NewRequest(http.MethodGet, "/admin/api/dashboard", nil), cookie))
	if dash.Code != http.StatusOK {
		t.Fatalf("dashboard status = %d, want 200", dash.Code)
	}
	if !strings.Contains(dash.Body.String(), `"revenue_cents"`) {
		t.Errorf("dashboard payload = %.200s", dash.Body.String())
	}

	// The bulk endpoint requires the CSRF token that the shell exposes.
	bulk := httptest.NewRequest(http.MethodPost, "/admin/api/products/bulk",
		strings.NewReader(`{"ids":[1],"action":"publish"}`))
	bulk.Header.Set("Content-Type", "application/json")
	bulk.Header.Set("X-CSRF-Token", token)
	bulk.AddCookie(cookie)
	rec := env.serve(bulk)
	if rec.Code != http.StatusOK {
		t.Errorf("bulk status = %d, want 200 (body %.200s)", rec.Code, rec.Body.String())
	}
}

func TestConsoleShellNavigationCoversEverySection(t *testing.T) {
	env := newConsoleEnv(t)
	body := consoleGet(t, env, "/admin").Body.String()
	for _, href := range []string{
		`href="/admin"`, `href="/admin/products"`, `href="/admin/categories"`,
		`href="/admin/inventory"`, `href="/admin/orders"`, `href="/admin/customers"`,
		`href="/admin/settings"`, `href="/admin/account"`,
	} {
		if !strings.Contains(body, href) {
			t.Errorf("sidebar is missing %s", href)
		}
	}
	if !strings.Contains(body, "data-sidebar-toggle") {
		t.Error("sidebar has no collapse toggle")
	}
	if !strings.Contains(body, "data-menu") {
		t.Error("topbar has no administrator menu")
	}
}

func TestArtworkPreviewReturnsSVG(t *testing.T) {
	env := newConsoleEnv(t)
	cookie, _ := env.loginAndCookieAs(t, store.SeedAdminEmail)
	req := httptest.NewRequest(http.MethodGet, "/admin/artwork?spec="+url.QueryEscape(`{"glyph":"watch"}`), nil)
	req.AddCookie(cookie)
	rec := env.serve(req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/svg+xml") {
		t.Errorf("Content-Type = %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "<svg") {
		t.Error("artwork is not SVG")
	}
}

func TestSettingsRequireSuperadminRole(t *testing.T) {
	env := newConsoleEnv(t)
	hash, err := store.HashPassword(testAdminPassword)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	plain, err := env.st.CreateAdmin(context.Background(), "staff@nexus.dev", "Staff", hash, auth.RoleAdmin)
	if err != nil {
		t.Fatalf("CreateAdmin: %v", err)
	}
	if plain.ID <= 0 {
		t.Fatal("CreateAdmin returned no id")
	}

	cookie, _ := env.loginAndCookieAs(t, "staff@nexus.dev")
	rec := env.serve(withCookie(t, httptest.NewRequest(http.MethodGet, "/admin/settings", nil), cookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("settings status = %d, want 200 (the page is readable)", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Only a superadmin can change website settings") {
		t.Error("the settings page does not explain the missing permission")
	}
	if strings.Contains(rec.Body.String(), `<button class="btn btn--primary" type="submit">Save settings</button>`) {
		t.Error("a plain admin got the save button")
	}
}
