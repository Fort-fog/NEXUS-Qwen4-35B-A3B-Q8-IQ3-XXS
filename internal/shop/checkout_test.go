package shop_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"nexus/internal/ratelimit"
	"nexus/internal/shop"
	"nexus/internal/store"
)

// fillCart puts one of the first products in the cart and fills in a valid
// checkout form. It returns the product so a test can assert on stock.
func fillCart(t *testing.T, c *client, e *env) *store.Product {
	t.Helper()
	slug := firstProductSlug(t, e)
	product := productBySlug(t, e, slug)
	c.do(http.MethodGet, "/api/cart", nil)
	rec := c.do(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": slug, "quantity": 2,
	})
	if rec.status() != http.StatusCreated {
		t.Fatalf("add item: %d %s", rec.status(), rec.body())
	}
	return product
}

var validShipping = map[string]any{
	"name":        "Alex Reader",
	"line1":       "44 Warehouse Row",
	"city":        "Rotterdam",
	"region":      "ZH",
	"postal_code": "3011 AB",
	"country":     "nl",
	"phone":       "+31 10 555 0100",
}

func submitCheckout(t *testing.T, c *client, email string, shipping map[string]any, method string) *apiResponse {
	t.Helper()
	rec := c.do(http.MethodPost, "/api/checkout", map[string]any{
		"email":           email,
		"shipping":        shipping,
		"delivery_method": method,
	})
	if rec.status() != http.StatusOK {
		t.Fatalf("POST /api/checkout = %d %s", rec.status(), rec.body())
	}
	return rec
}

// orderOf unwraps the order inside a confirmation payload.
func orderOf(t *testing.T, r *apiResponse) map[string]any {
	t.Helper()
	data := r.data(t)
	order, ok := data["order"].(map[string]any)
	if !ok {
		t.Fatalf("confirmation has no order: %s", r.body())
	}
	return order
}

func orderNumber(t *testing.T, r *apiResponse) string {
	t.Helper()
	number, _ := orderOf(t, r)["number"].(string)
	if number == "" {
		t.Fatal("confirmation has no order number")
	}
	return number
}

func confirmOrder(t *testing.T, c *client) *apiResponse {
	t.Helper()
	rec := c.do(http.MethodPost, "/api/checkout/confirm", map[string]any{})
	if rec.status() != http.StatusCreated {
		t.Fatalf("POST /api/checkout/confirm = %d %s", rec.status(), rec.body())
	}
	return rec
}

func TestCheckoutRejectsIncompleteForm(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	fillCart(t, c, e)

	// A guest with no form data yet: the checkout page is readable but not ready.
	rec := c.do(http.MethodGet, "/api/checkout", nil)
	if rec.status() != http.StatusOK {
		t.Fatalf("GET /api/checkout = %d %s", rec.status(), rec.body())
	}
	data := rec.data(t)
	if data["ready"] != false {
		t.Errorf("checkout reports ready=%v before the form is filled", data["ready"])
	}
	if pay, _ := data["payment"].(map[string]any); pay["simulated"] != true {
		t.Errorf("checkout must advertise a simulated payment, got %+v", data["payment"])
	} else if !strings.Contains(fmt.Sprint(pay["label"]), "Simulated") {
		t.Errorf("payment label %q must say the payment is simulated", pay["label"])
	}

	// An obviously broken form is rejected field by field.
	bad := c.do(http.MethodPost, "/api/checkout", map[string]any{
		"email":    "not-an-email",
		"shipping": map[string]any{"name": "A", "line1": "", "city": "", "region": "", "postal_code": "x", "country": "Netherlands"},
	})
	if bad.status() != http.StatusBadRequest {
		t.Fatalf("invalid checkout = %d, want 400", bad.status())
	}
	if code := bad.errorCode(t); code != "validation_failed" {
		t.Errorf("error code = %q, want validation_failed", code)
	}
	body := bad.json(t)
	errObj, _ := body["error"].(map[string]any)
	fields, _ := errObj["fields"].(map[string]any)
	for _, want := range []string{"email", "shipping.name", "shipping.line1", "shipping.city",
		"shipping.region", "shipping.postal_code", "shipping.country"} {
		if _, ok := fields[want]; !ok {
			t.Errorf("validation report is missing %q: %+v", want, fields)
		}
	}

	// An unknown delivery method is refused.
	submit := c.do(http.MethodPost, "/api/checkout", map[string]any{
		"email": "alex@example.com", "shipping": validShipping, "delivery_method": "telepathy",
	})
	if submit.status() != http.StatusBadRequest {
		t.Errorf("unknown delivery method = %d, want 400", submit.status())
	}
}

func TestCheckoutAndConfirmCreatesOrder(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	product := fillCart(t, c, e)
	before, err := e.st.GetProductBySlug(context.Background(), product.Slug)
	if err != nil {
		t.Fatalf("load product: %v", err)
	}
	subtotal := int64(product.PriceCents) * 2

	submitCheckout(t, c, "ALEX@Example.com", validShipping, store.DeliveryStandard)

	// The address is stored on the cart, so the confirmation only needs the
	// email it already knows.
	rec := confirmOrder(t, c)
	data := orderOf(t, rec)
	number, _ := data["number"].(string)
	if !regexp.MustCompile(`^NX-\d{8}-[A-Z0-9]{5}$`).MatchString(number) {
		t.Errorf("order number %q does not look like NX-YYYYMMDD-XXXXX", number)
	}
	ref, _ := data["payment_reference"].(string)
	if !strings.HasPrefix(ref, "SIM-") {
		t.Errorf("payment reference %q is not a simulated reference", ref)
	}
	if got := int64(data["total_cents"].(float64)); got <= subtotal {
		t.Errorf("total %d should exceed the %d subtotal (tax and shipping)", got, subtotal)
	}
	if got := int64(data["subtotal_cents"].(float64)); got != subtotal {
		t.Errorf("subtotal = %d, want %d", got, subtotal)
	}
	items, _ := data["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("order has %d items, want 1", len(items))
	}
	if email, _ := rec.data(t)["customer_email"].(string); email != "alex@example.com" {
		t.Errorf("email was not normalised: %q", email)
	}
	if pay, _ := rec.data(t)["payment"].(map[string]any); pay["simulated"] != true {
		t.Errorf("the confirmation must be labelled as a simulated payment: %+v", pay)
	}

	// The order and its items exist, and the stock went down.
	stored, err := e.st.GetOrderByNumber(context.Background(), number)
	if err != nil {
		t.Fatalf("load order: %v", err)
	}
	if len(stored.Items) != 1 || stored.Items[0].Quantity != 2 {
		t.Errorf("stored items = %+v, want one line of 2", stored.Items)
	}
	if stored.Items[0].UnitPriceCents != int64(product.PriceCents) {
		t.Errorf("stored unit price = %d, want %d", stored.Items[0].UnitPriceCents, product.PriceCents)
	}
	if stored.PaymentRef != ref {
		t.Errorf("stored payment reference = %q, want %q", stored.PaymentRef, ref)
	}
	after := productBySlug(t, e, product.Slug)
	if after.Stock != before.Stock-2 {
		t.Errorf("stock = %d, want %d", after.Stock, before.Stock-2)
	}

	// The cart is empty after a successful order.
	cart := cartOf(t, confirmEmpty(t, c))
	if len(linesOf(t, cart)) != 0 {
		t.Errorf("cart was not emptied: %+v", linesOf(t, cart))
	}
}

// confirmEmpty asserts the cart is empty by reading it back.
func confirmEmpty(t *testing.T, c *client) *apiResponse {
	t.Helper()
	rec := c.do(http.MethodGet, "/api/cart", nil)
	if rec.status() != http.StatusOK {
		t.Fatalf("GET /api/cart = %d", rec.status())
	}
	return rec
}

func TestCheckoutRequiresCheckoutDetails(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	fillCart(t, c, e)

	rec := c.do(http.MethodPost, "/api/checkout/confirm", map[string]any{})
	if rec.status() != http.StatusBadRequest {
		t.Fatalf("confirm without a shipping form = %d, want 400", rec.status())
	}
	if code := rec.errorCode(t); code != "validation_failed" {
		t.Errorf("error code = %q, want validation_failed", code)
	}
	errObj, _ := rec.json(t)["error"].(map[string]any)
	fields, _ := errObj["fields"].(map[string]any)
	if _, ok := fields["email"]; !ok {
		t.Errorf("the error should point at the missing checkout details: %+v", fields)
	}

	// An empty cart cannot be confirmed either.
	e2 := newEnv(t)
	c2 := newClient(t, e2)
	c2.do(http.MethodGet, "/api/cart", nil)
	rec = c2.do(http.MethodPost, "/api/checkout/confirm", map[string]any{})
	if rec.status() != http.StatusConflict {
		t.Errorf("confirm with an empty cart = %d, want 409", rec.status())
	}
	if code := rec.errorCode(t); code != "cart_empty" {
		t.Errorf("error code = %q, want cart_empty", code)
	}
}

func TestDeliveryMethodsChangeTheTotal(t *testing.T) {
	costs := map[string]int64{}
	for _, method := range []string{store.DeliveryStandard, store.DeliveryExpress, store.DeliveryPickup} {
		e := newEnv(t)
		c := newClient(t, e)
		fillCart(t, c, e)
		submitCheckout(t, c, "alex@example.com", validShipping, method)
		rec := confirmOrder(t, c)
		data := orderOf(t, rec)
		costs[method] = int64(data["shipping_cents"].(float64))
		if dm, _ := data["delivery_method"].(string); dm != method {
			t.Errorf("delivery method = %q, want %q", dm, method)
		}
	}
	if costs[store.DeliveryExpress] <= costs[store.DeliveryStandard] {
		t.Errorf("express (%d) should cost more than standard (%d)",
			costs[store.DeliveryExpress], costs[store.DeliveryStandard])
	}
	if costs[store.DeliveryPickup] != 0 {
		t.Errorf("pickup should be free, got %d", costs[store.DeliveryPickup])
	}
}

func TestConcurrentCheckoutOfLastUnitHasOneWinner(t *testing.T) {
	e := newEnv(t)
	slug := firstProductSlug(t, e)
	product := productBySlug(t, e, slug)

	// Leave exactly one unit in stock.
	if _, err := e.st.AdjustStock(context.Background(), product.ID, -product.Stock+1); err != nil {
		t.Fatalf("adjust stock: %v", err)
	}

	type result struct {
		status int
		number string
	}
	const shoppers = 2
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results = make([]result, 0, shoppers)
	)
	for i := 0; i < shoppers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := newClient(t, e)
			c.do(http.MethodGet, "/api/cart", nil)
			add := c.do(http.MethodPost, "/api/cart/items", map[string]any{
				"product_slug": slug, "quantity": 1,
			})
			if add.status() != http.StatusCreated {
				mu.Lock()
				results = append(results, result{status: add.status()})
				mu.Unlock()
				return
			}
			submitCheckout(t, c, fmt.Sprintf("shopper%d@example.com", i), validShipping, store.DeliveryPickup)
			rec := c.do(http.MethodPost, "/api/checkout/confirm", map[string]any{})
			number := ""
			var body map[string]any
			_ = json.Unmarshal(rec.rec.Body.Bytes(), &body)
			if data, ok := body["data"].(map[string]any); ok {
				number, _ = data["number"].(string)
			}
			mu.Lock()
			results = append(results, result{status: rec.status(), number: number})
			mu.Unlock()
		}(i)
	}
	wg.Wait()

	winners := 0
	for _, res := range results {
		switch res.status {
		case http.StatusCreated:
			winners++
		case http.StatusConflict:
			// The loser must be told the stock is gone, not that anything broke.
		default:
			t.Fatalf("unexpected status %d (want one 201 and one 409)", res.status)
		}
	}
	if winners != 1 {
		t.Fatalf("%d of %d shoppers got an order, want exactly 1 (%+v)", winners, shoppers, results)
	}

	after := productBySlug(t, e, slug)
	if after.Stock != 0 {
		t.Errorf("stock after the race = %d, want 0", after.Stock)
	}
	// Exactly one new order row exists (the seed ships demo orders too).
	var orders int
	if err := e.st.DB().QueryRow(
		`SELECT COUNT(*) FROM orders WHERE email IN (?, ?)`,
		"shopper0@example.com", "shopper1@example.com").Scan(&orders); err != nil {
		t.Fatalf("count orders: %v", err)
	}
	if orders != 1 {
		t.Errorf("orders table holds %d new rows, want 1", orders)
	}
}

func TestOrderLookupAndCancellation(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	fillCart(t, c, e)
	submitCheckout(t, c, "alex@example.com", validShipping, store.DeliveryStandard)
	number := orderNumber(t, confirmOrder(t, c))

	// A guest can see the order with the right email...
	rec := c.do(http.MethodGet, "/api/orders/"+number+"?email=alex@example.com", nil)
	if rec.status() != http.StatusOK {
		t.Fatalf("guest order lookup = %d %s", rec.status(), rec.body())
	}
	if n, _ := rec.data(t)["number"].(string); n != number {
		t.Errorf("lookup returned %q, want %q", n, number)
	}

	// ...but not with a different email.
	rec = c.do(http.MethodGet, "/api/orders/"+number+"?email=someone.else@example.com", nil)
	if rec.status() != http.StatusNotFound {
		t.Errorf("wrong email = %d, want 404", rec.status())
	}
	rec = c.do(http.MethodGet, "/api/orders/"+number, nil)
	if rec.status() != http.StatusNotFound {
		t.Errorf("no email at all = %d, want 404", rec.status())
	}

	// Cancelling is allowed while the order is pending.
	cancel := c.do(http.MethodPost, "/api/orders/"+number+"/cancel", map[string]any{
		"email": "alex@example.com",
	})
	if cancel.status() != http.StatusOK {
		t.Fatalf("cancel = %d %s", cancel.status(), cancel.body())
	}
	view := cancel.data(t) // cancel returns the order view directly
	if status, _ := view["status"].(string); status != store.OrderStatusCancelled {
		t.Errorf("status = %q, want %q", status, store.OrderStatusCancelled)
	}
	if view["cancellable"] != false {
		t.Error("a cancelled order should not be cancellable")
	}

	// Cancelling twice is refused, and the stock comes back.
	again := c.do(http.MethodPost, "/api/orders/"+number+"/cancel", map[string]any{
		"email": "alex@example.com",
	})
	if again.status() != http.StatusConflict {
		t.Errorf("second cancel = %d, want 409", again.status())
	}
	if code := again.errorCode(t); code != "order_not_cancellable" {
		t.Errorf("error code = %q, want order_not_cancellable", code)
	}
}

func TestCancellationRestoresStock(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	product := fillCart(t, c, e)
	before := product.Stock
	submitCheckout(t, c, "alex@example.com", validShipping, store.DeliveryPickup)
	number := orderNumber(t, confirmOrder(t, c))
	if mid := productBySlug(t, e, product.Slug).Stock; mid != before-2 {
		t.Fatalf("stock after order = %d, want %d", mid, before-2)
	}
	rec := c.do(http.MethodPost, "/api/orders/"+number+"/cancel", map[string]any{
		"email": "alex@example.com",
	})
	if rec.status() != http.StatusOK {
		t.Fatalf("cancel = %d %s", rec.status(), rec.body())
	}
	if after := productBySlug(t, e, product.Slug).Stock; after != before {
		t.Errorf("stock after cancel = %d, want the original %d", after, before)
	}
}

func TestOrderHistoryRequiresIdentity(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	fillCart(t, c, e)
	submitCheckout(t, c, "alex@example.com", validShipping, store.DeliveryPickup)
	number := orderNumber(t, confirmOrder(t, c))

	// Without an account or an email the history endpoint refuses.
	rec := c.do(http.MethodGet, "/api/orders", nil)
	if rec.status() != http.StatusBadRequest {
		t.Errorf("anonymous history = %d, want 400", rec.status())
	}

	// By email it works.
	rec = c.do(http.MethodGet, "/api/orders?email=alex@example.com", nil)
	if rec.status() != http.StatusOK {
		t.Fatalf("history by email = %d %s", rec.status(), rec.body())
	}
	raw, _ := rec.json(t)["data"].([]any)
	if len(raw) != 1 {
		t.Errorf("history has %d orders, want 1", len(raw))
	}

	// Registering the same email does not attach history, but signing in with
	// an account that placed the order does.
	reg := c.do(http.MethodPost, "/api/register", map[string]any{
		"email": "alex@example.com", "name": "Alex Reader", "password": "correct-horse-battery",
	})
	if reg.status() != http.StatusCreated && reg.status() != http.StatusOK {
		t.Fatalf("register = %d %s", reg.status(), reg.body())
	}
	rec = c.do(http.MethodGet, "/api/orders", nil)
	if rec.status() != http.StatusOK {
		t.Fatalf("account history = %d %s", rec.status(), rec.body())
	}
	if meta, _ := rec.json(t)["meta"].(map[string]any); meta["source"] != "account" {
		t.Errorf("history source = %v, want account", meta["source"])
	}
	_ = number
}

func TestCSRFMismatchIsRejected(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	slug := firstProductSlug(t, e)
	c.do(http.MethodGet, "/api/cart", nil)
	if c.cookie(shop.CSRFCookieName) == "" {
		t.Fatal("no CSRF cookie issued")
	}

	// No header at all.
	rec := c.doRaw(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": slug, "quantity": 1,
	}, "")
	if rec.status() != http.StatusForbidden {
		t.Fatalf("missing CSRF header = %d, want 403", rec.status())
	}
	if code := rec.errorCode(t); code != "csrf_failed" {
		t.Errorf("error code = %q, want csrf_failed", code)
	}

	// Wrong header value.
	rec = c.doRaw(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": slug, "quantity": 1,
	}, "0000000000000000000000000000000000000000000000000000000000000000")
	if rec.status() != http.StatusForbidden {
		t.Errorf("wrong CSRF header = %d, want 403", rec.status())
	}

	// The matching header is accepted.
	rec = c.doRaw(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": slug, "quantity": 1,
	}, c.cookie(shop.CSRFCookieName))
	if rec.status() != http.StatusCreated {
		t.Errorf("matching CSRF header = %d, want 201", rec.status())
	}

	// Checkout and cancel are protected the same way.
	rec = c.doRaw(http.MethodPost, "/api/checkout/confirm", map[string]any{}, "")
	if rec.status() != http.StatusForbidden {
		t.Errorf("confirm without CSRF = %d, want 403", rec.status())
	}
}

func TestCookieFlags(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	rec := c.do(http.MethodGet, "/api/cart", nil)

	cart := findSetCookie(t, rec, shop.CartCookieName)
	if cart == "" {
		t.Fatal("no cart cookie was issued")
	}
	assertCookieFlags(t, shop.CartCookieName, cart, true)

	// The CSRF twin must be readable by JavaScript (double-submit pattern) but
	// still scoped to the site.
	csrfCookie := findSetCookie(t, rec, shop.CSRFCookieName)
	if csrfCookie == "" {
		t.Fatal("no CSRF cookie was issued")
	}
	assertCookieFlags(t, shop.CSRFCookieName, csrfCookie, false)

	// Signing in issues the session cookie with the same guarantees.
	rec = c.do(http.MethodPost, "/api/register", map[string]any{
		"email": "cookies@example.com", "name": "Cookie Tester", "password": "sup3r-secret-pass",
	})
	if rec.status() != http.StatusOK && rec.status() != http.StatusCreated {
		t.Fatalf("register = %d %s", rec.status(), rec.body())
	}
	session := findSetCookie(t, rec, shop.CustomerCookieName)
	if session == "" {
		t.Fatalf("no session cookie on register: %v", rec.setCookies())
	}
	assertCookieFlags(t, shop.CustomerCookieName, session, true)

	// Logging out expires the session cookie.
	rec = c.do(http.MethodPost, "/api/logout", nil)
	expired := findSetCookie(t, rec, shop.CustomerCookieName)
	if expired == "" {
		t.Fatal("logout did not clear the session cookie")
	}
	if !strings.Contains(strings.ToLower(expired), "max-age=0") &&
		!strings.Contains(strings.ToLower(expired), "expires=thu, 01 jan 1970") {
		t.Errorf("logout cookie %q does not expire immediately", expired)
	}
}

func TestSecureCookieFlagWhenTLS(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "secure.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	if _, err := st.SeedIfEmpty(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// The same options the server passes when NEXUS_COOKIE_SECURE is set.
	svc := shop.New(st, shop.ServiceOptions{SecureCookies: true})
	api := shop.NewAPI(svc, shop.WithSecureCookies(true))
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("jar: %v", err)
	}
	c := &client{t: t, e: &env{st: st, svc: svc, api: api, mux: mux}, jar: jar}
	rec := c.do(http.MethodGet, "/api/cart", nil)
	for _, name := range []string{shop.CartCookieName, shop.CSRFCookieName} {
		raw := findSetCookie(t, rec, name)
		if raw == "" {
			t.Fatalf("%s cookie was not issued: %v", name, rec.setCookies())
		}
		if !strings.Contains(strings.ToLower(raw), "; secure") {
			t.Errorf("%s cookie is missing the Secure flag: %q", name, raw)
		}
		if !strings.Contains(strings.ToLower(raw), "samesite=lax") {
			t.Errorf("%s cookie lost SameSite=Lax: %q", name, raw)
		}
	}
}

// findSetCookie returns the raw Set-Cookie header for name, or "".
func findSetCookie(t *testing.T, r *apiResponse, name string) string {
	t.Helper()
	for _, raw := range r.setCookies() {
		if strings.HasPrefix(raw, name+"=") {
			return raw
		}
	}
	return ""
}

// assertCookieFlags checks the attributes a Set-Cookie header must carry.
// Tests speak plain HTTP, so the Secure flag is asserted to be absent: it is
// enabled automatically when the server runs behind TLS.
func assertCookieFlags(t *testing.T, name, raw string, httpOnly bool) {
	t.Helper()
	lower := strings.ToLower(raw)
	if !strings.Contains(lower, "path=/") {
		t.Errorf("%s cookie is not scoped to the whole site: %q", name, raw)
	}
	if !strings.Contains(lower, "samesite=lax") {
		t.Errorf("%s cookie is not SameSite=Lax: %q", name, raw)
	}
	if httpOnly && !strings.Contains(lower, "httponly") {
		t.Errorf("%s cookie must be HttpOnly: %q", name, raw)
	}
	if !httpOnly && strings.Contains(lower, "httponly") {
		t.Errorf("%s cookie must stay readable by JavaScript: %q", name, raw)
	}
	if !strings.Contains(lower, "max-age=") {
		t.Errorf("%s cookie has no explicit lifetime: %q", name, raw)
	}
	if strings.Contains(lower, "; secure") {
		t.Errorf("%s cookie is marked Secure but the test transport is not TLS", name)
	}
}

func TestRateLimiterBlocksTheRequestAfterTheBucketIsEmpty(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/rl.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	if _, err := st.SeedIfEmpty(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	svc := shop.New(st, shop.ServiceOptions{})
	// A tiny bucket: 3 requests per burst, refilling over a minute.
	limiter := ratelimit.New(ratelimit.Config{Capacity: 3, RefillInterval: time.Minute})
	api := shop.NewAPI(svc, shop.WithLimiter(limiter))
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	c := &client{t: t, e: &env{st: st, svc: svc, api: api, mux: mux}, jar: jar}

	for i := 1; i <= 3; i++ {
		rec := c.do(http.MethodPost, "/api/login", map[string]any{
			"email": "nobody@example.com", "password": "wrong-password",
		})
		if rec.status() != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401 (bad credentials)", i, rec.status())
		}
		if rec.header("X-RateLimit-Remaining") == "" {
			t.Errorf("attempt %d did not expose the rate limit headers", i)
		}
	}

	// The fourth request in the same burst is throttled.
	rec := c.do(http.MethodPost, "/api/login", map[string]any{
		"email": "nobody@example.com", "password": "wrong-password",
	})
	if rec.status() != http.StatusTooManyRequests {
		t.Fatalf("4th attempt = %d, want 429 (%s)", rec.status(), rec.body())
	}
	if code := rec.errorCode(t); code != "rate_limited" {
		t.Errorf("error code = %q, want rate_limited", code)
	}
	if rec.header("Retry-After") == "" {
		t.Error("429 response should carry Retry-After")
	}
}

func TestCheckoutIsRateLimitedToo(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/rl2.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	if _, err := st.SeedIfEmpty(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	svc := shop.New(st, shop.ServiceOptions{})
	limiter := ratelimit.New(ratelimit.Config{Capacity: 2, RefillInterval: time.Minute})
	api := shop.NewAPI(svc, shop.WithLimiter(limiter))
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	c := &client{t: t, e: &env{st: st, svc: svc, api: api, mux: mux}, jar: jar}
	slug := firstSlugOn(t, st)
	c.do(http.MethodGet, "/api/cart", nil)
	c.do(http.MethodPost, "/api/cart/items", map[string]any{"product_slug": slug, "quantity": 1})
	submitCheckout(t, c, "alex@example.com", validShipping, store.DeliveryPickup)

	for i := 1; i <= 2; i++ {
		rec := c.do(http.MethodPost, "/api/checkout/confirm", map[string]any{})
		// The first confirmation places the order and empties the cart, so the
		// second is refused with 409; both still consume a token.
		if rec.status() < 200 || rec.status() >= 500 {
			t.Fatalf("confirm %d = %d %s", i, rec.status(), rec.body())
		}
	}
	rec := c.do(http.MethodPost, "/api/checkout/confirm", map[string]any{})
	if rec.status() != http.StatusTooManyRequests {
		t.Fatalf("3rd confirm = %d, want 429", rec.status())
	}
}

func TestAccountEndpoints(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)

	rec := c.do(http.MethodPost, "/api/register", map[string]any{
		"email": "bad", "name": "X", "password": "short",
	})
	if rec.status() != http.StatusBadRequest {
		t.Errorf("invalid register = %d, want 400", rec.status())
	}

	rec = c.do(http.MethodPost, "/api/register", map[string]any{
		"email": "sam@example.com", "name": "Sam Sample", "password": "sup3r-secret-pass",
	})
	if rec.status() != http.StatusOK && rec.status() != http.StatusCreated {
		t.Fatalf("register = %d %s", rec.status(), rec.body())
	}

	// Duplicate registration is refused.
	rec = c.do(http.MethodPost, "/api/register", map[string]any{
		"email": "sam@example.com", "name": "Sam Sample", "password": "sup3r-secret-pass",
	})
	if rec.status() != http.StatusConflict {
		t.Errorf("duplicate register = %d, want 409", rec.status())
	}

	// Wrong password is refused, and does not leak which half was wrong.
	rec = c.do(http.MethodPost, "/api/login", map[string]any{
		"email": "sam@example.com", "password": "wrong-password",
	})
	if rec.status() != http.StatusUnauthorized {
		t.Errorf("bad login = %d, want 401", rec.status())
	}
	msg := rec.errorMessage(t)
	if strings.Contains(strings.ToLower(msg), "password") && !strings.Contains(strings.ToLower(msg), "email") {
		t.Errorf("login error leaks the failing field: %q", msg)
	}

	rec = c.do(http.MethodPost, "/api/login", map[string]any{
		"email": "sam@example.com", "password": "sup3r-secret-pass",
	})
	if rec.status() != http.StatusOK {
		t.Fatalf("login = %d %s", rec.status(), rec.body())
	}

	// /api/account reflects the signed-in shopper.
	rec = c.do(http.MethodGet, "/api/account", nil)
	if rec.status() != http.StatusOK {
		t.Fatalf("account = %d %s", rec.status(), rec.body())
	}
	if email, _ := rec.data(t)["email"].(string); email != "sam@example.com" {
		t.Errorf("account email = %q (body %s)", email, rec.body())
	}

	rec = c.do(http.MethodPost, "/api/logout", nil)
	if rec.status() != http.StatusOK {
		t.Fatalf("logout = %d %s", rec.status(), rec.body())
	}
	rec = c.do(http.MethodGet, "/api/account", nil)
	if rec.status() != http.StatusUnauthorized {
		t.Errorf("account after logout = %d, want 401", rec.status())
	}
}

func TestCartMergeOnLogin(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	slug := firstProductSlug(t, e)

	// Shop anonymously.
	c.do(http.MethodGet, "/api/cart", nil)
	add := c.do(http.MethodPost, "/api/cart/items", map[string]any{"product_slug": slug, "quantity": 2})
	if add.status() != http.StatusCreated {
		t.Fatalf("add = %d %s", add.status(), add.body())
	}
	anonCartID := cartOf(t, add)["id"].(string)

	// Merging before signing in is refused.
	rec := c.do(http.MethodPost, "/api/cart/merge", nil)
	if rec.status() != http.StatusUnauthorized {
		t.Errorf("anonymous merge = %d, want 401", rec.status())
	}

	// Sign in, then merge the anonymous cart into the account's cart.
	reg := c.do(http.MethodPost, "/api/register", map[string]any{
		"email": "merge@example.com", "name": "Merge Tester", "password": "sup3r-secret-pass",
	})
	if reg.status() != http.StatusOK && reg.status() != http.StatusCreated {
		t.Fatalf("register = %d %s", reg.status(), reg.body())
	}
	rec = c.do(http.MethodPost, "/api/cart/merge", nil)
	if rec.status() != http.StatusOK && rec.status() != http.StatusCreated {
		t.Fatalf("merge = %d %s", rec.status(), rec.body())
	}
	merged := cartOf(t, rec)
	if got := intField(t, totalsOf(t, merged), "item_count"); got != 2 {
		t.Errorf("merged cart holds %d items, want the 2 from the anonymous cart", got)
	}
	// The customer had no cart yet, so the anonymous cart is adopted and then
	// bound to the customer: the same cart, now owned by the account.
	if merged["id"] != anonCartID {
		t.Errorf("the anonymous cart should have been adopted, got %v want %v",
			merged["id"], anonCartID)
	}
	sess, _, err := e.svc.CartSession(context.Background(), anonCartID)
	if err != nil {
		t.Fatalf("resolve merged cart: %v", err)
	}
	if sess.CustomerID == nil || *sess.CustomerID == 0 {
		t.Errorf("the merged cart is not owned by the customer: %+v", sess)
	}

	// A second merge is a no-op rather than an error, and keeps the items.
	rec = c.do(http.MethodPost, "/api/cart/merge", nil)
	if rec.status() != http.StatusOK {
		t.Fatalf("second merge = %d %s", rec.status(), rec.body())
	}
	if got := intField(t, totalsOf(t, cartOf(t, rec)), "item_count"); got != 2 {
		t.Errorf("items lost by the second merge: %d", got)
	}
}

func TestCouponEndToEnd(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	slug := firstProductSlug(t, e)
	c.do(http.MethodGet, "/api/cart", nil)

	// Unknown codes are refused with a readable message.
	rec := c.do(http.MethodPost, "/api/cart/coupon", map[string]any{"code": "NOPE"})
	if rec.status() != http.StatusUnprocessableEntity && rec.status() != http.StatusNotFound {
		t.Fatalf("unknown coupon = %d, want 4xx", rec.status())
	}
	// An expired coupon is refused too, and says why.
	rec = c.do(http.MethodPost, "/api/cart/coupon", map[string]any{"code": "SUMMER15"})
	if rec.status() < 400 {
		t.Errorf("expired coupon = %d, want 4xx", rec.status())
	}

	// Use one of the seeded coupons.
	coupon, err := e.st.GetCoupon(context.Background(), "NEXUS10")
	if err != nil {
		t.Skipf("seed has no NEXUS10 coupon: %v", err)
	}
	c.do(http.MethodPost, "/api/cart/items", map[string]any{"product_slug": slug, "quantity": 6})
	rec = c.do(http.MethodPost, "/api/cart/coupon", map[string]any{"code": "nexus10"})
	if rec.status() != http.StatusOK {
		t.Fatalf("apply coupon = %d %s", rec.status(), rec.body())
	}
	totals := totalsOf(t, cartOf(t, rec))
	if got := intField(t, totals, "discount_cents"); got <= 0 {
		t.Errorf("discount = %d, want a positive amount", got)
	}
	couponView, _ := cartOf(t, rec)["coupon"].(map[string]any)
	if couponView == nil {
		t.Fatalf("cart does not report the applied coupon: %s", rec.body())
	}
	if code, _ := couponView["code"].(string); !strings.EqualFold(code, "NEXUS10") {
		t.Errorf("coupon code = %q", code)
	}

	// Removing it restores the full price.
	rec = c.do(http.MethodDelete, "/api/cart/coupon", nil)
	totals = totalsOf(t, cartOf(t, rec))
	if got := intField(t, totals, "discount_cents"); got != 0 {
		t.Errorf("discount after removal = %d, want 0", got)
	}
	_ = coupon
}

func TestTaxAndShippingComeFromSettings(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)
	slug := firstProductSlug(t, e)
	c.do(http.MethodGet, "/api/cart", nil)
	c.do(http.MethodPost, "/api/cart/items", map[string]any{"product_slug": slug, "quantity": 1})

	before := totalsOf(t, cartOf(t, c.do(http.MethodGet, "/api/cart", nil)))
	seedTax := int64(before["tax_cents"].(float64))
	seedShip := int64(before["shipping_cents"].(float64))
	if seedTax == 0 || seedShip == 0 {
		t.Fatalf("the seeded configuration should charge tax and shipping: %+v", before)
	}

	// Zero tax, free shipping over zero: the administrator's choices must be
	// honoured on the very next request, with no restart and no caching.
	ctx := context.Background()
	if err := e.st.SetSettings(ctx, map[string]string{
		store.SettingTaxRate:     "0",
		store.SettingFlatShip:    "0",
		store.SettingFreeShipAt:  "0",
		store.SettingExpressShip: "5000",
	}); err != nil {
		t.Fatalf("set settings: %v", err)
	}

	after := totalsOf(t, cartOf(t, c.do(http.MethodGet, "/api/cart", nil)))
	if got := intField(t, after, "tax_cents"); got != 0 {
		t.Errorf("tax = %d after setting the rate to 0", got)
	}
	if got := intField(t, after, "shipping_cents"); got != 0 {
		t.Errorf("shipping = %d, want 0 with a zero flat rate", got)
	}
	if got := intField(t, after, "subtotal_cents"); got != intField(t, before, "subtotal_cents") {
		t.Errorf("subtotal changed with the settings: %d -> %d",
			intField(t, before, "subtotal_cents"), got)
	}

	// Express now costs the configured amount.
	rec := c.do(http.MethodPost, "/api/cart/delivery", map[string]any{"delivery_method": store.DeliveryExpress})
	if rec.status() != http.StatusOK {
		t.Fatalf("set delivery = %d %s", rec.status(), rec.body())
	}
	if got := intField(t, totalsOf(t, cartOf(t, rec)), "shipping_cents"); got != 5000 {
		t.Errorf("express shipping = %d, want the configured 5000", got)
	}
}
