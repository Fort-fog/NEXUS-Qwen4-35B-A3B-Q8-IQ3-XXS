// Package adminapi implements the NEXUS administration JSON API.
//
// The package is deliberately thin on policy and thick on plumbing: every
// handler is registered by internal/web through the administrator guard, so
// authentication, role checks and CSRF verification happen before any code
// here runs. What lives here is request decoding, strict field validation,
// the writes themselves (always accompanied by an audit_log entry) and the
// JSON envelope the admin console consumes.
//
// Conventions
//
//   - Success: {"data": ..., "meta": {...}} where meta carries pagination.
//   - Failure: {"error": {"code", "message", "fields"}}; validation problems
//     return 400 with a field -> message map so the console can highlight the
//     exact input the operator got wrong.
//   - Money is integer cents everywhere; formatting is presentation only.
//   - Stock never changes without an inventory_movements row.
package adminapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"nexus/internal/store"
	"nexus/internal/web/authmiddleware"
)

// maxBodyBytes bounds every request body: the admin API never accepts a
// payload bigger than half a megabyte.
const maxBodyBytes = 1 << 19

// API serves the administration surface over JSON.
type API struct {
	st *store.Store
}

// New builds the administration API on a store.
func New(st *store.Store) *API { return &API{st: st} }

// Store exposes the underlying store (handy for tests and the console page).
func (a *API) Store() *store.Store { return a.st }

// Route is one registered admin API endpoint. The web layer registers every
// route through its guarded router, which is what keeps the route audit and
// the CSRF policy in one place.
type Route struct {
	Pattern string           // "METHOD /admin/api/..."
	Handler http.HandlerFunc // the handler
	Note    string           // one-line description (documentation)
}

// Routes returns the full admin API route table in registration order.
func (a *API) Routes() []Route {
	return []Route{
		{"GET /admin/api/dashboard", a.Dashboard, "headline numbers, series, top sellers, low stock"},
		{"GET /admin/api/charts/series", a.ChartSeries, "time series for the interactive charts"},

		{"GET /admin/api/products", a.ListProducts, "paginated, filterable product list"},
		{"POST /admin/api/products", a.CreateProduct, "create a product"},
		{"GET /admin/api/products/{id}", a.GetProduct, "one product"},
		{"PATCH /admin/api/products/{id}", a.UpdateProduct, "update a product"},
		{"DELETE /admin/api/products/{id}", a.DeleteProduct, "soft delete a product"},
		{"POST /admin/api/products/{id}/restore", a.RestoreProduct, "restore a soft-deleted product"},
		{"POST /admin/api/products/bulk", a.BulkProducts, "bulk publish, move, restock or delete"},
		{"POST /admin/api/products/{id}/stock", a.AdjustStock, "record a stock movement"},

		{"GET /admin/api/categories", a.ListCategories, "categories with product counts"},
		{"POST /admin/api/categories", a.CreateCategory, "create a category"},
		{"GET /admin/api/categories/{id}", a.GetCategory, "one category"},
		{"PATCH /admin/api/categories/{id}", a.UpdateCategory, "update a category"},
		{"DELETE /admin/api/categories/{id}", a.DeleteCategory, "delete an empty category"},

		{"GET /admin/api/inventory/low-stock", a.LowStock, "products at or below threshold"},
		{"GET /admin/api/inventory/movements", a.StockMovements, "inventory movement ledger"},

		{"GET /admin/api/orders", a.ListOrders, "filterable, paginated orders"},
		{"GET /admin/api/orders/{id}", a.GetOrder, "one order with its items"},
		{"POST /admin/api/orders/{id}/status", a.UpdateOrderStatus, "advance or cancel an order"},
		{"POST /admin/api/orders/{id}/note", a.PostOrderNote, "append an internal note"},
		{"GET /admin/api/orders.csv", a.OrdersCSV, "CSV export of the order list"},

		{"GET /admin/api/customers", a.ListCustomers, "searchable customer list"},
		{"POST /admin/api/customers", a.CreateCustomer, "create a shopper account"},
		{"GET /admin/api/customers/{id}", a.GetCustomer, "customer with history and value"},
		{"PATCH /admin/api/customers/{id}", a.UpdateCustomer, "update a customer"},
		{"POST /admin/api/customers/{id}/lock", a.LockCustomer, "lock or unlock an account"},

		{"GET /admin/api/settings", a.GetSettings, "typed site settings"},
		{"PUT /admin/api/settings", a.PutSettings, "update site settings"},

		{"GET /admin/api/audit", a.ListAudit, "recent administrative activity"},
	}
}

// ---------------------------------------------------------------------------
// Response envelopes
// ---------------------------------------------------------------------------

// pageMeta is the pagination block of a list response.
type pageMeta struct {
	Total      int            `json:"total"`
	Page       int            `json:"page"`
	PerPage    int            `json:"per_page"`
	TotalPages int            `json:"total_pages"`
	Filters    map[string]any `json:"filters,omitempty"`
}

type dataEnvelope struct {
	Data any       `json:"data"`
	Meta *pageMeta `json:"meta,omitempty"`
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

// errorBody is the structured failure payload. Fields names the rejected
// inputs; Resource/ID identify the object for console breadcrumbs.
type errorBody struct {
	Code     string            `json:"code"`
	Message  string            `json:"message"`
	Fields   map[string]string `json:"fields,omitempty"`
	Resource string            `json:"resource,omitempty"`
	ID       string            `json:"id,omitempty"`
	Detail   any               `json:"detail,omitempty"`
}

// writeJSON writes a JSON body.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("adminapi: encode response", "err", err)
	}
}

// writeData writes a success envelope.
func writeData(w http.ResponseWriter, status int, data any) {
	writeJSON(w, status, dataEnvelope{Data: data})
}

// writePage writes a success envelope with pagination metadata.
func writePage(w http.ResponseWriter, status int, data any, total, page, perPage int, filters map[string]any) {
	pages := 0
	if perPage > 0 {
		pages = (total + perPage - 1) / perPage
	}
	writeJSON(w, status, dataEnvelope{Data: data, Meta: &pageMeta{
		Total: total, Page: page, PerPage: perPage, TotalPages: pages, Filters: filters,
	}})
}

// writeError writes the failure envelope.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorEnvelope{Error: errorBody{Code: code, Message: message}})
}

// writeValidation writes a 400 with field-level messages.
func writeValidation(w http.ResponseWriter, resource string, errs ValidationErrors) {
	writeJSON(w, http.StatusBadRequest, errorEnvelope{Error: errorBody{
		Code: "validation_failed", Message: errs.Error(), Fields: errs.Fields(), Resource: resource,
	}})
}

// writeStoreError maps a repository error onto a status and envelope, logging
// anything that is not an expected domain failure.
func writeStoreError(w http.ResponseWriter, r *http.Request, err error) {
	var ve ValidationErrors
	switch {
	case errors.As(err, &ve):
		writeValidation(w, "", ve)
		return
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "That record no longer exists.")
		return
	case errors.Is(err, store.ErrConflict):
		writeJSON(w, http.StatusConflict, errorEnvelope{Error: errorBody{
			Code: "conflict", Message: "That change conflicts with an existing record.",
		}})
		return
	case errors.Is(err, store.ErrNegativeStock):
		writeJSON(w, http.StatusConflict, errorEnvelope{Error: errorBody{
			Code: "negative_stock", Message: "That adjustment would take stock below zero.",
		}})
		return
	case errors.Is(err, errCategoryNotEmpty):
		writeJSON(w, http.StatusConflict, errorEnvelope{Error: errorBody{
			Code: "category_not_empty", Message: "Move or delete the products in this category first.",
			Detail: err.Error(),
		}})
		return
	case errors.Is(err, store.ErrNotCancellable), errors.Is(err, errIllegalTransition):
		writeJSON(w, http.StatusConflict, errorEnvelope{Error: errorBody{
			Code: "illegal_status_transition", Message: err.Error(),
		}})
		return
	}
	slog.Error("adminapi: request failed",
		"method", r.Method, "path", r.URL.Path, "err", err)
	writeError(w, http.StatusInternalServerError, "internal_error",
		"The change could not be completed. Please try again.")
}

// ---------------------------------------------------------------------------
// Request helpers
// ---------------------------------------------------------------------------

// decodeJSON reads and strictly decodes a JSON body: unknown fields, trailing
// documents and oversized payloads are rejected.
func decodeJSON(r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("a JSON body is required")
		}
		return simplifyJSONError(err)
	}
	if dec.More() {
		return errors.New("the body must contain exactly one JSON document")
	}
	return nil
}

// simplifyJSONError turns encoding/json prose into something an operator can
// act on without leaking internals.
func simplifyJSONError(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "json: unknown field"):
		return errors.New("the request contains an unknown field")
	case strings.Contains(msg, "cannot unmarshal"):
		return errors.New("a field has the wrong type")
	case strings.Contains(msg, "stream error"), strings.Contains(msg, "too large"):
		return errors.New("the request body is too large")
	default:
		return errors.New("the request body is not valid JSON")
	}
}

// pathID reads a positive integer path parameter.
func pathID(r *http.Request, name string) (int64, error) {
	raw := strings.TrimSpace(r.PathValue(name))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return id, nil
}

// queryInt reads an integer query parameter with a default.
func queryInt(r *http.Request, name string, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return v
}

// queryInt64Ptr reads an optional integer query parameter.
func queryInt64Ptr(r *http.Request, name string) *int64 {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil
	}
	return &v
}

// queryBool reads a boolean query parameter accepting 1/0/true/false/yes/no.
func queryBool(r *http.Request, name string) (bool, bool) {
	raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(name)))
	switch raw {
	case "":
		return false, false
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

// queryTime reads an RFC3339 or YYYY-MM-DD query timestamp.
func queryTime(r *http.Request, name string) (*time.Time, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return nil, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return ptr(t.UTC()), nil
		}
	}
	return nil, fmt.Errorf("%s must be a date (YYYY-MM-DD) or RFC3339 timestamp", name)
}

// ---------------------------------------------------------------------------
// Actor and audit
// ---------------------------------------------------------------------------

// actor returns the email of the signed-in administrator ("" outside the
// guard, which cannot happen because every route is guarded).
func actor(r *http.Request) string {
	if admin, ok := authmiddleware.AdminFromContext(r.Context()); ok {
		return admin.Email
	}
	return ""
}

// audit writes one audit_log entry. Failures are logged, never surfaced: an
// audit write must not turn a successful change into a 500.
func (a *API) audit(r *http.Request, action, entity, entityID string, detail any) {
	if err := a.st.AddAudit(r.Context(), actor(r), action, entity, entityID, detail); err != nil {
		slog.Error("adminapi: write audit entry", "action", action, "err", err)
	}
}

func ptr[T any](v T) *T { return &v }

func idString(id int64) string { return strconv.FormatInt(id, 10) }

// parseIntStrict parses a strictly numeric query/path value (no spaces, no
// signs, no separators) so "1e3" and " 12" are rejected.
func parseIntStrict(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty integer")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("%q is not an integer", s)
		}
	}
	return strconv.ParseInt(s, 10, 64)
}
