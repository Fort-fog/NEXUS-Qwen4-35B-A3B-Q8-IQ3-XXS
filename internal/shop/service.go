// Package shop implements the storefront commerce backend: server-side
// persistent carts, the pricing engine, checkout with real order creation,
// order lookup/cancellation and optional customer accounts.
//
// Design notes
//
//   - A cart is a row in the sessions table (kind "cart") plus cart_items and
//     cart_state. Because the cart lives in SQLite it survives restarts and
//     works across devices that present the same cookie.
//   - Prices, stock, taxes and shipping are always recomputed from the
//     database. Nothing the client sends is trusted except product references
//     and quantities.
//   - Payment is simulated. There is no external payment provider: checkout
//     assigns an internal reference and marks the order paid. The UI and API
//     label it explicitly.
package shop

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"nexus/internal/auth"
	"nexus/internal/store"
)

// Cookie names used by the storefront.
const (
	// CartCookieName holds the anonymous (or guest) cart session id.
	CartCookieName = "nexus_cart"
	// CSRFCookieName is the readable half of the double-submit CSRF token.
	CSRFCookieName = "nexus_csrf"
	// CustomerCookieName holds the signed-in customer session id.
	CustomerCookieName = "nexus_session"
)

// Defaults for the commerce service.
const (
	// DefaultCartTTL is how long an untouched cart stays alive.
	DefaultCartTTL = 30 * 24 * time.Hour
	// DefaultCustomerTTL is how long a signed-in customer session stays valid.
	DefaultCustomerTTL = 30 * 24 * time.Hour
	// MaxCartQuantity bounds a single line independently of stock.
	MaxCartQuantity = 999
	// MaxCartLines bounds how many distinct products a cart may hold.
	MaxCartLines = 100
)

// ServiceOptions configures the commerce service.
type ServiceOptions struct {
	// CartTTL is the cart lifetime (default DefaultCartTTL).
	CartTTL time.Duration
	// CustomerTTL is the signed-in session lifetime (default DefaultCustomerTTL).
	CustomerTTL time.Duration
	// SecureCookies marks cookies Secure; the web layer sets this from the
	// configuration when TLS is terminated in front of the app.
	SecureCookies bool
	// Clock supplies "now" for expiry and coupon windows.
	Clock auth.Clock
}

func (o ServiceOptions) withDefaults() ServiceOptions {
	if o.CartTTL <= 0 {
		o.CartTTL = DefaultCartTTL
	}
	if o.CustomerTTL <= 0 {
		o.CustomerTTL = DefaultCustomerTTL
	}
	if o.Clock == nil {
		o.Clock = auth.SystemClock{}
	}
	return o
}

// Service is the commerce backend.
type Service struct {
	st  *store.Store
	opt ServiceOptions
}

// New builds the commerce service.
func New(st *store.Store, opt ServiceOptions) *Service {
	return &Service{st: st, opt: opt.withDefaults()}
}

// Store exposes the underlying store (used by the web layer for templates).
func (s *Service) Store() *store.Store { return s.st }

// Options returns the effective options.
func (s *Service) Options() ServiceOptions { return s.opt }

// CartCookieTTL is the lifetime written into the cart cookie.
func (s *Service) CartCookieTTL() time.Duration { return s.opt.CartTTL }

// ShippingRules reads the tax and shipping configuration from the settings
// table, falling back to sensible defaults for anything missing or malformed.
func (s *Service) ShippingRules(ctx context.Context) ShippingRules {
	rules := DefaultShippingRules()
	settings, err := s.st.GetSettings(ctx)
	if err != nil {
		return rules
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(settings[store.SettingFlatShip]), 10, 64); err == nil && v >= 0 {
		rules.FlatCents = v
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(settings[store.SettingExpressShip]), 10, 64); err == nil && v >= 0 {
		rules.ExpressCents = v
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(settings[store.SettingFreeShipAt]), 10, 64); err == nil && v >= 0 {
		rules.FreeThresholdCents = v
	}
	if v, err := strconv.ParseFloat(strings.TrimSpace(settings[store.SettingTaxRate]), 64); err == nil && v >= 0 && v < 1 {
		rules.TaxRate = v
	}
	if v := strings.TrimSpace(settings[store.SettingCurrency]); v != "" {
		rules.Currency = v
	}
	return rules
}

// now returns the service clock in UTC.
func (s *Service) now() time.Time { return s.opt.Clock.Now().UTC() }

// CartSession resolves the cart session for a cookie value. It returns the
// session and whether a new cart had to be created.
//
// A cookie that is missing, unknown, of the wrong kind or expired is replaced
// by a fresh cart: an old cookie must never be able to resurrect someone
// else's basket, and an expired one must not be honoured.
func (s *Service) CartSession(ctx context.Context, cookieValue string) (*store.Session, bool, error) {
	if cookieValue != "" {
		sess, err := s.st.GetSession(ctx, cookieValue)
		switch {
		case err == nil && sess.Kind == store.SessionKindCart && sess.ExpiresAt.After(s.now()):
			// Sliding expiry: touching the cart keeps it alive.
			if err := s.st.TouchSession(ctx, sess.ID, s.opt.CartTTL); err != nil {
				return nil, false, fmt.Errorf("shop: touch cart: %w", err)
			}
			sess.ExpiresAt = s.now().Add(s.opt.CartTTL)
			return sess, false, nil
		case err != nil && !errors.Is(err, store.ErrNotFound):
			return nil, false, fmt.Errorf("shop: load cart session: %w", err)
		}
	}
	sess, err := s.st.CreateSession(ctx, store.SessionKindCart, nil, nil,
		s.opt.CartTTL, "", "")
	if err != nil {
		return nil, false, fmt.Errorf("shop: create cart session: %w", err)
	}
	return sess, true, nil
}

// CartPeek resolves a live cart session from its cookie without ever creating
// one. Page views use it instead of CartSession for two reasons: a stale or
// unknown cookie must not allocate a session the browser will never present
// again, and the CSRF token rendered into a page has to belong to a session the
// browser can actually name on its next request.
func (s *Service) CartPeek(ctx context.Context, cookieValue string) (*store.Session, error) {
	if strings.TrimSpace(cookieValue) == "" {
		return nil, store.ErrNotFound
	}
	sess, err := s.st.GetSession(ctx, cookieValue)
	if err != nil {
		return nil, err
	}
	if sess.Kind != store.SessionKindCart || !sess.ExpiresAt.After(s.now()) {
		return nil, store.ErrNotFound
	}
	// Sliding expiry, exactly as CartSession applies it: looking at the basket
	// keeps it alive without resurrecting one that is gone.
	if err := s.st.TouchSession(ctx, sess.ID, s.opt.CartTTL); err != nil {
		return nil, fmt.Errorf("shop: touch cart: %w", err)
	}
	sess.ExpiresAt = s.now().Add(s.opt.CartTTL)
	return sess, nil
}

// DropSession deletes a session (logout, or discarding a replaced cart).
func (s *Service) DropSession(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	if err := s.st.DeleteSession(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("shop: delete session: %w", err)
	}
	return nil
}
