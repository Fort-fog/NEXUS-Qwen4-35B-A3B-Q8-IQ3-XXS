package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Coupon kinds understood by the pricing engine.
const (
	CouponKindPercent = "percent"
	CouponKindFixed   = "fixed"
)

// Coupon is a discount rule. Percent coupons carry a percentage (1-100) and
// an optional cap in cents; fixed coupons carry a flat amount in cents. Both
// can be restricted by a minimum subtotal, a validity window, a usage limit
// and an on/off switch.
type Coupon struct {
	Code             string
	Description      string
	Kind             string
	Value            int64
	MinSubtotalCents int64
	MaxDiscountCents *int64
	StartsAt         *time.Time
	ExpiresAt        *time.Time
	UsageLimit       *int64
	TimesUsed        int64
	Active           bool
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// CouponInput carries the writable fields of a coupon.
type CouponInput struct {
	Code             string
	Description      string
	Kind             string
	Value            int64
	MinSubtotalCent  int64
	MaxDiscountCents *int64
	StartsAt         *time.Time
	ExpiresAt        *time.Time
	UsageLimit       *int64
	Active           bool
}

const couponCols = `code, description, kind, value, min_subtotal_cents, max_discount_cents,
	starts_at, expires_at, usage_limit, times_used, active, created_at, updated_at`

func scanCoupon(scan func(dest ...any) error) (*Coupon, error) {
	var (
		c            Coupon
		maxDisc      sql.NullInt64
		starts, exp  sql.NullString
		usageLimit   sql.NullInt64
		active       int
		created, upd string
	)
	if err := scan(&c.Code, &c.Description, &c.Kind, &c.Value, &c.MinSubtotalCents,
		&maxDisc, &starts, &exp, &usageLimit, &c.TimesUsed, &active, &created, &upd); err != nil {
		return nil, err
	}
	if maxDisc.Valid {
		v := maxDisc.Int64
		c.MaxDiscountCents = &v
	}
	if t, err := parseTSOrNull(starts); err == nil {
		c.StartsAt = t
	}
	if t, err := parseTSOrNull(exp); err == nil {
		c.ExpiresAt = t
	}
	if usageLimit.Valid {
		v := usageLimit.Int64
		c.UsageLimit = &v
	}
	c.Active = active == 1
	c.CreatedAt, _ = parseTS(created)
	c.UpdatedAt, _ = parseTS(upd)
	return &c, nil
}

// GetCoupon loads a coupon by code.
func (s *Store) GetCoupon(ctx context.Context, code string) (*Coupon, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	row := s.db.QueryRowContext(ctx, `SELECT `+couponCols+` FROM coupons WHERE code = ?`, code)
	c, err := scanCoupon(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: coupon %q", ErrNotFound, code)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get coupon: %w", err)
	}
	return c, nil
}

// ListCoupons returns every coupon, most recently created first.
func (s *Store) ListCoupons(ctx context.Context) ([]Coupon, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+couponCols+` FROM coupons ORDER BY created_at DESC, code ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list coupons: %w", err)
	}
	defer rows.Close()
	var out []Coupon
	for rows.Next() {
		c, err := scanCoupon(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("store: scan coupon: %w", err)
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// CreateCoupon inserts a coupon.
func (s *Store) CreateCoupon(ctx context.Context, in CouponInput) (*Coupon, error) {
	code := strings.ToUpper(strings.TrimSpace(in.Code))
	if code == "" {
		return nil, errors.New("store: coupon code is required")
	}
	if in.Kind != CouponKindPercent && in.Kind != CouponKindFixed {
		return nil, fmt.Errorf("store: invalid coupon kind %q", in.Kind)
	}
	if in.Value <= 0 {
		return nil, errors.New("store: coupon value must be positive")
	}
	if in.Kind == CouponKindPercent && in.Value > 100 {
		return nil, errors.New("store: percent coupon value must be between 1 and 100")
	}
	now := tsUTC(time.Now())
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO coupons (`+couponCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?)`,
		code, in.Description, in.Kind, in.Value, in.MinSubtotalCent, in.MaxDiscountCents,
		nullTime(in.StartsAt), nullTime(in.ExpiresAt), nullInt64(in.UsageLimit),
		boolInt(in.Active), now, now)
	if err != nil {
		return nil, wrapConstraintError("create coupon", err)
	}
	return s.GetCoupon(ctx, code)
}

// UpdateCoupon replaces the writable fields of a coupon.
func (s *Store) UpdateCoupon(ctx context.Context, code string, in CouponInput) (*Coupon, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if in.Kind != CouponKindPercent && in.Kind != CouponKindFixed {
		return nil, fmt.Errorf("store: invalid coupon kind %q", in.Kind)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE coupons SET description = ?, kind = ?, value = ?, min_subtotal_cents = ?,
		  max_discount_cents = ?, starts_at = ?, expires_at = ?, usage_limit = ?, active = ?, updated_at = ?
		 WHERE code = ?`,
		in.Description, in.Kind, in.Value, in.MinSubtotalCent, in.MaxDiscountCents,
		nullTime(in.StartsAt), nullTime(in.ExpiresAt), nullInt64(in.UsageLimit),
		boolInt(in.Active), tsUTC(time.Now()), code)
	if err != nil {
		return nil, wrapConstraintError("update coupon", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, fmt.Errorf("%w: coupon %q", ErrNotFound, code)
	}
	return s.GetCoupon(ctx, code)
}

// DeleteCoupon removes a coupon.
func (s *Store) DeleteCoupon(ctx context.Context, code string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM coupons WHERE code = ?`,
		strings.ToUpper(strings.TrimSpace(code)))
	if err != nil {
		return wrapConstraintError("delete coupon", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: coupon %q", ErrNotFound, code)
	}
	return nil
}

// RedeemCoupon increments the usage counter of a coupon after an order that
// used it has been placed.
func (s *Store) RedeemCoupon(ctx context.Context, code string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE coupons SET times_used = times_used + 1, updated_at = ? WHERE code = ?`,
		tsUTC(time.Now()), strings.ToUpper(strings.TrimSpace(code)))
	if err != nil {
		return fmt.Errorf("store: redeem coupon: %w", err)
	}
	return nil
}

func nullTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return tsUTC(*t)
}

func nullInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}
