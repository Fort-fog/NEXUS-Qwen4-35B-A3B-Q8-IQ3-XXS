package catalog

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Pagination and validation limits. They are deliberately small: the
// storefront grid shows a page at a time and a huge page size is a cheap
// denial-of-service vector.
const (
	DefaultPerPage  = 24
	MaxPerPage      = 48
	MaxPage         = 100000
	MaxSearchLength = 64
	MaxPriceCents   = 100_000_000 // $1,000,000
	MaxBrands       = 12
	MaxSlugLength   = 80
	SuggestMinChars = 2
)

// slugPattern accepts storefront slugs: lower-case words joined by single
// hyphens. Categories, products and image subjects all use it.
var slugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// brandPattern accepts brand names as they appear in URLs (/img/brand/...).
var brandPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 .,&'+()-]{0,39}$`)

// Sort identifies a result ordering. Only these values are accepted; anything
// else is rejected instead of being interpolated into SQL.
type Sort string

// The supported orderings.
const (
	SortRelevance Sort = "relevance"
	SortPriceAsc  Sort = "price_asc"
	SortPriceDesc Sort = "price_desc"
	SortNewest    Sort = "newest"
	SortRating    Sort = "rating"
)

// Sorts is the whitelist, in the order the filter UI offers them.
var Sorts = []Sort{SortRelevance, SortPriceAsc, SortPriceDesc, SortNewest, SortRating}

// Valid reports whether s is a supported ordering.
func (s Sort) Valid() bool {
	for _, v := range Sorts {
		if v == s {
			return true
		}
	}
	return false
}

// Filters is a validated catalog query.
type Filters struct {
	// Search is the free-text query (name, brand, summary, specs, category).
	Search string
	// CategorySlug restricts results to one category.
	CategorySlug string
	// Brands restricts results to any of these brands.
	Brands []string
	// MinPriceCents and MaxPriceCents bound the price window (inclusive).
	MinPriceCents *int64
	MaxPriceCents *int64
	// InStock keeps only products with stock > 0.
	InStock bool
	// MinRating keeps products rated at or above this value.
	MinRating float64
	// Featured keeps only featured products.
	Featured bool
	// Sort is the ordering; SortNewest is the default.
	Sort Sort
	// Page is 1-based.
	Page int
	// PerPage is capped at MaxPerPage.
	PerPage int
}

// HasSearch reports whether a free-text query is present.
func (f Filters) HasSearch() bool { return strings.TrimSpace(f.Search) != "" }

// normalized fills in the defaults; ParseFilters already applies them, this
// protects direct callers.
func (f Filters) normalized() Filters {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PerPage < 1 {
		f.PerPage = DefaultPerPage
	}
	if f.PerPage > MaxPerPage {
		f.PerPage = MaxPerPage
	}
	if !f.Sort.Valid() {
		if f.HasSearch() {
			f.Sort = SortRelevance
		} else {
			f.Sort = SortNewest
		}
	}
	f.Search = strings.TrimSpace(f.Search)
	return f
}

// searchTerms splits the free-text query into lower-case terms.
func (f Filters) searchTerms() []string {
	raw := strings.Fields(strings.ToLower(f.Search))
	if len(raw) > 8 {
		raw = raw[:8]
	}
	return raw
}

// ParseFilters validates and normalises a query string. Every problem is
// reported as a *ValidationError naming the offending parameter, which the web
// layer turns into a 400 response.
func ParseFilters(qs url.Values) (Filters, error) {
	var f Filters

	if v := firstNonEmpty(qs, "q", "search"); v != "" {
		if len(v) > MaxSearchLength {
			return f, invalid("q", "must be at most %d characters", MaxSearchLength)
		}
		f.Search = strings.TrimSpace(v)
	}

	if v := firstNonEmpty(qs, "category", "category_slug"); v != "" {
		if !validSlug(v) {
			return f, invalid("category", "must match %s", slugPattern.String())
		}
		f.CategorySlug = v
	}

	brands, err := parseBrands(qs)
	if err != nil {
		return f, err
	}
	f.Brands = brands

	minPrice, maxPrice, err := parsePriceRange(qs)
	if err != nil {
		return f, err
	}
	f.MinPriceCents, f.MaxPriceCents = minPrice, maxPrice

	if v := qs.Get("in_stock"); v != "" {
		b, ok := parseBool(v)
		if !ok {
			return f, invalid("in_stock", "must be a boolean")
		}
		f.InStock = b
	}
	if v := qs.Get("featured"); v != "" {
		b, ok := parseBool(v)
		if !ok {
			return f, invalid("featured", "must be a boolean")
		}
		f.Featured = b
	}
	if v := qs.Get("min_rating"); v != "" {
		rating, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return f, invalid("min_rating", "must be a number between 0 and 5")
		}
		if rating < 0 || rating > 5 {
			return f, invalid("min_rating", "must be between 0 and 5")
		}
		f.MinRating = rating
	}

	sortParam := strings.ToLower(strings.TrimSpace(qs.Get("sort")))
	if sortParam != "" {
		s := Sort(sortParam)
		if !s.Valid() {
			return f, invalid("sort", "must be one of: %s", sortNames())
		}
		f.Sort = s
	}

	if v := qs.Get("page"); v != "" {
		page, err := strconv.Atoi(v)
		if err != nil {
			return f, invalid("page", "must be an integer")
		}
		if page < 1 || page > MaxPage {
			return f, invalid("page", "must be between 1 and %d", MaxPage)
		}
		f.Page = page
	}

	if v := qs.Get("per_page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return f, invalid("per_page", "must be an integer")
		}
		if n < 1 {
			return f, invalid("per_page", "must be at least 1")
		}
		// Oversized page sizes are clamped to the cap rather than rejected:
		// a stale bookmark must not produce an error page.
		if n > MaxPerPage {
			n = MaxPerPage
		}
		f.PerPage = n
	}

	return f.normalized(), nil
}

func parseBrands(qs url.Values) ([]string, error) {
	raw := qs["brand"]
	if len(raw) == 0 {
		if v := qs.Get("brands"); v != "" {
			raw = splitList(v)
		}
	}
	if len(qs["brand"]) > 0 || qs.Get("brands") != "" {
		// An explicitly empty brand parameter means the client sent a control
		// with no value; reject it instead of silently ignoring the filter.
		for _, v := range raw {
			if strings.TrimSpace(v) == "" {
				return nil, invalid("brand", "must not be empty")
			}
		}
		if len(raw) == 0 {
			return nil, invalid("brand", "must not be empty")
		}
	}
	if len(raw) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, b := range raw {
		for _, part := range splitList(b) {
			if !brandPattern.MatchString(part) {
				return nil, invalid("brand", "must match %s", brandPattern.String())
			}
			key := strings.ToLower(part)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, part)
			if len(out) > MaxBrands {
				return nil, invalid("brand", "at most %d brands may be selected", MaxBrands)
			}
		}
	}
	return out, nil
}

func parsePriceRange(qs url.Values) (min, max *int64, err error) {
	read := func(names ...string) (*int64, error) {
		v := firstNonEmpty(qs, names...)
		if v == "" {
			return nil, nil
		}
		n, perr := strconv.ParseInt(v, 10, 64)
		if perr != nil {
			return nil, invalid(names[0], "must be an integer number of cents")
		}
		if n < 0 {
			return nil, invalid(names[0], "must not be negative")
		}
		if n > MaxPriceCents {
			return nil, invalid(names[0], "must be at most %d cents", MaxPriceCents)
		}
		return &n, nil
	}
	var perr error
	if min, perr = read("min_price", "min"); perr != nil {
		return nil, nil, perr
	}
	if max, perr = read("max_price", "max"); perr != nil {
		return nil, nil, perr
	}
	if min != nil && max != nil && *min > *max {
		return nil, nil, invalid("min_price", "must not exceed max_price")
	}
	return min, max, nil
}

// firstNonEmpty returns the first non-empty value among the given keys.
func firstNonEmpty(qs url.Values, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(qs.Get(k)); v != "" {
			return v
		}
	}
	return ""
}

// splitList splits a comma-separated parameter.
func splitList(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseBool accepts the usual boolean spellings; ok is false when the value is
// not a boolean at all.
func parseBool(v string) (b bool, ok bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "t", "true", "yes", "y", "on":
		return true, true
	case "0", "f", "false", "no", "n", "off":
		return false, true
	default:
		return false, false
	}
}

func validSlug(s string) bool {
	return len(s) <= MaxSlugLength && slugPattern.MatchString(s)
}

// ValidSlug reports whether s is an acceptable storefront slug.
func ValidSlug(s string) bool { return validSlug(s) }

func sortNames() string {
	names := make([]string, 0, len(Sorts))
	for _, s := range Sorts {
		names = append(names, string(s))
	}
	return strings.Join(names, ", ")
}
