package catalog

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"nexus/internal/store"
)

// newTestStore opens a seeded throwaway database.
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "catalog-test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	if _, err := st.SeedIfEmpty(ctx); err != nil {
		t.Fatalf("seed store: %v", err)
	}
	return st
}

// newTestService builds a catalogue service with a fast view flush so the
// analytics tests do not wait on the ticker.
func newTestService(t *testing.T) *Service {
	t.Helper()
	svc := New(newTestStore(t),
		WithViewRecorder(64, 20*time.Millisecond, 8),
		WithSuggestCache(time.Minute, 32))
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

// listAll pages through the whole catalogue using the given query string.
func listAll(t *testing.T, svc *Service, query string) []Item {
	t.Helper()
	ctx := context.Background()
	res, err := svc.Products(ctx, mustFilters(t, query))
	if err != nil {
		t.Fatalf("Products(%q): %v", query, err)
	}
	out := append([]Item{}, res.Items...)
	for page := 2; page <= res.TotalPages; page++ {
		f := mustFilters(t, query)
		f.Page = page
		next, err := svc.Products(ctx, f)
		if err != nil {
			t.Fatalf("Products(%q page %d): %v", query, page, err)
		}
		out = append(out, next.Items...)
	}
	return out
}

func mustFilters(t *testing.T, query string) Filters {
	t.Helper()
	f, err := ParseFilters(parseQuery(query))
	if err != nil {
		t.Fatalf("ParseFilters(%q): %v", query, err)
	}
	return f
}

// parseQuery parses a raw query string for the table-driven cases.
func parseQuery(query string) url.Values {
	t := url.Values{}
	if query == "" {
		return t
	}
	v, err := url.ParseQuery(query)
	if err != nil {
		panic("bad test query: " + err.Error())
	}
	return v
}

func containsFold(haystack, needle string) bool {
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

func asValidationIs(err error) bool {
	_, ok := asValidation(err)
	return ok
}

func sortInt64(v []int64) { sort.Slice(v, func(i, j int) bool { return v[i] < v[j] }) }

func parseF(s string) float64 {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		panic(err)
	}
	return f
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// slugsOf extracts the slugs of a result slice.
func slugsOf(items []Item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Slug)
	}
	return out
}

// ---------------------------------------------------------------------------
// Filter tests: each filter is exercised independently.
// ---------------------------------------------------------------------------

func TestFilterCategory(t *testing.T) {
	svc := newTestService(t)
	items := listAll(t, svc, "category=audio")
	if len(items) == 0 {
		t.Fatal("category=audio returned no products")
	}
	for _, it := range items {
		if it.Category != "audio" {
			t.Errorf("%s belongs to category %q, want audio", it.Slug, it.Category)
		}
	}
	// The category filter must be a strict subset of the catalogue.
	all := listAll(t, svc, "")
	if len(items) >= len(all) {
		t.Errorf("category filter returned %d of %d products", len(items), len(all))
	}
}

func TestFilterBrand(t *testing.T) {
	svc := newTestService(t)
	all := listAll(t, svc, "")
	if len(all) == 0 {
		t.Fatal("no products seeded")
	}
	brand := all[0].Brand

	items := listAll(t, svc, "brand="+brandFilter(brand))
	if len(items) == 0 {
		t.Fatalf("brand=%s returned nothing", brand)
	}
	for _, it := range items {
		if !strings.EqualFold(it.Brand, brand) {
			t.Errorf("%s has brand %q, want %q", it.Slug, it.Brand, brand)
		}
	}

	// Multiple brands behave as a union, and the filter is case-insensitive.
	other := ""
	for _, it := range all {
		if !strings.EqualFold(it.Brand, brand) {
			other = it.Brand
			break
		}
	}
	if other != "" {
		union := listAll(t, svc, "brand="+brandFilter(brand)+"&brand="+brandFilter(other))
		both := listAll(t, svc, "brand="+brandFilter(strings.ToUpper(brand)))
		if len(union) <= len(both) {
			t.Errorf("union of two brands (%d) should exceed a single brand (%d)", len(union), len(both))
		}
		for _, it := range union {
			if !strings.EqualFold(it.Brand, brand) && !strings.EqualFold(it.Brand, other) {
				t.Errorf("%s has unexpected brand %q", it.Slug, it.Brand)
			}
		}
	}
}

// brandFilter percent-encodes a brand value for a query string.
func brandFilter(b string) string {
	r := strings.NewReplacer(" ", "%20", "&", "%26", "'", "%27")
	return r.Replace(b)
}

func TestFilterPriceRange(t *testing.T) {
	svc := newTestService(t)
	all := listAll(t, svc, "")
	if len(all) < 3 {
		t.Fatalf("need at least 3 products, got %d", len(all))
	}
	prices := make([]int64, len(all))
	for i, it := range all {
		prices[i] = it.PriceCents
	}
	sortInt64(prices)
	mid := prices[len(prices)/2]

	res, err := svc.Products(context.Background(), mustFilters(t, "min_price=1&max_price=1"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if res.Total != 0 {
		t.Fatalf("impossible price range matched %d products", res.Total)
	}

	bounded, err := svc.Products(context.Background(), mustFilters(t, priceQuery(mid)))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if bounded.Total == 0 || bounded.Total >= len(all) {
		t.Fatalf("price window matched %d of %d products, want a strict subset", bounded.Total, len(all))
	}
	for _, it := range bounded.Items {
		if it.PriceCents < mid {
			t.Errorf("%s costs %d, below the %d floor", it.Slug, it.PriceCents, mid)
		}
	}
	// A window that spans the whole catalogue matches everything.
	whole, err := svc.Products(context.Background(), mustFilters(t, "min_price=0&max_price=99999999"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if whole.Total != len(all) {
		t.Errorf("unbounded window matched %d, want %d", whole.Total, len(all))
	}
}

func priceQuery(mid int64) string {
	return "min_price=" + itoa(mid) + "&max_price=99999999"
}

func TestFilterInStock(t *testing.T) {
	svc := newTestService(t)
	items := listAll(t, svc, "in_stock=true")
	for _, it := range items {
		if it.Stock <= 0 {
			t.Errorf("%s is out of stock but matched in_stock", it.Slug)
		}
		if !it.InStock {
			t.Errorf("%s reports InStock=false with %d units", it.Slug, it.Stock)
		}
	}
	off, err := svc.Products(context.Background(), mustFilters(t, "in_stock=false"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if off.Total == 0 {
		t.Fatal("in_stock=false matched nothing")
	}
	// Explicit false must not filter anything out.
	all := listAll(t, svc, "")
	if off.Total != len(all) {
		t.Errorf("in_stock=false matched %d, want all %d", off.Total, len(all))
	}
}

func TestFilterMinRating(t *testing.T) {
	svc := newTestService(t)
	for _, threshold := range []string{"1", "3.5", "4.5", "5"} {
		items, err := svc.Products(context.Background(), mustFilters(t, "min_rating="+threshold))
		if err != nil {
			t.Fatalf("Products(min_rating=%s): %v", threshold, err)
		}
		for _, it := range items.Items {
			if it.Rating < parseF(threshold) {
				t.Errorf("%s rated %.2f matched min_rating=%s", it.Slug, it.Rating, threshold)
			}
		}
	}
	// A stricter threshold can only match fewer products.
	strict, err := svc.Products(context.Background(), mustFilters(t, "min_rating=4.5"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	loose, err := svc.Products(context.Background(), mustFilters(t, "min_rating=1"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if strict.Total > loose.Total {
		t.Errorf("min_rating=4.5 matched %d, min_rating=1 matched %d", strict.Total, loose.Total)
	}
}

func TestFilterFeatured(t *testing.T) {
	svc := newTestService(t)
	items := listAll(t, svc, "featured=true")
	if len(items) == 0 {
		t.Fatal("no featured products seeded")
	}
	for _, it := range items {
		if !it.Featured {
			t.Errorf("%s is not featured but matched featured=true", it.Slug)
		}
	}
}

func TestFiltersCombineAndNarrow(t *testing.T) {
	svc := newTestService(t)
	base := listAll(t, svc, "category=audio")
	narrowed := listAll(t, svc, "category=audio&in_stock=true&featured=true")
	if len(narrowed) > len(base) {
		t.Errorf("combined filters returned %d, category alone %d", len(narrowed), len(base))
	}
	for _, it := range narrowed {
		if it.Category != "audio" || !it.Featured || it.Stock <= 0 {
			t.Errorf("%s violates the combined filters", it.Slug)
		}
	}
}

func TestSearchMatchesNameBrandSummaryAndSpecs(t *testing.T) {
	svc := newTestService(t)
	all := listAll(t, svc, "")
	if len(all) == 0 {
		t.Fatal("no products")
	}
	// A brand query must match on brand alone.
	brandTerm := strings.ToLower(strings.Fields(all[0].Brand)[0])
	if brandTerm == "" {
		t.Skip("brand has no word")
	}
	res, err := svc.Products(context.Background(), mustFilters(t, "q="+brandTerm))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if res.Total == 0 {
		t.Errorf("searching for brand term %q matched nothing", brandTerm)
	}
	for _, it := range res.Items {
		if !containsFold(it.Name+" "+it.Brand+" "+it.Summary+" "+specsText(it), brandTerm) {
			t.Errorf("%s matched %q without containing the term", it.Slug, brandTerm)
		}
	}

	// A term that appears nowhere matches nothing.
	none, err := svc.Products(context.Background(), mustFilters(t, "q=zzqxnotaterm"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if none.Total != 0 || len(none.Items) != 0 {
		t.Errorf("nonsense search matched %d products", none.Total)
	}
}

func TestSearchEscapesWildcardCharacters(t *testing.T) {
	svc := newTestService(t)
	all := listAll(t, svc, "per_page=48")
	if len(all) == 0 {
		t.Fatal("no products")
	}

	// "%" and "_" are LIKE wildcards. They must be matched literally, which
	// means a search for them can only hit products that really contain the
	// character - never the whole catalogue, and never a product whose only
	// "match" comes from a wildcard expansion.
	for _, needle := range []string{"%", "_", "\\%"} {
		f, err := ParseFilters(url.Values{"q": []string{needle}})
		if err != nil {
			t.Fatalf("ParseFilters(q=%s): %v", needle, err)
		}
		res, err := svc.Products(context.Background(), f)
		if err != nil {
			t.Fatalf("Products(q=%s): %v", needle, err)
		}
		if res.Total == len(all) {
			t.Errorf("search for %q matched the whole catalogue (%d)", needle, res.Total)
			continue
		}
		for _, it := range res.Items {
			hay := strings.Join([]string{it.Name, it.Brand, it.Summary, it.Description, specsText(it)}, " ")
			if !strings.Contains(hay, needle) {
				t.Errorf("%s matched the literal %q without containing it (wildcard leak)", it.Slug, needle)
			}
		}
	}
}

func specsText(it Item) string {
	var b strings.Builder
	for _, s := range it.Specs {
		b.WriteString(s.Key + " " + s.Value + " ")
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Relevance
// ---------------------------------------------------------------------------

func TestSearchRelevanceRanksExactNameFirst(t *testing.T) {
	svc := newTestService(t)
	res, err := svc.Products(context.Background(), mustFilters(t, "q=halo&sort=relevance"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if len(res.Items) < 2 {
		t.Fatalf("expected several 'halo' matches, got %d", len(res.Items))
	}
	// The first hit must have "Halo" in its name.
	if !containsFold(res.Items[0].Name, "halo") {
		t.Errorf("top relevance hit %q does not contain the query in its name", res.Items[0].Name)
	}
	// Relevance scores must be non-increasing.
	for i := 1; i < len(res.Items); i++ {
		if res.Items[i-1].Relevance == nil || res.Items[i].Relevance == nil {
			continue
		}
		if *res.Items[i-1].Relevance < *res.Items[i].Relevance {
			t.Errorf("relevance not descending at position %d: %v then %v",
				i, *res.Items[i-1].Relevance, *res.Items[i].Relevance)
		}
	}
}

func TestSearchRelevanceFavoursNameOverDescription(t *testing.T) {
	svc := newTestService(t)
	// Insert a product whose only mention of the term is the long description.
	ctx := context.Background()
	cat, err := svc.Store().GetCategoryBySlug(ctx, "audio")
	if err != nil {
		t.Fatalf("category: %v", err)
	}
	marker := "quantumfluxwidget"
	_, err = svc.Store().CreateProduct(ctx, store.ProductInput{
		Slug: "test-quantum-flux", SKU: "TST-QF-1", Name: "Test Quantum Widget",
		Brand: "Testlab", CategoryID: cat.ID, Summary: "A widget with a long story.",
		DescriptionMD: "Buried deep in the prose is the term " + marker + ".",
		PriceCents:    1000, Stock: 5, Rating: 4.9, ReviewCount: 500, IsPublished: true,
		ImageSpec: `{"palette":["#0B0F1A","#16213E","#7DD3FC"],"glyph":"device"}`,
	})
	if err != nil {
		t.Fatalf("create product: %v", err)
	}
	// And a second one that mentions it in the name.
	_, err = svc.Store().CreateProduct(ctx, store.ProductInput{
		Slug: "test-quantumfluxwidget-x", SKU: "TST-QF-2", Name: "QuantumFluxWidget Deluxe",
		Brand: "Testlab", CategoryID: cat.ID, Summary: "Name match.",
		DescriptionMD: "Nothing else.", PriceCents: 2000, Stock: 5, Rating: 4.0,
		ReviewCount: 1, IsPublished: true,
		ImageSpec: `{"palette":["#0B0F1A","#16213E","#7DD3FC"],"glyph":"device"}`,
	})
	if err != nil {
		t.Fatalf("create product: %v", err)
	}

	res, err := svc.Products(ctx, mustFilters(t, "q="+marker+"&sort=relevance"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("expected 2 matches, got %d (%v)", len(res.Items), slugsOf(res.Items))
	}
	if res.Items[0].Slug != "test-quantumfluxwidget-x" {
		t.Errorf("name match ranked %q first, want the name match", res.Items[0].Slug)
	}
	if res.Items[0].Relevance == nil || res.Items[1].Relevance == nil {
		t.Fatal("relevance scores missing")
	}
	if *res.Items[0].Relevance <= *res.Items[1].Relevance {
		t.Errorf("name match scored %.1f, description match %.1f",
			*res.Items[0].Relevance, *res.Items[1].Relevance)
	}
}

// ---------------------------------------------------------------------------
// Sorting
// ---------------------------------------------------------------------------

func TestSortingOrders(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	t.Run("price_asc", func(t *testing.T) {
		items := listAll(t, svc, "sort=price_asc&per_page=48")
		assertMonotonic(t, items, func(a, b Item) bool { return a.PriceCents <= b.PriceCents }, "price_asc")
	})
	t.Run("price_desc", func(t *testing.T) {
		items := listAll(t, svc, "sort=price_desc&per_page=48")
		assertMonotonic(t, items, func(a, b Item) bool { return a.PriceCents >= b.PriceCents }, "price_desc")
	})
	t.Run("rating", func(t *testing.T) {
		items := listAll(t, svc, "sort=rating&per_page=48")
		assertMonotonic(t, items, func(a, b Item) bool { return a.Rating >= b.Rating }, "rating")
	})
	t.Run("newest", func(t *testing.T) {
		items := listAll(t, svc, "sort=newest&per_page=48")
		assertMonotonic(t, items, func(a, b Item) bool { return !a.CreatedAt.Before(b.CreatedAt) }, "newest")
	})
	t.Run("relevance_without_query", func(t *testing.T) {
		res, err := svc.Products(ctx, mustFilters(t, "sort=relevance"))
		if err != nil {
			t.Fatalf("Products: %v", err)
		}
		// Without a query relevance degrades to featured-then-rating, which
		// must still be a stable, descending rating order within groups.
		for i := 1; i < len(res.Items); i++ {
			prev, cur := res.Items[i-1], res.Items[i]
			if !prev.Featured && cur.Featured {
				t.Errorf("featured product %q ranked after non-featured %q", cur.Slug, prev.Slug)
			}
		}
	})
}

func TestSortingRejectsUnknownSort(t *testing.T) {
	qs := url.Values{"sort": []string{"price; DROP TABLE products"}}
	_, err := ParseFilters(qs)
	if err == nil {
		t.Fatal("expected an error for an unknown sort")
	}
	v, ok := asValidation(err)
	if !ok || v.Param != "sort" {
		t.Errorf("err = %v (%T), want a validation error on param sort", err, err)
	}
}

// ---------------------------------------------------------------------------
// Pagination
// ---------------------------------------------------------------------------

func TestPaginationBoundaries(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	first, err := svc.Products(ctx, mustFilters(t, "per_page=5&page=1&sort=price_asc"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if first.Page != 1 || first.PerPage != 5 || len(first.Items) != 5 {
		t.Fatalf("page 1 = %+v (items %d)", first, len(first.Items))
	}
	if first.TotalPages == 0 {
		t.Fatal("total pages should be positive")
	}

	second, err := svc.Products(ctx, mustFilters(t, "per_page=5&page=2&sort=price_asc"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if second.Page != 2 {
		t.Fatalf("page = %d, want 2", second.Page)
	}
	// Pages must not overlap.
	overlap := map[string]bool{}
	for _, it := range first.Items {
		overlap[it.Slug] = true
	}
	for _, it := range second.Items {
		if overlap[it.Slug] {
			t.Errorf("%s appears on both page 1 and page 2", it.Slug)
		}
	}

	last, err := svc.Products(ctx, mustFilters(t, "page=9999&per_page=5"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if len(last.Items) != 0 {
		t.Errorf("page beyond the end returned %d items", len(last.Items))
	}
	if last.Total != first.Total {
		t.Errorf("total changed between pages: %d vs %d", last.Total, first.Total)
	}
}

func TestPerPageCapAndDefaults(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	for _, q := range []string{"", "per_page=1", "per_page=" + itoa(MaxPerPage), "per_page=100000"} {
		res, err := svc.Products(ctx, mustFilters(t, q))
		if err != nil {
			t.Fatalf("Products(%q): %v", q, err)
		}
		if res.PerPage > MaxPerPage {
			t.Errorf("per_page %d exceeds the cap %d for query %q", res.PerPage, MaxPerPage, q)
		}
		if len(res.Items) > MaxPerPage {
			t.Errorf("query %q returned %d items", q, len(res.Items))
		}
	}

	// The cap is applied to the parsed filters too.
	f, err := ParseFilters(parseQuery("per_page=5000"))
	if err != nil {
		t.Fatalf("ParseFilters: %v", err)
	}
	if f.PerPage != MaxPerPage {
		t.Errorf("PerPage = %d, want the cap %d", f.PerPage, MaxPerPage)
	}
	// A zero per_page falls back to the default.
	f, err = ParseFilters(parseQuery("per_page=0"))
	if err == nil && f.PerPage != DefaultPerPage {
		t.Errorf("PerPage = %d, want the default %d", f.PerPage, DefaultPerPage)
	}
}

// ---------------------------------------------------------------------------
// Facets
// ---------------------------------------------------------------------------

func TestFacetCountsSumToResultCount(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	// Queries that do not constrain the faceted dimensions: every facet
	// describes the same set, so each dimension must sum to the result count.
	for _, q := range []string{"", "in_stock=true", "featured=true", "min_rating=3"} {
		res, err := svc.Products(ctx, mustFilters(t, q))
		if err != nil {
			t.Fatalf("Products(%q): %v", q, err)
		}
		if res.Total == 0 {
			continue
		}
		assertFacetSums(t, q, res)
	}

	// A category filter excludes itself from the category facet, so the brand
	// and price facets still describe exactly the returned set while the
	// category facet keeps offering every category.
	catQuery := "category=audio"
	res, err := svc.Products(ctx, mustFilters(t, catQuery))
	if err != nil {
		t.Fatalf("Products(%q): %v", catQuery, err)
	}
	assertFacetSumsExcept(t, catQuery, res, "categories")
	if len(res.Facets.Categories) < 2 {
		t.Errorf("category facet collapsed to %d values while a category is selected",
			len(res.Facets.Categories))
	}

	// A price window behaves the same way for the price dimension.
	priceQuery := "min_price=10000&max_price=40000"
	res, err = svc.Products(ctx, mustFilters(t, priceQuery))
	if err != nil {
		t.Fatalf("Products(%q): %v", priceQuery, err)
	}
	assertFacetSumsExcept(t, priceQuery, res, "prices")
}

// assertFacetSums checks that each facet dimension accounts for every result.
func assertFacetSums(t *testing.T, query string, res *Result) {
	t.Helper()
	assertFacetSumsExcept(t, query, res, "")
}

// assertFacetSumsExcept checks the facet sums, skipping the named dimension
// (which is computed without its own filter by design).
func assertFacetSumsExcept(t *testing.T, query string, res *Result, skip string) {
	t.Helper()
	sum := func(vals []int) int {
		total := 0
		for _, v := range vals {
			total += v
		}
		return total
	}
	cats := make([]int, 0, len(res.Facets.Categories))
	for _, f := range res.Facets.Categories {
		cats = append(cats, f.Count)
		if f.Count <= 0 {
			t.Errorf("query %q: category %q has count %d", query, f.Value, f.Count)
		}
	}
	brands := make([]int, 0, len(res.Facets.Brands))
	for _, f := range res.Facets.Brands {
		brands = append(brands, f.Count)
	}
	prices := make([]int, 0, len(res.Facets.Prices))
	for _, f := range res.Facets.Prices {
		prices = append(prices, f.Count)
		if f.MinCents > f.MaxCents && f.MaxCents >= 0 {
			t.Errorf("query %q: bucket %s has min %d > max %d", query, f.Label, f.MinCents, f.MaxCents)
		}
	}
	if skip != "categories" && sum(cats) != res.Total {
		t.Errorf("query %q: category facet sums to %d, want %d", query, sum(cats), res.Total)
	}
	if skip != "brands" && sum(brands) != res.Total {
		t.Errorf("query %q: brand facet sums to %d, want %d", query, sum(brands), res.Total)
	}
	if skip != "prices" && sum(prices) != res.Total {
		t.Errorf("query %q: price facet sums to %d, want %d", query, sum(prices), res.Total)
	}
}

func TestFacetSelectionMarksActiveValues(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	res, err := svc.Products(ctx, mustFilters(t, "category=audio&brand=Auric%20Audio"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	cats, brands := 0, 0
	for _, f := range res.Facets.Categories {
		if f.Selected {
			cats++
			if f.Value != "audio" {
				t.Errorf("category %q marked selected but only audio was requested", f.Value)
			}
		}
	}
	for _, f := range res.Facets.Brands {
		if f.Selected {
			brands++
			if !strings.EqualFold(f.Value, "Auric Audio") {
				t.Errorf("brand %q marked selected but only Auric Audio was requested", f.Value)
			}
		}
	}
	if cats != 1 {
		t.Errorf("selected categories = %d, want 1", cats)
	}
	if brands != 1 {
		t.Errorf("selected brands = %d, want 1", brands)
	}
	// Selecting a category must not hide the other categories' counts.
	if len(res.Facets.Categories) < 1 {
		t.Error("category facet is empty while a category is selected")
	}
}

func TestPriceBucketsCoverTheRange(t *testing.T) {
	edges := bucketEdges(9_99, 199_999, 6)
	if len(edges) < 2 {
		t.Fatalf("edges = %v", edges)
	}
	if edges[0] > 999 {
		t.Errorf("first edge %d is above the cheapest product", edges[0])
	}
	if bucketUpper(edges, len(edges)-1) != -1 {
		t.Error("the last bucket must be unbounded above")
	}
	for i := 1; i < len(edges); i++ {
		if edges[i] <= edges[i-1] {
			t.Errorf("edges not increasing at %d: %v", i, edges)
		}
	}
	// Every observed price falls in exactly one bucket.
	for _, p := range []int64{999, 5_000, 34_900, 199_999} {
		matches := 0
		for i := range edges {
			lo, hi := edges[i], bucketUpper(edges, i)
			if p >= lo && (hi < 0 || p <= hi) {
				matches++
			}
		}
		if matches != 1 {
			t.Errorf("price %d matches %d buckets %v", p, matches, edges)
		}
	}
}

// ---------------------------------------------------------------------------
// Validation
// ---------------------------------------------------------------------------

func TestInvalidParametersAreRejected(t *testing.T) {
	cases := []struct{ query, param string }{
		{"category=Bad%20Slug", "category"},
		{"category=audio%27%3BDROP%20TABLE%20products", "category"},
		{"brand=", "brand"},
		{"brand=" + strings.Repeat("x", 60), "brand"},
		{"min_price=-5", "min_price"},
		{"min_price=abc", "min_price"},
		{"max_price=notanumber", "max_price"},
		{"page=0", "page"},
		{"page=-1", "page"},
		{"page=abc", "page"},
		{"per_page=abc", "per_page"},
		{"per_page=-3", "per_page"},
		{"in_stock=maybe", "in_stock"},
		{"featured=sure", "featured"},
		{"min_rating=9", "min_rating"},
		{"min_rating=abc", "min_rating"},
		{"sort=cheap", "sort"},
		{"q=" + strings.Repeat("a", MaxSearchLength+1), "q"},
	}
	for _, c := range cases {
		_, err := ParseFilters(parseQuery(c.query))
		if err == nil {
			t.Errorf("query %q was accepted", c.query)
			continue
		}
		v, ok := asValidation(err)
		if !ok {
			t.Errorf("query %q: err = %v (%T), want *ValidationError", c.query, err, err)
			continue
		}
		if v.Param != c.param {
			t.Errorf("query %q: error param = %q, want %q", c.query, v.Param, c.param)
		}
		if statusFor(err) != 400 {
			t.Errorf("query %q: status %d, want 400", c.query, statusFor(err))
		}
	}
}

func TestInvertedPriceRangeRejected(t *testing.T) {
	_, err := ParseFilters(parseQuery("min_price=50000&max_price=100"))
	if err == nil {
		t.Fatal("inverted range accepted")
	}
	if statusFor(err) != 400 {
		t.Errorf("status = %d, want 400", statusFor(err))
	}
}

// ---------------------------------------------------------------------------
// Single product, related products, categories
// ---------------------------------------------------------------------------

func TestProductBySlug(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	all := listAll(t, svc, "per_page=48")

	item, err := svc.Product(ctx, all[0].Slug)
	if err != nil {
		t.Fatalf("Product(%s): %v", all[0].Slug, err)
	}
	if item.Slug != all[0].Slug || item.Name != all[0].Name || item.PriceCents != all[0].PriceCents {
		t.Errorf("detail mismatch: %+v vs %+v", item, all[0])
	}
	if item.Price == "" || !strings.HasPrefix(item.Price, "$") {
		t.Errorf("price display = %q", item.Price)
	}
	if item.URL != "/product/"+item.Slug || item.Image == "" {
		t.Errorf("urls not populated: %+v", item)
	}

	_, err = svc.Product(ctx, "no-such-product")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown slug err = %v, want ErrNotFound", err)
	}
	if statusFor(err) != 404 {
		t.Errorf("status for unknown slug = %d, want 404", statusFor(err))
	}
	if _, err := svc.Product(ctx, "Bad Slug!"); !asValidationIs(err) {
		t.Errorf("invalid slug err = %v, want a validation error", err)
	}
}

func TestUnpublishedProductsAreInvisible(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	st := svc.Store()

	cat, err := st.GetCategoryBySlug(ctx, "audio")
	if err != nil {
		t.Fatalf("category: %v", err)
	}
	created, err := st.CreateProduct(ctx, store.ProductInput{
		Slug: "hidden-draft", SKU: "HID-1", Name: "Hidden Draft", Brand: "Testlab",
		CategoryID: cat.ID, Summary: "Not published", PriceCents: 100, Stock: 3,
		IsPublished: false, ImageSpec: `{"palette":["#0B0F1A","#16213E","#7DD3FC"],"glyph":"device"}`,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := svc.Product(ctx, created.Slug); !errors.Is(err, ErrNotFound) {
		t.Errorf("draft product is visible: err = %v", err)
	}
	res, err := svc.Products(ctx, mustFilters(t, "q=hidden%20draft"))
	if err != nil {
		t.Fatalf("Products: %v", err)
	}
	if res.Total != 0 {
		t.Errorf("draft product matched the search (%d)", res.Total)
	}

	// After publishing it appears, and after a soft delete it disappears again.
	if _, err := st.UpdateProduct(ctx, created.ID, store.ProductInput{
		Slug: created.Slug, SKU: created.SKU, Name: created.Name, Brand: created.Brand,
		CategoryID: cat.ID, Summary: "Now published", PriceCents: 100, Stock: 3,
		IsPublished: true, ImageSpec: `{"palette":["#0B0F1A","#16213E","#7DD3FC"],"glyph":"device"}`,
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if _, err := svc.Product(ctx, created.Slug); err != nil {
		t.Errorf("published product not visible: %v", err)
	}
	if err := st.SoftDeleteProduct(ctx, created.ID); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	if _, err := svc.Product(ctx, created.Slug); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted product still visible: %v", err)
	}
}

func TestRelatedExcludesSourceAndPrefersCategory(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	src, err := svc.Product(ctx, "auric-halo-x1-headphones")
	if err != nil {
		t.Fatalf("Product: %v", err)
	}
	related, err := svc.Related(ctx, src.Slug, 8)
	if err != nil {
		t.Fatalf("Related: %v", err)
	}
	if len(related) == 0 {
		t.Fatal("no related products")
	}
	for _, it := range related {
		if it.Slug == src.Slug {
			t.Error("related products include the source product")
		}
		if it.Category != src.Category && !strings.EqualFold(it.Brand, src.Brand) {
			t.Errorf("%s shares neither category nor brand with %s", it.Slug, src.Slug)
		}
	}
	// Same-category products come first.
	seenOther := false
	for _, it := range related {
		if it.Category != src.Category {
			seenOther = true
			continue
		}
		if seenOther {
			t.Errorf("category %q ranked after a cross-category product", it.Slug)
		}
	}
	// Ratings descend inside the same-category block.
	first := true
	var last float64
	for _, it := range related {
		if it.Category != src.Category {
			continue
		}
		if first {
			last, first = it.Rating, false
			continue
		}
		if it.Rating > last {
			t.Errorf("related ratings not descending: %.2f after %.2f", it.Rating, last)
		}
		last = it.Rating
	}

	if _, err := svc.Related(ctx, "does-not-exist", 4); !errors.Is(err, ErrNotFound) {
		t.Errorf("related for unknown slug: %v", err)
	}
}

func TestCategoriesListCounts(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	cats, err := svc.Categories(ctx)
	if err != nil {
		t.Fatalf("Categories: %v", err)
	}
	if len(cats) == 0 {
		t.Fatal("no categories")
	}
	total := 0
	for _, c := range cats {
		if c.Slug == "" || c.Name == "" || c.Image == "" {
			t.Errorf("incomplete category %+v", c)
		}
		total += c.ProductCount
	}
	all := listAll(t, svc, "per_page=48")
	if total != len(all) {
		t.Errorf("category counts sum to %d, catalogue holds %d published products", total, len(all))
	}

	single, err := svc.Category(ctx, "audio")
	if err != nil {
		t.Fatalf("Category: %v", err)
	}
	if single.Slug != "audio" || single.ProductCount == 0 {
		t.Errorf("category lookup = %+v", single)
	}
	if _, err := svc.Category(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown category err = %v", err)
	}
}

func TestCategoryProducts(t *testing.T) {
	svc := newTestService(t)
	res, err := svc.CategoryProducts(context.Background(), "audio", mustFilters(t, "per_page=48"))
	if err != nil {
		t.Fatalf("CategoryProducts: %v", err)
	}
	if res.Total == 0 {
		t.Fatal("audio has no products")
	}
	for _, it := range res.Items {
		if it.Category != "audio" {
			t.Errorf("%s is in %q", it.Slug, it.Category)
		}
	}
	if _, err := svc.CategoryProducts(context.Background(), "missing", mustFilters(t, "")); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown category err = %v", err)
	}
	if _, err := svc.CategoryProducts(context.Background(), "Bad", mustFilters(t, "")); !asValidationIs(err) {
		t.Errorf("invalid slug err = %v, want a validation error", err)
	}
}

// ---------------------------------------------------------------------------
// Suggestions
// ---------------------------------------------------------------------------

func TestSuggestRequiresTwoCharacters(t *testing.T) {
	svc := newTestService(t)
	for _, q := range []string{"", "a", " ", " h"} {
		out, err := svc.Suggest(context.Background(), q)
		if err != nil {
			t.Fatalf("Suggest(%q): %v", q, err)
		}
		if len(out) != 0 {
			t.Errorf("Suggest(%q) returned %d suggestions", q, len(out))
		}
	}
}

func TestSuggestReturnsTypedResults(t *testing.T) {
	svc := newTestService(t)
	out, err := svc.Suggest(context.Background(), "halo")
	if err != nil {
		t.Fatalf("Suggest: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("no suggestions for 'halo'")
	}
	var productSeen bool
	for _, s := range out {
		switch s.Type {
		case "product":
			productSeen = true
			if !containsFold(s.Label, "halo") && !containsFold(s.Sublabel, "halo") {
				t.Errorf("suggestion %q does not relate to the query", s.Label)
			}
			if s.URL == "" || s.Image == "" {
				t.Errorf("incomplete suggestion %+v", s)
			}
		case "category", "brand":
		default:
			t.Errorf("unknown suggestion type %q", s.Type)
		}
	}
	if !productSeen {
		t.Error("no product suggestions returned")
	}
}

func TestSuggestCacheServesRepeatQueries(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	// Prime the cache, then look at the counters.
	if _, err := svc.Suggest(ctx, "auric"); err != nil {
		t.Fatalf("Suggest: %v", err)
	}
	first := svc.SuggestStats()
	if _, err := svc.Suggest(ctx, "auric"); err != nil {
		t.Fatalf("Suggest: %v", err)
	}
	second := svc.SuggestStats()
	if second.Hits != first.Hits+1 {
		t.Errorf("cache hits %d -> %d, want +1", first.Hits, second.Hits)
	}

	// Concurrent duplicates collapse onto a single computation.
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _ = svc.Suggest(ctx, "vantiv")
		}()
	}
	close(start)
	wg.Wait()
	stats := svc.SuggestStats()
	if stats.Coalesced == 0 {
		t.Error("no concurrent duplicate was coalesced")
	}
}

// ---------------------------------------------------------------------------
// Analytics
// ---------------------------------------------------------------------------

func TestProductViewsAreRecorded(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	const views = 12
	// The demo dataset already carries browsing history, so the assertion is
	// on the delta this test causes rather than the absolute count.
	p0, err := svc.Store().GetProductBySlug(ctx, "auric-halo-x1-headphones")
	if err != nil {
		t.Fatalf("product: %v", err)
	}
	before, err := svc.Store().ProductViewCount(ctx, p0.ID)
	if err != nil {
		t.Fatalf("baseline view count: %v", err)
	}
	for i := 0; i < views; i++ {
		if _, err := svc.Product(ctx, "auric-halo-x1-headphones"); err != nil {
			t.Fatalf("Product: %v", err)
		}
	}
	if err := svc.FlushViews(ctx); err != nil {
		t.Fatalf("FlushViews: %v", err)
	}
	p, err := svc.Store().GetProductBySlug(ctx, "auric-halo-x1-headphones")
	if err != nil {
		t.Fatalf("product: %v", err)
	}
	if p.ID != p0.ID {
		t.Fatalf("product id changed from %d to %d", p0.ID, p.ID)
	}
	n, err := svc.Store().ProductViewCount(ctx, p.ID)
	if err != nil {
		t.Fatalf("view count: %v", err)
	}
	if n-before != views {
		t.Errorf("recorded %d views, want %d", n-before, views)
	}
	stats := svc.ViewStats()
	if stats.Accepted != views || stats.Dropped != 0 || stats.Errors != 0 ||
		stats.Recorded != views || stats.Pending != 0 {
		t.Errorf("recorder stats = %+v, want %d accepted and recorded", stats, views)
	}
}

func TestViewRecorderNeverBlocksTheRequest(t *testing.T) {
	svc := New(newTestStore(t), WithViewRecorder(2, time.Hour, 1))
	t.Cleanup(func() { _ = svc.Close() })

	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx := context.Background()
		for i := 0; i < 500; i++ {
			if _, err := svc.Product(ctx, "auric-halo-x1-headphones"); err != nil {
				t.Errorf("Product: %v", err)
				return
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("recording views blocked the request path")
	}
	stats := svc.ViewStats()
	if stats.Dropped == 0 {
		t.Errorf("expected drops with a tiny buffer, stats = %+v", stats)
	}
	if stats.Accepted+stats.Dropped != 500 {
		t.Errorf("accepted %d + dropped %d != 500", stats.Accepted, stats.Dropped)
	}
}

// ---------------------------------------------------------------------------
// Concurrency
// ---------------------------------------------------------------------------

func TestConcurrentCatalogReads(t *testing.T) {
	svc := newTestService(t)
	queries := []string{
		"", "category=audio", "brand=Auric%20Audio", "q=halo&sort=relevance",
		"sort=price_asc&per_page=5", "in_stock=true&min_rating=4",
		"featured=true&sort=rating", "min_price=10000&max_price=1000000",
	}

	var wg sync.WaitGroup
	errs := make(chan error, 200)
	start := make(chan struct{})
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ctx := context.Background()
			q := queries[i%len(queries)]
			for j := 0; j < 5; j++ {
				f, err := ParseFilters(parseQuery(q))
				if err != nil {
					errs <- err
					return
				}
				if _, err := svc.Products(ctx, f); err != nil {
					errs <- err
					return
				}
				if _, err := svc.Categories(ctx); err != nil {
					errs <- err
					return
				}
				if _, err := svc.Suggest(ctx, "aur"); err != nil {
					errs <- err
					return
				}
				if _, err := svc.Product(ctx, "auric-halo-x1-headphones"); err != nil {
					errs <- err
					return
				}
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent request failed: %v", err)
	}

	// Every view must eventually land in the database.
	if err := svc.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	stats := svc.ViewStats()
	if stats.Pending != 0 {
		t.Errorf("views still pending after close: %+v", stats)
	}
}

// assertMonotonic checks that a sorted result actually satisfies the ordering
// predicate for every adjacent pair.
func assertMonotonic(t *testing.T, items []Item, ok func(a, b Item) bool, name string) {
	t.Helper()
	for i := 1; i < len(items); i++ {
		if !ok(items[i-1], items[i]) {
			t.Errorf("%s violated between %q (%v) and %q (%v)",
				name, items[i-1].Slug, items[i-1], items[i].Slug, items[i])
			break
		}
	}
	if len(items) < 2 {
		t.Errorf("%s: only %d items, ordering cannot be verified", name, len(items))
	}
}
