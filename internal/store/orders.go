package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// NewOrderItem references a catalog product and a quantity.
type NewOrderItem struct {
	ProductID int64
	Quantity  int
}

// NewOrder is the input for placing an order. Prices, names and stock are
// resolved from the live catalog inside the placing transaction.
type NewOrder struct {
	CustomerID     *int64
	Email          string
	Currency       string
	ShippingJSON   string
	Notes          string
	PaymentRef     string
	Status         string // default pending
	DiscountCents  int64
	CouponCode     string
	DeliveryMethod string // standard | express | pickup
	Items          []NewOrderItem
}

const orderSelect = `SELECT o.id, o.number, o.customer_id, o.email, o.status, o.subtotal_cents,
	o.shipping_cents, o.tax_cents, o.total_cents, o.currency, o.payment_ref, o.shipping_json, o.notes,
	o.created_at, o.updated_at, o.placed_at, o.discount_cents, o.coupon_code, o.delivery_method
	FROM orders o`

func scanOrder(scan func(dest ...any) error) (*Order, error) {
	var (
		o                    Order
		customerID           sql.NullInt64
		placedAt             sql.NullString
		createdAt, updatedAt string
	)
	if err := scan(&o.ID, &o.Number, &customerID, &o.Email, &o.Status,
		&o.SubtotalCents, &o.ShippingCents, &o.TaxCents, &o.TotalCents,
		&o.Currency, &o.PaymentRef, &o.ShippingJSON, &o.Notes,
		&createdAt, &updatedAt, &placedAt, &o.DiscountCents, &o.CouponCode,
		&o.DeliveryMethod); err != nil {
		return nil, err
	}
	if customerID.Valid {
		o.CustomerID = &customerID.Int64
	}
	o.CreatedAt, _ = parseTS(createdAt)
	o.UpdatedAt, _ = parseTS(updatedAt)
	if t, err := parseTSOrNull(placedAt); err == nil {
		o.PlacedAt = t
	}
	return &o, nil
}

// CreateOrder places an order in one transaction: it resolves product prices
// and names from the catalog, verifies and decrements stock atomically,
// computes totals from the line items, and inserts the order, all of its items
// and one inventory movement per line. SQLite write contention is retried, so a
// checkout racing for the last unit ends in one winner and a clean stock error
// for the loser. Any failure (insufficient stock, currency mismatch, a write
// error) rolls the whole thing back - ledger rows included, so a rejected order
// never leaves a movement behind.
func (s *Store) CreateOrder(ctx context.Context, in NewOrder, shippingCents, taxCents int64) (*Order, error) {
	var order *Order
	err := retryOnBusy(ctx, 8, func() error {
		created, cerr := s.createOrderTx(ctx, in, shippingCents, taxCents)
		order = created
		return cerr
	})
	return order, err
}

func (s *Store) createOrderTx(ctx context.Context, in NewOrder, shippingCents, taxCents int64) (*Order, error) {
	if strings.TrimSpace(in.Email) == "" {
		return nil, errors.New("store: order email is required")
	}
	if len(in.Items) == 0 {
		return nil, errors.New("store: order must contain at least one item")
	}
	if in.Currency == "" {
		in.Currency = "USD"
	}
	if in.Status == "" {
		in.Status = OrderStatusPending
	}
	if !orderStatuses[in.Status] {
		return nil, fmt.Errorf("store: invalid order status %q", in.Status)
	}
	if shippingCents < 0 || taxCents < 0 {
		return nil, errors.New("store: shipping and tax must not be negative")
	}
	if in.DiscountCents < 0 {
		return nil, errors.New("store: discount must not be negative")
	}
	if in.DeliveryMethod == "" {
		in.DeliveryMethod = DeliveryStandard
	}
	if !deliveryMethods[in.DeliveryMethod] {
		return nil, fmt.Errorf("store: invalid delivery method %q", in.DeliveryMethod)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin order: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit is a no-op

	var (
		subtotal int64
		itemRows []orderLine
		// soldLines carries what each line took out of stock so the inventory
		// ledger can explain the change once the order number exists.
		soldLines []soldLine
	)
	for _, it := range in.Items {
		if it.Quantity <= 0 {
			return nil, fmt.Errorf("store: item quantity must be positive (product %d)", it.ProductID)
		}
		var (
			name, sku, currency string
			priceCents          int64
			stock               int
		)
		err := tx.QueryRowContext(ctx,
			`SELECT name, sku, price_cents, currency, stock FROM products
			 WHERE id = ? AND deleted_at IS NULL AND is_published = 1`, it.ProductID).
			Scan(&name, &sku, &priceCents, &currency, &stock)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: product %d", ErrNotFound, it.ProductID)
		}
		if err != nil {
			return nil, fmt.Errorf("store: resolve order item: %w", err)
		}
		if currency != in.Currency {
			return nil, fmt.Errorf("store: currency mismatch: product %s is %s, order is %s", sku, currency, in.Currency)
		}
		if stock < it.Quantity {
			return nil, fmt.Errorf("store: insufficient stock for %s (have %d, want %d)", sku, stock, it.Quantity)
		}
		// Decrement stock inside the transaction; the guard makes a
		// concurrent oversell impossible.
		res, err := tx.ExecContext(ctx,
			`UPDATE products SET stock = stock - ?, updated_at = ? WHERE id = ? AND stock >= ?`,
			it.Quantity, tsUTC(time.Now()), it.ProductID, it.Quantity)
		if err != nil {
			return nil, fmt.Errorf("store: decrement stock: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("store: insufficient stock for %s", sku)
		}
		line := int64(it.Quantity) * priceCents
		subtotal += line
		itemRows = append(itemRows, orderLine{
			productID: it.ProductID, name: name, sku: sku,
			unitPriceCents: priceCents, quantity: it.Quantity, lineTotalCents: line,
		})
		// Read the level back rather than trusting the value selected above:
		// the ledger has to state the true before and after, and another
		// connection may have moved this row between the read and the update.
		var after int
		if err := tx.QueryRowContext(ctx, `SELECT stock FROM products WHERE id = ?`, it.ProductID).Scan(&after); err != nil {
			return nil, fmt.Errorf("store: read back stock for %s: %w", sku, err)
		}
		soldLines = append(soldLines, soldLine{productID: it.ProductID, quantity: it.Quantity, before: after + it.Quantity})
	}

	now := time.Now()
	nowStr := tsUTC(now)
	if in.DiscountCents > subtotal {
		return nil, errors.New("store: discount cannot exceed the subtotal")
	}
	total := subtotal - in.DiscountCents + shippingCents + taxCents

	res, err := tx.ExecContext(ctx,
		`INSERT INTO orders (number, customer_id, email, status, subtotal_cents, shipping_cents,
		  tax_cents, total_cents, currency, payment_ref, shipping_json, notes, created_at, updated_at, placed_at,
		  discount_cents, coupon_code, delivery_method)
		 VALUES (NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.CustomerID, in.Email, in.Status, subtotal, shippingCents, taxCents, total,
		in.Currency, in.PaymentRef, orEmptyJSON(in.ShippingJSON), in.Notes, nowStr, nowStr,
		nullIfEmpty(placedAtStr(in.Status, nowStr)), in.DiscountCents, in.CouponCode, in.DeliveryMethod)
	if err != nil {
		return nil, wrapConstraintError("create order", err)
	}
	orderID, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("store: create order: %w", err)
	}

	// Human-friendly, unique order number: NX-YYYYMMDD-XXXXX. The id is
	// zero-padded to five digits so the number stays readable and sortable.
	number := fmt.Sprintf("NX-%s-%05d", now.UTC().Format("20060102"), orderID)
	if _, err := tx.ExecContext(ctx, `UPDATE orders SET number = ? WHERE id = ?`, number, orderID); err != nil {
		return nil, wrapConstraintError("assign order number", err)
	}

	for _, it := range itemRows {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO order_items (order_id, product_id, product_name, sku, unit_price_cents, quantity, line_total_cents)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			orderID, it.productID, it.name, it.sku, it.unitPriceCents, it.quantity, it.lineTotalCents); err != nil {
			return nil, fmt.Errorf("store: create order item: %w", err)
		}
	}

	// A sale moves stock, so the ledger records it: cancelling an order already
	// wrote a movement for the units that came back, and without this row the
	// inventory history could explain a restock but never the sale that caused
	// it. One row per line, tied to the order, in the same transaction.
	for _, sold := range soldLines {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO inventory_movements
			   (product_id, delta, stock_before, stock_after, reason, actor, order_id, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			sold.productID, -sold.quantity, sold.before, sold.before-sold.quantity,
			saleReason(number, sold.quantity), SystemActor, orderID, nowStr); err != nil {
			return nil, fmt.Errorf("store: record sale movement: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit order: %w", err)
	}
	return s.GetOrder(ctx, orderID)
}

// orderLine is one resolved line of an order being placed.
type orderLine struct {
	productID      int64
	name, sku      string
	unitPriceCents int64
	quantity       int
	lineTotalCents int64
}

// soldLine records the stock a single order line took out of the catalog.
type soldLine struct {
	productID int64
	quantity  int
	before    int
}

// SystemActor is the ledger actor for stock the application moves on its own:
// a checkout reserving units and a cancellation returning them. The person who
// acted is recorded on the order, so the ledger keeps one neutral actor.
const SystemActor = "system"

// saleReason words one ledger row of a checkout.
func saleReason(number string, quantity int) string {
	noun := "units"
	if quantity == 1 {
		noun = "unit"
	}
	return fmt.Sprintf("order %s placed, %d %s sold", number, quantity, noun)
}

func nullIfEmpty(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func orEmptyJSON(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}

// placedAtStr sets placed_at for statuses that imply the order was confirmed.
func placedAtStr(status, nowStr string) string {
	switch status {
	case OrderStatusPending, OrderStatusCancelled:
		return ""
	default:
		return nowStr
	}
}

// GetOrder loads an order with its line items.
func (s *Store) GetOrder(ctx context.Context, id int64) (*Order, error) {
	row := s.db.QueryRowContext(ctx, orderSelect+" WHERE o.id = ?", id)
	o, err := scanOrder(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: order %d", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get order: %w", err)
	}
	return s.getOrderWithItems(ctx, o)
}

func (s *Store) getOrderWithItems(ctx context.Context, o *Order) (*Order, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, order_id, product_id, product_name, sku, unit_price_cents, quantity, line_total_cents
		 FROM order_items WHERE order_id = ? ORDER BY id ASC`, o.ID)
	if err != nil {
		return nil, fmt.Errorf("store: get order items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var it OrderItem
		var productID sql.NullInt64
		if err := rows.Scan(&it.ID, &it.OrderID, &productID, &it.ProductName, &it.SKU,
			&it.UnitPriceCents, &it.Quantity, &it.LineTotalCents); err != nil {
			return nil, fmt.Errorf("store: get order items: %w", err)
		}
		if productID.Valid {
			it.ProductID = &productID.Int64
		}
		o.Items = append(o.Items, it)
	}
	return o, rows.Err()
}

// GetOrderByNumber loads an order (with items) by its public number.
func (s *Store) GetOrderByNumber(ctx context.Context, number string) (*Order, error) {
	row := s.db.QueryRowContext(ctx, orderSelect+" WHERE o.number = ?", number)
	o, err := scanOrder(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: order %q", ErrNotFound, number)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get order by number: %w", err)
	}
	return s.getOrderWithItems(ctx, o)
}

// OrderQuery describes admin order filtering, sorting and pagination.
type OrderQuery struct {
	Status     string
	Search     string // order number, email or customer name
	CustomerID int64  // when > 0, restrict the list to one shopper
	Since      *time.Time
	Until      *time.Time
	Sort       string // newest|oldest|total_desc|total_asc
	Page       int
	PageSize   int
}

// OrderPage is one page of orders plus totals.
type OrderPage struct {
	Orders   []Order
	Total    int
	Page     int
	PageSize int
}

var orderSorts = map[string]string{
	"newest":     "o.created_at DESC, o.id DESC",
	"oldest":     "o.created_at ASC, o.id ASC",
	"total_desc": "o.total_cents DESC, o.id DESC",
	"total_asc":  "o.total_cents ASC, o.id ASC",
}

// ListOrders returns a filtered, paginated page of orders (without items;
// use GetOrder for the full order).
func (s *Store) ListOrders(ctx context.Context, q OrderQuery) (*OrderPage, error) {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.PageSize < 1 {
		q.PageSize = 20
	}
	if q.PageSize > 200 {
		q.PageSize = 200
	}
	if _, ok := orderSorts[q.Sort]; !ok {
		q.Sort = "newest"
	}

	var conds []string
	var args []any
	if q.Status != "" {
		if !orderStatuses[q.Status] {
			return nil, fmt.Errorf("store: invalid order status %q", q.Status)
		}
		conds = append(conds, "o.status = ?")
		args = append(args, q.Status)
	}
	if s := strings.TrimSpace(q.Search); s != "" {
		like := "%" + escapeLIKE(s) + "%"
		// The sub-select lets the search match the shopper's name too,
		// without joining customers (a join would drop guest orders).
		conds = append(conds, `(o.number LIKE ? ESCAPE '\' OR o.email LIKE ? ESCAPE '\'
			OR o.customer_id IN (SELECT c.id FROM customers c WHERE c.name LIKE ? ESCAPE '\'))`)
		args = append(args, like, like, like)
	}
	if q.CustomerID > 0 {
		conds = append(conds, "o.customer_id = ?")
		args = append(args, q.CustomerID)
	}
	if q.Since != nil {
		conds = append(conds, "o.created_at >= ?")
		args = append(args, tsUTC(*q.Since))
	}
	if q.Until != nil {
		conds = append(conds, "o.created_at <= ?")
		args = append(args, tsUTC(*q.Until))
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders o`+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("store: count orders: %w", err)
	}

	listSQL := orderSelect + where + " ORDER BY " + orderSorts[q.Sort] + " LIMIT ? OFFSET ?"
	listArgs := append(append([]any{}, args...), q.PageSize, (q.Page-1)*q.PageSize)
	rows, err := s.db.QueryContext(ctx, listSQL, listArgs...)
	if err != nil {
		return nil, fmt.Errorf("store: list orders: %w", err)
	}
	defer rows.Close()

	page := &OrderPage{Page: q.Page, PageSize: q.PageSize, Total: total}
	for rows.Next() {
		o, err := scanOrder(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("store: list orders: %w", err)
		}
		page.Orders = append(page.Orders, *o)
	}
	return page, rows.Err()
}

// UpdateOrderStatus validates and applies a new order status.
func (s *Store) UpdateOrderStatus(ctx context.Context, orderID int64, status string) error {
	if !orderStatuses[status] {
		return fmt.Errorf("store: invalid order status %q", status)
	}
	// Transitioning to a confirmed status stamps placed_at (once); reverting
	// to pending/cancelled leaves the original placement timestamp intact.
	var placed sql.NullString
	if status != OrderStatusPending && status != OrderStatusCancelled {
		placed = sql.NullString{String: tsUTC(time.Now()), Valid: true}
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE orders
		 SET status = ?, updated_at = ?,
		     placed_at = COALESCE(NULLIF(placed_at, ''), ?)
		 WHERE id = ?`,
		status, tsUTC(time.Now()), placed, orderID)
	if err != nil {
		return fmt.Errorf("store: update order status: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: order %d", ErrNotFound, orderID)
	}
	return nil
}

// UpdateOrderNotes replaces the internal notes field of an order.
func (s *Store) UpdateOrderNotes(ctx context.Context, orderID int64, notes string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE orders SET notes = ?, updated_at = ? WHERE id = ?`,
		notes, tsUTC(time.Now()), orderID)
	if err != nil {
		return fmt.Errorf("store: update order notes: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: order %d", ErrNotFound, orderID)
	}
	return nil
}

// Delivery methods supported at checkout.
const (
	DeliveryStandard = "standard"
	DeliveryExpress  = "express"
	DeliveryPickup   = "pickup"
)

// deliveryMethods is the CHECK-constraint domain for orders.delivery_method.
var deliveryMethods = map[string]bool{
	DeliveryStandard: true, DeliveryExpress: true, DeliveryPickup: true,
}

// ErrNotCancellable is returned when an order has moved past the point where
// the shopper (or support) may cancel it.
var ErrNotCancellable = errors.New("store: order can no longer be cancelled")

// cancellableStatuses are the only statuses an order may be cancelled from.
var cancellableStatuses = map[string]bool{
	OrderStatusPending: true,
	OrderStatusPaid:    true,
}

// CancelOrder cancels an order while it is still pending or paid and returns
// the purchased quantities to stock. The whole transition happens in one
// transaction: the status guard makes a double cancel a no-op rather than a
// double restock.
func (s *Store) CancelOrder(ctx context.Context, orderID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin cancel: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, orderID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: order %d", ErrNotFound, orderID)
	}
	if err != nil {
		return fmt.Errorf("store: load order for cancel: %w", err)
	}
	if !cancellableStatuses[status] {
		return fmt.Errorf("%w: status %q", ErrNotCancellable, status)
	}

	// Return every line to stock, then flip the status under the same guard.
	rows, err := tx.QueryContext(ctx,
		`SELECT product_id, quantity FROM order_items WHERE order_id = ? AND product_id IS NOT NULL`, orderID)
	if err != nil {
		return fmt.Errorf("store: read order items for cancel: %w", err)
	}
	type restock struct {
		productID int64
		quantity  int
	}
	var back []restock
	for rows.Next() {
		var r restock
		if err := rows.Scan(&r.productID, &r.quantity); err != nil {
			rows.Close()
			return fmt.Errorf("store: scan order item for cancel: %w", err)
		}
		back = append(back, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: iterate order items for cancel: %w", err)
	}

	now := tsUTC(time.Now())
	for _, r := range back {
		// The restock goes through the movement ledger like every other stock
		// change, so the history explains where the units came back from.
		var before int
		err = tx.QueryRowContext(ctx, `SELECT stock FROM products WHERE id = ?`, r.productID).Scan(&before)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: product %d", ErrNotFound, r.productID)
		}
		if err != nil {
			return fmt.Errorf("store: read stock for cancel: %w", err)
		}
		after := before + r.quantity
		if _, err := tx.ExecContext(ctx,
			`UPDATE products SET stock = ?, updated_at = ? WHERE id = ? AND stock = ?`,
			after, now, r.productID, before); err != nil {
			return fmt.Errorf("store: restock on cancel: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO inventory_movements
			   (product_id, delta, stock_before, stock_after, reason, actor, order_id, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			r.productID, r.quantity, before, after, "order cancelled, units returned to stock",
			SystemActor, orderID, now); err != nil {
			return fmt.Errorf("store: record cancellation movement: %w", err)
		}
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE orders SET status = ?, updated_at = ?
		 WHERE id = ? AND status IN ('pending', 'paid')`,
		OrderStatusCancelled, now, orderID)
	if err != nil {
		return fmt.Errorf("store: cancel order: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotCancellable
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit cancel: %w", err)
	}
	return nil
}

// ListOrdersByCustomer returns the order history of a shopper, newest first.
func (s *Store) ListOrdersByCustomer(ctx context.Context, customerID int64, limit int) ([]Order, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, orderSelect+` WHERE o.customer_id = ?
		ORDER BY o.created_at DESC, o.id DESC LIMIT ?`, customerID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list customer orders: %w", err)
	}
	defer rows.Close()
	var out []Order
	for rows.Next() {
		o, err := scanOrder(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("store: scan customer order: %w", err)
		}
		out = append(out, *o)
	}
	return out, rows.Err()
}

// GetOrderByNumberAndEmail loads an order for a guest who proves ownership by
// supplying the email the order was placed with.
func (s *Store) GetOrderByNumberAndEmail(ctx context.Context, number, email string) (*Order, error) {
	row := s.db.QueryRowContext(ctx, orderSelect+` WHERE o.number = ? AND lower(o.email) = ?`,
		number, strings.ToLower(strings.TrimSpace(email)))
	o, err := scanOrder(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: order %q", ErrNotFound, number)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get order by number and email: %w", err)
	}
	return s.getOrderWithItems(ctx, o)
}

// DeliveryMethodIsValid reports whether a delivery method is supported.
func DeliveryMethodIsValid(method string) bool { return deliveryMethods[method] }
