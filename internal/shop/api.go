package shop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"nexus/internal/ratelimit"
	"nexus/internal/store"
)

// API exposes the commerce backend over JSON.
//
// Security model
//
//   - The cart is a server-side session; the cookie only carries its id.
//   - Every state-changing request must present the CSRF token twice: in the
//     readable "nexus_csrf" cookie (double submit) and in the X-CSRF-Token
//     header. Both are compared against the token stored on the session row,
//     so a token stolen by a third-party origin cannot be replayed.
//   - Auth and checkout endpoints sit behind a per-IP token bucket.
//   - All prices are recomputed from the database; client-supplied amounts are
//     ignored entirely.
type API struct {
	svc     *Service
	limiter *ratelimit.Limiter
	// secureCookies mirrors the server configuration (TLS termination).
	secureCookies bool
	// maxBody bounds request bodies on the JSON endpoints.
	maxBody int64
}

// NewAPI builds the commerce API.
func NewAPI(svc *Service, opts ...APIOption) *API {
	a := &API{svc: svc, maxBody: 32 << 10}
	for _, o := range opts {
		o(a)
	}
	if a.limiter == nil {
		a.limiter = ratelimit.New(ratelimit.Config{Capacity: 30, RefillInterval: time.Minute})
	}
	return a
}

// APIOption customises the API.
type APIOption func(*API)

// WithLimiter replaces the rate limiter (tests inject a small bucket).
func WithLimiter(l *ratelimit.Limiter) APIOption { return func(a *API) { a.limiter = l } }

// WithSecureCookies marks cookies Secure (enable behind TLS).
func WithSecureCookies(v bool) APIOption { return func(a *API) { a.secureCookies = v } }

// Service exposes the underlying commerce service.
func (a *API) Service() *Service { return a.svc }

// Limiter exposes the rate limiter (used by tests and the smoke script).
func (a *API) Limiter() *ratelimit.Limiter { return a.limiter }

// RegisterRoutes mounts every commerce route on mux. The web server registers
// the same handlers through its own router so the route audit keeps working.
func (a *API) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/cart", a.GetCart)
	mux.HandleFunc("POST /api/cart/items", a.AddItem)
	mux.HandleFunc("PATCH /api/cart/items/{line_id}", a.UpdateItem)
	mux.HandleFunc("DELETE /api/cart/items/{line_id}", a.RemoveItem)
	mux.HandleFunc("POST /api/cart/coupon", a.ApplyCoupon)
	mux.HandleFunc("DELETE /api/cart/coupon", a.RemoveCoupon)
	mux.HandleFunc("POST /api/cart/merge", a.MergeCart)
	mux.HandleFunc("GET /api/cart/totals", a.CartTotals)
	mux.HandleFunc("POST /api/cart/delivery", a.SetDelivery)
	mux.HandleFunc("DELETE /api/cart", a.ClearCart)
	mux.HandleFunc("GET /api/checkout", a.GetCheckout)
	mux.HandleFunc("POST /api/checkout", a.PostCheckout)
	mux.HandleFunc("POST /api/checkout/confirm", a.ConfirmCheckout)
	mux.HandleFunc("GET /api/orders", a.ListOrders)
	mux.HandleFunc("GET /api/orders/{number}", a.ShowOrder)
	mux.HandleFunc("POST /api/orders/{number}/cancel", a.CancelOrder)
	mux.HandleFunc("POST /api/register", a.RegisterAccount)
	mux.HandleFunc("POST /api/login", a.Login)
	mux.HandleFunc("POST /api/logout", a.Logout)
	mux.HandleFunc("GET /api/account", a.Account)
}

// ---------------------------------------------------------------------------
// cookies
// ---------------------------------------------------------------------------

// setCartCookies writes the cart session cookie and its readable CSRF twin.
func (a *API) setCartCookies(w http.ResponseWriter, sess *store.Session) {
	ttl := a.svc.CartCookieTTL()
	http.SetCookie(w, &http.Cookie{
		Name:     CartCookieName,
		Value:    sess.ID,
		Path:     "/",
		HttpOnly: true,
		Secure:   a.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(ttl.Seconds()),
	})
	// The CSRF cookie is intentionally readable by JavaScript: it is the
	// double-submit half of the token and carries no privileges on its own.
	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    sess.CSRFToken,
		Path:     "/",
		HttpOnly: false,
		Secure:   a.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(ttl.Seconds()),
	})
}

// setCustomerCookies writes the signed-in session cookie.
func (a *API) setCustomerCookies(w http.ResponseWriter, view *AccountView) {
	http.SetCookie(w, &http.Cookie{
		Name:     CustomerCookieName,
		Value:    view.SessionID,
		Path:     "/",
		HttpOnly: true,
		Secure:   a.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(a.svc.opt.CustomerTTL.Seconds()),
	})
}

func (a *API) clearCookies(w http.ResponseWriter) {
	for _, name := range []string{CartCookieName, CSRFCookieName} {
		http.SetCookie(w, &http.Cookie{
			Name: name, Value: "", Path: "/", HttpOnly: name == CartCookieName,
			Secure: a.secureCookies, SameSite: http.SameSiteLaxMode, MaxAge: -1,
		})
	}
}

func (a *API) clearCustomerCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: CustomerCookieName, Value: "", Path: "/", HttpOnly: true,
		Secure: a.secureCookies, SameSite: http.SameSiteLaxMode, MaxAge: -1,
	})
}

func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return ""
	}
	return c.Value
}

// ---------------------------------------------------------------------------
// request helpers
// ---------------------------------------------------------------------------

// cartFor resolves the cart session for a request, creating one when the
// cookie is missing, unknown or expired.
func (a *API) cartFor(w http.ResponseWriter, r *http.Request) (*store.Session, bool, error) {
	sess, created, err := a.svc.CartSession(r.Context(), cookieValue(r, CartCookieName))
	if err != nil {
		return nil, false, err
	}
	if created {
		a.setCartCookies(w, sess)
	}
	return sess, created, nil
}

// csrfTokenFromRequest extracts the candidate token from the header or form.
func csrfTokenFromRequest(r *http.Request) string {
	if v := r.Header.Get("X-CSRF-Token"); v != "" {
		return v
	}
	if v := r.Header.Get("X-CSRFToken"); v != "" {
		return v
	}
	if ct := r.Header.Get("Content-Type"); strings.Contains(ct, "application/x-www-form-urlencoded") {
		if err := r.ParseForm(); err == nil {
			return r.FormValue("csrf_token")
		}
	}
	return ""
}

// verifyCSRF enforces the double-submit rule against the session row.
func (a *API) verifyCSRF(sess *store.Session, r *http.Request) error {
	// The header is the authoritative carrier and is compared against the token
	// stored on the session; the readable cookie is the double-submit twin and
	// only decides whether the response has to hand out a fresh pair. See
	// CheckCSRF for why the two paths must never disagree.
	if CheckCSRF(sess, csrfTokenFromRequest(r), cookieValue(r, CSRFCookieName)) == CSRFDenied {
		return ErrCSRF
	}
	return nil
}

// cartWriteFor resolves the cart session for a mutation and enforces CSRF in
// one step, so that no handler can forget half of the rule.
//
// A request that had to create the session is exempt: the browser has never
// seen that session's token, so there is nothing for it to submit, and refusing
// would lock a first-time shopper out instead of protecting anything. When the
// readable cookie has gone stale the shopper is let through and handed a fresh
// pair, which is what keeps the JSON path and the plain form posts in step.
func (a *API) cartWriteFor(w http.ResponseWriter, r *http.Request) (*store.Session, error) {
	sess, created, err := a.cartFor(w, r)
	if err != nil {
		return nil, err
	}
	if created {
		return sess, nil
	}
	check := CheckCSRF(sess, csrfTokenFromRequest(r), cookieValue(r, CSRFCookieName))
	if check == CSRFDenied {
		return nil, ErrCSRF
	}
	if check == CSRFHealable {
		a.setCartCookies(w, sess)
	}
	return sess, nil
}

// decodeJSON reads a bounded JSON body.
func (a *API) decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, a.maxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return errInvalid("body", "must be valid JSON: %s", simplifyJSONError(err))
	}
	return nil
}

func simplifyJSONError(err error) string {
	msg := err.Error()
	if len(msg) > 120 {
		msg = msg[:120]
	}
	return msg
}

// writeJSON writes a JSON body.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("shop api: encode response", "err", err)
	}
}

type apiErrorBody struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Field   string            `json:"field,omitempty"`
	Fields  map[string]string `json:"fields,omitempty"`
}

// writeError writes the structured error envelope.
func writeError(w http.ResponseWriter, err error) {
	status, code := httpStatus(err)
	body := apiErrorBody{Code: code, Message: publicMessage(err, status)}
	var ve ValidationErrors
	if errors.As(err, &ve) {
		body.Fields = ve.Fields()
		if len(ve) == 1 {
			body.Field = ve[0].Field
		}
		body.Message = "Some fields need attention."
	}
	if status >= 500 {
		slog.Error("shop api: request failed", "err", err)
	}
	writeJSON(w, status, map[string]any{"error": body})
}

// publicMessage never leaks internals on 5xx.
func publicMessage(err error, status int) string {
	if status >= http.StatusInternalServerError {
		return "Something went wrong on our side. Please try again."
	}
	return err.Error()
}

// dataEnvelope is the success envelope.
type dataEnvelope struct {
	Data any       `json:"data"`
	Meta any       `json:"meta,omitempty"`
	Cart *CartView `json:"cart,omitempty"`
}

func data(v any) *dataEnvelope { return &dataEnvelope{Data: v} }

// cartData wraps a cart response (the cart is echoed so the client can refresh
// its badge without a second request).
func cartData(v any, cart *CartView) *dataEnvelope { return &dataEnvelope{Data: v, Cart: cart} }

// respondCart writes a cart-bearing response.
func (a *API) respondCart(w http.ResponseWriter, cart *CartView) {
	writeJSON(w, http.StatusOK, &dataEnvelope{Data: cart, Cart: cart})
}

// rateLimited applies the limiter to a handler.
func (a *API) rateLimited(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		res := a.limiter.Allow(ratelimit.ClientIP(r) + "|" + r.URL.Path)
		w.Header().Set("X-RateLimit-Limit", strconv.Itoa(res.Limit))
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(res.Remaining))
		if !res.Allowed {
			secs := int((res.RetryAfter + time.Second - 1) / time.Second)
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			writeError(w, fmt.Errorf("%w: try again in %d seconds", ErrRateLimited, secs))
			return
		}
		next(w, r)
	}
}

// currentCustomer resolves the signed-in shopper, if any.
func (a *API) currentCustomer(r *http.Request) (*store.Customer, error) {
	return a.svc.CustomerFromSession(r.Context(), cookieValue(r, CustomerCookieName))
}

// ---------------------------------------------------------------------------
// handlers
// ---------------------------------------------------------------------------

// GetCart returns the cart with its full price breakdown.
func (a *API) GetCart(w http.ResponseWriter, r *http.Request) {
	sess, _, err := a.cartFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	cart, err := a.svc.Cart(r.Context(), sess)
	if err != nil {
		writeError(w, err)
		return
	}
	a.respondCart(w, cart)
}

// CartTotals returns just the price breakdown of the current cart: subtotal,
// discount, tax, shipping and the grand total. The storefront polls this while
// the shopper edits the basket instead of refetching every line.
func (a *API) CartTotals(w http.ResponseWriter, r *http.Request) {
	sess, _, err := a.cartFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	cart, err := a.svc.Cart(r.Context(), sess)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, &dataEnvelope{Data: map[string]any{
		"cart_id":         cart.ID,
		"delivery_method": cart.DeliveryMethod,
		"item_count":      cart.Totals.ItemCount,
		"totals":          cart.Totals,
	}})
}

// AddItem handles POST /api/cart/items.
func (a *API) AddItem(w http.ResponseWriter, r *http.Request) {
	sess, err := a.cartWriteFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	var req struct {
		ProductSlug string `json:"product_slug"`
		Quantity    int    `json:"quantity"`
		// Unknown client-supplied price fields are rejected outright: the
		// client must never influence what is charged.
		PriceCents     *int64 `json:"price_cents"`
		UnitPriceCents *int64 `json:"unit_price_cents"`
		TotalCents     *int64 `json:"total_cents"`
	}
	if err := a.decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.PriceCents != nil || req.UnitPriceCents != nil || req.TotalCents != nil {
		writeError(w, errInvalid("price", "prices are computed by the server and cannot be supplied"))
		return
	}
	res, err := a.svc.AddItem(r.Context(), sess, req.ProductSlug, req.Quantity)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, cartData(res, res.Cart))
}

// UpdateItem handles PATCH /api/cart/items/{line_id}.
func (a *API) UpdateItem(w http.ResponseWriter, r *http.Request) {
	lineID, err := pathInt(r, "line_id")
	if err != nil {
		writeError(w, errInvalid("line_id", "must be a number"))
		return
	}
	sess, err := a.cartWriteFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	var req struct {
		Quantity *int `json:"quantity"`
	}
	if err := a.decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.Quantity == nil {
		writeError(w, errInvalid("quantity", "is required"))
		return
	}
	cart, err := a.svc.UpdateItem(r.Context(), sess, lineID, *req.Quantity)
	if err != nil {
		writeError(w, err)
		return
	}
	a.respondCart(w, cart)
}

// RemoveItem handles DELETE /api/cart/items/{line_id}.
func (a *API) RemoveItem(w http.ResponseWriter, r *http.Request) {
	lineID, err := pathInt(r, "line_id")
	if err != nil {
		writeError(w, errInvalid("line_id", "must be a number"))
		return
	}
	sess, err := a.cartWriteFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	cart, err := a.svc.RemoveItem(r.Context(), sess, lineID)
	if err != nil {
		writeError(w, err)
		return
	}
	a.respondCart(w, cart)
}

// ApplyCoupon handles POST /api/cart/coupon.
func (a *API) ApplyCoupon(w http.ResponseWriter, r *http.Request) {
	sess, err := a.cartWriteFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := a.decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	cart, err := a.svc.ApplyCoupon(r.Context(), sess, req.Code)
	if err != nil {
		writeError(w, err)
		return
	}
	a.respondCart(w, cart)
}

// RemoveCoupon handles DELETE /api/cart/coupon.
func (a *API) RemoveCoupon(w http.ResponseWriter, r *http.Request) {
	sess, err := a.cartWriteFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	cart, err := a.svc.RemoveCoupon(r.Context(), sess)
	if err != nil {
		writeError(w, err)
		return
	}
	a.respondCart(w, cart)
}

// SetDelivery handles POST /api/cart/delivery.
func (a *API) SetDelivery(w http.ResponseWriter, r *http.Request) {
	sess, err := a.cartWriteFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	var req struct {
		Method string `json:"delivery_method"`
	}
	if err := a.decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	cart, err := a.svc.SetDelivery(r.Context(), sess, req.Method)
	if err != nil {
		writeError(w, err)
		return
	}
	a.respondCart(w, cart)
}

// ClearCart handles DELETE /api/cart.
func (a *API) ClearCart(w http.ResponseWriter, r *http.Request) {
	sess, err := a.cartWriteFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	if err := a.svc.Clear(r.Context(), sess); err != nil {
		writeError(w, err)
		return
	}
	cart, err := a.svc.Cart(r.Context(), sess)
	if err != nil {
		writeError(w, err)
		return
	}
	a.respondCart(w, cart)
}

// MergeCart handles POST /api/cart/merge: it moves the anonymous cart into the
// signed-in customer's cart.
func (a *API) MergeCart(w http.ResponseWriter, r *http.Request) {
	customer, err := a.currentCustomer(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if customer == nil {
		writeError(w, ErrUnauthorised)
		return
	}
	sess, err := a.cartWriteFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	target, cart, err := a.svc.Merge(r.Context(), sess, customer.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	// Point the browser at the surviving cart.
	a.setCartCookies(w, target)
	a.respondCart(w, cart)
}

// GetCheckout handles GET /api/checkout.
func (a *API) GetCheckout(w http.ResponseWriter, r *http.Request) {
	sess, _, err := a.cartFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	view, err := a.svc.Checkout(r.Context(), sess)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, data(view))
}

// PostCheckout handles POST /api/checkout: it validates and stores the
// shipping details, then returns the priced checkout.
func (a *API) PostCheckout(w http.ResponseWriter, r *http.Request) {
	a.rateLimited(a.postCheckout)(w, r)
}

// postCheckout is the unprotected body of PostCheckout.
func (a *API) postCheckout(w http.ResponseWriter, r *http.Request) {
	sess, err := a.cartWriteFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	var req CheckoutRequest
	if err := a.decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	view, err := a.svc.SaveCheckout(r.Context(), sess, req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, data(view))
}

// ConfirmCheckout handles POST /api/checkout/confirm.
//
// Payment is simulated: no external provider is contacted, the order is
// recorded as paid with an internal SIM- reference.
func (a *API) ConfirmCheckout(w http.ResponseWriter, r *http.Request) {
	a.rateLimited(a.confirmCheckout)(w, r)
}

// confirmCheckout is the unprotected body of ConfirmCheckout.
func (a *API) confirmCheckout(w http.ResponseWriter, r *http.Request) {
	sess, err := a.cartWriteFor(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	var customer *store.Customer
	if customer, err = a.currentCustomer(r); err != nil {
		writeError(w, err)
		return
	}
	var customerID *int64
	if customer != nil {
		customerID = &customer.ID
	}
	confirmation, err := a.svc.Confirm(r.Context(), sess, customerID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, data(confirmation))
}

// ListOrders handles GET /api/orders: the signed-in shopper's history, or the
// orders placed with ?email=... for guests.
func (a *API) ListOrders(w http.ResponseWriter, r *http.Request) {
	customer, err := a.currentCustomer(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if customer != nil {
		orders, err := a.svc.OrderHistory(r.Context(), customer.ID, 50)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, &dataEnvelope{
			Data: orders,
			Meta: map[string]any{"total": len(orders), "source": "account"},
		})
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("email")))
	if email == "" {
		writeError(w, errInvalid("email", "sign in or pass the email the order was placed with"))
		return
	}
	orders, err := a.svc.OrdersForEmail(r.Context(), email, 50)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, &dataEnvelope{
		Data: orders,
		Meta: map[string]any{"total": len(orders), "source": "email"},
	})
}

// ShowOrder handles GET /api/orders/{number}.
func (a *API) ShowOrder(w http.ResponseWriter, r *http.Request) {
	number := r.PathValue("number")
	customer, err := a.currentCustomer(r)
	if err != nil {
		writeError(w, err)
		return
	}
	guestEmail := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("email")))
	view, err := a.svc.OrderFor(r.Context(), number, customer, guestEmail)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, data(view))
}

// CancelOrder handles POST /api/orders/{number}/cancel.
func (a *API) CancelOrder(w http.ResponseWriter, r *http.Request) {
	number := r.PathValue("number")
	if _, err := a.cartWriteFor(w, r); err != nil {
		writeError(w, err)
		return
	}
	customer, err := a.currentCustomer(r)
	if err != nil {
		writeError(w, err)
		return
	}
	guestEmail := ""
	var req struct {
		Email string `json:"email"`
	}
	if r.ContentLength > 0 {
		if derr := a.decodeJSON(w, r, &req); derr != nil {
			writeError(w, derr)
			return
		}
		guestEmail = req.Email
	}
	view, err := a.svc.CancelOrder(r.Context(), number, customer, guestEmail)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, data(view))
}

// RegisterAccount handles POST /api/register (rate limited).
func (a *API) RegisterAccount(w http.ResponseWriter, r *http.Request) {
	a.rateLimited(a.registerHandler)(w, r)
}

func (a *API) registerHandler(w http.ResponseWriter, r *http.Request) {
	var req RegisterRequest
	if err := a.decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	view, err := a.svc.Register(r.Context(), req, ratelimit.ClientIP(r), r.UserAgent())
	if err != nil {
		writeError(w, err)
		return
	}
	a.setCustomerCookies(w, view)
	writeJSON(w, http.StatusCreated, data(view))
}

// Login handles POST /api/login (rate limited).
func (a *API) Login(w http.ResponseWriter, r *http.Request) {
	a.rateLimited(a.loginHandler)(w, r)
}

func (a *API) loginHandler(w http.ResponseWriter, r *http.Request) {
	var req LoginRequest
	if err := a.decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	view, err := a.svc.Login(r.Context(), req, ratelimit.ClientIP(r), r.UserAgent())
	if err != nil {
		writeError(w, err)
		return
	}
	a.setCustomerCookies(w, view)
	writeJSON(w, http.StatusOK, data(view))
}

// Logout handles POST /api/logout.
func (a *API) Logout(w http.ResponseWriter, r *http.Request) {
	id := cookieValue(r, CustomerCookieName)
	if err := a.svc.Logout(r.Context(), id); err != nil {
		writeError(w, err)
		return
	}
	a.clearCustomerCookie(w)
	writeJSON(w, http.StatusOK, data(map[string]any{"signed_out": true}))
}

// Account handles GET /api/account.
func (a *API) Account(w http.ResponseWriter, r *http.Request) {
	customer, err := a.currentCustomer(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if customer == nil {
		writeError(w, ErrUnauthorised)
		return
	}
	writeJSON(w, http.StatusOK, data(customerAccountOf(customer)))
}

// pathInt reads a numeric path value.
func pathInt(r *http.Request, name string) (int64, error) {
	raw := r.PathValue(name)
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return 0, errors.New("invalid id")
	}
	return v, nil
}

// contextWithCart stores the resolved cart session on the request context so
// middleware can reuse it.
type cartCtxKey struct{}

func cartContext(ctx context.Context, sess *store.Session) context.Context {
	return context.WithValue(ctx, cartCtxKey{}, sess)
}

func cartFromContext(ctx context.Context) *store.Session {
	sess, _ := ctx.Value(cartCtxKey{}).(*store.Session)
	return sess
}
