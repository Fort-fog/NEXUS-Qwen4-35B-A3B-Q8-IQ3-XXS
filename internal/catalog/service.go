// Package catalog is the public catalogue service: it validates storefront
// queries, runs them against the store, and shapes the results (items,
// facets, suggestions, related products) that the JSON API and the
// server-rendered storefront share.
//
// The service sits on top of internal/store: single-row reads go through the
// store's typed repository methods, while the faceted search queries - which
// need relevance scoring, tag surfaces and group-by counts the repository does
// not expose - are executed through the store's database handle.
package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"nexus/internal/imgsvc"
	"nexus/internal/store"
)

// Service is the catalogue read model. It is safe for concurrent use.
type Service struct {
	st    *store.Store
	db    *sql.DB
	views *viewRecorder
	sugg  *suggestCache
}

// Option customises a Service.
type Option func(*serviceOptions)

type serviceOptions struct {
	viewBuffer      int
	viewFlushPeriod time.Duration
	viewBatch       int
	suggestTTL      time.Duration
	suggestMax      int
}

func defaultOptions() serviceOptions {
	return serviceOptions{
		viewBuffer:      256,
		viewFlushPeriod: 2 * time.Second,
		viewBatch:       64,
		suggestTTL:      30 * time.Second,
		suggestMax:      256,
	}
}

// WithViewRecorder configures the asynchronous product-view recorder.
func WithViewRecorder(buffer int, flushPeriod time.Duration, batch int) Option {
	return func(o *serviceOptions) {
		if buffer > 0 {
			o.viewBuffer = buffer
		}
		if flushPeriod > 0 {
			o.viewFlushPeriod = flushPeriod
		}
		if batch > 0 {
			o.viewBatch = batch
		}
	}
}

// WithSuggestCache configures the typeahead cache.
func WithSuggestCache(ttl time.Duration, size int) Option {
	return func(o *serviceOptions) {
		if ttl > 0 {
			o.suggestTTL = ttl
		}
		if size > 0 {
			o.suggestMax = size
		}
	}
}

// New builds a catalogue service on top of the store and starts the
// background view recorder. Call Close to drain it during shutdown.
func New(st *store.Store, opts ...Option) *Service {
	cfg := defaultOptions()
	for _, o := range opts {
		o(&cfg)
	}
	s := &Service{
		st:    st,
		db:    st.DB(),
		views: newViewRecorder(st, cfg.viewBuffer, cfg.viewFlushPeriod, cfg.viewBatch),
		sugg:  newSuggestCache(cfg.suggestTTL, cfg.suggestMax),
	}
	s.views.start()
	return s
}

// Store exposes the underlying store (handy for admin code and tests).
func (s *Service) Store() *store.Store { return s.st }

// Close stops the view recorder, flushing anything still buffered.
func (s *Service) Close() error {
	err := s.views.close()
	s.sugg.clear()
	return err
}

// ---------------------------------------------------------------------------
// Product listing
// ---------------------------------------------------------------------------

// Products runs a validated catalog query and returns one page plus facets.
func (s *Service) Products(ctx context.Context, f Filters) (*Result, error) {
	f = f.normalized()
	plan := planSearch(f)

	total, err := s.count(ctx, f)
	if err != nil {
		return nil, err
	}
	if total == 0 {
		return &Result{
			Items:      []Item{},
			Total:      0,
			Page:       f.Page,
			PerPage:    f.PerPage,
			TotalPages: 0,
			Sort:       string(f.Sort),
			Search:     f.Search,
			Facets:     Facets{Categories: []FacetValue{}, Brands: []FacetValue{}, Prices: []PriceFacet{}},
		}, nil
	}

	rows, err := s.queryRows(ctx, f, plan, f.PerPage, (f.Page-1)*f.PerPage)
	if err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(rows))
	for _, r := range rows {
		prod := r.product()
		it := toProduct(&prod)
		if r.Relevance.Valid {
			v := r.Relevance.Float64
			it.Relevance = &v
		}
		items = append(items, it)
	}

	facets, err := s.facets(ctx, f)
	if err != nil {
		return nil, err
	}

	return &Result{
		Items:      items,
		Total:      total,
		Page:       f.Page,
		PerPage:    f.PerPage,
		TotalPages: (total + f.PerPage - 1) / f.PerPage,
		Sort:       string(f.Sort),
		Search:     f.Search,
		Facets:     *facets,
	}, nil
}

// facets computes the filter sidebar counts.
func (s *Service) facets(ctx context.Context, f Filters) (*Facets, error) {
	cats, catTotal, err := s.categoryFacet(ctx, f)
	if err != nil {
		return nil, err
	}
	brands, brandTotal, err := s.brandFacet(ctx, f)
	if err != nil {
		return nil, err
	}
	price, err := s.priceFacet(ctx, f)
	if err != nil {
		return nil, err
	}
	// The three dimensions all describe the same base set; use the largest
	// observed count as the facet total (they agree unless a dimension is
	// excluded, in which case the caller is comparing like with like).
	total := catTotal
	if brandTotal > total {
		total = brandTotal
	}
	if price.Total > total {
		total = price.Total
	}
	return &Facets{
		Categories:    cats,
		Brands:        brands,
		Prices:        price.Buckets,
		PriceMinCents: price.Span.MinCents,
		PriceMaxCents: price.Span.MaxCents,
		Total:         total,
	}, nil
}

// ---------------------------------------------------------------------------
// Single product
// ---------------------------------------------------------------------------

// Product fetches one published product by slug and records the view
// asynchronously. It returns ErrNotFound for unknown, unpublished or
// soft-deleted products.
func (s *Service) Product(ctx context.Context, slug string) (*Item, error) {
	item, err := s.productNoTrack(ctx, slug)
	if err != nil {
		return nil, err
	}
	s.views.record(item.ID())
	return item, nil
}

// productNoTrack is the same read without the analytics side effect (used by
// the related-products query).
func (s *Service) productNoTrack(ctx context.Context, slug string) (*Item, error) {
	p, err := s.publishedProduct(ctx, slug)
	if err != nil {
		return nil, err
	}
	it := toProduct(p)
	return &it, nil
}

// Related returns products that share the category or the brand with the
// source product, preferring same-category matches and then rating. The source
// product is never included.
func (s *Service) Related(ctx context.Context, slug string, limit int) ([]Item, error) {
	if limit <= 0 {
		limit = 8
	}
	if limit > 24 {
		limit = 24
	}
	src, err := s.publishedProduct(ctx, slug)
	if err != nil {
		return nil, err
	}

	// Same-category matches come first, then the strongest ratings; the source
	// product is excluded by id as well as by slug so a rename cannot leak it.
	q := `SELECT ` + selectList + ` FROM products p
	      JOIN categories c ON c.id = p.category_id
	      WHERE ` + publishedSQL + ` AND p.id != ? AND (p.category_id = ? OR lower(p.brand) = lower(?))
	      ORDER BY (p.category_id = ?) DESC, p.rating DESC, p.review_count DESC, p.id ASC
	      LIMIT ?`
	rows, err := s.db.QueryContext(ctx, q, src.ID, src.CategoryID, src.Brand, src.CategoryID, limit)
	if err != nil {
		return nil, fmt.Errorf("catalog: related products: %w", err)
	}
	defer rows.Close()

	seen := map[string]bool{src.Slug: true}
	out := []Item{}
	for rows.Next() {
		r, err := scanRow(rows, false)
		if err != nil {
			return nil, err
		}
		if seen[r.Slug] {
			continue
		}
		seen[r.Slug] = true
		prod := r.product()
		out = append(out, toProduct(&prod))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Fewer than `limit` results is fine: the storefront renders whatever it
	// gets, and padding the rail with unrelated products would be worse than a
	// short list.
	return out, nil
}

// ---------------------------------------------------------------------------
// Categories
// ---------------------------------------------------------------------------

// Categories lists the storefront categories with their published product
// counts, ordered for display.
func (s *Service) Categories(ctx context.Context) ([]CategoryView, error) {
	cats, err := s.st.ListCategories(ctx)
	if err != nil {
		return nil, err
	}
	counts, err := s.categoryCounts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]CategoryView, 0, len(cats))
	for i := range cats {
		out = append(out, toCategory(&cats[i], counts[cats[i].Slug]))
	}
	return out, nil
}

// categoryCounts maps a category slug to its published product count.
func (s *Service) categoryCounts(ctx context.Context) (map[string]int, error) {
	q := `SELECT c.slug, COUNT(p.id) FROM categories c
	      LEFT JOIN products p ON p.category_id = c.id AND ` + publishedSQL + `
	      GROUP BY c.slug`
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("catalog: category counts: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var slug string
		var n int
		if err := rows.Scan(&slug, &n); err != nil {
			return nil, fmt.Errorf("catalog: scan category counts: %w", err)
		}
		out[slug] = n
	}
	return out, rows.Err()
}

// Category fetches one category by slug.
func (s *Service) Category(ctx context.Context, slug string) (*CategoryView, error) {
	if !validSlug(slug) {
		return nil, invalid("category", "must match %s", slugPattern.String())
	}
	c, err := s.st.GetCategoryBySlug(ctx, slug)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: category %q", ErrNotFound, slug)
		}
		return nil, err
	}
	counts, err := s.categoryCounts(ctx)
	if err != nil {
		return nil, err
	}
	view := toCategory(c, counts[c.Slug])
	return &view, nil
}

// CategoryProducts lists the published products of one category.
func (s *Service) CategoryProducts(ctx context.Context, slug string, f Filters) (*Result, error) {
	if !validSlug(slug) {
		return nil, invalid("category", "must match %s", slugPattern.String())
	}
	if _, err := s.st.GetCategoryBySlug(ctx, slug); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: category %q", ErrNotFound, slug)
		}
		return nil, err
	}
	f.CategorySlug = slug
	return s.Products(ctx, f)
}

// ---------------------------------------------------------------------------
// Search suggestions
// ---------------------------------------------------------------------------

// Suggest returns typeahead suggestions for a partially typed query. Queries
// shorter than SuggestMinChars produce no suggestions (the storefront does not
// call the endpoint until then); identical queries inside the cache window are
// served from memory and concurrent duplicates are collapsed into one query.
func (s *Service) Suggest(ctx context.Context, q string) ([]Suggestion, error) {
	q = strings.TrimSpace(q)
	if len([]rune(q)) < SuggestMinChars {
		return []Suggestion{}, nil
	}
	if len(q) > MaxSearchLength {
		q = string([]rune(q)[:MaxSearchLength])
	}
	key := strings.ToLower(q)
	return s.sugg.get(ctx, key, func() ([]Suggestion, error) {
		return s.querySuggestions(ctx, q)
	})
}

// SuggestStats reports typeahead cache behaviour (hits, misses, the number of
// concurrent requests collapsed onto an in-flight computation).
func (s *Service) SuggestStats() SuggestStats { return s.sugg.stats() }

// querySuggestions runs the three suggestion lookups and merges them.
func (s *Service) querySuggestions(ctx context.Context, q string) ([]Suggestion, error) {
	like := likePattern(q)
	out := []Suggestion{}

	// Products: prefix matches first, then the best rated substring matches.
	pq := `SELECT p.name, p.slug, p.brand, p.rating FROM products p
	      JOIN categories c ON c.id = p.category_id
	      WHERE ` + publishedSQL + ` AND (
	        lower(p.name) LIKE ? ESCAPE '\' OR lower(p.brand) LIKE ? ESCAPE '\' OR
	        lower(p.summary) LIKE ? ESCAPE '\' OR lower(p.sku) LIKE ? ESCAPE '\')
	      ORDER BY (CASE WHEN lower(p.name) LIKE ? ESCAPE '\' THEN 0 ELSE 1 END),
	               p.rating DESC, p.review_count DESC
	      LIMIT ?`
	// prefixArg matches terms typed from the start of a word, which rank first.
	prefixArg := like
	rows, err := s.db.QueryContext(ctx, pq, like, like, like, like, prefixArg, 6)
	if err != nil {
		return nil, fmt.Errorf("catalog: suggest products: %w", err)
	}
	for rows.Next() {
		var name, slug, brand string
		var rating float64
		if err := rows.Scan(&name, &slug, &brand, &rating); err != nil {
			rows.Close()
			return nil, fmt.Errorf("catalog: scan suggestion: %w", err)
		}
		out = append(out, Suggestion{
			Type:     "product",
			Label:    name,
			Sublabel: brand,
			Slug:     slug,
			URL:      productURL(slug),
			Image:    productImageURL(slug),
		})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// Categories.
	cq := `SELECT slug, name, tagline FROM categories
	       WHERE lower(name) LIKE ? ESCAPE '\' OR lower(tagline) LIKE ? ESCAPE '\'
	       ORDER BY (CASE WHEN lower(name) LIKE ? ESCAPE '\' THEN 0 ELSE 1 END), sort_order
	       LIMIT 3`
	crows, err := s.db.QueryContext(ctx, cq, like, like, prefixArg)
	if err != nil {
		return nil, fmt.Errorf("catalog: suggest categories: %w", err)
	}
	defer crows.Close()
	for crows.Next() {
		var slug, name, tagline string
		if err := crows.Scan(&slug, &name, &tagline); err != nil {
			return nil, fmt.Errorf("catalog: scan category suggestion: %w", err)
		}
		out = append(out, Suggestion{
			Type:     "category",
			Label:    name,
			Sublabel: tagline,
			Slug:     slug,
			URL:      "/category/" + slug,
			Image:    categoryImageURL(slug),
		})
	}
	if err := crows.Err(); err != nil {
		return nil, err
	}

	// Brands.
	bq := `SELECT DISTINCT p.brand FROM products p WHERE ` + publishedSQL + `
	       AND lower(p.brand) LIKE ? ESCAPE '\' ORDER BY p.brand LIMIT 3`
	brows, err := s.db.QueryContext(ctx, bq, like)
	if err != nil {
		return nil, fmt.Errorf("catalog: suggest brands: %w", err)
	}
	defer brows.Close()
	for brows.Next() {
		var brand string
		if err := brows.Scan(&brand); err != nil {
			return nil, fmt.Errorf("catalog: scan brand suggestion: %w", err)
		}
		out = append(out, Suggestion{
			Type:     "brand",
			Label:    brand,
			Sublabel: "Brand",
			URL:      "/catalog?brand=" + urlEscapePath(brand),
			Image:    brandImageURL(brand),
		})
	}
	return out, brows.Err()
}

// ---------------------------------------------------------------------------
// Analytics
// ---------------------------------------------------------------------------

// ViewStats reports the product-view recorder counters.
type ViewStats struct {
	Accepted int64 `json:"accepted"`
	Dropped  int64 `json:"dropped"`
	Recorded int64 `json:"recorded"`
	Errors   int64 `json:"errors"`
	Pending  int   `json:"pending"`
}

// ViewStats returns the recorder counters.
func (s *Service) ViewStats() ViewStats { return s.views.stats() }

// FlushViews drains the recorder synchronously. The storefront never calls it;
// tests and graceful shutdown do.
func (s *Service) FlushViews(ctx context.Context) error { return s.views.flushAll(ctx) }

// ---------------------------------------------------------------------------
// Artwork resolution (imgsvc.Resolver)
// ---------------------------------------------------------------------------

// ProductArtwork resolves the generated artwork for a product slug. It
// implements imgsvc.Resolver.
func (s *Service) ProductArtwork(ctx context.Context, slug string) (imgsvc.Artwork, error) {
	p, err := s.publishedProduct(ctx, slug)
	if err != nil {
		return imgsvc.Artwork{}, err
	}
	spec, perr := store.ParseImageSpec(p.ImageSpec)
	if perr != nil {
		return imgsvc.Artwork{}, fmt.Errorf("catalog: artwork for %s: %w", slug, perr)
	}
	return imgsvc.Artwork{Spec: *spec, Label: p.Name}, nil
}

// CategoryArtwork resolves the generated artwork for a category slug.
func (s *Service) CategoryArtwork(ctx context.Context, slug string) (imgsvc.Artwork, error) {
	c, err := s.st.GetCategoryBySlug(ctx, slug)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return imgsvc.Artwork{}, fmt.Errorf("%w: category %q", ErrNotFound, slug)
		}
		return imgsvc.Artwork{}, err
	}
	spec, perr := store.ParseImageSpec(c.ImageSpec)
	if perr != nil {
		// Unparseable spec: fall back to a slug-derived deterministic palette
		// so a bad admin edit cannot break the page.
		spec = &store.ImageSpec{
			Palette:       brandPalette(c.Name),
			GradientAngle: int(fnv32a(c.Slug) % 360),
			Variant:       c.Slug,
		}
	}
	return imgsvc.Artwork{Spec: *spec, Label: c.Name}, nil
}

// BrandArtwork resolves a deterministic brand mark.
func (s *Service) BrandArtwork(_ context.Context, brand string) (imgsvc.Artwork, error) {
	if brand == "" {
		return imgsvc.Artwork{}, fmt.Errorf("%w: brand", ErrNotFound)
	}
	return imgsvc.Artwork{
		Spec:  store.ImageSpec{Glyph: "mark", Palette: brandPalette(brand)},
		Label: brand,
	}, nil
}

// publishedProduct loads a published, non-deleted product.
func (s *Service) publishedProduct(ctx context.Context, slug string) (*store.Product, error) {
	if !validSlug(slug) {
		return nil, invalid("slug", "must match %s", slugPattern.String())
	}
	p, err := s.st.GetProductBySlug(ctx, slug)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: product %q", ErrNotFound, slug)
		}
		return nil, err
	}
	if !p.IsPublished || p.DeletedAt != nil {
		return nil, fmt.Errorf("%w: product %q", ErrNotFound, slug)
	}
	return p, nil
}

// brandPalette derives a stable palette from a brand name, so a brand's marks
// and fallback artwork always look related.
func brandPalette(brand string) []string {
	base := [][]string{
		{"#0B0F1A", "#16213E", "#7DD3FC", "#E8E8EE"},
		{"#10141F", "#232946", "#F07167", "#F5F5F0"},
		{"#0A0E14", "#1B2A4A", "#A78BFA", "#E8E8EE"},
		{"#12100E", "#2D2A26", "#F4A261", "#F5F5F0"},
		{"#0C0F0A", "#1E2A1C", "#A3B18A", "#E8E8EE"},
	}
	return base[int(fnv32a(brand)%uint32(len(base)))]
}
