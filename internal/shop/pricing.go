package shop

import (
	"fmt"
	"math"
	"strings"
	"time"

	"nexus/internal/store"
)

// Money helpers. Everything is integer cents; the storefront formats these for
// display. roundCents implements half-up rounding so tax and coupon math never
// depends on floating point accumulation order.
func roundCents(v float64) int64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return int64(math.Floor(v + 0.5))
}

// DeliveryCost describes what one delivery method costs and whether it is free
// at the current subtotal.
type DeliveryCost struct {
	Method string
	Free   bool
	Cents  int64
	Note   string
}

// ShippingRules is the shipping/tax configuration read from the settings table.
type ShippingRules struct {
	FlatCents          int64
	ExpressCents       int64
	FreeThresholdCents int64
	TaxRate            float64
	Currency           string
}

// DefaultShippingRules is the fallback used when a setting is missing or
// unparsable. It mirrors the seeded demo values.
func DefaultShippingRules() ShippingRules {
	return ShippingRules{
		FlatCents:          999,
		ExpressCents:       2499,
		FreeThresholdCents: 15000,
		TaxRate:            0.0825,
		Currency:           "USD",
	}
}

// DeliveryOptions returns the cost of every delivery method for a subtotal.
//
//   - standard: flat rate, free at or above the configured threshold
//   - express:  flat express rate, never free (it is a paid upgrade)
//   - pickup:   always free (collect from the store)
func (r ShippingRules) DeliveryOptions(subtotal int64) []DeliveryCost {
	return []DeliveryCost{
		{
			Method: store.DeliveryStandard,
			Free:   r.FreeThresholdCents > 0 && subtotal >= r.FreeThresholdCents,
			Cents:  r.FlatCents,
		},
		{
			Method: store.DeliveryExpress,
			Cents:  r.ExpressCents,
		},
		{
			Method: store.DeliveryPickup,
			Note:   "Collect in store",
		},
	}
}

// DeliveryCostFor returns the effective cost of one method.
func (r ShippingRules) DeliveryCostFor(method string, subtotal int64) (DeliveryCost, error) {
	for _, o := range r.DeliveryOptions(subtotal) {
		if o.Method == method {
			if o.Free {
				return DeliveryCost{Method: o.Method, Free: true, Note: o.Note}, nil
			}
			return DeliveryCost{Method: o.Method, Cents: o.Cents, Note: o.Note}, nil
		}
	}
	return DeliveryCost{}, fmt.Errorf("%w: unknown delivery method %q", ErrInvalidInput, method)
}

// Totals is the full server-computed breakdown of a cart.
type Totals struct {
	SubtotalCents  int64  `json:"subtotal_cents"`
	DiscountCents  int64  `json:"discount_cents"`
	TaxableCents   int64  `json:"taxable_cents"`
	TaxCents       int64  `json:"tax_cents"`
	TaxRate        string `json:"tax_rate"`
	ShippingCents  int64  `json:"shipping_cents"`
	FreeShipping   bool   `json:"free_shipping"`
	TotalCents     int64  `json:"total_cents"`
	ItemCount      int    `json:"item_count"`
	Currency       string `json:"currency"`
	DeliveryMethod string `json:"delivery_method"`
	CouponCode     string `json:"coupon_code,omitempty"`
}

// Coupon is the evaluated coupon attached to a cart.
type Coupon struct {
	Code          string `json:"code"`
	Description   string `json:"description"`
	Kind          string `json:"kind"`
	Value         int64  `json:"value"`
	DiscountCents int64  `json:"discount_cents"`
}

// Quote computes the totals for a set of priced lines.
//
// The rules are deliberately simple and auditable:
//
//   - subtotal = sum(quantity * unit price) taken from the database
//   - discount = coupon rule applied to the subtotal (never more than it)
//   - tax      = tax rate applied to (subtotal - discount)
//   - shipping = delivery method cost, free above the threshold for standard
//   - total    = subtotal - discount + tax + shipping
func Quote(lines []PricedLine, rules ShippingRules, coupon *store.Coupon, method string, now time.Time) (Totals, error) {
	var subtotal int64
	count := 0
	for _, l := range lines {
		subtotal += int64(l.Quantity) * l.PriceCents
		count += l.Quantity
	}

	discount := int64(0)
	code := ""
	if coupon != nil {
		d, err := CouponDiscount(coupon, subtotal, now)
		if err != nil {
			return Totals{}, err
		}
		discount = d
		code = strings.ToUpper(coupon.Code)
	}

	taxable := subtotal - discount
	if taxable < 0 {
		taxable = 0
	}
	tax := roundCents(float64(taxable) * rules.TaxRate)
	if tax < 0 {
		tax = 0
	}

	ship, err := rules.DeliveryCostFor(method, subtotal)
	if err != nil {
		return Totals{}, err
	}

	return Totals{
		SubtotalCents:  subtotal,
		DiscountCents:  discount,
		TaxableCents:   taxable,
		TaxCents:       tax,
		TaxRate:        fmt.Sprintf("%.4f", rules.TaxRate),
		ShippingCents:  ship.Cents,
		FreeShipping:   ship.Free,
		TotalCents:     subtotal - discount + tax + ship.Cents,
		ItemCount:      count,
		Currency:       rules.Currency,
		DeliveryMethod: method,
		CouponCode:     code,
	}, nil
}

// PricedLine is the minimal view of a cart line the pricing engine needs.
type PricedLine struct {
	Quantity   int
	PriceCents int64
}

// CouponDiscount evaluates a coupon against a subtotal.
//
//   - percent: value percent of the subtotal, capped by max_discount_cents
//   - fixed:   a flat amount in cents, capped at the subtotal
//
// The coupon must be active, inside its validity window, under its usage limit
// and the subtotal must reach min_subtotal_cents.
func CouponDiscount(c *store.Coupon, subtotal int64, now time.Time) (int64, error) {
	if c == nil {
		return 0, nil
	}
	if !c.Active {
		return 0, fmt.Errorf("%w: coupon %s is not active", ErrCouponRejected, c.Code)
	}
	if c.StartsAt != nil && now.Before(*c.StartsAt) {
		return 0, fmt.Errorf("%w: coupon %s is not valid yet", ErrCouponRejected, c.Code)
	}
	if c.ExpiresAt != nil && now.After(*c.ExpiresAt) {
		return 0, fmt.Errorf("%w: coupon %s has expired", ErrCouponRejected, c.Code)
	}
	if c.UsageLimit != nil && c.TimesUsed >= *c.UsageLimit {
		return 0, fmt.Errorf("%w: coupon %s has been fully used", ErrCouponRejected, c.Code)
	}
	if subtotal < c.MinSubtotalCents {
		return 0, fmt.Errorf("%w: coupon %s needs a subtotal of at least %d",
			ErrCouponMinSubtotal, c.Code, c.MinSubtotalCents)
	}

	var discount int64
	switch c.Kind {
	case store.CouponKindPercent:
		if c.Value <= 0 || c.Value > 100 {
			return 0, fmt.Errorf("%w: coupon %s has an invalid percentage", ErrCouponRejected, c.Code)
		}
		discount = roundCents(float64(subtotal) * float64(c.Value) / 100)
		if c.MaxDiscountCents != nil && *c.MaxDiscountCents >= 0 && discount > *c.MaxDiscountCents {
			discount = *c.MaxDiscountCents
		}
	case store.CouponKindFixed:
		discount = c.Value
	default:
		return 0, fmt.Errorf("%w: coupon %s has an unknown kind", ErrCouponRejected, c.Code)
	}

	if discount > subtotal {
		discount = subtotal
	}
	if discount < 0 {
		discount = 0
	}
	return discount, nil
}
