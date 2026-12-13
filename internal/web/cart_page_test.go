package web

import (
	"context"
	"io/fs"
	"net/http"
	"strings"
	"testing"

	"nexus/internal/store"
)

// inlineHandlerAttributes are the event handler attributes a browser refuses to
// run when the response carries the storefront content security policy
// (script-src 'self'). Shipping one is not a cosmetic problem: the control it
// is attached to silently stops working.
var inlineHandlerAttributes = []string{
	"onclick=", "onchange=", "onsubmit=", "oninput=", "onload=",
	"onkeyup=", "onkeydown=", "onfocus=", "onblur=",
}

// TestCartPageShipsNoInlineEventHandlers guards the basket page against inline
// handlers. The quantity steppers and the delivery choice used to submit their
// form from an onchange attribute, which the policy blocks, so changing a
// quantity or a delivery method did nothing at all and the browser logged a
// CSP violation on every visit. The behaviour now lives in app.js behind
// data-auto-submit.
func TestCartPageShipsNoInlineEventHandlers(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	if _, err := env.st.SeedIfEmpty(ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	page, err := env.st.ListProducts(ctx, store.ProductQuery{PageSize: 50})
	if err != nil {
		t.Fatalf("list products: %v", err)
	}
	if len(page.Products) == 0 {
		t.Fatal("seed produced no products")
	}
	slug := page.Products[0].Slug

	c := newCommerceClient(t, env)
	if rec := c.req(http.MethodGet, "/api/cart", nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/cart = %d", rec.Code)
	}
	rec := c.req(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": slug, "quantity": 1,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("add to cart = %d %s", rec.Code, rec.Body.String())
	}

	rec = c.req(http.MethodGet, "/cart", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /cart = %d", rec.Code)
	}
	body := rec.Body.String()

	for _, attr := range inlineHandlerAttributes {
		if idx := strings.Index(body, attr); idx >= 0 {
			t.Errorf("basket page ships an inline %q handler the CSP blocks: ...%s...",
				attr, snippet(body, idx))
		}
	}

	// The controls that relied on those handlers are still there, now marked
	// for the module to bind.
	for _, want := range []string{`name="quantity"`, `name="delivery_method"`} {
		if !strings.Contains(body, want) {
			t.Errorf("basket page is missing %s", want)
		}
	}
	if n := strings.Count(body, "data-auto-submit"); n < 2 {
		t.Errorf("expected the quantity and delivery controls to carry data-auto-submit, found %d", n)
	}

	// And the shipped module really submits those forms, so the attribute is
	// not a label nobody reads.
	raw, err := fs.ReadFile(staticFS, "static/js/app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}
	js := string(raw)
	if !strings.Contains(js, "data-auto-submit") {
		t.Error("app.js does not bind [data-auto-submit]; the basket controls would do nothing")
	}
	if !strings.Contains(js, "requestSubmit") {
		t.Error("app.js does not submit the enclosing form for auto-submit controls")
	}
}

// snippet returns a short window of html around idx for a readable failure.
func snippet(html string, idx int) string {
	start := idx - 60
	if start < 0 {
		start = 0
	}
	end := idx + 60
	if end > len(html) {
		end = len(html)
	}
	return strings.ReplaceAll(html[start:end], "\n", " ")
}
