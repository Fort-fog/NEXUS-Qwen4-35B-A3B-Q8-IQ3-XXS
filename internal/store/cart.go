package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// CartLine is one row of a shopping cart, joined with the product it points
// at. Prices and stock always come from the live catalog: the client never
// supplies them.
type CartLine struct {
	ID        int64
	CartID    string
	ProductID int64
	Quantity  int
	AddedAt   time.Time
	UpdatedAt time.Time

	// Joined product fields (read-only snapshots used for pricing).
	Slug       string
	SKU        string
	Name       string
	Brand      string
	Currency   string
	PriceCents int64
	Stock      int
	IsPublishe bool
	Available  bool
}

// LineTotal is the server-computed value of one line.
func (l CartLine) LineTotal() int64 { return l.PriceCents * int64(l.Quantity) }

// CartState is the per-cart checkout state: applied coupon, delivery method
// and the shipping details collected so far.
type CartState struct {
	CartID         string
	CouponCode     string
	DeliveryMethod string
	Email          string
	ShippingJSON   string
	UpdatedAt      time.Time
}

const cartLineSQL = `SELECT l.id, l.cart_id, l.product_id, l.quantity, l.added_at, l.updated_at,
	p.slug, p.sku, p.name, p.brand, p.currency, p.price_cents, p.stock, p.is_published,
	(p.is_published = 1 AND p.deleted_at IS NULL) AS available
	FROM cart_items l JOIN products p ON p.id = l.product_id
	WHERE l.cart_id = ?`

func scanCartLine(scan func(dest ...any) error) (CartLine, error) {
	var (
		l                      CartLine
		added, updated         string
		isPublished, available int
	)
	if err := scan(&l.ID, &l.CartID, &l.ProductID, &l.Quantity, &added, &updated,
		&l.Slug, &l.SKU, &l.Name, &l.Brand, &l.Currency, &l.PriceCents, &l.Stock,
		&isPublished, &available); err != nil {
		return CartLine{}, err
	}
	l.AddedAt, _ = parseTS(added)
	l.UpdatedAt, _ = parseTS(updated)
	l.IsPublishe = isPublished == 1
	l.Available = available == 1
	return l, nil
}

// ListCartItems returns the cart lines in insertion order.
func (s *Store) ListCartItems(ctx context.Context, cartID string) ([]CartLine, error) {
	rows, err := s.db.QueryContext(ctx, cartLineSQL+" ORDER BY l.added_at ASC, l.id ASC", cartID)
	if err != nil {
		return nil, fmt.Errorf("store: list cart items: %w", err)
	}
	defer rows.Close()
	var out []CartLine
	for rows.Next() {
		l, err := scanCartLine(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("store: scan cart item: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// GetCartLine loads one line of a cart, checking ownership.
func (s *Store) GetCartLine(ctx context.Context, cartID string, lineID int64) (*CartLine, error) {
	row := s.db.QueryRowContext(ctx, cartLineSQL+" AND l.id = ?", cartID, lineID)
	l, err := scanCartLine(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: cart line %d", ErrNotFound, lineID)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get cart line: %w", err)
	}
	return &l, nil
}

// AddCartItem adds quantity of a product to the cart, merging with an
// existing line for the same product.
func (s *Store) AddCartItem(ctx context.Context, cartID string, productID int64, quantity int) error {
	if quantity <= 0 {
		return errors.New("store: cart quantity must be positive")
	}
	now := tsUTC(time.Now())
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO cart_items (cart_id, product_id, quantity, added_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(cart_id, product_id) DO UPDATE SET
			quantity = quantity + excluded.quantity, updated_at = excluded.updated_at`,
		cartID, productID, quantity, now, now)
	if err != nil {
		return wrapConstraintError("add cart item", err)
	}
	return nil
}

// SetCartItemQuantity sets the absolute quantity of one line.
func (s *Store) SetCartItemQuantity(ctx context.Context, cartID string, lineID int64, quantity int) error {
	if quantity <= 0 {
		return errors.New("store: cart quantity must be positive")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE cart_items SET quantity = ?, updated_at = ? WHERE cart_id = ? AND id = ?`,
		quantity, tsUTC(time.Now()), cartID, lineID)
	if err != nil {
		return fmt.Errorf("store: set cart quantity: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: cart line %d", ErrNotFound, lineID)
	}
	return nil
}

// RemoveCartItem deletes one line from a cart.
func (s *Store) RemoveCartItem(ctx context.Context, cartID string, lineID int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM cart_items WHERE cart_id = ? AND id = ?`, cartID, lineID)
	if err != nil {
		return fmt.Errorf("store: remove cart item: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: cart line %d", ErrNotFound, lineID)
	}
	return nil
}

// ClearCart empties a cart (after a successful checkout, for example).
func (s *Store) ClearCart(ctx context.Context, cartID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM cart_items WHERE cart_id = ?`, cartID); err != nil {
		return fmt.Errorf("store: clear cart: %w", err)
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE cart_state SET coupon_code = '', updated_at = ? WHERE cart_id = ?`,
		tsUTC(time.Now()), cartID)
	if err != nil {
		return fmt.Errorf("store: clear cart state: %w", err)
	}
	return nil
}

// MergeCartLines moves every line of fromCart into toCart, summing quantities
// for products present in both. Lines that would exceed the product stock are
// clamped, and lines for unavailable products are dropped, so a merge can
// never create an unbuyable cart.
func (s *Store) MergeCartLines(ctx context.Context, fromCart, toCart string) error {
	if fromCart == "" || toCart == "" || fromCart == toCart {
		return nil
	}
	now := tsUTC(time.Now())
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin merge: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	rows, err := tx.QueryContext(ctx,
		`SELECT l.product_id, l.quantity, p.stock, p.is_published, p.deleted_at
		 FROM cart_items l JOIN products p ON p.id = l.product_id WHERE l.cart_id = ?`, fromCart)
	if err != nil {
		return fmt.Errorf("store: read source cart: %w", err)
	}
	type move struct {
		productID int64
		quantity  int
	}
	var moves []move
	for rows.Next() {
		var (
			m         move
			stock     int
			published bool
			deleted   sql.NullString
		)
		if err := rows.Scan(&m.productID, &m.quantity, &stock, &published, &deleted); err != nil {
			rows.Close()
			return fmt.Errorf("store: scan source cart line: %w", err)
		}
		if !published || deleted.Valid {
			continue // unavailable product: drop the line
		}
		if stock <= 0 {
			continue
		}
		if m.quantity > stock {
			m.quantity = stock
		}
		moves = append(moves, m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("store: iterate source cart: %w", err)
	}
	rows.Close()

	for _, m := range moves {
		// Clamp to what is already in the target plus the available stock.
		var inTarget, stock int
		err := tx.QueryRowContext(ctx,
			`SELECT COALESCE((SELECT quantity FROM cart_items WHERE cart_id = ? AND product_id = ?), 0),
			     (SELECT stock FROM products WHERE id = ?)`,
			toCart, m.productID, m.productID).Scan(&inTarget, &stock)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("store: check merge target: %w", err)
		}
		want := inTarget + m.quantity
		if want > stock {
			want = stock
		}
		if want <= 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO cart_items (cart_id, product_id, quantity, added_at, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(cart_id, product_id) DO UPDATE SET
				quantity = MAX(quantity, excluded.quantity), updated_at = excluded.updated_at`,
			toCart, m.productID, want, now, now); err != nil {
			return wrapConstraintError("merge cart item", err)
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM cart_items WHERE cart_id = ?`, fromCart); err != nil {
		return fmt.Errorf("store: empty source cart: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit merge: %w", err)
	}
	return nil
}

// GetCartState loads the checkout state of a cart, creating an empty one when
// the cart has never been touched.
func (s *Store) GetCartState(ctx context.Context, cartID string) (*CartState, error) {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO cart_state (cart_id, updated_at) VALUES (?, ?)
		 ON CONFLICT(cart_id) DO NOTHING`, cartID, tsUTC(time.Now()))
	if err != nil {
		return nil, fmt.Errorf("store: ensure cart state: %w", err)
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT cart_id, coupon_code, delivery_method, email, shipping_json, updated_at
		 FROM cart_state WHERE cart_id = ?`, cartID)
	var (
		st        CartState
		updatedAt string
	)
	if err := row.Scan(&st.CartID, &st.CouponCode, &st.DeliveryMethod, &st.Email,
		&st.ShippingJSON, &updatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return &CartState{CartID: cartID, DeliveryMethod: "standard", ShippingJSON: "{}"}, nil
		}
		return nil, fmt.Errorf("store: get cart state: %w", err)
	}
	st.UpdatedAt, _ = parseTS(updatedAt)
	return &st, nil
}

// SetCartCoupon records (or clears, with an empty code) the coupon applied to
// a cart.
func (s *Store) SetCartCoupon(ctx context.Context, cartID, code string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE cart_state SET coupon_code = ?, updated_at = ? WHERE cart_id = ?`,
		code, tsUTC(time.Now()), cartID)
	if err != nil {
		return fmt.Errorf("store: set cart coupon: %w", err)
	}
	return nil
}

// SetCartDelivery records the chosen delivery method.
func (s *Store) SetCartDelivery(ctx context.Context, cartID, method string) error {
	if method == "" {
		return errors.New("store: delivery method is required")
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE cart_state SET delivery_method = ?, updated_at = ? WHERE cart_id = ?`,
		method, tsUTC(time.Now()), cartID)
	if err != nil {
		return fmt.Errorf("store: set cart delivery: %w", err)
	}
	return nil
}

// SetCartCheckout stores the contact and shipping details captured by the
// checkout form so the confirmation step can re-read them server side.
func (s *Store) SetCartCheckout(ctx context.Context, cartID, email, shippingJSON string) error {
	if shippingJSON == "" {
		shippingJSON = "{}"
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE cart_state SET email = ?, shipping_json = ?, updated_at = ? WHERE cart_id = ?`,
		email, shippingJSON, tsUTC(time.Now()), cartID)
	if err != nil {
		return fmt.Errorf("store: set cart checkout: %w", err)
	}
	return nil
}

// SetSessionCustomer binds a session (typically a cart) to a customer, which
// is what makes a cart survive sign-in.
func (s *Store) SetSessionCustomer(ctx context.Context, sessionID string, customerID int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET customer_id = ? WHERE id = ? AND kind = 'cart'`, customerID, sessionID)
	if err != nil {
		return fmt.Errorf("store: bind session customer: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: cart session %s", ErrNotFound, sessionID)
	}
	return nil
}

// FindCustomerCart returns the most recently active cart bound to a customer.
func (s *Store) FindCustomerCart(ctx context.Context, customerID int64) (*Session, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+sessionCols+` FROM sessions
		WHERE kind = 'cart' AND customer_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, customerID)
	sess, err := scanSession(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: customer cart", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("store: find customer cart: %w", err)
	}
	return sess, nil
}

// GetCartLineByProduct loads the line of a cart that holds a product.
func (s *Store) GetCartLineByProduct(ctx context.Context, cartID string, productID int64) (*CartLine, error) {
	row := s.db.QueryRowContext(ctx, cartLineSQL+" AND l.product_id = ?", cartID, productID)
	l, err := scanCartLine(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: cart line for product %d", ErrNotFound, productID)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get cart line by product: %w", err)
	}
	return &l, nil
}
