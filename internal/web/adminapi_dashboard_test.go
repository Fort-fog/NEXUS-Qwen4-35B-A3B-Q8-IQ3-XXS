package web

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"nexus/internal/store"
)

// dashboardPayload mirrors the dashboard response.
type dashboardPayload struct {
	GeneratedAt string `json:"generated_at"`
	Windows     []struct {
		Window        string  `json:"window"`
		Since         string  `json:"since"`
		RevenueCents  int64   `json:"revenue_cents"`
		Revenue       string  `json:"revenue"`
		Orders        int     `json:"orders"`
		AverageCents  int64   `json:"average_order_cents"`
		UnitsSold     int64   `json:"units_sold"`
		DiscountCents int64   `json:"discount_cents"`
		ProductViews  int     `json:"product_views"`
		ConversionPct float64 `json:"conversion_pct"`
	} `json:"windows"`
	Series []chartPointJSON `json:"series"`
	Status []struct {
		Status string `json:"status"`
		Count  int    `json:"count"`
	} `json:"status_breakdown"`
	TopProducts []struct {
		ProductID    int64  `json:"product_id"`
		Name         string `json:"name"`
		UnitsSold    int64  `json:"units_sold"`
		RevenueCents int64  `json:"revenue_cents"`
	} `json:"top_products"`
	TopCategories []struct {
		Category     string `json:"category"`
		RevenueCents int64  `json:"revenue_cents"`
		UnitsSold    int64  `json:"units_sold"`
	} `json:"top_categories"`
	LowStock []struct {
		ProductID int64 `json:"product_id"`
		Stock     int   `json:"stock"`
		Threshold int   `json:"threshold"`
	} `json:"low_stock"`
	RecentOrders []orderRow     `json:"recent_orders"`
	Catalog      map[string]any `json:"catalog"`
	Customers    map[string]any `json:"customers"`
}

type chartPointJSON struct {
	Day           string  `json:"day"`
	RevenueCents  int64   `json:"revenue_cents"`
	Orders        int     `json:"orders"`
	Views         int     `json:"views"`
	UnitsSold     int     `json:"units_sold"`
	ConversionPct float64 `json:"conversion_pct"`
}

func fetchDashboard(t *testing.T, c *adminClient) dashboardPayload {
	t.Helper()
	env := c.mustOK(http.MethodGet, "/admin/api/dashboard", nil)
	var payload dashboardPayload
	c.data(t, env, &payload)
	return payload
}

// expectedWindow recomputes a window straight from the database so the test
// checks the aggregates rather than trusting them.
type expectedWindow struct {
	Revenue  int64
	Orders   int
	Units    int64
	Discount int64
}

func expectedTotals(t *testing.T, st *store.Store, since time.Time) expectedWindow {
	t.Helper()
	var out expectedWindow
	row := st.DB().QueryRowContext(t.Context(), `
		SELECT COALESCE(SUM(total_cents), 0), COUNT(*),
		       COALESCE(SUM(discount_cents), 0)
		  FROM orders
		 WHERE created_at >= ? AND status NOT IN ('cancelled', 'refunded')`,
		since.UTC())
	if err := row.Scan(&out.Revenue, &out.Orders, &out.Discount); err != nil {
		t.Fatalf("recompute window totals: %v", err)
	}
	var units interface{}
	err := st.DB().QueryRowContext(t.Context(), `
		SELECT COALESCE(SUM(oi.quantity), 0)
		  FROM order_items oi JOIN orders o ON o.id = oi.order_id
		 WHERE o.created_at >= ? AND o.status NOT IN ('cancelled', 'refunded')`,
		since.UTC()).Scan(&units)
	if err != nil {
		t.Fatalf("recompute units: %v", err)
	}
	switch v := units.(type) {
	case int64:
		out.Units = v
	case int:
		out.Units = int64(v)
	default:
		t.Fatalf("unexpected units type %T", units)
	}
	return out
}

func TestAdminDashboardReconcilesWithSeededOrders(t *testing.T) {
	env := seededAdminEnv(t)
	c := env.client
	payload := fetchDashboard(t, c)

	if len(payload.Windows) != 4 {
		t.Fatalf("dashboard returned %d windows, want 4", len(payload.Windows))
	}
	for _, win := range payload.Windows {
		since := store.WindowStart(win.Window, time.Now().UTC())
		want := expectedTotals(t, env.env.st, since)
		if win.RevenueCents != want.Revenue {
			t.Errorf("%s revenue = %d, want %d", win.Window, win.RevenueCents, want.Revenue)
		}
		if win.Orders != want.Orders {
			t.Errorf("%s orders = %d, want %d", win.Window, win.Orders, want.Orders)
		}
		if win.UnitsSold != want.Units {
			t.Errorf("%s units = %d, want %d", win.Window, win.UnitsSold, want.Units)
		}
		if win.DiscountCents != want.Discount {
			t.Errorf("%s discounts = %d, want %d", win.Window, win.DiscountCents, want.Discount)
		}
		if win.Orders > 0 && win.AverageCents != win.RevenueCents/int64(win.Orders) {
			t.Errorf("%s average = %d, want %d", win.Window, win.AverageCents,
				win.RevenueCents/int64(win.Orders))
		}
		// Conversion is orders against recorded product views; a window with
		// no orders simply has a zero rate.
		if win.Orders > 0 && win.ProductViews == 0 {
			t.Errorf("%s reports %d orders but no product views to convert", win.Window, win.Orders)
		}
		if win.ConversionPct < 0 || win.ConversionPct > 100 {
			t.Errorf("%s conversion = %v, want a percentage between 0 and 100", win.Window, win.ConversionPct)
		}
	}

	// The revenue series is gap-filled and its totals match the 30d window.
	if len(payload.Series) == 0 {
		t.Fatal("the dashboard has no revenue series")
	}
	var seriesRevenue int64
	for _, p := range payload.Series {
		seriesRevenue += p.RevenueCents
	}
	month := windowOf(payload, "30d")
	if month.RevenueCents != seriesRevenue {
		t.Errorf("series revenue %d does not match the 30d window %d", seriesRevenue, month.RevenueCents)
	}
	// Days are strictly increasing and in YYYY-MM-DD order.
	for i := 1; i < len(payload.Series); i++ {
		if payload.Series[i].Day <= payload.Series[i-1].Day {
			t.Fatalf("series is not ordered by day: %s then %s",
				payload.Series[i-1].Day, payload.Series[i].Day)
		}
	}

	// The status breakdown covers every order created in the window.
	var statusTotal int
	statusTotalWant := int(countOrdersSince(t, env.env.st, store.WindowStart("30d", time.Now().UTC())))
	for _, row := range payload.Status {
		statusTotal += row.Count
	}
	if statusTotal != statusTotalWant {
		t.Errorf("status breakdown totals %d orders, want %d", statusTotal, statusTotalWant)
	}

	// The top products and categories are ordered by revenue and non-empty.
	if len(payload.TopProducts) == 0 || len(payload.TopProducts) > 10 {
		t.Fatalf("top products = %d rows, want between 1 and 10", len(payload.TopProducts))
	}
	for i := 1; i < len(payload.TopProducts); i++ {
		if payload.TopProducts[i].RevenueCents > payload.TopProducts[i-1].RevenueCents {
			t.Errorf("top products are not ordered by revenue at position %d", i)
		}
	}
	if len(payload.TopCategories) == 0 {
		t.Error("the dashboard has no category breakdown")
	}
	for i := 1; i < len(payload.TopCategories); i++ {
		if payload.TopCategories[i].RevenueCents > payload.TopCategories[i-1].RevenueCents {
			t.Errorf("top categories are not ordered by revenue at position %d", i)
		}
	}

	// The low stock list only holds products at or below their threshold, and
	// matches the dedicated endpoint.
	for _, row := range payload.LowStock {
		if row.Stock > row.Threshold {
			t.Errorf("low stock row %d has stock %d above threshold %d",
				row.ProductID, row.Stock, row.Threshold)
		}
	}
	low := c.mustOK(http.MethodGet, "/admin/api/inventory/low-stock", nil)
	var lowPage struct {
		Data []struct {
			ProductID int64 `json:"product_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(mustBytes(low), &lowPage); err != nil {
		t.Fatalf("decode low stock page: %v", err)
	}
	if len(lowPage.Data) < len(payload.LowStock) {
		t.Errorf("the low stock endpoint returns %d rows, fewer than the dashboard's %d",
			len(lowPage.Data), len(payload.LowStock))
	}

	// Recent orders and the catalogue/customers blocks are populated.
	if len(payload.RecentOrders) == 0 {
		t.Error("the dashboard shows no recent orders")
	}
	if _, ok := payload.Catalog["Products"]; !ok {
		t.Errorf("the catalogue block is missing product counts: %v", payload.Catalog)
	}
	if _, ok := payload.Customers["Total"]; !ok {
		t.Errorf("the customer block has no total: %v", payload.Customers)
	}
}

func TestAdminChartSeries(t *testing.T) {
	c := seededAdminEnv(t).client

	for _, metric := range []string{"revenue", "orders", "conversion"} {
		env := c.mustOK(http.MethodGet, "/admin/api/charts/series?metric="+metric+"&range=30d", nil)
		var page struct {
			Data []chartPointJSON `json:"data"`
			Meta *apiMeta         `json:"meta"`
		}
		if err := json.Unmarshal(mustBytes(env), &page); err != nil {
			t.Fatalf("decode chart for %s: %v", metric, err)
		}
		if len(page.Data) == 0 {
			t.Fatalf("the %s chart has no points", metric)
		}
		for _, p := range page.Data {
			if len(p.Day) != 10 {
				t.Errorf("day %q is not YYYY-MM-DD", p.Day)
			}
		}
		if metric == "orders" {
			for _, p := range page.Data {
				if p.RevenueCents != 0 {
					t.Errorf("the orders chart carries revenue %d on %s", p.RevenueCents, p.Day)
				}
			}
		}
		if metric == "conversion" {
			views := 0
			for _, p := range page.Data {
				views += p.Views
			}
			if views == 0 {
				t.Error("the conversion chart reports no product views for the seeded demo data")
			}
		}
	}

	// Every supported window works and the 7d window is shorter than the 30d.
	short := c.mustOK(http.MethodGet, "/admin/api/charts/series?metric=revenue&range=7d", nil)
	var shortPage struct {
		Data []chartPointJSON `json:"data"`
	}
	if err := json.Unmarshal(mustBytes(short), &shortPage); err != nil {
		t.Fatalf("decode the 7d chart: %v", err)
	}
	long := c.mustOK(http.MethodGet, "/admin/api/charts/series?metric=revenue&range=30d", nil)
	var longPage struct {
		Data []chartPointJSON `json:"data"`
	}
	if err := json.Unmarshal(mustBytes(long), &longPage); err != nil {
		t.Fatalf("decode the 30d chart: %v", err)
	}
	if len(shortPage.Data) >= len(longPage.Data) {
		t.Errorf("the 7d chart has %d points, the 30d chart %d", len(shortPage.Data), len(longPage.Data))
	}

	// Unknown metrics and windows are rejected with a field error.
	env := c.mustFail(http.MethodGet, "/admin/api/charts/series?metric=feelings", nil, http.StatusBadRequest)
	if env.Error.Fields["metric"] == "" {
		t.Errorf("unknown metric not reported: %v", env.Error.Fields)
	}
	env = c.mustFail(http.MethodGet, "/admin/api/charts/series?range=9000d", nil, http.StatusBadRequest)
	if env.Error.Fields["range"] == "" {
		t.Errorf("unknown range not reported: %v", env.Error.Fields)
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// windowOf returns the named window from a dashboard payload.
func windowOf(payload dashboardPayload, name string) struct {
	Window        string
	RevenueCents  int64
	Orders        int
	ProductViews  int
	ConversionPct float64
} {
	out := struct {
		Window        string
		RevenueCents  int64
		Orders        int
		ProductViews  int
		ConversionPct float64
	}{}
	for _, w := range payload.Windows {
		if w.Window == name {
			out.Window = w.Window
			out.RevenueCents = w.RevenueCents
			out.Orders = w.Orders
			out.ProductViews = w.ProductViews
			out.ConversionPct = w.ConversionPct
			return out
		}
	}
	return out
}

// countOrdersSince counts orders created at or after a moment.
func countOrdersSince(t *testing.T, st *store.Store, since time.Time) int64 {
	t.Helper()
	var n int64
	err := st.DB().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM orders WHERE created_at >= ?`, since.UTC()).Scan(&n)
	if err != nil {
		t.Fatalf("count orders: %v", err)
	}
	return n
}
