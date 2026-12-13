package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nexus/internal/shop"
	"nexus/internal/store"
)

// commerceClient drives the wired server with cookies, like a browser would.
type commerceClient struct {
	t      *testing.T
	srv    *Server
	cookie map[string]string
}

func newCommerceClient(t *testing.T, env *testEnv) *commerceClient {
	t.Helper()
	return &commerceClient{t: t, srv: env.srv, cookie: map[string]string{}}
}

func (c *commerceClient) req(method, path string, body any) *httptest.ResponseRecorder {
	c.t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			c.t.Fatalf("marshal: %v", err)
		}
		rdr = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, path, rdr)
	r.RemoteAddr = "198.51.100.7:4321"
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	var pairs []string
	for k, v := range c.cookie {
		pairs = append(pairs, k+"="+v)
	}
	if len(pairs) > 0 {
		r.Header.Set("Cookie", strings.Join(pairs, "; "))
	}
	if tok := c.cookie[shop.CSRFCookieName]; tok != "" {
		r.Header.Set("X-CSRF-Token", tok)
	}
	rec := httptest.NewRecorder()
	c.srv.Handler().ServeHTTP(rec, r)
	for _, raw := range rec.Result().Header["Set-Cookie"] {
		part := strings.Split(raw, ";")[0]
		kv := strings.SplitN(part, "=", 2)
		if len(kv) == 2 {
			if kv[1] == "" {
				delete(c.cookie, kv[0])
			} else {
				c.cookie[kv[0]] = kv[1]
			}
		}
	}
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return v
}

// TestShoppingFlowThroughTheRealRouter walks the whole public journey over the
// wired server: browse, add to cart, coupon, checkout, confirm, look the order
// up and cancel it. It proves the commerce API is reachable through the
// production middleware chain, not just through the bare shop handlers.
func TestShoppingFlowThroughTheRealRouter(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	if _, err := env.st.SeedIfEmpty(ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	page, err := env.st.ListProducts(ctx, store.ProductQuery{PageSize: 50})
	if err != nil {
		t.Fatalf("list products: %v", err)
	}
	if len(page.Products) < 24 {
		t.Fatalf("expected at least 24 seeded products, got %d", len(page.Products))
	}
	slug := page.Products[0].Slug

	c := newCommerceClient(t, env)

	// The catalogue is public and includes the product we will buy.
	rec := c.req(http.MethodGet, "/api/products/"+slug, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("product page = %d", rec.Code)
	}

	// Start a cart.
	rec = c.req(http.MethodGet, "/api/cart", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/cart = %d %s", rec.Code, rec.Body.String())
	}
	if c.cookie[shop.CartCookieName] == "" || c.cookie[shop.CSRFCookieName] == "" {
		t.Fatalf("cookies were not issued: %v", c.cookie)
	}

	rec = c.req(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": slug, "quantity": 2,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("add to cart = %d %s", rec.Code, rec.Body.String())
	}

	rec = c.req(http.MethodPost, "/api/cart/coupon", map[string]any{"code": "NEXUS10"})
	if rec.Code != http.StatusOK {
		t.Fatalf("coupon = %d %s", rec.Code, rec.Body.String())
	}
	cart := decode(t, rec)["cart"].(map[string]any)
	totals := cart["totals"].(map[string]any)
	if totals["discount_cents"].(float64) <= 0 {
		t.Errorf("coupon discount missing: %+v", totals)
	}

	rec = c.req(http.MethodPost, "/api/checkout", map[string]any{
		"email": "jane@example.com",
		"shipping": map[string]any{
			"name": "Jane Doe", "line1": "12 Harbour Lane", "city": "Bristol",
			"region": "BS", "postal_code": "BS1 4ST", "country": "GB",
		},
		"delivery_method": "standard",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("checkout = %d %s", rec.Code, rec.Body.String())
	}

	rec = c.req(http.MethodPost, "/api/checkout/confirm", map[string]any{})
	if rec.Code != http.StatusCreated {
		t.Fatalf("confirm = %d %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	order := body["data"].(map[string]any)["order"].(map[string]any)
	number := order["number"].(string)
	if !strings.HasPrefix(number, "NX-") {
		t.Errorf("order number %q is not an NEXUS number", number)
	}

	// Order lookup as a guest, then cancellation.
	rec = c.req(http.MethodGet, "/api/orders/"+number+"?email=jane@example.com", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("order lookup = %d %s", rec.Code, rec.Body.String())
	}
	rec = c.req(http.MethodPost, "/api/orders/"+number+"/cancel", map[string]any{
		"email": "jane@example.com",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body.String())
	}
	cancelled := decode(t, rec)["data"].(map[string]any)
	if cancelled["status"] != "cancelled" {
		t.Errorf("status = %v", cancelled["status"])
	}
}

// TestCommerceAPIRequiresCSRFThroughTheRouter checks the double-submit rule
// survives the full middleware chain.
func TestCommerceAPIRequiresCSRFThroughTheRouter(t *testing.T) {
	env := newTestEnv(t)
	c := newCommerceClient(t, env)
	rec := c.req(http.MethodGet, "/api/cart", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/cart = %d", rec.Code)
	}
	// Drop the CSRF header but keep the cookie: the request must fail.
	r := httptest.NewRequest(http.MethodPost, "/api/cart/items",
		strings.NewReader(`{"product_slug":"x","quantity":1}`))
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(&http.Cookie{Name: shop.CartCookieName, Value: c.cookie[shop.CartCookieName]})
	r.AddCookie(&http.Cookie{Name: shop.CSRFCookieName, Value: c.cookie[shop.CSRFCookieName]})
	rec = httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Errorf("no CSRF header = %d, want 403", rec.Code)
	}
}
