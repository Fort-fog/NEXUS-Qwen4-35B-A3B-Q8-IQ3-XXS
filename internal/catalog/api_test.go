package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// newTestAPI builds a catalogue service plus an HTTP handler around it.
func newTestAPI(t *testing.T) (*Service, http.Handler) {
	t.Helper()
	svc := newTestService(t)
	mux := http.NewServeMux()
	NewAPI(svc).Register(mux)
	return svc, mux
}

// decodeEnvelope reads a {"data": ..., "meta": ...} response.
func decodeEnvelope(t *testing.T, res *httptest.ResponseRecorder) (json.RawMessage, metaBody) {
	t.Helper()
	var env struct {
		Data json.RawMessage `json:"data"`
		Meta metaBody        `json:"meta"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode body %q: %v", res.Body.String(), err)
	}
	return env.Data, env.Meta
}

// decodeError reads an {"error": {...}} response.
func decodeError(t *testing.T, res *httptest.ResponseRecorder) (code, message, param string) {
	t.Helper()
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Param   string `json:"param"`
		} `json:"error"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error body %q: %v", res.Body.String(), err)
	}
	return env.Error.Code, env.Error.Message, env.Error.Param
}

func get(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	res := httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, target, nil))
	return res
}

func TestAPIProductsList(t *testing.T) {
	_, h := newTestAPI(t)
	res := get(t, h, "/api/products?per_page=5&sort=price_asc")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d body %s", res.Code, res.Body.String())
	}
	if ct := res.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("content type = %q", ct)
	}
	body, meta := decodeEnvelope(t, res)

	var items []Item
	if err := json.Unmarshal(body, &items); err != nil {
		t.Fatalf("decode items: %v", err)
	}
	if len(items) != 5 {
		t.Fatalf("got %d items, want 5", len(items))
	}
	if meta.Total == 0 || meta.PerPage != 5 || meta.TotalPages == 0 {
		t.Errorf("meta = %+v", meta)
	}
	for i := 1; i < len(items); i++ {
		if items[i-1].PriceCents > items[i].PriceCents {
			t.Fatalf("items not price sorted: %d then %d", items[i-1].PriceCents, items[i].PriceCents)
		}
	}
	// The list payload must not leak internal identifiers.
	if strings.Contains(res.Body.String(), `"id"`) {
		t.Error("list response exposes an internal id field")
	}
}

func TestAPIProductsListIncludesFacets(t *testing.T) {
	_, h := newTestAPI(t)
	res := get(t, h, "/api/products?per_page=2")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Meta   metaBody        `json:"meta"`
		Facets Facets          `json:"facets"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(env.Facets.Categories) == 0 || len(env.Facets.Brands) == 0 || len(env.Facets.Prices) == 0 {
		t.Fatalf("facets missing: %+v", env.Facets)
	}
	var items []Item
	if err := json.Unmarshal(env.Data, &items); err != nil {
		t.Fatalf("decode items: %v", err)
	}
	if len(items) != 2 || env.Meta.Total == 0 {
		t.Errorf("items=%d meta=%+v", len(items), env.Meta)
	}
	// Facet counts must be usable by the sidebar: every value carries a label
	// and a positive count.
	for _, f := range env.Facets.Brands {
		if f.Label == "" || f.Count <= 0 {
			t.Errorf("incomplete brand facet %+v", f)
		}
	}
}

func TestAPIProductDetail(t *testing.T) {
	svc, h := newTestAPI(t)
	ctx := context.Background()
	items, err := svc.Products(ctx, mustFilters(t, "per_page=1"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	slug := items.Items[0].Slug

	res := get(t, h, "/api/products/"+slug)
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	body, _ := decodeEnvelope(t, res)
	var item Item
	if err := json.Unmarshal(body, &item); err != nil {
		t.Fatalf("decode item: %v", err)
	}
	if item.Slug != slug || item.Name == "" || item.Price == "" {
		t.Errorf("item = %+v", item)
	}
	if len(item.Specs) == 0 {
		t.Error("product has no specifications")
	}

	// Unknown slug -> 404 with a structured body.
	missing := get(t, h, "/api/products/nope-nope")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", missing.Code)
	}
	code, _, param := decodeError(t, missing)
	if code != "not_found" {
		t.Errorf("error code = %q", code)
	}
	if param != "" {
		t.Errorf("error param = %q, want empty for a missing resource", param)
	}
}

func TestAPIRejectsBadParametersWith400(t *testing.T) {
	_, h := newTestAPI(t)
	cases := []struct{ target, param string }{
		{"/api/products?sort=sideways", "sort"},
		{"/api/products?page=0", "page"},
		{"/api/products?per_page=x", "per_page"},
		{"/api/products?category=Not%20Valid", "category"},
		{"/api/products?min_price=-1", "min_price"},
		{"/api/products?min_rating=11", "min_rating"},
		{"/api/products?in_stock=perhaps", "in_stock"},
		{"/api/products?q=" + strings.Repeat("a", MaxSearchLength+1), "q"},
		{"/api/categories/NotValid/products", "category"},
		{"/api/products/nope/related?limit=-2", "limit"},
	}
	for _, c := range cases {
		res := get(t, h, c.target)
		if res.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400 (body %s)", c.target, res.Code, res.Body.String())
			continue
		}
		code, _, param := decodeError(t, res)
		if code != "bad_request" {
			t.Errorf("%s: code %q", c.target, code)
		}
		if c.param != "" && param != c.param {
			t.Errorf("%s: param %q, want %q", c.target, param, c.param)
		}
	}
}

func TestAPIRefusesWriteMethods(t *testing.T) {
	_, h := newTestAPI(t)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		res := httptest.NewRecorder()
		h.ServeHTTP(res, httptest.NewRequest(method, "/api/products", nil))
		if res.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /api/products: status %d, want 405", method, res.Code)
		}
		if res.Header().Get("Allow") == "" {
			t.Errorf("%s: Allow header missing", method)
		}
	}
}

func TestAPIProductsPerPageCap(t *testing.T) {
	_, h := newTestAPI(t)
	res := get(t, h, "/api/products?per_page=100000")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d", res.Code)
	}
	_, meta := decodeEnvelope(t, res)
	if meta.PerPage != MaxPerPage {
		t.Errorf("per_page = %d, want the cap %d", meta.PerPage, MaxPerPage)
	}
}

func TestAPICategories(t *testing.T) {
	_, h := newTestAPI(t)
	res := get(t, h, "/api/categories")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	body, _ := decodeEnvelope(t, res)
	var cats []CategoryView
	if err := json.Unmarshal(body, &cats); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(cats) == 0 {
		t.Fatal("no categories")
	}
	total := 0
	for _, c := range cats {
		total += c.ProductCount
	}
	if total == 0 {
		t.Error("category product counts are all zero")
	}

	// A category's own product list.
	slug := cats[0].Slug
	list := get(t, h, "/api/categories/"+slug+"/products?per_page=48")
	if list.Code != http.StatusOK {
		t.Fatalf("category products: status %d", list.Code)
	}
	body, meta := decodeEnvelope(t, list)
	var items []Item
	if err := json.Unmarshal(body, &items); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if meta.Total != len(items) {
		t.Errorf("meta total %d != %d items", meta.Total, len(items))
	}
	for _, it := range items {
		if it.Category != slug {
			t.Errorf("%s is in %q, want %q", it.Slug, it.Category, slug)
		}
	}

	missing := get(t, h, "/api/categories/does-not-exist/products")
	if missing.Code != http.StatusNotFound {
		t.Errorf("unknown category status %d, want 404", missing.Code)
	}
}

func TestAPISuggest(t *testing.T) {
	_, h := newTestAPI(t)

	// Too short: empty list, no error.
	short := get(t, h, "/api/search/suggest?q=a")
	if short.Code != http.StatusOK {
		t.Fatalf("status %d", short.Code)
	}
	body, _ := decodeEnvelope(t, short)
	if string(body) != "[]" {
		t.Errorf("short query returned %s", body)
	}

	res := get(t, h, "/api/search/suggest?q=halo")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	body, _ = decodeEnvelope(t, res)
	var out []Suggestion
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("no suggestions for 'halo'")
	}
	for _, s := range out {
		if s.Type != "product" && s.Type != "category" && s.Type != "brand" {
			t.Errorf("unknown suggestion type %q", s.Type)
		}
		if s.Label == "" {
			t.Errorf("suggestion without a label: %+v", s)
		}
	}

	// A missing query parameter is simply empty, not an error.
	if r := get(t, h, "/api/search/suggest"); r.Code != http.StatusOK {
		t.Errorf("no query status %d", r.Code)
	}
}

func TestAPIRelated(t *testing.T) {
	_, h := newTestAPI(t)
	res := get(t, h, "/api/products/auric-halo-x1-headphones/related")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	body, _ := decodeEnvelope(t, res)
	var items []Item
	if err := json.Unmarshal(body, &items); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(items) == 0 {
		t.Fatal("no related products")
	}
	for _, it := range items {
		if it.Slug == "auric-halo-x1-headphones" {
			t.Error("source product present in its own related list")
		}
	}

	missing := get(t, h, "/api/products/no-such-thing/related")
	if missing.Code != http.StatusNotFound {
		t.Errorf("unknown source status %d, want 404", missing.Code)
	}
}

func TestAPIArtworkThroughTheRouter(t *testing.T) {
	svc, h := newTestAPI(t)
	ctx := context.Background()
	items, err := svc.Products(ctx, mustFilters(t, "per_page=1"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	slug := items.Items[0].Slug

	res := get(t, h, "/img/product/"+slug+".svg")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	if ct := res.Header().Get("Content-Type"); ct != "image/svg+xml" {
		t.Errorf("content type = %q", ct)
	}
	if cc := res.Header().Get("Cache-Control"); !strings.Contains(cc, "public") || !strings.Contains(cc, "max-age=3600") {
		t.Errorf("cache-control = %q", cc)
	}
	etag := res.Header().Get("ETag")
	if etag == "" {
		t.Error("etag missing")
	}
	if !strings.Contains(res.Body.String(), "<svg") {
		t.Error("body is not SVG")
	}

	// Conditional request: the artwork is cached for an hour.
	cond := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/img/product/"+slug+".svg", nil)
	req.Header.Set("If-None-Match", etag)
	h.ServeHTTP(cond, req)
	if cond.Code != http.StatusNotModified {
		t.Errorf("conditional status %d, want 304", cond.Code)
	}

	// Category and brand artwork resolve too.
	for _, target := range []string{"/img/category/audio.svg", "/img/brand/Auric%20Audio.svg", "/img/hero/aurora.svg"} {
		r := get(t, h, target)
		if r.Code != http.StatusOK {
			t.Errorf("%s: status %d", target, r.Code)
		}
	}

	// Unknown subject -> 404, malformed slug -> 400.
	if r := get(t, h, "/img/product/does-not-exist.svg"); r.Code != http.StatusNotFound {
		t.Errorf("unknown product artwork status %d, want 404", r.Code)
	}
	if r := get(t, h, "/img/product/NotValid.svg"); r.Code != http.StatusBadRequest {
		t.Errorf("invalid slug status %d, want 400", r.Code)
	}
}

func TestAPIConcurrentRequests(t *testing.T) {
	_, h := newTestAPI(t)
	targets := []string{
		"/api/products",
		"/api/products?q=auric",
		"/api/products?category=audio&sort=price_asc",
		"/api/categories",
		"/api/search/suggest?q=halo",
		"/api/products/auric-halo-x1-headphones",
		"/api/products/auric-halo-x1-headphones/related",
		"/img/product/auric-halo-x1-headphones.svg",
	}

	var wg sync.WaitGroup
	results := make(chan int, 400)
	start := make(chan struct{})
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			for j := 0; j < 10; j++ {
				target := targets[(i+j)%len(targets)]
				res := httptest.NewRecorder()
				h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, target, nil))
				results <- res.Code
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)

	for code := range results {
		if code != http.StatusOK {
			t.Fatalf("concurrent request returned %d", code)
		}
	}
}

// TestAPIProductsAreCacheable pins the cache policy for the read-heavy catalog
// endpoints: a short public window, a strong ETag and a bodiless 304 for a
// matching conditional request.
func TestAPIProductsAreCacheable(t *testing.T) {
	_, h := newTestAPI(t)

	first := get(t, h, "/api/products?per_page=5&sort=price_asc")
	if first.Code != http.StatusOK {
		t.Fatalf("status = %d", first.Code)
	}
	if got := first.Header().Get("Cache-Control"); got != "public, max-age=15" {
		t.Errorf("Cache-Control = %q, want public, max-age=15", got)
	}
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag on the product list")
	}

	cond := httptest.NewRequest(http.MethodGet, "/api/products?per_page=5&sort=price_asc", nil)
	cond.Header.Set("If-None-Match", etag)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, cond)
	if res.Code != http.StatusNotModified {
		t.Fatalf("conditional request = %d, want 304", res.Code)
	}
	if res.Body.Len() != 0 {
		t.Errorf("304 carried %d bytes", res.Body.Len())
	}

	// Detail and category endpoints are cached too.
	detail := get(t, h, "/api/categories")
	if detail.Header().Get("Cache-Control") != "public, max-age=60" {
		t.Errorf("category Cache-Control = %q", detail.Header().Get("Cache-Control"))
	}
}
