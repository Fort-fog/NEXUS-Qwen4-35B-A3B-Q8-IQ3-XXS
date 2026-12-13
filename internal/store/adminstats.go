package store

import (
	"context"
	"fmt"
	"time"
)

// WindowTotals is the revenue/order summary of one dashboard window. Revenue
// counts every order except cancelled and refunded ones, which is what the
// storefront and the charts agree on.
type WindowTotals struct {
	RevenueCents  int64
	Orders        int
	AverageCents  int64
	UnitsSold     int64
	DiscountCents int64
}

// WindowSummary aggregates orders placed at or after since.
func (s *Store) WindowSummary(ctx context.Context, since time.Time) (WindowTotals, error) {
	var t WindowTotals
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(o.total_cents), 0),
		        COUNT(*),
		        CASE WHEN COUNT(*) = 0 THEN 0 ELSE SUM(o.total_cents) / COUNT(*) END,
		        COALESCE(SUM((SELECT SUM(oi.quantity) FROM order_items oi WHERE oi.order_id = o.id)), 0),
		        COALESCE(SUM(o.discount_cents), 0)
		 FROM orders o
		 WHERE o.status NOT IN `+revenueExcluded+` AND o.created_at >= ?`,
		tsUTC(since)).
		Scan(&t.RevenueCents, &t.Orders, &t.AverageCents, &t.UnitsSold, &t.DiscountCents)
	if err != nil {
		return WindowTotals{}, fmt.Errorf("store: window summary: %w", err)
	}
	return t, nil
}

// StatusTotals counts every order in a window, including cancelled and
// refunded ones: the status donut must reconcile with the order list.
func (s *Store) StatusTotals(ctx context.Context, since time.Time) ([]StatusCount, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT status, COUNT(*) FROM orders WHERE created_at >= ? GROUP BY status`,
		tsUTC(since))
	if err != nil {
		return nil, fmt.Errorf("store: status totals: %w", err)
	}
	defer rows.Close()
	var out []StatusCount
	for rows.Next() {
		var sc StatusCount
		if err := rows.Scan(&sc.Status, &sc.Count); err != nil {
			return nil, fmt.Errorf("store: scan status total: %w", err)
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// RevenueSince returns daily revenue and order counts for orders placed at or
// after since.
func (s *Store) RevenueSince(ctx context.Context, since time.Time) ([]DaySales, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT substr(created_at, 1, 10) AS day,
		        COALESCE(SUM(total_cents), 0),
		        COUNT(*)
		 FROM orders
		 WHERE status NOT IN `+revenueExcluded+` AND created_at >= ?
		 GROUP BY day ORDER BY day ASC`, tsUTC(since))
	if err != nil {
		return nil, fmt.Errorf("store: revenue since: %w", err)
	}
	defer rows.Close()
	var out []DaySales
	for rows.Next() {
		var d DaySales
		if err := rows.Scan(&d.Day, &d.RevenueCents, &d.Orders); err != nil {
			return nil, fmt.Errorf("store: scan revenue: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ViewsSince counts daily product views, the traffic half of the conversion
// metrics.
func (s *Store) ViewsSince(ctx context.Context, since time.Time) ([]DaySales, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT substr(created_at, 1, 10) AS day, 0, COUNT(*)
		 FROM product_views WHERE created_at >= ? GROUP BY day ORDER BY day ASC`, tsUTC(since))
	if err != nil {
		return nil, fmt.Errorf("store: views since: %w", err)
	}
	defer rows.Close()
	var out []DaySales
	for rows.Next() {
		var d DaySales
		if err := rows.Scan(&d.Day, &d.RevenueCents, &d.Orders); err != nil {
			return nil, fmt.Errorf("store: scan views: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// CountProductViewsSince counts product views at or after since.
func (s *Store) CountProductViewsSince(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM product_views WHERE created_at >= ?`, tsUTC(since)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count product views: %w", err)
	}
	return n, nil
}

// TopProductsSince returns best sellers by revenue for orders placed at or
// after since.
func (s *Store) TopProductsSince(ctx context.Context, since time.Time, limit int) ([]TopProduct, error) {
	if limit <= 0 || limit > 100 {
		limit = 10
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT oi.product_id, oi.product_name, oi.sku,
		        COALESCE(SUM(oi.quantity), 0),
		        COALESCE(SUM(oi.line_total_cents), 0)
		 FROM order_items oi
		 JOIN orders o ON o.id = oi.order_id
		 WHERE o.status NOT IN `+revenueExcluded+` AND o.created_at >= ?
		 GROUP BY oi.product_id, oi.product_name, oi.sku
		 ORDER BY SUM(oi.line_total_cents) DESC, oi.product_name ASC
		 LIMIT ?`, tsUTC(since), limit)
	if err != nil {
		return nil, fmt.Errorf("store: top products since: %w", err)
	}
	defer rows.Close()
	var out []TopProduct
	for rows.Next() {
		var tp TopProduct
		if err := rows.Scan(&tp.ProductID, &tp.ProductName, &tp.SKU, &tp.UnitsSold, &tp.RevenueCents); err != nil {
			return nil, fmt.Errorf("store: scan top product: %w", err)
		}
		out = append(out, tp)
	}
	return out, rows.Err()
}

// CategoryRevenueSince returns revenue per category for orders placed at or
// after since.
func (s *Store) CategoryRevenueSince(ctx context.Context, since time.Time) ([]CategoryShare, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT c.slug, c.name,
		        COALESCE(SUM(oi.line_total_cents), 0),
		        COUNT(DISTINCT o.id)
		 FROM order_items oi
		 JOIN orders o ON o.id = oi.order_id
		 JOIN products p ON p.id = oi.product_id
		 JOIN categories c ON c.id = p.category_id
		 WHERE o.status NOT IN `+revenueExcluded+` AND o.created_at >= ?
		 GROUP BY c.slug, c.name
		 ORDER BY SUM(oi.line_total_cents) DESC, c.name ASC`, tsUTC(since))
	if err != nil {
		return nil, fmt.Errorf("store: category revenue since: %w", err)
	}
	defer rows.Close()
	var out []CategoryShare
	for rows.Next() {
		var cs CategoryShare
		if err := rows.Scan(&cs.Category, &cs.CategoryName, &cs.RevenueCents, &cs.Orders); err != nil {
			return nil, fmt.Errorf("store: scan category revenue: %w", err)
		}
		out = append(out, cs)
	}
	return out, rows.Err()
}

// CatalogStats summarises the catalogue for the dashboard tiles.
type CatalogStats struct {
	Products        int
	Published       int
	Unpublished     int
	Deleted         int
	Featured        int
	OutOfStock      int
	LowStock        int
	Categories      int
	StockValueCents int64
}

// CatalogStats counts the catalogue in one pass.
func (s *Store) CatalogStats(ctx context.Context) (CatalogStats, error) {
	var st CatalogStats
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       SUM(CASE WHEN is_published = 1 AND deleted_at IS NULL THEN 1 ELSE 0 END),
		       SUM(CASE WHEN is_published = 0 AND deleted_at IS NULL THEN 1 ELSE 0 END),
		       SUM(CASE WHEN deleted_at IS NOT NULL THEN 1 ELSE 0 END),
		       SUM(CASE WHEN is_featured = 1 AND deleted_at IS NULL THEN 1 ELSE 0 END),
		       SUM(CASE WHEN stock = 0 AND deleted_at IS NULL THEN 1 ELSE 0 END),
		       SUM(CASE WHEN stock > 0 AND stock <= low_stock_threshold AND deleted_at IS NULL THEN 1 ELSE 0 END),
		       COALESCE(SUM(CASE WHEN deleted_at IS NULL THEN stock * price_cents ELSE 0 END), 0)
		FROM products`).Scan(&st.Products, &st.Published, &st.Unpublished, &st.Deleted,
		&st.Featured, &st.OutOfStock, &st.LowStock, &st.StockValueCents)
	if err != nil {
		return CatalogStats{}, fmt.Errorf("store: catalog stats: %w", err)
	}
	if n, err := s.countRows(ctx, `SELECT COUNT(*) FROM categories`); err == nil {
		st.Categories = n
	}
	return st, nil
}

// CustomerStats summarises the shopper base.
type CustomerStats struct {
	Total      int
	NewToday   int
	New7d      int
	New30d     int
	Locked     int
	WithOrders int
}

// CustomerStats counts shoppers and how many of them have ordered.
func (s *Store) CustomerStats(ctx context.Context, now time.Time) (CustomerStats, error) {
	var st CustomerStats
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       SUM(CASE WHEN created_at >= ? THEN 1 ELSE 0 END),
		       SUM(CASE WHEN created_at >= ? THEN 1 ELSE 0 END),
		       SUM(CASE WHEN created_at >= ? THEN 1 ELSE 0 END),
		       SUM(CASE WHEN locked = 1 THEN 1 ELSE 0 END),
		       (SELECT COUNT(DISTINCT customer_id) FROM orders WHERE customer_id IS NOT NULL)
		FROM customers`,
		tsUTC(DayStartUTC(now)),
		tsUTC(now.AddDate(0, 0, -7)),
		tsUTC(now.AddDate(0, 0, -30))).
		Scan(&st.Total, &st.NewToday, &st.New7d, &st.New30d, &st.Locked, &st.WithOrders)
	if err != nil {
		return CustomerStats{}, fmt.Errorf("store: customer stats: %w", err)
	}
	return st, nil
}

func (s *Store) countRows(ctx context.Context, query string, args ...any) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// DayStartUTC returns the UTC midnight that starts the day of t.
func DayStartUTC(t time.Time) time.Time {
	return time.Date(t.UTC().Year(), t.UTC().Month(), t.UTC().Day(), 0, 0, 0, 0, time.UTC)
}

// WindowStart returns the instant a named dashboard window starts. Supported
// names: today, 7d, 30d, 90d, 120d, 365d. An unknown name falls back to 30d.
func WindowStart(name string, now time.Time) time.Time {
	today := DayStartUTC(now)
	switch name {
	case "today":
		return today
	case "7d":
		return today.AddDate(0, 0, -6)
	case "30d":
		return today.AddDate(0, 0, -29)
	case "90d":
		return today.AddDate(0, 0, -89)
	case "120d":
		return today.AddDate(0, 0, -119)
	case "365d":
		return today.AddDate(0, 0, -364)
	default:
		return today.AddDate(0, 0, -29)
	}
}

// UnitsSoldByDay sums the units purchased per UTC day, excluding cancelled
// and refunded orders. The key format is YYYY-MM-DD.
func (s *Store) UnitsSoldByDay(ctx context.Context, since time.Time) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT substr(o.created_at, 1, 10) AS day, COALESCE(SUM(oi.quantity), 0)
		FROM order_items oi JOIN orders o ON o.id = oi.order_id
		WHERE o.status NOT IN `+revenueExcluded+` AND o.created_at >= ?
		GROUP BY day`, tsUTC(since))
	if err != nil {
		return nil, fmt.Errorf("store: units sold by day: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var day string
		var units int
		if err := rows.Scan(&day, &units); err != nil {
			return nil, fmt.Errorf("store: scan units sold: %w", err)
		}
		out[day] = units
	}
	return out, rows.Err()
}
