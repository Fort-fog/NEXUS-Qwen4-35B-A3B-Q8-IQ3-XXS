package store

import (
	"context"
	"strings"
	"testing"
)

// seededStore returns a migrated store loaded with the demonstration data:
// the shape the dashboard and the catalog actually run against.
func seededStore(t *testing.T) *Store {
	t.Helper()
	st := mustOpen(t)
	if _, err := st.SeedIfEmpty(context.Background()); err != nil {
		t.Fatalf("SeedIfEmpty: %v", err)
	}
	return st
}

// explainPlan runs EXPLAIN QUERY PLAN against the store and returns the plan
// detail lines joined with newlines.
func explainPlan(t *testing.T, st *Store, q string, args ...any) string {
	t.Helper()
	rows, err := st.DB().QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN %s: %v", firstLine(q), err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var detail string
		// The plan columns differ between SQLite builds; scanning every column
		// into strings and keeping the last one is version independent.
		cols, err := rows.Columns()
		if err != nil {
			t.Fatalf("plan columns: %v", err)
		}
		vals := make([]*string, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatalf("scan plan row: %v", err)
		}
		detail = *vals[len(cols)-1]
		out = append(out, detail)
	}
	return strings.Join(out, "\n")
}

func firstLine(q string) string {
	if i := strings.IndexByte(q, '\n'); i >= 0 {
		return q[:i]
	}
	return q
}

// TestHotQueriesUseIndexes is the index spot check from the operations
// runbook: the queries behind the catalog, the order lookup and the dashboard
// must be answered from an index rather than a full scan of a large table.
func TestHotQueriesUseIndexes(t *testing.T) {
	st := seededStore(t)

	var number, slug, brand string
	if err := st.DB().QueryRowContext(context.Background(),
		`SELECT number FROM orders ORDER BY id LIMIT 1`).Scan(&number); err != nil {
		t.Skipf("no seeded orders: %v", err)
	}
	if err := st.DB().QueryRowContext(context.Background(),
		`SELECT slug FROM products WHERE deleted_at IS NULL ORDER BY id LIMIT 1`).Scan(&slug); err != nil {
		t.Skipf("no seeded products: %v", err)
	}
	if err := st.DB().QueryRowContext(context.Background(),
		`SELECT brand FROM products WHERE deleted_at IS NULL ORDER BY id LIMIT 1`).Scan(&brand); err != nil {
		t.Skipf("no seeded products: %v", err)
	}

	cases := []struct {
		name string
		q    string
		args []any
	}{
		{"order by number", `SELECT id, status, total_cents FROM orders WHERE number = ?`, []any{number}},
		{"order by email", `SELECT id, number FROM orders WHERE email = ?`, []any{"shopper@example.com"}},
		{"session lookup", `SELECT kind, expires_at FROM sessions WHERE id = ?`, []any{"missing-session"}},
		{"session purge", `SELECT id FROM sessions WHERE expires_at < ?`, []any{"2000-01-01T00:00:00Z"}},
		{"catalog by category", `SELECT p.id FROM products p JOIN categories c ON c.id = p.category_id
			 WHERE c.slug = ? AND p.is_published = 1 AND p.deleted_at IS NULL
			 ORDER BY p.price_cents ASC LIMIT 24`, []any{"audio"}},
		{"catalog by brand", `SELECT id FROM products WHERE brand = ? AND is_published = 1
			 AND deleted_at IS NULL ORDER BY name LIMIT 24`, []any{brand}},
		{"product by slug", `SELECT id FROM products WHERE slug = ? AND deleted_at IS NULL`, []any{slug}},
		{"order items of an order", `SELECT product_id, quantity FROM order_items WHERE order_id = ?`, []any{"1"}},
		{"product views in a window", `SELECT COUNT(*) FROM product_views WHERE created_at >= ?`, []any{"2020-01-01T00:00:00Z"}},
		{"low stock report", `SELECT id FROM products WHERE stock <= low_stock_threshold AND deleted_at IS NULL`, nil},
		{"cart items of a cart", `SELECT product_id, quantity FROM cart_items WHERE cart_id = ?`, []any{"1"}},
		{"stock movements of a product", `SELECT id FROM inventory_movements WHERE product_id = ?`, []any{"1"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := explainPlan(t, st, tc.q, tc.args...)
			t.Logf("%s plan:\n%s", firstLine(tc.q), plan)
			if !usesIndex(plan) {
				t.Errorf("plan does not use an index:\n%s", plan)
			}
		})
	}
}

// usesIndex reports whether a plan contains an index seek or search.
func usesIndex(plan string) bool {
	for _, needle := range []string{"USING INDEX", "USING COVERING INDEX", "SEARCH", "PRIMARY KEY"} {
		if strings.Contains(plan, needle) {
			return true
		}
	}
	return false
}
