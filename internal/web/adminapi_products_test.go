package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// firstCategoryID returns the id of the first seeded category.
func firstCategoryID(t *testing.T, c *adminClient) int64 {
	t.Helper()
	env := c.mustOK(http.MethodGet, "/admin/api/categories", nil)
	var rows []struct {
		ID   int64  `json:"id"`
		Slug string `json:"slug"`
	}
	c.data(t, env, &rows)
	if len(rows) == 0 {
		t.Fatal("the demo dataset has no categories")
	}
	return rows[0].ID
}

func TestAdminProductCRUDRoundTrip(t *testing.T) {
	c := seededAdminEnv(t).client
	categoryID := firstCategoryID(t, c)

	// -- create ---------------------------------------------------------------
	created := c.mustOK(http.MethodPost, "/admin/api/products", map[string]any{
		"name":        "Aurora Test Turntable",
		"brand":       "Aurora Audio Lab",
		"category_id": categoryID,
		"summary":     "A belt-drive turntable built for the test suite.",
		"price_cents": 129900,
		"stock":       7,
		"specs":       json.RawMessage(`{"drive":"belt","weight_kg":6.4,"warranty":"years"}`),
	}, http.StatusCreated).Data
	var row productRow
	c.data(t, apiEnvelope{Data: created}, &row)

	if row.Slug != "aurora-test-turntable" {
		t.Errorf("slug = %q, want aurora-test-turntable", row.Slug)
	}
	if row.SKU == "" {
		t.Error("the SKU was not generated")
	}
	if row.StockState != "in_stock" {
		t.Errorf("stock_state = %q, want in_stock", row.StockState)
	}
	if row.ImageSpec == nil || string(row.ImageSpec) == "{}" {
		t.Errorf("image_spec was not derived from the category: %s", row.ImageSpec)
	}
	if row.Specs["drive"] != "belt" {
		t.Errorf("specs were not stored: %v", row.Specs)
	}
	if fmt.Sprint(row.Specs["weight_kg"]) != "6.4" {
		t.Errorf("numeric spec value = %v, want 6.4", row.Specs["weight_kg"])
	}

	// The first stock level is recorded in the movement ledger.
	movements := stockMovements(t, c, row.ID)
	if len(movements) == 0 {
		t.Fatal("creating a stocked product did not record an inventory movement")
	}

	// -- read -----------------------------------------------------------------
	got := c.mustOK(http.MethodGet, "/admin/api/products/"+fmt.Sprint(row.ID), nil)
	var detail struct {
		Product productRow `json:"product"`
	}
	c.data(t, got, &detail)
	if detail.Product.Name != "Aurora Test Turntable" {
		t.Errorf("name = %q, want the created name", detail.Product.Name)
	}

	// -- update ---------------------------------------------------------------
	updated := c.mustOK(http.MethodPatch, "/admin/api/products/"+fmt.Sprint(row.ID), map[string]any{
		"price_cents":  99900,
		"slug":         "aurora-turntable-test",
		"is_published": false,
	})
	var patched productRow
	c.data(t, updated, &patched)
	if patched.PriceCents != 99900 {
		t.Errorf("price = %d, want 99900", patched.PriceCents)
	}
	if patched.Slug != "aurora-turntable-test" {
		t.Errorf("slug = %q, want aurora-turntable-test", patched.Slug)
	}
	if patched.IsPublished {
		t.Error("the product should be a draft after unpublishing")
	}
	// The name was not touched, so the generated slug stays.
	if patched.Brand != "Aurora Audio Lab" {
		t.Errorf("brand was clobbered by the patch: %q", patched.Brand)
	}

	// -- soft delete and restore ---------------------------------------------
	c.mustOK(http.MethodDelete, "/admin/api/products/"+fmt.Sprint(row.ID), nil)

	list := listProducts(t, c, "?deleted=true&q=Aurora+Test+Turntable")
	if len(list) != 1 || !list[0].IsDeleted {
		t.Fatalf("soft-deleted product not listed in the trash: %+v", list)
	}
	if live := listProducts(t, c, "?q=Aurora+Test+Turntable"); len(live) != 0 {
		t.Errorf("a trashed product is still visible in the catalogue: %d rows", len(live))
	}

	restored := c.mustOK(http.MethodPost, "/admin/api/products/"+fmt.Sprint(row.ID)+"/restore", nil)
	var back productRow
	c.data(t, restored, &back)
	if back.IsDeleted {
		t.Error("the restored product is still marked as deleted")
	}

	// Restoring a live product is a conflict, not a silent success.
	c.mustFail(http.MethodPost, "/admin/api/products/"+fmt.Sprint(row.ID)+"/restore", nil,
		http.StatusConflict)
}

func TestAdminProductValidationFailures(t *testing.T) {
	c := seededAdminEnv(t).client
	categoryID := firstCategoryID(t, c)

	cases := []struct {
		name  string
		body  map[string]any
		field string
	}{
		{"missing name", map[string]any{"brand": "X", "category_id": categoryID}, "name"},
		{"missing brand", map[string]any{"name": "Probe", "category_id": categoryID}, "brand"},
		{"missing category", map[string]any{"name": "Probe", "brand": "X"}, "category_id"},
		{"negative price", map[string]any{
			"name": "Probe", "brand": "X", "category_id": categoryID, "price_cents": -1,
		}, "price_cents"},
		{"compare below price", map[string]any{
			"name": "Probe", "brand": "X", "category_id": categoryID,
			"price_cents": 500, "compare_at_price_cents": 100,
		}, "compare_at_price_cents"},
		{"negative stock", map[string]any{
			"name": "Probe", "brand": "X", "category_id": categoryID, "stock": -3,
		}, "stock"},
		{"bad slug", map[string]any{
			"name": "Probe", "brand": "X", "category_id": categoryID, "slug": "Not A Slug!",
		}, "slug"},
		{"bad sku", map[string]any{
			"name": "Probe", "brand": "X", "category_id": categoryID, "sku": "ab",
		}, "sku"},
		{"specs not an object", map[string]any{
			"name": "Probe", "brand": "X", "category_id": categoryID,
			"specs": json.RawMessage(`["nope"]`),
		}, "specs"},
		{"specs value too long", map[string]any{
			"name": "Probe", "brand": "X", "category_id": categoryID,
			"specs": json.RawMessage(fmt.Sprintf(`{"note":"%s"}`, repeat("x", 400))),
		}, "specs.note"},
		{"unknown field", map[string]any{
			"name": "Probe", "brand": "X", "category_id": categoryID, "surprise": true,
		}, ""},
		{"rating out of range", map[string]any{
			"name": "Probe", "brand": "X", "category_id": categoryID, "rating": 9.5,
		}, "rating"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := c.mustFail(http.MethodPost, "/admin/api/products", tc.body, http.StatusBadRequest)
			if env.Error.Code != "validation_failed" && tc.field != "" {
				t.Errorf("code = %q, want validation_failed", env.Error.Code)
			}
			if tc.field != "" && env.Error.Fields[tc.field] == "" {
				t.Errorf("no field error reported for %q; got %v", tc.field, env.Error.Fields)
			}
		})
	}

	// A malformed body is rejected before any validation runs.
	env := c.mustFail(http.MethodPost, "/admin/api/products", `{"name":`, http.StatusBadRequest)
	if env.Error.Code != "invalid_json" {
		t.Errorf("malformed JSON code = %q, want invalid_json", env.Error.Code)
	}
}

func TestAdminProductSlugAndSKUCollisions(t *testing.T) {
	c := seededAdminEnv(t).client
	categoryID := firstCategoryID(t, c)
	base := map[string]any{
		"name": "Collision Probe Speaker", "brand": "Probe Labs",
		"category_id": categoryID, "price_cents": 1000,
	}

	first := c.mustOK(http.MethodPost, "/admin/api/products", base, http.StatusCreated)
	var firstRow productRow
	c.data(t, first, &firstRow)
	if firstRow.Slug != "collision-probe-speaker" {
		t.Errorf("first slug = %q, want collision-probe-speaker", firstRow.Slug)
	}

	// A second product with the same name gets a numbered slug automatically.
	second := c.mustOK(http.MethodPost, "/admin/api/products", base, http.StatusCreated)
	var secondRow productRow
	c.data(t, second, &secondRow)
	if secondRow.Slug != "collision-probe-speaker-2" {
		t.Errorf("second slug = %q, want collision-probe-speaker-2", secondRow.Slug)
	}
	if secondRow.SKU == firstRow.SKU {
		t.Errorf("both products share the SKU %q", secondRow.SKU)
	}

	// An explicit duplicate slug is rejected with a field error.
	third := map[string]any{
		"name": "Different Name", "brand": "Probe Labs",
		"category_id": categoryID, "slug": firstRow.Slug,
	}
	env := c.mustFail(http.MethodPost, "/admin/api/products", third, http.StatusBadRequest)
	if env.Error.Fields["slug"] == "" {
		t.Errorf("duplicate slug not reported: %v", env.Error.Fields)
	}

	// So is an explicit duplicate SKU.
	fourth := map[string]any{
		"name": "Another Name", "brand": "Probe Labs",
		"category_id": categoryID, "sku": firstRow.SKU,
	}
	env = c.mustFail(http.MethodPost, "/admin/api/products", fourth, http.StatusBadRequest)
	if env.Error.Fields["sku"] == "" {
		t.Errorf("duplicate SKU not reported: %v", env.Error.Fields)
	}
}

func TestAdminProductBulkActions(t *testing.T) {
	c := seededAdminEnv(t).client
	categoryID := firstCategoryID(t, c)
	categories := categoryIDs(t, c)

	ids := []int64{}
	for i := 0; i < 3; i++ {
		created := c.mustOK(http.MethodPost, "/admin/api/products", map[string]any{
			"name": fmt.Sprintf("Bulk Probe %d", i), "brand": "Bulk Labs",
			"category_id": categoryID, "price_cents": 1000 * (i + 1), "stock": 5,
		}, http.StatusCreated)
		var row productRow
		c.data(t, created, &row)
		ids = append(ids, row.ID)
	}

	// Unpublish all three.
	env := c.mustOK(http.MethodPost, "/admin/api/products/bulk", map[string]any{
		"ids": ids, "action": "unpublish",
	})
	var result struct {
		Action  string `json:"action"`
		Updated int    `json:"updated"`
		Failed  int    `json:"failed"`
	}
	c.data(t, env, &result)
	if result.Updated != 3 || result.Failed != 0 {
		t.Errorf("bulk unpublish: updated = %d failed = %d, want 3/0", result.Updated, result.Failed)
	}
	for _, id := range ids {
		single := c.mustOK(http.MethodGet, "/admin/api/products/"+fmt.Sprint(id), nil)
		var detail struct {
			Product productRow `json:"product"`
		}
		c.data(t, single, &detail)
		if detail.Product.IsPublished {
			t.Errorf("product %d is still published after the bulk unpublish", id)
		}
	}

	// Move them to another category.
	other := int64(categories[0])
	if len(categories) > 1 {
		other = categories[1]
	}
	c.mustOK(http.MethodPost, "/admin/api/products/bulk", map[string]any{
		"ids": ids, "action": "move", "category_id": other,
	})
	for _, id := range ids {
		single := c.mustOK(http.MethodGet, "/admin/api/products/"+fmt.Sprint(id), nil)
		var detail struct {
			Product productRow `json:"product"`
		}
		c.data(t, single, &detail)
		if detail.Product.CategoryID != other {
			t.Errorf("product %d is in category %d, want %d", id, detail.Product.CategoryID, other)
		}
	}

	// A bulk stock change needs a reason and may not go negative.
	c.mustFail(http.MethodPost, "/admin/api/products/bulk", map[string]any{
		"ids": ids, "action": "stock", "delta": -100,
	}, http.StatusBadRequest)
	c.mustOK(http.MethodPost, "/admin/api/products/bulk", map[string]any{
		"ids": ids, "action": "stock", "delta": -2, "reason": "damaged in the test lab",
	})

	// An unknown action is rejected.
	env = c.mustFail(http.MethodPost, "/admin/api/products/bulk", map[string]any{
		"ids": ids, "action": "explode",
	}, http.StatusBadRequest)
	if env.Error.Fields["action"] == "" {
		t.Errorf("unknown action not reported: %v", env.Error.Fields)
	}

	// Bulk delete moves every product to the trash.
	c.mustOK(http.MethodPost, "/admin/api/products/bulk", map[string]any{
		"ids": ids, "action": "delete",
	})
	trashed := listProducts(t, c, "?deleted=true&per_page=50&q=Bulk+Probe")
	if len(trashed) != 3 {
		t.Errorf("trashed products = %d, want 3", len(trashed))
	}
}

func TestAdminStockAdjustments(t *testing.T) {
	c := seededAdminEnv(t).client
	categoryID := firstCategoryID(t, c)
	created := c.mustOK(http.MethodPost, "/admin/api/products", map[string]any{
		"name": "Stock Ledger Probe", "brand": "Ledger Labs",
		"category_id": categoryID, "price_cents": 2500, "stock": 10,
	}, http.StatusCreated)
	var row productRow
	c.data(t, created, &row)
	path := "/admin/api/products/" + fmt.Sprint(row.ID) + "/stock"

	// A positive delta.
	env := c.mustOK(http.MethodPost, path, map[string]any{
		"delta": 5, "reason": "restock from the supplier",
	})
	var moved struct {
		Product  productRow `json:"product"`
		Movement struct {
			Delta       int    `json:"delta"`
			StockBefore int    `json:"stock_before"`
			StockAfter  int    `json:"stock_after"`
			Reason      string `json:"reason"`
			Actor       string `json:"actor"`
		} `json:"movement"`
	}
	c.data(t, env, &moved)
	if moved.Product.Stock != 15 {
		t.Errorf("stock = %d, want 15", moved.Product.Stock)
	}
	if moved.Movement.StockBefore != 10 || moved.Movement.StockAfter != 15 {
		t.Errorf("movement recorded %d -> %d, want 10 -> 15",
			moved.Movement.StockBefore, moved.Movement.StockAfter)
	}
	if moved.Movement.Actor == "" {
		t.Error("the movement does not record who made it")
	}

	// An absolute level.
	c.mustOK(http.MethodPost, path, map[string]any{"absolute": 3, "reason": "cycle count correction"})

	// Going below zero is refused and changes nothing.
	c.mustFail(http.MethodPost, path, map[string]any{"delta": -50, "reason": "overshoot"},
		http.StatusConflict)
	after := c.mustOK(http.MethodGet, "/admin/api/products/"+fmt.Sprint(row.ID), nil)
	var detail struct {
		Product productRow `json:"product"`
	}
	c.data(t, after, &detail)
	if detail.Product.Stock != 3 {
		t.Errorf("stock after the refused change = %d, want 3", detail.Product.Stock)
	}
	if detail.Product.StockState != "low_stock" {
		t.Errorf("stock_state = %q, want low_stock", detail.Product.StockState)
	}

	// Both delta and absolute at once, or neither, is a field error.
	c.mustFail(http.MethodPost, path, map[string]any{
		"delta": 1, "absolute": 4, "reason": "ambiguous",
	}, http.StatusBadRequest)
	c.mustFail(http.MethodPost, path, map[string]any{"reason": "nothing"}, http.StatusBadRequest)
	// A reason is mandatory.
	c.mustFail(http.MethodPost, path, map[string]any{"delta": 1}, http.StatusBadRequest)

	// Every accepted change left a ledger row, newest first.
	movements := stockMovements(t, c, row.ID)
	if len(movements) < 3 {
		t.Fatalf("movement ledger has %d rows, want at least 3 (create, +5, absolute)", len(movements))
	}
	if movements[0].Reason != "cycle count correction" {
		t.Errorf("newest movement reason = %q, want the cycle count correction", movements[0].Reason)
	}

	// The adjustment shows up in the audit log.
	if !auditHasAction(t, c, "inventory.stock.adjusted") {
		t.Error("no audit entry for the stock adjustment")
	}
}

func TestAdminProductFiltersAndPaging(t *testing.T) {
	c := seededAdminEnv(t).client

	page1 := pageProducts(t, c, "?per_page=5&page=1")
	if len(page1) != 5 {
		t.Fatalf("page 1 returned %d rows, want 5", len(page1))
	}
	page2 := pageProducts(t, c, "?per_page=5&page=2")
	if len(page2) != 5 {
		t.Fatalf("page 2 returned %d rows, want 5", len(page2))
	}
	if page1[0].ID == page2[0].ID {
		t.Error("pagination returned the same row twice")
	}

	// Filtering by stock state and by published flag both narrow the list.
	low := listProducts(t, c, "?stock=low")
	for _, row := range low {
		if row.Stock > row.LowStockAt {
			t.Errorf("product %d has stock %d above threshold %d in the low-stock filter",
				row.ID, row.Stock, row.LowStockAt)
		}
	}
	drafts := listProducts(t, c, "?published=false")
	for _, row := range drafts {
		if row.IsPublished {
			t.Errorf("product %d is published but matched the drafts filter", row.ID)
		}
	}

	// An unknown stock filter is a 400.
	c.mustFail(http.MethodGet, "/admin/api/products?stock=maybe", nil, http.StatusBadRequest)

	// Sorting by price works in both directions.
	asc := listProducts(t, c, "?sort=price_asc&per_page=5")
	if len(asc) >= 2 && asc[0].PriceCents > asc[1].PriceCents {
		t.Errorf("price_asc sort is not ascending: %d then %d", asc[0].PriceCents, asc[1].PriceCents)
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// listProducts returns the first page of the admin product list.
func listProducts(t *testing.T, c *adminClient, query string) []productRow {
	t.Helper()
	return pageProducts(t, c, query)
}

// pageProducts decodes a product list response.
func pageProducts(t *testing.T, c *adminClient, query string) []productRow {
	t.Helper()
	env := c.mustOK(http.MethodGet, "/admin/api/products"+query, nil)
	var page struct {
		Data []productRow `json:"data"`
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("decode product page: %v", err)
	}
	return page.Data
}

// stockMovement mirrors one ledger row.
type stockMovement struct {
	ID          int64  `json:"id"`
	Delta       int    `json:"delta"`
	StockBefore int    `json:"stock_before"`
	StockAfter  int    `json:"stock_after"`
	Reason      string `json:"reason"`
	Actor       string `json:"actor"`
}

// stockMovements returns the ledger of one product.
func stockMovements(t *testing.T, c *adminClient, productID int64) []stockMovement {
	t.Helper()
	env := c.mustOK(http.MethodGet, "/admin/api/inventory/movements?product_id="+fmt.Sprint(productID), nil)
	var page struct {
		Data []stockMovement `json:"data"`
	}
	if err := json.Unmarshal(mustBytes(env), &page); err != nil {
		t.Fatalf("decode movements: %v", err)
	}
	return page.Data
}

// categoryIDs returns the ids of every category.
func categoryIDs(t *testing.T, c *adminClient) []int64 {
	t.Helper()
	env := c.mustOK(http.MethodGet, "/admin/api/categories", nil)
	var rows []struct {
		ID int64 `json:"id"`
	}
	c.data(t, env, &rows)
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return ids
}

// auditHasAction reports whether the audit log records an action.
func auditHasAction(t *testing.T, c *adminClient, action string) bool {
	t.Helper()
	env := c.mustOK(http.MethodGet, "/admin/api/audit?limit=200", nil)
	var page struct {
		Data []struct {
			Action string `json:"action"`
		} `json:"data"`
	}
	if err := json.Unmarshal(mustBytes(env), &page); err != nil {
		t.Fatalf("decode audit log: %v", err)
	}
	for _, entry := range page.Data {
		if entry.Action == action {
			return true
		}
	}
	return false
}

// mustBytes re-encodes an envelope so a page of data can be decoded with its
// pagination block intact.
func mustBytes(env apiEnvelope) []byte {
	raw, _ := json.Marshal(env)
	return raw
}

// repeat builds a string of n copies of s.
func repeat(s string, n int) string {
	var b []byte
	for i := 0; i < n; i++ {
		b = append(b, s...)
	}
	return string(b)
}
