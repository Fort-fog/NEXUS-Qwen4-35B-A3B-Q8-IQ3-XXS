package store

import (
	"context"
	"fmt"
	"time"
)

// DaySales is one bucket of the revenue time series.
type DaySales struct {
	Day          string // YYYY-MM-DD (UTC)
	RevenueCents int64
	Orders       int
}

// TopProduct is a best-selling product by revenue.
type TopProduct struct {
	ProductID    *int64
	ProductName  string
	SKU          string
	UnitsSold    int64
	RevenueCents int64
}

// StatusCount is an order-status bucket for the donut chart.
type StatusCount struct {
	Status string
	Count  int
}

// CategoryShare is revenue share per category.
type CategoryShare struct {
	Category     string
	CategoryName string
	RevenueCents int64
	Orders       int
}

// revenueExcludedStatuses never contribute to revenue analytics.
const revenueExcluded = "('cancelled', 'refunded')"

// RevenueByDay returns daily revenue for orders placed in the last days
// days (calendar days, including today), zero-filled in Go by the caller
// if needed. Missing days are omitted.
func (s *Store) RevenueByDay(ctx context.Context, days int) ([]DaySales, error) {
	if days <= 0 {
		days = 30
	}
	since := time.Now().UTC().AddDate(0, 0, -(days - 1)).Format("2006-01-02")
	rows, err := s.db.QueryContext(ctx,
		`SELECT substr(created_at, 1, 10) AS day,
		        COALESCE(SUM(total_cents), 0),
		        COUNT(*)
		 FROM orders
		 WHERE status NOT IN `+revenueExcluded+` AND substr(created_at, 1, 10) >= ?
		 GROUP BY day ORDER BY day ASC`, since)
	if err != nil {
		return nil, fmt.Errorf("store: revenue by day: %w", err)
	}
	defer rows.Close()
	var out []DaySales
	for rows.Next() {
		var d DaySales
		if err := rows.Scan(&d.Day, &d.RevenueCents, &d.Orders); err != nil {
			return nil, fmt.Errorf("store: revenue by day: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// OrderStatusCounts returns order counts per status (all statuses present
// in the DB, plus zero counts for statuses with no orders is not done -
// the chart layer fills gaps).
func (s *Store) OrderStatusCounts(ctx context.Context) ([]StatusCount, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT status, COUNT(*) FROM orders GROUP BY status ORDER BY COUNT(*) DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: order status counts: %w", err)
	}
	defer rows.Close()
	var out []StatusCount
	for rows.Next() {
		var sc StatusCount
		if err := rows.Scan(&sc.Status, &sc.Count); err != nil {
			return nil, fmt.Errorf("store: order status counts: %w", err)
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// TopProducts returns best sellers by revenue over the last days days.
func (s *Store) TopProducts(ctx context.Context, days, limit int) ([]TopProduct, error) {
	if days <= 0 {
		days = 30
	}
	if limit <= 0 {
		limit = 5
	}
	since := time.Now().UTC().AddDate(0, 0, -(days - 1)).Format(time.RFC3339)
	rows, err := s.db.QueryContext(ctx,
		`SELECT oi.product_id, oi.product_name, oi.sku,
		        COALESCE(SUM(oi.quantity), 0),
		        COALESCE(SUM(oi.line_total_cents), 0)
		 FROM order_items oi
		 JOIN orders o ON o.id = oi.order_id
		 WHERE o.status NOT IN `+revenueExcluded+` AND o.created_at >= ?
		 GROUP BY oi.product_id, oi.product_name, oi.sku
		 ORDER BY SUM(oi.line_total_cents) DESC
		 LIMIT ?`, since, limit)
	if err != nil {
		return nil, fmt.Errorf("store: top products: %w", err)
	}
	defer rows.Close()
	var out []TopProduct
	for rows.Next() {
		var tp TopProduct
		if err := rows.Scan(&tp.ProductID, &tp.ProductName, &tp.SKU, &tp.UnitsSold, &tp.RevenueCents); err != nil {
			return nil, fmt.Errorf("store: top products: %w", err)
		}
		out = append(out, tp)
	}
	return out, rows.Err()
}

// CategoryRevenue returns revenue per category over the last days days.
func (s *Store) CategoryRevenue(ctx context.Context, days int) ([]CategoryShare, error) {
	if days <= 0 {
		days = 30
	}
	since := time.Now().UTC().AddDate(0, 0, -(days - 1)).Format(time.RFC3339)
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
		 ORDER BY SUM(oi.line_total_cents) DESC`, since)
	if err != nil {
		return nil, fmt.Errorf("store: category revenue: %w", err)
	}
	defer rows.Close()
	var out []CategoryShare
	for rows.Next() {
		var cs CategoryShare
		if err := rows.Scan(&cs.Category, &cs.CategoryName, &cs.RevenueCents, &cs.Orders); err != nil {
			return nil, fmt.Errorf("store: category revenue: %w", err)
		}
		out = append(out, cs)
	}
	return out, rows.Err()
}

// RevenueSummary aggregates headline dashboard numbers over a window.
func (s *Store) RevenueSummary(ctx context.Context, days int) (revenueCents int64, orderCount int, aovCents int64, err error) {
	if days <= 0 {
		days = 30
	}
	since := time.Now().UTC().AddDate(0, 0, -(days - 1)).Format(time.RFC3339)
	err = s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(total_cents), 0), COUNT(*),
		        CASE WHEN COUNT(*) = 0 THEN 0 ELSE SUM(total_cents) / COUNT(*) END
		 FROM orders
		 WHERE status NOT IN `+revenueExcluded+` AND created_at >= ?`, since).
		Scan(&revenueCents, &orderCount, &aovCents)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("store: revenue summary: %w", err)
	}
	return revenueCents, orderCount, aovCents, nil
}
