package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// This file holds the lookups the administration API needs that the public
// catalogue deliberately does not expose: rows that include the soft-deleted
// trash, uniqueness probes and per-category counters.

// ProductSlugTaken reports whether a slug is already used by any product,
// soft-deleted rows included (the unique index does not care about trash).
func (s *Store) ProductSlugTaken(ctx context.Context, slug string, excludeID int64) (bool, error) {
	return s.identifierTaken(ctx,
		`SELECT COUNT(*) FROM products WHERE slug = ? AND id <> ?`, slug, excludeID, "product slug")
}

// SKUTaken reports whether a SKU is already used by any product.
func (s *Store) SKUTaken(ctx context.Context, sku string, excludeID int64) (bool, error) {
	return s.identifierTaken(ctx,
		`SELECT COUNT(*) FROM products WHERE sku = ? AND id <> ?`, sku, excludeID, "product sku")
}

// CategorySlugTaken reports whether a category slug is in use.
func (s *Store) CategorySlugTaken(ctx context.Context, slug string, excludeID int64) (bool, error) {
	return s.identifierTaken(ctx,
		`SELECT COUNT(*) FROM categories WHERE slug = ? AND id <> ?`, slug, excludeID, "category slug")
}

// CustomerEmailTaken reports whether an email belongs to another customer.
func (s *Store) CustomerEmailTaken(ctx context.Context, email string, excludeID int64) (bool, error) {
	return s.identifierTaken(ctx,
		`SELECT COUNT(*) FROM customers WHERE lower(email) = ? AND id <> ?`,
		strings.ToLower(strings.TrimSpace(email)), excludeID, "customer email")
}

func (s *Store) identifierTaken(ctx context.Context, query, value string, excludeID int64, what string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, query, value, excludeID).Scan(&n); err != nil {
		return false, fmt.Errorf("store: check %s: %w", what, err)
	}
	return n > 0, nil
}

// GetProductAny loads a product including soft-deleted rows, so the admin
// console can show and restore trashed items.
func (s *Store) GetProductAny(ctx context.Context, id int64) (*Product, error) {
	row := s.db.QueryRowContext(ctx, productSelect+" WHERE p.id = ?", id)
	p, err := scanProduct(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: product %d", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get product: %w", err)
	}
	return p, nil
}

// CountProductsByCategory counts the products (trash included) of one
// category.
func (s *Store) CountProductsByCategory(ctx context.Context, categoryID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM products WHERE category_id = ?`, categoryID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count products by category: %w", err)
	}
	return n, nil
}

// CategoryProductCounts returns live (non-deleted) product counts per
// category in one query.
func (s *Store) CategoryProductCounts(ctx context.Context) (map[int64]int, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT category_id, COUNT(*) FROM products WHERE deleted_at IS NULL GROUP BY category_id`)
	if err != nil {
		return nil, fmt.Errorf("store: category product counts: %w", err)
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("store: scan category count: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}

// SetProductPublished flips the published flag of a product.
func (s *Store) SetProductPublished(ctx context.Context, id int64, published bool) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE products SET is_published = ?, updated_at = ? WHERE id = ? AND deleted_at IS NULL`,
		boolInt(published), tsUTC(nowUTC()), id)
	if err != nil {
		return fmt.Errorf("store: set published: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: product %d", ErrNotFound, id)
	}
	return nil
}

// SetProductCategory moves a product to another category.
func (s *Store) SetProductCategory(ctx context.Context, id, categoryID int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE products SET category_id = ?, updated_at = ? WHERE id = ? AND deleted_at IS NULL`,
		categoryID, tsUTC(nowUTC()), id)
	if err != nil {
		return wrapConstraintError("move product", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: product %d", ErrNotFound, id)
	}
	return nil
}

// SetProductFeatured flips the featured flag.
func (s *Store) SetProductFeatured(ctx context.Context, id int64, featured bool) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE products SET is_featured = ?, updated_at = ? WHERE id = ? AND deleted_at IS NULL`,
		boolInt(featured), tsUTC(nowUTC()), id)
	if err != nil {
		return fmt.Errorf("store: set featured: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: product %d", ErrNotFound, id)
	}
	return nil
}

// OrderItemTotals returns, per order id, the number of lines and the total
// units purchased. It backs the CSV export, which needs order-wide numbers
// without loading every item.
func (s *Store) OrderItemTotals(ctx context.Context, ids []int64) (map[int64][2]int, error) {
	out := map[int64][2]int{}
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT order_id, COUNT(*), COALESCE(SUM(quantity), 0)
		FROM order_items WHERE order_id IN (`+strings.Join(placeholders, ",")+`)
		GROUP BY order_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: order item totals: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var lines, units int
		if err := rows.Scan(&id, &lines, &units); err != nil {
			return nil, fmt.Errorf("store: scan order item totals: %w", err)
		}
		out[id] = [2]int{lines, units}
	}
	return out, rows.Err()
}
