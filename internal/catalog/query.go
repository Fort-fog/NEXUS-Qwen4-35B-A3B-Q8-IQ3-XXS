package catalog

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"nexus/internal/store"
)

// The catalog queries join products to categories so the storefront can filter
// and display the category without a second round trip. Only published,
// non-deleted products are ever visible on the public surface.
const (
	fromCatalog  = "FROM products p JOIN categories c ON c.id = p.category_id"
	publishedSQL = "p.deleted_at IS NULL AND p.is_published = 1"
)

// selectList is the column list shared by every product query.
const selectList = `p.id, p.slug, p.sku, p.name, p.brand, p.category_id,
	c.slug, c.name, p.summary, p.description_md, p.price_cents, p.compare_at_price_cents,
	p.currency, p.stock, p.low_stock_threshold, p.rating, p.review_count,
	p.is_featured, p.image_spec, p.specs_json, p.created_at`

// row is the raw scan target for product queries.
type row struct {
	ID            int64
	Slug          string
	SKU           string
	Name          string
	Brand         string
	CategoryID    int64
	CategorySlug  string
	CategoryName  string
	Summary       string
	DescriptionMD string
	PriceCents    int64
	CompareAt     sql.NullInt64
	Currency      string
	Stock         int
	LowThreshold  int
	Rating        float64
	ReviewCount   int
	Featured      int
	ImageSpec     string
	SpecsJSON     string
	CreatedAt     string
	Relevance     sql.NullFloat64
}

// product converts a scanned row into the store type so there is exactly one
// mapping implementation (toProduct) for every code path.
func (r row) product() store.Product {
	p := store.Product{
		ID:                r.ID,
		Slug:              r.Slug,
		SKU:               r.SKU,
		Name:              r.Name,
		Brand:             r.Brand,
		CategoryID:        r.CategoryID,
		CategorySlug:      r.CategorySlug,
		CategoryName:      r.CategoryName,
		Summary:           r.Summary,
		DescriptionMD:     r.DescriptionMD,
		PriceCents:        r.PriceCents,
		Currency:          r.Currency,
		Stock:             r.Stock,
		LowStockThreshold: r.LowThreshold,
		Rating:            r.Rating,
		ReviewCount:       r.ReviewCount,
		IsFeatured:        r.Featured != 0,
		IsPublished:       true,
		ImageSpec:         r.ImageSpec,
		SpecsJSON:         r.SpecsJSON,
	}
	if r.CompareAt.Valid {
		v := r.CompareAt.Int64
		p.CompareAtPriceCents = &v
	}
	p.CreatedAt = parseTime(r.CreatedAt)
	return p
}

// ---------------------------------------------------------------------------
// predicate building
// ---------------------------------------------------------------------------

// conds accumulates a WHERE clause.
type conds struct {
	list []string
	args []any
}

func (c *conds) add(format string, args ...any) {
	c.list = append(c.list, fmt.Sprintf(format, args...))
	c.args = append(c.args, args...)
}

func (c *conds) raw(clause string, args ...any) {
	c.list = append(c.list, clause)
	c.args = append(c.args, args...)
}

// sql renders the accumulated predicates.
func (c *conds) sql() string {
	if len(c.list) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(c.list, " AND ")
}

// scope selects which dimensions a facet query must ignore, so selecting a
// value never hides the alternatives in its own list.
type scope struct{ skipCategory, skipBrand, skipPrice bool }

// buildPredicates translates validated filters into SQL.
func buildPredicates(f Filters, sc scope) *conds {
	c := &conds{}
	c.raw(publishedSQL)

	terms := f.searchTerms()
	if len(terms) > 0 {
		for _, term := range terms {
			// The search surface is user-visible text only: the machine fields
			// (image_spec JSON, timestamps) are deliberately excluded so a
			// query cannot match on incidental syntax.
			like := likePattern(term)
			c.raw(`(lower(p.name) LIKE ? ESCAPE '\' OR lower(p.brand) LIKE ? ESCAPE '\' OR
			       lower(p.sku) LIKE ? ESCAPE '\' OR lower(p.summary) LIKE ? ESCAPE '\' OR
			       lower(p.description_md) LIKE ? ESCAPE '\' OR lower(p.specs_json) LIKE ? ESCAPE '\' OR
			       lower(c.name) LIKE ? ESCAPE '\')`,
				like, like, like, like, like, like, like)
		}
	}

	if f.CategorySlug != "" && !sc.skipCategory {
		c.raw("c.slug = ?", f.CategorySlug)
	}
	if len(f.Brands) > 0 && !sc.skipBrand {
		ph := placeholders(len(f.Brands))
		c.raw("lower(p.brand) IN ("+ph+")", f.brandArgs()...)
	}
	if !sc.skipPrice {
		if f.MinPriceCents != nil {
			c.raw("p.price_cents >= ?", *f.MinPriceCents)
		}
		if f.MaxPriceCents != nil {
			c.raw("p.price_cents <= ?", *f.MaxPriceCents)
		}
	}
	if f.InStock {
		c.raw("p.stock > 0")
	}
	if f.MinRating > 0 {
		c.raw("p.rating >= ?", f.MinRating)
	}
	if f.Featured {
		c.raw("p.is_featured = 1")
	}
	return c
}

// brandArgs lower-cases the selected brands to match lower(p.brand).
func (f Filters) brandArgs() []any {
	out := make([]any, 0, len(f.Brands))
	for _, b := range f.Brands {
		out = append(out, strings.ToLower(b))
	}
	return out
}

// searchPlan describes the free-text query: the WHERE groups and the scoring
// expression that ranks the hits.
type searchPlan struct {
	terms     []string
	scoreExpr string
	scoreArgs []any
}

// Relevance weights encode a simple, explainable ranking: an exact name match
// beats a name match, which beats a SKU match, then the brand, the summary, the
// specification table, the category and finally the long description. A
// featured product gets a small boost so editorial picks surface first when
// everything else ties.
const (
	wName          = 6
	wNameExact     = 12
	wSKU           = 5
	wBrand         = 4
	wSummary       = 3
	wSpecs         = 2
	wCategory      = 2
	wDescription   = 1
	wFeaturedBoost = 1
)

// planSearch builds the scoring expression for the current filters. It is
// empty when there is no search query.
func planSearch(f Filters) searchPlan {
	terms := f.searchTerms()
	if len(terms) == 0 {
		return searchPlan{}
	}
	p := searchPlan{terms: terms}
	var expr strings.Builder
	expr.WriteString("(")
	for i, term := range terms {
		if i > 0 {
			expr.WriteString(" + ")
		}
		like := likePattern(term)
		// Per term: name, exact name, sku, brand, summary, specs, category,
		// description.
		expr.WriteString("(CASE WHEN lower(p.name) LIKE ? THEN " + strconv.Itoa(wName) + " ELSE 0 END)")
		p.scoreArgs = append(p.scoreArgs, like)
		expr.WriteString(" + (CASE WHEN lower(p.name) = ? THEN " + strconv.Itoa(wNameExact) + " ELSE 0 END)")
		p.scoreArgs = append(p.scoreArgs, strings.ToLower(strings.TrimSpace(f.Search)))
		expr.WriteString(" + (CASE WHEN lower(p.sku) LIKE ? THEN " + strconv.Itoa(wSKU) + " ELSE 0 END)")
		p.scoreArgs = append(p.scoreArgs, like)
		expr.WriteString(" + (CASE WHEN lower(p.brand) LIKE ? THEN " + strconv.Itoa(wBrand) + " ELSE 0 END)")
		p.scoreArgs = append(p.scoreArgs, like)
		expr.WriteString(" + (CASE WHEN lower(p.summary) LIKE ? THEN " + strconv.Itoa(wSummary) + " ELSE 0 END)")
		p.scoreArgs = append(p.scoreArgs, like)
		expr.WriteString(" + (CASE WHEN lower(p.specs_json) LIKE ? THEN " + strconv.Itoa(wSpecs) + " ELSE 0 END)")
		p.scoreArgs = append(p.scoreArgs, like)
		expr.WriteString(" + (CASE WHEN lower(c.name) LIKE ? THEN " + strconv.Itoa(wCategory) + " ELSE 0 END)")
		p.scoreArgs = append(p.scoreArgs, like)
		expr.WriteString(" + (CASE WHEN lower(p.description_md) LIKE ? THEN " + strconv.Itoa(wDescription) + " ELSE 0 END)")
		p.scoreArgs = append(p.scoreArgs, like)
	}
	expr.WriteString(") + (CASE WHEN p.is_featured = 1 THEN " + strconv.Itoa(wFeaturedBoost) + " ELSE 0 END)")
	p.scoreExpr = expr.String()
	return p
}

// orderSQL renders the ORDER BY clause for the requested sort. Every branch
// ends with the primary key so paging is stable.
func orderSQL(f Filters, plan searchPlan) string {
	switch f.Sort {
	case SortPriceAsc:
		return "p.price_cents ASC, p.id ASC"
	case SortPriceDesc:
		return "p.price_cents DESC, p.id ASC"
	case SortRating:
		return "p.rating DESC, p.review_count DESC, p.id ASC"
	case SortRelevance:
		if plan.scoreExpr != "" {
			return plan.scoreExpr + " DESC, p.rating DESC, p.review_count DESC, p.id ASC"
		}
		return "p.is_featured DESC, p.rating DESC, p.review_count DESC, p.id ASC"
	default:
		return "p.created_at DESC, p.id DESC"
	}
}

// orderUsesScore reports whether the ORDER BY carries the scoring expression
// (and therefore has to bind its arguments again).
func orderUsesScore(f Filters, plan searchPlan) bool {
	return f.Sort == SortRelevance && plan.scoreExpr != ""
}

// likePattern builds a lower-cased, escaped LIKE argument.
func likePattern(term string) string {
	return "%" + escapeLIKE(strings.ToLower(strings.TrimSpace(term))) + "%"
}

// escapeLIKE escapes the LIKE wildcard characters.
func escapeLIKE(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// ---------------------------------------------------------------------------
// queries
// ---------------------------------------------------------------------------

// queryRows runs a product query and returns the scanned rows.
func (s *Service) queryRows(ctx context.Context, f Filters, plan searchPlan, limit, offset int) ([]row, error) {
	c := buildPredicates(f, scope{})
	// The scoring expression may appear twice - once projected as "relevance"
	// and once in the ORDER BY - so its placeholders are bound in the order
	// they occur: SELECT, WHERE, ORDER BY.
	selectScore := plan.scoreExpr != ""
	q := "SELECT " + selectList
	if selectScore {
		q += ", (" + plan.scoreExpr + ") AS relevance"
	}
	q += " " + fromCatalog + c.sql() + " ORDER BY " + orderSQL(f, plan) + " LIMIT ? OFFSET ?"

	args := make([]any, 0, len(plan.scoreArgs)*2+len(c.args)+2)
	if selectScore {
		args = append(args, plan.scoreArgs...)
	}
	args = append(args, c.args...)
	if orderUsesScore(f, plan) {
		args = append(args, plan.scoreArgs...)
	}
	args = append(args, limit, offset)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("catalog: query products: %w", err)
	}
	defer rows.Close()

	out := make([]row, 0, limit)
	for rows.Next() {
		r, err := scanRow(rows, selectScore)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// count returns the number of products matching the filters.
func (s *Service) count(ctx context.Context, f Filters) (int, error) {
	c := buildPredicates(f, scope{})
	q := "SELECT COUNT(*) " + fromCatalog + c.sql()
	var n int
	if err := s.db.QueryRowContext(ctx, q, c.args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("catalog: count products: %w", err)
	}
	return n, nil
}

// countExcluding runs a count with one or more dimensions ignored.
func (s *Service) countExcluding(ctx context.Context, f Filters, sc scope) (int, error) {
	c := buildPredicates(f, sc)
	q := "SELECT COUNT(*) " + fromCatalog + c.sql()
	var n int
	if err := s.db.QueryRowContext(ctx, q, c.args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("catalog: count products: %w", err)
	}
	return n, nil
}

// categoryFacet counts the products per category.
func (s *Service) categoryFacet(ctx context.Context, f Filters) ([]FacetValue, int, error) {
	sc := scope{skipCategory: true}
	c := buildPredicates(f, sc)
	q := `SELECT c.slug, c.name, COUNT(*) AS n ` + fromCatalog + c.sql() +
		` GROUP BY c.slug, c.name ORDER BY n DESC, c.name ASC`
	rows, err := s.db.QueryContext(ctx, q, c.args...)
	if err != nil {
		return nil, 0, fmt.Errorf("catalog: category facet: %w", err)
	}
	defer rows.Close()

	selected := map[string]bool{}
	if f.CategorySlug != "" {
		selected[f.CategorySlug] = true
	}
	out, total := []FacetValue{}, 0
	for rows.Next() {
		var slug, name string
		var n int
		if err := rows.Scan(&slug, &name, &n); err != nil {
			return nil, 0, fmt.Errorf("catalog: scan category facet: %w", err)
		}
		total += n
		out = append(out, FacetValue{Value: slug, Label: name, Count: n, Selected: selected[slug]})
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	sortFacetValues(out)
	return out, total, nil
}

// brandFacet counts the products per brand.
func (s *Service) brandFacet(ctx context.Context, f Filters) ([]FacetValue, int, error) {
	sc := scope{skipBrand: true}
	c := buildPredicates(f, sc)
	q := `SELECT p.brand, COUNT(*) AS n ` + fromCatalog + c.sql() +
		` GROUP BY p.brand ORDER BY n DESC, p.brand ASC`
	rows, err := s.db.QueryContext(ctx, q, c.args...)
	if err != nil {
		return nil, 0, fmt.Errorf("catalog: brand facet: %w", err)
	}
	defer rows.Close()

	selected := map[string]bool{}
	for _, b := range f.Brands {
		selected[strings.ToLower(b)] = true
	}
	out, total := []FacetValue{}, 0
	for rows.Next() {
		var brand string
		var n int
		if err := rows.Scan(&brand, &n); err != nil {
			return nil, 0, fmt.Errorf("catalog: scan brand facet: %w", err)
		}
		total += n
		out = append(out, FacetValue{Value: brand, Label: brand, Count: n, Selected: selected[strings.ToLower(brand)]})
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	sortFacetValues(out)
	return out, total, nil
}

// priceFacetResult carries everything the price dimension contributes to the
// facet set: the buckets, the observed price span they were derived from and
// the number of products they cover.
type priceFacetResult struct {
	Buckets []PriceFacet
	Span    priceRange
	Total   int
}

// priceFacet counts the products per price bucket. The buckets are derived
// from the catalogue's own price range so they stay meaningful when the
// assortment changes.
func (s *Service) priceFacet(ctx context.Context, f Filters) (priceFacetResult, error) {
	buckets, span, err := s.priceBuckets(ctx, bucketCount)
	if err != nil {
		return priceFacetResult{}, err
	}
	sc := scope{skipPrice: true}
	c := buildPredicates(f, sc)

	var caseExpr strings.Builder
	caseExpr.WriteString("CASE")
	for i := 1; i < len(buckets); i++ {
		caseExpr.WriteString(" WHEN p.price_cents < " + strconv.FormatInt(buckets[i], 10) + " THEN " + strconv.Itoa(i-1))
	}
	caseExpr.WriteString(" ELSE " + strconv.Itoa(len(buckets)-1) + " END AS bucket")

	q := `SELECT ` + caseExpr.String() + `, COUNT(*) AS n ` + fromCatalog + c.sql() + ` GROUP BY bucket`
	rows, err := s.db.QueryContext(ctx, q, c.args...)
	if err != nil {
		return priceFacetResult{}, fmt.Errorf("catalog: price facet: %w", err)
	}
	defer rows.Close()

	counts := make([]int, len(buckets))
	total := 0
	for rows.Next() {
		var idx, n int
		if err := rows.Scan(&idx, &n); err != nil {
			return priceFacetResult{}, fmt.Errorf("catalog: scan price facet: %w", err)
		}
		if idx < 0 || idx >= len(counts) {
			continue
		}
		counts[idx] = n
		total += n
	}
	if err := rows.Err(); err != nil {
		return priceFacetResult{}, err
	}

	selected := priceSelection(f, buckets)
	out := make([]PriceFacet, 0, len(buckets))
	for i := range buckets {
		label := bucketLabel(buckets, i)
		out = append(out, PriceFacet{
			Value:    strconv.Itoa(i),
			Label:    label,
			MinCents: buckets[i],
			MaxCents: bucketUpper(buckets, i),
			Count:    counts[i],
			Selected: selected[i],
		})
	}
	return priceFacetResult{Buckets: out, Span: span, Total: total}, nil
}

// bucketCount is the number of price buckets offered by the filter UI.
const bucketCount = 6

// priceRange is the observed price span of the published catalogue.
type priceRange struct {
	MinCents int64
	MaxCents int64
}

// priceBuckets returns the bucket lower bounds covering the catalogue plus the
// observed price span they were derived from. A filter widget needs that span
// to offer a concrete upper bound for the open ended last bucket: the most
// expensive published product has to stay inside it.
func (s *Service) priceBuckets(ctx context.Context, n int) ([]int64, priceRange, error) {
	var minP, maxP sql.NullInt64
	q := `SELECT MIN(price_cents), MAX(price_cents) FROM products p WHERE ` + publishedSQL
	if err := s.db.QueryRowContext(ctx, q).Scan(&minP, &maxP); err != nil {
		return nil, priceRange{}, fmt.Errorf("catalog: price range: %w", err)
	}
	if !minP.Valid || !maxP.Valid {
		return []int64{0}, priceRange{}, nil
	}
	return bucketEdges(minP.Int64, maxP.Int64, n),
		priceRange{MinCents: minP.Int64, MaxCents: maxP.Int64}, nil
}

// bucketEdges computes n lower bounds from the observed price range. The
// bounds are rounded to human-friendly steps so the filter labels read like a
// shop, not like a histogram.
func bucketEdges(minCents, maxCents int64, n int) []int64 {
	if n < 1 {
		n = 1
	}
	if maxCents <= minCents {
		maxCents = minCents + 1
	}
	span := maxCents - minCents
	step := niceStep(span / int64(n))
	lo := (minCents / step) * step
	hi := ((maxCents + step - 1) / step) * step
	if hi <= lo {
		hi = lo + step
	}
	chunk := (hi - lo + int64(n) - 1) / int64(n)
	if chunk < step {
		chunk = step
	}
	edges := make([]int64, 0, n+1)
	for i := 0; i < n; i++ {
		edges = append(edges, lo+int64(i)*chunk)
	}
	// The last edge always covers the top of the range.
	if edges[len(edges)-1] >= hi {
		edges = edges[:len(edges)-1]
	}
	return edges
}

// niceStep snaps a candidate bucket width onto a readable multiple.
func niceStep(candidate int64) int64 {
	steps := []int64{100, 250, 500, 1000, 2500, 5000, 10000, 25000, 50000,
		100000, 250000, 500000, 1000000, 2500000}
	for _, s := range steps {
		if candidate <= s {
			return s
		}
	}
	return steps[len(steps)-1]
}

func bucketLabel(edges []int64, i int) string {
	lower := formatMoney(edges[i], "USD")
	if i == len(edges)-1 {
		return lower + "+"
	}
	return lower + " \u2013 " + formatMoney(edges[i+1]-1, "USD")
}

func bucketUpper(edges []int64, i int) int64 {
	if i == len(edges)-1 {
		return -1 // unbounded
	}
	return edges[i+1] - 1
}

// priceSelection marks the buckets that overlap the requested price window.
func priceSelection(f Filters, edges []int64) []bool {
	sel := make([]bool, len(edges))
	if f.MinPriceCents == nil && f.MaxPriceCents == nil {
		return sel
	}
	for i := range edges {
		lo, hi := edges[i], bucketUpper(edges, i)
		if f.MinPriceCents != nil && hi >= 0 && *f.MinPriceCents > hi {
			continue
		}
		if f.MaxPriceCents != nil && *f.MaxPriceCents < lo {
			continue
		}
		sel[i] = true
	}
	return sel
}
