package shop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"nexus/internal/store"
)

// OrderView maps a stored order onto its public JSON shape.
func (s *Service) OrderView(ctx context.Context, o *store.Order) (*OrderView, error) {
	view := &OrderView{
		Number:         o.Number,
		Status:         o.Status,
		Email:          o.Email,
		SubtotalCents:  o.SubtotalCents,
		DiscountCents:  o.DiscountCents,
		ShippingCents:  o.ShippingCents,
		TaxCents:       o.TaxCents,
		TotalCents:     o.TotalCents,
		Currency:       o.Currency,
		CouponCode:     o.CouponCode,
		DeliveryMethod: o.DeliveryMethod,
		PaymentRef:     o.PaymentRef,
		PaymentNote:    paymentNotice().Note,
		PlacedAt:       o.PlacedAt,
		CreatedAt:      o.CreatedAt,
		Cancellable:    o.Status == store.OrderStatusPending || o.Status == store.OrderStatusPaid,
		Items:          make([]OrderItemView, 0, len(o.Items)),
	}
	if view.DeliveryMethod == "" {
		view.DeliveryMethod = store.DeliveryStandard
	}
	for _, it := range o.Items {
		view.Items = append(view.Items, OrderItemView{
			Name:           it.ProductName,
			SKU:            it.SKU,
			UnitPriceCents: it.UnitPriceCents,
			Quantity:       it.Quantity,
			LineTotalCents: it.LineTotalCents,
		})
	}
	if strings.TrimSpace(o.ShippingJSON) != "" && o.ShippingJSON != "{}" {
		var addr ShippingAddress
		if err := json.Unmarshal([]byte(o.ShippingJSON), &addr); err == nil {
			view.Shipping = addr
		}
	}
	return view, nil
}

// OrderFor returns an order only if the caller is allowed to see it: either an
// authenticated customer who owns it, or a guest who supplies the email the
// order was placed with.
//
// A guest that guesses an order number but cannot prove the email gets 404 (not
// 403) so the endpoint cannot be used to enumerate order numbers.
func (s *Service) OrderFor(ctx context.Context, number string, customer *store.Customer, guestEmail string) (*OrderView, error) {
	number = strings.ToUpper(strings.TrimSpace(number))
	order, err := s.st.GetOrderByNumber(ctx, number)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: order %s", ErrNotFound, number)
		}
		return nil, err
	}
	switch {
	case customer != nil && order.CustomerID != nil && *order.CustomerID == customer.ID:
		// owner
	case customer != nil && strings.EqualFold(order.Email, customer.Email):
		// guest checkout placed with the same address as the account
	case guestEmail != "" && strings.EqualFold(order.Email, strings.TrimSpace(guestEmail)):
		// guest lookup by order number + email
	default:
		return nil, fmt.Errorf("%w: order %s", ErrNotFound, number)
	}
	return s.OrderView(ctx, order)
}

// CancelOrder cancels an order the caller may act on. Only orders that are
// still pending or paid can be cancelled; anything further along the workflow
// returns ErrNotCancellable (409). Stock is returned to the catalogue.
func (s *Service) CancelOrder(ctx context.Context, number string, customer *store.Customer, guestEmail string) (*OrderView, error) {
	order, err := s.OrderFor(ctx, number, customer, guestEmail)
	if err != nil {
		return nil, err
	}
	stored, err := s.st.GetOrderByNumber(ctx, order.Number)
	if err != nil {
		return nil, err
	}
	if err := s.st.CancelOrder(ctx, stored.ID); err != nil {
		if errors.Is(err, store.ErrNotCancellable) {
			return nil, fmt.Errorf("%w: order %s is already %s", ErrNotCancellable, order.Number, stored.Status)
		}
		return nil, err
	}
	refreshed, err := s.st.GetOrder(ctx, stored.ID)
	if err != nil {
		return nil, err
	}
	return s.OrderView(ctx, refreshed)
}

// OrderHistory lists a customer's orders, newest first.
func (s *Service) OrderHistory(ctx context.Context, customerID int64, limit int) ([]OrderView, error) {
	orders, err := s.st.ListOrdersByCustomer(ctx, customerID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]OrderView, 0, len(orders))
	for i := range orders {
		v, err := s.OrderView(ctx, &orders[i])
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, nil
}

// OrdersForEmail lists the orders placed with an email address. Guest shoppers
// use it after checkout when they did not create an account.
func (s *Service) OrdersForEmail(ctx context.Context, email string, limit int) ([]OrderView, error) {
	page, err := s.st.ListOrders(ctx, store.OrderQuery{Search: email, PageSize: limit, Page: 1})
	if err != nil {
		return nil, err
	}
	out := make([]OrderView, 0, len(page.Orders))
	for _, o := range page.Orders {
		if !strings.EqualFold(o.Email, email) {
			continue
		}
		v, err := s.OrderView(ctx, &o)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, nil
}

// GetOrderByNumber is a thin wrapper so the HTTP layer does not need the store
// for the common lookup.
func (s *Service) GetOrderByNumber(ctx context.Context, number string) (*store.Order, error) {
	return s.st.GetOrderByNumber(ctx, number)
}
