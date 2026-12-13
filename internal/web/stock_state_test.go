package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"nexus/internal/shop"
	"nexus/internal/store"
)

// cardFor returns the rendered product card of one slug.
func renderedCard(t *testing.T, body, slug string) string {
	t.Helper()
	re := regexp.MustCompile(`data-product-card data-slug="` + regexp.QuoteMeta(slug) + `"([\s\S]*?)</article>`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no product card rendered for %q", slug)
	}
	return m[1]
}

func renderedCardBadge(t *testing.T, body, slug string) string {
	t.Helper()
	card := renderedCard(t, body, slug)
	re := regexp.MustCompile(`product-card__flag[^>]*>([^<]+)<`)
	m := re.FindStringSubmatch(card)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1])
}

// setStock drives a product to an exact level through the store, the same path
// the administration console uses, so the test writes real inventory rather
// than editing rendered HTML.
func setStock(t *testing.T, st *store.Store, productID int64, level int) {
	t.Helper()
	absolute := level
	if _, _, err := st.ApplyStockChange(context.Background(), productID, store.StockChange{
		Absolute: &absolute, Reason: "test fixture", Actor: "test@nexus.dev",
	}); err != nil {
		t.Fatalf("ApplyStockChange to %d: %v", level, err)
	}
}

// TestProductPageQuantityPickerRespectsStock is the regression test for the
// buy box that offered up to the global cart ceiling regardless of what was on
// hand: a product with four units left invited the shopper to order nine
// hundred and only failed at the basket.
func TestProductPageQuantityPickerRespectsStock(t *testing.T) {
	e := newStorefrontEnv(t)

	var itemID int64
	var slug string
	for _, it := range e.items {
		if it.Stock > 0 && !it.LowStock {
			itemID, slug = it.ID(), it.Slug
			break
		}
	}
	if slug == "" {
		t.Skip("no comfortably stocked product in the demo catalogue")
	}
	maxRe := regexp.MustCompile(`name="quantity"[^>]*max="(\d+)"`)

	// A product holding more than the cart ceiling is capped by the ceiling.
	setStock(t, e.st, itemID, shop.MaxCartQuantity+50)
	body := e.assertOK(t, "/p/"+slug)
	m := maxRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("the buy box has no quantity ceiling for %s", slug)
	}
	if m[1] != fmt.Sprint(shop.MaxCartQuantity) {
		t.Errorf("quantity max = %s, want the cart ceiling %d", m[1], shop.MaxCartQuantity)
	}

	// A low-stock product offers exactly what is left, and says so.
	setStock(t, e.st, itemID, 3)
	body = e.assertOK(t, "/p/"+slug, "Only 3 left")
	m = maxRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("the buy box has no quantity ceiling for %s", slug)
	}
	if m[1] != "3" {
		t.Errorf("quantity max = %s with three units left, want 3", m[1])
	}

	// An out-of-stock product renders no buy box at all.
	setStock(t, e.st, itemID, 0)
	body = e.assertOK(t, "/p/"+slug, "Sold out")
	// Other products on the page (recommended strips, quick-add cards) still
	// carry a quantity field, so check the buy box of this product only.
	if strings.Contains(body, `data-add-to-cart data-slug="`+slug+`"`) {
		t.Error("a sold-out product still offers an add-to-basket form")
	}
	if !strings.Contains(body, "https://schema.org/OutOfStock") {
		t.Error("structured data still advertises the product as in stock")
	}
}

// TestCatalogBadgesAndStockFilterAgreeWithStock checks the three sources of
// truth against each other: the stored stock level, the catalog API and the
// rendered storefront card. Sold out means stock zero, "Only N left" means at
// or below the threshold, and ?in_stock=1 drops exactly the sold-out rows.
func TestCatalogBadgesAndStockFilterAgreeWithStock(t *testing.T) {
	e := newStorefrontEnv(t)

	// Two well-stocked products: one that will be driven down to two units and
	// then to zero, and one that stays comfortably stocked throughout.
	var subjectSlug, controlSlug string
	var subjectIDNum int64
	for _, it := range e.items {
		if it.Stock <= 10 || it.LowStock {
			continue
		}
		if controlSlug == "" {
			controlSlug = it.Slug
			continue
		}
		subjectSlug, subjectIDNum = it.Slug, it.ID()
		break
	}
	if controlSlug == "" || subjectSlug == "" {
		t.Skip("the demo catalogue needs two well-stocked products for this check")
	}
	// The subject reports "Only N left" on its card while it has stock.
	setStock(t, e.st, subjectIDNum, 2)
	body := e.assertOK(t, "/c?per_page=48")
	if got := renderedCardBadge(t, body, subjectSlug); got != "Only 2 left" {
		t.Errorf("card badge = %q, want %q", got, "Only 2 left")
	}
	apiRec := e.get("/api/products?per_page=48")
	api := apiRec.Body.String()
	if apiRec.Code != http.StatusOK {
		t.Fatalf("GET /api/products: status %d", apiRec.Code)
	}
	if !strings.Contains(api, `"slug":"`+subjectSlug+`"`) {
		t.Fatal("the low-stock product disappeared from the catalog API")
	}

	// A featured product without a stock problem keeps the Featured badge.
	featured := ""
	for _, it := range e.items {
		if it.Featured && it.Stock > 10 {
			featured = it.Slug
			break
		}
	}
	if featured != "" {
		if got := renderedCardBadge(t, body, featured); got != "Featured" {
			t.Errorf("featured card badge = %q, want %q", got, "Featured")
		}
	}

	// Zero stock means Sold out everywhere and out of the in-stock filter.
	setStock(t, e.st, subjectIDNum, 0)
	body = e.assertOK(t, "/c?per_page=48")
	if got := renderedCardBadge(t, body, subjectSlug); got != "Sold out" {
		t.Errorf("sold-out card badge = %q, want %q", got, "Sold out")
	}
	card := renderedCard(t, body, subjectSlug)
	if !strings.Contains(card, "Notify me") || strings.Contains(card, "data-add-to-cart") {
		t.Error("a sold-out card must offer the notify state, not an add-to-cart form")
	}
	filtered := e.assertOK(t, "/c?in_stock=1&per_page=48")
	if strings.Contains(filtered, `data-product-card data-slug="`+subjectSlug+`"`) {
		t.Error("?in_stock=1 still lists a product with no stock")
	}
	if !strings.Contains(filtered, `data-product-card data-slug="`+controlSlug+`"`) {
		t.Error("?in_stock=1 dropped a product that is in stock")
	}
}

// TestConsoleOrderCancellationRestocksAndLedgers covers the console form path,
// which used to flip an order to cancelled without returning the units while
// the administration JSON API did both. The two entry points must agree.
func TestConsoleOrderCancellationRestocksAndLedgers(t *testing.T) {
	e := newStorefrontEnv(t)
	ctx := context.Background()

	var productID int64
	var stockBefore int
	for _, it := range e.items {
		if it.Stock > 5 {
			productID, stockBefore = it.ID(), it.Stock
			break
		}
	}
	if productID == 0 {
		t.Skip("no well-stocked product in the demo catalogue")
	}

	order, err := e.st.CreateOrder(ctx, store.NewOrder{
		Email: "console-cancel@example.com", Currency: "USD", Status: store.OrderStatusPending,
		Items: []store.NewOrderItem{{ProductID: productID, Quantity: 2}},
	}, 0, 0)
	if err != nil {
		t.Fatalf("CreateOrder: %v", err)
	}
	if after, err := e.st.GetProduct(ctx, productID); err != nil || after.Stock != stockBefore-2 {
		t.Fatalf("checkout left stock at %v (want %d): %v", after, stockBefore-2, err)
	}

	// The store lowercases addresses, so take the email back from the record.
	admin := e.addAdmin(t, "console-"+order.Number+"@nexus.dev", testAdminPassword, "admin")
	cookie, token := e.loginAndCookie(t, admin.Email)

	form := url.Values{
		"csrf_token": {token},
		"status":     {store.OrderStatusCancelled},
	}
	req := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/admin/orders/%d/status", order.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec := e.serve(req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (body: %.200s)", rec.Code, rec.Body.String())
	}

	reloaded, err := e.st.GetOrder(ctx, order.ID)
	if err != nil {
		t.Fatalf("GetOrder: %v", err)
	}
	if reloaded.Status != store.OrderStatusCancelled {
		t.Errorf("order status = %q, want cancelled", reloaded.Status)
	}
	after, err := e.st.GetProduct(ctx, productID)
	if err != nil {
		t.Fatalf("GetProduct: %v", err)
	}
	if after.Stock != stockBefore {
		t.Errorf("cancelling from the console left stock at %d, want the original %d",
			after.Stock, stockBefore)
	}
	movements, err := e.st.ListStockMovements(ctx, productID, 10)
	if err != nil {
		t.Fatalf("ListStockMovements: %v", err)
	}
	if len(movements) < 2 {
		t.Fatalf("ledger has %d rows for the product, want the sale and the cancellation", len(movements))
	}
	if movements[0].Delta <= 0 || movements[0].OrderID == nil || *movements[0].OrderID != order.ID {
		t.Errorf("the cancellation is not recorded against the order: %+v", movements[0])
	}
	if movements[0].StockAfter != after.Stock {
		t.Errorf("ledger ends at %d but the product holds %d", movements[0].StockAfter, after.Stock)
	}
	assertAuditAction(t, e.testEnv, admin.Email, "order.status."+store.OrderStatusCancelled)
}
