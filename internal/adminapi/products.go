package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"nexus/internal/store"
)

// productView is the console representation of a product.
type productView struct {
	ID             int64           `json:"id"`
	Slug           string          `json:"slug"`
	SKU            string          `json:"sku"`
	Name           string          `json:"name"`
	Brand          string          `json:"brand"`
	CategoryID     int64           `json:"category_id"`
	Category       string          `json:"category"`
	CategoryName   string          `json:"category_name"`
	Summary        string          `json:"summary"`
	DescriptionMD  string          `json:"description_md"`
	PriceCents     int64           `json:"price_cents"`
	Price          string          `json:"price"`
	CompareAtCents *int64          `json:"compare_at_price_cents"`
	Currency       string          `json:"currency"`
	Stock          int             `json:"stock"`
	StockState     string          `json:"stock_state"`
	LowStockAt     int             `json:"low_stock_threshold"`
	Rating         float64         `json:"rating"`
	ReviewCount    int             `json:"review_count"`
	IsFeatured     bool            `json:"is_featured"`
	IsPublished    bool            `json:"is_published"`
	IsDeleted      bool            `json:"is_deleted"`
	DiscountPct    int             `json:"discount_pct"`
	Specs          map[string]any  `json:"specs"`
	ImageSpec      json.RawMessage `json:"image_spec"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	DeletedAt      *time.Time      `json:"deleted_at,omitempty"`
}

// stockState classifies inventory for the console badges.
func stockState(stock, threshold int) string {
	switch {
	case stock <= 0:
		return "out_of_stock"
	case stock <= threshold:
		return "low_stock"
	default:
		return "in_stock"
	}
}

func (a *API) productView(ctx context.Context, p *store.Product) (*productView, error) {
	specs, err := decodeSpecs(p.SpecsJSON)
	if err != nil {
		return nil, err
	}
	v := &productView{
		ID: p.ID, Slug: p.Slug, SKU: p.SKU, Name: p.Name, Brand: p.Brand,
		CategoryID: p.CategoryID, Category: p.CategorySlug, CategoryName: p.CategoryName,
		Summary: p.Summary, DescriptionMD: p.DescriptionMD,
		PriceCents: p.PriceCents, Price: formatCents(p.PriceCents, p.Currency),
		CompareAtCents: p.CompareAtPriceCents, Currency: p.Currency,
		Stock: p.Stock, StockState: stockState(p.Stock, p.LowStockThreshold),
		LowStockAt: p.LowStockThreshold, Rating: p.Rating, ReviewCount: p.ReviewCount,
		IsFeatured: p.IsFeatured, IsPublished: p.IsPublished,
		IsDeleted: p.DeletedAt != nil, Specs: specs,
		ImageSpec: json.RawMessage(orEmpty(p.ImageSpec)),
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, DeletedAt: p.DeletedAt,
	}
	if p.CompareAtPriceCents != nil && *p.CompareAtPriceCents > p.PriceCents && p.PriceCents > 0 {
		v.DiscountPct = int((*p.CompareAtPriceCents - p.PriceCents) * 100 / *p.CompareAtPriceCents)
	}
	return v, nil
}

func (a *API) productViews(ctx context.Context, products []store.Product) ([]productView, error) {
	out := make([]productView, 0, len(products))
	for i := range products {
		v, err := a.productView(ctx, &products[i])
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, nil
}

// decodeSpecs turns the stored specs document into a map for the console.
func decodeSpecs(raw string) (map[string]any, error) {
	out := map[string]any{}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return out, nil
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		// Unparseable legacy data must not break the list view.
		return map[string]any{}, nil
	}
	return out, nil
}

func orEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}

// productRequest is the (partial) write payload for a product. Every field is
// a pointer so PATCH can tell "leave it alone" from "set it to zero".
type productRequest struct {
	Name                *string         `json:"name"`
	Slug                *string         `json:"slug"`
	SKU                 *string         `json:"sku"`
	Brand               *string         `json:"brand"`
	CategoryID          *int64          `json:"category_id"`
	CategorySlug        *string         `json:"category_slug"`
	Summary             *string         `json:"summary"`
	DescriptionMD       *string         `json:"description_md"`
	PriceCents          *int64          `json:"price_cents"`
	CompareAtPriceCents *int64          `json:"compare_at_price_cents"`
	ClearCompareAt      *bool           `json:"clear_compare_at_price"`
	Currency            *string         `json:"currency"`
	Stock               *int            `json:"stock"`
	LowStockThreshold   *int            `json:"low_stock_threshold"`
	Rating              *float64        `json:"rating"`
	ReviewCount         *int            `json:"review_count"`
	IsFeatured          *bool           `json:"is_featured"`
	IsPublished         *bool           `json:"is_published"`
	Specs               json.RawMessage `json:"specs"`
	ImageSpec           *string         `json:"image_spec"`
}

// ListProducts GET /admin/api/products
func (a *API) ListProducts(w http.ResponseWriter, r *http.Request) {
	q := store.ProductQuery{
		IncludeUnpub:   true,
		IncludeDeleted: false,
		Page:           queryInt(r, "page", 1),
		PageSize:       queryInt(r, "per_page", 20),
		Sort:           strings.TrimSpace(r.URL.Query().Get("sort")),
	}
	if q.Sort == "" {
		q.Sort = "newest"
	}
	filters := map[string]any{}

	if s := strings.TrimSpace(r.URL.Query().Get("q")); s != "" {
		q.Search = s
		filters["q"] = s
	}
	if cat := strings.TrimSpace(r.URL.Query().Get("category")); cat != "" {
		if id, err := parseIntStrict(cat); err == nil {
			q.CategoryID = id
			filters["category_id"] = id
		} else {
			c, err := a.st.GetCategoryBySlug(r.Context(), cat)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "Unknown category filter.")
				return
			}
			q.CategoryID = c.ID
			filters["category"] = c.Slug
		}
	}
	if b := strings.TrimSpace(r.URL.Query().Get("brand")); b != "" {
		q.Brand = b
		filters["brand"] = b
	}
	if pub, ok := queryBool(r, "published"); ok {
		q.Published = &pub
		filters["published"] = pub
	}
	if del, ok := queryBool(r, "deleted"); ok {
		q.IncludeDeleted = del
		filters["deleted"] = del
	}
	if st := strings.TrimSpace(r.URL.Query().Get("stock")); st != "" {
		switch st {
		case "in", "low", "out":
			q.StockState = st
			filters["stock"] = st
		default:
			writeError(w, http.StatusBadRequest, "bad_request",
				"stock must be one of in, low or out.")
			return
		}
	}
	if feat, ok := queryBool(r, "featured"); ok {
		q.Featured = feat
		filters["featured"] = feat
	}
	if min := queryInt64Ptr(r, "min_price"); min != nil {
		q.MinPriceCents = min
		filters["min_price"] = *min
	}
	if max := queryInt64Ptr(r, "max_price"); max != nil {
		q.MaxPriceCents = max
		filters["max_price"] = *max
	}
	if q.Search != "" && len(q.Search) > 120 {
		writeError(w, http.StatusBadRequest, "bad_request", "The search term is too long.")
		return
	}

	page, err := a.st.ListProducts(r.Context(), q)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	views, err := a.productViews(r.Context(), page.Products)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if views == nil {
		views = []productView{}
	}
	writePage(w, http.StatusOK, views, page.Total, page.Page, page.PageSize, filters)
}

// GetProduct GET /admin/api/products/{id}
func (a *API) GetProduct(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	p, err := a.st.GetProductAny(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	view, err := a.productView(r.Context(), p)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	movements, err := a.st.ListStockMovements(r.Context(), id, 10)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	writeData(w, http.StatusOK, map[string]any{
		"product":             view,
		"recent_movements":    movementViews(movements),
		"allowed_transitions": []string{},
	})
}

// CreateProduct POST /admin/api/products
func (a *API) CreateProduct(w http.ResponseWriter, r *http.Request) {
	var req productRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if req.Name == nil || strings.TrimSpace(*req.Name) == "" {
		writeValidation(w, "product", ValidationErrors{{Field: "name", Message: "is required"}})
		return
	}

	merged, errs := a.mergeProduct(r, req, nil)
	if errs != nil {
		writeValidation(w, "product", errs)
		return
	}

	// The stock level is applied through the inventory ledger right after the
	// row exists, so the product is created with an empty shelf.
	desiredStock := merged.Stock
	merged.Stock = 0

	// Defaults for a brand new product.
	if merged.Currency == "" {
		merged.Currency = "USD"
	}
	if merged.LowStockThreshold == 0 {
		merged.LowStockThreshold = 5
	}
	if merged.IsPublished == nil {
		published := true
		merged.IsPublished = &published
	}
	if strings.TrimSpace(merged.SpecsJSON) == "" {
		merged.SpecsJSON = "{}"
	}

	cat, err := a.st.GetCategory(r.Context(), merged.CategoryID)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if strings.TrimSpace(merged.ImageSpec) == "" {
		merged.ImageSpec = deriveImageSpec(cat, merged.Name)
	}

	created, err := a.st.CreateProduct(r.Context(), inputOf(merged))
	if err != nil {
		writeStoreError(w, r, a.conflictAsFieldError(err))
		return
	}

	// A stocked product gets its first ledger row, so the history starts
	// complete. The product is created with zero stock and the level is then
	// applied through the ledger, which keeps the movement and the stock
	// column in agreement by construction.
	if desiredStock > 0 {
		mv, _, merr := a.st.ApplyStockChange(r.Context(), created.ID, store.StockChange{
			Absolute: ptr(desiredStock),
			Reason:   "initial stock on product creation",
			Actor:    actor(r),
		})
		if merr != nil {
			writeStoreError(w, r, merr)
			return
		}
		a.audit(r, "product.stock.initial", "product", idString(created.ID), map[string]any{
			"delta": mv.Delta, "stock_after": mv.StockAfter, "reason": mv.Reason,
		})
	}

	// Re-read after the ledger entry so the response carries the real stock.
	created, err = a.st.GetProductAny(r.Context(), created.ID)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	view, err := a.productView(r.Context(), created)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	a.audit(r, "product.created", "product", idString(created.ID), map[string]any{
		"slug": created.Slug, "sku": created.SKU, "name": created.Name,
		"price_cents": created.PriceCents, "stock": created.Stock,
	})
	writeData(w, http.StatusCreated, view)
}

// productPatch is the mutable shape shared by create and update.
type productPatch struct {
	Slug, SKU, Name, Brand string
	CategoryID             int64
	Summary, DescriptionMD string
	PriceCents             int64
	CompareAtPriceCents    *int64
	Currency               string
	Stock                  int
	LowStockThreshold      int
	Rating                 float64
	ReviewCount            int
	IsFeatured             bool
	IsPublished            *bool
	ImageSpec, SpecsJSON   string
	ClearCompareAt         bool
}

// mergeProduct applies a request onto the current product (nil for create)
// and validates the result. It returns the merged fields plus validation
// errors, and performs the slug/SKU uniqueness probes.
func (a *API) mergeProduct(r *http.Request, req productRequest, cur *store.Product) (productPatch, ValidationErrors) {
	var v validator
	p := productPatch{}

	if cur != nil {
		p.Slug, p.SKU, p.Name, p.Brand = cur.Slug, cur.SKU, cur.Name, cur.Brand
		p.CategoryID, p.Summary, p.DescriptionMD = cur.CategoryID, cur.Summary, cur.DescriptionMD
		p.PriceCents, p.CompareAtPriceCents, p.Currency = cur.PriceCents, cur.CompareAtPriceCents, cur.Currency
		p.Stock, p.LowStockThreshold = cur.Stock, cur.LowStockThreshold
		p.Rating, p.ReviewCount = cur.Rating, cur.ReviewCount
		featured, published := cur.IsFeatured, cur.IsPublished
		p.IsFeatured, p.IsPublished = featured, &published
		p.ImageSpec, p.SpecsJSON = cur.ImageSpec, cur.SpecsJSON
	}

	// -- text fields -------------------------------------------------------
	if req.Name != nil {
		p.Name = validateText(&v, "name", *req.Name, true, maxNameLen)
	} else if cur == nil {
		v.Add("name", "is required")
	}
	if req.Brand != nil {
		p.Brand = validateText(&v, "brand", *req.Brand, true, maxBrandLen)
	} else if cur == nil {
		v.Add("brand", "is required")
	}
	if req.Summary != nil {
		p.Summary = validateText(&v, "summary", *req.Summary, false, maxSummaryLen)
	}
	if req.DescriptionMD != nil {
		p.DescriptionMD = validateText(&v, "description_md", *req.DescriptionMD, false, maxDescriptionLen)
	}
	if req.Currency != nil {
		p.Currency = validateCurrency(&v, "currency", *req.Currency)
	}

	// -- category ----------------------------------------------------------
	switch {
	case req.CategoryID != nil:
		p.CategoryID = *req.CategoryID
	case req.CategorySlug != nil && strings.TrimSpace(*req.CategorySlug) != "":
		c, err := a.st.GetCategoryBySlug(r.Context(), strings.TrimSpace(*req.CategorySlug))
		if err != nil {
			v.Add("category_slug", "unknown category")
		} else {
			p.CategoryID = c.ID
		}
	case cur != nil:
		p.CategoryID = cur.CategoryID
	default:
		v.Add("category_id", "is required")
	}
	if p.CategoryID > 0 && len(v.errs) == 0 {
		if _, err := a.st.GetCategory(r.Context(), p.CategoryID); err != nil {
			v.Add("category_id", "unknown category")
		}
	}

	// -- identifiers -------------------------------------------------------
	suppliedSlug := ""
	if req.Slug != nil {
		suppliedSlug = validateSlug(&v, "slug", *req.Slug, false)
	}
	if suppliedSlug != "" {
		p.Slug = suppliedSlug
	} else if cur == nil || p.Slug == "" {
		base := Slugify(p.Name)
		if base == "" {
			v.Add("slug", "could not be derived from the name; supply one explicitly")
		} else {
			uniq, err := uniqueSlug(base, func(s string) (bool, error) {
				return a.st.ProductSlugTaken(r.Context(), s, idOf(cur))
			})
			v.AddIf("slug", err)
			p.Slug = uniq
		}
	}
	if p.Slug != "" {
		taken, err := a.st.ProductSlugTaken(r.Context(), p.Slug, idOf(cur))
		if err != nil {
			v.AddIf("slug", err)
		} else if taken {
			v.Add("slug", "is already used by another product")
		}
	}

	suppliedSKU := ""
	if req.SKU != nil {
		suppliedSKU = validateSKU(&v, "sku", *req.SKU, false)
	}
	if suppliedSKU != "" {
		p.SKU = suppliedSKU
	} else if cur == nil || p.SKU == "" {
		gen, err := uniqueSKU(GenerateSKU(p.Brand, p.Name), func(s string) (bool, error) {
			return a.st.SKUTaken(r.Context(), s, idOf(cur))
		})
		v.AddIf("sku", err)
		p.SKU = gen
	}
	if p.SKU != "" {
		taken, err := a.st.SKUTaken(r.Context(), p.SKU, idOf(cur))
		if err != nil {
			v.AddIf("sku", err)
		} else if taken {
			v.Add("sku", "is already used by another product")
		}
	}

	// -- numbers -----------------------------------------------------------
	if req.PriceCents != nil {
		p.PriceCents = *req.PriceCents
	}
	validatePriceCents(&v, "price_cents", p.PriceCents)
	if req.CompareAtPriceCents != nil {
		p.CompareAtPriceCents = req.CompareAtPriceCents
	}
	if req.ClearCompareAt != nil && *req.ClearCompareAt {
		p.CompareAtPriceCents, p.ClearCompareAt = nil, true
	}
	if p.CompareAtPriceCents != nil {
		validatePriceCents(&v, "compare_at_price_cents", *p.CompareAtPriceCents)
		if *p.CompareAtPriceCents < p.PriceCents {
			v.Add("compare_at_price_cents", "must be greater than or equal to the price")
		}
	}
	if req.Stock != nil {
		p.Stock = *req.Stock
	}
	validateInt(&v, "stock", p.Stock, 0, 1_000_000)
	if req.LowStockThreshold != nil {
		p.LowStockThreshold = *req.LowStockThreshold
	}
	validateInt(&v, "low_stock_threshold", p.LowStockThreshold, 0, 100_000)
	if req.Rating != nil {
		p.Rating = *req.Rating
	}
	if p.Rating < 0 || p.Rating > 5 {
		v.Add("rating", "must be between 0 and 5")
	}
	if req.ReviewCount != nil {
		p.ReviewCount = *req.ReviewCount
	}
	validateInt(&v, "review_count", p.ReviewCount, 0, 10_000_000)

	if req.IsFeatured != nil {
		p.IsFeatured = *req.IsFeatured
	}
	if req.IsPublished != nil {
		p.IsPublished = req.IsPublished
	}

	// -- documents ---------------------------------------------------------
	if len(req.Specs) > 0 {
		p.SpecsJSON, _ = validateSpecsJSON(&v, string(req.Specs))
	}
	if req.ImageSpec != nil {
		p.ImageSpec = validateImageSpecJSON(&v, "image_spec", *req.ImageSpec)
	}

	if err := v.check(); err != nil {
		return p, err
	}
	return p, nil
}

// conflictAsFieldError converts a uniqueness failure from the database into a
// field-level 400 so the console can highlight the offending input.
func (a *API) conflictAsFieldError(err error) error {
	if !errors.Is(err, store.ErrConflict) {
		return err
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "sku"):
		return ValidationErrors{{Field: "sku", Message: "is already used by another product"}}
	case strings.Contains(msg, "slug"):
		return ValidationErrors{{Field: "slug", Message: "is already used by another product"}}
	case strings.Contains(msg, "email"):
		return ValidationErrors{{Field: "email", Message: "is already registered"}}
	case strings.Contains(msg, "category"):
		return ValidationErrors{{Field: "category_id", Message: "unknown category"}}
	case strings.Contains(msg, "compare_at"):
		return ValidationErrors{{Field: "compare_at_price_cents", Message: "must be greater than or equal to the price"}}
	default:
		return err
	}
}

// UpdateProduct PATCH /admin/api/products/{id}
func (a *API) UpdateProduct(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	current, err := a.st.GetProductAny(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if current.DeletedAt != nil {
		writeJSON(w, http.StatusConflict, errorEnvelope{Error: errorBody{
			Code: "product_deleted", Resource: "product", ID: idString(id),
			Message: "Restore the product before editing it.",
		}})
		return
	}
	var req productRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	patch, errs := a.mergeProduct(r, req, current)
	if errs != nil {
		writeValidation(w, "product", errs)
		return
	}

	// Stock never changes through this endpoint: it goes through the
	// inventory ledger so the movement history stays complete.
	stockChanged := patch.Stock != current.Stock
	stockTarget := patch.Stock
	patch.Stock = current.Stock

	published := current.IsPublished
	if patch.IsPublished != nil {
		published = *patch.IsPublished
	}
	compareAt := patch.CompareAtPriceCents

	updated, err := a.st.UpdateProduct(r.Context(), id, store.ProductInput{
		Slug: patch.Slug, SKU: patch.SKU, Name: patch.Name, Brand: patch.Brand,
		CategoryID: patch.CategoryID, Summary: patch.Summary, DescriptionMD: patch.DescriptionMD,
		PriceCents: patch.PriceCents, CompareAtPriceCents: compareAt, Currency: patch.Currency,
		Stock: current.Stock, LowStockThreshold: patch.LowStockThreshold,
		Rating: patch.Rating, ReviewCount: patch.ReviewCount,
		IsFeatured: patch.IsFeatured, IsPublished: published,
		ImageSpec: patch.ImageSpec, SpecsJSON: patch.SpecsJSON,
	})
	if err != nil {
		writeStoreError(w, r, a.conflictAsFieldError(err))
		return
	}

	if stockChanged {
		mv, _, merr := a.st.ApplyStockChange(r.Context(), id, store.StockChange{
			Absolute: ptr(stockTarget), Reason: "stock set from the product editor", Actor: actor(r),
		})
		if merr != nil {
			writeStoreError(w, r, merr)
			return
		}
		a.audit(r, "product.stock.adjusted", "product", idString(id), map[string]any{
			"delta": mv.Delta, "stock_before": mv.StockBefore, "stock_after": mv.StockAfter,
			"reason": mv.Reason,
		})
	}

	view, err := a.productView(r.Context(), updated)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	a.audit(r, "product.updated", "product", idString(id), map[string]any{
		"fields": changedFields(req, current, view),
	})
	writeData(w, http.StatusOK, view)
}

// changedFields lists the request fields that differ from the stored product.
func changedFields(req productRequest, before *store.Product, after *productView) []string {
	var out []string
	add := func(name string, changed bool) {
		if changed {
			out = append(out, name)
		}
	}
	add("name", req.Name != nil && *req.Name != before.Name)
	add("brand", req.Brand != nil && *req.Brand != before.Brand)
	add("slug", req.Slug != nil && *req.Slug != before.Slug)
	add("sku", req.SKU != nil && *req.SKU != before.SKU)
	add("category_id", req.CategoryID != nil && *req.CategoryID != before.CategoryID)
	add("price_cents", req.PriceCents != nil && *req.PriceCents != before.PriceCents)
	add("stock", req.Stock != nil && *req.Stock != before.Stock)
	add("is_published", req.IsPublished != nil && *req.IsPublished != before.IsPublished)
	add("is_featured", req.IsFeatured != nil && *req.IsFeatured != before.IsFeatured)
	add("specs", len(req.Specs) > 0)
	if len(out) == 0 {
		out = append(out, "none")
	}
	return out
}

// DeleteProduct DELETE /admin/api/products/{id} (soft delete)
func (a *API) DeleteProduct(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	before, err := a.st.GetProductAny(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if err := a.st.SoftDeleteProduct(r.Context(), id); err != nil {
		writeStoreError(w, r, err)
		return
	}
	a.audit(r, "product.deleted", "product", idString(id), map[string]any{
		"slug": before.Slug, "sku": before.SKU, "name": before.Name,
	})
	writeData(w, http.StatusOK, map[string]any{
		"id": id, "deleted": true, "message": "Product moved to the trash.",
	})
}

// RestoreProduct POST /admin/api/products/{id}/restore
func (a *API) RestoreProduct(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	before, err := a.st.GetProductAny(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if before.DeletedAt == nil {
		writeJSON(w, http.StatusConflict, errorEnvelope{Error: errorBody{
			Code: "product_not_deleted", Resource: "product", ID: idString(id),
			Message: "That product is not in the trash.",
		}})
		return
	}
	if err := a.st.RestoreProduct(r.Context(), id); err != nil {
		writeStoreError(w, r, err)
		return
	}
	after, err := a.st.GetProductAny(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	view, err := a.productView(r.Context(), after)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	a.audit(r, "product.restored", "product", idString(id), map[string]any{
		"slug": before.Slug, "sku": before.SKU,
	})
	writeData(w, http.StatusOK, view)
}

// bulkRequest is the payload of the bulk endpoint.
type bulkRequest struct {
	IDs          []int64 `json:"ids"`
	Action       string  `json:"action"`
	CategoryID   *int64  `json:"category_id"`
	CategorySlug *string `json:"category_slug"`
	Delta        *int    `json:"delta"`
	Absolute     *int    `json:"absolute"`
	Reason       string  `json:"reason"`
	Featured     *bool   `json:"is_featured"`
}

// BulkProducts POST /admin/api/products/bulk
//
// Supported actions: publish, unpublish, feature, unfeature, move, stock,
// delete, restore. Every id is applied independently: one failure never rolls
// back the others, and the response reports both outcomes.
func (a *API) BulkProducts(w http.ResponseWriter, r *http.Request) {
	var req bulkRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	var v validator
	ids := make([]int64, 0, len(req.IDs))
	seen := map[int64]bool{}
	for _, id := range req.IDs {
		if id <= 0 {
			v.Add("ids", "must contain positive product ids")
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		v.Add("ids", "must list at least one product")
	}
	if len(ids) > 200 {
		v.Add("ids", "must list at most 200 products per request")
	}
	switch req.Action {
	case "publish", "unpublish", "feature", "unfeature", "move", "stock", "delete", "restore":
	default:
		v.Add("action", "must be one of publish, unpublish, feature, unfeature, move, stock, delete, restore")
	}
	switch {
	case req.Action == "move" && req.CategoryID == nil && strings.TrimSpace(deref(req.CategorySlug)) == "":
		v.Add("category_id", "is required for the move action")
	case req.Action == "stock" && req.Delta == nil && req.Absolute == nil:
		v.Add("delta", "is required for the stock action (or send absolute)")
	case req.Action == "stock":
		reason := validateReason(&v, "reason", req.Reason)
		if reason != "" {
			req.Reason = reason
		}
		if req.Delta != nil && req.Absolute != nil {
			v.Add("delta", "send either delta or absolute, not both")
		}
		if req.Delta != nil {
			validateInt(&v, "delta", *req.Delta, -100000, 100000)
		}
	}
	if err := v.check(); err != nil {
		writeValidation(w, "products.bulk", err)
		return
	}

	var targetCategory int64
	if req.Action == "move" {
		if req.CategoryID != nil {
			targetCategory = *req.CategoryID
		} else {
			c, err := a.st.GetCategoryBySlug(r.Context(), strings.TrimSpace(*req.CategorySlug))
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "Unknown category.")
				return
			}
			targetCategory = c.ID
		}
		if _, err := a.st.GetCategory(r.Context(), targetCategory); err != nil {
			writeValidation(w, "products.bulk", ValidationErrors{
				{Field: "category_id", Message: "unknown category"}})
			return
		}
	}

	type failure struct {
		ID      int64  `json:"id"`
		Message string `json:"message"`
	}
	var failures []failure
	updated := 0

	for _, id := range ids {
		if _, err := a.st.GetProductAny(r.Context(), id); err != nil {
			failures = append(failures, failure{id, "product not found"})
			continue
		}
		if err := a.applyBulkAction(r, id, req, targetCategory); err != nil {
			failures = append(failures, failure{id, err.Error()})
			continue
		}
		updated++
	}

	a.audit(r, "product.bulk."+req.Action, "product", "", map[string]any{
		"requested": len(ids), "updated": updated, "failed": len(failures), "action": req.Action,
	})
	status := http.StatusOK
	if updated == 0 {
		status = http.StatusMultiStatus
	}
	writeJSON(w, status, map[string]any{
		"data": map[string]any{
			"action":  req.Action,
			"updated": updated,
			"failed":  len(failures),
			"errors":  failures,
		},
	})
}

func (a *API) applyBulkAction(r *http.Request, id int64, req bulkRequest, categoryID int64) error {
	switch req.Action {
	case "publish":
		return a.st.SetProductPublished(r.Context(), id, true)
	case "unpublish":
		return a.st.SetProductPublished(r.Context(), id, false)
	case "feature":
		return a.st.SetProductFeatured(r.Context(), id, true)
	case "unfeature":
		return a.st.SetProductFeatured(r.Context(), id, false)
	case "move":
		return a.st.SetProductCategory(r.Context(), id, categoryID)
	case "delete":
		return a.st.SoftDeleteProduct(r.Context(), id)
	case "restore":
		return a.st.RestoreProduct(r.Context(), id)
	case "stock":
		change := store.StockChange{Reason: req.Reason, Actor: actor(r)}
		if req.Delta != nil {
			change.Delta = req.Delta
		} else {
			change.Absolute = req.Absolute
		}
		_, _, err := a.st.ApplyStockChange(r.Context(), id, change)
		return err
	}
	return errors.New("unsupported action")
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func idOf(p *store.Product) int64 {
	if p == nil {
		return 0
	}
	return p.ID
}

// inputOf converts a merged patch back into the store input shape.
func inputOf(p productPatch) store.ProductInput {
	published := true
	if p.IsPublished != nil {
		published = *p.IsPublished
	}
	return store.ProductInput{
		Slug: p.Slug, SKU: p.SKU, Name: p.Name, Brand: p.Brand, CategoryID: p.CategoryID,
		Summary: p.Summary, DescriptionMD: p.DescriptionMD, PriceCents: p.PriceCents,
		CompareAtPriceCents: p.CompareAtPriceCents, Currency: p.Currency,
		Stock: p.Stock, LowStockThreshold: p.LowStockThreshold, Rating: p.Rating,
		ReviewCount: p.ReviewCount, IsFeatured: p.IsFeatured, IsPublished: published,
		ImageSpec: p.ImageSpec, SpecsJSON: p.SpecsJSON,
	}
}
