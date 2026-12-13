package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrNegativeStock is returned when a stock adjustment would drive the stock
// of a product below zero. Inventory is never allowed to go negative: the
// adjustment is rejected and no movement row is written.
var ErrNegativeStock = errors.New("store: stock would go negative")

// InventoryMovement is one recorded stock change. Every write to the stock
// column made through the administration API produces exactly one row here,
// which makes the ledger a complete history of how inventory drifted.
type InventoryMovement struct {
	ID          int64
	ProductID   int64
	Delta       int
	StockBefore int
	StockAfter  int
	Reason      string
	Actor       string
	OrderID     *int64
	CreatedAt   time.Time
	// ProductName and SKU are joined for display; they are empty unless the
	// movement was read through ListStockMovements.
	ProductName string
	SKU         string
}

// StockChange is one administrator stock adjustment. Exactly one of Delta or
// Absolute must be set: a delta is relative to the current stock, an absolute
// value replaces it (cycle counts and receiving notes both happen that way).
type StockChange struct {
	Delta    *int
	Absolute *int
	Reason   string
	Actor    string
	OrderID  *int64
}

// ApplyStockChange adjusts a product's stock and records the movement in one
// transaction. It returns the written movement plus the product afterwards.
func (s *Store) ApplyStockChange(ctx context.Context, productID int64, ch StockChange) (*InventoryMovement, *Product, error) {
	if (ch.Delta == nil) == (ch.Absolute == nil) {
		return nil, nil, errors.New("store: exactly one of delta or absolute is required")
	}
	reason := strings.TrimSpace(ch.Reason)
	if reason == "" {
		return nil, nil, errors.New("store: stock movement reason is required")
	}
	if len([]rune(reason)) > 240 {
		return nil, nil, errors.New("store: stock movement reason is too long")
	}

	var (
		mv   *InventoryMovement
		prod *Product
	)
	err := retryOnBusy(ctx, 8, func() error {
		m, p, aerr := s.applyStockChangeTx(ctx, productID, ch, reason)
		mv, prod = m, p
		return aerr
	})
	if err != nil {
		return nil, nil, err
	}
	return mv, prod, nil
}

func (s *Store) applyStockChangeTx(ctx context.Context, productID int64, ch StockChange, reason string) (*InventoryMovement, *Product, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("store: begin stock change: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	var stock int
	err = tx.QueryRowContext(ctx,
		`SELECT stock FROM products WHERE id = ? AND deleted_at IS NULL`, productID).Scan(&stock)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, fmt.Errorf("%w: product %d", ErrNotFound, productID)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("store: load stock: %w", err)
	}

	after := stock
	if ch.Delta != nil {
		after = stock + *ch.Delta
	} else {
		after = *ch.Absolute
	}
	if after < 0 {
		return nil, nil, fmt.Errorf("%w: product %d has %d units, change is %s",
			ErrNegativeStock, productID, stock, changeLabel(ch))
	}
	if ch.Delta != nil && *ch.Delta == 0 {
		return nil, nil, errors.New("store: stock delta must not be zero")
	}
	if after == stock {
		return nil, nil, errors.New("store: stock change is a no-op")
	}

	now := tsUTC(time.Now())
	if _, err := tx.ExecContext(ctx,
		`UPDATE products SET stock = ?, updated_at = ? WHERE id = ? AND stock = ?`,
		after, now, productID, stock); err != nil {
		return nil, nil, wrapConstraintError("update stock", err)
	}

	mv := &InventoryMovement{
		ProductID: productID, Delta: after - stock, StockBefore: stock, StockAfter: after,
		Reason: reason, Actor: strings.TrimSpace(ch.Actor), OrderID: ch.OrderID, CreatedAt: time.Now().UTC(),
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO inventory_movements (product_id, delta, stock_before, stock_after, reason, actor, order_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		mv.ProductID, mv.Delta, mv.StockBefore, mv.StockAfter, mv.Reason, mv.Actor, mv.OrderID, tsUTC(mv.CreatedAt))
	if err != nil {
		return nil, nil, wrapConstraintError("record stock movement", err)
	}
	id, _ := res.LastInsertId()
	mv.ID = id

	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("store: commit stock change: %w", err)
	}
	p, err := s.GetProduct(ctx, productID)
	if err != nil {
		return nil, nil, err
	}
	return mv, p, nil
}

func changeLabel(ch StockChange) string {
	if ch.Delta != nil {
		return fmt.Sprintf("delta %+d", *ch.Delta)
	}
	return fmt.Sprintf("absolute %d", *ch.Absolute)
}

// ListStockMovements returns the ledger for one product (newest first) or,
// when productID is zero, the most recent movements across the catalog.
func (s *Store) ListStockMovements(ctx context.Context, productID int64, limit int) ([]InventoryMovement, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	const cols = `m.id, m.product_id, m.delta, m.stock_before, m.stock_after, m.reason, m.actor,
	               m.order_id, m.created_at, p.name, p.sku`
	var (
		rows *sql.Rows
		err  error
	)
	if productID > 0 {
		rows, err = s.db.QueryContext(ctx,
			`SELECT `+cols+` FROM inventory_movements m JOIN products p ON p.id = m.product_id
			 WHERE m.product_id = ? ORDER BY m.id DESC LIMIT ?`, productID, limit)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT `+cols+` FROM inventory_movements m JOIN products p ON p.id = m.product_id
			 ORDER BY m.id DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list stock movements: %w", err)
	}
	defer rows.Close()

	var out []InventoryMovement
	for rows.Next() {
		var m InventoryMovement
		var createdAt string
		var orderID sql.NullInt64
		if err := rows.Scan(&m.ID, &m.ProductID, &m.Delta, &m.StockBefore, &m.StockAfter,
			&m.Reason, &m.Actor, &orderID, &createdAt, &m.ProductName, &m.SKU); err != nil {
			return nil, fmt.Errorf("store: scan stock movement: %w", err)
		}
		if orderID.Valid {
			m.OrderID = &orderID.Int64
		}
		m.CreatedAt, _ = parseTS(createdAt)
		out = append(out, m)
	}
	return out, rows.Err()
}

// StockMovementCountSince counts ledger rows written at or after since.
func (s *Store) StockMovementCountSince(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM inventory_movements WHERE created_at >= ?`, tsUTC(since)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count stock movements: %w", err)
	}
	return n, nil
}

// AdminLowStockProduct is a low-stock row for the administration inventory
// view: unlike the storefront query it also covers unpublished products.
type AdminLowStockProduct struct {
	ID          int64
	Name        string
	SKU         string
	Brand       string
	Stock       int
	Threshold   int
	PriceCents  int64
	Category    string
	Published   bool
	Deleted     bool
	LastMovedAt *time.Time
}

// ListAdminLowStock returns every non-deleted product at or below its
// low-stock threshold, the most urgent first.
func (s *Store) ListAdminLowStock(ctx context.Context, limit int) ([]AdminLowStockProduct, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT p.id, p.name, p.sku, p.brand, p.stock, p.low_stock_threshold, p.price_cents,
		        c.name, p.is_published, p.deleted_at,
		        (SELECT MAX(created_at) FROM inventory_movements m WHERE m.product_id = p.id)
		 FROM products p JOIN categories c ON c.id = p.category_id
		 WHERE p.deleted_at IS NULL AND p.stock <= p.low_stock_threshold
		 ORDER BY (CAST(p.stock AS REAL) / (p.low_stock_threshold + 1)) ASC, p.stock ASC, p.id ASC
		 LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list admin low stock: %w", err)
	}
	defer rows.Close()

	var out []AdminLowStockProduct
	for rows.Next() {
		var l AdminLowStockProduct
		var deletedAt, lastMoved sql.NullString
		var published int
		if err := rows.Scan(&l.ID, &l.Name, &l.SKU, &l.Brand, &l.Stock, &l.Threshold,
			&l.PriceCents, &l.Category, &published, &deletedAt, &lastMoved); err != nil {
			return nil, fmt.Errorf("store: scan admin low stock: %w", err)
		}
		l.Published = published != 0
		if t, err := parseTSOrNull(deletedAt); err == nil {
			l.Deleted = t != nil
		}
		if t, err := parseTSOrNull(lastMoved); err == nil {
			l.LastMovedAt = t
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
