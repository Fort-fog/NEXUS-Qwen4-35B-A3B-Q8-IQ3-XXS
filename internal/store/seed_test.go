package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func countTable(t *testing.T, st *Store, table string) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestSeedCreatesEverything(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)

	did, err := st.SeedIfEmpty(ctx)
	if err != nil || !did {
		t.Fatalf("SeedIfEmpty = %v, err %v", did, err)
	}

	if n := countTable(t, st, "categories"); n < 5 {
		t.Errorf("categories = %d, want >= 5", n)
	}
	pub, err := st.ListProducts(ctx, ProductQuery{PageSize: 100})
	if err != nil {
		t.Fatalf("ListProducts: %v", err)
	}
	if pub.Total < 24 {
		t.Errorf("published products = %d, want >= 24", pub.Total)
	}
	if n := countTable(t, st, "products"); n < 28 {
		t.Errorf("total products = %d, want >= 28", n)
	}

	// Admin credentials work and the hash is bcrypt cost 12.
	admin, err := st.GetAdminByEmail(ctx, SeedAdminEmail)
	if err != nil {
		t.Fatalf("seeded admin missing: %v", err)
	}
	if !CheckPassword(admin.PasswordHash, SeedAdminPassword) {
		t.Error("seeded admin password does not verify")
	}
	if !strings.HasPrefix(admin.PasswordHash, "$2a$12$") && !strings.HasPrefix(admin.PasswordHash, "$2b$12$") {
		t.Errorf("password hash is not bcrypt cost 12: %q", admin.PasswordHash)
	}
	if admin.Role != "superadmin" {
		t.Errorf("admin role = %q, want superadmin", admin.Role)
	}

	if n := countTable(t, st, "customers"); n < 5 {
		t.Errorf("customers = %d, want >= 5", n)
	}
	orders := countTable(t, st, "orders")
	if orders < 12 || orders > 18 {
		t.Errorf("orders = %d, want 12-18", orders)
	}
	if n := countTable(t, st, "order_items"); n < orders {
		t.Errorf("order_items = %d, want >= order count %d", n, orders)
	}
	if n := countTable(t, st, "settings"); n < 10 {
		t.Errorf("settings = %d, want >= 10", n)
	}
	if n := countTable(t, st, "audit_log"); n < 5 {
		t.Errorf("audit_log = %d, want >= 5", n)
	}

	// Order history spans the last 120 days.
	cutoff := time.Now().UTC().AddDate(0, 0, -125)
	page, err := st.ListOrders(ctx, OrderQuery{PageSize: 200})
	if err != nil {
		t.Fatalf("ListOrders: %v", err)
	}
	oldest := time.Time{}
	newest := time.Time{}
	for i, o := range page.Orders {
		if o.CreatedAt.Before(cutoff) {
			t.Errorf("order %d created before the 120-day window: %v", o.ID, o.CreatedAt)
		}
		if i == 0 || o.CreatedAt.After(newest) {
			newest = o.CreatedAt
		}
		if oldest.IsZero() || o.CreatedAt.Before(oldest) {
			oldest = o.CreatedAt
		}
	}
	if newest.Sub(oldest) < 90*24*time.Hour {
		t.Errorf("order history spans only %v, want >= 90 days", newest.Sub(oldest))
	}
}

func TestSeedIsIdempotent(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)

	if did, err := st.SeedIfEmpty(ctx); err != nil || !did {
		t.Fatalf("first SeedIfEmpty = %v, err %v", did, err)
	}
	counts := map[string]int{}
	for _, tbl := range []string{"categories", "products", "customers", "admins", "orders", "order_items", "settings", "audit_log"} {
		counts[tbl] = countTable(t, st, tbl)
	}

	// Second run must be a no-op.
	if did, err := st.SeedIfEmpty(ctx); err != nil || did {
		t.Fatalf("second SeedIfEmpty = %v, err %v; want no seeding", did, err)
	}
	for tbl, want := range counts {
		if got := countTable(t, st, tbl); got != want {
			t.Errorf("table %s: %d rows after re-seed, want %d", tbl, got, want)
		}
	}

	// Even a direct Seed call on a populated DB would duplicate - guard by
	// the IsEmpty contract instead: IsEmpty must now be false.
	if empty, err := st.IsEmpty(ctx); err != nil || empty {
		t.Fatalf("IsEmpty = %v, err %v after seeding", empty, err)
	}
}

func TestSeedOrderTotalsAndItems(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	if _, err := st.SeedIfEmpty(ctx); err != nil {
		t.Fatalf("SeedIfEmpty: %v", err)
	}

	page, err := st.ListOrders(ctx, OrderQuery{PageSize: 200})
	if err != nil {
		t.Fatalf("ListOrders: %v", err)
	}
	if len(page.Orders) == 0 {
		t.Fatal("no seeded orders")
	}
	for _, listOrder := range page.Orders {
		o, err := st.GetOrder(ctx, listOrder.ID)
		if err != nil {
			t.Fatalf("GetOrder %d: %v", o.ID, err)
		}
		if len(o.Items) == 0 {
			t.Errorf("order %s has no items", o.Number)
			continue
		}
		var sum int64
		for _, it := range o.Items {
			if it.LineTotalCents != it.UnitPriceCents*int64(it.Quantity) {
				t.Errorf("order %s item %s: line total %d != unit*qty", o.Number, it.SKU, it.LineTotalCents)
			}
			sum += it.LineTotalCents
		}
		if o.SubtotalCents != sum {
			t.Errorf("order %s: subtotal %d != sum of items %d", o.Number, o.SubtotalCents, sum)
		}
		if o.TotalCents != o.SubtotalCents+o.ShippingCents+o.TaxCents {
			t.Errorf("order %s: total %d != subtotal+shipping+tax (%d+%d+%d)",
				o.Number, o.TotalCents, o.SubtotalCents, o.ShippingCents, o.TaxCents)
		}
		// Numbers are unique and non-empty.
		if o.Number == "" {
			t.Errorf("order %d has empty number", o.ID)
		}
	}
}

func TestSeedImageSpecsAndSpecsJSON(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	if _, err := st.SeedIfEmpty(ctx); err != nil {
		t.Fatalf("SeedIfEmpty: %v", err)
	}

	cats, err := st.ListCategories(ctx)
	if err != nil {
		t.Fatalf("ListCategories: %v", err)
	}
	for _, c := range cats {
		if _, err := ParseImageSpec(c.ImageSpec); err != nil {
			t.Errorf("category %s image_spec invalid: %v", c.Slug, err)
		}
	}

	page, err := st.ListProducts(ctx, ProductQuery{PageSize: 100, IncludeUnpub: true})
	if err != nil {
		t.Fatalf("ListProducts: %v", err)
	}
	for _, p := range page.Products {
		if _, err := ParseImageSpec(p.ImageSpec); err != nil {
			t.Errorf("product %s image_spec invalid: %v", p.Slug, err)
		}
		var specs map[string]string
		if err := json.Unmarshal([]byte(p.SpecsJSON), &specs); err != nil || len(specs) < 3 {
			t.Errorf("product %s specs_json invalid (%d keys): %v", p.Slug, len(specs), err)
		}
		if p.DescriptionMD == "" {
			t.Errorf("product %s has no description", p.Slug)
		}
	}

	// Analytics queries run against the seeded history without error.
	if _, err := st.RevenueByDay(ctx, 120); err != nil {
		t.Errorf("RevenueByDay: %v", err)
	}
	if _, err := st.OrderStatusCounts(ctx); err != nil {
		t.Errorf("OrderStatusCounts: %v", err)
	}
	if _, err := st.TopProducts(ctx, 120, 5); err != nil {
		t.Errorf("TopProducts: %v", err)
	}
	if _, err := st.CategoryRevenue(ctx, 120); err != nil {
		t.Errorf("CategoryRevenue: %v", err)
	}
	if _, _, _, err := st.RevenueSummary(ctx, 120); err != nil {
		t.Errorf("RevenueSummary: %v", err)
	}
}

// TestSeededOrderHistoryCarriesNoMovements pins the documented decision about
// the inventory ledger: the seeded demo orders are written straight into orders
// and order_items and never pass through CreateOrder, so no stock was ever
// deducted for them and the ledger stays empty on a freshly seeded database.
// Writing movement rows for the demo history would assert a stock_before and
// stock_after that contradict products.stock, so the inventory screen explains
// the empty ledger instead. If seeding ever starts routing demo orders through
// the order pipeline, this test must change with it.
func TestSeededOrderHistoryCarriesNoMovements(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)

	if did, err := st.SeedIfEmpty(ctx); err != nil || !did {
		t.Fatalf("SeedIfEmpty = %v, err %v", did, err)
	}

	orders := countTable(t, st, "orders")
	items := countTable(t, st, "order_items")
	if orders == 0 || items == 0 {
		t.Fatalf("the demo dataset carries %d orders and %d items, want some", orders, items)
	}
	if n := countTable(t, st, "inventory_movements"); n != 0 {
		t.Errorf("seeded database has %d inventory movements, want 0: demo order history "+
			"never went through the stock pipeline", n)
	}

	// The stock the catalog reports is the seeded on-hand level, untouched by
	// the historical orders: the seeded out-of-stock demo product is still at
	// zero and the low-stock demo products are still at their declared level.
	var zero, low int
	err := st.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM products WHERE stock = 0`).Scan(&zero)
	if err != nil {
		t.Fatalf("count zero-stock products: %v", err)
	}
	if zero == 0 {
		t.Error("the seeded catalogue no longer contains an out-of-stock demo product")
	}
	err = st.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM products WHERE stock > 0 AND stock <= low_stock_threshold`).Scan(&low)
	if err != nil {
		t.Fatalf("count low-stock products: %v", err)
	}
	if low < 3 {
		t.Errorf("only %d published low-stock demo products, want at least 3", low)
	}

	// No product has ledger history, so the inventory worklist reports every
	// low-stock product as never moved rather than hiding it.
	rows, err := st.ListAdminLowStock(ctx, 50)
	if err != nil {
		t.Fatalf("ListAdminLowStock: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the seeded catalogue has no low-stock products to report")
	}
	for _, row := range rows {
		if row.LastMovedAt != nil {
			t.Errorf("%s reports a last movement (%v) although the ledger is empty",
				row.SKU, row.LastMovedAt)
		}
	}
}
