package adminapi

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"nexus/internal/store"
)

// windowResponse is the numbers of one window.
type windowResponse struct {
	Window        string  `json:"window"`
	Since         string  `json:"since"`
	RevenueCents  int64   `json:"revenue_cents"`
	Revenue       string  `json:"revenue"`
	Orders        int     `json:"orders"`
	AverageCents  int64   `json:"average_order_cents"`
	Average       string  `json:"average_order"`
	UnitsSold     int64   `json:"units_sold"`
	DiscountCents int64   `json:"discount_cents"`
	ProductViews  int     `json:"product_views"`
	ConversionPct float64 `json:"conversion_pct"`
}

// Dashboard GET /admin/api/dashboard
func (a *API) Dashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := time.Now().UTC()

	windows := []string{"today", "7d", "30d", "120d"}
	windowOut := make([]windowResponse, 0, len(windows))
	for _, name := range windows {
		since := store.WindowStart(name, now)
		totals, err := a.st.WindowSummary(ctx, since)
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		views, err := a.st.CountProductViewsSince(ctx, since)
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		windowOut = append(windowOut, windowResponse{
			Window: name, Since: formatTime(since),
			RevenueCents: totals.RevenueCents, Revenue: formatCents(totals.RevenueCents, "USD"),
			Orders: totals.Orders, AverageCents: totals.AverageCents,
			Average: formatCents(totals.AverageCents, "USD"), UnitsSold: totals.UnitsSold,
			DiscountCents: totals.DiscountCents, ProductViews: views,
			ConversionPct: round(pct(int64(totals.Orders), int64(views)), 2),
		})
	}

	// 30-day revenue series, gap-filled so the chart has a point per day.
	seriesSince := store.WindowStart("30d", now)
	series, err := a.revenueSeries(ctx, seriesSince, now)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}

	statuses, err := a.st.StatusTotals(ctx, seriesSince)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	statusBreakdown := make([]map[string]any, 0, len(statuses))
	for _, sc := range statuses {
		statusBreakdown = append(statusBreakdown, map[string]any{
			"status": sc.Status, "count": sc.Count,
		})
	}

	topProducts, err := a.st.TopProductsSince(ctx, seriesSince, 10)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	categories, err := a.st.CategoryRevenueSince(ctx, seriesSince)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	lowStock, err := a.st.ListAdminLowStock(ctx, 10)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	catalog, err := a.st.CatalogStats(ctx)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	customers, err := a.st.CustomerStats(ctx, now)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}

	orderPage, err := a.st.ListOrders(ctx, store.OrderQuery{
		Page: 1, PageSize: 8, Sort: "newest",
	})
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	names := a.orderNames(ctx, orderPage.Orders)
	recent := make([]orderView, 0, len(orderPage.Orders))
	for i := range orderPage.Orders {
		recent = append(recent, *a.orderView(&orderPage.Orders[i], nameFor(orderPage.Orders[i].CustomerID, names, orderPage.Orders[i].Email), false))
	}

	lowViews := make([]lowStockView, 0, len(lowStock))
	for _, l := range lowStock {
		lowViews = append(lowViews, lowStockView{
			ProductID: l.ID, Name: l.Name, SKU: l.SKU, Brand: l.Brand, Stock: l.Stock,
			Threshold: l.Threshold, PriceCents: l.PriceCents, Price: formatCents(l.PriceCents, "USD"),
			Category: l.Category, Published: l.Published, LastMovedAt: l.LastMovedAt,
		})
	}

	writeData(w, http.StatusOK, map[string]any{
		"generated_at":     formatTime(now),
		"windows":          windowOut,
		"series":           series,
		"status_breakdown": statusBreakdown,
		"top_products":     topProducts,
		"top_categories":   categories,
		"low_stock":        lowViews,
		"recent_orders":    recent,
		"catalog":          catalog,
		"customers":        customers,
	})
}

// ChartSeries GET /admin/api/charts/series?metric=...&range=...
//
// Serves the interactive charts: revenue, orders, conversion or stock
// movements over a named window, one point per UTC day.
func (a *API) ChartSeries(w http.ResponseWriter, r *http.Request) {
	metric := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("metric")))
	if metric == "" {
		metric = "revenue"
	}
	window := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("range")))
	if window == "" {
		window = "30d"
	}
	now := time.Now().UTC()
	if _, ok := chartWindows[window]; !ok {
		writeValidation(w, "chart", ValidationErrors{
			{Field: "range", Message: "must be one of " + strings.Join(sortedKeys(chartWindows), ", ")},
		})
		return
	}
	if _, ok := chartMetrics[metric]; !ok {
		writeValidation(w, "chart", ValidationErrors{
			{Field: "metric", Message: "must be one of " + strings.Join(sortedKeys(chartMetrics), ", ")},
		})
		return
	}
	since := store.WindowStart(window, now)

	series, err := a.revenueSeries(r.Context(), since, now)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if metric != "revenue" && metric != "orders" {
		views, err := a.st.ViewsSince(r.Context(), since)
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		viewsByDay := map[string]int{}
		for _, d := range views {
			viewsByDay[d.Day] = d.Orders
		}
		for i := range series {
			series[i].Views = viewsByDay[series[i].Day]
			series[i].ConversionPct = round(pct(int64(series[i].Orders), int64(series[i].Views)), 2)
		}
	}
	switch metric {
	case "orders":
		for i := range series {
			series[i].RevenueCents = 0
			series[i].Revenue = ""
		}
	case "conversion":
		// Keep both halves: the chart needs revenue as the tooltip context.
	}

	total := chartPoint{}
	for _, p := range series {
		total.RevenueCents += p.RevenueCents
		total.Orders += p.Orders
		total.Views += p.Views
		total.UnitsSold += p.UnitsSold
	}
	total.Revenue = formatCents(total.RevenueCents, "USD")

	writePage(w, http.StatusOK, series, len(series), 1, len(series), map[string]any{
		"metric": metric, "range": window, "since": formatTime(since),
		"totals": total,
	})
}

// chartPoint is one day of a chart series.
type chartPoint struct {
	Day           string  `json:"day"`
	RevenueCents  int64   `json:"revenue_cents"`
	Revenue       string  `json:"revenue"`
	Orders        int     `json:"orders"`
	Views         int     `json:"views"`
	UnitsSold     int     `json:"units_sold"`
	ConversionPct float64 `json:"conversion_pct"`
}

// chartWindows are the accepted ?range= values (the store understands them
// too, this table only bounds the input).
var chartWindows = map[string]bool{
	"today": true, "7d": true, "30d": true, "90d": true, "120d": true, "365d": true,
}

// chartMetrics are the accepted ?metric= values.
var chartMetrics = map[string]bool{
	"revenue": true, "orders": true, "conversion": true,
}

// revenueSeries builds a gap-free daily revenue series between since and now.
func (a *API) revenueSeries(ctx context.Context, since, now time.Time) ([]chartPoint, error) {
	rows, err := a.st.RevenueSince(ctx, since)
	if err != nil {
		return nil, err
	}
	byDay := map[string]chartPoint{}
	for _, d := range rows {
		byDay[d.Day] = chartPoint{
			Day: d.Day, RevenueCents: d.RevenueCents, Orders: d.Orders,
			Revenue: formatCents(d.RevenueCents, "USD"),
		}
	}
	units, err := a.unitsSoldByDay(ctx, since)
	if err != nil {
		return nil, err
	}
	out := make([]chartPoint, 0, int(now.Sub(since).Hours()/24)+2)
	for day := store.DayStartUTC(since); !day.After(store.DayStartUTC(now)); day = day.AddDate(0, 0, 1) {
		key := day.Format("2006-01-02")
		point, ok := byDay[key]
		if !ok {
			point = chartPoint{Day: key, Revenue: formatCents(0, "USD")}
		}
		point.UnitsSold = units[key]
		point.ConversionPct = round(pct(int64(point.Orders), int64(point.Views)), 2)
		out = append(out, point)
	}
	return out, nil
}

// unitsSoldByDay sums the units purchased per day.
func (a *API) unitsSoldByDay(ctx context.Context, since time.Time) (map[string]int, error) {
	return a.st.UnitsSoldByDay(ctx, since)
}

// sortedKeys renders a stable key list for error messages.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// round rounds to n decimals without pulling in a formatting dependency.
func round(f float64, places int) float64 {
	factor := 1.0
	for i := 0; i < places; i++ {
		factor *= 10
	}
	return float64(int64(f*factor+0.5)) / factor
}
