package shop

import (
	"strings"
	"testing"
	"time"

	"nexus/internal/store"
)

func timePtr(t time.Time) *time.Time { return &t }

func int64PtrT(v int64) *int64 { return &v }

// TestQuoteMathIsTableDriven covers the whole pricing pipeline: subtotal,
// coupon discount, tax on the discounted amount, delivery cost (including free
// shipping above the threshold) and the final total.
func TestQuoteMathIsTableDriven(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

	rules := ShippingRules{
		FlatCents:          999,
		ExpressCents:       2499,
		FreeThresholdCents: 15000,
		TaxRate:            0.0825,
		Currency:           "USD",
	}

	percent := &store.Coupon{
		Code: "NEXUS10", Kind: store.CouponKindPercent, Value: 10,
		MinSubtotalCents: 5000, MaxDiscountCents: int64PtrT(5000), Active: true,
	}
	expired := &store.Coupon{
		Code: "OLD", Kind: store.CouponKindPercent, Value: 50, Active: true,
		ExpiresAt: timePtr(now.Add(-time.Hour)),
	}

	tests := []struct {
		name    string
		lines   []PricedLine
		rules   ShippingRules
		coupon  *store.Coupon
		method  string
		want    Totals
		wantErr string
	}{
		{
			name:   "empty cart with standard delivery",
			lines:  nil,
			rules:  rules,
			method: store.DeliveryStandard,
			want: Totals{
				SubtotalCents: 0, TaxableCents: 0, TaxCents: 0,
				ShippingCents: 999, TotalCents: 999,
				Currency: "USD", DeliveryMethod: "standard", TaxRate: "0.0825",
			},
		},
		{
			name:   "single line, standard delivery below the free threshold",
			lines:  []PricedLine{{Quantity: 2, PriceCents: 5900}},
			rules:  rules,
			method: store.DeliveryStandard,
			want: Totals{
				SubtotalCents: 11800, TaxableCents: 11800, TaxCents: 974, // 11800*0.0825 = 973.5 → 974
				ShippingCents: 999, TotalCents: 13773, ItemCount: 2,
				Currency: "USD", DeliveryMethod: "standard", TaxRate: "0.0825",
			},
		},
		{
			name:   "standard delivery becomes free at the threshold",
			lines:  []PricedLine{{Quantity: 3, PriceCents: 5900}},
			rules:  rules,
			method: store.DeliveryStandard,
			want: Totals{
				SubtotalCents: 17700, TaxableCents: 17700, TaxCents: 1460, // 1460.25 → 1460
				ShippingCents: 0, FreeShipping: true, TotalCents: 19160, ItemCount: 3,
				Currency: "USD", DeliveryMethod: "standard", TaxRate: "0.0825",
			},
		},
		{
			name:   "express delivery is never free",
			lines:  []PricedLine{{Quantity: 5, PriceCents: 5900}},
			rules:  rules,
			method: store.DeliveryExpress,
			want: Totals{
				SubtotalCents: 29500, TaxableCents: 29500, TaxCents: 2434, // 2433.75 → 2434
				ShippingCents: 2499, TotalCents: 34433, ItemCount: 5,
				Currency: "USD", DeliveryMethod: "express", TaxRate: "0.0825",
			},
		},
		{
			name:   "pickup is always free",
			lines:  []PricedLine{{Quantity: 1, PriceCents: 1000}},
			rules:  rules,
			method: store.DeliveryPickup,
			want: Totals{
				SubtotalCents: 1000, TaxableCents: 1000, TaxCents: 83, // 82.5 → 83
				ShippingCents: 0, TotalCents: 1083, ItemCount: 1,
				Currency: "USD", DeliveryMethod: "pickup", TaxRate: "0.0825",
			},
		},
		{
			name:   "percent coupon is applied before tax",
			lines:  []PricedLine{{Quantity: 4, PriceCents: 5900}},
			rules:  rules,
			coupon: percent,
			method: store.DeliveryStandard,
			want: Totals{
				SubtotalCents: 23600, DiscountCents: 2360, TaxableCents: 21240,
				TaxCents:      1752, // 21240*0.0825 = 1752.3
				ShippingCents: 0, FreeShipping: true, TotalCents: 22992, ItemCount: 4,
				CouponCode: "NEXUS10", Currency: "USD",
				DeliveryMethod: "standard", TaxRate: "0.0825",
			},
		},
		{
			name:   "percent coupon respects its maximum discount",
			lines:  []PricedLine{{Quantity: 20, PriceCents: 5900}},
			rules:  rules,
			coupon: percent,
			method: store.DeliveryExpress,
			want: Totals{
				SubtotalCents: 118000, DiscountCents: 5000, TaxableCents: 113000,
				TaxCents:      9323, // 9322.5 → 9323
				ShippingCents: 2499, TotalCents: 124822, ItemCount: 20,
				CouponCode: "NEXUS10", Currency: "USD",
				DeliveryMethod: "express", TaxRate: "0.0825",
			},
		},
		{
			name:   "fixed coupon is capped at the subtotal",
			lines:  []PricedLine{{Quantity: 1, PriceCents: 1000}},
			rules:  rules,
			coupon: &store.Coupon{Code: "FLAT25", Kind: store.CouponKindFixed, Value: 2500, Active: true},
			method: store.DeliveryPickup,
			want: Totals{
				SubtotalCents: 1000, DiscountCents: 1000, TaxableCents: 0, TaxCents: 0,
				ShippingCents: 0, TotalCents: 0, ItemCount: 1,
				CouponCode: "FLAT25", Currency: "USD",
				DeliveryMethod: "pickup", TaxRate: "0.0825",
			},
		},
		{
			name:    "expired coupon is rejected",
			lines:   []PricedLine{{Quantity: 5, PriceCents: 5900}},
			rules:   rules,
			coupon:  expired,
			method:  store.DeliveryStandard,
			wantErr: "coupon OLD has expired",
		},
		{
			name:    "unknown delivery method is rejected",
			lines:   []PricedLine{{Quantity: 1, PriceCents: 1000}},
			rules:   rules,
			method:  "telepathy",
			wantErr: "unknown delivery method",
		},
		{
			name:   "zero tax rate is honoured",
			lines:  []PricedLine{{Quantity: 3, PriceCents: 333}},
			rules:  ShippingRules{FlatCents: 500, FreeThresholdCents: 100000, TaxRate: 0, Currency: "EUR"},
			method: store.DeliveryStandard,
			want: Totals{
				SubtotalCents: 999, TaxableCents: 999, TaxCents: 0,
				ShippingCents: 500, TotalCents: 1499, ItemCount: 3,
				Currency: "EUR", DeliveryMethod: "standard", TaxRate: "0.0000",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Quote(tc.lines, tc.rules, tc.coupon, tc.method, now)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("Quote() = %+v, want error containing %q", got, tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Quote() error: %v", err)
			}
			if got != tc.want {
				t.Errorf("Quote() =\n%+v\nwant\n%+v", got, tc.want)
			}
			// The total must always equal the arithmetic definition.
			if sum := got.SubtotalCents - got.DiscountCents + got.TaxCents + got.ShippingCents; sum != got.TotalCents {
				t.Errorf("total %d != subtotal-discount+tax+shipping (%d)", got.TotalCents, sum)
			}
		})
	}
}

// TestCouponDiscountRules covers every rejection path of the coupon engine.
func TestCouponDiscountRules(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	limit := int64(3)

	tests := []struct {
		name     string
		coupon   *store.Coupon
		subtotal int64
		want     int64
		wantErr  string
	}{
		{name: "percent of a small subtotal", coupon: &store.Coupon{Code: "P", Kind: store.CouponKindPercent, Value: 10, Active: true}, subtotal: 1000, want: 100},
		{name: "percent rounds half up", coupon: &store.Coupon{Code: "P", Kind: store.CouponKindPercent, Value: 15, Active: true}, subtotal: 999, want: 150}, // 149.85 → 150
		{name: "percent capped by max discount", coupon: &store.Coupon{Code: "P", Kind: store.CouponKindPercent, Value: 50, MaxDiscountCents: int64PtrT(2000), Active: true}, subtotal: 100000, want: 2000},
		{name: "percent cannot exceed 100", coupon: &store.Coupon{Code: "P", Kind: store.CouponKindPercent, Value: 101, Active: true}, subtotal: 1000, wantErr: "invalid percentage"},
		{name: "fixed amount", coupon: &store.Coupon{Code: "F", Kind: store.CouponKindFixed, Value: 2500, Active: true}, subtotal: 20000, want: 2500},
		{name: "fixed amount capped at the subtotal", coupon: &store.Coupon{Code: "F", Kind: store.CouponKindFixed, Value: 2500, Active: true}, subtotal: 1000, want: 1000},
		{name: "inactive coupon", coupon: &store.Coupon{Code: "X", Kind: store.CouponKindFixed, Value: 500, Active: false}, subtotal: 20000, wantErr: "not active"},
		{name: "not started yet", coupon: &store.Coupon{Code: "X", Kind: store.CouponKindFixed, Value: 500, Active: true, StartsAt: timePtr(now.Add(time.Hour))}, subtotal: 20000, wantErr: "not valid yet"},
		{name: "expired", coupon: &store.Coupon{Code: "X", Kind: store.CouponKindFixed, Value: 500, Active: true, ExpiresAt: timePtr(now.Add(-time.Minute))}, subtotal: 20000, wantErr: "has expired"},
		{name: "usage limit reached", coupon: &store.Coupon{Code: "X", Kind: store.CouponKindFixed, Value: 500, Active: true, UsageLimit: &limit, TimesUsed: 3}, subtotal: 20000, wantErr: "fully used"},
		{name: "usage limit not reached", coupon: &store.Coupon{Code: "X", Kind: store.CouponKindFixed, Value: 500, Active: true, UsageLimit: &limit, TimesUsed: 2}, subtotal: 20000, want: 500},
		{name: "below the minimum subtotal", coupon: &store.Coupon{Code: "X", Kind: store.CouponKindFixed, Value: 500, MinSubtotalCents: 15000, Active: true}, subtotal: 9000, wantErr: "needs a subtotal of at least 15000"},
		{name: "unknown kind", coupon: &store.Coupon{Code: "X", Kind: "bitcoin", Value: 500, Active: true}, subtotal: 20000, wantErr: "unknown kind"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CouponDiscount(tc.coupon, tc.subtotal, now)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("CouponDiscount() = %d, want error %q", got, tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("CouponDiscount() error: %v", err)
			}
			if got != tc.want {
				t.Errorf("discount = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestRoundCents documents the half-up rounding used for money.
func TestRoundCents(t *testing.T) {
	cases := map[float64]int64{
		0: 0, 0.4: 0, 0.5: 1, 1.5: 2, 2.4999: 2, -0.5: 0, 1460.25: 1460,
	}
	for in, want := range cases {
		if got := roundCents(in); got != want {
			t.Errorf("roundCents(%v) = %d, want %d", in, got, want)
		}
	}
}

// TestDeliveryOptions documents which method is free when.
func TestDeliveryOptions(t *testing.T) {
	rules := ShippingRules{FlatCents: 999, ExpressCents: 2499, FreeThresholdCents: 15000}
	below := rules.DeliveryOptions(1000)
	if !below[0].Free == false {
		t.Errorf("standard below the threshold should not be free: %+v", below[0])
	}
	atOrAbove := rules.DeliveryOptions(15000)
	if !atOrAbove[0].Free {
		t.Errorf("standard at the threshold should be free: %+v", atOrAbove[0])
	}
	if atOrAbove[1].Free {
		t.Errorf("express should never be free: %+v", atOrAbove[1])
	}
	if atOrAbove[2].Cents != 0 {
		t.Errorf("pickup should be free: %+v", atOrAbove[2])
	}
}
