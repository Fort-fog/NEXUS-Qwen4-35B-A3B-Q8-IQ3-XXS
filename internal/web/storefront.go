package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"nexus/internal/catalog"
	"nexus/internal/config"
	"nexus/internal/ratelimit"
	"nexus/internal/shop"
	"nexus/internal/store"
)

// storefront renders the customer-facing website. Pages are server-rendered
// HTML; the JSON APIs from the catalogue and commerce tasks stay the single
// source of truth for the data, so the pages and the JavaScript always agree.
type storefront struct {
	cfg      config.Config
	st       *store.Store
	cat      *catalog.Service
	shop     *shop.Service
	site     *siteRenderer
	news     *ratelimit.Limiter
	artworks artworkStore
}

// artworkStore is the slice of the store the artwork views need.
type artworkStore interface {
	GetProductBySlug(ctx context.Context, slug string) (*store.Product, error)
}

func newStorefront(cfg config.Config, st *store.Store, cat *catalog.Service, svc *shop.Service) *storefront {
	return &storefront{
		cfg:  cfg,
		st:   st,
		cat:  cat,
		shop: svc,
		site: newSiteRenderer(cfg),
		news: ratelimit.New(ratelimit.Config{
			Capacity:       5,
			RefillInterval: time.Minute,
			MaxKeys:        4096,
		}),
		artworks: st,
	}
}

// ---------------------------------------------------------------------------
// Routing
// ---------------------------------------------------------------------------

func (rt *router) registerStorefrontRoutes(sf *storefront) {
	rt.site = sf
	rt.public("GET /{$}", sf.home)
	rt.public("GET /c", sf.catalogPage)
	rt.public("GET /c/{category}", sf.catalogPage)
	rt.public("GET /search", sf.catalogPage)
	rt.public("GET /p/{slug}", sf.productPage)
	// The catalogue API links products as /product/{slug}; keep both spellings
	// working so shared links and the API never disagree.
	rt.public("GET /product/{slug}", sf.productPage)
	rt.public("GET /cart", sf.cartPage)
	rt.public("POST /cart/add", sf.addToCart)
	rt.public("POST /cart/update", sf.updateLine)
	rt.public("POST /cart/remove", sf.removeLine)
	rt.public("POST /cart/coupon", sf.applyCoupon)
	rt.public("POST /cart/delivery", sf.setDelivery)
	rt.public("GET /checkout", sf.checkoutPage)
	rt.public("POST /checkout", sf.submitCheckout)
	rt.public("GET /order", sf.orderLookup)
	rt.public("GET /order/{number}", sf.orderPage)
	rt.public("POST /api/newsletter", sf.newsletter)
	// The mux cannot express a wildcard inside a segment, so the view family is
	// mounted as a prefix and the handler parses the subject itself.
	rt.public("GET /img/view/", sf.artworkView)
}

// handleNotFound serves the branded 404 page (JSON for API clients).
func (rt *router) handleNotFound(w http.ResponseWriter, r *http.Request) {
	if wantsJSON(r) {
		writeError(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	if rt.site != nil {
		rt.site.notFound(w, r)
		return
	}
	renderErrorPage(w, http.StatusNotFound)
}

// ---------------------------------------------------------------------------
// Shared page plumbing
// ---------------------------------------------------------------------------

// shell builds the chrome shared by every page.
func (sf *storefront) shell(r *http.Request, title, description string) Shell {
	ctx := r.Context()
	settings := loadSiteSettings(ctx, sf.st)
	categories, err := sf.cat.Categories(ctx)
	if err != nil {
		slog.Error("storefront: load categories", "err", err)
	}
	query := r.URL.Query()
	category := strings.TrimSpace(r.PathValue("category"))
	if category == "" {
		category = strings.TrimSpace(query.Get("category"))
	}
	return Shell{
		Settings:       settings,
		Nav:            categories,
		Cart:           cartSummary(ctx, sf.shop, r),
		Path:           r.URL.Path,
		Query:          query,
		ActiveCategory: category,
		Title:          title,
		Description:    description,
		Search:         singleValue(r.URL.Query(), "q"),
		Version:        assetVersion,
	}
}

// render writes one page.
func (sf *storefront) render(name string, w http.ResponseWriter, status int, data any) {
	sf.site.page(name, w, status, data)
}

func (sf *storefront) notFound(w http.ResponseWriter, r *http.Request) {
	shell := sf.shell(r, "Page not found", "The page you asked for is not here.")
	sf.render("message", w, http.StatusNotFound, MessagePage{
		Shell:       shell,
		Status:      http.StatusNotFound,
		Heading:     "This page has been discontinued",
		Message:     "The link may be out of date, or the product is no longer in the collection.",
		Suggestions: sf.suggestedCategories(r),
	})
}

// errorPage renders any non-404 error status in the storefront's own visual
// language (used by the recovery middleware and by template failures).
func (sf *storefront) errorPage(w http.ResponseWriter, r *http.Request, status int) {
	heading, message := "Something went wrong",
		"An unexpected error occurred on our side. The team has been notified."
	switch status {
	case http.StatusServiceUnavailable:
		heading, message = "Temporarily unavailable", "The store is catching its breath. Try again in a moment."
	case http.StatusForbidden:
		heading, message = "Not permitted", "You do not have access to this page."
	case http.StatusTooManyRequests:
		heading, message = "Too many requests", "Slow down a little and try again shortly."
	case http.StatusNotFound:
		sf.notFound(w, r)
		return
	}
	shell := sf.shell(r, fmt.Sprintf("%d — %s", status, heading), message)
	sf.render("message", w, status, MessagePage{
		Shell:       shell,
		Status:      status,
		Heading:     heading,
		Message:     message,
		Suggestions: sf.suggestedCategories(r),
	})
}

func (sf *storefront) suggestedCategories(r *http.Request) []catalog.CategoryView {
	cats, err := sf.cat.Categories(r.Context())
	if err != nil {
		return nil
	}
	if len(cats) > 5 {
		cats = cats[:5]
	}
	return cats
}

// ---------------------------------------------------------------------------
// Homepage
// ---------------------------------------------------------------------------

// HeroView is the cinematic header of the homepage.
type HeroView struct {
	Eyebrow        string
	Headline       string
	Subheadline    string
	CTALabel       string
	CTAHref        string
	SecondaryLabel string
	SecondaryHref  string
	Backdrop       string
	BackdropAlt    string
	Product        string
	ProductAlt     string
	Stats          []StatCard
}

// HomePage is the homepage view model.
type HomePage struct {
	Shell
	Hero            HeroView
	Featured        []Card
	NewArrivals     []Card
	BestRated       []Card
	Categories      []catalog.CategoryView
	Highlights      []StatCard
	Editorial       []EditorialCard
	FreeShipping    int64
	NewsletterState string
}

func (sf *storefront) home(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	shell := sf.shell(r, "NEXUS — premium electronics, considered",
		"Reference-grade audio, silent computing and displays engineered as one object. Free delivery over $500.")

	featured, _ := sf.cat.Products(ctx, catalog.Filters{Featured: true, PerPage: 8})
	newest, _ := sf.cat.Products(ctx, catalog.Filters{Sort: catalog.SortNewest, PerPage: 8})
	top, _ := sf.cat.Products(ctx, catalog.Filters{Sort: catalog.SortRating, PerPage: 8})
	categories, _ := sf.cat.Categories(ctx)

	total := 0
	for _, c := range categories {
		total += c.ProductCount
	}
	rules := sf.shop.ShippingRules(ctx)

	page := HomePage{
		Shell:           shell,
		Categories:      categories,
		Featured:        buildCards(itemsOf(featured), shell),
		NewArrivals:     buildCards(itemsOf(newest), shell),
		BestRated:       buildCards(itemsOf(top), shell),
		FreeShipping:    rules.FreeThresholdCents,
		NewsletterState: singleValue(r.URL.Query(), "newsletter"),
		Hero: HeroView{
			Eyebrow:        shell.Settings.HeroEyebrow,
			Headline:       shell.Settings.HeroHeadline,
			Subheadline:    shell.Settings.HeroSubheadline,
			CTALabel:       orDefault(shell.Settings.HeroCTA, "Shop the collection"),
			CTAHref:        "/c",
			SecondaryLabel: "Explore the range",
			SecondaryHref:  href("/c", url.Values{"sort": []string{"newest"}}),
			Backdrop:       "/img/hero/aurora.svg",
			BackdropAlt:    "",
			Product:        "/img/hero/primary.svg",
			ProductAlt:     "Featured NEXUS hardware under studio light",
		},
		Highlights: []StatCard{
			{Value: strconv.Itoa(total), Label: "products in the collection", Note: "curated, never endless"},
			{Value: strconv.Itoa(len(categories)), Label: "categories", Note: "audio, computing, wearables and more"},
			{Value: formatMoney(rules.FreeThresholdCents, rules.Currency), Label: "free delivery from", Note: "carbon-neutral courier"},
			{Value: "30 days", Label: "to change your mind", Note: "returns are free and unconditional"},
		},
		Editorial: []EditorialCard{
			{
				Kicker: "Design",
				Title:  "Materials that age well",
				Body:   "Anodised aluminium, recycled glass and vegetable-tanned leather. Every surface is chosen for how it looks in year five, not just in the photograph.",
				Href:   href("/c", url.Values{"category": []string{"audio"}}),
				Image:  "/img/category/audio.svg",
			},
			{
				Kicker: "Engineering",
				Title:  "Measured, not marketed",
				Body:   "Frequency response plotted on our own rig, thermals logged at ambient 25 °C, battery capacity tested at the end of life rather than the day it ships.",
				Href:   href("/c", url.Values{"sort": []string{"rating"}}),
				Image:  "/img/category/laptops.svg",
			},
			{
				Kicker: "Service",
				Title:  "Repaired, not replaced",
				Body:   "Spare parts stay available for seven years and our workshop refurbs what it can, so a NEXUS product leaves the building far later than it arrived.",
				Href:   "/c/wearables",
				Image:  "/img/category/wearables.svg",
			},
		},
	}
	sf.render("home", w, http.StatusOK, page)
}

func itemsOf(res *catalog.Result) []catalog.Item {
	if res == nil {
		return nil
	}
	return res.Items
}

func orDefault(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

// ---------------------------------------------------------------------------
// Catalog
// ---------------------------------------------------------------------------

// FacetOption is one sidebar checkbox or radio.
type FacetOption struct {
	Value    string
	Label    string
	Count    int
	Selected bool
	Href     string
}

// FacetSidebar is the whole filter rail, with ready-made links.
type FacetSidebar struct {
	Categories    []FacetOption
	Brands        []FacetOption
	Ratings       []FacetOption
	MinPriceCents int64
	MaxPriceCents int64
	SelectedMin   int64
	SelectedMax   int64
	HasPrice      bool
	InStock       bool
	Featured      bool
	Total         int
}

// CatalogPage is the catalog view model.
type CatalogPage struct {
	Shell
	Category    *catalog.CategoryView
	Items       []Card
	Total       int
	Page        int
	TotalPages  int
	Sort        string
	SortOptions []SelectOption
	Sidebar     FacetSidebar
	Chips       []Chip
	Pages       []PageLink
	PrevHref    string
	NextHref    string
	Filters     catalog.Filters
	Empty       bool
	Applied     bool
	// DefaultPath is the neutral catalogue path the filter and sort controls
	// submit to when no category is chosen.
	DefaultPath string
	// HiddenQuery mirrors the active filters into the sort form, whose own
	// control would otherwise drop every other parameter.
	HiddenQuery []HiddenField
}

// HiddenField is one hidden input carrying an active query parameter into a
// form that does not otherwise know about it.
type HiddenField struct {
	Name  string
	Value string
}

// fragmentHeader asks a page for its body without the shared chrome. The
// catalogue controls swap that body into the document, so the browser never
// has to keep a second copy of the server markup in step.
const fragmentHeader = "X-Nexus-Fragment"

// fragmentCatalog is the only fragment the storefront serves today.
const fragmentCatalog = "catalog"

func (sf *storefront) catalogPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()
	slug := strings.TrimSpace(r.PathValue("category"))
	if slug != "" && singleValue(query, "category") == "" {
		query.Set("category", slug)
	}
	if singleValue(query, "q") == "" && r.URL.Path == "/search" {
		// /search without a term behaves like a search page, not a redirect.
		query.Set("q", "")
	}

	filters, err := catalog.ParseFilters(query)
	if err != nil {
		// A malformed filter is a client error, not a server error: render the
		// catalog with the sane defaults rather than an error page.
		filters = catalog.Filters{}
	}
	// The path category is the default; an explicit ?category= still wins so
	// that picking another category from inside a category page works.
	if slug != "" && filters.CategorySlug == "" {
		filters.CategorySlug = slug
	}

	result, err := sf.cat.Products(ctx, filters)
	if err != nil {
		slog.Error("storefront: catalog query", "err", err)
		writeError(w, http.StatusInternalServerError, "catalog_failed", "could not load the catalog")
		return
	}
	// The price slider always submits its bounds, and when the visitor never
	// moved them those bounds span the whole catalogue. Counting that window
	// as a filter would light up the "Filters · active" toggle and add a price
	// chip while hiding nothing, so drop it again.
	filters = clearWholeCatalogPriceWindow(filters, result.Facets)

	var category *catalog.CategoryView
	if filters.CategorySlug != "" {
		cv, cerr := sf.cat.Category(ctx, filters.CategorySlug)
		switch {
		case cerr == nil && cv != nil:
			category = cv
		case slug != "":
			// The path segment named a category that does not exist: that is a
			// missing page, not an empty one.
			sf.notFound(w, r)
			return
		default:
			// A bad ?category= query simply filters to nothing.
			category = nil
		}
	}

	title := "Catalog"
	switch {
	case category != nil:
		title = category.Name + " — NEXUS"
	case filters.Search != "":
		title = "Search: " + filters.Search + " — NEXUS"
	default:
		title = "All products — NEXUS"
	}
	shell := sf.shell(r, title, "Browse the full NEXUS collection with filters for brand, price, rating and availability.")
	if category != nil {
		shell.Description = category.Description
	}

	// Every link below is rebuilt from the normalised filters so that an
	// untouched price slider does not leak into pagination or chip URLs.
	query = filterQuery(query, filters)

	page := CatalogPage{
		Shell:       shell,
		Category:    category,
		Items:       buildCards(result.Items, shell),
		Total:       result.Total,
		Page:        result.Page,
		TotalPages:  result.TotalPages,
		Sort:        string(result.Sort),
		Filters:     filters,
		Empty:       len(result.Items) == 0,
		Applied:     catalogFiltersApplied(filters),
		DefaultPath: defaultCatalogPath(r.URL.Path),
		HiddenQuery: hiddenQueryFields(filters, slug),
	}
	page.SortOptions = sortOptions(result.Sort)
	page.Sidebar = sf.sidebar(ctx, result, query, filters)
	page.Chips = filterChips(query, filters, category)
	page.Pages = pageLinks(query, r.URL.Path, page.Page, page.TotalPages)
	if page.Page > 1 {
		page.PrevHref = href(r.URL.Path, buildQuery(query, map[string]string{"page": strconv.Itoa(page.Page - 1)}))
	}
	if page.Page < page.TotalPages {
		page.NextHref = href(r.URL.Path, buildQuery(query, map[string]string{"page": strconv.Itoa(page.Page + 1)}))
	}

	// The catalogue controls re-render the grid in place; they ask for the
	// body without the header, the footer and the basket chrome.
	if r.Header.Get(fragmentHeader) == fragmentCatalog {
		sf.site.fragment("catalog", w, http.StatusOK, page)
		return
	}
	sf.render("catalog", w, http.StatusOK, page)
}

// defaultCatalogPath is the path the filter controls submit to when no
// category is selected: the catalogue itself, or the search listing.
func defaultCatalogPath(requestPath string) string {
	if requestPath == "/search" {
		return "/search"
	}
	return "/c"
}

// clearWholeCatalogPriceWindow drops a price window covering the entire
// catalogue, which is what an untouched slider submits.
func clearWholeCatalogPriceWindow(f catalog.Filters, facets catalog.Facets) catalog.Filters {
	if f.MinPriceCents == nil && f.MaxPriceCents == nil {
		return f
	}
	lo, hi := facets.PriceMinCents, facets.PriceMaxCents
	if hi <= lo {
		return f
	}
	atOrBelow := f.MinPriceCents == nil || *f.MinPriceCents <= lo
	atOrAbove := f.MaxPriceCents == nil || *f.MaxPriceCents >= hi
	if atOrBelow && atOrAbove {
		f.MinPriceCents, f.MaxPriceCents = nil, nil
	}
	return f
}

// filterQuery strips the query parameters that no longer describe a filter,
// so links built from it stay honest.
func filterQuery(query url.Values, f catalog.Filters) url.Values {
	out := url.Values{}
	for key, values := range query {
		switch key {
		case "min_price":
			if f.MinPriceCents != nil {
				out[key] = values
			}
		case "max_price":
			if f.MaxPriceCents != nil {
				out[key] = values
			}
		default:
			out[key] = values
		}
	}
	return out
}

// hiddenQueryFields mirrors the active filters into the sort form. That form
// only carries the sort order of its own, so without these the visitor would
// silently lose every filter by changing the order.
func hiddenQueryFields(f catalog.Filters, slug string) []HiddenField {
	out := []HiddenField{}
	add := func(name, value string) {
		out = append(out, HiddenField{Name: name, Value: value})
	}
	if f.Search != "" {
		add("q", f.Search)
	}
	if f.CategorySlug != "" && f.CategorySlug != slug {
		add("category", f.CategorySlug)
	}
	for _, brand := range f.Brands {
		add("brand", brand)
	}
	if f.InStock {
		add("in_stock", "1")
	}
	if f.Featured {
		add("featured", "1")
	}
	if f.MinRating > 0 {
		add("min_rating", strconv.FormatFloat(f.MinRating, 'f', 1, 64))
	}
	if f.MinPriceCents != nil {
		add("min_price", strconv.FormatInt(*f.MinPriceCents, 10))
	}
	if f.MaxPriceCents != nil {
		add("max_price", strconv.FormatInt(*f.MaxPriceCents, 10))
	}
	return out
}

func catalogFiltersApplied(f catalog.Filters) bool {
	return f.Search != "" || f.CategorySlug != "" || len(f.Brands) > 0 ||
		f.MinPriceCents != nil || f.MaxPriceCents != nil || f.InStock || f.MinRating > 0 || f.Featured
}

func sortOptions(current string) []SelectOption {
	defs := []struct{ value, label string }{
		{string(catalog.SortRelevance), "Most relevant"},
		{string(catalog.SortNewest), "Newest first"},
		{string(catalog.SortPriceAsc), "Price: low to high"},
		{string(catalog.SortPriceDesc), "Price: high to low"},
		{string(catalog.SortRating), "Best rated"},
	}
	out := make([]SelectOption, 0, len(defs))
	for _, d := range defs {
		out = append(out, SelectOption{Value: d.value, Label: d.label, Choose: d.value == current})
	}
	return out
}

// sidebar builds the filter rail with links that preserve the other filters.
func (sf *storefront) sidebar(ctx context.Context, result *catalog.Result, query url.Values, f catalog.Filters) FacetSidebar {
	path := "/c"
	if f.CategorySlug != "" {
		path = "/c/" + f.CategorySlug
	}
	sidebar := FacetSidebar{InStock: f.InStock, Featured: f.Featured, Total: result.Total}
	if len(result.Facets.Prices) > 0 {
		// The last bucket is open ended and reports -1 as its upper bound,
		// which is not a usable input maximum: it collapses the submitted
		// window and empties the grid. Bound the slider with the catalogue's
		// own price span instead.
		sidebar.MinPriceCents = result.Facets.Prices[0].MinCents
		sidebar.MaxPriceCents = sidebarPriceMax(result.Facets)
		sidebar.HasPrice = true
		if f.MinPriceCents != nil {
			sidebar.SelectedMin = *f.MinPriceCents
		}
		if f.MaxPriceCents != nil {
			sidebar.SelectedMax = *f.MaxPriceCents
		}
	}

	for _, c := range result.Facets.Categories {
		q := buildQuery(query, map[string]string{"category": c.Value, "page": ""})
		sidebar.Categories = append(sidebar.Categories, FacetOption{
			Value: c.Value, Label: c.Label, Count: c.Count, Selected: c.Selected,
			Href: href("/c/"+c.Value, q),
		})
	}
	for _, b := range result.Facets.Brands {
		brands := multiValue(query, "brand")
		next := toggleValue(brands, b.Value)
		sidebar.Brands = append(sidebar.Brands, FacetOption{
			Value: b.Value, Label: b.Label, Count: b.Count, Selected: b.Selected,
			Href: href(path, buildQuery(query, map[string]string{"page": "", "brand": ""})),
		})
		// Brand toggles need the full list, so the link is built by the JS
		// module; without JavaScript the checkbox form submits every brand.
		_ = next
	}
	for _, rating := range []float64{4.5, 4, 3} {
		q := buildQuery(query, map[string]string{"min_rating": "", "page": ""})
		if f.MinRating >= rating {
			q = buildQuery(query, map[string]string{"min_rating": "", "page": ""})
		} else {
			q.Set("min_rating", strconv.FormatFloat(rating, 'f', 1, 64))
		}
		sidebar.Ratings = append(sidebar.Ratings, FacetOption{
			Value:    strconv.FormatFloat(rating, 'f', 1, 64),
			Label:    strconv.FormatFloat(rating, 'f', 1, 64) + " & up",
			Selected: f.MinRating >= rating,
			Href:     href(path, q),
		})
	}
	return sidebar
}

// sidebarPriceMax is the upper bound of the price slider: the most expensive
// published product, never the open ended bucket sentinel.
func sidebarPriceMax(facets catalog.Facets) int64 {
	lo := int64(0)
	if len(facets.Prices) > 0 {
		lo = facets.Prices[0].MinCents
	}
	hi := facets.PriceMaxCents
	if hi <= lo {
		// A one-price catalogue still needs an ordered, valid range.
		hi = lo + 100
	}
	return hi
}

func toggleValue(values []string, v string) []string {
	out := make([]string, 0, len(values)+1)
	found := false
	for _, item := range values {
		if item == v {
			found = true
			continue
		}
		out = append(out, item)
	}
	if !found {
		out = append(out, v)
	}
	return out
}

// filterChips lists the active filters with their "remove" links.
func filterChips(query url.Values, f catalog.Filters, category *catalog.CategoryView) []Chip {
	var chips []Chip
	if f.Search != "" {
		chips = append(chips, Chip{Label: "Search: " + f.Search,
			Href: href("/c", buildQuery(query, map[string]string{"q": "", "page": ""}))})
	}
	if category != nil {
		chips = append(chips, Chip{Label: category.Name,
			Href: href("/c", buildQuery(query, map[string]string{"category": "", "page": ""}))})
	}
	for _, brand := range f.Brands {
		chips = append(chips, Chip{Label: brand,
			Href: href(catalogPath(f), buildQuery(query, map[string]string{"brand": "", "page": ""}))})
	}
	if f.MinPriceCents != nil || f.MaxPriceCents != nil {
		label := "Any price"
		switch {
		case f.MinPriceCents != nil && f.MaxPriceCents != nil:
			label = formatMoney(*f.MinPriceCents, "USD") + " – " + formatMoney(*f.MaxPriceCents, "USD")
		case f.MinPriceCents != nil:
			label = formatMoney(*f.MinPriceCents, "USD") + " and up"
		default:
			label = "Up to " + formatMoney(*f.MaxPriceCents, "USD")
		}
		chips = append(chips, Chip{Label: label,
			Href: href(catalogPath(f), buildQuery(query, map[string]string{
				"min_price": "", "max_price": "", "page": ""}))})
	}
	if f.InStock {
		chips = append(chips, Chip{Label: "In stock only",
			Href: href(catalogPath(f), buildQuery(query, map[string]string{"in_stock": "", "page": ""}))})
	}
	if f.MinRating > 0 {
		chips = append(chips, Chip{Label: strconv.FormatFloat(f.MinRating, 'f', 1, 64) + " stars & up",
			Href: href(catalogPath(f), buildQuery(query, map[string]string{"min_rating": "", "page": ""}))})
	}
	if f.Featured {
		chips = append(chips, Chip{Label: "Featured",
			Href: href(catalogPath(f), buildQuery(query, map[string]string{"featured": "", "page": ""}))})
	}
	return chips
}

func catalogPath(f catalog.Filters) string {
	if f.CategorySlug == "" {
		return "/c"
	}
	return "/c/" + f.CategorySlug
}

// pageLinks builds the numbered pagination, collapsing long runs. The links
// stay on the path the visitor is on, so a category page keeps its URL.
func pageLinks(query url.Values, path string, page, total int) []PageLink {
	if total <= 1 {
		return nil
	}
	shown := map[int]bool{1: true, total: true, page: true}
	for delta := -2; delta <= 2; delta++ {
		candidate := page + delta
		if candidate >= 1 && candidate <= total {
			shown[candidate] = true
		}
	}
	numbers := make([]int, 0, len(shown))
	for n := range shown {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)

	var links []PageLink
	previous := 0
	for _, n := range numbers {
		if previous != 0 && n-previous > 1 {
			links = append(links, PageLink{Label: "…", Href: ""})
		}
		links = append(links, PageLink{
			Label:   strconv.Itoa(n),
			Href:    href(path, buildQuery(query, map[string]string{"page": strconv.Itoa(n)})),
			Current: n == page,
		})
		previous = n
	}
	return links
}

// ---------------------------------------------------------------------------
// Product page
// ---------------------------------------------------------------------------

// ProductPage is the product detail view model.
type ProductPage struct {
	Shell
	Item           *catalog.Item
	Gallery        []GalleryView
	Related        []Card
	Breadcrumb     []Crumb
	Specs          []catalog.Spec
	Tags           []string
	StructuredData map[string]any
	MaxQuantity    int
	LowStock       bool
	FreeShippingAt int64
	NewsletterOK   bool
}

func (sf *storefront) productPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	slug := strings.TrimSpace(r.PathValue("slug"))
	item, err := sf.cat.Product(ctx, slug)
	if err != nil || item == nil {
		if errors.Is(err, catalog.ErrNotFound) || slug == "" {
			sf.notFound(w, r)
			return
		}
		slog.Error("storefront: product lookup", "slug", slug, "err", err)
		writeError(w, http.StatusInternalServerError, "product_failed", "could not load the product")
		return
	}

	related, _ := sf.cat.Related(ctx, slug, 4)
	categories, _ := sf.cat.Categories(ctx)
	rules := sf.shop.ShippingRules(ctx)

	shell := sf.shell(r, item.Name+" — "+item.Brand+" | NEXUS", item.Summary)
	shell.Description = item.Summary

	page := ProductPage{
		Shell:          shell,
		Item:           item,
		Gallery:        sf.gallery(item),
		Related:        buildCards(related, shell),
		Specs:          item.Specs,
		Tags:           splitTags(item.Tags),
		MaxQuantity:    maxBuyQuantity(item.Stock),
		LowStock:       item.LowStock,
		FreeShippingAt: rules.FreeThresholdCents,
		StructuredData: productStructuredData(item, categories),
		Breadcrumb: []Crumb{
			{Label: "Home", Href: "/"},
			{Label: "Catalog", Href: "/c"},
			{Label: item.CategoryName, Href: "/c/" + item.Category},
			{Label: item.Name},
		},
	}
	sf.render("product", w, http.StatusOK, page)
}

// maxBuyQuantity is the largest quantity the product buy box may ask for. A
// line can never exceed what is on hand, so a product with three units left
// offers three, not the global cart ceiling; the ceiling still wins when the
// catalog holds more. Out-of-stock products do not render a buy box at all,
// but the stepper needs a valid max, so the floor is one.
func maxBuyQuantity(stock int) int {
	if stock < 1 {
		return 1
	}
	if stock > shop.MaxCartQuantity {
		return shop.MaxCartQuantity
	}
	return stock
}

// splitTags normalises the product tag list: trim, drop empties, deduplicate.
func splitTags(raw []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" || seen[strings.ToLower(trimmed)] {
			continue
		}
		seen[strings.ToLower(trimmed)] = true
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// gallery returns the generated artwork views for a product. Each view is a
// real render (different composition, gradient and palette) produced by the
// image service, never a stock photo or a placeholder.
func (sf *storefront) gallery(item *catalog.Item) []GalleryView {
	views := []GalleryView{
		{Src: item.Image, Alt: item.Name + " — front view", Label: "Front"},
		{Src: artworkViewURL(item.Slug, "angle"), Alt: item.Name + " — angled view", Label: "Angle"},
		{Src: artworkViewURL(item.Slug, "detail"), Alt: item.Name + " — surface detail", Label: "Detail"},
		{Src: artworkViewURL(item.Slug, "scene"), Alt: item.Name + " — in context", Label: "In context"},
	}
	return views
}

func artworkViewURL(slug, view string) string {
	return "/img/view/" + url.PathEscape(slug) + ".svg?view=" + url.QueryEscape(view)
}

// productStructuredData builds schema.org Product markup for search engines.
func productStructuredData(item *catalog.Item, categories []catalog.CategoryView) map[string]any {
	data := map[string]any{
		"@context":    "https://schema.org",
		"@type":       "Product",
		"name":        item.Name,
		"description": item.Summary,
		"sku":         item.SKU,
		"productID":   item.SKU,
		"brand":       map[string]any{"@type": "Brand", "name": item.Brand},
		"image":       []string{absoluteURL(item.Image)},
		"category":    item.CategoryName,
		"offers": map[string]any{
			"@type":         "Offer",
			"price":         strconv.FormatFloat(float64(item.PriceCents)/100, 'f', 2, 64),
			"priceCurrency": item.Currency,
			"url":           absoluteURL("/p/" + item.Slug),
			"availability":  availabilityFor(item),
		},
	}
	if item.ReviewCount > 0 {
		data["aggregateRating"] = map[string]any{
			"@type":       "AggregateRating",
			"ratingValue": item.Rating,
			"reviewCount": item.ReviewCount,
			"bestRating":  5,
		}
	}
	return data
}

func availabilityFor(item *catalog.Item) string {
	switch {
	case !item.InStock:
		return "https://schema.org/OutOfStock"
	case item.LowStock:
		return "https://schema.org/LimitedAvailability"
	default:
		return "https://schema.org/InStock"
	}
}

func absoluteURL(path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	return "https://nexus.example" + path
}

// ---------------------------------------------------------------------------
// Cart page
// ---------------------------------------------------------------------------

// CartPage is the basket view model.
type CartPage struct {
	Shell
	Lines             []shop.CartLineOut
	Totals            shop.Totals
	Delivery          []shop.DeliveryOut
	Coupon            *shop.Coupon
	Empty             bool
	CouponError       string
	Notice            string
	FreeShippingAt    int64
	FreeShippingGap   int64
	CrossSell         []Card
	RecommendedAddURL string
}

func (sf *storefront) cartPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	shell := sf.shell(r, "Your basket — NEXUS", "Review the items in your basket before checkout.")
	page := CartPage{
		Shell:          shell,
		CouponError:    singleValue(r.URL.Query(), "error"),
		Notice:         cartNotice(r.URL.Query().Get("notice")),
		FreeShippingAt: shell.Settings.FreeShippingAt,
	}

	cookie, err := r.Cookie(shop.CartCookieName)
	if err == nil && strings.TrimSpace(cookie.Value) != "" {
		if sess, _, serr := sf.shop.CartSession(ctx, cookie.Value); serr == nil && sess != nil {
			if view, verr := sf.shop.Cart(ctx, sess); verr == nil {
				page.Lines = view.Lines
				page.Totals = view.Totals
				page.Delivery = view.Delivery
				page.Coupon = view.Coupon
			}
		}
	}
	page.Empty = len(page.Lines) == 0
	page.FreeShippingGap = shell.FreeShippingRemaining(page.Totals.SubtotalCents)
	if page.Empty {
		top, _ := sf.cat.Products(ctx, catalog.Filters{Sort: catalog.SortRating, PerPage: 4})
		page.CrossSell = buildCards(itemsOf(top), shell)
	}
	sf.render("cart", w, http.StatusOK, page)
}

// cartNotice maps the machine-readable codes used by the cart forms onto
// customer facing copy.
func cartNotice(code string) string {
	switch code {
	case "added":
		return "Added to your basket."
	case "updated":
		return "Basket updated."
	case "removed":
		return "Item removed."
	case "coupon_applied":
		return "Promotion applied."
	case "delivery_set":
		return "Delivery updated."
	default:
		return ""
	}
}

var cartErrorMessages = map[string]string{
	"csrf":             "Your session expired. Please try that again.",
	"coupon_invalid":   "That promotion code is not recognised.",
	"coupon_expired":   "That promotion has expired.",
	"quantity":         "Enter a quantity between 1 and 99.",
	"stock":            "That is more than we have in stock.",
	"empty":            "The basket is empty.",
	"line":             "That item is no longer available.",
	"delivery":         "Choose one of the delivery options.",
	"checkout_empty":   "Add something to your basket first.",
	"checkout_invalid": "Please correct the highlighted fields.",
}

func cartErrorMessage(code string) string {
	if msg, ok := cartErrorMessages[code]; ok {
		return msg
	}
	return "Something went wrong. Please try that again."
}
