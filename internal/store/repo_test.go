package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func mustOpen(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "nexus.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func testCategory(t *testing.T, st *Store) *Category {
	t.Helper()
	c, err := st.CreateCategory(context.Background(), CategoryInput{
		Slug: "test-cat", Name: "Test Category", Description: "d", Tagline: "t",
		SortOrder: 1,
		ImageSpec: `{"palette":["#0B0F1A","#E8B34B","#F5F5F0"],"glyph":"headphones","gradient_angle":90}`,
	})
	if err != nil {
		t.Fatalf("CreateCategory: %v", err)
	}
	return c
}

func testProduct(t *testing.T, st *Store, catID int64) ProductInput {
	return ProductInput{
		Slug: "test-product", SKU: "TST-PRD-001", Name: "Test Product", Brand: "TestBrand",
		CategoryID: catID, Summary: "A test product", DescriptionMD: "# Hello",
		PriceCents: 12345, Currency: "USD", Stock: 10, LowStockThreshold: 3,
		Rating: 4.5, ReviewCount: 2, IsPublished: true, IsFeatured: false,
		ImageSpec: `{"palette":["#101010","#202040","#E0E0FF"],"glyph":"laptop","gradient_angle":45}`,
		SpecsJSON: `{"Colour":"Midnight"}`,
	}
}

// TestMigrateTwiceIsIdempotent covers the full schema: reopening a database
// must not fail and must not duplicate schema_migrations rows.
func TestMigrateTwiceIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nexus.db")
	first, err := Open(path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	first.Close()

	second, err := Open(path)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	defer second.Close()

	tables := []string{"categories", "products", "customers", "admins", "sessions",
		"orders", "order_items", "settings", "audit_log", "product_views"}
	for _, tbl := range tables {
		var n int
		if err := second.DB().QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&n); err != nil {
			t.Fatalf("check table %s: %v", tbl, err)
		}
		if n != 1 {
			t.Errorf("table %s present %d times, want 1", tbl, n)
		}
	}

	var versions int
	if err := second.DB().QueryRow(
		`SELECT COUNT(*) FROM schema_migrations`).Scan(&versions); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	// Every embedded migration file must be recorded exactly once. The count
	// is read from the embedded FS so adding a migration does not require
	// editing this assertion.
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	if versions != len(migrations) {
		t.Errorf("schema_migrations rows = %d, want %d", versions, len(migrations))
	}

	// The extended settings table must exist with its new columns.
	var typ string
	if err := second.DB().QueryRow(`SELECT type FROM settings LIMIT 1`).Scan(&typ); err != nil &&
		!errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("settings.type column: %v", err)
	}
}

func TestCategoryAndProductCRUDRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)

	cat := testCategory(t, st)
	if cat.ID == 0 || cat.CreatedAt.IsZero() {
		t.Fatalf("category not populated: %+v", cat)
	}

	in := testProduct(t, st, cat.ID)
	p, err := st.CreateProduct(ctx, in)
	if err != nil {
		t.Fatalf("CreateProduct: %v", err)
	}
	if p.ID == 0 || p.CategorySlug != "test-cat" {
		t.Fatalf("product not populated: %+v", p)
	}

	// Get round-trips.
	got, err := st.GetProduct(ctx, p.ID)
	if err != nil || got.Slug != in.Slug || got.PriceCents != in.PriceCents {
		t.Fatalf("GetProduct = %+v, err %v", got, err)
	}
	bySlug, err := st.GetProductBySlug(ctx, in.Slug)
	if err != nil || bySlug.ID != p.ID {
		t.Fatalf("GetProductBySlug = %+v, err %v", bySlug, err)
	}

	// Update round-trips.
	in.Name = "Test Product v2"
	in.PriceCents = 999
	updated, err := st.UpdateProduct(ctx, p.ID, in)
	if err != nil || updated.Name != "Test Product v2" || updated.PriceCents != 999 {
		t.Fatalf("UpdateProduct = %+v, err %v", updated, err)
	}

	// Soft delete removes it from reads but keeps the row.
	if err := st.SoftDeleteProduct(ctx, p.ID); err != nil {
		t.Fatalf("SoftDeleteProduct: %v", err)
	}
	if _, err := st.GetProduct(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetProduct after delete = %v, want ErrNotFound", err)
	}
	var row int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM products WHERE id = ?`, p.ID).Scan(&row); err != nil || row != 1 {
		t.Fatalf("soft-deleted row count = %d (err %v), want 1", row, err)
	}
	if err := st.RestoreProduct(ctx, p.ID); err != nil {
		t.Fatalf("RestoreProduct: %v", err)
	}
	if _, err := st.GetProductBySlug(ctx, in.Slug); err != nil {
		t.Fatalf("GetProductBySlug after restore: %v", err)
	}

	// Category delete is blocked while products reference it.
	if err := st.DeleteCategory(ctx, cat.ID); err == nil {
		t.Fatal("DeleteCategory with referencing product succeeded, want error")
	}
}

func TestListProductsFilterSortPagination(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	cat := testCategory(t, st)

	base := testProduct(t, st, cat.ID)
	mk := func(slug, sku string, price int64, pub, feat bool) {
		in := base
		in.Slug, in.SKU, in.Name = slug, sku, "Product "+slug
		in.PriceCents, in.IsPublished, in.IsFeatured = price, pub, feat
		if _, err := st.CreateProduct(ctx, in); err != nil {
			t.Fatalf("CreateProduct %s: %v", slug, err)
		}
	}
	mk("cheap", "S-1", 1000, true, false)
	mk("mid", "S-2", 5000, true, true)
	mk("pricey", "S-3", 9000, true, false)
	mk("draft", "S-4", 2000, false, false) // unpublished: hidden by default

	page, err := st.ListProducts(ctx, ProductQuery{})
	if err != nil {
		t.Fatalf("ListProducts: %v", err)
	}
	if page.Total != 3 {
		t.Errorf("default total = %d, want 3 (published only)", page.Total)
	}

	page, _ = st.ListProducts(ctx, ProductQuery{IncludeUnpub: true})
	if page.Total != 4 {
		t.Errorf("IncludeUnpub total = %d, want 4", page.Total)
	}

	min := int64(4000)
	page, _ = st.ListProducts(ctx, ProductQuery{MinPriceCents: &min})
	if page.Total != 2 {
		t.Errorf("price filter total = %d, want 2", page.Total)
	}

	page, _ = st.ListProducts(ctx, ProductQuery{Featured: true})
	if page.Total != 1 || page.Products[0].Slug != "mid" {
		t.Errorf("featured filter = %+v, want only mid", page.Products)
	}

	page, _ = st.ListProducts(ctx, ProductQuery{Search: "S-3"})
	if page.Total != 1 || page.Products[0].Slug != "pricey" {
		t.Errorf("search filter = %+v, want only pricey", page.Products)
	}

	page, _ = st.ListProducts(ctx, ProductQuery{Search: "%"}) // LIKE wildcard must be escaped
	if page.Total != 0 {
		t.Errorf("escaped search matched %d products, want 0", page.Total)
	}

	page, _ = st.ListProducts(ctx, ProductQuery{Sort: "price_asc"})
	if len(page.Products) != 3 || page.Products[0].Slug != "cheap" || page.Products[2].Slug != "pricey" {
		t.Errorf("price_asc order wrong: %+v", page.Products)
	}
	page, _ = st.ListProducts(ctx, ProductQuery{Sort: "price_desc"})
	if len(page.Products) != 3 || page.Products[0].Slug != "pricey" {
		t.Errorf("price_desc order wrong: %+v", page.Products)
	}

	page, _ = st.ListProducts(ctx, ProductQuery{Page: 2, PageSize: 2, Sort: "name"})
	if len(page.Products) != 1 || page.Products[0].Slug != "pricey" {
		t.Errorf("pagination page 2 = %+v, want [pricey]", page.Products)
	}
}

func TestUniqueConstraintsEnforced(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	cat := testCategory(t, st)

	dup := CategoryInput{Slug: "test-cat", Name: "Dup"}
	if _, err := st.CreateCategory(ctx, dup); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate category slug err = %v, want ErrConflict", err)
	}

	in := testProduct(t, st, cat.ID)
	if _, err := st.CreateProduct(ctx, in); err != nil {
		t.Fatalf("CreateProduct: %v", err)
	}
	dupSlug := in
	dupSlug.SKU = "OTHER-SKU"
	if _, err := st.CreateProduct(ctx, dupSlug); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate product slug err = %v, want ErrConflict", err)
	}
	dupSKU := in
	dupSKU.Slug = "other-slug"
	if _, err := st.CreateProduct(ctx, dupSKU); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate product sku err = %v, want ErrConflict", err)
	}

	c1 := CustomerInput{Email: "dup@example.com", Name: "One", PasswordHash: "x"}
	if _, err := st.CreateCustomer(ctx, c1); err != nil {
		t.Fatalf("CreateCustomer: %v", err)
	}
	c2 := c1
	c2.Name = "Two"
	if _, err := st.CreateCustomer(ctx, c2); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate customer email err = %v, want ErrConflict", err)
	}
}

func TestAdjustStockBehaviour(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	cat := testCategory(t, st)
	in := testProduct(t, st, cat.ID)
	in.Stock = 5
	p, err := st.CreateProduct(ctx, in)
	if err != nil {
		t.Fatalf("CreateProduct: %v", err)
	}

	after, err := st.AdjustStock(ctx, p.ID, -2)
	if err != nil || after.Stock != 3 {
		t.Fatalf("AdjustStock(-2) = %+v, err %v", after, err)
	}
	// Oversell must fail and leave stock untouched.
	if _, err := st.AdjustStock(ctx, p.ID, -10); err == nil {
		t.Fatal("oversell AdjustStock succeeded, want error")
	}
	again, _ := st.GetProduct(ctx, p.ID)
	if again.Stock != 3 {
		t.Fatalf("stock after failed adjust = %d, want 3", again.Stock)
	}
	after, err = st.AdjustStock(ctx, p.ID, 7)
	if err != nil || after.Stock != 10 {
		t.Fatalf("AdjustStock(+7) = %+v, err %v", after, err)
	}
}

func TestCreateOrderAtomicAndTotals(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	cat := testCategory(t, st)
	in := testProduct(t, st, cat.ID)
	in.Stock = 4
	p, err := st.CreateProduct(ctx, in)
	if err != nil {
		t.Fatalf("CreateProduct: %v", err)
	}

	// Success path: totals equal sum of line items, stock decremented.
	order, err := st.CreateOrder(ctx, NewOrder{
		Email: "buyer@example.com", Currency: "USD",
		Items: []NewOrderItem{{ProductID: p.ID, Quantity: 2}},
	}, 999, 2040)
	if err != nil {
		t.Fatalf("CreateOrder: %v", err)
	}
	if len(order.Items) != 1 {
		t.Fatalf("order items = %d, want 1", len(order.Items))
	}
	it := order.Items[0]
	if it.LineTotalCents != 2*p.PriceCents || it.UnitPriceCents != p.PriceCents {
		t.Errorf("line item mismatch: %+v", it)
	}
	var sum int64
	for _, li := range order.Items {
		sum += li.LineTotalCents
	}
	if order.SubtotalCents != sum {
		t.Errorf("subtotal %d != sum of lines %d", order.SubtotalCents, sum)
	}
	if order.TotalCents != order.SubtotalCents+order.ShippingCents+order.TaxCents {
		t.Errorf("total %d != subtotal+shipping+tax", order.TotalCents)
	}
	if order.Number == "" {
		t.Error("order number is empty")
	}
	prod, _ := st.GetProduct(ctx, p.ID)
	if prod.Stock != 2 {
		t.Errorf("stock after order = %d, want 2", prod.Stock)
	}

	// Failure path: oversell rolls back the whole order.
	if _, err := st.CreateOrder(ctx, NewOrder{
		Email: "buyer@example.com",
		Items: []NewOrderItem{{ProductID: p.ID, Quantity: 99}},
	}, 0, 0); err == nil {
		t.Fatal("oversell order succeeded, want error")
	}
	var orders int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM orders`).Scan(&orders); err != nil || orders != 1 {
		t.Fatalf("orders after rolled-back attempt = %d (err %v), want 1", orders, err)
	}
	prod, _ = st.GetProduct(ctx, p.ID)
	if prod.Stock != 2 {
		t.Fatalf("stock after failed order = %d, want 2", prod.Stock)
	}

	// Status transitions.
	if err := st.UpdateOrderStatus(ctx, order.ID, "bogus"); err == nil {
		t.Fatal("invalid status accepted")
	}
	if err := st.UpdateOrderStatus(ctx, order.ID, OrderStatusPaid); err != nil {
		t.Fatalf("UpdateOrderStatus: %v", err)
	}
	got, err := st.GetOrder(ctx, order.ID)
	if err != nil || got.Status != OrderStatusPaid || got.PlacedAt == nil {
		t.Fatalf("GetOrder after status change = %+v, err %v", got, err)
	}
}

func TestListOrdersFilters(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	cat := testCategory(t, st)
	p, err := st.CreateProduct(ctx, testProduct(t, st, cat.ID))
	if err != nil {
		t.Fatalf("CreateProduct: %v", err)
	}
	for i, email := range []string{"a@example.com", "b@example.com", "a-other@example.com"} {
		_, err := st.CreateOrder(ctx, NewOrder{Email: email, Items: []NewOrderItem{{ProductID: p.ID, Quantity: i + 1}}}, 0, 0)
		if err != nil {
			t.Fatalf("CreateOrder %d: %v", i, err)
		}
	}
	page, err := st.ListOrders(ctx, OrderQuery{Search: "a@example.com"})
	if err != nil || page.Total != 1 {
		t.Fatalf("search filter = %+v err %v, want 1 match", page, err)
	}
	if err := st.UpdateOrderStatus(ctx, 2, OrderStatusShipped); err != nil {
		t.Fatalf("UpdateOrderStatus: %v", err)
	}
	page, _ = st.ListOrders(ctx, OrderQuery{Status: OrderStatusShipped})
	if page.Total != 1 {
		t.Fatalf("status filter total = %d, want 1", page.Total)
	}
}

func TestCustomerAndAdminCRUD(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)

	hash, err := HashPassword("Str0ng-Passw0rd!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	c, err := st.CreateCustomer(ctx, CustomerInput{
		Email: "Jane Doe@Example.COM", Name: "Jane Doe", PasswordHash: hash,
		AddressJSON: `{"city":"Oslo"}`,
	})
	if err != nil {
		t.Fatalf("CreateCustomer: %v", err)
	}
	if c.Email != "jane doe@example.com" {
		t.Errorf("email not normalised: %q", c.Email)
	}
	if !CheckPassword(c.PasswordHash, "Str0ng-Passw0rd!") {
		t.Error("password hash does not verify")
	}
	c2, err := st.UpdateCustomer(ctx, c.ID, CustomerInput{Email: c.Email, Name: "Jane R", PasswordHash: hash})
	if err != nil || c2.Name != "Jane R" {
		t.Fatalf("UpdateCustomer = %+v, err %v", c2, err)
	}
	list, total, err := st.ListCustomers(ctx, "jane", 1, 10)
	if err != nil || total != 1 || len(list) != 1 {
		t.Fatalf("ListCustomers = %d/%d, err %v", len(list), total, err)
	}
	if err := st.TouchCustomerLogin(ctx, c.ID); err != nil {
		t.Fatalf("TouchCustomerLogin: %v", err)
	}
	if err := st.DeleteCustomer(ctx, c.ID); err != nil {
		t.Fatalf("DeleteCustomer: %v", err)
	}
	if _, err := st.GetCustomer(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetCustomer after delete = %v, want ErrNotFound", err)
	}

	// Admins: failed-login lockout bookkeeping.
	a, err := st.CreateAdmin(ctx, "root@nexus.dev", "Root", hash, "admin")
	if err != nil {
		t.Fatalf("CreateAdmin: %v", err)
	}
	lockUntil := time.Now().UTC().Add(15 * time.Minute)
	for i := 0; i < 4; i++ {
		if err := st.RecordFailedLogin(ctx, a.ID, 5, lockUntil); err != nil {
			t.Fatalf("RecordFailedLogin: %v", err)
		}
	}
	admin, _ := st.GetAdmin(ctx, a.ID)
	if admin.FailedAttempts != 4 || admin.LockedUntil != nil {
		t.Fatalf("after 4 failures = attempts %d locked %v, want 4/nil", admin.FailedAttempts, admin.LockedUntil)
	}
	if err := st.RecordFailedLogin(ctx, a.ID, 5, lockUntil); err != nil {
		t.Fatalf("RecordFailedLogin: %v", err)
	}
	admin, _ = st.GetAdmin(ctx, a.ID)
	if admin.LockedUntil == nil {
		t.Fatal("admin not locked after 5th failure")
	}
	if err := st.UpdateAdminLogin(ctx, a.ID); err != nil {
		t.Fatalf("UpdateAdminLogin: %v", err)
	}
	admin, _ = st.GetAdmin(ctx, a.ID)
	if admin.FailedAttempts != 0 || admin.LockedUntil != nil || admin.LastLoginAt == nil {
		t.Fatalf("after successful login = %+v", admin)
	}
}

func TestSessionLifecycle(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)

	admin, err := st.CreateAdmin(ctx, "sess-admin@nexus.dev", "S", "hash", "admin")
	if err != nil {
		t.Fatalf("CreateAdmin: %v", err)
	}
	adminID := admin.ID
	sess, err := st.CreateSession(ctx, SessionKindAdmin, &adminID, nil, time.Hour, "1.2.3.4", "test-agent")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if len(sess.ID) != 64 || len(sess.CSRFToken) != 64 {
		t.Errorf("session ids too short: %d/%d", len(sess.ID), len(sess.CSRFToken))
	}
	got, err := st.GetSession(ctx, sess.ID)
	if err != nil || got.Kind != SessionKindAdmin || *got.AdminID != adminID {
		t.Fatalf("GetSession = %+v, err %v", got, err)
	}

	// Purge with an explicit clock (no sleeps).
	n, err := st.PurgeExpiredSessions(ctx, time.Now().UTC().Add(-time.Second))
	if err != nil || n != 0 {
		t.Fatalf("PurgeExpiredSessions(future) = %d, err %v, want 0", n, err)
	}
	n, err = st.PurgeExpiredSessions(ctx, time.Now().UTC().Add(time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("PurgeExpiredSessions(past) = %d, err %v, want 1", n, err)
	}
	if _, err := st.GetSession(ctx, sess.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session still present after purge: %v", err)
	}

	// Cart sessions need no user and DeleteSession works.
	cart, err := st.CreateSession(ctx, SessionKindCart, nil, nil, 30*time.Minute, "", "")
	if err != nil {
		t.Fatalf("CreateSession(cart): %v", err)
	}
	if err := st.DeleteSession(ctx, cart.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	// Invalid kind is rejected by the CHECK constraint.
	if _, err := st.DB().ExecContext(ctx,
		`INSERT INTO sessions (id, kind, expires_at, created_at) VALUES ('x', 'robot', 'a', 'b')`); err == nil {
		t.Fatal("invalid session kind accepted")
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)

	if err := st.SetSetting(ctx, SettingSiteName, "NEXUS", SettingTypeString); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	if err := st.SetSetting(ctx, SettingTaxRate, "0.0825", SettingTypeFloat); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	v, err := st.GetSetting(ctx, SettingSiteName)
	if err != nil || v != "NEXUS" {
		t.Fatalf("GetSetting = %q, err %v", v, err)
	}
	// Upsert semantics.
	if err := st.SetSetting(ctx, SettingSiteName, "NEXUS TWO", SettingTypeString); err != nil {
		t.Fatalf("SetSetting upsert: %v", err)
	}
	all, err := st.GetSettings(ctx)
	if err != nil || len(all) != 2 || all[SettingSiteName] != "NEXUS TWO" {
		t.Fatalf("GetSettings = %v, err %v", all, err)
	}
	rows, err := st.ListSettings(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("ListSettings = %v, err %v", rows, err)
	}
	for _, r := range rows {
		if r.Type == "" {
			t.Errorf("setting %q has empty type", r.Key)
		}
	}

	// Audit log + product views.
	if err := st.AddAudit(ctx, "admin@nexus.dev", "settings.updated", "setting", SettingTaxRate, map[string]string{"from": "0", "to": "0.0825"}); err != nil {
		t.Fatalf("AddAudit: %v", err)
	}
	entries, err := st.ListAudit(ctx, 10)
	if err != nil || len(entries) != 1 || entries[0].Action != "settings.updated" {
		t.Fatalf("ListAudit = %+v, err %v", entries, err)
	}
}

func TestImageSpecValidation(t *testing.T) {
	ctx := context.Background()
	good := `{"palette":["#0B0F1A","#E8B34B"],"glyph":"headphones","gradient_angle":90}`
	if err := ValidateImageSpec(good); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}
	bad := []string{
		``, // empty is allowed
		`not json`,
		`{"palette":["#0B0F1A"],"glyph":"x","gradient_angle":1}`,                        // too few colours
		`{"palette":["#0B0F1A","zzz"],"glyph":"x","gradient_angle":1}`,                  // bad colour
		`{"palette":["#0B0F1A","#E8B34B"],"glyph":"","gradient_angle":1}`,               // empty glyph
		`{"palette":["#0B0F1A","#E8B34B"],"glyph":"x","gradient_angle":400}`,            // bad angle
		`{"palette":["#0B0F1A","#E8B34B"],"glyph":"x","gradient_angle":1,"extra":true}`, // unknown field
	}
	for i, b := range bad[1:] {
		if err := ValidateImageSpec(b); err == nil {
			t.Errorf("bad spec %d accepted: %q", i+1, b)
		}
	}

	// Invalid spec must be rejected at the repository boundary too.
	st := mustOpen(t)
	cat, err := st.CreateCategory(ctx, CategoryInput{Slug: "c", Name: "C"})
	if err != nil {
		t.Fatalf("CreateCategory: %v", err)
	}
	in := testProduct(t, st, cat.ID)
	in.ImageSpec = `{"palette":["nope"],"glyph":"","gradient_angle":999}`
	if _, err := st.CreateProduct(ctx, in); err == nil {
		t.Fatal("CreateProduct accepted invalid image spec")
	}
}

func TestCancelOrderStateMachine(t *testing.T) {
	ctx := context.Background()
	st := mustOpen(t)
	cat := testCategory(t, st)
	in := testProduct(t, st, cat.ID)
	in.Stock = 20
	p, err := st.CreateProduct(ctx, in)
	if err != nil {
		t.Fatalf("CreateProduct: %v", err)
	}
	newOrder := func() *Order {
		t.Helper()
		o, err := st.CreateOrder(ctx, NewOrder{
			Email: "buyer@example.com", Currency: "USD",
			Items: []NewOrderItem{{ProductID: p.ID, Quantity: 3}},
		}, 0, 0)
		if err != nil {
			t.Fatalf("CreateOrder: %v", err)
		}
		return o
	}

	// Pending orders cancel and give the three units back.
	o := newOrder()
	if prod, _ := st.GetProduct(ctx, p.ID); prod.Stock != 17 {
		t.Fatalf("stock after order = %d, want 17", prod.Stock)
	}
	if err := st.CancelOrder(ctx, o.ID); err != nil {
		t.Fatalf("CancelOrder on a pending order: %v", err)
	}
	got, _ := st.GetOrder(ctx, o.ID)
	if got.Status != OrderStatusCancelled {
		t.Errorf("status = %q, want cancelled", got.Status)
	}
	if prod, _ := st.GetProduct(ctx, p.ID); prod.Stock != 20 {
		t.Errorf("stock after cancel = %d, want the original 20", prod.Stock)
	}

	// A second cancel is refused and does not restock again.
	if err := st.CancelOrder(ctx, o.ID); !errors.Is(err, ErrNotCancellable) {
		t.Errorf("second cancel error = %v, want ErrNotCancellable", err)
	}
	if prod, _ := st.GetProduct(ctx, p.ID); prod.Stock != 20 {
		t.Errorf("stock after a refused cancel = %d, want 20", prod.Stock)
	}

	// Paid orders may still be cancelled...
	paid := newOrder()
	if err := st.UpdateOrderStatus(ctx, paid.ID, OrderStatusPaid); err != nil {
		t.Fatalf("UpdateOrderStatus: %v", err)
	}
	if err := st.CancelOrder(ctx, paid.ID); err != nil {
		t.Errorf("CancelOrder on a paid order: %v", err)
	}

	// ...but anything further along the fulfilment path may not.
	for _, status := range []string{OrderStatusShipped, OrderStatusDelivered, OrderStatusRefunded} {
		ord := newOrder()
		if err := st.UpdateOrderStatus(ctx, ord.ID, status); err != nil {
			t.Fatalf("UpdateOrderStatus(%s): %v", status, err)
		}
		if err := st.CancelOrder(ctx, ord.ID); !errors.Is(err, ErrNotCancellable) {
			t.Errorf("CancelOrder on %s = %v, want ErrNotCancellable", status, err)
		}
		if got, _ := st.GetOrder(ctx, ord.ID); got.Status != status {
			t.Errorf("status after a refused cancel = %q, want %q", got.Status, status)
		}
	}

	// Unknown orders report ErrNotFound.
	if err := st.CancelOrder(ctx, 100000); !errors.Is(err, ErrNotFound) {
		t.Errorf("cancel of a missing order = %v, want ErrNotFound", err)
	}
}
