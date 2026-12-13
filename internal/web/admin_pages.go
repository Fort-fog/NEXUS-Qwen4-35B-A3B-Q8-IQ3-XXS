package web

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"nexus/internal/adminapi"
	"nexus/internal/store"
)

// ---------------------------------------------------------------------------
// View models
// ---------------------------------------------------------------------------

// adminPageRow is one table row (used by the console tables that are rendered
// from plain values rather than domain structs).
type adminPageRow struct {
	Cells []adminCell
}

// adminCell is one table cell.
type adminCell struct {
	Text  string
	Class string
	Raw   string
	HTML  bool
}

// adminPager renders pagination controls.
type adminPager struct {
	Page       int
	PerPage    int
	Total      int
	TotalPages int
	Base       string
	Query      map[string]string
}

// Links returns the page numbers worth showing (a window around the current
// page), each with its href.
func (p adminPager) Links() []adminLink {
	if p.TotalPages <= 1 {
		return nil
	}
	first, last := p.Page-2, p.Page+2
	if first < 1 {
		first = 1
	}
	if last > p.TotalPages {
		last = p.TotalPages
	}
	out := []adminLink{}
	for i := first; i <= last; i++ {
		out = append(out, adminLink{
			Label:  strconv.Itoa(i),
			Href:   withQuery(p.Base, map[string]string{"page": strconv.Itoa(i)}),
			Active: i == p.Page,
		})
	}
	return out
}

// adminLink is a pagination link.
type adminLink struct {
	Label  string
	Href   string
	Active bool
}

// ---------------------------------------------------------------------------
// Dashboard
// ---------------------------------------------------------------------------

// adminKPI is one headline number.
type adminKPI struct {
	Key   string
	Label string
	Value string
	Hint  string
	Tone  string // neutral | success | warning | danger
	Href  string
}

// adminSeriesPoint is one day of the dashboard chart.
type adminSeriesPoint struct {
	Day      string
	Label    string
	Revenue  int64
	Orders   int
	Views    int
	Units    int
	RevenueF string
}

// adminStatusRow is a donut slice.
type adminStatusRow struct {
	Status string
	Label  string
	Count  int
	Share  int
	Class  string
}

// adminChartRow is a labelled bar/donut entry.
type adminChartRow struct {
	Label string
	Value int64
	Count int
	Share int
	Text  string
	Href  string
}

// dashboardPage is the console dashboard view.
type dashboardPage struct {
	adminBase
	Window       string
	Windows      []adminWindowOption
	KPIs         []adminKPI
	Series       []adminSeriesPoint
	SeriesLabel  string
	SeriesTotal  string
	StatusRows   []adminStatusRow
	TopProducts  []adminChartRow
	Categories   []adminChartRow
	LowStock     []store.AdminLowStockProduct
	RecentOrders []store.Order
	Catalog      store.CatalogStats
	Customers    store.CustomerStats
	Activity     []store.AuditEntry
	Conversion   string
	GeneratedAt  time.Time
}

// adminWindowOption is a period selector entry.
type adminWindowOption struct {
	Key    string
	Label  string
	Href   string
	Active bool
}

var dashboardWindows = []struct{ Key, Label string }{
	{"7d", "Last 7 days"},
	{"30d", "Last 30 days"},
	{"120d", "Last 120 days"},
}

// handleAdminConsole renders the dashboard.
func (rt *router) handleAdminConsole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	window := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("window")))
	if !isDashboardWindow(window) {
		window = "30d"
	}
	base := rt.adminContext(r, "Dashboard", "dashboard",
		adminCrumb{Label: "Dashboard"})
	page := dashboardPage{adminBase: base, Window: window, GeneratedAt: time.Now().UTC()}
	if r.URL.Query().Get("changed") == "1" {
		page.Notice = adminNoticef("success", "Your password was updated. Other sessions were signed out.")
	}

	now := time.Now().UTC()
	since := store.WindowStart(window, now)
	for _, opt := range dashboardWindows {
		page.Windows = append(page.Windows, adminWindowOption{
			Key: opt.Key, Label: opt.Label,
			Href:   withQuery("/admin", map[string]string{"window": opt.Key}),
			Active: opt.Key == window,
		})
	}

	currency := currencyOf(ctx, rt.st)
	totals, err := rt.st.WindowSummary(ctx, since)
	if err != nil {
		slog.Warn("admin: dashboard totals", "err", err)
	}
	views, err := rt.st.CountProductViewsSince(ctx, since)
	if err != nil {
		slog.Warn("admin: dashboard product views", "err", err)
	}
	catalog, err := rt.st.CatalogStats(ctx)
	if err == nil {
		page.Catalog = catalog
	}
	if customers, err := rt.st.CustomerStats(ctx, now); err == nil {
		page.Customers = customers
	}

	conversion := 0.0
	if views > 0 {
		conversion = float64(totals.Orders) / float64(views) * 100
	}
	page.Conversion = strconv.FormatFloat(conversion, 'f', 1, 64) + "%"

	page.KPIs = []adminKPI{
		{Key: "revenue", Label: "Revenue", Value: formatMoney(totals.RevenueCents, currency),
			Hint: windowLabel(window) + " · excluding cancellations", Tone: "success",
			Href: "/admin/orders"},
		{Key: "orders", Label: "Orders", Value: strconv.Itoa(totals.Orders),
			Hint: strconv.FormatInt(totals.UnitsSold, 10) + " units sold",
			Tone: "neutral", Href: "/admin/orders"},
		{Key: "aov", Label: "Average order", Value: formatMoney(totals.AverageCents, currency),
			Hint: "Discounts " + formatMoney(totals.DiscountCents, currency),
			Tone: "neutral"},
		{Key: "conversion", Label: "Conversion", Value: page.Conversion,
			Hint: strconv.Itoa(views) + " product views", Tone: "neutral"},
		{Key: "lowstock", Label: "Low stock", Value: strconv.Itoa(catalog.LowStock),
			Hint: strconv.Itoa(catalog.OutOfStock) + " out of stock",
			Tone: lowTone(catalog.LowStock, catalog.OutOfStock), Href: "/admin/inventory"},
	}

	// Chart series: one point per UTC day over the window.
	series, err := rt.chartSeries(ctx, window)
	if err != nil {
		slog.Warn("admin: dashboard series", "err", err)
	} else {
		page.Series = series
		page.SeriesTotal = formatMoney(totals.RevenueCents, currency)
	}
	if statuses, err := rt.st.StatusTotals(ctx, since); err == nil {
		total := 0
		for _, s := range statuses {
			total += s.Count
		}
		for _, s := range statuses {
			share := 0
			if total > 0 {
				share = int(float64(s.Count) / float64(total) * 100)
			}
			page.StatusRows = append(page.StatusRows, adminStatusRow{
				Status: s.Status, Label: adminTitleize(s.Status), Count: s.Count,
				Share: share, Class: adminStatusClass(s.Status),
			})
		}
	}
	if tops, err := rt.st.TopProductsSince(ctx, since, 8); err == nil {
		peak := int64(1)
		for _, t := range tops {
			if t.RevenueCents > peak {
				peak = t.RevenueCents
			}
		}
		for _, t := range tops {
			href := "/admin/products"
			if t.ProductID != nil {
				href = withQuery("/admin/products", map[string]string{"q": t.SKU})
			}
			page.TopProducts = append(page.TopProducts, adminChartRow{
				Label: t.ProductName, Value: t.RevenueCents, Count: int(t.UnitsSold),
				Share: int(t.RevenueCents * 100 / peak),
				Text:  formatMoney(t.RevenueCents, currency), Href: href,
			})
		}
	}
	if shares, err := rt.st.CategoryRevenueSince(ctx, since); err == nil {
		total := int64(0)
		for _, c := range shares {
			total += c.RevenueCents
		}
		for _, c := range shares {
			share := 0
			if total > 0 {
				share = int(c.RevenueCents * 100 / total)
			}
			page.Categories = append(page.Categories, adminChartRow{
				Label: c.CategoryName, Value: c.RevenueCents, Count: c.Orders,
				Share: share, Text: formatMoney(c.RevenueCents, currency),
				Href: withQuery("/admin/products", map[string]string{"cat": c.Category}),
			})
		}
	}
	if low, err := rt.st.ListAdminLowStock(ctx, 8); err == nil {
		page.LowStock = low
	}
	if orders, err := rt.st.ListOrders(ctx, store.OrderQuery{Page: 1, PageSize: 6, Sort: "newest"}); err == nil {
		page.RecentOrders = orders.Orders
	}
	if activity, err := rt.st.ListAudit(ctx, 8); err == nil {
		page.Activity = activity
	}

	rt.console.page("dashboard", w, http.StatusOK, page)
}

// lowTone picks the KPI colour for the low-stock card.
func lowTone(low, out int) string {
	switch {
	case out > 0:
		return "danger"
	case low > 0:
		return "warning"
	default:
		return "success"
	}
}

// isDashboardWindow validates the ?window= value.
func isDashboardWindow(w string) bool {
	switch w {
	case "today", "7d", "30d", "90d", "120d", "365d":
		return true
	default:
		return false
	}
}

// windowLabel is the human name of a window.
func windowLabel(w string) string {
	switch w {
	case "today":
		return "Today"
	case "7d":
		return "Last 7 days"
	case "30d":
		return "Last 30 days"
	case "90d":
		return "Last 90 days"
	case "120d":
		return "Last 120 days"
	case "365d":
		return "Last 12 months"
	default:
		return "Selected period"
	}
}

// chartSeries builds the gap-free daily series the dashboard chart renders.
func (rt *router) chartSeries(ctx context.Context, window string) ([]adminSeriesPoint, error) {
	now := time.Now().UTC()
	since := store.WindowStart(window, now)
	rows, err := rt.st.RevenueSince(ctx, since)
	if err != nil {
		return nil, err
	}
	byDay := map[string]store.DaySales{}
	for _, row := range rows {
		byDay[row.Day] = row
	}
	units, err := rt.st.UnitsSoldByDay(ctx, since)
	if err != nil {
		slog.Warn("admin: units by day", "err", err)
	}
	views, err := rt.st.ViewsSince(ctx, since)
	if err != nil {
		slog.Warn("admin: views by day", "err", err)
	}
	viewsByDay := map[string]int{}
	for _, v := range views {
		viewsByDay[v.Day] = v.Orders
	}
	out := make([]adminSeriesPoint, 0, 32)
	for day := since.UTC(); !day.After(now); day = day.AddDate(0, 0, 1) {
		key := day.Format("2006-01-02")
		point := adminSeriesPoint{
			Day:   key,
			Label: day.Format("02 Jan"),
			Units: units[key],
			Views: viewsByDay[key],
		}
		if row, ok := byDay[key]; ok {
			point.Revenue = row.RevenueCents
			point.Orders = row.Orders
		}
		point.RevenueF = formatMoney(point.Revenue, "USD")
		out = append(out, point)
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Products
// ---------------------------------------------------------------------------

// productsPage is the catalogue management table.
type productsPage struct {
	adminBase
	Filters     productsFilters
	Categories  []store.Category
	Products    []store.Product
	States      map[string]*store.Product
	Total       int
	Page        int
	PerPage     int
	TotalPages  int
	Pager       adminPager
	Sort        string
	Brands      []string
	SortOptions []adminSortOption
}

// adminSortOption is one entry of a sort dropdown.
type adminSortOption struct {
	Key   string
	Label string
}

// productsFilters is the parsed filter state.
type productsFilters struct {
	Q       string
	Cat     string
	State   string // all | published | draft | archived
	Stock   string // all | in | low | out
	Sort    string
	Page    int
	PerPage int
}

var productSortOptions = []struct{ Key, Label string }{
	{"newest", "Newest first"},
	{"updated", "Recently updated"},
	{"name", "Name A–Z"},
	{"sku", "SKU"},
	{"price_desc", "Price high → low"},
	{"price_asc", "Price low → high"},
	{"stock_asc", "Stock low → high"},
}

// handleAdminProducts renders the product table.
func (rt *router) handleAdminProducts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := productsFilters{
		Q:       strings.TrimSpace(q.Get("q")),
		Cat:     strings.TrimSpace(q.Get("cat")),
		State:   orDefault(strings.ToLower(strings.TrimSpace(q.Get("state"))), "all"),
		Stock:   orDefault(strings.ToLower(strings.TrimSpace(q.Get("stock"))), "all"),
		Sort:    orDefault(strings.TrimSpace(q.Get("sort")), "newest"),
		Page:    atoiDefault(q.Get("page"), 1),
		PerPage: atoiDefault(q.Get("per_page"), 20),
	}
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PerPage < 5 || f.PerPage > 100 {
		f.PerPage = 20
	}
	base := rt.adminContext(r, "Products", "products",
		adminCrumb{Label: "Products"})
	page := productsPage{adminBase: base, Filters: f, Sort: f.Sort, Page: f.Page, PerPage: f.PerPage}
	for _, opt := range productSortOptions {
		page.SortOptions = append(page.SortOptions, adminSortOption{Key: opt.Key, Label: opt.Label})
	}

	if cats, err := rt.st.ListCategories(r.Context()); err == nil {
		page.Categories = cats
	}
	result, err := rt.st.ListProducts(r.Context(), productQueryFor(f))
	if err != nil {
		slog.Error("admin: list products", "err", err)
		page.Notice = adminNoticef("error", "The catalogue could not be loaded.")
	} else {
		page.Products = result.Products
		page.Total = result.Total
		page.TotalPages = result.Total / f.PerPage
		if result.Total%f.PerPage != 0 {
			page.TotalPages++
		}
	}
	page.Pager = adminPager{Page: f.Page, PerPage: f.PerPage, Total: page.Total,
		TotalPages: page.TotalPages, Base: "/admin/products",
		Query: map[string]string{"q": f.Q, "cat": f.Cat, "state": f.State, "stock": f.Stock, "sort": f.Sort}}
	page.States = map[string]*store.Product{}

	if brands, err := rt.brands(r.Context()); err == nil {
		page.Brands = brands
	}
	rt.console.page("products", w, http.StatusOK, page)
}

// productQueryFor maps the console filter state onto the repository query.
func productQueryFor(f productsFilters) store.ProductQuery {
	q := store.ProductQuery{
		Search:       f.Q,
		CategorySlug: f.Cat,
		Sort:         f.Sort,
		Page:         f.Page,
		PageSize:     f.PerPage,
		StockState:   f.Stock,
		IncludeUnpub: true,
	}
	switch f.State {
	case "published":
		published := true
		q.Published = &published
	case "draft":
		published := false
		q.Published = &published
	case "archived":
		q.IncludeDeleted = true
	}
	return q
}

// brands lists the distinct product brands (the filter dropdown).
func (rt *router) brands(ctx context.Context) ([]string, error) {
	rows, err := rt.st.DB().QueryContext(ctx,
		`SELECT DISTINCT brand FROM products WHERE brand <> '' AND deleted_at IS NULL ORDER BY brand`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err == nil {
			out = append(out, b)
		}
	}
	return out, rows.Err()
}

// productFormPage is the create/edit product form.
type productFormPage struct {
	adminBase
	Product    *store.Product
	ID         int64
	Categories []store.Category
	Specs      []specRow
	Palettes   []paletteOption
	Glyphs     []string
	Filters    productsFilters
	Values     map[string]string
	Errors     map[string]string
	ShowDelete bool
	Action     string
}

// specRow is one key/value pair of the specs repeater.
type specRow struct {
	Key   string
	Value string
}

// paletteOption is a preset artwork palette.
type paletteOption struct {
	Name    string
	Spec    string
	Palette []string
	Glyph   string
}

// productPalettes are the artwork presets offered in the product form.
var productPalettes = []paletteOption{
	{Name: "Midnight cyan", Spec: `{"palette":["#0B0F1A","#16213E","#7DD3FC","#E8E8EE"],"glyph":"device","gradient_angle":135}`,
		Palette: []string{"#0B0F1A", "#16213E", "#7DD3FC", "#E8E8EE"}, Glyph: "device"},
	{Name: "Violet aurora", Spec: `{"palette":["#0A0E14","#1B2A4A","#A78BFA","#E8E8EE"],"glyph":"device","gradient_angle":210}`,
		Palette: []string{"#0A0E14", "#1B2A4A", "#A78BFA", "#E8E8EE"}, Glyph: "device"},
	{Name: "Ember", Spec: `{"palette":["#140A0A","#3A1616","#F5B64B","#FFF1D6"],"glyph":"device","gradient_angle":160}`,
		Palette: []string{"#140A0A", "#3A1616", "#F5B64B", "#FFF1D6"}, Glyph: "device"},
	{Name: "Studio grey", Spec: `{"palette":["#0E0F12","#1F2430","#9AA6B8","#F2F4F8"],"glyph":"device","gradient_angle":120}`,
		Palette: []string{"#0E0F12", "#1F2430", "#9AA6B8", "#F2F4F8"}, Glyph: "device"},
	{Name: "Neon mint", Spec: `{"palette":["#04120F","#0E3A31","#35E0C4","#E9FFFA"],"glyph":"device","gradient_angle":300}`,
		Palette: []string{"#04120F", "#0E3A31", "#35E0C4", "#E9FFFA"}, Glyph: "device"},
}

// productGlyphs are the silhouettes the artwork service can draw.
var productGlyphs = []string{
	"headphones", "laptop", "phone", "monitor", "watch", "cable", "speaker",
	"keyboard", "drone", "camera", "gamepad", "charger", "hub", "bag", "mouse", "device",
}

// handleAdminProductNew renders the create form.
func (rt *router) handleAdminProductNew(w http.ResponseWriter, r *http.Request) {
	base := rt.adminContext(r, "New product", "products",
		adminCrumb{Label: "Products", Href: "/admin/products"},
		adminCrumb{Label: "New product"})
	page := productFormPage{
		adminBase: base,
		Palettes:  productPalettes,
		Glyphs:    productGlyphs,
		Action:    "/admin/products",
		Values:    map[string]string{"currency": "USD", "low_stock_threshold": "5", "stock": "0"},
		Errors:    map[string]string{},
	}
	rt.fillProductForm(r, &page)
	rt.console.page("product_form", w, http.StatusOK, page)
}

// handleAdminProductEdit renders the edit form for one product.
func (rt *router) handleAdminProductEdit(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/products", "not_found")
		return
	}
	product, err := rt.st.GetProductAny(r.Context(), id)
	if err != nil {
		rt.consoleRedirectError(w, r, "/admin/products", "not_found")
		return
	}
	base := rt.adminContext(r, product.Name, "products",
		adminCrumb{Label: "Products", Href: "/admin/products"},
		adminCrumb{Label: product.Name, Href: "/admin/products/" + strconv.FormatInt(id, 10) + "/edit"})
	page := productFormPage{
		adminBase:  base,
		Product:    product,
		ID:         id,
		Palettes:   productPalettes,
		Glyphs:     productGlyphs,
		Action:     "/admin/products/" + strconv.FormatInt(id, 10),
		Values:     productFormValues(product),
		Errors:     map[string]string{},
		ShowDelete: base.CanDelete,
	}
	rt.fillProductForm(r, &page)
	rt.console.page("product_form", w, http.StatusOK, page)
}

// productFormValues snapshots a product into form fields.
func productFormValues(p *store.Product) map[string]string {
	v := map[string]string{
		"name":                p.Name,
		"slug":                p.Slug,
		"sku":                 p.SKU,
		"brand":               p.Brand,
		"category_id":         strconv.FormatInt(p.CategoryID, 10),
		"summary":             p.Summary,
		"description_md":      p.DescriptionMD,
		"price":               centsToUnits(p.PriceCents),
		"compare_at_price":    "",
		"currency":            p.Currency,
		"stock":               strconv.Itoa(p.Stock),
		"low_stock_threshold": strconv.Itoa(p.LowStockThreshold),
		"rating":              strconv.FormatFloat(p.Rating, 'f', 1, 64),
		"review_count":        strconv.Itoa(p.ReviewCount),
		"image_spec":          p.ImageSpec,
		"specs_json":          p.SpecsJSON,
	}
	if p.CompareAtPriceCents != nil {
		v["compare_at_price"] = centsToUnits(*p.CompareAtPriceCents)
	}
	if p.IsPublished {
		v["is_published"] = "1"
	}
	if p.IsFeatured {
		v["is_featured"] = "1"
	}
	if strings.TrimSpace(v["specs_json"]) == "" {
		v["specs_json"] = "{}"
	}
	return v
}

// fillProductForm loads the categories and the specs rows for the form.
func (rt *router) fillProductForm(r *http.Request, page *productFormPage) {
	if cats, err := rt.st.ListCategories(r.Context()); err == nil {
		page.Categories = cats
	}
	if page.Product != nil {
		if specs, err := decodeSpecs(rt.st, page.Product); err == nil {
			page.Specs = specs
		}
	}
}

// decodeSpecs turns a stored specs document into repeater rows.
func decodeSpecs(st *store.Store, product *store.Product) ([]specRow, error) {
	raw := strings.TrimSpace(product.SpecsJSON)
	if raw == "" || raw == "{}" || raw == "null" {
		return nil, nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	rows := make([]specRow, 0, len(keys))
	for _, k := range keys {
		rows = append(rows, specRow{Key: k, Value: specValue(obj[k])})
	}
	return rows, nil
}

// specValue renders an arbitrary JSON spec value as text.
func specValue(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	case nil:
		return ""
	default:
		data, err := json.Marshal(t)
		if err != nil {
			return ""
		}
		return string(data)
	}
}

// centsToUnits renders cents as a decimal unit string for form inputs.
func centsToUnits(cents int64) string {
	return strconv.FormatFloat(float64(cents)/100, 'f', 2, 64)
}

// ---------------------------------------------------------------------------
// Categories
// ---------------------------------------------------------------------------

// categoriesPage lists categories with their product counts.
type categoriesPage struct {
	adminBase
	Categories []categoryRow
	Total      int
}

// categoryRow is one editable category row.
type categoryRow struct {
	Category  store.Category
	Products  int
	SortHint  string
	UpHref    string
	DownHref  string
	CanDelete bool
}

// handleAdminCategories renders the category manager.
func (rt *router) handleAdminCategories(w http.ResponseWriter, r *http.Request) {
	base := rt.adminContext(r, "Categories", "categories", adminCrumb{Label: "Categories"})

	// Reordering links carry ?move=<id>&dir=up|down: perform the swap and
	// redirect, so reordering works without JavaScript.
	if moveID, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("move")), 10, 64); err == nil && moveID > 0 {
		rt.handleAdminCategoryMove(w, r, moveID, strings.ToLower(strings.TrimSpace(r.URL.Query().Get("dir"))))
		return
	}

	page := categoriesPage{adminBase: base}
	cats, err := rt.st.ListCategories(r.Context())
	if err != nil {
		slog.Error("admin: list categories", "err", err)
		page.Notice = adminNoticef("error", "Categories could not be loaded.")
	}
	counts, err := rt.st.CategoryProductCounts(r.Context())
	if err != nil {
		slog.Warn("admin: category counts", "err", err)
	}
	for i, c := range cats {
		up, down := "", ""
		if i > 0 {
			up = withQuery("/admin/categories", map[string]string{"move": strconv.FormatInt(c.ID, 10), "dir": "up"})
		}
		if i < len(cats)-1 {
			down = withQuery("/admin/categories", map[string]string{"move": strconv.FormatInt(c.ID, 10), "dir": "down"})
		}
		page.Categories = append(page.Categories, categoryRow{
			Category: c, Products: counts[c.ID],
			UpHref: up, DownHref: down, CanDelete: base.CanDelete,
		})
	}
	page.Total = len(cats)
	rt.console.page("categories", w, http.StatusOK, page)
}

// ---------------------------------------------------------------------------
// Inventory
// ---------------------------------------------------------------------------

// inventoryPage is the stock control screen.
type inventoryPage struct {
	adminBase
	LowStock   []store.AdminLowStockProduct
	Movements  []store.InventoryMovement
	Products   []inventoryOption
	MovementsN int
	StockValue string
}

// inventoryOption is one product in the adjust form's select.
type inventoryOption struct {
	ID    int64
	Label string
	Stock int
}

// handleAdminInventory renders the inventory screen.
func (rt *router) handleAdminInventory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	base := rt.adminContext(r, "Inventory", "inventory", adminCrumb{Label: "Inventory"})
	page := inventoryPage{adminBase: base}

	if low, err := rt.st.ListAdminLowStock(ctx, 40); err == nil {
		page.LowStock = low
	}
	if movs, err := rt.st.ListStockMovements(ctx, 0, 40); err == nil {
		page.Movements = movs
	}
	if n, err := rt.st.StockMovementCountSince(ctx, store.WindowStart("30d", time.Now().UTC())); err == nil {
		page.MovementsN = n
	}
	if stats, err := rt.st.CatalogStats(ctx); err == nil {
		page.StockValue = formatMoney(stats.StockValueCents, currencyOf(ctx, rt.st))
	}
	// The adjust form lists the products that need attention first, then the
	// rest of the catalogue (bounded: the select is a convenience, the API is
	// the source of truth for the rest).
	if rows, err := rt.st.ListProducts(ctx, store.ProductQuery{
		IncludeUnpub: true, Page: 1, PageSize: 60, Sort: "stock_asc",
	}); err == nil {
		for _, p := range rows.Products {
			page.Products = append(page.Products, inventoryOption{
				ID: p.ID, Label: p.Name + " · " + p.SKU, Stock: p.Stock,
			})
		}
	}
	rt.console.page("inventory", w, http.StatusOK, page)
}

// ---------------------------------------------------------------------------
// Orders
// ---------------------------------------------------------------------------

// ordersPage is the fulfilment table.
type ordersPage struct {
	adminBase
	Filters    ordersFilters
	Orders     []store.Order
	Statuses   []adminStatusRow
	Total      int
	Page       int
	TotalPages int
	Pager      adminPager
	Currency   string
	Names      map[int64]string
}

// ordersFilters is the parsed order filter state.
type ordersFilters struct {
	Status string
	Q      string
	Sort   string
	Page   int
}

// handleAdminOrders renders the order list.
func (rt *router) handleAdminOrders(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	f := ordersFilters{
		Status: strings.ToLower(strings.TrimSpace(q.Get("status"))),
		Q:      strings.TrimSpace(q.Get("q")),
		Sort:   orDefault(strings.TrimSpace(q.Get("sort")), "newest"),
		Page:   atoiDefault(q.Get("page"), 1),
	}
	if f.Page < 1 {
		f.Page = 1
	}
	base := rt.adminContext(r, "Orders", "orders", adminCrumb{Label: "Orders"})
	page := ordersPage{adminBase: base, Filters: f, Page: f.Page,
		Currency: currencyOf(ctx, rt.st)}

	per := 20
	query := store.OrderQuery{Status: f.Status, Search: f.Q, Sort: f.Sort,
		Page: f.Page, PageSize: per}
	result, err := rt.st.ListOrders(ctx, query)
	if err != nil {
		slog.Error("admin: list orders", "err", err)
		page.Notice = adminNoticef("error", "Orders could not be loaded.")
	} else {
		page.Orders = result.Orders
		page.Total = result.Total
		page.TotalPages = (result.Total + per - 1) / per
		page.Names = adminCustomerNames(ctx, rt.st, result.Orders)
	}
	page.Pager = adminPager{Page: f.Page, PerPage: per, Total: page.Total,
		TotalPages: page.TotalPages, Base: "/admin/orders",
		Query: map[string]string{"status": f.Status, "q": f.Q, "sort": f.Sort}}

	if statuses, err := rt.st.OrderStatusCounts(ctx); err == nil {
		total := 0
		for _, s := range statuses {
			total += s.Count
		}
		for _, s := range statuses {
			share := 0
			if total > 0 {
				share = int(float64(s.Count) / float64(total) * 100)
			}
			page.Statuses = append(page.Statuses, adminStatusRow{
				Status: s.Status, Label: adminTitleize(s.Status), Count: s.Count,
				Share: share, Class: adminStatusClass(s.Status),
			})
		}
	}
	rt.console.page("orders", w, http.StatusOK, page)
}

// orderPage is the order detail screen.
type orderPage struct {
	adminBase
	Order       *store.Order
	Items       []store.OrderItem
	Customer    *store.Customer
	CustomerURL string
	NextStatus  []string
	Notes       []string
	Subtotal    string
	Shipping    string
	Tax         string
	Total       string
	Discount    string
	ShippingDoc string
	CanUpdate   bool
}

// handleAdminOrder renders one order.
func (rt *router) handleAdminOrder(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/orders", "not_found")
		return
	}
	order, err := rt.st.GetOrder(r.Context(), id)
	if err != nil {
		rt.consoleRedirectError(w, r, "/admin/orders", "not_found")
		return
	}
	base := rt.adminContext(r, "Order "+order.Number, "orders",
		adminCrumb{Label: "Orders", Href: "/admin/orders"},
		adminCrumb{Label: order.Number})
	page := orderPage{adminBase: base, Order: order, Items: order.Items,
		NextStatus: adminapi.AllowedTransitions(order.Status),
		CanUpdate:  true}
	page.Subtotal = formatMoney(order.SubtotalCents, order.Currency)
	page.Shipping = formatMoney(order.ShippingCents, order.Currency)
	page.Tax = formatMoney(order.TaxCents, order.Currency)
	page.Total = formatMoney(order.TotalCents, order.Currency)
	page.Discount = formatMoney(order.DiscountCents, order.Currency)
	page.ShippingDoc = prettyJSON(order.ShippingJSON)
	if order.CustomerID != nil {
		page.CustomerURL = "/admin/customers/" + strconv.FormatInt(*order.CustomerID, 10)
		if c, err := rt.st.GetCustomer(r.Context(), *order.CustomerID); err == nil {
			page.Customer = c
		}
	}
	for _, line := range strings.Split(order.Notes, "\n") {
		if strings.TrimSpace(line) != "" {
			page.Notes = append(page.Notes, strings.TrimSpace(line))
		}
	}
	rt.console.page("order", w, http.StatusOK, page)
}

// adminCustomerNames resolves customer names for a list of orders.
func adminCustomerNames(ctx context.Context, st *store.Store, orders []store.Order) map[int64]string {
	ids := make([]int64, 0, len(orders))
	seen := map[int64]bool{}
	for i := range orders {
		if orders[i].CustomerID != nil && !seen[*orders[i].CustomerID] {
			seen[*orders[i].CustomerID] = true
			ids = append(ids, *orders[i].CustomerID)
		}
	}
	if len(ids) == 0 {
		return map[int64]string{}
	}
	names, err := st.CustomerNames(ctx, ids)
	if err != nil {
		slog.Warn("admin: customer names", "err", err)
		return map[int64]string{}
	}
	return names
}

// prettyJSON renders a stored JSON document for a <pre> block.
func prettyJSON(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "{}"
	}
	return raw
}

// ---------------------------------------------------------------------------
// Customers
// ---------------------------------------------------------------------------

// customersPage is the shopper table.
type customersPage struct {
	adminBase
	Filters    customersFilters
	Search     string
	Customers  []store.Customer
	Rows       []customerListRow
	Lifetime   map[int64]string
	Total      int
	Page       int
	PerPage    int
	TotalPages int
	Pager      adminPager
	Currency   string
}

// customersFilters is the parsed customer filter state.
type customersFilters struct {
	Q    string
	Sort string
	Page int
}

// customerListRow is one shopper with its order summary.
type customerListRow struct {
	Customer      store.Customer
	Orders        int
	LifetimeCents int64
	Lifetime      string
	Status        string
}

// handleAdminCustomers renders the customer list.
func (rt *router) handleAdminCustomers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	search := strings.TrimSpace(q.Get("q"))
	page := atoiDefault(q.Get("page"), 1)
	if page < 1 {
		page = 1
	}
	const per = 20
	sortKey := orDefault(strings.ToLower(strings.TrimSpace(q.Get("sort"))), "newest")
	base := rt.adminContext(r, "Customers", "customers", adminCrumb{Label: "Customers"})
	view := customersPage{adminBase: base, Search: search, Page: page,
		Filters:  customersFilters{Q: search, Sort: sortKey, Page: page},
		Currency: currencyOf(r.Context(), rt.st),
		Lifetime: map[int64]string{}}
	rows, total, err := rt.st.ListCustomers(r.Context(), search, page, per)
	if err != nil {
		slog.Error("admin: list customers", "err", err)
		view.Notice = adminNoticef("error", "Customers could not be loaded.")
	}
	view.Customers = rows
	view.PerPage = per
	view.Total = total
	view.TotalPages = (total + per - 1) / per
	view.Pager = adminPager{Page: page, PerPage: per, Total: total,
		TotalPages: view.TotalPages, Base: "/admin/customers",
		Query: map[string]string{"q": search, "sort": sortKey}}
	summary := customerOrderSummary(r.Context(), rt.st, rows)
	for i := range rows {
		lifetime := view.Lifetime[rows[i].ID]
		if v, ok := summary[rows[i].ID]; ok {
			lifetime = formatMoney(v.cents, view.Currency)
			view.Lifetime[rows[i].ID] = lifetime
		}
		status := "active"
		if rows[i].Locked {
			status = "locked"
		}
		view.Rows = append(view.Rows, customerListRow{
			Customer:      rows[i],
			Orders:        summary[rows[i].ID].orders,
			LifetimeCents: summary[rows[i].ID].cents,
			Lifetime:      lifetime,
			Status:        status,
		})
	}
	rt.console.page("customers", w, http.StatusOK, view)
}

// customerPage is the customer detail screen.
type customerPage struct {
	adminBase
	Customer           *store.Customer
	Orders             []store.Order
	Lifetime           string
	OrderCount         int
	Total              string
	Average            string
	Locked             bool
	Address            string
	ShippingDoc        string
	BillingDoc         string
	Currency           string
	LifetimeValueCents int64
	CanLock            bool
}

// handleAdminCustomer renders one customer.
func (rt *router) handleAdminCustomer(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/customers", "not_found")
		return
	}
	customer, err := rt.st.GetCustomer(r.Context(), id)
	if err != nil {
		rt.consoleRedirectError(w, r, "/admin/customers", "not_found")
		return
	}
	base := rt.adminContext(r, customer.Name, "customers",
		adminCrumb{Label: "Customers", Href: "/admin/customers"},
		adminCrumb{Label: customer.Name})
	lifetime := mustLTV(rt.st, id)
	page := customerPage{adminBase: base, Customer: customer,
		Lifetime:           formatMoney(lifetime, "USD"),
		LifetimeValueCents: lifetime,
		Address:            prettyJSON(customer.AddressJSON),
		ShippingDoc:        prettyJSON(customer.AddressJSON),
		Currency:           currencyOf(r.Context(), rt.st),
		Locked:             customer.Locked,
		CanLock:            base.CanDelete}
	if doc := billingFromAddress(customer.AddressJSON); doc != "" {
		page.BillingDoc = doc
	}
	orders, err := rt.st.ListOrdersByCustomer(r.Context(), id, 25)
	if err == nil {
		page.Orders = orders
		page.OrderCount = len(orders)
		var sum int64
		for i := range orders {
			sum += orders[i].TotalCents
		}
		page.Total = formatMoney(sum, page.Currency)
		if page.OrderCount > 0 {
			page.Average = formatMoney(sum/int64(page.OrderCount), page.Currency)
		}
	}
	rt.console.page("customer", w, http.StatusOK, page)
}

// mustLTV reads a lifetime value, tolerating a repository error.
func mustLTV(st *store.Store, id int64) int64 {
	v, err := st.CustomerLifetimeValue(context.Background(), id)
	if err != nil {
		return 0
	}
	return v
}

// customerFormPage is the create/edit customer form.
type customerFormPage struct {
	adminBase
	Customer *store.Customer
	ID       int64
	Action   string
	Values   map[string]string
	Errors   map[string]string
	CanLock  bool
}

// handleAdminCustomerNew renders the create form.
func (rt *router) handleAdminCustomerNew(w http.ResponseWriter, r *http.Request) {
	base := rt.adminContext(r, "New customer", "customers",
		adminCrumb{Label: "Customers", Href: "/admin/customers"},
		adminCrumb{Label: "New customer"})
	rt.console.page("customer_form", w, http.StatusOK, customerFormPage{
		adminBase: base,
		Action:    "/admin/customers",
		Values:    map[string]string{},
		Errors:    map[string]string{},
	})
}

// handleAdminCustomerEdit renders the edit form.
func (rt *router) handleAdminCustomerEdit(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		rt.consoleRedirectError(w, r, "/admin/customers", "not_found")
		return
	}
	customer, err := rt.st.GetCustomer(r.Context(), id)
	if err != nil {
		rt.consoleRedirectError(w, r, "/admin/customers", "not_found")
		return
	}
	base := rt.adminContext(r, customer.Name, "customers",
		adminCrumb{Label: "Customers", Href: "/admin/customers"},
		adminCrumb{Label: customer.Name})
	rt.console.page("customer_form", w, http.StatusOK, customerFormPage{
		adminBase: base,
		Customer:  customer,
		ID:        id,
		Action:    "/admin/customers/" + strconv.FormatInt(id, 10),
		Values: map[string]string{
			"email":        customer.Email,
			"name":         customer.Name,
			"phone":        customer.Phone,
			"address_json": prettyJSON(customer.AddressJSON),
		},
		Errors:  map[string]string{},
		CanLock: base.CanDelete,
	})
}

// ---------------------------------------------------------------------------
// Settings and account
// ---------------------------------------------------------------------------

// settingsGroup is one fieldset of the settings form.
type settingsGroup struct {
	Key    string
	Title  string
	Hint   string
	Fields []settingsField
}

// settingsField is one input in the settings form.
type settingsField struct {
	Key     string
	Label   string
	Type    string // text | textarea | number | bool | json
	Value   string
	Hint    string
	Rowwide bool
}

// settingsPage is the website settings screen.
type settingsPage struct {
	adminBase
	Groups   []settingsGroup
	Audit    []store.AuditEntry
	Editable bool
}

// handleAdminSettings renders the settings form.
func (rt *router) handleAdminSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	base := rt.adminContext(r, "Settings", "settings", adminCrumb{Label: "Settings"})
	values := adminSettings(ctx, rt.st)
	page := settingsPage{adminBase: base, Editable: base.CanSettings}
	page.Groups = settingsSchema(values)
	if audit, err := rt.st.ListAudit(ctx, 10); err == nil {
		page.Audit = audit
	}
	rt.console.page("settings", w, http.StatusOK, page)
}

// settingsSchema describes the grouped settings form. The values are looked up
// from the store so the page always renders what is really persisted.
func settingsSchema(values map[string]string) []settingsGroup {
	get := func(key, def string) string {
		if v, ok := values[key]; ok && v != "" {
			return v
		}
		return def
	}
	boolVal := func(key string) string {
		if v, ok := values[key]; ok {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "1", "true", "yes", "on":
				return "1"
			default:
				return ""
			}
		}
		return ""
	}
	return []settingsGroup{
		{Key: "branding", Title: "Branding", Hint: "The name and promise shown across the storefront.",
			Fields: []settingsField{
				{Key: store.SettingSiteName, Label: "Store name", Type: "text", Value: get(store.SettingSiteName, "NEXUS")},
				{Key: store.SettingSiteTagline, Label: "Tagline", Type: "text", Value: get(store.SettingSiteTagline, "")},
			}},
		{Key: "hero", Title: "Hero copy", Hint: "The cinematic headline of the homepage.",
			Fields: []settingsField{
				{Key: store.SettingHeroEyebrow, Label: "Eyebrow", Type: "text", Value: get(store.SettingHeroEyebrow, "")},
				{Key: store.SettingHeroHeadline, Label: "Headline", Type: "text", Value: get(store.SettingHeroHeadline, ""), Rowwide: true},
				{Key: store.SettingHeroSubhead, Label: "Subheadline", Type: "textarea", Value: get(store.SettingHeroSubhead, ""), Rowwide: true},
				{Key: store.SettingHeroCTA, Label: "Call to action", Type: "text", Value: get(store.SettingHeroCTA, "")},
				{Key: store.SettingAnnounceOn, Label: "Show announcement bar", Type: "bool", Value: boolVal(store.SettingAnnounceOn)},
				{Key: store.SettingAnnounceText, Label: "Announcement text", Type: "text", Value: get(store.SettingAnnounceText, ""), Rowwide: true},
			}},
		{Key: "commerce", Title: "Commerce", Hint: "Currency, tax and delivery pricing.",
			Fields: []settingsField{
				{Key: store.SettingCurrency, Label: "Currency", Type: "text", Value: get(store.SettingCurrency, "USD"), Hint: "Three-letter ISO code."},
				{Key: store.SettingTaxRate, Label: "Tax rate", Type: "number", Value: get(store.SettingTaxRate, "0.08"), Hint: "Decimal, e.g. 0.08 for 8%."},
				{Key: store.SettingFreeShipAt, Label: "Free shipping over (cents)", Type: "number", Value: get(store.SettingFreeShipAt, "15000")},
				{Key: store.SettingFlatShip, Label: "Standard shipping (cents)", Type: "number", Value: get(store.SettingFlatShip, "900")},
				{Key: store.SettingExpressShip, Label: "Express shipping (cents)", Type: "number", Value: get(store.SettingExpressShip, "1900")},
				{Key: store.SettingPickupNote, Label: "Pickup note", Type: "textarea", Value: get(store.SettingPickupNote, ""), Rowwide: true},
			}},
		{Key: "contact", Title: "Contact and social", Hint: "Where customers reach support.",
			Fields: []settingsField{
				{Key: store.SettingSupportEmail, Label: "Support email", Type: "text", Value: get(store.SettingSupportEmail, "support@nexus.dev")},
				{Key: store.SettingSocials, Label: "Social links (JSON)", Type: "json", Value: get(store.SettingSocials, "{}"), Rowwide: true},
			}},
	}
}

// accountPage is the administrator account screen.
type accountPage struct {
	adminBase
	Activity      []store.AuditEntry
	Sessions      int
	PasswordError string
	PasswordSet   bool
}

// handleAdminAccount renders the signed-in administrator's account page.
func (rt *router) handleAdminAccount(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	base := rt.adminContext(r, "Account", "account",
		adminCrumb{Label: "Dashboard", Href: "/admin"},
		adminCrumb{Label: "Account"})
	page := accountPage{adminBase: base}
	if activity, err := rt.st.ListAuditForActor(ctx, base.Admin.Email, 15); err == nil {
		page.Activity = activity
	}
	if page.Activity == nil {
		page.Activity = []store.AuditEntry{}
	}
	if n, err := rt.activeSessions(ctx, base.Admin.ID); err == nil {
		page.Sessions = n
	}
	if r.URL.Query().Get("changed") == "1" {
		page.PasswordSet = true
	}
	if msg := strings.TrimSpace(r.URL.Query().Get("error")); msg != "" {
		page.PasswordError = adminNoticeCopy[msg]
		if page.PasswordError == "" {
			page.PasswordError = msg
		}
	}
	rt.console.page("account", w, http.StatusOK, page)
}

// activeSessions counts the live sessions of one administrator.
func (rt *router) activeSessions(ctx context.Context, adminID int64) (int, error) {
	rows, err := rt.st.DB().QueryContext(ctx,
		`SELECT COUNT(*) FROM sessions WHERE admin_id = ? AND expires_at > ?`,
		adminID, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return 0, err
		}
		return n, nil
	}
	return 0, rows.Err()
}

// ---------------------------------------------------------------------------
// Small helpers
// ---------------------------------------------------------------------------

func atoiDefault(v string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

// consoleRedirectError sends the browser back to a console page carrying an
// error code (rendered as a flash message by adminNoticeFromQuery).
func (rt *router) consoleRedirectError(w http.ResponseWriter, r *http.Request, target, code string) {
	redirectBack(w, r, withQuery(target, map[string]string{"error": code}))
}

// customerTotals is one shopper's order aggregate.
type customerTotals struct {
	orders int
	cents  int64
}

// customerOrderSummary aggregates order count and revenue for the customers on
// a page in a single query, so the shopper table never issues N+1 lookups.
func customerOrderSummary(ctx context.Context, st *store.Store, rows []store.Customer) map[int64]customerTotals {
	out := map[int64]customerTotals{}
	if len(rows) == 0 {
		return out
	}
	ids := make([]any, 0, len(rows))
	placeholders := make([]string, 0, len(rows))
	for i := range rows {
		ids = append(ids, rows[i].ID)
		placeholders = append(placeholders, "?")
	}
	query := `SELECT customer_id, COUNT(*), COALESCE(SUM(total_cents), 0)
		FROM orders WHERE customer_id IN (` + strings.Join(placeholders, ",") + `)
		GROUP BY customer_id`
	data, err := st.DB().QueryContext(ctx, query, ids...)
	if err != nil {
		slog.Warn("admin: customer order summary", "err", err)
		return out
	}
	defer data.Close()
	for data.Next() {
		var id int64
		var t customerTotals
		if err := data.Scan(&id, &t.orders, &t.cents); err == nil {
			out[id] = t
		}
	}
	return out
}

// billingFromAddress returns the billing half of a stored address document, or
// "" when the customer did not provide one.
func billingFromAddress(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return ""
	}
	var doc struct {
		Billing map[string]any `json:"billing"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil || doc.Billing == nil {
		return ""
	}
	data, err := json.MarshalIndent(doc.Billing, "", "  ")
	if err != nil {
		return ""
	}
	return string(data)
}
