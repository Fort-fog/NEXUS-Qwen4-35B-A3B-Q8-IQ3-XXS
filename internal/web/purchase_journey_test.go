package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"nexus/internal/shop"
	"nexus/internal/store"
)

// ---------------------------------------------------------------------------
// fixtures
// ---------------------------------------------------------------------------

// shopper drives the storefront the way a browser does: a cookie jar, real form
// posts and no automatic CSRF header, because the no-JavaScript forms are the
// path under test here.
type shopper struct {
	t      *testing.T
	srv    *Server
	cookie map[string]string
}

func newShopper(t *testing.T, srv *Server) *shopper {
	t.Helper()
	return &shopper{t: t, srv: srv, cookie: map[string]string{}}
}

// post submits a plain HTML form. token, when non-empty, is written into the
// csrf_token field exactly as the template would; an empty token means the form
// was rendered before the basket existed and carries no field at all.
func (s *shopper) post(path string, fields url.Values, token string) *httptest.ResponseRecorder {
	s.t.Helper()
	if token != "" {
		fields.Set("csrf_token", token)
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(fields.Encode()))
	s.t.Helper()
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "198.51.100.10:4321"
	s.attach(req)
	return s.send(req)
}

// get fetches a page with the jar attached.
func (s *shopper) get(path string) *httptest.ResponseRecorder {
	s.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "198.51.100.10:4321"
	s.attach(req)
	return s.send(req)
}

func (s *shopper) attach(req *http.Request) {
	s.t.Helper()
	var pairs []string
	for k, v := range s.cookie {
		pairs = append(pairs, k+"="+v)
	}
	if len(pairs) > 0 {
		req.Header.Set("Cookie", strings.Join(pairs, "; "))
	}
}

func (s *shopper) send(req *http.Request) *httptest.ResponseRecorder {
	s.t.Helper()
	rec := httptest.NewRecorder()
	s.srv.Handler().ServeHTTP(rec, req)
	for _, raw := range rec.Result().Header["Set-Cookie"] {
		part := strings.Split(raw, ";")[0]
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		if kv[1] == "" {
			delete(s.cookie, kv[0])
			continue
		}
		s.cookie[kv[0]] = kv[1]
	}
	return rec
}

// openBasket gives the shopper a real basket, the way the storefront's own
// bootstrap does on every page load: a page view deliberately does not, so the
// JSON read is what mints the session and hands out the token pair.
func openBasket(t *testing.T, s *shopper) {
	t.Helper()
	rec := s.get("/api/cart")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/cart = %d %s", rec.Code, rec.Body.String())
	}
	if s.token() == "" || s.cookie[shop.CartCookieName] == "" {
		t.Fatalf("the basket bootstrap issued no cookie pair: %v", s.cookie)
	}
}

// token returns the CSRF token the last rendered page would have carried.
func (s *shopper) token() string { return s.cookie[shop.CSRFCookieName] }

// csrfBounce reports whether the response threw the shopper out for CSRF.
func csrfBounce(rec *httptest.ResponseRecorder) bool {
	if rec.Code != http.StatusSeeOther && rec.Code != http.StatusFound {
		return false
	}
	loc := rec.Header().Get("Location")
	return strings.Contains(loc, "error=csrf")
}

// hiddenToken pulls the csrf_token field out of a rendered fragment, which is
// exactly what a no-JavaScript browser would submit.
func hiddenToken(t *testing.T, body string) string {
	t.Helper()
	re := regexp.MustCompile(`name="csrf_token"\s+value="([0-9a-f]+)"`)
	if m := re.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

// cardAddForm extracts the add-to-cart form of one product card, the markup a
// browser without JavaScript would post back.
func cardAddForm(t *testing.T, body, slug string) string {
	t.Helper()
	re := regexp.MustCompile(`<form class="quick-add"[\s\S]*?</form>`)
	for _, m := range re.FindAllString(body, -1) {
		if strings.Contains(m, `value="`+regexp.QuoteMeta(slug)+`"`) {
			return m
		}
	}
	t.Fatalf("no add-to-cart form rendered for %q", slug)
	return ""
}

func mustRedirect(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if rec.Code != http.StatusSeeOther && rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want a redirect (body: %.300s)", rec.Code, rec.Body.String())
	}
	return rec.Header().Get("Location")
}

// stockOf reads the live inventory row, not the rendered badge.
func stockOf(t *testing.T, st *store.Store, slug string) (int64, int) {
	t.Helper()
	p, err := st.GetProductBySlug(context.Background(), slug)
	if err != nil {
		t.Fatalf("GetProductBySlug(%q): %v", slug, err)
	}
	return p.ID, p.Stock
}

// movements returns the ledger rows of one product, newest first.
func movements(t *testing.T, st *store.Store, productID int64) []store.InventoryMovement {
	t.Helper()
	rows, err := st.ListStockMovements(context.Background(), productID, 50)
	if err != nil {
		t.Fatalf("ListStockMovements: %v", err)
	}
	return rows
}

// aProduct picks a seeded product with enough stock to sell.
func aProduct(t *testing.T, e *storefrontEnv) (string, int64, int) {
	t.Helper()
	for _, it := range e.items {
		if it.Stock >= 5 {
			id, stock := stockOf(t, e.st, it.Slug)
			return it.Slug, id, stock
		}
	}
	t.Fatal("no well-stocked product in the demo catalogue")
	return "", 0, 0
}

func checkoutFields(slug string, qty int) url.Values {
	return url.Values{
		"email":           {"journey@example.com"},
		"name":            {"Journey Tester"},
		"line1":           {"12 Test Way"},
		"city":            {"Bristol"},
		"region":          {"Avon"},
		"postal_code":     {"BS1 4TA"},
		"country":         {"GB"},
		"phone":           {"0117 555 0101"},
		"delivery_method": {store.DeliveryStandard},
		"product_slug":    {slug},
		"quantity":        {itoa(qty)},
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf []byte
	for n > 0 {
		buf = append([]byte{byte('0' + n%10)}, buf...)
		n /= 10
	}
	return string(buf)
}

// ---------------------------------------------------------------------------
// CSRF: the two write paths must agree
// ---------------------------------------------------------------------------

// TestCatalogCardFormIsNeverBouncedForCSRF is the regression the ticket asked
// for. A card is rendered before the basket exists, so its form carries no
// csrf_token field; the basket is minted by the first write. Demanding a token
// there bounced a real shopper to /cart?error=csrf and they could never buy.
func TestCatalogCardFormIsNeverBouncedForCSRF(t *testing.T) {
	e := newStorefrontEnv(t)
	slug, _, _ := aProduct(t, e)

	// A cold browser: no cookies at all.
	body := e.get("/").Body.String()
	form := cardAddForm(t, body, slug)
	if got := hiddenToken(t, form); got != "" {
		t.Fatalf("a cold page must not render a token, got %q", got)
	}

	rec := s2post(t, e, form, slug)
	if csrfBounce(rec) {
		t.Fatalf("the card form was bounced for CSRF: %s", rec.Header().Get("Location"))
	}
	if s := rec.Header().Get("Set-Cookie"); !strings.Contains(s, shop.CartCookieName) {
		t.Errorf("the write did not open a basket: %q", s)
	}
}

// s2post replays a captured form element as a browser would, keeping only the
// fields the markup actually contains.
func s2post(t *testing.T, e *storefrontEnv, form, slug string) *httptest.ResponseRecorder {
	t.Helper()
	s := newShopper(t, e.srv)
	fields := url.Values{}
	fieldRe := regexp.MustCompile(`name="([^"]+)"\s+value="([^"]*)"`)
	for _, m := range fieldRe.FindAllStringSubmatch(form, -1) {
		fields.Set(m[1], m[2])
	}
	if !fields.Has("product_slug") {
		fields.Set("product_slug", slug)
	}
	if !fields.Has("quantity") {
		fields.Set("quantity", "1")
	}
	return s.post("/cart/add", fields, "")
}

// TestProductPageFormIsNeverBouncedForCSRF covers the same defect on the detail
// page buy box.
func TestProductPageFormIsNeverBouncedForCSRF(t *testing.T) {
	e := newStorefrontEnv(t)
	slug, _, _ := aProduct(t, e)

	body := e.get("/p/" + slug).Body.String()
	if got := hiddenToken(t, body); got != "" {
		t.Fatalf("a cold product page must not render a token, got %q", got)
	}
	s := newShopper(t, e.srv)
	rec := s.post("/cart/add", url.Values{
		"product_slug": {slug}, "quantity": {"1"}, "next": {"stay"},
	}, "")
	if csrfBounce(rec) {
		t.Fatalf("the product form was bounced for CSRF: %s", rec.Header().Get("Location"))
	}
}

// TestBothWritePathsAgreeOnCSRF is the invariant the ticket demanded: for one
// shopper state the plain form post and the JSON API must reach the same
// verdict. They used to enforce different rules, so a basket that worked in one
// browser was refused in the other.
//
// Each case states the two carriers a browser can really produce: the readable
// cookie (which static/js/api.js prefers) and the token the page holds. They
// are never allowed to contradict each other, because cart.js keeps them in
// step — so a case where the cookie and the page disagree is not modelled.
func TestBothWritePathsAgreeOnCSRF(t *testing.T) {
	e := newStorefrontEnv(t)
	slug, _, _ := aProduct(t, e)

	cases := []struct {
		name string
		// prime opens a basket and reports the token the page would carry.
		prime func(t *testing.T, s *shopper) string
		// dropCookie simulates the readable twin going away.
		dropCookie bool
		// presented is the token the submission carries; "" means no field and
		// no header at all, which is what a cold card posts.
		presented  func(pageToken string) string
		wantBounce bool
	}{
		{
			name:      "cold browser, no token anywhere",
			prime:     func(t *testing.T, s *shopper) string { return "" },
			presented: func(string) string { return "" },
		},
		{
			name: "existing basket, token on both carriers",
			prime: func(t *testing.T, s *shopper) string {
				openBasket(t, s)
				return s.token()
			},
			presented: func(page string) string { return page },
		},
		{
			name: "existing basket, readable cookie lost",
			prime: func(t *testing.T, s *shopper) string {
				openBasket(t, s)
				return s.token()
			},
			dropCookie: true,
			presented:  func(page string) string { return page },
		},
		{
			name: "existing basket, no token presented",
			prime: func(t *testing.T, s *shopper) string {
				openBasket(t, s)
				return s.token()
			},
			dropCookie: true,
			presented:  func(string) string { return "" },
			wantBounce: true,
		},
		{
			name: "forged token on both carriers",
			prime: func(t *testing.T, s *shopper) string {
				openBasket(t, s)
				return strings.Repeat("a", 64)
			},
			dropCookie: true,
			presented:  func(string) string { return strings.Repeat("a", 64) },
			wantBounce: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// --- the plain form path -------------------------------------
			fs := newShopper(t, e.srv)
			pageToken := tc.prime(t, fs)
			if tc.dropCookie {
				delete(fs.cookie, shop.CSRFCookieName)
			}
			frec := fs.post("/cart/add", url.Values{
				"product_slug": {slug}, "quantity": {"1"}, "next": {"stay"},
			}, tc.presented(pageToken))
			formBounced := csrfBounce(frec)
			if formBounced != tc.wantBounce {
				t.Errorf("form path: bounced = %v (Location %q), want %v",
					formBounced, frec.Header().Get("Location"), tc.wantBounce)
			}

			// --- the JSON path, same shopper state -----------------------
			js := newShopper(t, e.srv)
			jsPage := tc.prime(t, js)
			if tc.dropCookie {
				delete(js.cookie, shop.CSRFCookieName)
			}
			jrec := js.jsonPost(t, "/api/cart/items",
				`{"product_slug":"`+slug+`","quantity":1}`, tc.presented(jsPage))
			jsonBounced := jrec.Code == http.StatusForbidden
			if jsonBounced != tc.wantBounce {
				t.Errorf("JSON path: rejected = %v (status %d), want %v",
					jsonBounced, jrec.Code, tc.wantBounce)
			}
			if formBounced != jsonBounced {
				t.Errorf("the two paths disagree: form bounced %v, JSON rejected %v",
					formBounced, jsonBounced)
			}
		})
	}
}

// jsonPost submits the JSON API the way static/js/api.js does: the readable
// cookie is the preferred carrier and the token the page holds is the fallback.
// An empty presented means neither carrier exists, so no header is sent.
func (s *shopper) jsonPost(t *testing.T, path, body, presented string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.10:4321"
	s.attach(req)
	token := presented
	if cookie := s.token(); cookie != "" {
		token = cookie
	}
	if token != "" {
		req.Header.Set("X-CSRF-Token", token)
	}
	return s.send(req)
}

// TestFormCSRFStillRejectsAForgedToken keeps the repair honest.
func TestFormCSRFStillRejectsAForgedToken(t *testing.T) {
	e := newStorefrontEnv(t)
	slug, id, stock := aProduct(t, e)

	s := newShopper(t, e.srv)
	openBasket(t, s) // a basket that already existed when the write arrived
	rec := s.post("/cart/add", url.Values{
		"product_slug": {slug}, "quantity": {"1"}, "next": {"stay"},
	}, strings.Repeat("a", 64))

	if !csrfBounce(rec) {
		t.Fatalf("a forged token was accepted: status %d Location %q", rec.Code, rec.Header().Get("Location"))
	}
	if _, after := stockOf(t, e.st, slug); after != stock {
		t.Errorf("a rejected write changed stock: %d, want %d", after, stock)
	}
	if rows := movements(t, e.st, id); len(rows) != 0 {
		t.Errorf("a rejected write wrote %d ledger rows, want 0", len(rows))
	}
}

// ---------------------------------------------------------------------------
// stock and the ledger
// ---------------------------------------------------------------------------

// TestCheckoutReservesStockInsideTheOrderTransaction walks a real form-post
// checkout and reads the database afterwards: the product must have lost
// exactly the ordered units and the ledger must say so, against the order.
func TestCheckoutReservesStockInsideTheOrderTransaction(t *testing.T) {
	e := newStorefrontEnv(t)
	slug, id, stock := aProduct(t, e)
	const qty = 3

	s := newShopper(t, e.srv)
	// Add to the basket through the plain form, exactly as a no-JS browser does.
	added := s.post("/cart/add", url.Values{
		"product_slug": {slug}, "quantity": {itoa(qty)}, "next": {"stay"},
	}, s.token())
	if csrfBounce(added) {
		t.Fatalf("add to basket was bounced: %s", added.Header().Get("Location"))
	}

	fields := checkoutFields(slug, qty)
	done := s.post("/checkout", fields, s.token())
	loc := mustRedirect(t, done)
	if !strings.HasPrefix(loc, "/order/NX-") {
		t.Fatalf("checkout redirected to %q, want the confirmation", loc)
	}

	number := strings.TrimPrefix(strings.Split(loc, "?")[0], "/order/")
	order, err := e.st.GetOrderByNumber(context.Background(), number)
	if err != nil {
		t.Fatalf("GetOrderByNumber(%q): %v", number, err)
	}

	after, afterStock := stockOf(t, e.st, slug)
	if afterStock != stock-qty {
		t.Fatalf("stock = %d, want %d (ordered %d of %d)", afterStock, stock-qty, qty, stock)
	}
	if after != id {
		t.Fatalf("stock was read for product %d, want %d", after, id)
	}

	rows := movements(t, e.st, id)
	if len(rows) == 0 {
		t.Fatal("the sale wrote no inventory_movements row")
	}
	top := rows[0]
	if top.OrderID == nil || *top.OrderID != order.ID {
		t.Fatalf("ledger row is not tied to the order: %+v (order %d)", top, order.ID)
	}
	if top.Delta != -qty {
		t.Errorf("ledger delta = %d, want %d", top.Delta, -qty)
	}
	if top.StockBefore != stock {
		t.Errorf("stock_before = %d, want %d", top.StockBefore, stock)
	}
	if top.StockAfter != stock-qty {
		t.Errorf("stock_after = %d, want %d", top.StockAfter, stock-qty)
	}
	if top.StockBefore-top.Delta != top.StockAfter && top.StockBefore+top.Delta != top.StockAfter {
		t.Errorf("ledger does not balance: %+v", top)
	}

	// The confirmation page must show the same order the database holds.
	page := s.get(loc).Body.String()
	if !strings.Contains(page, number) {
		t.Errorf("the confirmation does not show order %s", number)
	}
	if !strings.Contains(page, "journey@example.com") {
		t.Error("the confirmation does not show the customer email")
	}
}

// TestOversoldCheckoutLeavesStockUntouched is the other half of the reservation
// rule: when the basket promises more than the warehouse holds, the order must
// fail as a unit and the inventory must not move at all.
func TestOversoldCheckoutLeavesStockUntouched(t *testing.T) {
	e := newStorefrontEnv(t)
	slug, id, _ := aProduct(t, e)

	s := newShopper(t, e.srv)
	// Two units are perfectly ordinary at this point.
	if rec := s.post("/cart/add", url.Values{
		"product_slug": {slug}, "quantity": {"2"}, "next": {"stay"},
	}, s.token()); csrfBounce(rec) {
		t.Fatalf("add to basket was bounced: %s", rec.Header().Get("Location"))
	}

	// The warehouse then loses the stock behind the basket's back — the exact
	// race a sale on another channel creates.
	setStock(t, e.st, id, 1)
	_, before := stockOf(t, e.st, slug)
	if before != 1 {
		t.Fatalf("fixture stock = %d, want 1", before)
	}

	rec := s.post("/checkout", checkoutFields(slug, 2), s.token())
	if rec.Code == http.StatusSeeOther && strings.HasPrefix(rec.Header().Get("Location"), "/order/NX-") {
		t.Fatalf("an oversold basket was checked out: %s", rec.Header().Get("Location"))
	}

	_, after := stockOf(t, e.st, slug)
	if after != before {
		t.Errorf("a failed checkout moved stock from %d to %d", before, after)
	}
	for _, row := range movements(t, e.st, id) {
		if row.Reason == "order" || row.OrderID != nil {
			t.Errorf("a failed checkout wrote an order ledger row: %+v", row)
		}
	}
}

// TestCheckoutIsIdempotentUnderDoubleSubmit makes sure the repair did not turn
// the checkout into a button that can be pressed twice: a second submit with
// the same basket must not sell the stock a second time.
func TestCheckoutIsIdempotentUnderDoubleSubmit(t *testing.T) {
	e := newStorefrontEnv(t)
	slug, _, stock := aProduct(t, e)

	s := newShopper(t, e.srv)
	s.post("/cart/add", url.Values{
		"product_slug": {slug}, "quantity": {"2"}, "next": {"stay"},
	}, "")

	first := s.post("/checkout", checkoutFields(slug, 2), s.token())
	mustRedirect(t, first)
	_, afterFirst := stockOf(t, e.st, slug)
	if afterFirst != stock-2 {
		t.Fatalf("stock after the first checkout = %d, want %d", afterFirst, stock-2)
	}

	second := s.post("/checkout", checkoutFields(slug, 2), s.token())
	if second.Code == http.StatusSeeOther && strings.HasPrefix(second.Header().Get("Location"), "/order/NX-") {
		t.Errorf("the basket survived a completed checkout: %s", second.Header().Get("Location"))
	}
	_, afterSecond := stockOf(t, e.st, slug)
	if afterSecond != afterFirst {
		t.Errorf("the second submit sold stock again: %d then %d", afterFirst, afterSecond)
	}
}
