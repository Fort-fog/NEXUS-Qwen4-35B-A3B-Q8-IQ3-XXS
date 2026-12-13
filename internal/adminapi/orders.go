package adminapi

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"nexus/internal/store"
)

// orderTransitions is the legal status graph of an order. Support staff can
// move an order forward along the fulfilment path, cancel it while it has not
// been packed, and refund it once it has shipped.
var orderTransitions = map[string][]string{
	store.OrderStatusPending:   {store.OrderStatusPaid, store.OrderStatusCancelled},
	store.OrderStatusPaid:      {store.OrderStatusPacked, store.OrderStatusCancelled},
	store.OrderStatusPacked:    {store.OrderStatusShipped, store.OrderStatusCancelled},
	store.OrderStatusShipped:   {store.OrderStatusDelivered, store.OrderStatusRefunded},
	store.OrderStatusDelivered: {store.OrderStatusRefunded},
	// cancelled and refunded are terminal.
	store.OrderStatusCancelled: nil,
	store.OrderStatusRefunded:  nil,
}

// AllowedTransitions reports the statuses an order may move to.
func allowedTransitions(status string) []string {
	next := orderTransitions[status]
	if next == nil {
		return []string{}
	}
	return append([]string{}, next...)
}

// AllowedTransitions is the exported form of allowedTransitions: the
// administration console renders its status control from this map, so the page
// and the API can never disagree about what is legal.
func AllowedTransitions(status string) []string { return allowedTransitions(status) }

// orderView is the console representation of an order.
type orderView struct {
	ID              int64           `json:"id"`
	Number          string          `json:"number"`
	CustomerID      *int64          `json:"customer_id"`
	CustomerName    string          `json:"customer_name"`
	Email           string          `json:"email"`
	Status          string          `json:"status"`
	SubtotalCents   int64           `json:"subtotal_cents"`
	ShippingCents   int64           `json:"shipping_cents"`
	TaxCents        int64           `json:"tax_cents"`
	DiscountCents   int64           `json:"discount_cents"`
	TotalCents      int64           `json:"total_cents"`
	Total           string          `json:"total"`
	Currency        string          `json:"currency"`
	PaymentRef      string          `json:"payment_ref"`
	Notes           string          `json:"notes"`
	DeliveryMethod  string          `json:"delivery_method"`
	CouponCode      string          `json:"coupon_code"`
	ItemCount       int             `json:"item_count"`
	Units           int             `json:"units"`
	AllowedNext     []string        `json:"allowed_next_status"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
	PlacedAt        *time.Time      `json:"placed_at"`
	ShippingAddress json.RawMessage `json:"shipping_address"`
	Items           []itemView      `json:"items,omitempty"`
}

// itemView is one order line.
type itemView struct {
	ID             int64  `json:"id"`
	ProductID      *int64 `json:"product_id"`
	ProductName    string `json:"product_name"`
	SKU            string `json:"sku"`
	UnitPriceCents int64  `json:"unit_price_cents"`
	Quantity       int    `json:"quantity"`
	LineTotalCents int64  `json:"line_total_cents"`
}

func (a *API) orderView(o *store.Order, customerName string, withItems bool) *orderView {
	units := 0
	for _, it := range o.Items {
		units += it.Quantity
	}
	v := &orderView{
		ID: o.ID, Number: o.Number, CustomerID: o.CustomerID, CustomerName: customerName,
		Email: o.Email, Status: o.Status, SubtotalCents: o.SubtotalCents,
		ShippingCents: o.ShippingCents, TaxCents: o.TaxCents, DiscountCents: o.DiscountCents,
		TotalCents: o.TotalCents, Total: formatCents(o.TotalCents, o.Currency),
		Currency: o.Currency, PaymentRef: o.PaymentRef, Notes: o.Notes,
		DeliveryMethod: o.DeliveryMethod, CouponCode: o.CouponCode,
		ItemCount: len(o.Items), Units: units, AllowedNext: allowedTransitions(o.Status),
		CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt, PlacedAt: o.PlacedAt,
		ShippingAddress: jsonRaw(o.ShippingJSON),
	}
	if withItems {
		v.Items = make([]itemView, 0, len(o.Items))
		for _, it := range o.Items {
			v.Items = append(v.Items, itemView{
				ID: it.ID, ProductID: it.ProductID, ProductName: it.ProductName,
				SKU: it.SKU, UnitPriceCents: it.UnitPriceCents, Quantity: it.Quantity,
				LineTotalCents: it.LineTotalCents,
			})
		}
	}
	return v
}

// orderNames resolves customer names for a page of orders in one query.
// Names are presentation only: a lookup failure degrades to blank names
// rather than failing the whole response, so the second return value is
// deliberately an error the caller logs and ignores.
func (a *API) orderNames(ctx context.Context, orders []store.Order) map[int64]string {
	ids := make([]int64, 0, len(orders))
	for i := range orders {
		if orders[i].CustomerID != nil {
			ids = append(ids, *orders[i].CustomerID)
		}
	}
	if len(ids) == 0 {
		return map[int64]string{}
	}
	names, err := a.st.CustomerNames(ctx, ids)
	if err != nil {
		slog.Error("adminapi: resolve customer names", "err", err)
		return map[int64]string{}
	}
	return names
}

// ListOrders GET /admin/api/orders
func (a *API) ListOrders(w http.ResponseWriter, r *http.Request) {
	q := store.OrderQuery{Page: queryInt(r, "page", 1), PageSize: queryInt(r, "per_page", 20)}
	q.Status = strings.TrimSpace(r.URL.Query().Get("status"))
	q.Search = strings.TrimSpace(r.URL.Query().Get("q"))
	q.Sort = strings.TrimSpace(r.URL.Query().Get("sort"))
	if q.Sort == "" {
		q.Sort = "newest"
	}
	filters := map[string]any{}
	if q.Status != "" {
		filters["status"] = q.Status
	}
	if q.Search != "" {
		filters["q"] = q.Search
	}

	if raw := strings.TrimSpace(r.URL.Query().Get("customer_id")); raw != "" {
		id, err := parseIntStrict(raw)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "customer_id must be a positive integer.")
			return
		}
		q.CustomerID = id
		filters["customer_id"] = id
	}
	for _, spec := range []struct {
		key    string
		target **time.Time
	}{
		{"since", &q.Since}, {"until", &q.Until},
	} {
		raw := strings.TrimSpace(r.URL.Query().Get(spec.key))
		if raw == "" {
			continue
		}
		t, err := parseDay(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request",
				spec.key+" must be a YYYY-MM-DD date or RFC3339 timestamp.")
			return
		}
		*spec.target = &t
		filters[spec.key] = t.UTC().Format(time.RFC3339)
	}

	page, err := a.st.ListOrders(r.Context(), q)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", strings.TrimPrefix(err.Error(), "store: "))
		return
	}
	names := a.orderNames(r.Context(), page.Orders)
	views := make([]orderView, 0, len(page.Orders))
	for i := range page.Orders {
		views = append(views, *a.orderView(&page.Orders[i], nameFor(page.Orders[i].CustomerID, names, page.Orders[i].Email), false))
	}
	writePage(w, http.StatusOK, views, page.Total, page.Page, page.PageSize, filters)
}

// GetOrder GET /admin/api/orders/{id}
func (a *API) GetOrder(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	o, err := a.st.GetOrder(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	names := a.orderNames(r.Context(), []store.Order{*o})
	writeData(w, http.StatusOK, a.orderView(o, nameFor(o.CustomerID, names, o.Email), true))
}

// statusRequest is the payload of a status change.
type statusRequest struct {
	Status string `json:"status"`
	Note   string `json:"note"`
}

// UpdateOrderStatus POST /admin/api/orders/{id}/status
func (a *API) UpdateOrderStatus(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var req statusRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	target := strings.ToLower(strings.TrimSpace(req.Status))

	var v validator
	if target == "" {
		v.Add("status", "is required")
	} else if _, known := orderTransitions[target]; !known {
		v.Add("status", "must be one of pending, paid, packed, shipped, delivered, cancelled, refunded")
	}
	note := ""
	if req.Note != "" {
		note = validateText(&v, "note", req.Note, false, maxNoteLen)
	}
	if err := v.check(); err != nil {
		writeValidation(w, "order.status", err)
		return
	}

	current, err := a.st.GetOrder(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if current.Status == target {
		writeJSON(w, http.StatusConflict, errorEnvelope{Error: errorBody{
			Code: "status_unchanged", Resource: "order", ID: idString(id),
			Message: "The order is already " + target + ".",
		}})
		return
	}
	if !containsString(orderTransitions[current.Status], target) {
		writeJSON(w, http.StatusConflict, errorEnvelope{Error: errorBody{
			Code: "illegal_transition", Resource: "order", ID: idString(id),
			Message: fmt.Sprintf("An order in status %q cannot move to %q.", current.Status, target),
			Detail: map[string]any{
				"current": current.Status, "requested": target,
				"allowed_next_status": allowedTransitions(current.Status),
			},
		}})
		return
	}

	// A cancellation returns the reserved units to stock and is recorded in
	// the inventory ledger; every other transition is a status stamp plus a
	// note in the order history.
	if target == store.OrderStatusCancelled {
		if err := a.st.CancelOrder(r.Context(), id); err != nil {
			writeStoreError(w, r, err)
			return
		}
	} else {
		if err := a.st.UpdateOrderStatus(r.Context(), id, target); err != nil {
			writeStoreError(w, r, err)
			return
		}
	}
	if note != "" {
		stamped := appendNote(current.Notes, actor(r), target, note)
		if err := a.st.UpdateOrderNotes(r.Context(), id, stamped); err != nil {
			writeStoreError(w, r, err)
			return
		}
	}

	updated, err := a.st.GetOrder(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	names := a.orderNames(r.Context(), []store.Order{*updated})
	a.audit(r, "order.status."+target, "order", idString(id), map[string]any{
		"from": current.Status, "to": target, "number": updated.Number, "note": note,
	})
	writeData(w, http.StatusOK, a.orderView(updated, nameFor(updated.CustomerID, names, updated.Email), true))
}

// PostOrderNote POST /admin/api/orders/{id}/note
func (a *API) PostOrderNote(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var req struct {
		Note string `json:"note"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	var v validator
	note := validateText(&v, "note", req.Note, true, maxNoteLen)
	if err := v.check(); err != nil {
		writeValidation(w, "order.note", err)
		return
	}
	order, err := a.st.GetOrder(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if err := a.st.UpdateOrderNotes(r.Context(), id, appendNote(order.Notes, actor(r), order.Status, note)); err != nil {
		writeStoreError(w, r, err)
		return
	}
	updated, err := a.st.GetOrder(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	names := a.orderNames(r.Context(), []store.Order{*updated})
	a.audit(r, "order.noted", "order", idString(id), map[string]any{
		"number": updated.Number, "note": note,
	})
	writeData(w, http.StatusOK, a.orderView(updated, nameFor(updated.CustomerID, names, updated.Email), true))
}

// appendNote appends a staff note to the order history, newest last.
func appendNote(existing, actorName, status, note string) string {
	trimmed := strings.TrimRight(existing, "\n")
	line := fmt.Sprintf("[%s] %s (%s): %s",
		time.Now().UTC().Format("2006-01-02 15:04"), actorName, status, note)
	if trimmed == "" {
		return line
	}
	return trimmed + "\n" + line
}

// OrdersCSV GET /admin/api/orders.csv
//
// Streams every order matching the list filters (up to 5000 rows) as a CSV
// download for the accounting team.
func (a *API) OrdersCSV(w http.ResponseWriter, r *http.Request) {
	q := store.OrderQuery{Page: 1, PageSize: 5000, Sort: "newest"}
	q.Status = strings.TrimSpace(r.URL.Query().Get("status"))
	q.Search = strings.TrimSpace(r.URL.Query().Get("q"))
	if raw := strings.TrimSpace(r.URL.Query().Get("customer_id")); raw != "" {
		id, err := parseIntStrict(raw)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "customer_id must be a positive integer.")
			return
		}
		q.CustomerID = id
	}
	for _, spec := range []struct {
		key    string
		target **time.Time
	}{{"since", &q.Since}, {"until", &q.Until}} {
		raw := strings.TrimSpace(r.URL.Query().Get(spec.key))
		if raw == "" {
			continue
		}
		t, err := parseDay(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request",
				spec.key+" must be a YYYY-MM-DD date or RFC3339 timestamp.")
			return
		}
		*spec.target = &t
	}

	page, err := a.st.ListOrders(r.Context(), q)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", strings.TrimPrefix(err.Error(), "store: "))
		return
	}
	names := a.orderNames(r.Context(), page.Orders)
	ids := make([]int64, 0, len(page.Orders))
	for i := range page.Orders {
		ids = append(ids, page.Orders[i].ID)
	}
	totals, err := a.st.OrderItemTotals(r.Context(), ids)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition",
		`attachment; filename="nexus-orders-`+time.Now().UTC().Format("20060102")+`.csv"`)
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{
		"id", "number", "created_at", "placed_at", "customer_id", "customer_name", "email",
		"status", "subtotal_cents", "shipping_cents", "tax_cents", "discount_cents",
		"total_cents", "currency", "items", "units", "delivery_method", "coupon_code",
	})
	for i := range page.Orders {
		o := &page.Orders[i]
		_ = cw.Write([]string{
			strconv.FormatInt(o.ID, 10), o.Number,
			o.CreatedAt.UTC().Format(time.RFC3339), formatTimePtr(o.PlacedAt),
			formatID(o.CustomerID), nameFor(o.CustomerID, names, o.Email), o.Email, o.Status,
			strconv.FormatInt(o.SubtotalCents, 10), strconv.FormatInt(o.ShippingCents, 10),
			strconv.FormatInt(o.TaxCents, 10), strconv.FormatInt(o.DiscountCents, 10),
			strconv.FormatInt(o.TotalCents, 10), o.Currency,
			strconv.Itoa(totals[o.ID][0]), strconv.Itoa(totals[o.ID][1]),
			o.DeliveryMethod, o.CouponCode,
		})
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		// Headers are already out; the connection simply breaks.
		_ = err
	}
}

// nameFor resolves the display name of an order's customer, falling back to a
// guest marker and the contact email for orders without an account.
func nameFor(id *int64, names map[int64]string, email string) string {
	if id == nil {
		return "guest"
	}
	if name := names[*id]; name != "" {
		return name
	}
	return email
}

func formatID(id *int64) string {
	if id == nil {
		return ""
	}
	return strconv.FormatInt(*id, 10)
}

func formatTimePtr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
