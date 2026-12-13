package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"nexus/internal/ratelimit"
	"strconv"
	"strings"
	"time"

	"nexus/internal/imgsvc"
	"nexus/internal/shop"
	"nexus/internal/store"
)

// ---------------------------------------------------------------------------
// Cart forms (the no-JavaScript path; the JSON API does the same work)
// ---------------------------------------------------------------------------

// cartWrite prepares a cart mutation: it parses the form, resolves the cart
// session and enforces CSRF for anybody who already has a basket.
func (sf *storefront) cartWrite(w http.ResponseWriter, r *http.Request) (*store.Session, bool) {
	if err := r.ParseForm(); err != nil {
		sf.redirectBack(w, r, "error", "csrf")
		return nil, false
	}
	sess, created, err := cartSession(r.Context(), sf.shop, r)
	if err != nil {
		slog.ErrorContext(r.Context(), "storefront: cart session", "err", err)
		sf.redirectBack(w, r, "error", "csrf")
		return nil, false
	}
	// CSRF is only enforceable against a basket that already existed. A session
	// minted by this very request has a token the browser has never seen — the
	// card was rendered before the basket existed — so demanding one would
	// bounce the shopper to /cart?error=csrf instead of protecting anything.
	if created {
		sf.writeCartCookies(w, sess)
		return sess, true
	}
	switch checkFormCSRF(sess, r) {
	case shop.CSRFDenied:
		sf.redirectBack(w, r, "error", "csrf")
		return nil, false
	case shop.CSRFHealable:
		// The submitted token proved who the shopper is; only their readable
		// cookie went missing or stale. Hand out a fresh pair and carry on
		// rather than locking them out of a basket they own.
		sf.writeCartCookies(w, sess)
	}
	return sess, true
}

// writeCartCookies stores the cart session cookie and its readable CSRF twin.
func (sf *storefront) writeCartCookies(w http.ResponseWriter, sess *store.Session) {
	secure := sf.cfg.CookieSecure
	http.SetCookie(w, &http.Cookie{
		Name:     shop.CartCookieName,
		Value:    sess.ID,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		Expires:  time.Now().Add(sf.shop.CartCookieTTL()),
	})
	http.SetCookie(w, &http.Cookie{
		Name:     shop.CSRFCookieName,
		Value:    sess.CSRFToken,
		Path:     "/",
		HttpOnly: false,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		Expires:  time.Now().Add(sf.shop.CartCookieTTL()),
	})
}

// redirectTo sends the browser back to a page, optionally with a notice or an
// error code. "next=stay" returns to the referring page on the same host.
func (sf *storefront) redirectTo(w http.ResponseWriter, r *http.Request, target, key, value string) {
	href := target
	if target == "/cart" {
		q := url.Values{}
		if key != "" && value != "" {
			q.Set(key, value)
		}
		if encoded := q.Encode(); encoded != "" {
			href += "?" + encoded
		}
	}
	http.Redirect(w, r, href, http.StatusSeeOther)
}

// redirectBack honours the "next" form field: "cart" always goes to the
// basket, "stay" returns to the referring page when it is on this host.
func (sf *storefront) redirectBack(w http.ResponseWriter, r *http.Request, key, value string) {
	next := strings.TrimSpace(r.FormValue("next"))
	if next == "stay" {
		if referrer := safeSameOriginReferrer(r); referrer != "" {
			sep := "?"
			if strings.Contains(referrer, "?") {
				sep = "&"
			}
			href := referrer + sep + url.QueryEscape(key) + "=" + url.QueryEscape(value)
			http.Redirect(w, r, href, http.StatusSeeOther)
			return
		}
	}
	sf.redirectTo(w, r, "/cart", key, value)
}

// safeSameOriginReferrer returns the referrer only when it points at this
// host, so the "stay" behaviour can never be used as an open redirect.
func safeSameOriginReferrer(r *http.Request) string {
	raw := strings.TrimSpace(r.Header.Get("Referer"))
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.Host != r.Host {
		return ""
	}
	return parsed.RequestURI()
}

// cartError maps a shop error onto a short machine readable code.
func cartError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, shop.ErrCSRF):
		return "csrf"
	case errors.Is(err, shop.ErrCouponRejected):
		return "coupon_invalid"
	case errors.Is(err, shop.ErrCouponMinSubtotal):
		return "coupon_minimum"
	case errors.Is(err, shop.ErrStockShort):
		return "stock"
	case errors.Is(err, shop.ErrCartEmpty):
		return "empty"
	case errors.Is(err, shop.ErrInvalidInput):
		return "quantity"
	case errors.Is(err, shop.ErrNotFound):
		return "line"
	default:
		return "failed"
	}
}

func (sf *storefront) addToCart(w http.ResponseWriter, r *http.Request) {
	sess, ok := sf.cartWrite(w, r)
	if !ok {
		return
	}
	slug := strings.TrimSpace(r.FormValue("product_slug"))
	quantity := parseIntDefault(r.FormValue("quantity"), 1)
	if slug == "" {
		sf.redirectBack(w, r, "error", "line")
		return
	}
	if quantity < 1 {
		quantity = 1
	}
	result, err := sf.shop.AddItem(r.Context(), sess, slug, quantity)
	if err != nil {
		sf.redirectBack(w, r, "error", cartError(err))
		return
	}
	if result.Added < result.Requested {
		sf.redirectBack(w, r, "error", "stock")
		return
	}
	sf.redirectBack(w, r, "notice", "added")
}

func (sf *storefront) updateLine(w http.ResponseWriter, r *http.Request) {
	sess, ok := sf.cartWrite(w, r)
	if !ok {
		return
	}
	lineID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("line_id")), 10, 64)
	if err != nil || lineID <= 0 {
		sf.redirectBack(w, r, "error", "line")
		return
	}
	quantity, err := strconv.Atoi(strings.TrimSpace(r.FormValue("quantity")))
	if err != nil {
		sf.redirectBack(w, r, "error", "quantity")
		return
	}
	if quantity < 1 || quantity > shop.MaxCartQuantity {
		sf.redirectBack(w, r, "error", "quantity")
		return
	}
	if _, err := sf.shop.UpdateItem(r.Context(), sess, lineID, quantity); err != nil {
		sf.redirectBack(w, r, "error", cartError(err))
		return
	}
	sf.redirectBack(w, r, "notice", "updated")
}

func (sf *storefront) removeLine(w http.ResponseWriter, r *http.Request) {
	sess, ok := sf.cartWrite(w, r)
	if !ok {
		return
	}
	lineID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("line_id")), 10, 64)
	if err != nil || lineID <= 0 {
		sf.redirectBack(w, r, "error", "line")
		return
	}
	if _, err := sf.shop.RemoveItem(r.Context(), sess, lineID); err != nil {
		sf.redirectBack(w, r, "error", cartError(err))
		return
	}
	sf.redirectBack(w, r, "notice", "removed")
}

func (sf *storefront) applyCoupon(w http.ResponseWriter, r *http.Request) {
	sess, ok := sf.cartWrite(w, r)
	if !ok {
		return
	}
	code := strings.ToUpper(strings.TrimSpace(r.FormValue("code")))
	if code == "" {
		// An empty submission removes the promotion instead.
		if _, err := sf.shop.RemoveCoupon(r.Context(), sess); err != nil {
			sf.redirectBack(w, r, "error", cartError(err))
			return
		}
		sf.redirectBack(w, r, "notice", "updated")
		return
	}
	if _, err := sf.shop.ApplyCoupon(r.Context(), sess, code); err != nil {
		sf.redirectBack(w, r, "error", cartError(err))
		return
	}
	sf.redirectBack(w, r, "notice", "coupon_applied")
}

func (sf *storefront) setDelivery(w http.ResponseWriter, r *http.Request) {
	sess, ok := sf.cartWrite(w, r)
	if !ok {
		return
	}
	method := strings.TrimSpace(r.FormValue("delivery_method"))
	if _, err := sf.shop.SetDelivery(r.Context(), sess, method); err != nil {
		sf.redirectBack(w, r, "error", cartError(err))
		return
	}
	sf.redirectBack(w, r, "notice", "delivery_set")
}

func parseIntDefault(raw string, fallback int) int {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	return v
}

// ---------------------------------------------------------------------------
// Checkout
// ---------------------------------------------------------------------------

// CheckoutPage is the multi-step checkout view model.
type CheckoutPage struct {
	Shell
	Lines          []shop.CartLineOut
	Totals         shop.Totals
	Delivery       []shop.DeliveryOut
	Coupon         *shop.Coupon
	Email          string
	Shipping       shop.ShippingAddress
	DeliveryMethod string
	Notes          string
	Errors         map[string]string
	Ready          bool
	Payment        shop.PaymentNotice
	Step           int
	FreeShippingAt int64
}

func (sf *storefront) checkoutPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	shell := sf.shell(r, "Checkout — NEXUS", "Secure simulated checkout: contact, shipping, delivery and review.")
	page := CheckoutPage{
		Shell:          shell,
		DeliveryMethod: shell.Cart.Delivery,
		Errors:         map[string]string{},
	}
	if page.DeliveryMethod == "" {
		page.DeliveryMethod = store.DeliveryStandard
	}
	page.FreeShippingAt = shell.Settings.FreeShippingAt

	cookie, err := r.Cookie(shop.CartCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		http.Redirect(w, r, "/cart?error=checkout_empty", http.StatusSeeOther)
		return
	}
	sess, _, err := sf.shop.CartSession(ctx, cookie.Value)
	if err != nil || sess == nil {
		http.Redirect(w, r, "/cart?error=checkout_empty", http.StatusSeeOther)
		return
	}
	view, err := sf.shop.Checkout(ctx, sess)
	if err != nil {
		slog.ErrorContext(ctx, "storefront: checkout state", "err", err)
		http.Redirect(w, r, "/cart?error=failed", http.StatusSeeOther)
		return
	}
	page.Lines = view.Cart.Lines
	page.Totals = view.Cart.Totals
	page.Delivery = view.Cart.Delivery
	page.Coupon = view.Cart.Coupon
	page.Email = view.Email
	page.Shipping = view.Shipping
	page.Payment = view.Payment
	page.Ready = view.Ready
	if strings.TrimSpace(view.DeliveryMethod) != "" {
		page.DeliveryMethod = view.DeliveryMethod
	}
	if page.DeliveryMethod == "" {
		page.DeliveryMethod = store.DeliveryStandard
	}
	if len(page.Lines) == 0 {
		http.Redirect(w, r, "/cart?error=checkout_empty", http.StatusSeeOther)
		return
	}
	if code := singleValue(r.URL.Query(), "error"); code != "" {
		page.Errors["_form"] = cartErrorMessage(code)
	}
	sf.render("checkout", w, http.StatusOK, page)
}

// checkoutRequestFromForm maps the flat HTML form onto the shop request.
func checkoutRequestFromForm(r *http.Request) shop.CheckoutRequest {
	return shop.CheckoutRequest{
		Email: r.FormValue("email"),
		Shipping: shop.ShippingAddress{
			Name:       r.FormValue("name"),
			Line1:      r.FormValue("line1"),
			Line2:      r.FormValue("line2"),
			City:       r.FormValue("city"),
			Region:     r.FormValue("region"),
			PostalCode: r.FormValue("postal_code"),
			Country:    r.FormValue("country"),
			Phone:      r.FormValue("phone"),
		},
		DeliveryMethod: r.FormValue("delivery_method"),
		Notes:          r.FormValue("notes"),
	}
}

// checkoutFormErrors flattens the server-side validation errors so the template
// can mark the matching inputs.
func checkoutFormErrors(err error) map[string]string {
	out := map[string]string{}
	var verrs shop.ValidationErrors
	if errors.As(err, &verrs) && len(verrs) > 0 {
		for _, fe := range verrs {
			out[fe.Field] = fe.Message
		}
		out["_form"] = "Please correct the highlighted fields."
		return out
	}
	if err != nil {
		out["_form"] = cartErrorMessage(cartError(err))
	}
	return out
}

func (sf *storefront) submitCheckout(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "malformed form", http.StatusBadRequest)
		return
	}
	cookie, err := r.Cookie(shop.CartCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		http.Redirect(w, r, "/cart?error=checkout_empty", http.StatusSeeOther)
		return
	}
	sess, created, err := sf.shop.CartSession(r.Context(), cookie.Value)
	if err != nil || sess == nil {
		http.Redirect(w, r, "/cart?error=checkout_empty", http.StatusSeeOther)
		return
	}
	// Same rule as cartWrite: a session created by this request cannot have a
	// token the browser has ever seen, so it is not bounced for missing one.
	// An empty basket is rejected below by Confirm, not here.
	if !created {
		switch checkFormCSRF(sess, r) {
		case shop.CSRFDenied:
			http.Redirect(w, r, "/checkout?error=csrf", http.StatusSeeOther)
			return
		case shop.CSRFHealable:
			sf.writeCartCookies(w, sess)
		}
	}

	req := checkoutRequestFromForm(r)
	if _, err := sf.shop.SaveCheckout(r.Context(), sess, req); err != nil {
		shell := sf.shell(r, "Checkout — NEXUS", "Secure simulated checkout.")
		page := CheckoutPage{
			Shell:          shell,
			Email:          req.Email,
			Shipping:       req.Shipping,
			DeliveryMethod: req.DeliveryMethod,
			Notes:          req.Notes,
			Errors:         checkoutFormErrors(err),
		}
		if view, verr := sf.shop.Checkout(r.Context(), sess); verr == nil {
			page.Lines = view.Cart.Lines
			page.Totals = view.Cart.Totals
			page.Delivery = view.Cart.Delivery
			page.Coupon = view.Cart.Coupon
			page.Payment = view.Payment
		}
		if page.DeliveryMethod == "" {
			page.DeliveryMethod = store.DeliveryStandard
		}
		sf.render("checkout", w, http.StatusUnprocessableEntity, page)
		return
	}

	confirmation, err := sf.shop.Confirm(r.Context(), sess, nil)
	if err != nil {
		if errors.Is(err, shop.ErrCartEmpty) {
			http.Redirect(w, r, "/cart?error=checkout_empty", http.StatusSeeOther)
			return
		}
		slog.ErrorContext(r.Context(), "storefront: confirm order", "err", err)
		http.Redirect(w, r, "/checkout?error=failed", http.StatusSeeOther)
		return
	}
	q := url.Values{}
	q.Set("email", confirmation.Order.Email)
	http.Redirect(w, r, "/order/"+url.PathEscape(confirmation.Order.Number)+"?"+q.Encode(), http.StatusSeeOther)
}

// ---------------------------------------------------------------------------
// Order confirmation
// ---------------------------------------------------------------------------

// OrderPage is the confirmation view model.
type OrderPage struct {
	Shell
	Order     shop.OrderView
	Payment   shop.PaymentNotice
	Lookup    bool
	Email     string
	Steps     []EditorialCard
	NextSteps []string
}

// orderLookup renders the "track an order" form. A submitted lookup is turned
// into the canonical /order/{number} URL so the form works without JavaScript.
func (sf *storefront) orderLookup(w http.ResponseWriter, r *http.Request) {
	if number := strings.TrimSpace(r.URL.Query().Get("number")); number != "" {
		q := url.Values{}
		if email := strings.TrimSpace(r.URL.Query().Get("email")); email != "" {
			q.Set("email", email)
		}
		target := "/order/" + url.PathEscape(number)
		if encoded := q.Encode(); encoded != "" {
			target += "?" + encoded
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}

	shell := sf.shell(r, "Track an order — NEXUS", "Look up a NEXUS order with its number and email address.")
	sf.render("order", w, http.StatusOK, OrderPage{
		Shell:  shell,
		Lookup: true,
		Email:  r.URL.Query().Get("email"),
	})
}

func (sf *storefront) orderPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	number := strings.TrimSpace(r.PathValue("number"))
	email := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("email")))

	order, err := sf.shop.GetOrderByNumber(ctx, number)
	if err != nil {
		sf.notFound(w, r)
		return
	}
	shell := sf.shell(r, "Order "+number+" — NEXUS", "Your NEXUS order confirmation.")

	// An order is only visible to the address that placed it. Guessing a
	// number is not enough, and an unknown address gets a 404 rather than a
	// leak that the order exists.
	if email == "" || !strings.EqualFold(email, order.Email) {
		if email != "" {
			sf.notFound(w, r)
			return
		}
		sf.render("order", w, http.StatusOK, OrderPage{
			Shell:  shell,
			Lookup: true,
			Email:  email,
		})
		return
	}

	view, err := sf.shop.OrderView(ctx, order)
	if err != nil {
		slog.ErrorContext(ctx, "storefront: order view", "err", err)
		writeError(w, http.StatusInternalServerError, "order_failed", "could not load the order")
		return
	}
	page := OrderPage{
		Shell: shell,
		Order: *view,
		Email: email,
		Steps: []EditorialCard{
			{Kicker: "1", Title: "Packed with care", Body: "Your order is picked, inspected and packed in plastic-free materials within one working day."},
			{Kicker: "2", Title: "Tracking by email", Body: "A dispatch note with your courier tracking link arrives as soon as the parcel leaves our workshop."},
			{Kicker: "3", Title: "30 days to decide", Body: "Changed your mind? Start a return from the confirmation email at any point in the first 30 days."},
		},
		NextSteps: []string{
			"A confirmation email is on its way to " + view.Email + ".",
			"Keep the order number " + view.Number + " for returns and warranty claims.",
			"Payment is simulated in this demonstration store: no card was charged.",
		},
	}
	sf.render("order", w, http.StatusOK, page)
}

// ---------------------------------------------------------------------------
// Newsletter
// ---------------------------------------------------------------------------

// newsletter stores a footer subscription. Browsers get a redirect back to the
// homepage with the outcome; JavaScript gets JSON.
func (sf *storefront) newsletter(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	}
	if res := sf.news.Allow(ratelimitKey(r)); !res.Allowed {
		if wantsJSON(r) {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"error":       map[string]string{"code": "rate_limited", "message": "too many requests"},
				"retry_after": int(res.RetryAfter.Seconds()),
			})
			return
		}
		http.Redirect(w, r, "/?newsletter=slow", http.StatusSeeOther)
		return
	}

	email := r.FormValue("email")
	if email == "" {
		// Accept a JSON body as well so the JavaScript module can post JSON.
		var body struct {
			Email string `json:"email"`
		}
		if err := decodeJSONBody(w, r, &body); err == nil {
			email = body.Email
		}
	}
	if strings.TrimSpace(email) == "" {
		if wantsJSON(r) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "invalid_email", "message": "an email address is required"},
			})
			return
		}
		http.Redirect(w, r, "/?newsletter=invalid", http.StatusSeeOther)
		return
	}

	_, created, err := sf.st.SubscribeNewsletter(r.Context(), email, "footer")
	if err != nil {
		if errors.Is(err, store.ErrInvalidEmail) {
			if wantsJSON(r) {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"error": map[string]string{"code": "invalid_email", "message": "that email address is not valid"},
				})
				return
			}
			http.Redirect(w, r, "/?newsletter=invalid", http.StatusSeeOther)
			return
		}
		slog.ErrorContext(r.Context(), "storefront: newsletter", "err", err)
		writeError(w, http.StatusInternalServerError, "newsletter_failed", "could not save the subscription")
		return
	}

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"subscribed": created,
			"message":    subscribeMessage(created),
		})
		return
	}
	if created {
		http.Redirect(w, r, "/?newsletter=subscribed", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/?newsletter=already", http.StatusSeeOther)
}

func subscribeMessage(created bool) string {
	if created {
		return "Thanks — you are on the list."
	}
	return "That address is already subscribed."
}

func ratelimitKey(r *http.Request) string {
	ip := ratelimit.ClientIP(r)
	if ip == "" {
		ip = "unknown"
	}
	return "newsletter:" + ip
}

// decodeJSONBody reads a small JSON body, capped so a huge payload cannot be
// used to exhaust memory.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

// ---------------------------------------------------------------------------
// Generated gallery views
// ---------------------------------------------------------------------------

// artworkView renders an alternative composition of a product artwork. The
// product's own colour palette, glyph and label drive every render, so each
// view is a genuine generated image rather than a stored asset.
func (sf *storefront) artworkView(w http.ResponseWriter, r *http.Request) {
	slug := artworkSlug(r.URL.Path)
	view := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("view")))
	if view == "" {
		view = "angle"
	}
	product, err := sf.artworks.GetProductBySlug(r.Context(), slug)
	if err != nil || product == nil {
		if errNoRows(err) || err == nil {
			http.NotFound(w, r)
			return
		}
		slog.ErrorContext(r.Context(), "storefront: artwork subject", "slug", slug, "err", err)
		writeError(w, http.StatusInternalServerError, "artwork_failed", "could not render artwork")
		return
	}
	parsed, err := store.ParseImageSpec(product.ImageSpec)
	if err != nil || parsed == nil {
		parsed = &store.ImageSpec{}
	}
	if len(parsed.Palette) == 0 {
		parsed.Palette = []string{"#0b0d12", "#8b7cff"}
	}
	spec := *parsed

	opts := imgsvc.Options{Kind: imgsvc.KindProduct, Spec: spec, Label: product.Name}
	switch view {
	case "front":
		// The canonical view: nothing to change.
	case "angle":
		opts.Spec.GradientAngle = (spec.GradientAngle + 55) % 360
		opts.Variant = "angle"
	case "detail":
		opts.Spec.Palette = reversePalette(spec.Palette)
		opts.Spec.GradientAngle = (spec.GradientAngle + 180) % 360
		opts.Variant = "detail"
	case "scene":
		opts.Kind = imgsvc.KindHero
		opts.Variant = "showcase"
	default:
		writeError(w, http.StatusBadRequest, "bad_view", "unknown artwork view")
		return
	}

	data, err := imgsvc.Render(opts)
	if err != nil {
		slog.ErrorContext(r.Context(), "storefront: render artwork", "slug", slug, "view", view, "err", err)
		writeError(w, http.StatusInternalServerError, "artwork_failed", "could not render artwork")
		return
	}
	etag := imgsvc.ETag(data)
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("ETag", etag)
	if match := r.Header.Get("If-None-Match"); match != "" && (match == etag || strings.Trim(match, "W/") == etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// artworkSlug extracts the product slug from "/img/view/{slug}.svg".
func artworkSlug(path string) string {
	const prefix = "/img/view/"
	if !strings.HasPrefix(path, prefix) {
		return ""
	}
	name := strings.TrimSuffix(strings.TrimPrefix(path, prefix), ".svg")
	return strings.TrimSpace(name)
}

func reversePalette(palette []string) []string {
	if len(palette) < 2 {
		return palette
	}
	out := make([]string, len(palette))
	for i := range palette {
		out[i] = palette[len(palette)-1-i]
	}
	return out
}
