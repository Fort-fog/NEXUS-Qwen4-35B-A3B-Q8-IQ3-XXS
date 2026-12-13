package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Categories
// ---------------------------------------------------------------------------

const categoryCols = `id, slug, name, description, tagline, sort_order, image_spec, created_at, updated_at`

func scanCategory(scan func(dest ...any) error) (*Category, error) {
	var c Category
	var createdAt, updatedAt string
	if err := scan(&c.ID, &c.Slug, &c.Name, &c.Description, &c.Tagline,
		&c.SortOrder, &c.ImageSpec, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	c.CreatedAt, _ = parseTS(createdAt)
	c.UpdatedAt, _ = parseTS(updatedAt)
	return &c, nil
}

// ListCategories returns all categories ordered for storefront display.
func (s *Store) ListCategories(ctx context.Context) ([]Category, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+categoryCols+` FROM categories ORDER BY sort_order ASC, name ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list categories: %w", err)
	}
	defer rows.Close()
	var out []Category
	for rows.Next() {
		c, err := scanCategory(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("store: list categories: %w", err)
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// GetCategory fetches one category by id.
func (s *Store) GetCategory(ctx context.Context, id int64) (*Category, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+categoryCols+` FROM categories WHERE id = ?`, id)
	c, err := scanCategory(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: category %d", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get category: %w", err)
	}
	return c, nil
}

// GetCategoryBySlug fetches one category by its unique slug.
func (s *Store) GetCategoryBySlug(ctx context.Context, slug string) (*Category, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+categoryCols+` FROM categories WHERE slug = ?`, slug)
	c, err := scanCategory(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: category %q", ErrNotFound, slug)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get category by slug: %w", err)
	}
	return c, nil
}

// CreateCategory inserts a new category.
func (s *Store) CreateCategory(ctx context.Context, in CategoryInput) (*Category, error) {
	if strings.TrimSpace(in.Slug) == "" || strings.TrimSpace(in.Name) == "" {
		return nil, errors.New("store: category slug and name are required")
	}
	if err := ValidateImageSpec(in.ImageSpec); err != nil {
		return nil, fmt.Errorf("store: category %q: %w", in.Slug, err)
	}
	now := tsUTC(time.Now())
	if in.ImageSpec == "" {
		in.ImageSpec = "{}"
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO categories (slug, name, description, tagline, sort_order, image_spec, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		in.Slug, in.Name, in.Description, in.Tagline, in.SortOrder, in.ImageSpec, now, now)
	if err != nil {
		return nil, wrapConstraintError("create category", err)
	}
	id, _ := res.LastInsertId()
	return s.GetCategory(ctx, id)
}

// UpdateCategory modifies an existing category.
func (s *Store) UpdateCategory(ctx context.Context, id int64, in CategoryInput) (*Category, error) {
	if strings.TrimSpace(in.Slug) == "" || strings.TrimSpace(in.Name) == "" {
		return nil, errors.New("store: category slug and name are required")
	}
	if err := ValidateImageSpec(in.ImageSpec); err != nil {
		return nil, fmt.Errorf("store: category %d: %w", id, err)
	}
	if in.ImageSpec == "" {
		in.ImageSpec = "{}"
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE categories SET slug=?, name=?, description=?, tagline=?, sort_order=?, image_spec=?, updated_at=?
		 WHERE id = ?`,
		in.Slug, in.Name, in.Description, in.Tagline, in.SortOrder, in.ImageSpec, tsUTC(time.Now()), id)
	if err != nil {
		return nil, wrapConstraintError("update category", err)
	}
	return s.GetCategory(ctx, id)
}

// DeleteCategory removes a category; fails while products still reference it
// (foreign key RESTRICT).
func (s *Store) DeleteCategory(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM categories WHERE id = ?`, id)
	if err != nil {
		return wrapConstraintError("delete category", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Products
// ---------------------------------------------------------------------------

const productSelect = `SELECT p.id, p.slug, p.sku, p.name, p.brand, p.category_id,
	c.slug, c.name, p.summary, p.description_md, p.price_cents, p.compare_at_price_cents,
	p.currency, p.stock, p.low_stock_threshold, p.rating, p.review_count,
	p.is_featured, p.is_published, p.image_spec, p.specs_json,
	p.created_at, p.updated_at, p.deleted_at
	FROM products p JOIN categories c ON c.id = p.category_id`

func scanProduct(scan func(dest ...any) error) (*Product, error) {
	var (
		p                                                Product
		compareAt, deletedAt                             sql.NullString
		featured, published                              int
		createdAt, updatedAt, categorySlug, categoryName string
	)
	err := scan(&p.ID, &p.Slug, &p.SKU, &p.Name, &p.Brand, &p.CategoryID,
		&categorySlug, &categoryName, &p.Summary, &p.DescriptionMD, &p.PriceCents, &compareAt,
		&p.Currency, &p.Stock, &p.LowStockThreshold, &p.Rating, &p.ReviewCount,
		&featured, &published, &p.ImageSpec, &p.SpecsJSON,
		&createdAt, &updatedAt, &deletedAt)
	if err != nil {
		return nil, err
	}
	p.CategorySlug = categorySlug
	p.CategoryName = categoryName
	p.IsFeatured = featured != 0
	p.IsPublished = published != 0
	if compareAt.Valid && compareAt.String != "" {
		if v, err := strconv.ParseInt(compareAt.String, 10, 64); err == nil {
			p.CompareAtPriceCents = &v
		}
	}
	if t, err := parseTS(createdAt); err == nil {
		p.CreatedAt = t
	}
	if t, err := parseTS(updatedAt); err == nil {
		p.UpdatedAt = t
	}
	if t, err := parseTSOrNull(deletedAt); err == nil {
		p.DeletedAt = t
	}
	return &p, nil
}

// ProductQuery describes catalog filtering, sorting and pagination.
type ProductQuery struct {
	Search        string // matched against name, brand and sku
	CategorySlug  string
	CategoryID    int64
	Brand         string
	MinPriceCents *int64
	MaxPriceCents *int64
	Featured      bool
	LowStock      bool
	// IncludeUnpub includes unpublished products (admin views).
	IncludeUnpub bool
	// Published narrows the published state when IncludeUnpub is set: nil
	// keeps both states, true returns published rows only, false returns
	// drafts only. It is the admin panel's publish filter.
	Published *bool
	// StockState narrows by inventory: "" (all), "low" (at or below the
	// threshold but in stock), "out" (zero) or "in" (above the threshold).
	StockState string
	// IncludeDeleted includes soft-deleted products (admin trash view).
	IncludeDeleted bool
	Sort           string // newest|oldest|updated|name|sku|price_asc|price_desc|rating|stock_asc|stock_desc
	Page           int    // 1-based
	PageSize       int    // default 12, max 100
}

// ProductPage is one page of results plus the total matching count.
type ProductPage struct {
	Products []Product
	Total    int
	Page     int
	PageSize int
}

// productSorts whitelists ORDER BY clauses (never interpolate user input).
var productSorts = map[string]string{
	"newest":     "p.created_at DESC, p.id DESC",
	"oldest":     "p.created_at ASC, p.id ASC",
	"updated":    "p.updated_at DESC, p.id DESC",
	"name":       "p.name ASC, p.id ASC",
	"sku":        "p.sku ASC, p.id ASC",
	"price_asc":  "p.price_cents ASC, p.id ASC",
	"price_desc": "p.price_cents DESC, p.id ASC",
	"rating":     "p.rating DESC, p.review_count DESC, p.id ASC",
	"stock_asc":  "p.stock ASC, p.id ASC",
	"stock_desc": "p.stock DESC, p.id ASC",
}

func (q ProductQuery) normalized() ProductQuery {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.PageSize < 1 {
		q.PageSize = 12
	}
	if q.PageSize > 100 {
		q.PageSize = 100
	}
	if _, ok := productSorts[q.Sort]; !ok {
		q.Sort = "newest"
	}
	return q
}

func (q ProductQuery) where() (string, []any) {
	var conds []string
	var args []any
	if !q.IncludeDeleted {
		conds = append(conds, "p.deleted_at IS NULL")
	}
	switch {
	case !q.IncludeUnpub:
		conds = append(conds, "p.is_published = 1")
	case q.Published != nil:
		conds = append(conds, "p.is_published = ?")
		args = append(args, boolInt(*q.Published))
	}
	if q.Featured {
		conds = append(conds, "p.is_featured = 1")
	}
	if q.LowStock {
		conds = append(conds, "p.stock <= p.low_stock_threshold")
	}
	switch q.StockState {
	case "low":
		conds = append(conds, "p.stock > 0 AND p.stock <= p.low_stock_threshold")
	case "out":
		conds = append(conds, "p.stock = 0")
	case "in":
		conds = append(conds, "p.stock > p.low_stock_threshold")
	}
	if s := strings.TrimSpace(q.Search); s != "" {
		like := "%" + escapeLIKE(s) + "%"
		conds = append(conds, "(p.name LIKE ? ESCAPE '\\' OR p.brand LIKE ? ESCAPE '\\' OR p.sku LIKE ? ESCAPE '\\')")
		args = append(args, like, like, like)
	}
	if q.CategorySlug != "" {
		conds = append(conds, "c.slug = ?")
		args = append(args, q.CategorySlug)
	}
	if q.CategoryID > 0 {
		conds = append(conds, "p.category_id = ?")
		args = append(args, q.CategoryID)
	}
	if q.Brand != "" {
		conds = append(conds, "p.brand = ?")
		args = append(args, q.Brand)
	}
	if q.MinPriceCents != nil {
		conds = append(conds, "p.price_cents >= ?")
		args = append(args, *q.MinPriceCents)
	}
	if q.MaxPriceCents != nil {
		conds = append(conds, "p.price_cents <= ?")
		args = append(args, *q.MaxPriceCents)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func escapeLIKE(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// ListProducts returns a filtered, sorted, paginated page of products.
func (s *Store) ListProducts(ctx context.Context, q ProductQuery) (*ProductPage, error) {
	q = q.normalized()
	where, args := q.where()

	var total int
	countSQL := `SELECT COUNT(*) FROM products p JOIN categories c ON c.id = p.category_id` + where
	if err := s.db.QueryRowContext(ctx, countSQL, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("store: count products: %w", err)
	}

	listSQL := productSelect + where + " ORDER BY " + productSorts[q.Sort] +
		" LIMIT ? OFFSET ?"
	listArgs := append(append([]any{}, args...), q.PageSize, (q.Page-1)*q.PageSize)
	rows, err := s.db.QueryContext(ctx, listSQL, listArgs...)
	if err != nil {
		return nil, fmt.Errorf("store: list products: %w", err)
	}
	defer rows.Close()

	page := &ProductPage{Page: q.Page, PageSize: q.PageSize, Total: total}
	for rows.Next() {
		p, err := scanProduct(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("store: list products: %w", err)
		}
		page.Products = append(page.Products, *p)
	}
	return page, rows.Err()
}

// GetProduct fetches a product by id (excluding soft-deleted rows).
func (s *Store) GetProduct(ctx context.Context, id int64) (*Product, error) {
	row := s.db.QueryRowContext(ctx, productSelect+" WHERE p.id = ? AND p.deleted_at IS NULL", id)
	p, err := scanProduct(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: product %d", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get product: %w", err)
	}
	return p, nil
}

// GetProductBySlug fetches a product by its unique slug.
func (s *Store) GetProductBySlug(ctx context.Context, slug string) (*Product, error) {
	row := s.db.QueryRowContext(ctx, productSelect+" WHERE p.slug = ? AND p.deleted_at IS NULL", slug)
	p, err := scanProduct(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: product %q", ErrNotFound, slug)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get product by slug: %w", err)
	}
	return p, nil
}

func (s *Store) insertProduct(ctx context.Context, in ProductInput, now string) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO products (slug, sku, name, brand, category_id, summary, description_md,
		  price_cents, compare_at_price_cents, currency, stock, low_stock_threshold, rating,
		  review_count, is_featured, is_published, image_spec, specs_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.Slug, in.SKU, in.Name, in.Brand, in.CategoryID, in.Summary, in.DescriptionMD,
		in.PriceCents, in.CompareAtPriceCents, in.Currency, in.Stock, in.LowStockThreshold,
		in.Rating, in.ReviewCount, boolInt(in.IsFeatured), boolInt(in.IsPublished),
		in.ImageSpec, in.SpecsJSON, now, now)
	if err != nil {
		return 0, wrapConstraintError("create product", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: create product: %w", err)
	}
	return id, nil
}

// CreateProduct inserts a new product and returns it.
func (s *Store) CreateProduct(ctx context.Context, in ProductInput) (*Product, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	if err := ValidateImageSpec(in.ImageSpec); err != nil {
		return nil, fmt.Errorf("store: product %q: %w", in.Slug, err)
	}
	if in.ImageSpec == "" {
		in.ImageSpec = "{}"
	}
	if in.SpecsJSON == "" {
		in.SpecsJSON = "{}"
	}
	id, err := s.insertProduct(ctx, in, tsUTC(time.Now()))
	if err != nil {
		return nil, err
	}
	return s.GetProduct(ctx, id)
}

// UpdateProduct replaces the writable fields of a product.
func (s *Store) UpdateProduct(ctx context.Context, id int64, in ProductInput) (*Product, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	if err := ValidateImageSpec(in.ImageSpec); err != nil {
		return nil, fmt.Errorf("store: product %d: %w", id, err)
	}
	if in.ImageSpec == "" {
		in.ImageSpec = "{}"
	}
	if in.SpecsJSON == "" {
		in.SpecsJSON = "{}"
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE products SET slug=?, sku=?, name=?, brand=?, category_id=?, summary=?,
		  description_md=?, price_cents=?, compare_at_price_cents=?, currency=?, stock=?,
		  low_stock_threshold=?, rating=?, review_count=?, is_featured=?, is_published=?,
		  image_spec=?, specs_json=?, updated_at=?
		 WHERE id = ? AND deleted_at IS NULL`,
		in.Slug, in.SKU, in.Name, in.Brand, in.CategoryID, in.Summary, in.DescriptionMD,
		in.PriceCents, in.CompareAtPriceCents, in.Currency, in.Stock, in.LowStockThreshold,
		in.Rating, in.ReviewCount, boolInt(in.IsFeatured), boolInt(in.IsPublished),
		in.ImageSpec, in.SpecsJSON, tsUTC(time.Now()), id)
	if err != nil {
		return nil, wrapConstraintError("update product", err)
	}
	return s.GetProduct(ctx, id)
}

// SoftDeleteProduct marks a product deleted without removing the row, so
// historical order items keep their reference.
func (s *Store) SoftDeleteProduct(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE products SET deleted_at = ?, updated_at = ? WHERE id = ? AND deleted_at IS NULL`,
		tsUTC(time.Now()), tsUTC(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: soft delete product: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: product %d", ErrNotFound, id)
	}
	return nil
}

// RestoreProduct undeletes a soft-deleted product.
func (s *Store) RestoreProduct(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE products SET deleted_at = NULL, updated_at = ? WHERE id = ? AND deleted_at IS NOT NULL`,
		tsUTC(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: restore product: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: product %d", ErrNotFound, id)
	}
	return nil
}

// AdjustStock applies a signed delta to a product's stock inside a single
// statement; negative deltas that would drive stock below zero fail with an
// error and leave the row untouched.
func (s *Store) AdjustStock(ctx context.Context, productID int64, delta int) (*Product, error) {
	if delta == 0 {
		return s.GetProduct(ctx, productID)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE products
		 SET stock = stock + ?, updated_at = ?
		 WHERE id = ? AND deleted_at IS NULL AND stock + ? >= 0`,
		delta, tsUTC(time.Now()), productID, delta)
	if err != nil {
		return nil, fmt.Errorf("store: adjust stock: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		p, gerr := s.GetProduct(ctx, productID)
		if gerr != nil {
			return nil, fmt.Errorf("%w: product %d", ErrNotFound, productID)
		}
		return nil, fmt.Errorf("store: insufficient stock for product %d (have %d, delta %d)", productID, p.Stock, delta)
	}
	return s.GetProduct(ctx, productID)
}

// ListLowStock returns products at or below their low-stock threshold,
// lowest stock first.
func (s *Store) ListLowStock(ctx context.Context, limit int) ([]LowStockProduct, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT p.id, p.name, p.sku, p.brand, p.stock, p.low_stock_threshold, p.price_cents, c.name
		 FROM products p JOIN categories c ON c.id = p.category_id
		 WHERE p.deleted_at IS NULL AND p.is_published = 1 AND p.stock <= p.low_stock_threshold
		 ORDER BY (CAST(p.stock AS REAL) / (p.low_stock_threshold + 1)) ASC, p.stock ASC
		 LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list low stock: %w", err)
	}
	defer rows.Close()
	var out []LowStockProduct
	for rows.Next() {
		var l LowStockProduct
		if err := rows.Scan(&l.ID, &l.Name, &l.SKU, &l.Brand, &l.Stock, &l.Threshold, &l.PriceCents, &l.CategoryName); err != nil {
			return nil, fmt.Errorf("store: list low stock: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
