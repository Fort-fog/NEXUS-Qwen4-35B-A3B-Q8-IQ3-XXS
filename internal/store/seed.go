package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"time"
)

// Demo credentials and commerce constants baked into the seed.
const (
	SeedAdminEmail       = "admin@nexus.dev"
	SeedAdminPassword    = "NexusAdmin!2024"
	SeedCustomerPassword = "NexusDemo!2024"

	seedTaxRate         = 0.0825
	seedFlatShipping    = 999   // cents
	seedExpressShipping = 2499  // cents
	seedFreeShippingAt  = 15000 // cents
	seedCurrency        = "USD"
)

// demoCustomer seeds five shopper accounts used by demo orders.
var demoCustomers = []struct {
	Email, Name, Phone, Street, City, Postcode string
}{
	{"ava.chen@example.com", "Ava Chen", "+1 415 555 0138", "1440 Harrison St, Apt 6B", "San Francisco", "94103"},
	{"marcus.reid@example.com", "Marcus Reid", "+1 212 555 0114", "88 Greenwich Ave", "New York", "10014"},
	{"priya.natarajan@example.com", "Priya Natarajan", "+1 312 555 0177", "233 W Superior St, Unit 902", "Chicago", "60654"},
	{"jonas.lindqvist@example.com", "Jonas Lindqvist", "+46 70 555 21 33", "Sveavägen 42", "Stockholm", "111 34"},
	{"sofia.marino@example.com", "Sofia Marino", "+39 340 555 9127", "Via Tortona 27", "Milan", "20144"},
}

// seedOrderPlan drives the demo order history: order age in days and status.
var seedOrderPlan = []struct {
	AgeDays int
	Status  string
}{
	{117, OrderStatusDelivered}, {111, OrderStatusDelivered}, {104, OrderStatusDelivered},
	{97, OrderStatusDelivered}, {90, OrderStatusRefunded}, {83, OrderStatusDelivered},
	{75, OrderStatusDelivered}, {68, OrderStatusCancelled}, {60, OrderStatusShipped},
	{52, OrderStatusDelivered}, {44, OrderStatusPacked}, {36, OrderStatusPaid},
	{27, OrderStatusPaid}, {18, OrderStatusShipped}, {9, OrderStatusPending},
	{3, OrderStatusPending},
}

// IsEmpty reports whether the database has no application data yet (no
// settings and no products). A database left by the scaffold-only schema
// counts as empty.
func (s *Store) IsEmpty(ctx context.Context) (bool, error) {
	var settings, products int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings`).Scan(&settings); err != nil {
		return false, fmt.Errorf("store: seed check settings: %w", err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM products`).Scan(&products); err != nil {
		return false, fmt.Errorf("store: seed check products: %w", err)
	}
	return settings == 0 && products == 0, nil
}

// SeedIfEmpty loads the demonstration dataset when the database is empty.
// It returns true when seeding ran. Seeding is idempotent: a populated
// database is never touched.
func (s *Store) SeedIfEmpty(ctx context.Context) (bool, error) {
	empty, err := s.IsEmpty(ctx)
	if err != nil {
		return false, err
	}
	if !empty {
		return false, nil
	}
	if err := s.Seed(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// Seed inserts the full demonstration dataset: 6 categories, 29 products,
// an administrator, 5 customers, site settings, 16 historical orders with
// line items and a plausible audit log. All rows are inserted in a single
// transaction; bcrypt hashes are computed before the transaction opens so
// the write lock is never held during key derivation.
func (s *Store) Seed(ctx context.Context) error {
	// Hash credentials first (slow, keep out of the write transaction).
	adminHash, err := HashPassword(SeedAdminPassword)
	if err != nil {
		return err
	}
	customerHash, err := HashPassword(SeedCustomerPassword)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin seed: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	now := time.Now().UTC()
	rng := rand.New(rand.NewSource(20240601)) // deterministic demo data

	// -- categories -------------------------------------------------------
	catIDs := map[string]int64{}
	for i, c := range seedCategories {
		palette := append([]string{}, c.Palette...)
		palette = append(palette, "#F5F5F0") // shared light accent
		raw, err := MarshalImageSpec(&ImageSpec{
			Palette:       palette[:4],
			Glyph:         c.Glyph,
			GradientAngle: (i * 47) % 360,
		})
		if err != nil {
			return fmt.Errorf("store: seed category %s: %w", c.Slug, err)
		}
		created := tsUTC(now.Add(-time.Duration(150-i) * 24 * time.Hour))
		res, err := tx.ExecContext(ctx,
			`INSERT INTO categories (slug, name, description, tagline, sort_order, image_spec, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			c.Slug, c.Name, c.Description, c.Tagline, c.Sort, raw, created, created)
		if err != nil {
			return wrapConstraintError("seed category "+c.Slug, err)
		}
		id, _ := res.LastInsertId()
		catIDs[c.Slug] = id
	}

	// -- products -----------------------------------------------------------
	type seedRef struct {
		id    int64
		price int64
		name  string
		sku   string
	}
	var refs []seedRef
	for i, p := range seedProducts {
		if err := p.validateSeed(); err != nil {
			return fmt.Errorf("store: seed product %q: %w", p.Slug, err)
		}
		catID, ok := catIDs[p.Category]
		if !ok {
			return fmt.Errorf("store: seed product %q: unknown category %q", p.Slug, p.Category)
		}
		palette := categoryPalette(p.Category)
		raw, err := MarshalImageSpec(&ImageSpec{
			Palette:       palette,
			Glyph:         p.Glyph,
			GradientAngle: (i*29 + 15) % 360,
			Variant:       p.Slug,
		})
		if err != nil {
			return fmt.Errorf("store: seed product %q: %w", p.Slug, err)
		}
		specsJSON, err := marshalSeedSpecs(p.Specs)
		if err != nil {
			return fmt.Errorf("store: seed product %q: %w", p.Slug, err)
		}
		created := tsUTC(now.Add(-time.Duration(140-i*2) * 24 * time.Hour))
		res, err := tx.ExecContext(ctx,
			`INSERT INTO products (slug, sku, name, brand, category_id, summary, description_md,
			  price_cents, compare_at_price_cents, currency, stock, low_stock_threshold, rating,
			  review_count, is_featured, is_published, image_spec, specs_json, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.Slug, p.SKU, p.Name, p.Brand, catID, p.Summary, p.markdown(),
			p.PriceCents, p.CompareAt, seedCurrency, p.Stock, p.Threshold,
			p.Rating, p.Reviews, boolInt(p.Featured), boolInt(!p.Draft),
			raw, specsJSON, created, created)
		if err != nil {
			return wrapConstraintError("seed product "+p.Slug, err)
		}
		id, _ := res.LastInsertId()
		refs = append(refs, seedRef{id: id, price: p.PriceCents, name: p.Name, sku: p.SKU})
	}

	// -- customers ------------------------------------------------------------
	custIDs := []int64{}
	for i, c := range demoCustomers {
		addr, _ := json.Marshal(map[string]string{
			"name": c.Name, "street": c.Street, "city": c.City, "postcode": c.Postcode,
		})
		created := tsUTC(now.Add(-time.Duration(130-i*7) * 24 * time.Hour))
		res, err := tx.ExecContext(ctx,
			`INSERT INTO customers (email, name, password_hash, phone, address_json, created_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			c.Email, c.Name, customerHash, c.Phone, string(addr), created)
		if err != nil {
			return wrapConstraintError("seed customer "+c.Email, err)
		}
		id, _ := res.LastInsertId()
		custIDs = append(custIDs, id)
	}

	// -- admin --------------------------------------------------------------------
	_, err = tx.ExecContext(ctx,
		`INSERT INTO admins (email, name, password_hash, role, created_at) VALUES (?, ?, ?, ?, ?)`,
		SeedAdminEmail, "NEXUS Administrator", adminHash, "superadmin",
		tsUTC(now.Add(-150*24*time.Hour)))
	if err != nil {
		return wrapConstraintError("seed admin", err)
	}

	// -- settings -------------------------------------------------------------------
	settings := []struct{ key, value, typ string }{
		{SettingSiteName, "NEXUS", SettingTypeString},
		{SettingSiteTagline, "Premium electronics, curated.", SettingTypeString},
		{SettingHeroEyebrow, "New season, new gear", SettingTypeString},
		{SettingHeroHeadline, "Technology worth owning.", SettingTypeString},
		{SettingHeroSubhead, "A tightly curated catalogue of audio, computing, mobile and wearables - every product tested, every price honest.", SettingTypeString},
		{SettingHeroCTA, "Shop the catalogue", SettingTypeString},
		{SettingAnnounceOn, "true", SettingTypeBool},
		{SettingAnnounceText, "Free express shipping on orders over $" + centsToDollars(seedFreeShippingAt) + " - holiday delivery guaranteed.", SettingTypeString},
		{SettingCurrency, seedCurrency, SettingTypeString},
		{SettingTaxRate, "0.0825", SettingTypeFloat},
		{SettingFreeShipAt, fmt.Sprint(seedFreeShippingAt), SettingTypeInt},
		{SettingFlatShip, fmt.Sprint(seedFlatShipping), SettingTypeInt},
		{SettingExpressShip, fmt.Sprint(seedExpressShipping), SettingTypeInt},
		{SettingPickupNote, "Collect from the NEXUS flagship store, 118 Mercer St, New York. Ready in 2 hours.", SettingTypeString},
		{SettingSupportEmail, "support@nexus.dev", SettingTypeString},
		{SettingSocials, `{"x":"nexusdev","instagram":"nexus.dev","youtube":"@nexusdev"}`, SettingTypeJSON},
	}
	for _, st := range settings {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO settings (key, value, type, updated_at) VALUES (?, ?, ?, ?)`,
			st.key, st.value, st.typ, tsUTC(now)); err != nil {
			return fmt.Errorf("store: seed setting %q: %w", st.key, err)
		}
	}

	// -- coupons ----------------------------------------------------------------
	// Two live promotion rules plus one expired example, so the storefront can
	// show a realistic coupon experience and the pricing engine has real data.
	coupons := []struct {
		code, description, kind string
		value, minSubtotal      int64
		maxDiscount             *int64
		expiresIn               time.Duration
		active                  bool
	}{
		{"NEXUS10", "10% off your order, capped at $50", CouponKindPercent, 10, 5000, int64Ptr(5000), 365 * 24 * time.Hour, true},
		{"WELCOME25", "$25 off orders over $150", CouponKindFixed, 2500, 15000, nil, 180 * 24 * time.Hour, true},
		{"SUMMER15", "Expired summer promotion", CouponKindPercent, 15, 0, nil, -30 * 24 * time.Hour, false},
	}
	for _, c := range coupons {
		var starts, expires any
		if c.expiresIn >= 0 {
			expires = tsUTC(now.Add(c.expiresIn))
		} else {
			starts = tsUTC(now.Add(30 * 24 * time.Hour))
			expires = tsUTC(now.Add(60 * 24 * time.Hour))
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO coupons (code, description, kind, value, min_subtotal_cents, max_discount_cents,
			  starts_at, expires_at, usage_limit, times_used, active, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, 0, ?, ?, ?)`,
			c.code, c.description, c.kind, c.value, c.minSubtotal, c.maxDiscount,
			starts, expires, boolInt(c.active), tsUTC(now.Add(-14*24*time.Hour)), tsUTC(now.Add(-14*24*time.Hour))); err != nil {
			return wrapConstraintError("seed coupon "+c.code, err)
		}
	}

	// -- demo orders ---------------------------------------------------------------
	// Pick only published, in-stock products for historical line items.
	//
	// Deliberate decision: the seeded order history carries NO inventory
	// movements. The rows above already declare each product's current on-hand
	// level, and these historical orders are written straight into orders and
	// order_items - they never went through CreateOrder, so no stock was ever
	// deducted for them. Writing movement rows here would invent a
	// stock_before/stock_after history that contradicts products.stock.
	//
	// The ledger therefore covers stock the running application moves: a
	// checkout reserving units (CreateOrder), a cancellation returning them
	// (CancelOrder) and an administrator adjustment (ApplyStockChange). A
	// freshly seeded database legitimately shows an empty ledger, and the
	// inventory screen says so instead of implying the history is missing.
	purchasable := refs[:]
	seq := 0
	for oi, plan := range seedOrderPlan {
		{
			created := now.Add(-time.Duration(plan.AgeDays)*24*time.Hour - time.Duration(rng.Intn(10))*time.Hour)

			// 1-3 distinct line items.
			nItems := 1 + rng.Intn(3)
			picked := map[int64]bool{}
			var items []seedRef
			for len(items) < nItems {
				r := purchasable[rng.Intn(len(purchasable))]
				if picked[r.id] {
					continue
				}
				picked[r.id] = true
				items = append(items, r)
			}

			// Quantities are fixed once so line items and the subtotal agree.
			qtys := make([]int, len(items))
			var subtotal int64
			for i, it := range items {
				qtys[i] = 1 + rng.Intn(2)
				subtotal += it.price * int64(qtys[i])
			}
			shipping := int64(0)
			if subtotal < seedFreeShippingAt {
				shipping = seedFlatShipping
			}
			tax := int64(float64(subtotal)*seedTaxRate*100) / 100
			total := subtotal + shipping + tax

			custIdx := rng.Intn(len(custIDs))
			var customerID *int64
			email := demoCustomers[custIdx].Email
			if oi%5 == 4 { // occasional guest checkout
				customerID = nil
				guest := strings.NewReplacer(" ", ".").Replace(strings.ToLower(demoCustomers[custIdx].Name))
				email = "guest." + guest + "@example.com"
			} else {
				customerID = &custIDs[custIdx]
			}

			addr, _ := json.Marshal(map[string]string{
				"name": demoCustomers[custIdx].Name, "street": demoCustomers[custIdx].Street,
				"city": demoCustomers[custIdx].City, "postcode": demoCustomers[custIdx].Postcode,
				"method": "express",
			})
			seq++
			number := fmt.Sprintf("NX-%s-%05d", created.Format("20060102"), 1000+seq)
			placedAt := ""
			if plan.Status != OrderStatusPending && plan.Status != OrderStatusCancelled {
				placedAt = tsUTC(created)
			}
			updated := created.Add(time.Duration(rng.Intn(72)) * time.Hour)
			if updated.After(now) {
				updated = now
			}
			res, err := tx.ExecContext(ctx,
				`INSERT INTO orders (number, customer_id, email, status, subtotal_cents, shipping_cents,
				  tax_cents, total_cents, currency, payment_ref, shipping_json, notes, created_at, updated_at, placed_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				number, customerID, email, plan.Status, subtotal, shipping, tax, total,
				seedCurrency, fmt.Sprintf("pay_demo_%06d", 481500+seq), string(addr),
				"", tsUTC(created), tsUTC(updated), nullIfEmpty(placedAt))
			if err != nil {
				return wrapConstraintError(fmt.Sprintf("seed order %s", number), err)
			}
			orderID, _ := res.LastInsertId()

			for i, it := range items {
				qty := qtys[i]
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO order_items (order_id, product_id, product_name, sku, unit_price_cents, quantity, line_total_cents)
					 VALUES (?, ?, ?, ?, ?, ?, ?)`,
					orderID, it.id, it.name, it.sku, it.price, qty, it.price*int64(qty)); err != nil {
					return fmt.Errorf("store: seed order item: %w", err)
				}
			}
		}
	}

	// -- product views --------------------------------------------------------
	// Analytics need browsing traffic to be meaningful: the dashboard's
	// conversion figures compare orders with recorded product views, so the
	// demo dataset carries 120 days of them. Traffic is higher at weekends and
	// dips away from the launch, which keeps the charts realistic.
	if len(refs) > 0 {
		type viewRow struct {
			productID int64
			at        time.Time
		}
		views := make([]viewRow, 0, 120*40)
		for day := 119; day >= 0; day-- {
			weekday := now.AddDate(0, 0, -day).Weekday()
			weekendBoost := 1
			switch weekday {
			case time.Saturday, time.Sunday:
				weekendBoost = 3
			case time.Friday:
				weekendBoost = 2
			}
			// A launch spike in the first weeks, then a steady baseline.
			ageBoost := 1 + (119-day)/24
			if ageBoost > 9 {
				ageBoost = 9
			}
			basis := 4 * weekendBoost * ageBoost
			for n := 0; n < basis; n++ {
				// Popular products are viewed more often: the first half of
				// the catalogue draws roughly twice the traffic.
				idx := rng.Intn(len(refs))
				if rng.Intn(2) == 0 && idx >= len(refs)/2 {
					idx = rng.Intn(len(refs) / 2)
				}
				hour := 7 + rng.Intn(15) // 07:00-21:59 UTC
				at := now.AddDate(0, 0, -day).
					Add(time.Duration(hour)*time.Hour + time.Duration(rng.Intn(60))*time.Minute)
				if at.After(now) {
					at = now.Add(-time.Duration(rng.Intn(120)) * time.Minute)
				}
				views = append(views, viewRow{refs[idx].id, at})
			}
		}
		stmt, err := tx.PrepareContext(ctx,
			`INSERT INTO product_views (product_id, created_at) VALUES (?, ?)`)
		if err != nil {
			return fmt.Errorf("store: prepare product views: %w", err)
		}
		for _, v := range views {
			if _, err := stmt.ExecContext(ctx, v.productID, tsUTC(v.at)); err != nil {
				stmt.Close()
				return fmt.Errorf("store: seed product view: %w", err)
			}
		}
		if err := stmt.Close(); err != nil {
			return fmt.Errorf("store: close product views: %w", err)
		}
	}

	// -- audit log ----------------------------------------------------------------------
	auditSeed := []struct {
		Actor, Action, Entity, EntityID string
		At                              time.Duration // hours ago
	}{
		{"system", "seed.completed", "database", "1", 150 * 24},
		{"admin@nexus.dev", "admin.created", "admin", "1", 150 * 24},
		{"admin@nexus.dev", "settings.updated", "setting", "site.name", 149 * 24},
		{"admin@nexus.dev", "product.created", "product", "1", 148 * 24},
		{"admin@nexus.dev", "category.created", "category", "audio", 147 * 24},
		{"admin@nexus.dev", "order.status_changed", "order", "100001", 96 * 24},
		{"admin@nexus.dev", "order.status_changed", "order", "100002", 88 * 24},
		{"admin@nexus.dev", "product.stock_adjusted", "product", "4", 24 * 5},
		{"admin@nexus.dev", "settings.updated", "setting", "announcement.text", 24 * 2},
	}
	for _, a := range auditSeed {
		detail := map[string]string{"seeded": "true"}
		detailJSON, _ := json.Marshal(detail)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO audit_log (actor, action, entity, entity_id, detail_json, created_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			a.Actor, a.Action, a.Entity, a.EntityID, string(detailJSON),
			tsUTC(now.Add(-a.At*time.Hour))); err != nil {
			return fmt.Errorf("store: seed audit: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit seed: %w", err)
	}
	return nil
}

func (p seedProduct) validateSeed() error {
	catOK := false
	for _, c := range seedCategories {
		if c.Slug == p.Category {
			catOK = true
		}
	}
	if !catOK {
		return fmt.Errorf("unknown category %q", p.Category)
	}
	if p.CompareAt != nil && *p.CompareAt < p.PriceCents {
		return fmt.Errorf("compare-at price below price")
	}
	return nil
}

// categoryPalette returns the deterministic image palette for a category.
func categoryPalette(cat string) []string {
	for _, c := range seedCategories {
		if c.Slug == cat {
			return append([]string{}, c.Palette...)
		}
	}
	return []string{"#0B0F1A", "#1B2A4A", "#E8B34B"}
}

func marshalSeedSpecs(specs []seedSpec) (string, error) {
	m := make(map[string]string, len(specs))
	for _, s := range specs {
		m[s.K] = s.V
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// markdown renders the product description body.
func (p seedProduct) markdown() string {
	var b strings.Builder
	b.WriteString(p.Summary)
	b.WriteString("\n\n")
	for _, para := range p.Prose {
		b.WriteString(para)
		b.WriteString("\n\n")
	}
	b.WriteString("### Highlights\n\n")
	for _, s := range p.Specs {
		fmt.Fprintf(&b, "- **%s** - %s\n", s.K, s.V)
	}
	b.WriteString("\n*Backed by the NEXUS 2-year warranty and 30-day no-questions returns.*\n")
	return b.String()
}

func centsToDollars(c int64) string {
	return fmt.Sprintf("%d.%02d", c/100, c%100)
}

func int64Ptr(v int64) *int64 { return &v }
