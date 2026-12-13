package catalog

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"nexus/internal/store"
)

// Spec is one ordered key/value technical specification of a product.
type Spec struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Item is the storefront representation of a product. Monetary values are
// integer cents plus a pre-formatted display string, so templates never do
// float arithmetic with money.
type Item struct {
	Slug           string    `json:"slug"`
	SKU            string    `json:"sku"`
	Name           string    `json:"name"`
	Brand          string    `json:"brand"`
	Category       string    `json:"category"`
	CategoryName   string    `json:"category_name"`
	Summary        string    `json:"summary"`
	Description    string    `json:"description,omitempty"`
	PriceCents     int64     `json:"price_cents"`
	Price          string    `json:"price"`
	CompareAtCents *int64    `json:"compare_at_cents,omitempty"`
	CompareAt      string    `json:"compare_at,omitempty"`
	Currency       string    `json:"currency"`
	Stock          int       `json:"stock"`
	InStock        bool      `json:"in_stock"`
	LowStock       bool      `json:"low_stock"`
	Rating         float64   `json:"rating"`
	ReviewCount    int       `json:"review_count"`
	Featured       bool      `json:"featured"`
	Specs          []Spec    `json:"specs"`
	Tags           []string  `json:"tags"`
	Image          string    `json:"image"`
	BrandImage     string    `json:"brand_image"`
	CategoryImage  string    `json:"category_image"`
	URL            string    `json:"url"`
	Relevance      *float64  `json:"relevance,omitempty"`
	CreatedAt      time.Time `json:"created_at"`

	id int64 // internal: analytics and artwork seeds; not part of the API
}

// ID returns the internal product id, used for analytics. It is never
// serialised, so the public API only ever exposes slugs.
func (i *Item) ID() int64 { return i.id }

// CategoryView is a category as presented by the storefront.
type CategoryView struct {
	Slug         string    `json:"slug"`
	Name         string    `json:"name"`
	Tagline      string    `json:"tagline"`
	Description  string    `json:"description"`
	ProductCount int       `json:"product_count"`
	Image        string    `json:"image"`
	SortOrder    int       `json:"sort_order"`
	CreatedAt    time.Time `json:"created_at"`
}

// FacetValue is one selectable filter value with its result count.
type FacetValue struct {
	Value    string `json:"value"`
	Label    string `json:"label"`
	Count    int    `json:"count"`
	Selected bool   `json:"selected"`
}

// PriceFacet is one price bucket. MinCents is inclusive, MaxCents inclusive
// for the top bucket only (which is unbounded above).
type PriceFacet struct {
	Value    string `json:"value"`
	Label    string `json:"label"`
	MinCents int64  `json:"min_cents"`
	MaxCents int64  `json:"max_cents"`
	Count    int    `json:"count"`
	Selected bool   `json:"selected"`
}

// Facets powers the filter sidebar. Counts are computed with every filter
// except the facet's own dimension applied, so selecting a value never makes
// the other values of its own list disappear.
type Facets struct {
	Categories []FacetValue `json:"categories"`
	Brands     []FacetValue `json:"brands"`
	Prices     []PriceFacet `json:"prices"`
	// PriceMinCents and PriceMaxCents bound the price range the buckets were
	// derived from. The last bucket is open ended (MaxCents -1), so a slider
	// that has to submit a concrete upper bound needs the real span.
	PriceMinCents int64 `json:"price_min_cents"`
	PriceMaxCents int64 `json:"price_max_cents"`
	Total         int   `json:"total"`
}

// Result is one page of catalog results.
type Result struct {
	Items      []Item `json:"items"`
	Total      int    `json:"total"`
	Page       int    `json:"page"`
	PerPage    int    `json:"per_page"`
	TotalPages int    `json:"total_pages"`
	Sort       string `json:"sort"`
	Search     string `json:"search,omitempty"`
	Facets     Facets `json:"facets"`
}

// Suggestion is one typeahead entry.
type Suggestion struct {
	Type     string `json:"type"` // product | category | brand
	Label    string `json:"label"`
	Sublabel string `json:"sublabel,omitempty"`
	Slug     string `json:"slug,omitempty"`
	URL      string `json:"url,omitempty"`
	Image    string `json:"image,omitempty"`
}

// productImageURL, categoryImageURL, brandImageURL and productURL are the
// public routes the storefront links to.
func productURL(slug string) string       { return "/product/" + slug }
func productImageURL(slug string) string  { return "/img/product/" + slug + ".svg" }
func categoryImageURL(slug string) string { return "/img/category/" + slug + ".svg" }
func brandImageURL(brand string) string {
	return "/img/brand/" + urlEscapePath(brand) + ".svg"
}

// urlEscapePath percent-encodes a path segment (brands contain spaces).
func urlEscapePath(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteString(fmt.Sprintf("%%%02X", c))
	}
	return b.String()
}

// toProduct maps a store product onto the storefront item.
func toProduct(p *store.Product) Item {
	it := Item{
		id:            p.ID,
		Slug:          p.Slug,
		SKU:           p.SKU,
		Name:          p.Name,
		Brand:         p.Brand,
		Category:      p.CategorySlug,
		CategoryName:  p.CategoryName,
		Summary:       p.Summary,
		Description:   p.DescriptionMD,
		PriceCents:    p.PriceCents,
		Price:         formatMoney(p.PriceCents, p.Currency),
		Currency:      p.Currency,
		Stock:         p.Stock,
		InStock:       p.Stock > 0,
		LowStock:      p.Stock > 0 && p.Stock <= p.LowStockThreshold,
		Rating:        p.Rating,
		ReviewCount:   p.ReviewCount,
		Featured:      p.IsFeatured,
		Specs:         parseSpecs(p.SpecsJSON),
		Tags:          deriveTags(p),
		Image:         productImageURL(p.Slug),
		BrandImage:    brandImageURL(p.Brand),
		CategoryImage: categoryImageURL(p.CategorySlug),
		URL:           productURL(p.Slug),
		CreatedAt:     p.CreatedAt,
	}
	if p.CompareAtPriceCents != nil && *p.CompareAtPriceCents > p.PriceCents {
		it.CompareAtCents = p.CompareAtPriceCents
		it.CompareAt = formatMoney(*p.CompareAtPriceCents, p.Currency)
	}
	return it
}

// toCategory maps a stored category and its product count.
func toCategory(c *store.Category, count int) CategoryView {
	return CategoryView{
		Slug:         c.Slug,
		Name:         c.Name,
		Tagline:      c.Tagline,
		Description:  c.Description,
		ProductCount: count,
		Image:        categoryImageURL(c.Slug),
		SortOrder:    c.SortOrder,
		CreatedAt:    c.CreatedAt,
	}
}

// deriveTags builds the search chips for a product. The schema has no tags
// column, so tags are derived from the brand, the category and the artwork
// glyph - all of which are also part of the free-text search surface.
func deriveTags(p *store.Product) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	add(p.Brand)
	add(p.CategoryName)
	if spec, err := store.ParseImageSpec(p.ImageSpec); err == nil {
		add(strings.ReplaceAll(spec.Glyph, "-", " "))
	}
	if p.IsFeatured {
		add("featured")
	}
	return out
}

// parseSpecs decodes a specs_json object, preserving the key order of the
// stored document (Go's encoding/json sorts map keys, so the file order is
// stable and meaningful).
func parseSpecs(raw string) []Spec {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil
	}
	var out []Spec
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return out
		}
		key, ok := ktok.(string)
		if !ok {
			return out
		}
		var val string
		if err := dec.Decode(&val); err != nil {
			// Non-string values are still useful: decode loosely.
			var loose any
			if err2 := decodeAny(dec, &loose); err2 != nil {
				continue
			}
			val = stringify(loose)
		}
		out = append(out, Spec{Key: key, Value: val})
	}
	return out
}

func decodeAny(dec *json.Decoder, v *any) error { return dec.Decode(v) }

// stringify renders a decoded JSON value as a display string.
func stringify(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	case []any:
		parts := make([]string, 0, len(t))
		for _, e := range t {
			parts = append(parts, stringify(e))
		}
		return strings.Join(parts, ", ")
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprint(t)
		}
		return string(b)
	}
}

// formatMoney renders integer cents as a display string. No floating point is
// involved: the cents are split and grouped by hand.
func formatMoney(cents int64, currency string) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	whole, frac := cents/100, cents%100
	grouped := groupDigits(strconv.FormatInt(whole, 10))
	return currencySymbol(currency) + sign + grouped + "." + pad2(frac)
}

func currencySymbol(currency string) string {
	switch strings.ToUpper(strings.TrimSpace(currency)) {
	case "", "USD":
		return "$"
	case "EUR":
		return "\u20ac"
	case "GBP":
		return "\u00a3"
	case "CHF":
		return "CHF "
	case "JPY":
		return "\u00a5"
	default:
		return strings.ToUpper(currency) + " "
	}
}

// groupDigits inserts thousands separators.
func groupDigits(s string) string {
	if len(s) <= 3 {
		return s
	}
	var parts []string
	for len(s) > 3 {
		parts = append([]string{s[len(s)-3:]}, parts...)
		s = s[:len(s)-3]
	}
	if s != "" {
		parts = append([]string{s}, parts...)
	}
	return strings.Join(parts, ",")
}

func pad2(n int64) string {
	if n < 10 {
		return "0" + strconv.FormatInt(n, 10)
	}
	return strconv.FormatInt(n, 10)
}

// sortFacetValues orders facet values by count (descending) then label.
func sortFacetValues(v []FacetValue) {
	sort.SliceStable(v, func(i, j int) bool {
		if v[i].Count != v[j].Count {
			return v[i].Count > v[j].Count
		}
		return strings.ToLower(v[i].Label) < strings.ToLower(v[j].Label)
	})
}
