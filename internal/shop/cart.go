package shop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"nexus/internal/store"
)

// CartView is the JSON shape of a cart: lines, applied coupon, delivery choice
// and the full server-computed breakdown.
type CartView struct {
	ID             string        `json:"id"`
	CSRFToken      string        `json:"csrf_token"`
	Lines          []CartLineOut `json:"lines"`
	Coupon         *Coupon       `json:"coupon,omitempty"`
	DeliveryMethod string        `json:"delivery_method"`
	Delivery       []DeliveryOut `json:"delivery_options"`
	Totals         Totals        `json:"totals"`
	UpdatedAt      time.Time     `json:"updated_at"`
}

// CartLineOut is one cart line as the storefront sees it. The unit price is
// always the live catalogue price.
type CartLineOut struct {
	ID           int64  `json:"id"`
	ProductID    int64  `json:"product_id"`
	Slug         string `json:"slug"`
	SKU          string `json:"sku"`
	Name         string `json:"name"`
	Brand        string `json:"brand"`
	UnitPrice    int64  `json:"unit_price_cents"`
	LineTotal    int64  `json:"line_total_cents"`
	Quantity     int    `json:"quantity"`
	Stock        int    `json:"stock"`
	Available    bool   `json:"available"`
	MaxQuantity  int    `json:"max_quantity"`
	NeedsStock   bool   `json:"needs_stock_attention"`
	OutOfRange   bool   `json:"quantity_exceeds_stock"`
	PriceChanged bool   `json:"price_changed"`
	Currency     string `json:"currency"`
}

// DeliveryOut is one delivery option with its cost at the current subtotal.
type DeliveryOut struct {
	Method string `json:"method"`
	Label  string `json:"label"`
	Cents  int64  `json:"cost_cents"`
	Free   bool   `json:"free"`
	Note   string `json:"note,omitempty"`
}

var deliveryLabels = map[string]string{
	store.DeliveryStandard: "Standard delivery",
	store.DeliveryExpress:  "Express delivery",
	store.DeliveryPickup:   "Store pickup",
}

var deliveryNotes = map[string]string{
	store.DeliveryStandard: "3-5 business days",
	store.DeliveryExpress:  "Next business day",
	store.DeliveryPickup:   "Collect from the NEXUS flagship store",
}

// Cart builds the full view of a cart session.
func (s *Service) Cart(ctx context.Context, sess *store.Session) (*CartView, error) {
	lines, err := s.st.ListCartItems(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	state, err := s.st.GetCartState(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	out := make([]CartLineOut, 0, len(lines))
	priced := make([]PricedLine, 0, len(lines))
	for _, l := range lines {
		max := l.Stock
		if max > MaxCartQuantity {
			max = MaxCartQuantity
		}
		out = append(out, CartLineOut{
			ID:           l.ID,
			ProductID:    l.ProductID,
			Slug:         l.Slug,
			SKU:          l.SKU,
			Name:         l.Name,
			Brand:        l.Brand,
			UnitPrice:    l.PriceCents,
			LineTotal:    l.LineTotal(),
			Quantity:     l.Quantity,
			Stock:        l.Stock,
			Available:    l.Available,
			MaxQuantity:  max,
			NeedsStock:   l.Stock > 0 && l.Quantity > l.Stock,
			OutOfRange:   l.Quantity > l.Stock || !l.Available,
			PriceChanged: false, // the price is always the live one
			Currency:     l.Currency,
		})
		priced = append(priced, PricedLine{Quantity: l.Quantity, PriceCents: l.PriceCents})
	}

	method := state.DeliveryMethod
	if method == "" {
		method = store.DeliveryStandard
	}
	rules := s.ShippingRules(ctx)
	var coupon *store.Coupon
	if state.CouponCode != "" {
		c, err := s.st.GetCoupon(ctx, state.CouponCode)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				// A coupon that no longer exists must not break the cart;
				// drop it quietly.
				_ = s.st.SetCartCoupon(ctx, sess.ID, "")
			} else {
				return nil, err
			}
		} else {
			// An expired or exhausted coupon is dropped too: the totals must
			// always be payable as shown.
			if _, derr := CouponDiscount(c, sumPriced(priced), s.now()); derr != nil {
				_ = s.st.SetCartCoupon(ctx, sess.ID, "")
			} else {
				coupon = c
			}
		}
	}

	totals, err := Quote(priced, rules, coupon, method, s.now())
	if err != nil {
		return nil, err
	}

	// Surface coupon context on the line-level view when applicable.
	var couponOut *Coupon
	if coupon != nil {
		d, _ := CouponDiscount(coupon, totals.SubtotalCents, s.now())
		couponOut = &Coupon{
			Code:          strings.ToUpper(coupon.Code),
			Description:   coupon.Description,
			Kind:          coupon.Kind,
			Value:         coupon.Value,
			DiscountCents: d,
		}
	}

	options := rules.DeliveryOptions(totals.SubtotalCents)
	delivery := make([]DeliveryOut, 0, len(options))
	for _, o := range options {
		delivery = append(delivery, DeliveryOut{
			Method: o.Method,
			Label:  deliveryLabels[o.Method],
			Cents:  o.Cents,
			Free:   o.Free,
			Note:   firstNonEmpty(o.Note, deliveryNotes[o.Method]),
		})
	}

	return &CartView{
		ID:             sess.ID,
		CSRFToken:      sess.CSRFToken,
		Lines:          out,
		Coupon:         couponOut,
		DeliveryMethod: method,
		Delivery:       delivery,
		Totals:         totals,
		UpdatedAt:      state.UpdatedAt,
	}, nil
}

func sumPriced(lines []PricedLine) int64 {
	var sum int64
	for _, l := range lines {
		sum += int64(l.Quantity) * l.PriceCents
	}
	return sum
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// AddItemResult reports the cart after an add-to-cart call, including how much
// of the requested quantity could actually be added.
type AddItemResult struct {
	Line      CartLineOut `json:"line"`
	Requested int         `json:"requested"`
	Added     int         `json:"added"`
	Cart      *CartView   `json:"cart"`
}

// AddItem puts a product into the cart. Prices come from the catalogue; the
// quantity is bounded by stock and by MaxCartQuantity.
//
// When the existing line plus the request would exceed the stock the whole
// request is rejected with ErrStockShort (409) and a message that states how
// many units are actually available, so the UI can offer the right quantity.
func (s *Service) AddItem(ctx context.Context, sess *store.Session, slug string, quantity int) (*AddItemResult, error) {
	if quantity <= 0 {
		return nil, errInvalid("quantity", "must be a positive whole number")
	}
	if quantity > MaxCartQuantity {
		return nil, errInvalid("quantity", "must be %d or fewer", MaxCartQuantity)
	}
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return nil, errInvalid("product_slug", "is required")
	}
	product, err := s.st.GetProductBySlug(ctx, slug)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: no product with slug %q", ErrNotFound, slug)
		}
		return nil, err
	}
	if !product.IsPublished || product.DeletedAt != nil {
		return nil, fmt.Errorf("%w: product %q is not available", ErrNotFound, slug)
	}

	lines, err := s.st.ListCartItems(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	if len(lines) >= MaxCartLines && !containsProduct(lines, product.ID) {
		return nil, fmt.Errorf("%w: a cart holds at most %d products", ErrInvalidInput, MaxCartLines)
	}

	var existing, available int
	for _, l := range lines {
		if l.ProductID == product.ID {
			existing = l.Quantity
		}
	}
	available = product.Stock - existing
	if quantity > available {
		if available <= 0 {
			return nil, fmt.Errorf("%w: %s is out of stock", ErrStockShort, product.Name)
		}
		return nil, fmt.Errorf("%w: only %d of %s left in stock (you already have %d)",
			ErrStockShort, available, product.Name, existing)
	}

	if err := s.st.AddCartItem(ctx, sess.ID, product.ID, quantity); err != nil {
		return nil, err
	}
	line, err := s.st.GetCartLineByProduct(ctx, sess.ID, product.ID)
	if err != nil {
		return nil, err
	}
	cart, err := s.Cart(ctx, sess)
	if err != nil {
		return nil, err
	}
	return &AddItemResult{
		Line:      lineToOut(*line),
		Requested: quantity,
		Added:     quantity,
		Cart:      cart,
	}, nil
}

// UpdateItem sets the quantity of one line.
func (s *Service) UpdateItem(ctx context.Context, sess *store.Session, lineID int64, quantity int) (*CartView, error) {
	if quantity <= 0 {
		// A zero or negative quantity means "remove this line".
		if err := s.st.RemoveCartItem(ctx, sess.ID, lineID); err != nil {
			return nil, err
		}
		return s.Cart(ctx, sess)
	}
	if quantity > MaxCartQuantity {
		return nil, errInvalid("quantity", "must be %d or fewer", MaxCartQuantity)
	}
	line, err := s.st.GetCartLine(ctx, sess.ID, lineID)
	if err != nil {
		return nil, err
	}
	if !line.Available {
		return nil, fmt.Errorf("%w: %s is no longer available", ErrNotFound, line.Name)
	}
	if quantity > line.Stock {
		if line.Stock <= 0 {
			return nil, fmt.Errorf("%w: %s is out of stock", ErrStockShort, line.Name)
		}
		return nil, fmt.Errorf("%w: only %d of %s left in stock", ErrStockShort, line.Stock, line.Name)
	}
	if err := s.st.SetCartItemQuantity(ctx, sess.ID, lineID, quantity); err != nil {
		return nil, err
	}
	return s.Cart(ctx, sess)
}

// RemoveItem deletes one line from the cart.
func (s *Service) RemoveItem(ctx context.Context, sess *store.Session, lineID int64) (*CartView, error) {
	if err := s.st.RemoveCartItem(ctx, sess.ID, lineID); err != nil {
		return nil, err
	}
	return s.Cart(ctx, sess)
}

// ApplyCoupon validates a coupon against the current subtotal and stores it on
// the cart.
func (s *Service) ApplyCoupon(ctx context.Context, sess *store.Session, code string) (*CartView, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return nil, errInvalid("code", "is required")
	}
	c, err := s.st.GetCoupon(ctx, code)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: coupon %s does not exist", ErrCouponRejected, code)
		}
		return nil, err
	}
	lines, err := s.st.ListCartItems(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return nil, ErrCartEmpty
	}
	var priced []PricedLine
	for _, l := range lines {
		priced = append(priced, PricedLine{Quantity: l.Quantity, PriceCents: l.PriceCents})
	}
	if _, err := CouponDiscount(c, sumPriced(priced), s.now()); err != nil {
		return nil, err
	}
	if err := s.st.SetCartCoupon(ctx, sess.ID, code); err != nil {
		return nil, err
	}
	return s.Cart(ctx, sess)
}

// RemoveCoupon drops the applied coupon.
func (s *Service) RemoveCoupon(ctx context.Context, sess *store.Session) (*CartView, error) {
	if err := s.st.SetCartCoupon(ctx, sess.ID, ""); err != nil {
		return nil, err
	}
	return s.Cart(ctx, sess)
}

// SetDelivery records the chosen delivery method.
func (s *Service) SetDelivery(ctx context.Context, sess *store.Session, method string) (*CartView, error) {
	if method == "" {
		return nil, errInvalid("delivery_method", "is required")
	}
	lines, err := s.st.ListCartItems(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	var priced []PricedLine
	for _, l := range lines {
		priced = append(priced, PricedLine{Quantity: l.Quantity, PriceCents: l.PriceCents})
	}
	state, err := s.st.GetCartState(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	var coupon *store.Coupon
	if state.CouponCode != "" {
		if c, err := s.st.GetCoupon(ctx, state.CouponCode); err == nil {
			coupon = c
		}
	}
	if _, err := Quote(priced, s.ShippingRules(ctx), coupon, method, s.now()); err != nil {
		return nil, err
	}
	if err := s.st.SetCartDelivery(ctx, sess.ID, method); err != nil {
		return nil, err
	}
	return s.Cart(ctx, sess)
}

// Clear empties the cart.
func (s *Service) Clear(ctx context.Context, sess *store.Session) error {
	return s.st.ClearCart(ctx, sess.ID)
}

// Merge moves an anonymous cart into the customer's own cart (used right
// after sign-in) and returns the merged cart.
func (s *Service) Merge(ctx context.Context, anonymous *store.Session, customerID int64) (*store.Session, *CartView, error) {
	target, err := s.st.FindCustomerCart(ctx, customerID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return nil, nil, err
		}
		// The customer has no cart yet: adopt the anonymous one.
		if err := s.st.SetSessionCustomer(ctx, anonymous.ID, customerID); err != nil {
			return nil, nil, err
		}
		sess, err := s.st.GetSession(ctx, anonymous.ID)
		if err != nil {
			return nil, nil, err
		}
		cart, err := s.Cart(ctx, sess)
		if err != nil {
			return nil, nil, err
		}
		return sess, cart, nil
	}
	if target.ID == anonymous.ID {
		cart, err := s.Cart(ctx, target)
		return target, cart, err
	}
	// Move the anonymous lines into the customer's cart, clamped to stock.
	if err := s.st.MergeCartLines(ctx, anonymous.ID, target.ID); err != nil {
		return nil, nil, err
	}
	// Keep the newer coupon if the target has none.
	srcState, err := s.st.GetCartState(ctx, anonymous.ID)
	if err == nil && srcState.CouponCode != "" {
		dstState, err := s.st.GetCartState(ctx, target.ID)
		if err == nil && dstState.CouponCode == "" {
			if _, cerr := s.st.GetCoupon(ctx, srcState.CouponCode); cerr == nil {
				_ = s.st.SetCartCoupon(ctx, target.ID, srcState.CouponCode)
			}
		}
	}
	_ = s.st.ClearCart(ctx, anonymous.ID)
	if err := s.DropSession(ctx, anonymous.ID); err != nil {
		return nil, nil, err
	}
	cart, err := s.Cart(ctx, target)
	if err != nil {
		return nil, nil, err
	}
	return target, cart, nil
}

func containsProduct(lines []store.CartLine, productID int64) bool {
	for _, l := range lines {
		if l.ProductID == productID {
			return true
		}
	}
	return false
}

func lineToOut(l store.CartLine) CartLineOut {
	max := l.Stock
	if max > MaxCartQuantity {
		max = MaxCartQuantity
	}
	return CartLineOut{
		ID:          l.ID,
		ProductID:   l.ProductID,
		Slug:        l.Slug,
		SKU:         l.SKU,
		Name:        l.Name,
		Brand:       l.Brand,
		UnitPrice:   l.PriceCents,
		LineTotal:   l.LineTotal(),
		Quantity:    l.Quantity,
		Stock:       l.Stock,
		Available:   l.Available,
		MaxQuantity: max,
		OutOfRange:  l.Quantity > l.Stock || !l.Available,
		Currency:    l.Currency,
	}
}
