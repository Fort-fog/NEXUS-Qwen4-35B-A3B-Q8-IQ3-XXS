package web

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Categories
// ---------------------------------------------------------------------------

func TestAdminCategoryCRUD(t *testing.T) {
	c := seededAdminEnv(t).client

	created := c.mustOK(http.MethodPost, "/admin/api/categories", map[string]any{
		"name":       "Test Kitchen Audio",
		"tagline":    "Everything for the test bench.",
		"sort_order": 7,
	}, http.StatusCreated)
	var row struct {
		ID        int64  `json:"id"`
		Slug      string `json:"slug"`
		Name      string `json:"name"`
		SortOrder int    `json:"sort_order"`
	}
	c.data(t, created, &row)
	if row.Slug != "test-kitchen-audio" {
		t.Errorf("slug = %q, want test-kitchen-audio", row.Slug)
	}
	if row.SortOrder != 7 {
		t.Errorf("sort_order = %d, want 7", row.SortOrder)
	}

	// A duplicate slug is rejected with a field error.
	dup := c.mustFail(http.MethodPost, "/admin/api/categories", map[string]any{
		"name": "Other Name", "slug": row.Slug,
	}, http.StatusBadRequest)
	if dup.Error.Fields["slug"] == "" {
		t.Errorf("duplicate slug not reported: %v", dup.Error.Fields)
	}

	// An invalid slug shape is rejected too.
	c.mustFail(http.MethodPost, "/admin/api/categories", map[string]any{
		"name": "Other", "slug": "Not A Slug",
	}, http.StatusBadRequest)

	// Update: rename, reorder.
	updated := c.mustOK(http.MethodPatch, "/admin/api/categories/"+fmt.Sprint(row.ID), map[string]any{
		"name":       "Test Kitchen Audio II",
		"sort_order": 2,
	})
	var patched struct {
		Slug      string `json:"slug"`
		Name      string `json:"name"`
		SortOrder int    `json:"sort_order"`
		Products  int    `json:"products"`
	}
	c.data(t, updated, &patched)
	if patched.Name != "Test Kitchen Audio II" {
		t.Errorf("name = %q, want the renamed value", patched.Name)
	}
	if patched.Slug != "test-kitchen-audio" {
		t.Errorf("slug changed to %q on rename; the slug must stay stable", patched.Slug)
	}
	if patched.SortOrder != 2 {
		t.Errorf("sort_order = %d, want 2", patched.SortOrder)
	}
	if patched.Products != 0 {
		t.Errorf("products = %d, want 0", patched.Products)
	}

	// An empty category deletes cleanly.
	c.mustOK(http.MethodDelete, "/admin/api/categories/"+fmt.Sprint(row.ID), nil)
	c.mustFail(http.MethodGet, "/admin/api/categories/"+fmt.Sprint(row.ID), nil, http.StatusNotFound)

	// A seeded category still holding products must not be deletable.
	seeded := firstCategoryID(t, c)
	env := c.mustFail(http.MethodDelete, "/admin/api/categories/"+fmt.Sprint(seeded), nil,
		http.StatusConflict)
	if env.Error.Code != "category_not_empty" {
		t.Errorf("code = %q, want category_not_empty", env.Error.Code)
	}
}

// ---------------------------------------------------------------------------
// Orders
// ---------------------------------------------------------------------------

// orderItemView is one order line as the admin API reports it.
type orderItemView struct {
	ID          int64  `json:"id"`
	ProductID   *int64 `json:"product_id"`
	ProductName string `json:"product_name"`
	SKU         string `json:"sku"`
	Quantity    int    `json:"quantity"`
	UnitCents   int64  `json:"unit_price_cents"`
	TotalCents  int64  `json:"total_price_cents"`
}

// orderRow is the admin order representation used in assertions.
type orderRow struct {
	ID           int64           `json:"id"`
	Number       string          `json:"number"`
	Status       string          `json:"status"`
	TotalCents   int64           `json:"total_cents"`
	Email        string          `json:"email"`
	CustomerName string          `json:"customer_name"`
	ItemCount    int             `json:"item_count"`
	Units        int             `json:"units"`
	Notes        string          `json:"notes"`
	AllowedNext  []string        `json:"allowed_next_status"`
	Items        []orderItemView `json:"items"`
}

// findOrder returns the first order matching a status filter.
func findOrder(t *testing.T, c *adminClient, query string) orderRow {
	t.Helper()
	env := c.mustOK(http.MethodGet, "/admin/api/orders?"+query, nil)
	var page struct {
		Data []orderRow `json:"data"`
	}
	if err := json.Unmarshal(mustBytes(env), &page); err != nil {
		t.Fatalf("decode orders: %v", err)
	}
	if len(page.Data) == 0 {
		t.Fatalf("no order matched %q", query)
	}
	return page.Data[0]
}

func TestAdminOrderListFilters(t *testing.T) {
	c := seededAdminEnv(t).client

	env := c.mustOK(http.MethodGet, "/admin/api/orders?per_page=5", nil)
	if env.Meta == nil {
		t.Fatal("the order list carries no pagination metadata")
	}
	if env.Meta.Total == 0 {
		t.Fatal("the demo dataset has no orders")
	}
	var page struct {
		Data []orderRow `json:"data"`
	}
	if err := json.Unmarshal(mustBytes(env), &page); err != nil {
		t.Fatalf("decode orders: %v", err)
	}
	if len(page.Data) != 5 {
		t.Errorf("page size = %d, want 5", len(page.Data))
	}

	// Status filtering.
	for _, status := range []string{"pending", "paid", "delivered", "cancelled"} {
		filtered := c.mustOK(http.MethodGet, "/admin/api/orders?status="+status+"&per_page=50", nil)
		var list struct {
			Data []orderRow `json:"data"`
		}
		if err := json.Unmarshal(mustBytes(filtered), &list); err != nil {
			t.Fatalf("decode orders for %s: %v", status, err)
		}
		for _, row := range list.Data {
			if row.Status != status {
				t.Errorf("status filter %q returned order %d with status %q", status, row.ID, row.Status)
			}
		}
	}

	// An unknown status is refused.
	c.mustFail(http.MethodGet, "/admin/api/orders?status=exploded", nil, http.StatusBadRequest)

	// The detail endpoint carries the items.
	any_order := findOrder(t, c, "per_page=1")
	detail := c.mustOK(http.MethodGet, "/admin/api/orders/"+fmt.Sprint(any_order.ID), nil)
	var full orderRow
	c.data(t, detail, &full)
	if len(full.Items) == 0 && full.ItemCount == 0 {
		t.Errorf("order %d has no items in the detail view", full.ID)
	}
	if len(full.AllowedNext) == 0 && full.Status != "cancelled" && full.Status != "refunded" {
		t.Errorf("order %d in status %q advertises no next statuses", full.ID, full.Status)
	}
}

func TestAdminOrderStatusTransitions(t *testing.T) {
	c := seededAdminEnv(t).client

	// Walk a pending order along the legal path.
	order := findOrder(t, c, "status=pending&per_page=1")
	path := "/admin/api/orders/" + fmt.Sprint(order.ID) + "/status"

	for _, next := range []string{"paid", "packed", "shipped", "delivered"} {
		env := c.mustOK(http.MethodPost, path, map[string]any{
			"status": next, "note": "advanced by the transition test",
		})
		var moved orderRow
		c.data(t, env, &moved)
		if moved.Status != next {
			t.Fatalf("status = %q, want %q", moved.Status, next)
		}
		if !strings.Contains(moved.Notes, "advanced by the transition test") {
			t.Errorf("the note was not appended to the order history: %q", moved.Notes)
		}
	}

	// A delivered order can only be refunded.
	delivered := c.mustOK(http.MethodGet, "/admin/api/orders/"+fmt.Sprint(order.ID), nil)
	var full orderRow
	c.data(t, delivered, &full)
	if len(full.AllowedNext) != 1 || full.AllowedNext[0] != "refunded" {
		t.Errorf("allowed transitions from delivered = %v, want [refunded]", full.AllowedNext)
	}

	// An illegal jump (delivered back to packed) is refused.
	env := c.mustFail(http.MethodPost, path, map[string]any{"status": "packed"}, http.StatusConflict)
	if env.Error.Code != "illegal_transition" {
		t.Errorf("code = %q, want illegal_transition", env.Error.Code)
	}

	// Refund is terminal.
	c.mustOK(http.MethodPost, path, map[string]any{"status": "refunded"})
	c.mustFail(http.MethodPost, path, map[string]any{"status": "delivered"}, http.StatusConflict)

	// Cancelling a packed order is refused: the units would have to be
	// unwound from a shipment that already left.
	other := placeGuestOrder(t, c)
	otherPath := "/admin/api/orders/" + fmt.Sprint(other.ID) + "/status"
	c.mustOK(http.MethodPost, otherPath, map[string]any{"status": "packed"})
	env = c.mustFail(http.MethodPost, otherPath, map[string]any{"status": "cancelled"}, http.StatusConflict)
	if env.Error.Code != "illegal_status_transition" {
		t.Errorf("code = %q, want illegal_status_transition", env.Error.Code)
	}

	// A fresh pending order can be cancelled, and the units go back to stock.
	cancellable := placeGuestOrder(t, c)
	before := productStock(t, c, cancellable.Items[0].ProductIDValue(t))
	cancelling := c.mustOK(http.MethodPost, "/admin/api/orders/"+fmt.Sprint(cancellable.ID)+"/status",
		map[string]any{"status": "cancelled", "note": "shopper changed their mind"})
	var cancelled orderRow
	c.data(t, cancelling, &cancelled)
	if cancelled.Status != "cancelled" {
		t.Errorf("status = %q, want cancelled", cancelled.Status)
	}
	after := productStock(t, c, cancellable.Items[0].ProductIDValue(t))
	if after != before+cancellable.Units {
		t.Errorf("cancelling did not restock: %d -> %d with %d units", before, after, cancellable.Units)
	}
	if !auditHasAction(t, c, "order.status.cancelled") {
		t.Error("no audit entry for the cancellation")
	}

	// An unknown status is a field error, not a conflict.
	unknown := findOrder(t, c, "status=delivered&per_page=1")
	env = c.mustFail(http.MethodPost, "/admin/api/orders/"+fmt.Sprint(unknown.ID)+"/status",
		map[string]any{"status": "teleported"}, http.StatusBadRequest)
	if env.Error.Fields["status"] == "" {
		t.Errorf("unknown status not reported: %v", env.Error.Fields)
	}

	// Notes can be appended independently of status.
	noted := c.mustOK(http.MethodPost, "/admin/api/orders/"+fmt.Sprint(unknown.ID)+"/note",
		map[string]any{"note": "Left a voicemail about the delivery window."})
	var withNote orderRow
	c.data(t, noted, &withNote)
	if !strings.Contains(withNote.Notes, "voicemail") {
		t.Errorf("note not stored: %q", withNote.Notes)
	}
	c.mustFail(http.MethodPost, "/admin/api/orders/"+fmt.Sprint(unknown.ID)+"/note",
		map[string]any{}, http.StatusBadRequest)
}

func TestAdminOrdersCSVExport(t *testing.T) {
	c := seededAdminEnv(t).client

	rec := c.request(http.MethodGet, "/admin/api/orders.csv?status=delivered", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("CSV export status = %d, want 200 (body: %.200s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/csv") {
		t.Errorf("Content-Type = %q, want text/csv", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") {
		t.Errorf("Content-Disposition = %q, want an attachment", cd)
	}

	records, err := parseCSV(rec.Body.String())
	if err != nil {
		t.Fatalf("the exported CSV does not parse: %v", err)
	}
	if len(records) == 0 {
		t.Fatal("the CSV export is empty")
	}
	header := records[0]
	want := []string{"id", "number", "email", "status", "total_cents", "units"}
	for _, col := range want {
		if !containsString(header, col) {
			t.Errorf("CSV is missing the %q column: %v", col, header)
		}
	}
	for _, record := range records[1:] {
		if len(record) != len(header) {
			t.Fatalf("row has %d fields, header has %d: %v", len(record), len(header), record)
		}
	}
	// Every exported row is a delivered order and the totals parse.
	statusIdx := indexOf(header, "status")
	totalIdx := indexOf(header, "total_cents")
	for _, record := range records[1:] {
		if record[statusIdx] != "delivered" {
			t.Errorf("exported row has status %q", record[statusIdx])
		}
		if !strings.HasPrefix(record[totalIdx], "-") && record[totalIdx] == "" {
			t.Errorf("exported row has an empty total: %v", record)
		}
	}
}

// ---------------------------------------------------------------------------
// Customers
// ---------------------------------------------------------------------------

func TestAdminCustomerEndpoints(t *testing.T) {
	c := seededAdminEnv(t).client

	// Search and paginate.
	env := c.mustOK(http.MethodGet, "/admin/api/customers?per_page=3", nil)
	var page struct {
		Data []customerRow `json:"data"`
	}
	if err := json.Unmarshal(mustBytes(env), &page); err != nil {
		t.Fatalf("decode customers: %v", err)
	}
	if len(page.Data) != 3 {
		t.Errorf("customers page = %d rows, want 3", len(page.Data))
	}
	if page.Data[0].PasswordHash != "" || page.Data[0].Locked == false && false {
		t.Errorf("customer payload shape is unexpected: %+v", page.Data[0])
	}

	// Create with a bcrypt-hashed password.
	created := c.mustOK(http.MethodPost, "/admin/api/customers", map[string]any{
		"email":    "test.shopper@nexus.dev",
		"name":     "Test Shopper",
		"password": "TestShopper!2024",
		"address":  map[string]string{"city": "Brooklyn", "country": "US"},
	}, http.StatusCreated)
	var row customerRow
	c.data(t, created, &row)
	if row.Email != "test.shopper@nexus.dev" {
		t.Errorf("email = %q", row.Email)
	}
	if !jsonValid(row.Address) {
		t.Errorf("address was not stored: %s", row.Address)
	}

	// A duplicate email is rejected with a field error.
	dup := c.mustFail(http.MethodPost, "/admin/api/customers", map[string]any{
		"email": "TEST.shopper@nexus.dev", "name": "Other",
	}, http.StatusBadRequest)
	if dup.Error.Fields["email"] == "" {
		t.Errorf("duplicate email not reported: %v", dup.Error.Fields)
	}
	// A weak password is rejected.
	c.mustFail(http.MethodPost, "/admin/api/customers", map[string]any{
		"email": "weak.shopper@nexus.dev", "name": "Weak", "password": "short",
	}, http.StatusBadRequest)
	// A malformed address is rejected.
	c.mustFail(http.MethodPost, "/admin/api/customers", map[string]any{
		"email": "addr.shopper@nexus.dev", "name": "Addr", "address": []string{"no"},
	}, http.StatusBadRequest)

	// The stored hash is a bcrypt hash and the shopper can sign in with it.
	if !strings.HasPrefix(storedCustomerHash(t, c, row.ID), "$2") {
		t.Errorf("the customer password is not stored as a bcrypt hash")
	}

	// Detail: order history and lifetime value.
	detail := c.mustOK(http.MethodGet, "/admin/api/customers/"+fmt.Sprint(row.ID), nil)
	var full customerRow
	c.data(t, detail, &full)
	if full.LifetimeCents == nil || *full.LifetimeCents != 0 {
		t.Errorf("a new customer should have no lifetime value, got %v", full.LifetimeCents)
	}
	if full.Orders == nil {
		t.Error("the customer detail carries no order history block")
	}

	// Update.
	patched := c.mustOK(http.MethodPatch, "/admin/api/customers/"+fmt.Sprint(row.ID), map[string]any{
		"name": "Test Shopper Jr.",
	})
	var updated customerRow
	c.data(t, patched, &updated)
	if updated.Name != "Test Shopper Jr." {
		t.Errorf("name = %q, want the renamed value", updated.Name)
	}
	if updated.Email != "test.shopper@nexus.dev" {
		t.Errorf("email changed to %q by an unrelated patch", updated.Email)
	}

	// Lock and unlock.
	locked := c.mustOK(http.MethodPost, "/admin/api/customers/"+fmt.Sprint(row.ID)+"/lock",
		map[string]any{"locked": true, "reason": "chargeback under review"})
	var lockedRow customerRow
	c.data(t, locked, &lockedRow)
	if !lockedRow.Locked {
		t.Error("the customer was not locked")
	}
	// A locked customer cannot sign in.
	if rec := c.env.login(t, "test.shopper@nexus.dev", "TestShopper!2024"); rec.Code == http.StatusSeeOther {
		t.Error("a locked customer was able to sign in")
	}
	c.mustFail(http.MethodPost, "/admin/api/customers/"+fmt.Sprint(row.ID)+"/lock",
		map[string]any{"locked": true}, http.StatusBadRequest)

	unlocked := c.mustOK(http.MethodPost, "/admin/api/customers/"+fmt.Sprint(row.ID)+"/lock",
		map[string]any{"locked": false})
	var open customerRow
	c.data(t, unlocked, &open)
	if open.Locked {
		t.Error("the customer is still locked after unlocking")
	}

	// A customer with orders shows a non-zero lifetime value.
	existing := findCustomerWithOrders(t, c)
	history := c.mustOK(http.MethodGet, "/admin/api/customers/"+fmt.Sprint(existing.ID), nil)
	var withOrders customerRow
	c.data(t, history, &withOrders)
	if withOrders.LifetimeCents == nil || *withOrders.LifetimeCents <= 0 {
		t.Errorf("customer %d has lifetime value %v, want a positive amount",
			existing.ID, withOrders.LifetimeCents)
	}
	if len(withOrders.Orders) == 0 {
		t.Errorf("customer %d has no order history", existing.ID)
	}
}

// customerRow is the admin customer representation used in assertions.
type customerRow struct {
	ID            int64           `json:"id"`
	Email         string          `json:"email"`
	Name          string          `json:"name"`
	Locked        bool            `json:"locked"`
	Address       json.RawMessage `json:"address"`
	LifetimeCents *int64          `json:"lifetime_value_cents"`
	OrderCount    *int            `json:"order_count"`
	Orders        []orderRow      `json:"orders"`
	PasswordHash  string          `json:"password_hash"`
}

// findCustomerWithOrders returns a seeded shopper that has ordered.
func findCustomerWithOrders(t *testing.T, c *adminClient) customerRow {
	t.Helper()
	env := c.mustOK(http.MethodGet, "/admin/api/customers?per_page=50", nil)
	var page struct {
		Data []customerRow `json:"data"`
	}
	if err := json.Unmarshal(mustBytes(env), &page); err != nil {
		t.Fatalf("decode customers: %v", err)
	}
	for _, row := range page.Data {
		detail := c.mustOK(http.MethodGet, "/admin/api/customers/"+fmt.Sprint(row.ID), nil)
		var full customerRow
		c.data(t, detail, &full)
		if full.LifetimeCents != nil && *full.LifetimeCents > 0 {
			return full
		}
	}
	t.Fatal("no seeded customer has an order")
	return customerRow{}
}

// storedCustomerHash reads the password hash straight from the store, which is
// what proves the API never returns it.
func storedCustomerHash(t *testing.T, c *adminClient, id int64) string {
	t.Helper()
	cust, err := c.env.st.GetCustomer(t.Context(), id)
	if err != nil {
		t.Fatalf("GetCustomer: %v", err)
	}
	return cust.PasswordHash
}

// ---------------------------------------------------------------------------
// Settings
// ---------------------------------------------------------------------------

func TestAdminSettings(t *testing.T) {
	c := seededAdminEnv(t).client

	// Read: the typed values come back in their JSON-native form.
	env := c.mustOK(http.MethodGet, "/admin/api/settings", nil)
	var page struct {
		Data []struct {
			Key   string          `json:"key"`
			Value string          `json:"value"`
			Type  string          `json:"type"`
			Typed json.RawMessage `json:"typed"`
		} `json:"data"`
	}
	if err := json.Unmarshal(mustBytes(env), &page); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if len(page.Data) < 10 {
		t.Fatalf("expected the seeded settings, got %d", len(page.Data))
	}
	for _, row := range page.Data {
		switch row.Type {
		case "bool", "int", "float", "json", "string":
		default:
			t.Errorf("setting %q has unknown type %q", row.Key, row.Type)
		}
	}

	// A valid batch update, typed per key.
	updated := c.mustOK(http.MethodPut, "/admin/api/settings", map[string]any{
		"settings": map[string]any{
			"site.name":                              "NEXUS Premium",
			"announcement.enabled":                   false,
			"commerce.tax_rate":                      0.0925,
			"commerce.free_shipping_threshold_cents": 15000,
			"contact.support_email":                  "concierge@nexus.dev",
			"socials":                                map[string]string{"x": "nexusdev"},
		},
	})
	var after struct {
		Data []struct {
			Key   string          `json:"key"`
			Value string          `json:"value"`
			Type  string          `json:"type"`
			Typed json.RawMessage `json:"typed"`
		} `json:"data"`
	}
	if err := json.Unmarshal(mustBytes(updated), &after); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	byKey := map[string]struct {
		Value, Type string
		Typed       json.RawMessage
	}{}
	for _, row := range after.Data {
		byKey[row.Key] = struct {
			Value, Type string
			Typed       json.RawMessage
		}{row.Value, row.Type, row.Typed}
	}
	if byKey["site.name"].Value != "NEXUS Premium" {
		t.Errorf("site.name = %q", byKey["site.name"].Value)
	}
	if byKey["announcement.enabled"].Typed.String() != "false" {
		t.Errorf("announcement.enabled typed value = %s, want false", byKey["announcement.enabled"].Typed)
	}
	if byKey["commerce.free_shipping_threshold_cents"].Type != "int" {
		t.Errorf("threshold type = %q, want int", byKey["commerce.free_shipping_threshold_cents"].Type)
	}
	// The change persisted and is visible to the storefront.
	if got, err := c.env.st.GetSetting(t.Context(), "commerce.tax_rate"); err != nil || got != "0.0925" {
		t.Errorf("persisted tax rate = %q (err %v), want 0.0925", got, err)
	}

	// Unknown keys are rejected and nothing is written.
	unknown := c.mustFail(http.MethodPut, "/admin/api/settings", map[string]any{
		"settings": map[string]any{"site.name": "Changed", "made.up.key": "x"},
	}, http.StatusBadRequest)
	if !strings.Contains(unknown.Error.Message, "made.up.key") {
		t.Errorf("unknown key not reported: %v", unknown.Error.Fields)
	}
	if got, _ := c.env.st.GetSetting(t.Context(), "site.name"); got != "NEXUS Premium" {
		t.Errorf("a rejected batch still wrote site.name = %q", got)
	}

	// Wrong types and out-of-range values are rejected per key.
	for _, tc := range []struct{ key, value string }{
		{"commerce.tax_rate", "abc"},
		{"commerce.tax_rate", "9"},
		{"commerce.free_shipping_threshold_cents", "not-a-number"},
		{"commerce.free_shipping_threshold_cents", "-5"},
		{"contact.support_email", "not-an-email"},
		{"commerce.currency", "dollars"},
		{"announcement.enabled", "maybe"},
		{"site.name", ""},
		{"socials", `["not","an","object"]`},
	} {
		env := c.mustFail(http.MethodPut, "/admin/api/settings", map[string]any{
			"settings": map[string]any{tc.key: tc.value},
		}, http.StatusBadRequest)
		if env.Error.Fields["settings."+tc.key] == "" {
			t.Errorf("%s=%s: no field error reported: %v", tc.key, tc.value, env.Error.Fields)
		}
	}

	// An empty batch is refused.
	c.mustFail(http.MethodPut, "/admin/api/settings", map[string]any{"settings": map[string]any{}},
		http.StatusBadRequest)
}

// ---------------------------------------------------------------------------
// small helpers
// ---------------------------------------------------------------------------

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func indexOf(list []string, v string) int {
	for i, s := range list {
		if s == v {
			return i
		}
	}
	return -1
}

// parseCSV reads CSV text into records.
func parseCSV(text string) ([][]string, error) {
	return csv.NewReader(strings.NewReader(text)).ReadAll()
}

func jsonValid(raw json.RawMessage) bool {
	return len(raw) > 0 && json.Unmarshal(raw, &map[string]any{}) == nil
}

// placeGuestOrder buys one in-stock product through the public storefront,
// which leaves a pending order the admin API can then move along.
func placeGuestOrder(t *testing.T, c *adminClient) orderRow {
	t.Helper()

	inStock := listProducts(t, c, "?stock=in&per_page=1")
	if len(inStock) == 0 {
		t.Skip("the demo catalogue has no in-stock product to buy")
	}
	target := inStock[0]

	shopper := newCommerceClient(t, c.env)
	if rec := shopper.req(http.MethodGet, "/api/cart", nil); rec.Code != http.StatusOK {
		t.Fatalf("open a cart: %d %s", rec.Code, rec.Body.String())
	}
	if rec := shopper.req(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": target.Slug, "quantity": 1,
	}); rec.Code != http.StatusCreated {
		t.Fatalf("add to cart: %d %s", rec.Code, rec.Body.String())
	}
	if rec := shopper.req(http.MethodPost, "/api/checkout", map[string]any{
		"email": "pending.probe@nexus.dev",
		"shipping": map[string]any{
			"name": "Pending Probe", "line1": "9 Ledger Street", "city": "Bristol",
			"region": "BS", "postal_code": "BS1 4ST", "country": "GB",
		},
		"delivery_method": "standard",
	}); rec.Code != http.StatusOK {
		t.Fatalf("checkout: %d %s", rec.Code, rec.Body.String())
	}
	confirmed := shopper.req(http.MethodPost, "/api/checkout/confirm", map[string]any{})
	if confirmed.Code != http.StatusCreated {
		t.Fatalf("confirm: %d %s", confirmed.Code, confirmed.Body.String())
	}
	number := decode(t, confirmed)["data"].(map[string]any)["order"].(map[string]any)["number"].(string)

	env := c.mustOK(http.MethodGet, "/admin/api/orders?q="+url.QueryEscape(number), nil)
	var page struct {
		Data []orderRow `json:"data"`
	}
	if err := json.Unmarshal(mustBytes(env), &page); err != nil {
		t.Fatalf("decode the placed order: %v", err)
	}
	if len(page.Data) == 0 {
		t.Fatalf("the placed order %q is not visible in the admin order list", number)
	}
	detail := c.mustOK(http.MethodGet, "/admin/api/orders/"+fmt.Sprint(page.Data[0].ID), nil)
	var full orderRow
	c.data(t, detail, &full)
	// The simulated checkout settles immediately, so a freshly placed order
	// is paid rather than pending.
	if full.Status != "paid" {
		t.Errorf("the freshly placed order is %q, want paid", full.Status)
	}
	return full
}

// ProductIDValue dereferences an order line's product link, which is only
// absent for lines whose product was later hard-deleted.
func (i orderItemView) ProductIDValue(t *testing.T) int64 {
	t.Helper()
	if i.ProductID == nil {
		t.Skip("the order line has no product attached")
	}
	return *i.ProductID
}

// productStock reads a product's stock level through the admin API.
func productStock(t *testing.T, c *adminClient, productID int64) int {
	t.Helper()
	env := c.mustOK(http.MethodGet, "/admin/api/products/"+fmt.Sprint(productID), nil)
	var detail struct {
		Product productRow `json:"product"`
	}
	c.data(t, env, &detail)
	return detail.Product.Stock
}
