package shop_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nexus/internal/shop"
	"nexus/internal/store"
)

// ---------------------------------------------------------------------------
// fixtures
// ---------------------------------------------------------------------------

type env struct {
	st  *store.Store
	svc *shop.Service
	api *shop.API
	mux *http.ServeMux
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "shop.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.SeedIfEmpty(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	svc := shop.New(st, shop.ServiceOptions{})
	api := shop.NewAPI(svc)
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)
	return &env{st: st, svc: svc, api: api, mux: mux}
}

// newEnvOn opens a store at an explicit path so a test can reopen it.
func newEnvOn(t *testing.T, path string) *env {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.SeedIfEmpty(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	svc := shop.New(st, shop.ServiceOptions{})
	api := shop.NewAPI(svc)
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)
	return &env{st: st, svc: svc, api: api, mux: mux}
}

// client is a small cookie-aware HTTP client for the JSON API. It replays the
// CSRF cookie in the X-CSRF-Token header, exactly like the storefront does.
type client struct {
	t   *testing.T
	e   *env
	jar http.CookieJar
}

func newClient(t *testing.T, e *env) *client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	return &client{t: t, e: e, jar: jar}
}

func (c *client) do(method, path string, body any) *apiResponse {
	c.t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			c.t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.RemoteAddr = "203.0.113.9:5555"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, ck := range c.jar.Cookies(mustURL(c.t, path)) {
		req.AddCookie(ck)
	}
	if v := c.cookie(shop.CSRFCookieName); v != "" {
		req.Header.Set("X-CSRF-Token", v)
	}
	rec := httptest.NewRecorder()
	c.e.mux.ServeHTTP(rec, req)
	c.jar.SetCookies(mustURL(c.t, path), rec.Result().Cookies())
	return &apiResponse{rec: rec}
}

// doRaw sends a request without the automatic CSRF header (used to prove the
// double-submit rule really is enforced).
func (c *client) doRaw(method, path string, body any, header string) *apiResponse {
	c.t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.RemoteAddr = "203.0.113.9:5555"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, ck := range c.jar.Cookies(mustURL(c.t, path)) {
		req.AddCookie(ck)
	}
	if header != "" {
		req.Header.Set("X-CSRF-Token", header)
	}
	rec := httptest.NewRecorder()
	c.e.mux.ServeHTTP(rec, req)
	c.jar.SetCookies(mustURL(c.t, path), rec.Result().Cookies())
	return &apiResponse{rec: rec}
}

func mustURL(t *testing.T, path string) *url.URL {
	t.Helper()
	u, err := url.Parse("http://shop.test" + path)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	return u
}

func (c *client) cookie(name string) string {
	for _, ck := range c.jar.Cookies(mustURL(c.t, "/")) {
		if ck.Name == name {
			return ck.Value
		}
	}
	return ""
}

func (c *client) cookies() []*http.Cookie { return c.jar.Cookies(mustURL(c.t, "/")) }

type apiResponse struct {
	rec    *httptest.ResponseRecorder
	parsed map[string]any
}

func (r *apiResponse) status() int            { return r.rec.Code }
func (r *apiResponse) body() string           { return r.rec.Body.String() }
func (r *apiResponse) header(k string) string { return r.rec.Header().Get(k) }

// setCookies returns the raw Set-Cookie headers of the response, so a test can
// assert on cookie flags instead of relying on a cookie jar that normalises
// them away.
func (r *apiResponse) setCookies() []string { return r.rec.Result().Header["Set-Cookie"] }

func (r *apiResponse) json(t *testing.T) map[string]any {
	t.Helper()
	if r.parsed == nil {
		var v map[string]any
		if err := json.Unmarshal(r.rec.Body.Bytes(), &v); err != nil {
			t.Fatalf("decode response %q: %v", r.body(), err)
		}
		r.parsed = v
	}
	return r.parsed
}

func (r *apiResponse) data(t *testing.T) map[string]any {
	t.Helper()
	data, _ := r.json(t)["data"].(map[string]any)
	return data
}

func (r *apiResponse) errorCode(t *testing.T) string {
	t.Helper()
	errObj, _ := r.json(t)["error"].(map[string]any)
	code, _ := errObj["code"].(string)
	return code
}

func (r *apiResponse) errorMessage(t *testing.T) string {
	t.Helper()
	errObj, _ := r.json(t)["error"].(map[string]any)
	msg, _ := errObj["message"].(string)
	return msg
}

// cartOf extracts the cart view echoed by every cart response.
func cartOf(t *testing.T, r *apiResponse) map[string]any {
	t.Helper()
	cart, ok := r.json(t)["cart"].(map[string]any)
	if !ok {
		t.Fatalf("response has no cart: %s", r.body())
	}
	return cart
}

func totalsOf(t *testing.T, cart map[string]any) map[string]any {
	t.Helper()
	totals, ok := cart["totals"].(map[string]any)
	if !ok {
		t.Fatalf("cart has no totals: %+v", cart)
	}
	return totals
}

func intField(t *testing.T, m map[string]any, key string) int64 {
	t.Helper()
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	default:
		t.Fatalf("field %s is %T (%v)", key, m[key], m[key])
		return 0
	}
}

func linesOf(t *testing.T, cart map[string]any) []map[string]any {
	t.Helper()
	raw, _ := cart["lines"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("line is %T", item)
		}
		out = append(out, m)
	}
	return out
}

func firstProductSlug(t *testing.T, e *env) string { return firstSlugOn(t, e.st) }

func firstSlugOn(t *testing.T, st *store.Store) string {
	t.Helper()
	page, err := st.ListProducts(context.Background(), store.ProductQuery{PageSize: 1})
	if err != nil {
		t.Fatalf("list products: %v", err)
	}
	if len(page.Products) == 0 {
		t.Fatal("seed produced no products")
	}
	return page.Products[0].Slug
}

func productBySlug(t *testing.T, e *env, slug string) *store.Product {
	t.Helper()
	return productFrom(t, e.st, slug)
}

func productFrom(t *testing.T, st *store.Store, slug string) *store.Product {
	t.Helper()
	p, err := st.GetProductBySlug(context.Background(), slug)
	if err != nil {
		t.Fatalf("get product %s: %v", slug, err)
	}
	return p
}

// ---------------------------------------------------------------------------
// cart lifecycle
// ---------------------------------------------------------------------------

func TestCartAddUpdateRemove(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	slug := firstProductSlug(t, e)
	product := productBySlug(t, e, slug)

	// The first GET issues the cart cookie and the CSRF token.
	rec := c.do(http.MethodGet, "/api/cart", nil)
	if rec.status() != http.StatusOK {
		t.Fatalf("GET /api/cart = %d %s", rec.status(), rec.body())
	}
	cart := cartOf(t, rec)
	if len(linesOf(t, cart)) != 0 {
		t.Fatalf("new cart is not empty: %+v", cart)
	}
	if c.cookie(shop.CartCookieName) == "" {
		t.Fatal("cart cookie was not set")
	}
	if c.cookie(shop.CSRFCookieName) == "" {
		t.Fatal("csrf cookie was not set")
	}

	// Add two units.
	rec = c.do(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": slug, "quantity": 2,
	})
	if rec.status() != http.StatusCreated {
		t.Fatalf("POST /api/cart/items = %d %s", rec.status(), rec.body())
	}
	cart = cartOf(t, rec)
	lines := linesOf(t, cart)
	if len(lines) != 1 || lines[0]["quantity"].(float64) != 2 {
		t.Fatalf("cart lines = %+v", lines)
	}
	lineID := int64(lines[0]["id"].(float64))
	wantUnit := int64(product.PriceCents)
	if got := intField(t, lines[0], "unit_price_cents"); got != wantUnit {
		t.Errorf("unit price = %d, want the catalogue price %d", got, wantUnit)
	}
	totals := totalsOf(t, cart)
	if got, want := intField(t, totals, "subtotal_cents"), wantUnit*2; got != want {
		t.Errorf("subtotal = %d, want %d", got, want)
	}
	if got, want := intField(t, totals, "item_count"), int64(2); got != want {
		t.Errorf("item count = %d, want %d", got, want)
	}

	// Adding the same product again merges into one line.
	rec = c.do(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": slug, "quantity": 1,
	})
	if rec.status() != http.StatusCreated {
		t.Fatalf("second add = %d %s", rec.status(), rec.body())
	}
	cart = cartOf(t, rec)
	merged := linesOf(t, cart)
	if len(merged) != 1 {
		t.Fatalf("adding the same product created a second line: %+v", merged)
	}
	if got := merged[0]["quantity"].(float64); got != 3 {
		t.Errorf("merged quantity = %v, want 3", got)
	}
	lineID = int64(merged[0]["id"].(float64))

	// Update the quantity.
	rec = c.do(http.MethodPatch, "/api/cart/items/"+fmt.Sprint(lineID), map[string]any{"quantity": 4})
	if rec.status() != http.StatusOK {
		t.Fatalf("PATCH = %d %s", rec.status(), rec.body())
	}
	cart = cartOf(t, rec)
	if got := linesOf(t, cart)[0]["quantity"].(float64); got != 4 {
		t.Errorf("quantity after PATCH = %v, want 4", got)
	}
	if got, want := intField(t, totalsOf(t, cart), "subtotal_cents"), wantUnit*4; got != want {
		t.Errorf("subtotal after PATCH = %d, want %d", got, want)
	}

	// Remove the line.
	rec = c.do(http.MethodDelete, "/api/cart/items/"+fmt.Sprint(lineID), nil)
	if rec.status() != http.StatusOK {
		t.Fatalf("DELETE = %d %s", rec.status(), rec.body())
	}
	if lines := linesOf(t, cartOf(t, rec)); len(lines) != 0 {
		t.Fatalf("cart still has lines: %+v", lines)
	}

	// Removing an unknown line is a 404.
	rec = c.do(http.MethodDelete, "/api/cart/items/999999", nil)
	if rec.status() != http.StatusNotFound {
		t.Errorf("DELETE unknown line = %d, want 404", rec.status())
	}
}

func TestCartPersistsAcrossRestarts(t *testing.T) {
	// A cart is a database row: reopening the store must not lose it. This is
	// what makes the "survives restarts" requirement testable without a
	// second process.
	dir := t.TempDir()
	path := filepath.Join(dir, "nexus.db")
	first := newEnvOn(t, path)
	ctx := context.Background()
	slug := firstProductSlug(t, first)
	product := productBySlug(t, first, slug)

	sess, err := first.st.CreateSession(ctx, store.SessionKindCart, nil, nil, time.Hour, "", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := first.st.AddCartItem(ctx, sess.ID, product.ID, 3); err != nil {
		t.Fatalf("add item: %v", err)
	}

	// Reopen the same file through a fresh service (a "restart").
	second, err := store.Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close()
	svc := shop.New(second, shop.ServiceOptions{})
	reopened, _, err := svc.CartSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("resolve cart after restart: %v", err)
	}
	view, err := svc.Cart(ctx, reopened)
	if err != nil {
		t.Fatalf("cart after restart: %v", err)
	}
	if len(view.Lines) != 1 || view.Lines[0].Quantity != 3 {
		t.Fatalf("cart did not survive the restart: %+v", view.Lines)
	}
}

func TestCartRejectsQuantityAboveStock(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	slug := firstProductSlug(t, e)
	product := productBySlug(t, e, slug)

	// Shrink the stock to something small and obvious.
	if _, err := e.st.AdjustStock(context.Background(), product.ID, -product.Stock+2); err != nil {
		t.Fatalf("adjust stock: %v", err)
	}
	c.do(http.MethodGet, "/api/cart", nil)

	rec := c.do(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": slug, "quantity": 3,
	})
	if rec.status() != http.StatusConflict {
		t.Fatalf("over-stock add = %d, want 409 (%s)", rec.status(), rec.body())
	}
	if code := rec.errorCode(t); code != "insufficient_stock" {
		t.Errorf("error code = %q, want insufficient_stock", code)
	}
	if msg := rec.errorMessage(t); !strings.Contains(msg, "2") {
		t.Errorf("message %q should mention the available quantity", msg)
	}

	// The cart stayed empty: a rejected add must not leave a partial line.
	rec = c.do(http.MethodGet, "/api/cart", nil)
	if lines := linesOf(t, cartOf(t, rec)); len(lines) != 0 {
		t.Errorf("rejected add left lines behind: %+v", lines)
	}

	// Two units fit.
	rec = c.do(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": slug, "quantity": 2,
	})
	if rec.status() != http.StatusCreated {
		t.Fatalf("in-stock add = %d %s", rec.status(), rec.body())
	}
	// Updating beyond the stock is rejected too.
	lineID := int64(linesOf(t, cartOf(t, rec))[0]["id"].(float64))
	rec = c.do(http.MethodPatch, "/api/cart/items/"+fmt.Sprint(lineID), map[string]any{"quantity": 99})
	if rec.status() != http.StatusConflict {
		t.Errorf("over-stock PATCH = %d, want 409", rec.status())
	}
}

func TestCartRejectsClientSuppliedPrices(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	slug := firstProductSlug(t, e)
	product := productBySlug(t, e, slug)
	c.do(http.MethodGet, "/api/cart", nil)

	// Tampering with the price is refused outright...
	rec := c.do(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": slug, "quantity": 1, "price_cents": 1,
	})
	if rec.status() != http.StatusBadRequest {
		t.Fatalf("tampered add = %d, want 400 (%s)", rec.status(), rec.body())
	}

	// ...and a plain add is priced from the catalogue, never from the client.
	rec = c.do(http.MethodPost, "/api/cart/items", map[string]any{"product_slug": slug, "quantity": 2})
	if rec.status() != http.StatusCreated {
		t.Fatalf("add = %d", rec.status())
	}
	totals := totalsOf(t, cartOf(t, rec))
	if got, want := intField(t, totals, "subtotal_cents"), int64(product.PriceCents*2); got != want {
		t.Errorf("subtotal = %d, want the catalogue total %d", got, want)
	}

	// Changing the catalogue price afterwards changes the cart immediately:
	// the stored line keeps no price of its own.
	if _, err := e.st.UpdateProduct(context.Background(), product.ID, store.ProductInput{
		Slug: product.Slug, SKU: product.SKU, Name: product.Name, Brand: product.Brand,
		CategoryID: product.CategoryID, Summary: product.Summary, DescriptionMD: product.DescriptionMD,
		PriceCents: 1, Currency: product.Currency, Stock: product.Stock,
		IsPublished: true, ImageSpec: product.ImageSpec,
	}); err != nil {
		t.Fatalf("update product: %v", err)
	}
	rec = c.do(http.MethodGet, "/api/cart", nil)
	totals = totalsOf(t, cartOf(t, rec))
	if got := intField(t, totals, "subtotal_cents"); got != 2 {
		t.Errorf("subtotal after price change = %d, want 2 (server-side recompute)", got)
	}
}

func TestCartRejectsUnknownProductAndBadQuantity(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	c.do(http.MethodGet, "/api/cart", nil)

	rec := c.do(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": "no-such-product", "quantity": 1,
	})
	if rec.status() != http.StatusNotFound {
		t.Errorf("unknown slug = %d, want 404", rec.status())
	}
	rec = c.do(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": firstProductSlug(t, e), "quantity": 0,
	})
	if rec.status() != http.StatusBadRequest {
		t.Errorf("zero quantity = %d, want 400", rec.status())
	}
	rec = c.do(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": firstProductSlug(t, e), "quantity": -3,
	})
	if rec.status() != http.StatusBadRequest {
		t.Errorf("negative quantity = %d, want 400", rec.status())
	}
}

func TestCartTotalsEndpoint(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	product := fillCart(t, c, e) // two units at the seeded price

	rec := c.do(http.MethodGet, "/api/cart/totals", nil)
	if rec.status() != http.StatusOK {
		t.Fatalf("GET /api/cart/totals = %d %s", rec.status(), rec.body())
	}
	data := rec.data(t)
	totals, _ := data["totals"].(map[string]any)
	if totals == nil {
		t.Fatalf("totals missing from %v", data)
	}
	want := 2 * product.PriceCents
	if got := intField(t, totals, "subtotal_cents"); got != want {
		t.Errorf("subtotal = %d, want %d", got, want)
	}
	// The breakdown must add up: total = subtotal - discount + tax + shipping.
	sub := intField(t, totals, "subtotal_cents")
	disc := intField(t, totals, "discount_cents")
	tax := intField(t, totals, "tax_cents")
	ship := intField(t, totals, "shipping_cents")
	total := intField(t, totals, "total_cents")
	if total != sub-disc+tax+ship {
		t.Errorf("breakdown does not add up: %d != %d-%d+%d+%d", total, sub, disc, tax, ship)
	}
	if got := intField(t, totals, "item_count"); got != 2 {
		t.Errorf("item_count = %d, want 2", got)
	}
	if id, _ := data["cart_id"].(string); id == "" {
		t.Errorf("cart_id missing from %v", data)
	}
	if m, _ := data["delivery_method"].(string); m == "" {
		t.Errorf("delivery_method missing from %v", data)
	}
}
