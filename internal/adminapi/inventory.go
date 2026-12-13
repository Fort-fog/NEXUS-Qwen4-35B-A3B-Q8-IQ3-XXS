package adminapi

import (
	"net/http"
	"time"

	"nexus/internal/store"
)

// lowStockView is one row of the restock worklist.
type lowStockView struct {
	ProductID   int64      `json:"product_id"`
	Name        string     `json:"name"`
	SKU         string     `json:"sku"`
	Brand       string     `json:"brand"`
	Stock       int        `json:"stock"`
	Threshold   int        `json:"threshold"`
	PriceCents  int64      `json:"price_cents"`
	Price       string     `json:"price"`
	Category    string     `json:"category"`
	Published   bool       `json:"is_published"`
	LastMovedAt *time.Time `json:"last_movement_at,omitempty"`
}

// movementView is one ledger row.
type movementView struct {
	ID          int64     `json:"id"`
	ProductID   int64     `json:"product_id"`
	ProductName string    `json:"product_name"`
	SKU         string    `json:"sku"`
	Delta       int       `json:"delta"`
	StockBefore int       `json:"stock_before"`
	StockAfter  int       `json:"stock_after"`
	Reason      string    `json:"reason"`
	Actor       string    `json:"actor"`
	OrderID     *int64    `json:"order_id,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

func movementViews(rows []store.InventoryMovement) []movementView {
	out := make([]movementView, 0, len(rows))
	for _, m := range rows {
		out = append(out, movementView{
			ID: m.ID, ProductID: m.ProductID, ProductName: m.ProductName, SKU: m.SKU,
			Delta: m.Delta, StockBefore: m.StockBefore, StockAfter: m.StockAfter,
			Reason: m.Reason, Actor: m.Actor, OrderID: m.OrderID, CreatedAt: m.CreatedAt,
		})
	}
	return out
}

// LowStock GET /admin/api/inventory/low-stock
func (a *API) LowStock(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 50)
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := a.st.ListAdminLowStock(r.Context(), limit)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	out := make([]lowStockView, 0, len(rows))
	for _, l := range rows {
		out = append(out, lowStockView{
			ProductID: l.ID, Name: l.Name, SKU: l.SKU, Brand: l.Brand, Stock: l.Stock,
			Threshold: l.Threshold, PriceCents: l.PriceCents, Price: formatCents(l.PriceCents, "USD"),
			Category: l.Category, Published: l.Published, LastMovedAt: l.LastMovedAt,
		})
	}
	writePage(w, http.StatusOK, out, len(out), 1, len(out), map[string]any{"limit": limit})
}

// StockMovements GET /admin/api/inventory/movements
//
// The inventory ledger: every stock change the administration made, newest
// first, optionally filtered to one product.
func (a *API) StockMovements(w http.ResponseWriter, r *http.Request) {
	var productID int64
	if raw := r.URL.Query().Get("product_id"); raw != "" {
		id, err := parseIntStrict(raw)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "product_id must be a positive integer.")
			return
		}
		productID = id
	}
	limit := queryInt(r, "limit", 50)
	if limit < 1 || limit > 500 {
		limit = 50
	}
	rows, err := a.st.ListStockMovements(r.Context(), productID, limit)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	filters := map[string]any{"limit": limit}
	if productID > 0 {
		filters["product_id"] = productID
	}
	writePage(w, http.StatusOK, movementViews(rows), len(rows), 1, len(rows), filters)
}

// stockRequest is the payload of a stock adjustment.
type stockRequest struct {
	Delta    *int   `json:"delta"`
	Absolute *int   `json:"absolute"`
	Reason   string `json:"reason"`
	OrderID  *int64 `json:"order_id"`
}

// AdjustStock POST /admin/api/products/{id}/stock
//
// Applies a delta or an absolute stock level, records an inventory movement
// and writes an audit entry. Refusing to go below zero is a 409.
func (a *API) AdjustStock(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var req stockRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	var v validator
	if (req.Delta == nil) == (req.Absolute == nil) {
		v.Add("delta", "send either delta or absolute, not both")
	}
	if req.Delta != nil {
		validateInt(&v, "delta", *req.Delta, -100000, 100000)
	}
	if req.Absolute != nil {
		validateInt(&v, "absolute", *req.Absolute, 0, 1000000)
	}
	reason := validateReason(&v, "reason", req.Reason)
	if req.OrderID != nil && *req.OrderID <= 0 {
		v.Add("order_id", "must be a positive integer")
	}
	if err := v.check(); err != nil {
		writeValidation(w, "stock", err)
		return
	}

	if _, err := a.st.GetProductAny(r.Context(), id); err != nil {
		writeStoreError(w, r, err)
		return
	}

	change := store.StockChange{Reason: reason, Actor: actor(r), OrderID: req.OrderID}
	change.Delta, change.Absolute = req.Delta, req.Absolute
	mv, product, err := a.st.ApplyStockChange(r.Context(), id, change)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}

	view, err := a.productView(r.Context(), product)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	a.audit(r, "inventory.stock.adjusted", "product", idString(id), map[string]any{
		"delta": mv.Delta, "stock_before": mv.StockBefore, "stock_after": mv.StockAfter,
		"reason": mv.Reason, "movement_id": mv.ID, "order_id": req.OrderID,
	})
	writeData(w, http.StatusOK, map[string]any{
		"product":  view,
		"movement": movementViews([]store.InventoryMovement{*mv})[0],
	})
}
