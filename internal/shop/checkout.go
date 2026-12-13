package shop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"nexus/internal/store"
)

// ShippingAddress is the delivery address collected at checkout.
type ShippingAddress struct {
	Name       string `json:"name"`
	Line1      string `json:"line1"`
	Line2      string `json:"line2,omitempty"`
	City       string `json:"city"`
	Region     string `json:"region"`
	PostalCode string `json:"postal_code"`
	Country    string `json:"country"`
	Phone      string `json:"phone,omitempty"`
}

// CheckoutRequest is the payload of POST /api/checkout.
type CheckoutRequest struct {
	Email          string          `json:"email"`
	Shipping       ShippingAddress `json:"shipping"`
	DeliveryMethod string          `json:"delivery_method"`
	Notes          string          `json:"notes,omitempty"`
}

// CheckoutView is what GET /api/checkout returns: everything the checkout page
// needs, priced server side.
type CheckoutView struct {
	Cart           *CartView       `json:"cart"`
	Email          string          `json:"email"`
	Shipping       ShippingAddress `json:"shipping"`
	DeliveryMethod string          `json:"delivery_method"`
	Ready          bool            `json:"ready"`
	Payment        PaymentNotice   `json:"payment"`
}

// PaymentNotice tells the client (and the UI) that payment is simulated.
type PaymentNotice struct {
	Simulated bool   `json:"simulated"`
	Label     string `json:"label"`
	Note      string `json:"note"`
}

// paymentNotice is the single source of truth for the "simulated payment"
// labelling shared by the API and (later) the storefront UI.
func paymentNotice() PaymentNotice {
	return PaymentNotice{
		Simulated: true,
		Label:     "Simulated payment",
		Note: "NEXUS runs without a payment provider: checkout records an internal " +
			"payment reference instead of charging a card. No real money moves.",
	}
}

// PaymentReference simulates a payment authorisation and returns an internal
// reference. It is clearly not a real gateway receipt: the value is prefixed
// and stored on the order so support can explain it.
func PaymentReference(now time.Time) (string, error) {
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("shop: generate payment reference: %w", err)
	}
	return fmt.Sprintf("SIM-%s-%s", now.UTC().Format("20060102"), strings.ToUpper(hex.EncodeToString(b))), nil
}

// ValidateCheckout checks a checkout request and returns the normalised
// request. Every rejected field is reported at once so the form can highlight
// all of them.
func (s *Service) ValidateCheckout(ctx context.Context, req CheckoutRequest) (CheckoutRequest, error) {
	var errs ValidationErrors

	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	if req.Email == "" {
		errs = append(errs, FieldError{Field: "email", Message: "is required"})
	} else if _, err := mail.ParseAddress(req.Email); err != nil {
		errs = append(errs, FieldError{Field: "email", Message: "must be a valid email address"})
	}

	req.Shipping.Name = strings.TrimSpace(req.Shipping.Name)
	if len([]rune(req.Shipping.Name)) < 2 {
		errs = append(errs, FieldError{Field: "shipping.name", Message: "is required"})
	}
	req.Shipping.Line1 = strings.TrimSpace(req.Shipping.Line1)
	if len([]rune(req.Shipping.Line1)) < 4 {
		errs = append(errs, FieldError{Field: "shipping.line1", Message: "must contain the street address"})
	}
	req.Shipping.City = strings.TrimSpace(req.Shipping.City)
	if req.Shipping.City == "" {
		errs = append(errs, FieldError{Field: "shipping.city", Message: "is required"})
	}
	req.Shipping.Region = strings.TrimSpace(req.Shipping.Region)
	if req.Shipping.Region == "" {
		errs = append(errs, FieldError{Field: "shipping.region", Message: "is required"})
	}
	req.Shipping.PostalCode = strings.TrimSpace(req.Shipping.PostalCode)
	if len([]rune(req.Shipping.PostalCode)) < 3 {
		errs = append(errs, FieldError{Field: "shipping.postal_code", Message: "must be a valid postal code"})
	}
	req.Shipping.Country = strings.ToUpper(strings.TrimSpace(req.Shipping.Country))
	if len([]rune(req.Shipping.Country)) != 2 {
		errs = append(errs, FieldError{Field: "shipping.country", Message: "must be a 2-letter country code"})
	}
	req.Shipping.Phone = strings.TrimSpace(req.Shipping.Phone)
	if req.Shipping.Phone != "" && len([]rune(req.Shipping.Phone)) < 6 {
		errs = append(errs, FieldError{Field: "shipping.phone", Message: "must be a valid phone number"})
	}

	req.DeliveryMethod = strings.TrimSpace(req.DeliveryMethod)
	if req.DeliveryMethod == "" {
		req.DeliveryMethod = store.DeliveryStandard
	}
	if !store.DeliveryMethodIsValid(req.DeliveryMethod) {
		errs = append(errs, FieldError{Field: "delivery_method",
			Message: "must be one of standard, express or pickup"})
	}

	if len(errs) > 0 {
		return CheckoutRequest{}, errs
	}
	return req, nil
}

// DeliveryMethodIsValid reports whether a delivery method is supported.
func DeliveryMethodIsValid(method string) bool { return store.DeliveryMethodIsValid(method) }

// Checkout loads the checkout page state for a cart.
func (s *Service) Checkout(ctx context.Context, sess *store.Session) (*CheckoutView, error) {
	cart, err := s.Cart(ctx, sess)
	if err != nil {
		return nil, err
	}
	state, err := s.st.GetCartState(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	addr := ShippingAddress{}
	if strings.TrimSpace(state.ShippingJSON) != "" && strings.TrimSpace(state.ShippingJSON) != "{}" {
		_ = json.Unmarshal([]byte(state.ShippingJSON), &addr)
	}
	return &CheckoutView{
		Cart:           cart,
		Email:          state.Email,
		Shipping:       addr,
		DeliveryMethod: cart.DeliveryMethod,
		Ready:          len(cart.Lines) > 0 && state.Email != "",
		Payment:        paymentNotice(),
	}, nil
}

// SaveCheckout validates and stores the checkout details on the cart without
// placing an order.
func (s *Service) SaveCheckout(ctx context.Context, sess *store.Session, req CheckoutRequest) (*CheckoutView, error) {
	clean, err := s.ValidateCheckout(ctx, req)
	if err != nil {
		return nil, err
	}
	cart, err := s.Cart(ctx, sess)
	if err != nil {
		return nil, err
	}
	if len(cart.Lines) == 0 {
		return nil, ErrCartEmpty
	}
	payload, err := json.Marshal(clean.Shipping)
	if err != nil {
		return nil, fmt.Errorf("shop: encode shipping address: %w", err)
	}
	if err := s.st.SetCartCheckout(ctx, sess.ID, clean.Email, string(payload)); err != nil {
		return nil, err
	}
	if err := s.st.SetCartDelivery(ctx, sess.ID, clean.DeliveryMethod); err != nil {
		return nil, err
	}
	return s.Checkout(ctx, sess)
}

// Confirmation is the response of a successful checkout.
type Confirmation struct {
	Order          OrderView     `json:"order"`
	Payment        PaymentNotice `json:"payment"`
	Message        string        `json:"message"`
	CustomerEmail  string        `json:"customer_email"`
	OrderNumberURL string        `json:"order_url"`
}

// OrderView is the public shape of an order.
type OrderView struct {
	Number         string          `json:"number"`
	Status         string          `json:"status"`
	Email          string          `json:"email"`
	SubtotalCents  int64           `json:"subtotal_cents"`
	DiscountCents  int64           `json:"discount_cents"`
	ShippingCents  int64           `json:"shipping_cents"`
	TaxCents       int64           `json:"tax_cents"`
	TotalCents     int64           `json:"total_cents"`
	Currency       string          `json:"currency"`
	CouponCode     string          `json:"coupon_code,omitempty"`
	DeliveryMethod string          `json:"delivery_method"`
	PaymentRef     string          `json:"payment_reference"`
	PaymentNote    string          `json:"payment_note"`
	PlacedAt       *time.Time      `json:"placed_at,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	Items          []OrderItemView `json:"items"`
	Shipping       ShippingAddress `json:"shipping_address"`
	Cancellable    bool            `json:"cancellable"`
}

// OrderItemView is one purchased line.
type OrderItemView struct {
	Name           string `json:"name"`
	SKU            string `json:"sku"`
	Slug           string `json:"slug,omitempty"`
	UnitPriceCents int64  `json:"unit_price_cents"`
	Quantity       int    `json:"quantity"`
	LineTotalCents int64  `json:"line_total_cents"`
}

// Confirm places the order: it re-prices the cart from the database, creates
// the order and its items in one transaction, decrements stock atomically,
// records the coupon use and empties the cart.
//
// Concurrency: the stock decrement is a guarded UPDATE inside the order
// transaction, so when two shoppers race for the last unit exactly one of them
// succeeds and the other receives ErrStockShort (409) with the cart intact.
func (s *Service) Confirm(ctx context.Context, sess *store.Session, customerID *int64) (*Confirmation, error) {
	cart, err := s.Cart(ctx, sess)
	if err != nil {
		return nil, err
	}
	if len(cart.Lines) == 0 {
		return nil, ErrCartEmpty
	}
	state, err := s.st.GetCartState(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	if state.Email == "" || state.ShippingJSON == "" || state.ShippingJSON == "{}" {
		return nil, errInvalid("email", "checkout details are incomplete; submit the shipping form first")
	}

	req := CheckoutRequest{Email: state.Email, DeliveryMethod: cart.DeliveryMethod}
	if err := json.Unmarshal([]byte(state.ShippingJSON), &req.Shipping); err != nil {
		return nil, fmt.Errorf("shop: read saved shipping address: %w", err)
	}
	clean, err := s.ValidateCheckout(ctx, req)
	if err != nil {
		return nil, err
	}

	lines, err := s.st.ListCartItems(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	items := make([]store.NewOrderItem, 0, len(lines))
	currency := ""
	for i, l := range lines {
		items = append(items, store.NewOrderItem{ProductID: l.ProductID, Quantity: l.Quantity})
		if i == 0 {
			currency = l.Currency
		} else if currency != "" && l.Currency != currency {
			return nil, fmt.Errorf("%w: the cart mixes currencies (%s and %s); please check out separately",
				ErrInvalidInput, currency, l.Currency)
		}
	}
	if currency == "" {
		currency = s.ShippingRules(ctx).Currency
	}

	// Prices are recomputed here from the live catalogue: cart.Totals is only
	// used as a cross-check, never trusted.
	totals, err := Quote(pricedLines(lines), s.ShippingRules(ctx), nil, cart.DeliveryMethod, s.now())
	if err != nil {
		return nil, err
	}
	// Re-apply the coupon so the stored order reflects the discount.
	discount, couponCode := int64(0), ""
	if state.CouponCode != "" {
		if c, cerr := s.st.GetCoupon(ctx, state.CouponCode); cerr == nil {
			d, derr := CouponDiscount(c, totals.SubtotalCents, s.now())
			if derr != nil {
				// The coupon stopped being valid while the shopper was typing
				// their address: drop it and charge the full price.
				_ = s.st.SetCartCoupon(ctx, sess.ID, "")
			} else {
				discount, couponCode = d, strings.ToUpper(c.Code)
			}
		}
	}
	taxable := totals.SubtotalCents - discount
	if taxable < 0 {
		taxable = 0
	}
	tax := roundCents(float64(taxable) * s.ShippingRules(ctx).TaxRate)
	ship, err := s.ShippingRules(ctx).DeliveryCostFor(cart.DeliveryMethod, totals.SubtotalCents)
	if err != nil {
		return nil, err
	}
	shippingCents := ship.Cents
	if ship.Free {
		shippingCents = 0
	}
	ref, err := PaymentReference(s.now())
	if err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(clean.Shipping)
	order, err := s.st.CreateOrder(ctx, store.NewOrder{
		CustomerID:   customerID,
		Email:        clean.Email,
		Currency:     currency,
		ShippingJSON: string(payload),
		Notes:        clean.Notes,
		// Simulated payment: the order is recorded as paid because there is
		// no gateway to charge. See PaymentReference.
		Status:         store.OrderStatusPaid,
		DiscountCents:  discount,
		CouponCode:     couponCode,
		DeliveryMethod: clean.DeliveryMethod,
		PaymentRef:     ref,
		Items:          items,
	}, shippingCents, tax)
	if err != nil {
		if isStockError(err) {
			return nil, fmt.Errorf("%w: the last units were just bought by someone else", ErrStockShort)
		}
		return nil, err
	}
	if couponCode != "" {
		if err := s.st.RedeemCoupon(ctx, couponCode); err != nil {
			return nil, err
		}
	}
	if customerID != nil {
		_ = s.st.TouchCustomerLogin(ctx, *customerID)
	}
	if err := s.st.ClearCart(ctx, sess.ID); err != nil {
		return nil, err
	}

	view, err := s.OrderView(ctx, order)
	if err != nil {
		return nil, err
	}
	return &Confirmation{
		Order: *view,
		// Simulated payment; see PaymentNotice.
		Payment:        paymentNotice(),
		Message:        "Thank you — your order is confirmed. This demo checkout is simulated: no card was charged.",
		CustomerEmail:  clean.Email,
		OrderNumberURL: "/api/orders/" + order.Number,
	}, nil
}

func pricedLines(lines []store.CartLine) []PricedLine {
	out := make([]PricedLine, 0, len(lines))
	for _, l := range lines {
		out = append(out, PricedLine{Quantity: l.Quantity, PriceCents: l.PriceCents})
	}
	return out
}

// isStockError recognises the store's stock guard failures.
func isStockError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "insufficient stock") ||
		strings.Contains(msg, "not enough stock")
}
