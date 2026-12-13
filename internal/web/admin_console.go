package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"nexus/internal/adminapi"
	"nexus/internal/config"
	"nexus/internal/store"
	"nexus/internal/web/authmiddleware"
)

// This file renders the administration console: the server-rendered pages
// (dashboard, catalogue, inventory, orders, customers, settings, account)
// that wrap the JSON API implemented by internal/adminapi.
//
// The pages are progressive enhancement: every screen carries real data and
// every mutation has a plain HTML form behind it, so the console stays fully
// usable without JavaScript. The modules under /static/js only add the
// interactive layer (charts, optimistic toggles, filters, modals).

// adminTemplateDir is where the console templates live.
const adminTemplateDir = "templates/admin"

// adminPageFiles maps the console page key to its template file. Each file
// defines the "page" block that admin/layout.html drops into the shared shell.
var adminPageFiles = []string{
	"dashboard", "products", "product_form", "categories", "inventory",
	"orders", "order", "customers", "customer", "customer_form",
	"settings", "account",
}

// adminRenderer owns one parsed template set per console page. Building the
// sets up front keeps template errors a start-up problem, not a request-time
// surprise.
type adminRenderer struct {
	pages map[string]*template.Template
	cfg   config.Config
}

func newAdminRenderer(cfg config.Config) *adminRenderer {
	r := &adminRenderer{cfg: cfg, pages: map[string]*template.Template{}}
	for _, page := range adminPageFiles {
		tpl := template.New("admin").Funcs(adminFuncs())
		tpl = template.Must(tpl.ParseFS(adminTemplateFS,
			adminTemplateDir+"/layout.html",
			adminTemplateDir+"/partials.html",
			adminTemplateDir+"/"+page+".html"))
		r.pages[page] = template.Must(tpl.Clone())
	}
	return r
}

// render writes one console page.
func (r *adminRenderer) render(w http.ResponseWriter, status int, page string, data any) {
	tpl, ok := r.pages[page]
	if !ok {
		renderErrorPage(w, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := tpl.ExecuteTemplate(w, "admin/layout", data); err != nil {
		slog.Error("admin: render console page", "page", page, "err", err)
	}
}

// page renders a console page (the name used by the handlers).
func (r *adminRenderer) page(name string, w http.ResponseWriter, status int, data any) {
	r.render(w, status, name, data)
}

// renderString renders a console page into a string (used by tests and by the
// error paths that need to re-show a form with validation messages).
func (r *adminRenderer) renderString(page string, data any) (string, error) {
	tpl, ok := r.pages[page]
	if !ok {
		return "", fmt.Errorf("admin: unknown page %q", page)
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "admin/layout", data); err != nil {
		return buf.String(), err
	}
	return buf.String(), nil
}

// ---------------------------------------------------------------------------
// Shared shell data
// ---------------------------------------------------------------------------

// adminNavItem is one sidebar entry.
type adminNavItem struct {
	Key   string
	Label string
	Href  string
	Icon  string
	Badge int
}

// adminNav returns the sidebar in display order. The badge count is filled in
// per request (low-stock alerts).
func adminNav(lowStock int) []adminNavItem {
	return []adminNavItem{
		{Key: "dashboard", Label: "Dashboard", Href: "/admin", Icon: "grid"},
		{Key: "products", Label: "Products", Href: "/admin/products", Icon: "box"},
		{Key: "categories", Label: "Categories", Href: "/admin/categories", Icon: "layers"},
		{Key: "inventory", Label: "Inventory", Href: "/admin/inventory", Icon: "stack"},
		{Key: "orders", Label: "Orders", Href: "/admin/orders", Icon: "receipt"},
		{Key: "customers", Label: "Customers", Href: "/admin/customers", Icon: "users"},
		{Key: "settings", Label: "Settings", Href: "/admin/settings", Icon: "sliders"},
		{Key: "account", Label: "Account", Href: "/admin/account", Icon: "user"},
	}
}

// adminCrumb is one breadcrumb entry.
type adminCrumb struct {
	Label string
	Href  string
}

// adminNotice is the flash message shown after a redirect.
type adminNotice struct {
	Kind    string // success | error | info
	Message string
}

// adminBase is embedded by every console view: the shell data the layout needs.
type adminBase struct {
	Title       string
	Subtitle    string
	Active      string
	Nav         []adminNavItem
	Crumbs      []adminCrumb
	Notice      *adminNotice
	Admin       *store.Admin
	Session     *store.Session
	CSRFToken   string
	Version     string
	CanDelete   bool
	CanSettings bool

	// Search is the topbar search box: every console section owns one.
	SearchAction      string
	SearchName        string
	SearchValue       string
	SearchPlaceholder string

	// Primary is the page-level call to action rendered in the page header.
	PrimaryLabel string
	PrimaryHref  string
}

// ---------------------------------------------------------------------------
// Console plumbing shared by the page handlers
// ---------------------------------------------------------------------------

// adminContext extracts the shell data common to every console page.
func (rt *router) adminContext(r *http.Request, title, active string, crumbs ...adminCrumb) adminBase {
	base := adminBase{
		Title:     title,
		Active:    active,
		Version:   assetVersion,
		CSRFToken: authmiddleware.CSRFTokenFromContext(r.Context()),
	}
	if admin, ok := authmiddleware.AdminFromContext(r.Context()); ok {
		base.Admin = admin
		base.CanDelete = admin.Role == "superadmin"
		base.CanSettings = admin.Role == "superadmin"
	}
	if sess, ok := authmiddleware.SessionFromContext(r.Context()); ok {
		base.Session = sess
	}
	base.SearchAction = "/admin/products"
	base.SearchName = "q"
	base.SearchPlaceholder = "Search products, SKU or brand"
	if len(crumbs) == 0 && title != "" {
		crumbs = []adminCrumb{{Label: title}}
	}
	base.Crumbs = crumbs
	low := 0
	if rows, err := rt.st.ListAdminLowStock(r.Context(), 200); err == nil {
		low = len(rows)
	}
	base.Nav = adminNav(low)
	if notice := adminNoticeFromQuery(r); notice != nil {
		base.Notice = notice
	}
	return base
}

// adminNoticeFromQuery turns ?notice= / ?error= into a flash message so a form
// post can redirect (303) and still tell the operator what happened without
// JavaScript.
func adminNoticeFromQuery(r *http.Request) *adminNotice {
	q := r.URL.Query()
	kind := "success"
	msg := ""
	switch code := strings.TrimSpace(q.Get("notice")); code {
	case "saved":
		msg = adminNoticeCopy[code]
	case "created":
		msg = adminNoticeCopy[code]
	case "deleted":
		msg = adminNoticeCopy[code]
	case "moved":
		msg = adminNoticeCopy[code]
	case "status":
		msg = adminNoticeCopy[code]
	case "":
	default:
		kind, msg = "success", code
	}
	if msg == "" {
		if code := strings.TrimSpace(q.Get("error")); code != "" {
			kind = "error"
			if text, ok := adminNoticeCopy[code]; ok {
				msg = text
			} else {
				msg = code
			}
		}
	}
	if msg == "" {
		return nil
	}
	return &adminNotice{Kind: kind, Message: msg}
}

// adminNoticeCopy is the human wording for the redirect codes.
var adminNoticeCopy = map[string]string{
	"saved":         "Changes saved.",
	"created":       "Record created.",
	"deleted":       "Record deleted.",
	"moved":         "Sort order updated.",
	"status":        "Order status updated.",
	"stocked":       "Inventory adjusted.",
	"locked":        "Account locked.",
	"unlocked":      "Account unlocked.",
	"invalid":       "Some fields need your attention.",
	"forbidden":     "Your role is not allowed to perform that action.",
	"not_found":     "That record no longer exists.",
	"conflict":      "That change conflicts with an existing record.",
	"csrf_failed":   "Your sign-in expired. Please try again.",
	"negative":      "That adjustment would take stock below zero.",
	"transition":    "That status change is not allowed from here.",
	"category_busy": "Move the products out of this category first.",
}

// redirectBack sends the browser to a URL with a 303 (the pattern every form
// post in the console uses).
func redirectBack(w http.ResponseWriter, r *http.Request, target string) {
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// withQuery appends or replaces query parameters on a path.
func withQuery(path string, set map[string]string, drop ...string) string {
	u, err := url.Parse(path)
	if err != nil {
		return path
	}
	q := u.Query()
	for _, k := range drop {
		q.Del(k)
	}
	for k, v := range set {
		if v == "" {
			q.Del(k)
		} else {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// ---------------------------------------------------------------------------
// Template helpers
// ---------------------------------------------------------------------------

func adminFuncs() template.FuncMap {
	f := siteFuncs()
	f["adminTime"] = func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		return t.UTC().Format("02 Jan 2006 15:04")
	}
	f["shortDate"] = func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		return t.UTC().Format("02 Jan 2006")
	}
	f["dayLabel"] = func(day string) string {
		t, err := time.Parse("2006-01-02", day)
		if err != nil {
			return day
		}
		return t.Format("02 Jan")
	}
	f["stockState"] = adminStockState
	f["stockClass"] = adminStockClass
	f["stockLabel"] = adminStockLabel
	f["statusClass"] = adminStatusClass
	f["nextStatuses"] = adminapi.AllowedTransitions
	f["titleize"] = adminTitleize
	f["pct"] = func(n, d int) string {
		if d <= 0 {
			return "0%"
		}
		return strconv.Itoa(int(float64(n)/float64(d)*100+0.5)) + "%"
	}
	f["pctFloat"] = func(n float64) string { return fmt.Sprintf("%.1f%%", n) }
	f["plural"] = func(n int, one, many string) string {
		if n == 1 {
			return one
		}
		return many
	}
	f["money"] = func(cents int64) string { return formatMoney(cents, "USD") }
	f["moneyIn"] = func(cents int64, currency string) string {
		if currency == "" {
			currency = "USD"
		}
		return formatMoney(cents, currency)
	}
	f["centsToUnits"] = func(cents int64) string {
		return strconv.FormatFloat(float64(cents)/100, 'f', -1, 64)
	}
	f["unitsToCents"] = func(units string) int64 {
		v, err := strconv.ParseFloat(strings.TrimSpace(units), 64)
		if err != nil {
			return 0
		}
		return int64(v*100 + 0.5)
	}
	f["query"] = func(base map[string]string, set map[string]string) string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range set {
			out[k] = v
		}
		var parts []string
		keys := make([]string, 0, len(out))
		for k := range out {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if out[k] == "" {
				continue
			}
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(out[k]))
		}
		if len(parts) == 0 {
			return ""
		}
		return "?" + strings.Join(parts, "&")
	}
	f["nextStatuses"] = adminapi.AllowedTransitions
	f["titleize"] = adminTitleize
	f["statusClass"] = adminStatusClass
	f["windowLabel"] = windowLabel
	f["dict"] = templateDict
	f["custName"] = func(names map[int64]string, id *int64) string {
		if id == nil {
			return "guest"
		}
		if name, ok := names[*id]; ok && strings.TrimSpace(name) != "" {
			return name
		}
		return "Customer"
	}
	f["hasPrefix"] = strings.HasPrefix
	f["contains"] = strings.Contains
	f["json"] = func(v any) template.JS {
		data, err := marshalJSON(v)
		if err != nil {
			return template.JS("null")
		}
		return template.JS(data)
	}
	f["attr"] = func(k, v string) template.HTMLAttr {
		return template.HTMLAttr(k + `="` + template.HTMLEscapeString(v) + `"`)
	}
	return f
}

// adminStockState classifies a product's inventory.
func adminStockState(p *store.Product) string {
	switch {
	case p.Stock <= 0:
		return "out"
	case p.Stock <= p.LowStockThreshold:
		return "low"
	default:
		return "in"
	}
}

func adminStockClass(state string) string {
	switch state {
	case "out":
		return "badge badge--danger"
	case "low":
		return "badge badge--warning"
	default:
		return "badge badge--success"
	}
}

func adminStockLabel(state string) string {
	switch state {
	case "out":
		return "Out of stock"
	case "low":
		return "Low stock"
	default:
		return "In stock"
	}
}

// adminStatusClass maps an order status onto a colour class.
func adminStatusClass(status string) string {
	switch status {
	case store.OrderStatusPending:
		return "chip chip--muted"
	case store.OrderStatusPaid:
		return "chip chip--info"
	case store.OrderStatusPacked:
		return "chip chip--warning"
	case store.OrderStatusShipped:
		return "chip chip--info"
	case store.OrderStatusDelivered:
		return "chip chip--success"
	case store.OrderStatusCancelled:
		return "chip chip--danger"
	case store.OrderStatusRefunded:
		return "chip chip--muted"
	default:
		return "chip chip--muted"
	}
}

// adminTitleize prettifies an order status or enum value.
func adminTitleize(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "_", " ")
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// marshalJSON renders a value for the inline chart data island.
func marshalJSON(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// adminNoticef builds a notice pointer.
func adminNoticef(kind, format string, args ...any) *adminNotice {
	return &adminNotice{Kind: kind, Message: fmt.Sprintf(format, args...)}
}

// discard drains a request body (used by handlers that reject a request early).
func discard(r *http.Request) {
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, maxCredentialBody))
}

// consoleStore is a convenience accessor so the page handlers read naturally.
func (rt *router) consoleStore() *store.Store { return rt.st }

// adminSettings loads the settings map the console pages need, ignoring errors
// (a missing setting simply renders empty).
func adminSettings(ctx context.Context, st *store.Store) map[string]string {
	values, err := st.GetSettings(ctx)
	if err != nil {
		slog.Warn("admin: load settings", "err", err)
		return map[string]string{}
	}
	return values
}

// templateDict builds a map from alternating key/value arguments, the shape
// partial templates are called with: {{template "x" (dict "A" 1 "B" 2)}}. It
// tolerates an odd argument list by ignoring the trailing value, so a template
// can never panic the renderer over a typo.
func templateDict(values ...any) map[string]any {
	out := make(map[string]any, len(values)/2)
	for i := 0; i+1 < len(values); i += 2 {
		key, ok := values[i].(string)
		if !ok {
			continue
		}
		out[key] = values[i+1]
	}
	return out
}
