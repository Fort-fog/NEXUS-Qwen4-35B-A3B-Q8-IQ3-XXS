package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nexus/internal/config"
	"nexus/internal/store"
)

// newCatalogServer builds a server over a seeded throwaway database.
func newCatalogServer(t *testing.T) *Server {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/catalog-routes.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.SeedIfEmpty(t.Context()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	srv := NewServer(config.Config{}, st)
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

// TestCatalogRoutesAreRegistered checks the public catalogue surface is wired
// into the route table (and therefore visible to the route audit).
func TestCatalogRoutesAreRegistered(t *testing.T) {
	srv := newCatalogServer(t)
	want := []string{
		"GET /api/products",
		"GET /api/products/{slug}",
		"GET /api/products/{slug}/related",
		"GET /api/categories",
		"GET /api/categories/{slug}/products",
		"GET /api/search/suggest",
		"GET /img/",
	}
	have := map[string]bool{}
	for _, r := range srv.Routes() {
		have[r.Pattern()] = true
	}
	for _, w := range want {
		if !have[w] {
			t.Errorf("route %s is not registered", w)
		}
	}
	// The catalogue routes are public storefront surface: they must not be
	// guarded by the administrator session.
	for _, r := range srv.Routes() {
		isCatalog := r.Path == "/img/" || strings.HasPrefix(r.Path, "/api/products") ||
			strings.HasPrefix(r.Path, "/api/categories") || strings.HasPrefix(r.Path, "/api/search")
		if isCatalog && r.Protected {
			t.Errorf("catalogue route %s is protected by the admin guard", r.Pattern())
		}
	}
}

// TestCatalogEndpointsServeTheStorefront exercises the wired endpoints.
func TestCatalogEndpointsServeTheStorefront(t *testing.T) {
	srv := newCatalogServer(t)
	h := srv.Handler()

	targets := []struct {
		target string
		ct     string
	}{
		{"/api/products?per_page=3", "application/json"},
		{"/api/categories", "application/json"},
		{"/api/categories/audio/products", "application/json"},
		{"/api/search/suggest?q=halo", "application/json"},
		{"/api/products/auric-halo-x1-headphones", "application/json"},
		{"/api/products/auric-halo-x1-headphones/related", "application/json"},
		{"/img/product/auric-halo-x1-headphones.svg", "image/svg+xml"},
		{"/img/category/audio.svg", "image/svg+xml"},
		{"/img/hero/aurora.svg", "image/svg+xml"},
		{"/img/brand/Auric%20Audio.svg", "image/svg+xml"},
	}
	for _, tc := range targets {
		res := httptest.NewRecorder()
		h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, tc.target, nil))
		if res.Code != http.StatusOK {
			t.Errorf("%s: status %d body %q", tc.target, res.Code, res.Body.String())
			continue
		}
		if ct := res.Header().Get("Content-Type"); !strings.HasPrefix(ct, tc.ct) {
			t.Errorf("%s: content type %q, want prefix %q", tc.target, ct, tc.ct)
		}
	}
}

// TestCatalogAPIRejectsBadInput ensures the storefront cannot be fed invalid
// parameters through the real middleware chain.
func TestCatalogAPIRejectsBadInput(t *testing.T) {
	srv := newCatalogServer(t)
	h := srv.Handler()

	for _, target := range []string{
		"/api/products?sort=nonsense",
		"/api/products?page=0",
		"/api/products?min_price=abc",
		"/api/products?category=NOT%20VALID",
	} {
		res := httptest.NewRecorder()
		h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, target, nil))
		if res.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", target, res.Code)
			continue
		}
		var env struct {
			Error struct {
				Code  string `json:"code"`
				Param string `json:"param"`
			} `json:"error"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
			t.Errorf("%s: undecodable error body %q", target, res.Body.String())
			continue
		}
		if env.Error.Code != "bad_request" || env.Error.Param == "" {
			t.Errorf("%s: error envelope = %+v", target, env.Error)
		}
	}
}

// TestProductViewIsRecordedThroughTheAPI proves the analytics side effect of
// the product page survives the full server stack.
func TestProductViewIsRecordedThroughTheAPI(t *testing.T) {
	srv := newCatalogServer(t)
	h := srv.Handler()

	p0, err := srv.Store().GetProductBySlug(t.Context(), "auric-halo-x1-headphones")
	if err != nil {
		t.Fatalf("product: %v", err)
	}
	before, err := srv.Store().ProductViewCount(t.Context(), p0.ID)
	if err != nil {
		t.Fatalf("baseline view count: %v", err)
	}

	for i := 0; i < 3; i++ {
		res := httptest.NewRecorder()
		h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/products/auric-halo-x1-headphones", nil))
		if res.Code != http.StatusOK {
			t.Fatalf("status %d", res.Code)
		}
	}
	if err := srv.Catalog().FlushViews(t.Context()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	p, err := srv.Store().GetProductBySlug(t.Context(), "auric-halo-x1-headphones")
	if err != nil {
		t.Fatalf("product: %v", err)
	}
	n, err := srv.Store().ProductViewCount(t.Context(), p.ID)
	if err != nil {
		t.Fatalf("view count: %v", err)
	}
	// The demo dataset carries browsing history, so the check is on the delta.
	if n-before != 3 {
		t.Errorf("recorded %d views, want 3", n-before)
	}
}
