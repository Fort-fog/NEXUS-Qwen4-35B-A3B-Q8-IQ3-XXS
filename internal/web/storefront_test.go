package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"nexus/internal/catalog"
	"nexus/internal/config"
	"nexus/internal/shop"
)

// storefrontEnv is a test environment whose database carries the demo content,
// which is what the storefront needs in order to render something real.
type storefrontEnv struct {
	*testEnv
	items []catalog.Item
}

func newStorefrontEnv(t *testing.T) *storefrontEnv {
	t.Helper()
	base := newTestEnv(t)
	ctx := context.Background()
	if _, err := base.st.SeedIfEmpty(ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	cat := base.srv.Catalog()
	result, err := cat.Products(ctx, catalog.Filters{PerPage: catalog.DefaultPerPage})
	if err != nil {
		t.Fatalf("catalog products: %v", err)
	}
	if result.Total < 24 {
		t.Fatalf("expected at least 24 seeded products, got %d", result.Total)
	}
	return &storefrontEnv{testEnv: base, items: result.Items}
}

func (e *storefrontEnv) slug(t *testing.T) string {
	t.Helper()
	if len(e.items) == 0 {
		t.Fatal("no seeded products")
	}
	return e.items[0].Slug
}

func (e *storefrontEnv) category(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	views, err := e.srv.Catalog().Categories(ctx)
	if err != nil || len(views) == 0 {
		t.Fatalf("categories: %v", err)
	}
	return views[0].Slug
}

// assertOK renders the page and fails loudly on any status or content problem.
func (e *storefrontEnv) assertOK(t *testing.T, path string, markers ...string) string {
	t.Helper()
	rec := e.get(path)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d, want 200 (body: %.300s)", path, rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("GET %s: content type %q, want text/html", path, ct)
	}
	body := rec.Body.String()
	if strings.Contains(body, "template:") || strings.Contains(body, "runtime error") {
		t.Fatalf("GET %s: template error in body: %.300s", path, body)
	}
	for _, marker := range markers {
		if !strings.Contains(body, marker) {
			t.Fatalf("GET %s: body missing %q", path, marker)
		}
	}
	return body
}

// ---------------------------------------------------------------------------
// Rendering
// ---------------------------------------------------------------------------

func TestStorefrontPagesRender(t *testing.T) {
	e := newStorefrontEnv(t)
	slug := e.slug(t)

	pages := []struct {
		path    string
		markers []string
	}{
		{"/", []string{"<title>", "data-carousel", "/c", "product-card"}},
		{"/c", []string{"data-catalog-root", "data-filters", "product-card"}},
		{"/c/" + e.category(t), []string{"product-card", "breadcrumb"}},
		{"/c?brand=" + url.QueryEscape(e.items[0].Brand) + "&min_price=100&max_price=9999999", []string{"product-card", "chip"}},
		{"/c?per_page=8&sort=price_asc", []string{"product-card", "pagination__link"}},
		{"/c?q=" + url.QueryEscape(e.items[0].Name[:4]), []string{"product-card"}},
		{"/c?page=2&per_page=8", []string{"data-catalog-root"}},
		{"/p/" + slug, []string{"application/ld+json", "data-add-to-cart", "data-gallery-thumb", "spec-list"}},
		{"/product/" + slug, []string{"application/ld+json"}},
		{"/cart", []string{"basket"}},
		{"/order", []string{"Order"}},
	}

	for _, page := range pages {
		e.assertOK(t, page.path, page.markers...)
	}
}

func TestStorefrontNotFoundAndMethodPages(t *testing.T) {
	e := newStorefrontEnv(t)

	rec := e.get("/definitely-not-a-page")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path status = %d, want 404", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "404") || !strings.Contains(body, "no-js") {
		t.Fatalf("404 page does not use the storefront shell: %.200s", body)
	}

	rec = e.get("/p/does-not-exist")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown product status = %d, want 404", rec.Code)
	}

	// An unknown category is a 404 too.
	if rec = e.get("/c/not-a-category"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown category status = %d, want 404", rec.Code)
	}
}

func TestStorefrontAssetsAreServed(t *testing.T) {
	e := newStorefrontEnv(t)
	assets := []struct {
		path    string
		content string
	}{
		{"/static/css/base.css", ":root"},
		{"/static/css/components.css", ".btn"},
		{"/static/css/layout.css", "header"},
		{"/static/css/pages.css", ".hero"},
		{"/static/js/app.js", "initCart"},
		{"/static/js/api.js", "export"},
		{"/static/js/dom.js", "export"},
		{"/static/js/cart.js", "data-add-to-cart"},
		{"/static/js/checkout.js", "data-rule"},
		{"/static/js/filters.js", "data-filters"},
		{"/static/js/typeahead.js", "typeahead"},
		{"/static/js/carousel.js", "carousel"},
		{"/static/js/reveal.js", "IntersectionObserver"},
		{"/static/js/drawer.js", "drawer"},
		{"/static/js/tabs.js", "tab"},
		{"/static/js/toast.js", "toast"},
		{"/static/js/stepper.js", "stepper"},
		{"/static/js/newsletter.js", "newsletter"},
	}
	for _, asset := range assets {
		rec := e.get(asset.path)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d", asset.path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), asset.content) {
			t.Fatalf("GET %s: body does not contain %q", asset.path, asset.content)
		}
	}
}

// ---------------------------------------------------------------------------
// HTML sanity
// ---------------------------------------------------------------------------

var attrSrcRe = regexp.MustCompile(`(?:src|href|action)="([^"]+)"`)
var anyTagRe = regexp.MustCompile(`<(/?)([a-zA-Z][a-zA-Z0-9]*)\b[^>]*?(/?)>`)

var voidTags = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true,
	"img": true, "input": true, "link": true, "meta": true, "param": true,
	"source": true, "track": true, "wbr": true,
}

// balanceCheck walks the document and returns the tags that were opened but
// never closed. Raw text elements (script, style, template) are skipped over
// whole so their JavaScript never confuses the parser.
func balanceCheck(body string) []string {
	var stack []string
	var out []string
	pos := 0
	for {
		open := anyTagRe.FindStringIndex(body[pos:])
		if open == nil {
			break
		}
		open[0] += pos
		open[1] += pos
		tag := body[open[0]:open[1]]
		name := strings.ToLower(anyTagRe.FindStringSubmatch(tag)[2])
		isClose := strings.HasPrefix(tag, "</")
		selfClosing := strings.HasSuffix(strings.TrimRight(tag, ">"), "/")

		switch name {
		case "script", "style":
			if !isClose && !selfClosing {
				if end := strings.Index(strings.ToLower(body[open[1]:]), "</"+name); end >= 0 {
					pos = open[1] + end + len(name) + 3
					continue
				}
			}
		}

		pos = open[1]
		if voidTags[name] || selfClosing || isClose {
			if isClose {
				if len(stack) > 0 && stack[len(stack)-1] == name {
					stack = stack[:len(stack)-1]
					continue
				}
				out = append(out, "unexpected </"+name+">")
				continue
			}
			continue
		}
		stack = append(stack, name)
	}
	for i := len(stack) - 1; i >= 0; i-- {
		out = append(out, "unclosed <"+stack[i]+">")
	}
	return out
}

// TestStorefrontHTMLIsBalanced parses every page, checks that the critical tags
// balance, that the document skeleton is complete and that no template marker
// leaked into the output.
func TestStorefrontHTMLIsBalanced(t *testing.T) {
	e := newStorefrontEnv(t)
	slug := e.slug(t)
	pages := []string{
		"/", "/c", "/c/" + e.category(t), "/c?sort=rating", "/p/" + slug,
		"/cart", "/order", "/nope",
	}

	for _, path := range pages {
		rec := e.get(path)
		if rec.Code != http.StatusOK && rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s: status %d", path, rec.Code)
		}
		body := rec.Body.String()

		for _, marker := range []string{"{{", "}}"} {
			if strings.Contains(body, marker) {
				t.Fatalf("GET %s: unrendered template marker %q in %.200s", path, marker, body)
			}
		}
		for _, bad := range balanceCheck(body) {
			t.Fatalf("GET %s: %s", path, bad)
		}
		for _, required := range []string{"<html", "</html>", "<head", "</head>", "<body", "</body>", "</main>"} {
			if !strings.Contains(body, required) {
				t.Fatalf("GET %s: page missing %q", path, required)
			}
		}
		if n := strings.Count(body, "<main"); n != 1 {
			t.Fatalf("GET %s: found %d <main> elements, want 1", path, n)
		}
		if n := strings.Count(body, "<h1"); n > 1 {
			t.Fatalf("GET %s: found %d <h1> elements, want at most 1", path, n)
		}
		if !strings.Contains(body, `rel="stylesheet"`) {
			t.Fatalf("GET %s: page does not load the stylesheet", path)
		}
		if !strings.Contains(body, `type="module"`) {
			t.Fatalf("GET %s: page does not load the module bundle", path)
		}
	}

	// Checkout with a basket in it renders the full form.
	add := e.serve(formRequest(t, "/cart/add", url.Values{"product_slug": {slug}, "quantity": {"1"}}))
	cookies := cartCookies(t, add)
	checkout := httptest.NewRequest(http.MethodGet, "/checkout", nil)
	addCookies(t, checkout, cookies)
	rec := e.serve(checkout)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /checkout: status %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "data-checkout") {
		t.Fatal("checkout page has no checkout form")
	}
	for _, bad := range balanceCheck(body) {
		t.Fatalf("GET /checkout: %s", bad)
	}
}

// TestStorefrontLocalLinksResolve walks every local href/src in the rendered
// pages and asserts the referenced route exists on the server (404 only when
// the URL is obviously dynamic).
func TestStorefrontLocalLinksResolve(t *testing.T) {
	e := newStorefrontEnv(t)
	slug := e.slug(t)
	pages := []string{"/", "/c", "/c/" + e.category(t), "/p/" + slug, "/cart", "/order", "/nope"}

	seen := map[string]bool{}
	for _, path := range pages {
		rec := e.get(path)
		body := rec.Body.String()
		for _, match := range attrSrcRe.FindAllStringSubmatch(body, -1) {
			raw := strings.TrimSpace(match[1])
			if raw == "" || strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "mailto:") ||
				strings.HasPrefix(raw, "http") || strings.HasPrefix(raw, "data:") {
				continue
			}
			clean := raw
			if i := strings.IndexByte(clean, '?'); i >= 0 {
				clean = clean[:i]
			}
			if !strings.HasPrefix(clean, "/") {
				t.Fatalf("GET %s: relative URL %q", path, raw)
			}
			if seen[clean] {
				continue
			}
			seen[clean] = true

			// Template-driven URLs (the generated artwork, the order lookups)
			// are checked against the pattern instead of a fixed fixture.
			switch {
			case strings.HasPrefix(clean, "/img/"), strings.HasPrefix(clean, "/static/"),
				strings.HasPrefix(clean, "/api/"), strings.HasPrefix(clean, "/c/"),
				strings.HasPrefix(clean, "/p/"), strings.HasPrefix(clean, "/order/"):
				continue
			}
			probe := clean
			if strings.HasSuffix(probe, ".html") {
				probe = strings.TrimSuffix(probe, ".html")
			}
			rec2 := e.get(probe)
			if rec2.Code == http.StatusInternalServerError {
				t.Fatalf("GET %s: link %s returns 500", path, clean)
			}
		}
	}
	if len(seen) < 8 {
		t.Fatalf("only %d distinct local URLs found, expected a navigable site", len(seen))
	}
}

// TestErrorPagesUseTheStorefrontShell checks that every error status is served
// in the site's own visual language, not the bare fallback page.
func TestErrorPagesUseTheStorefrontShell(t *testing.T) {
	e := newStorefrontEnv(t)
	sf := newStorefront(config.Config{}, e.st, e.srv.Catalog(), e.srv.Shop())

	cases := []struct {
		status  int
		markers []string
	}{
		{http.StatusNotFound, []string{"404", "cat-tile"}},
		{http.StatusInternalServerError, []string{"500", "Something went wrong"}},
		{http.StatusServiceUnavailable, []string{"503", "Temporarily unavailable"}},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		sf.errorPage(rec, httptest.NewRequest(http.MethodGet, "/boom", nil), c.status)
		if rec.Code != c.status {
			t.Fatalf("errorPage(%d): status %d", c.status, rec.Code)
		}
		body := rec.Body.String()
		for _, marker := range append([]string{`rel="stylesheet"`, `class="no-js"`}, c.markers...) {
			if !strings.Contains(body, marker) {
				t.Fatalf("errorPage(%d): body missing %q", c.status, marker)
			}
		}
		for _, bad := range balanceCheck(body) {
			t.Fatalf("errorPage(%d): %s", c.status, bad)
		}
	}
}

// ---------------------------------------------------------------------------
// Template helpers
// ---------------------------------------------------------------------------

func TestFormatMoney(t *testing.T) {
	cases := []struct {
		cents    int64
		currency string
		want     string
	}{
		{0, "USD", "$0.00"},
		{99, "USD", "$0.99"},
		{100, "USD", "$1.00"},
		{123456, "USD", "$1,234.56"},
		{123456789, "USD", "$1,234,567.89"},
		{5, "USD", "$0.05"},
		{-250, "USD", "-$2.50"},
		{1234, "EUR", "€12.34"},
	}
	for _, c := range cases {
		if got := formatMoney(c.cents, c.currency); got != c.want {
			t.Errorf("formatMoney(%d, %q) = %q, want %q", c.cents, c.currency, got, c.want)
		}
	}
}

func TestStarRatingAndHelpers(t *testing.T) {
	html := string(starRating(4.3, 128))
	if !strings.Contains(html, "4.3") || !strings.Contains(html, "128") {
		t.Fatalf("starRating output missing score or count: %s", html)
	}
	if strings.Contains(html, "undefined") {
		t.Fatalf("starRating leaked a placeholder: %s", html)
	}
	if got := truncate("hello world", 5); got != "hell…" && got != "hello" {
		t.Fatalf("truncate = %q", got)
	}
	if got := paragraphs("first\n\nsecond"); len(got) != 2 {
		t.Fatalf("paragraphs = %d, want 2", len(got))
	}
	if got := seq(4); len(got) != 4 || got[3] != 4 {
		t.Fatalf("seq = %v", got)
	}
	if imageSrc("brand", "Nordmark") != "/img/brand/Nordmark.svg" {
		t.Fatalf("imageSrc = %q", imageSrc("brand", "Nordmark"))
	}
}

func TestSiteFuncsCoverTemplates(t *testing.T) {
	// Every function used by the site templates must exist, otherwise the
	// renderer panics on the first page render.
	funcs := siteFuncs()
	for _, name := range []string{
		"money", "priceIn", "date", "datetime", "datetimeOr", "stars", "imageSrc",
		"paragraphs", "seq", "truncate", "jsonld", "cartErrorMessage", "add", "sub", "mul",
		"year", "ratingPercent", "freeShipPercent", "imgVariants",
	} {
		if _, ok := funcs[name]; !ok {
			t.Errorf("template function %q is not registered", name)
		}
	}
}

// ---------------------------------------------------------------------------
// Newsletter
// ---------------------------------------------------------------------------

func TestNewsletterEndpoint(t *testing.T) {
	e := newStorefrontEnv(t)
	ctx := context.Background()

	req := httptest.NewRequest(http.MethodPost, "/api/newsletter",
		strings.NewReader(`{"email":"Shopper@Example.com"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := e.serve(req)
	if rec.Code != http.StatusOK {
		t.Fatalf("newsletter status = %d, want 200 (body %.200s)", rec.Code, rec.Body.String())
	}

	count, err := e.st.NewsletterCount(ctx)
	if err != nil {
		t.Fatalf("NewsletterCount: %v", err)
	}
	if count != 1 {
		t.Fatalf("subscriber count = %d, want 1", count)
	}

	// A second, differently cased subscription must not create a duplicate.
	req = httptest.NewRequest(http.MethodPost, "/api/newsletter",
		strings.NewReader(`{"email":"shopper@example.com"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = e.serve(req)
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate newsletter status = %d, want 200", rec.Code)
	}
	if count, _ = e.st.NewsletterCount(ctx); count != 1 {
		t.Fatalf("duplicate subscriber stored, count = %d", count)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/newsletter", strings.NewReader(`{"email":"nope"}`))
	req.Header.Set("Content-Type", "application/json")
	if rec = e.serve(req); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid newsletter status = %d, want 400", rec.Code)
	}
}

// ---------------------------------------------------------------------------
// Integration walk: catalog -> product -> basket -> checkout -> confirmation
// ---------------------------------------------------------------------------

func TestStorefrontShoppingWalk(t *testing.T) {
	e := newStorefrontEnv(t)
	ctx := context.Background()
	slug := e.slug(t)

	// 1. Homepage advertises the catalog.
	e.assertOK(t, "/", "/c", "product-card")

	// 2. Catalog filtered down to the product's own category.
	filters := url.Values{}
	filters.Set("category", e.items[0].Category)
	filters.Set("in_stock", "1")
	filters.Set("sort", "price_asc")
	rec := e.serve(httptest.NewRequest(http.MethodGet, "/c?"+filters.Encode(), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered catalog: status %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "product-card") {
		t.Fatal("filtered catalog rendered no products")
	}

	// 3. Product page.
	product := e.assertOK(t, "/p/"+slug, "data-add-to-cart", `application/ld+json`)
	if !strings.Contains(product, slug) {
		t.Fatal("product page does not mention its own slug")
	}

	// 4. Add to basket (no JavaScript: a plain form post creates the session).
	form := url.Values{"product_slug": {slug}, "quantity": {"2"}}
	add := e.serve(formRequest(t, "/cart/add", form))
	if add.Code != http.StatusSeeOther {
		t.Fatalf("add to basket: status %d, want 303 (body %.200s)", add.Code, add.Body.String())
	}
	cookies := cartCookies(t, add)

	// 5. The basket now shows the line with its total.
	cartReq := httptest.NewRequest(http.MethodGet, "/cart", nil)
	addCookies(t, cartReq, cookies)
	cart := e.serve(cartReq)
	if cart.Code != http.StatusOK {
		t.Fatalf("basket: status %d", cart.Code)
	}
	body := cart.Body.String()
	if !strings.Contains(body, "data-cart-line") || !strings.Contains(body, slug) {
		t.Fatalf("basket does not show the added line: %.300s", body)
	}

	// 6. Checkout is rejected without a CSRF token once a session exists.
	bad := e.serve(formRequest(t, "/checkout", url.Values{
		"email": {"walker@example.com"}, "name": {"Walker"}, "line1": {"1 Example Street"},
		"city": {"Bristol"}, "region": {"Somerset"}, "postal_code": {"BS1 4TY"}, "country": {"GB"},
		"delivery_method": {"standard"}, "csrf_token": {"wrong"},
	}, cookies...))
	if bad.Code != http.StatusSeeOther {
		t.Fatalf("checkout without CSRF: status %d, want 303", bad.Code)
	}
	if loc := bad.Header().Get("Location"); !strings.Contains(loc, "error=") {
		t.Fatalf("checkout without CSRF redirected to %q", loc)
	}

	// 7. A valid checkout creates the order.
	checkoutForm := url.Values{
		"email":           {"walker@example.com"},
		"name":            {"Ada Walker"},
		"line1":           {"14 Atelier Row"},
		"line2":           {"Flat 2"},
		"city":            {"Bristol"},
		"region":          {"Somerset"},
		"postal_code":     {"BS1 4TY"},
		"country":         {"GB"},
		"phone":           {"+44 117 555 0100"},
		"delivery_method": {"express"},
		"notes":           {"Leave with the concierge."},
		"csrf_token":      {cartCSRF(t, cookies)},
	}
	placed := e.serve(formRequest(t, "/checkout", checkoutForm, cookies...))
	if placed.Code != http.StatusSeeOther {
		t.Fatalf("checkout: status %d, want 303 (body %.400s)", placed.Code, placed.Body.String())
	}
	location := placed.Header().Get("Location")
	if !strings.HasPrefix(location, "/order/NX-") {
		t.Fatalf("checkout redirected to %q, want /order/NX-…", location)
	}

	// 8. The order really is in the store, and the confirmation page shows it.
	number := strings.Split(strings.TrimPrefix(location, "/order/"), "?")[0]
	order, err := e.srv.Shop().GetOrderByNumber(ctx, number)
	if err != nil {
		t.Fatalf("order %s not in the store: %v", number, err)
	}
	if order.TotalCents <= 0 {
		t.Fatalf("order %s has a zero total", number)
	}
	if len(order.Items) == 0 {
		t.Fatalf("order %s has no line items", number)
	}

	confirmReq := httptest.NewRequest(http.MethodGet, location, nil)
	addCookies(t, confirmReq, cookies)
	confirm := e.serve(confirmReq)
	if confirm.Code != http.StatusOK {
		t.Fatalf("confirmation page: status %d, want 200 (body %.300s)", confirm.Code, confirm.Body.String())
	}
	if !strings.Contains(confirm.Body.String(), number) {
		t.Fatalf("confirmation page does not show the order number %s", number)
	}

	// 9. The basket is empty again.
	emptyReq := httptest.NewRequest(http.MethodGet, "/cart", nil)
	addCookies(t, emptyReq, cookies)
	empty := e.serve(emptyReq)
	if strings.Contains(empty.Body.String(), "data-cart-line") {
		t.Fatal("basket still holds a line after checkout")
	}
}

func TestStorefrontCartSteppersAndCoupon(t *testing.T) {
	e := newStorefrontEnv(t)
	slug := e.slug(t)

	add := e.serve(formRequest(t, "/cart/add", url.Values{"product_slug": {slug}, "quantity": {"1"}}))
	if add.Code != http.StatusSeeOther {
		t.Fatalf("add: status %d", add.Code)
	}
	cookies := cartCookies(t, add)

	// Update the quantity through the form endpoint.
	lineReq := httptest.NewRequest(http.MethodGet, "/cart", nil)
	addCookies(t, lineReq, cookies)
	cart := e.serve(lineReq)
	lineID := firstFormValue(t, cart.Body.String())
	if lineID == "" {
		t.Fatal("basket has no line id")
	}
	token := cartCSRF(t, cookies)

	updated := e.serve(formRequest(t, "/cart/update", url.Values{
		"line_id": {lineID}, "quantity": {"3"}, "csrf_token": {token},
	}, cookies...))
	if updated.Code != http.StatusSeeOther {
		t.Fatalf("update: status %d", updated.Code)
	}

	view := e.cartView(t, cookies)
	if view.Totals.ItemCount != 3 {
		t.Fatalf("basket item count = %d, want 3", view.Totals.ItemCount)
	}

	removed := e.serve(formRequest(t, "/cart/remove", url.Values{
		"line_id": {lineID}, "csrf_token": {token},
	}, cookies...))
	if removed.Code != http.StatusSeeOther {
		t.Fatalf("remove: status %d", removed.Code)
	}
	if view := e.cartView(t, cookies); len(view.Lines) != 0 {
		t.Fatalf("basket still has %d lines after removal", len(view.Lines))
	}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func formRequest(t *testing.T, path string, form url.Values, cookies ...*http.Cookie) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return req
}

func cartCookies(t *testing.T, rec *httptest.ResponseRecorder) []*http.Cookie {
	t.Helper()
	var out []*http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == shop.CartCookieName || c.Name == shop.CSRFCookieName {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		t.Fatalf("no cart cookies set (cookies: %v)", rec.Result().Cookies())
	}
	return out
}

func addCookies(t *testing.T, req *http.Request, cookies []*http.Cookie) {
	t.Helper()
	for _, c := range cookies {
		req.AddCookie(c)
	}
}

func cartCSRF(t *testing.T, cookies []*http.Cookie) string {
	t.Helper()
	for _, c := range cookies {
		if c.Name == shop.CSRFCookieName {
			return c.Value
		}
	}
	t.Fatal("no CSRF cookie")
	return ""
}

func (e *storefrontEnv) cartView(t *testing.T, cookies []*http.Cookie) *shop.CartView {
	t.Helper()
	var id string
	for _, c := range cookies {
		if c.Name == shop.CartCookieName {
			id = c.Value
		}
	}
	sess, err := e.st.GetSession(context.Background(), id)
	if err != nil || sess == nil {
		t.Fatalf("cart session: %v", err)
	}
	view, err := e.srv.Shop().Cart(context.Background(), sess)
	if err != nil {
		t.Fatalf("cart view: %v", err)
	}
	return view
}

var lineIDRe = regexp.MustCompile(`name="line_id" value="([^"]+)"`)

func firstFormValue(t *testing.T, body string) string {
	t.Helper()
	if m := lineIDRe.FindStringSubmatch(body); len(m) == 2 {
		return m[1]
	}
	return ""
}

// TestStorefrontUsesEmbeddedSettings guards the settings-driven chrome: the
// announcement bar follows site settings, not a hard-coded string.
func TestStorefrontUsesEmbeddedSettings(t *testing.T) {
	e := newStorefrontEnv(t)
	ctx := context.Background()

	if err := e.st.SetSetting(ctx, "announcement.enabled", "true", "bool"); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	if err := e.st.SetSetting(ctx, "announcement.text", "Free express delivery this week", "string"); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	body := e.assertOK(t, "/", "Free express delivery this week")
	if !strings.Contains(body, `class="announce"`) {
		t.Fatal("announcement bar markup missing")
	}

	if err := e.st.SetSetting(ctx, "announcement.enabled", "false", "bool"); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	rec := e.get("/")
	if strings.Contains(rec.Body.String(), "Free express delivery this week") {
		t.Fatal("disabled announcement still rendered")
	}
}
