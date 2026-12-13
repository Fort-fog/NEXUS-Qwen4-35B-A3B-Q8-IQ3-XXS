package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"nexus/internal/adminapi"
	"nexus/internal/auth"
	"nexus/internal/imgsvc"
	"nexus/internal/store"
	"nexus/internal/web/authmiddleware"
)

// This file holds the console form handlers: the mutations the server-rendered
// pages perform. Every handler answers a plain form post with a 303 redirect
// back to the list (or edit) page carrying a notice code, so the console is
// fully usable without JavaScript. The JSON API in internal/adminapi exposes
// the same operations for the progressive-enhancement layer.

// ---------------------------------------------------------------------------
// Shared helpers
// ---------------------------------------------------------------------------

// consoleActor returns the email of the signed-in administrator.
func (rt *router) consoleActor(r *http.Request) string {
	if admin, ok := authmiddleware.AdminFromContext(r.Context()); ok {
		return admin.Email
	}
	return "unknown"
}

// consoleBack redirects to target with a notice (or error) code attached.
func (rt *router) consoleBack(w http.ResponseWriter, r *http.Request, target, code string) {
	set := map[string]string{"notice": code}
	if _, isNotice := noticeCodes[code]; !isNotice {
		set = map[string]string{"error": code}
	}
	redirectBack(w, r, withQuery(target, set))
}

// noticeCodes are the codes that render as a success flash message.
var noticeCodes = map[string]bool{
	"saved": true, "created": true, "deleted": true, "moved": true,
	"status": true, "stocked": true, "locked": true, "unlocked": true,
}

// pathID parses the {id} path value of a console route.
func pathID(r *http.Request) (int64, error) {
	return strconv.ParseInt(r.PathValue("id"), 10, 64)
}

// ---------------------------------------------------------------------------
// Products
// ---------------------------------------------------------------------------

// handleAdminProductCreate stores a new product.
func (rt *router) handleAdminProductCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/products", "invalid")
		return
	}
	in, errs := rt.productInputFromForm(r, 0)
	if len(errs) > 0 {
		rt.showProductForm(w, r, 0, productFormValuesFromForm(r), errs)
		return
	}
	if taken, err := rt.st.ProductSlugTaken(r.Context(), in.Slug, 0); err == nil && taken {
		rt.showProductForm(w, r, 0, productFormValuesFromForm(r),
			map[string]string{"slug": "That slug is already used by another product."})
		return
	}
	if taken, err := rt.st.SKUTaken(r.Context(), in.SKU, 0); err == nil && taken {
		rt.showProductForm(w, r, 0, productFormValuesFromForm(r),
			map[string]string{"sku": "That SKU is already used by another product."})
		return
	}
	// The opening stock is recorded as a movement rather than baked into the
	// insert, so the product row and the inventory ledger can never disagree
	// about where the units came from.
	openingStock := in.Stock
	in.Stock = 0
	product, err := rt.st.CreateProduct(r.Context(), in)
	if err != nil {
		slog.Error("admin: create product", "err", err)
		rt.consoleRedirectError(w, r, "/admin/products", "invalid")
		return
	}
	if openingStock > 0 {
		if _, _, err := rt.st.ApplyStockChange(r.Context(), product.ID, store.StockChange{
			Delta: intPtr(openingStock), Reason: "initial stock on product create",
			Actor: rt.consoleActor(r),
		}); err != nil {
			slog.Warn("admin: initial stock movement", "err", err)
		}
	}
	rt.auditConsole(r, "product.created", "product", idString(product.ID), map[string]any{"sku": product.SKU})
	rt.consoleBack(w, r, "/admin/products", "created")
}

// handleAdminProductUpdate saves an existing product.
func (rt *router) handleAdminProductUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/products", "not_found")
		return
	}
	before, err := rt.st.GetProductAny(r.Context(), id)
	if err != nil {
		rt.consoleRedirectError(w, r, "/admin/products", "not_found")
		return
	}
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/products", "invalid")
		return
	}
	in, errs := rt.productInputFromForm(r, id)
	if len(errs) > 0 {
		rt.showProductForm(w, r, id, productFormValuesFromForm(r), errs)
		return
	}
	// The stock column is only ever written through the inventory ledger: the
	// row keeps its current figure here and the difference is applied as a
	// movement below, so the two can never drift apart.
	delta := in.Stock - before.Stock
	in.Stock = before.Stock
	if _, err := rt.st.UpdateProduct(r.Context(), id, in); err != nil {
		slog.Error("admin: update product", "err", err)
		rt.consoleRedirectError(w, r, "/admin/products", "invalid")
		return
	}
	if delta != 0 {
		if _, _, err := rt.st.ApplyStockChange(r.Context(), id, store.StockChange{
			Delta: intPtr(delta), Reason: "catalogue edit", Actor: rt.consoleActor(r),
		}); err != nil {
			slog.Warn("admin: catalogue edit stock movement", "err", err)
		}
	}
	rt.auditConsole(r, "product.updated", "product", idString(id), map[string]any{"sku": in.SKU})
	rt.consoleBack(w, r, "/admin/products/"+strconv.FormatInt(id, 10)+"/edit", "saved")
}

// handleAdminProductPublish flips the published flag (list toggle).
func (rt *router) handleAdminProductPublish(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/products", "not_found")
		return
	}
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/products", "invalid")
		return
	}
	published := r.FormValue("published") == "1" || r.FormValue("published") == "true"
	if err := rt.st.SetProductPublished(r.Context(), id, published); err != nil {
		slog.Error("admin: toggle publish", "err", err)
		rt.consoleRedirectError(w, r, "/admin/products", "not_found")
		return
	}
	rt.auditConsole(r, "product.publish", "product", idString(id), map[string]any{"published": published})
	target := r.FormValue("redirect")
	if target == "" {
		target = "/admin/products"
	}
	rt.consoleBack(w, r, safeConsolePath(target, "/admin/products"), "saved")
}

// handleAdminProductDelete archives a product.
func (rt *router) handleAdminProductDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/products", "not_found")
		return
	}
	if err := rt.st.SoftDeleteProduct(r.Context(), id); err != nil {
		slog.Error("admin: archive product", "err", err)
		rt.consoleRedirectError(w, r, "/admin/products", "not_found")
		return
	}
	rt.auditConsole(r, "product.deleted", "product", idString(id), nil)
	rt.consoleBack(w, r, "/admin/products", "deleted")
}

// handleAdminProductBulk applies one action to a set of products.
func (rt *router) handleAdminProductBulk(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/products", "invalid")
		return
	}
	ids := parseIDList(r.FormValue("ids"))
	action := strings.TrimSpace(r.FormValue("action"))
	if len(ids) == 0 || len(ids) > 200 {
		rt.consoleRedirectError(w, r, "/admin/products", "invalid")
		return
	}
	applied := 0
	for _, id := range ids {
		switch action {
		case "publish":
			if err := rt.st.SetProductPublished(r.Context(), id, true); err == nil {
				applied++
			}
		case "unpublish":
			if err := rt.st.SetProductPublished(r.Context(), id, false); err == nil {
				applied++
			}
		case "restock":
			if _, _, err := rt.st.ApplyStockChange(r.Context(), id, store.StockChange{
				Delta: intPtr(25), Reason: "bulk restock", Actor: rt.consoleActor(r),
			}); err == nil {
				applied++
			}
		case "delete":
			if err := rt.st.SoftDeleteProduct(r.Context(), id); err == nil {
				applied++
			}
		default:
			rt.consoleRedirectError(w, r, "/admin/products", "invalid")
			return
		}
	}
	rt.auditConsole(r, "product.bulk."+action, "product", "",
		map[string]any{"ids": ids, "applied": applied})
	rt.consoleBack(w, r, "/admin/products", "saved")
}

// productFormValuesFromForm snapshots a submitted form so a failed validation
// can re-render the form with the operator's values intact.
func productFormValuesFromForm(r *http.Request) map[string]string {
	if err := r.ParseForm(); err != nil {
		return map[string]string{}
	}
	out := map[string]string{}
	for key, values := range r.PostForm {
		if len(values) > 0 {
			out[key] = values[0]
		}
	}
	return out
}

// productInputFromForm validates the product form and maps it onto the
// repository input. The second result holds per-field error messages.
func (rt *router) productInputFromForm(r *http.Request, excludeID int64) (store.ProductInput, map[string]string) {
	errs := map[string]string{}
	name := strings.TrimSpace(r.FormValue("name"))
	sku := strings.ToUpper(strings.TrimSpace(r.FormValue("sku")))
	slug := strings.TrimSpace(r.FormValue("slug"))
	if slug == "" {
		slug = slugify(name)
	}
	if name == "" {
		errs["name"] = "A product name is required."
	} else if len([]rune(name)) > 160 {
		errs["name"] = "Keep the name under 160 characters."
	}
	if sku == "" {
		errs["sku"] = "A SKU is required."
	} else if len(sku) > 48 {
		errs["sku"] = "Keep the SKU under 48 characters."
	}
	if !slugPattern.MatchString(slug) {
		errs["slug"] = "The slug must use lowercase letters, digits and hyphens."
	}

	categoryID := int64(parseIntOrZero(r.FormValue("category_id")))
	if categoryID <= 0 {
		errs["category_id"] = "Choose a category."
	}

	price, priceErr := parseUnitsToCents(r.FormValue("price"))
	if priceErr != nil || price < 0 {
		errs["price"] = "Enter a price such as 1299.00."
	}
	var compareAt *int64
	if raw := strings.TrimSpace(r.FormValue("compare_at_price")); raw != "" {
		cents, err := parseUnitsToCents(raw)
		if err != nil {
			errs["compare_at_price"] = "Enter a compare-at price such as 1499.00."
		} else {
			compareAt = int64Ptr(cents)
		}
	}

	stock := parseIntOrZero(r.FormValue("stock"))
	if stock < 0 {
		errs["stock"] = "Stock cannot be negative."
	}
	threshold := parseIntOrZero(r.FormValue("low_stock_threshold"))
	if threshold < 0 {
		threshold = 0
	}
	rating := parseFloatOr(r.FormValue("rating"), 0)
	if rating < 0 || rating > 5 {
		errs["rating"] = "The rating must be between 0 and 5."
	}
	reviewCount := parseIntOrZero(r.FormValue("review_count"))
	if reviewCount < 0 {
		reviewCount = 0
	}

	currency := strings.ToUpper(strings.TrimSpace(r.FormValue("currency")))
	if currency == "" {
		currency = "USD"
	}

	specsJSON, specErr := specsFromForm(r)
	if specErr != "" {
		errs["specs_json"] = specErr
	}

	imageSpec := strings.TrimSpace(r.FormValue("image_spec"))
	if imageSpec != "" {
		if _, err := store.ParseImageSpec(imageSpec); err != nil {
			errs["image_spec"] = "The artwork spec is not valid JSON."
		}
	}
	if glyph := strings.TrimSpace(r.FormValue("glyph")); glyph != "" {
		if imageSpec == "" {
			imageSpec = fmt.Sprintf(`{"glyph":%q}`, glyph)
		}
	}

	return store.ProductInput{
		Slug:                slug,
		SKU:                 sku,
		Name:                name,
		Brand:               strings.TrimSpace(r.FormValue("brand")),
		CategoryID:          categoryID,
		Summary:             strings.TrimSpace(r.FormValue("summary")),
		DescriptionMD:       strings.TrimSpace(r.FormValue("description_md")),
		PriceCents:          price,
		CompareAtPriceCents: compareAt,
		Currency:            currency,
		Stock:               stock,
		LowStockThreshold:   threshold,
		Rating:              rating,
		ReviewCount:         reviewCount,
		IsFeatured:          r.FormValue("is_featured") == "1",
		IsPublished:         r.FormValue("is_published") == "1",
		ImageSpec:           imageSpec,
		SpecsJSON:           specsJSON,
	}, errs
}

// specsFromForm rebuilds the specs document from the repeater rows, falling
// back to the hidden JSON textarea when no rows were submitted.
func specsFromForm(r *http.Request) (string, string) {
	keys := r.PostForm["spec_key"]
	values := r.PostForm["spec_value"]
	if len(keys) == 0 && len(values) == 0 {
		raw := strings.TrimSpace(r.FormValue("specs_json"))
		if raw == "" {
			return "{}", ""
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(raw), &obj); err != nil {
			return "", "The specifications JSON could not be read."
		}
		return raw, ""
	}
	obj := map[string]any{}
	for i := range keys {
		k := strings.TrimSpace(keys[i])
		if k == "" {
			continue
		}
		v := ""
		if i < len(values) {
			v = values[i]
		}
		obj[k] = v
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return "", "The specifications could not be stored."
	}
	return string(data), ""
}

// showProductForm re-renders the product form with validation errors (422).
func (rt *router) showProductForm(w http.ResponseWriter, r *http.Request, id int64,
	values map[string]string, errs map[string]string) {
	if values == nil {
		values = map[string]string{}
	}
	if errs == nil {
		errs = map[string]string{}
	}
	if id > 0 {
		rt.handleAdminProductEditWithError(w, r, id, values, errs)
		return
	}
	base := rt.adminContext(r, "New product", "products",
		adminCrumb{Label: "Products", Href: "/admin/products"},
		adminCrumb{Label: "New product"})
	page := productFormPage{
		adminBase: base, Palettes: productPalettes, Glyphs: productGlyphs,
		Action: "/admin/products", Values: values, Errors: errs,
	}
	rt.fillProductForm(r, &page)
	rt.console.render(w, http.StatusUnprocessableEntity, "product_form", page)
}

// handleAdminProductEditWithError re-renders the edit form with errors.
func (rt *router) handleAdminProductEditWithError(w http.ResponseWriter, r *http.Request, id int64,
	values map[string]string, errs map[string]string) {
	product, err := rt.st.GetProductAny(r.Context(), id)
	if err != nil {
		rt.consoleRedirectError(w, r, "/admin/products", "not_found")
		return
	}
	base := rt.adminContext(r, product.Name, "products",
		adminCrumb{Label: "Products", Href: "/admin/products"},
		adminCrumb{Label: product.Name})
	page := productFormPage{
		adminBase: base, Product: product, ID: id, Palettes: productPalettes,
		Glyphs: productGlyphs, Action: "/admin/products/" + strconv.FormatInt(id, 10) + "/edit",
		Values: values, Errors: errs, ShowDelete: base.CanDelete,
	}
	rt.fillProductForm(r, &page)
	rt.console.render(w, http.StatusUnprocessableEntity, "product_form", page)
}

// handleAdminArtwork previews a generated product image for the form.
func (rt *router) handleAdminArtwork(w http.ResponseWriter, r *http.Request) {
	spec, _ := store.ParseImageSpec(strings.TrimSpace(r.URL.Query().Get("spec")))
	options := imgsvc.Options{Kind: imgsvc.KindProduct, Label: "Preview"}
	if spec != nil {
		options.Spec = *spec
	}
	doc, err := imgsvc.Render(options)
	if err != nil {
		slog.Warn("admin: artwork preview", "err", err)
		http.Error(w, "artwork could not be generated", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(doc)
}

// ---------------------------------------------------------------------------
// Categories
// ---------------------------------------------------------------------------

// handleAdminCategoryCreate stores a new category.
func (rt *router) handleAdminCategoryCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/categories", "invalid")
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		rt.consoleRedirectError(w, r, "/admin/categories", "invalid")
		return
	}
	slug := strings.TrimSpace(r.FormValue("slug"))
	if slug == "" {
		slug = slugify(name)
	}
	if !slugPattern.MatchString(slug) {
		rt.consoleRedirectError(w, r, "/admin/categories", "invalid")
		return
	}
	if taken, err := rt.st.CategorySlugTaken(r.Context(), slug, 0); err == nil && taken {
		rt.consoleRedirectError(w, r, "/admin/categories", "conflict")
		return
	}
	imageSpec := strings.TrimSpace(r.FormValue("image_spec"))
	if imageSpec != "" {
		if _, err := store.ParseImageSpec(imageSpec); err != nil {
			imageSpec = ""
		}
	}
	cat, err := rt.st.CreateCategory(r.Context(), store.CategoryInput{
		Slug: slug, Name: name,
		Description: strings.TrimSpace(r.FormValue("description")),
		Tagline:     strings.TrimSpace(r.FormValue("tagline")),
		SortOrder:   parseIntOrZero(r.FormValue("sort_order")),
		ImageSpec:   imageSpec,
	})
	if err != nil {
		slog.Error("admin: create category", "err", err)
		rt.consoleRedirectError(w, r, "/admin/categories", "invalid")
		return
	}
	rt.auditConsole(r, "category.created", "category", idString(cat.ID), map[string]any{"slug": cat.Slug})
	rt.consoleBack(w, r, "/admin/categories", "created")
}

// handleAdminCategoryUpdate saves one category (the inline row edits).
func (rt *router) handleAdminCategoryUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/categories", "not_found")
		return
	}
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/categories", "invalid")
		return
	}
	existing, err := rt.st.GetCategory(r.Context(), id)
	if err != nil {
		rt.consoleRedirectError(w, r, "/admin/categories", "not_found")
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = existing.Name
	}
	slug := strings.TrimSpace(r.FormValue("slug"))
	if slug == "" {
		slug = existing.Slug
	}
	imageSpec := strings.TrimSpace(r.FormValue("image_spec"))
	if imageSpec == "" {
		imageSpec = existing.ImageSpec
	}
	cat, err := rt.st.UpdateCategory(r.Context(), id, store.CategoryInput{
		Slug: slug, Name: name,
		Description: orEmpty(r.FormValue("description"), existing.Description),
		Tagline:     orEmpty(r.FormValue("tagline"), existing.Tagline),
		SortOrder:   parseIntDefault(r.FormValue("sort_order"), existing.SortOrder),
		ImageSpec:   imageSpec,
	})
	if err != nil {
		slog.Error("admin: update category", "err", err)
		rt.consoleRedirectError(w, r, "/admin/categories", "invalid")
		return
	}
	rt.auditConsole(r, "category.updated", "category", idString(cat.ID), nil)
	rt.consoleBack(w, r, "/admin/categories", "saved")
}

// handleAdminCategoryDelete removes an empty category.
func (rt *router) handleAdminCategoryDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/categories", "not_found")
		return
	}
	count, err := rt.st.CountProductsByCategory(r.Context(), id)
	if err == nil && count > 0 {
		rt.consoleRedirectError(w, r, "/admin/categories", "category_busy")
		return
	}
	if err := rt.st.DeleteCategory(r.Context(), id); err != nil {
		slog.Error("admin: delete category", "err", err)
		rt.consoleRedirectError(w, r, "/admin/categories", "invalid")
		return
	}
	rt.auditConsole(r, "category.deleted", "category", idString(id), nil)
	rt.consoleBack(w, r, "/admin/categories", "deleted")
}

// handleAdminCategoryMove swaps a category with its neighbour. The category
// list links here with ?move=<id>&dir=up|down, so reordering needs no JS.
func (rt *router) handleAdminCategoryMove(w http.ResponseWriter, r *http.Request, id int64, dir string) {
	cats, err := rt.st.ListCategories(r.Context())
	if err != nil {
		rt.consoleRedirectError(w, r, "/admin/categories", "not_found")
		return
	}
	index := -1
	for i := range cats {
		if cats[i].ID == id {
			index = i
			break
		}
	}
	target := index
	if dir == "up" {
		target = index - 1
	} else {
		target = index + 1
	}
	if index < 0 || target < 0 || target >= len(cats) {
		rt.consoleBack(w, r, "/admin/categories", "moved")
		return
	}
	a, b := cats[index], cats[target]
	if _, err := rt.st.UpdateCategory(r.Context(), a.ID, store.CategoryInput{
		Slug: a.Slug, Name: a.Name, Description: a.Description, Tagline: a.Tagline,
		SortOrder: b.SortOrder, ImageSpec: a.ImageSpec,
	}); err != nil {
		rt.consoleRedirectError(w, r, "/admin/categories", "invalid")
		return
	}
	if _, err := rt.st.UpdateCategory(r.Context(), b.ID, store.CategoryInput{
		Slug: b.Slug, Name: b.Name, Description: b.Description, Tagline: b.Tagline,
		SortOrder: a.SortOrder, ImageSpec: b.ImageSpec,
	}); err != nil {
		rt.consoleRedirectError(w, r, "/admin/categories", "invalid")
		return
	}
	rt.auditConsole(r, "category.reordered", "category", idString(id), map[string]any{"dir": dir})
	rt.consoleBack(w, r, "/admin/categories", "moved")
}

// ---------------------------------------------------------------------------
// Inventory
// ---------------------------------------------------------------------------

// handleAdminInventoryAdjust records one stock movement.
func (rt *router) handleAdminInventoryAdjust(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/inventory", "invalid")
		return
	}
	id := int64(parseIntOrZero(r.FormValue("product_id")))
	if id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/inventory", "invalid")
		return
	}
	reason := strings.TrimSpace(r.FormValue("reason"))
	if reason == "" {
		reason = "Manual adjustment"
	}
	change := store.StockChange{Reason: reason, Actor: rt.consoleActor(r)}
	if strings.EqualFold(r.FormValue("mode"), "absolute") {
		value := parseIntOrZero(r.FormValue("delta"))
		if value < 0 {
			rt.consoleRedirectError(w, r, "/admin/inventory", "negative")
			return
		}
		change.Absolute = intPtr(value)
	} else {
		delta := parseIntOrZero(r.FormValue("delta"))
		change.Delta = intPtr(delta)
	}
	mv, _, err := rt.st.ApplyStockChange(r.Context(), id, change)
	if err != nil {
		slog.Warn("admin: stock adjustment", "err", err)
		code := "invalid"
		switch {
		case errors.Is(err, store.ErrNotFound):
			code = "not_found"
		case strings.Contains(err.Error(), "below zero"):
			code = "negative"
		}
		rt.consoleRedirectError(w, r, "/admin/inventory", code)
		return
	}
	rt.auditConsole(r, "inventory.adjusted", "product", idString(id), map[string]any{
		"delta": mv.Delta, "after": mv.StockAfter, "reason": reason,
	})
	rt.consoleBack(w, r, "/admin/inventory", "stocked")
}

// ---------------------------------------------------------------------------
// Orders
// ---------------------------------------------------------------------------

// handleAdminOrderStatus applies a legal status transition.
func (rt *router) handleAdminOrderStatus(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/orders", "not_found")
		return
	}
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/orders", "invalid")
		return
	}
	target := strings.ToLower(strings.TrimSpace(r.FormValue("status")))
	order, err := rt.st.GetOrder(r.Context(), id)
	if err != nil {
		rt.consoleRedirectError(w, r, "/admin/orders", "not_found")
		return
	}
	if !transitionAllowed(order.Status, target) {
		rt.consoleRedirectError(w, r, "/admin/orders/"+strconv.FormatInt(id, 10), "transition")
		return
	}
	// A cancellation is not a plain status stamp: the reserved units go back to
	// stock and the return is written to the inventory ledger, exactly as the
	// administration JSON API does it. Cancelling from this form used to flip
	// the status alone, so the console and the API disagreed about the same
	// operation and the stock never came back.
	if target == store.OrderStatusCancelled {
		if err := rt.st.CancelOrder(r.Context(), id); err != nil {
			if errors.Is(err, store.ErrNotCancellable) {
				rt.consoleRedirectError(w, r, "/admin/orders/"+strconv.FormatInt(id, 10), "transition")
				return
			}
			slog.Error("admin: order cancel", "err", err)
			rt.consoleRedirectError(w, r, "/admin/orders/"+strconv.FormatInt(id, 10), "invalid")
			return
		}
	} else if err := rt.st.UpdateOrderStatus(r.Context(), id, target); err != nil {
		slog.Error("admin: order status", "err", err)
		rt.consoleRedirectError(w, r, "/admin/orders/"+strconv.FormatInt(id, 10), "invalid")
		return
	}
	rt.auditConsole(r, "order.status."+target, "order", idString(id), map[string]any{
		"from": order.Status, "to": target, "number": order.Number,
	})
	rt.consoleBack(w, r, "/admin/orders/"+strconv.FormatInt(id, 10), "status")
}

// handleAdminOrderNote appends an internal note.
func (rt *router) handleAdminOrderNote(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/orders", "not_found")
		return
	}
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/orders", "invalid")
		return
	}
	order, err := rt.st.GetOrder(r.Context(), id)
	if err != nil {
		rt.consoleRedirectError(w, r, "/admin/orders", "not_found")
		return
	}
	note := strings.TrimSpace(r.FormValue("note"))
	if note == "" {
		rt.consoleBack(w, r, "/admin/orders/"+strconv.FormatInt(id, 10), "invalid")
		return
	}
	if len([]rune(note)) > 2000 {
		note = string([]rune(note)[:2000])
	}
	line := fmt.Sprintf("%s — %s", rt.consoleActor(r), note)
	notes := strings.TrimSpace(order.Notes)
	if notes == "" {
		notes = line
	} else {
		notes = notes + "\n" + line
	}
	if err := rt.st.UpdateOrderNotes(r.Context(), id, notes); err != nil {
		slog.Error("admin: order note", "err", err)
		rt.consoleRedirectError(w, r, "/admin/orders/"+strconv.FormatInt(id, 10), "invalid")
		return
	}
	rt.auditConsole(r, "order.note", "order", idString(id), nil)
	rt.consoleBack(w, r, "/admin/orders/"+strconv.FormatInt(id, 10), "saved")
}

// ---------------------------------------------------------------------------
// Customers
// ---------------------------------------------------------------------------

// handleAdminCustomerCreate stores a new shopper account.
func (rt *router) handleAdminCustomerCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/customers", "invalid")
		return
	}
	in, errs := rt.customerInputFromForm(r, 0, true)
	if len(errs) > 0 {
		rt.console.render(w, http.StatusUnprocessableEntity, "customer_form", customerFormPage{
			adminBase: rt.adminContext(r, "New customer", "customers",
				adminCrumb{Label: "Customers", Href: "/admin/customers"},
				adminCrumb{Label: "New customer"}),
			Action: "/admin/customers",
			Values: productFormValuesFromForm(r), Errors: errs,
		})
		return
	}
	customer, err := rt.st.CreateCustomer(r.Context(), in)
	if err != nil {
		slog.Error("admin: create customer", "err", err)
		rt.consoleRedirectError(w, r, "/admin/customers", "conflict")
		return
	}
	rt.auditConsole(r, "customer.created", "customer", idString(customer.ID), nil)
	rt.consoleBack(w, r, "/admin/customers/"+strconv.FormatInt(customer.ID, 10), "created")
}

// handleAdminCustomerUpdate saves an existing shopper.
func (rt *router) handleAdminCustomerUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/customers", "not_found")
		return
	}
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/customers", "invalid")
		return
	}
	in, errs := rt.customerInputFromForm(r, id, false)
	if len(errs) > 0 {
		rt.console.render(w, http.StatusUnprocessableEntity, "customer_form", customerFormPage{
			adminBase: rt.adminContext(r, "Edit customer", "customers",
				adminCrumb{Label: "Customers", Href: "/admin/customers"},
				adminCrumb{Label: "Edit customer"}),
			ID: id, Action: "/admin/customers/" + strconv.FormatInt(id, 10) + "/edit",
			Values: productFormValuesFromForm(r), Errors: errs, CanLock: true,
		})
		return
	}
	if _, err := rt.st.UpdateCustomer(r.Context(), id, in); err != nil {
		slog.Error("admin: update customer", "err", err)
		rt.consoleRedirectError(w, r, "/admin/customers", "invalid")
		return
	}
	rt.auditConsole(r, "customer.updated", "customer", idString(id), nil)
	rt.consoleBack(w, r, "/admin/customers/"+strconv.FormatInt(id, 10), "saved")
}

// handleAdminCustomerLock locks or unlocks a storefront account.
func (rt *router) handleAdminCustomerLock(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/customers", "not_found")
		return
	}
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/customers", "invalid")
		return
	}
	locked := r.FormValue("locked") == "1" || strings.EqualFold(r.FormValue("locked"), "true")
	if _, err := rt.st.SetCustomerLocked(r.Context(), id, locked,
		"set from the administration console"); err != nil {
		slog.Error("admin: lock customer", "err", err)
		rt.consoleRedirectError(w, r, "/admin/customers", "not_found")
		return
	}
	rt.auditConsole(r, "customer."+map[bool]string{true: "locked", false: "unlocked"}[locked],
		"customer", idString(id), nil)
	code := "unlocked"
	if locked {
		code = "locked"
	}
	rt.consoleBack(w, r, "/admin/customers/"+strconv.FormatInt(id, 10), code)
}

// customerInputFromForm validates the customer form.
func (rt *router) customerInputFromForm(r *http.Request, excludeID int64, needPassword bool) (store.CustomerInput, map[string]string) {
	errs := map[string]string{}
	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	name := strings.TrimSpace(r.FormValue("name"))
	if !emailPattern.MatchString(email) {
		errs["email"] = "Enter a valid email address."
	} else if taken, err := rt.st.CustomerEmailTaken(r.Context(), email, excludeID); err == nil && taken {
		errs["email"] = "Another customer already uses this email."
	}
	if name == "" {
		errs["name"] = "A name is required."
	}
	password := r.FormValue("password")
	hash := ""
	if password != "" {
		if len(password) < auth.MinPasswordLength {
			errs["password"] = fmt.Sprintf("Use at least %d characters.", auth.MinPasswordLength)
		} else if hashed, err := store.HashPassword(password); err != nil {
			errs["password"] = "The password could not be stored."
		} else {
			hash = hashed
		}
	} else if needPassword {
		errs["password"] = fmt.Sprintf("Set a password of at least %d characters.", auth.MinPasswordLength)
	}
	return store.CustomerInput{
		Email:        email,
		Name:         name,
		PasswordHash: hash,
		Phone:        strings.TrimSpace(r.FormValue("phone")),
		AddressJSON:  addressFromForm(r),
	}, errs
}

// addressFromForm rebuilds the stored address document from the form fields.
func addressFromForm(r *http.Request) string {
	doc := map[string]any{
		"shipping": map[string]any{
			"line1":       strings.TrimSpace(r.FormValue("shipping_line1")),
			"city":        strings.TrimSpace(r.FormValue("shipping_city")),
			"region":      strings.TrimSpace(r.FormValue("shipping_region")),
			"postal_code": strings.TrimSpace(r.FormValue("shipping_postal_code")),
			"country":     strings.TrimSpace(r.FormValue("shipping_country")),
		},
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return "{}"
	}
	return string(data)
}

// ---------------------------------------------------------------------------
// Settings
// ---------------------------------------------------------------------------

// handleAdminSettingsSave persists the grouped settings form.
func (rt *router) handleAdminSettingsSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		rt.consoleRedirectError(w, r, "/admin/settings", "invalid")
		return
	}
	allowed := settingsSchema(map[string]string{})
	known := map[string]string{}
	for _, group := range allowed {
		for _, field := range group.Fields {
			known[field.Key] = field.Type
		}
	}
	values := map[string]string{}
	problems := map[string]string{}
	for key, valueType := range known {
		if !r.PostForm.Has(key) {
			continue
		}
		raw := strings.TrimSpace(r.PostForm.Get(key))
		switch valueType {
		case "bool":
			if raw == "1" {
				raw = "1"
			} else {
				raw = "0"
			}
		case "number":
			if _, err := strconv.ParseFloat(raw, 64); err != nil {
				problems[key] = "must be a number"
				continue
			}
		case "json":
			if raw != "" && !json.Valid([]byte(raw)) {
				problems[key] = "must be valid JSON"
				continue
			}
		case "text":
			if key == store.SettingCurrency {
				raw = strings.ToUpper(raw)
				if len(raw) != 3 {
					problems[key] = "must be a three-letter currency code"
					continue
				}
			}
			if key == store.SettingSupportEmail && raw != "" && !emailPattern.MatchString(raw) {
				problems[key] = "must be a valid email address"
				continue
			}
		}
		values[key] = raw
	}
	if len(problems) > 0 {
		parts := make([]string, 0, len(problems))
		for key, msg := range problems {
			parts = append(parts, key+" "+msg)
		}
		slog.Warn("admin: invalid settings", "problems", strings.Join(parts, "; "))
		rt.consoleRedirectError(w, r, "/admin/settings", "invalid")
		return
	}
	if err := rt.st.SetSettings(r.Context(), values); err != nil {
		slog.Error("admin: save settings", "err", err)
		rt.consoleRedirectError(w, r, "/admin/settings", "invalid")
		return
	}
	rt.auditConsole(r, "settings.updated", "settings", "", map[string]any{"keys": len(values)})
	rt.consoleBack(w, r, "/admin/settings", "saved")
}

// ---------------------------------------------------------------------------
// Small parsing helpers
// ---------------------------------------------------------------------------

var (
	slugPattern  = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	emailPattern = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
)

// slugify builds a URL slug from a product name.
func slugify(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	lastHyphen := true
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastHyphen = false
		case r == ' ' || r == '-' || r == '_' || r == '/':
			if !lastHyphen {
				b.WriteByte('-')
				lastHyphen = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

// parseUnitsToCents converts a decimal money string into cents.
func parseUnitsToCents(raw string) (int64, error) {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	if raw == "" {
		return 0, errors.New("empty amount")
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, err
	}
	return int64(value*100 + 0.5), nil
}

// parseIntOrZero parses an integer, returning 0 for anything else.
func parseIntOrZero(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0
	}
	return n
}

// parseFloatOr parses a float with a fallback.
func parseFloatOr(raw string, def float64) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return def
	}
	return v
}

// parseIDList splits a comma separated id list.
func parseIDList(raw string) []int64 {
	var out []int64
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if id, err := strconv.ParseInt(part, 10, 64); err == nil && id > 0 {
			out = append(out, id)
		}
	}
	return out
}

// orEmpty returns raw unless it is empty, in which case def is used.
func orEmpty(raw, def string) string {
	if strings.TrimSpace(raw) == "" {
		return def
	}
	return raw
}

// safeConsolePath keeps a redirect target inside the console.
func safeConsolePath(target, fallback string) string {
	if target == "" || !strings.HasPrefix(target, "/admin") || strings.HasPrefix(target, "//") {
		return fallback
	}
	if _, err := url.Parse(target); err != nil {
		return fallback
	}
	return target
}

// auditConsole records one administrative action.
func (rt *router) auditConsole(r *http.Request, action, entity, entityID string, detail any) {
	if err := rt.st.AddAudit(r.Context(), rt.consoleActor(r), action, entity, entityID, detail); err != nil {
		slog.Warn("admin: audit entry", "action", action, "err", err)
	}
}

// transitionAllowed reports whether a status change is legal, using the same
// map the console renders its controls from.
func transitionAllowed(from, to string) bool {
	for _, allowed := range adminapi.AllowedTransitions(from) {
		if allowed == to {
			return true
		}
	}
	return false
}

func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }

// idString renders an id for the audit log.
func idString(id int64) string { return strconv.FormatInt(id, 10) }
