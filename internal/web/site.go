package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"nexus/internal/catalog"
	"nexus/internal/config"
	"nexus/internal/imgsvc"
	"nexus/internal/shop"
	"nexus/internal/store"
)

// The storefront renders server-side HTML with html/template plus small
// vanilla ES modules. Everything is embedded in the binary, so the site works
// offline and has no build step and no CDN dependencies.
var siteTemplateFS = adminTemplateFS

const siteTemplateDir = "templates/site"

// assetVersion busts the browser cache for the stylesheet and the modules.
// Bump it whenever the assets change in an incompatible way.
const assetVersion = "4"

// siteTemplateFiles lists every storefront page. Each file defines the
// "content" block that layout.html drops into the shared chrome; a template
// set is built per page so the block name never collides.
var siteTemplateFiles = []struct {
	Name string
	File string
}{
	{"home", "home.html"},
	{"catalog", "catalog.html"},
	{"product", "product.html"},
	{"cart", "cart.html"},
	{"checkout", "checkout.html"},
	{"order", "order.html"},
	{"message", "message.html"},
}

// siteRenderer owns the parsed template sets and the shared chrome data.
type siteRenderer struct {
	pages map[string]*template.Template
	cfg   config.Config
}

func newSiteRenderer(cfg config.Config) *siteRenderer {
	r := &siteRenderer{cfg: cfg, pages: map[string]*template.Template{}}
	funcs := siteFuncs()
	for _, page := range siteTemplateFiles {
		tpl := template.New("site").Funcs(funcs)
		tpl = template.Must(tpl.ParseFS(siteTemplateFS,
			siteTemplateDir+"/layout.html",
			siteTemplateDir+"/partials.html",
			siteTemplateDir+"/"+page.File))
		r.pages[page.Name] = template.Must(tpl.Clone())
	}
	return r
}

// fragment renders one page's content block without the shared chrome. The
// storefront uses it to swap a region in place, so the client never has to
// re-implement the server's markup and the two can never drift apart.
func (r *siteRenderer) fragment(name string, w http.ResponseWriter, status int, data any) {
	tpl, ok := r.pages[name]
	if !ok {
		renderErrorPage(w, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	// The body is personalised by the basket cookie, so it must not be shared
	// between visitors or replayed from a cache.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := tpl.ExecuteTemplate(w, "content", data); err != nil {
		slog.Error("site: render fragment", "page", name, "err", err)
	}
}

// page renders one storefront page.
func (r *siteRenderer) page(name string, w http.ResponseWriter, status int, data any) {
	tpl, ok := r.pages[name]
	if !ok {
		renderErrorPage(w, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.WriteHeader(status)
	if err := tpl.ExecuteTemplate(w, "layout", data); err != nil {
		// Partial write: the status line is already out, so all we can do is
		// stop and log. The recovery middleware never sees template errors.
		slog.Error("site: render template", "page", name, "err", err)
	}
}

// ---------------------------------------------------------------------------
// Shared view models
// ---------------------------------------------------------------------------

// SiteSettings is the editable part of the site: everything an administrator
// can change in the admin panel "Website settings" screen.
type SiteSettings struct {
	Name             string
	Tagline          string
	HeroEyebrow      string
	HeroHeadline     string
	HeroSubheadline  string
	HeroCTA          string
	AnnouncementOn   bool
	AnnouncementText string
	Currency         string
	SupportEmail     string
	FreeShippingAt   int64
	FlatShipping     int64
	ExpressShipping  int64
	Social           SocialLinks
}

// SocialLinks are the footer social profiles (empty values are hidden).
type SocialLinks struct {
	X         string
	Instagram string
	YouTube   string
}

// siteSettingsFallback is used when the settings table is empty (a fresh
// database that was not seeded).
func siteSettingsFallback() SiteSettings {
	return SiteSettings{
		Name:            "NEXUS",
		Tagline:         "Premium electronics, considered.",
		HeroEyebrow:     "The 2026 collection",
		HeroHeadline:    "Sound, sight and speed, engineered as one.",
		HeroSubheadline: "Reference-grade audio, silent computing and displays that disappear into the room. Built for people who notice.",
		HeroCTA:         "Shop the collection",
		Currency:        "USD",
		SupportEmail:    "support@nexus.dev",
		FreeShippingAt:  50000,
		FlatShipping:    1499,
		ExpressShipping: 2499,
	}
}

func boolSetting(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on", "enabled":
		return true
	default:
		return false
	}
}

func intSetting(settings map[string]string, key string, fallback int64) int64 {
	v, err := strconv.ParseInt(strings.TrimSpace(settings[key]), 10, 64)
	if err != nil || v < 0 {
		return fallback
	}
	return v
}

// loadSiteSettings reads the settings table once per request. It never fails
// the request: an unreadable setting falls back to the default.
func loadSiteSettings(ctx context.Context, st *store.Store) SiteSettings {
	settings := siteSettingsFallback()
	all, err := st.GetSettings(ctx)
	if err != nil {
		return settings
	}
	pick := func(key string, dst *string) {
		if v := strings.TrimSpace(all[key]); v != "" {
			*dst = v
		}
	}
	pick(store.SettingSiteName, &settings.Name)
	pick(store.SettingSiteTagline, &settings.Tagline)
	pick(store.SettingHeroEyebrow, &settings.HeroEyebrow)
	pick(store.SettingHeroHeadline, &settings.HeroHeadline)
	pick(store.SettingHeroSubhead, &settings.HeroSubheadline)
	pick(store.SettingHeroCTA, &settings.HeroCTA)
	pick(store.SettingCurrency, &settings.Currency)
	pick(store.SettingSupportEmail, &settings.SupportEmail)
	if v, ok := all[store.SettingAnnounceOn]; ok {
		settings.AnnouncementOn = boolSetting(v)
	}
	pick(store.SettingAnnounceText, &settings.AnnouncementText)
	settings.FreeShippingAt = intSetting(all, store.SettingFreeShipAt, settings.FreeShippingAt)
	settings.FlatShipping = intSetting(all, store.SettingFlatShip, settings.FlatShipping)
	settings.ExpressShipping = intSetting(all, store.SettingExpressShip, settings.ExpressShipping)
	if raw := strings.TrimSpace(all[store.SettingSocials]); raw != "" {
		var links SocialLinks
		if json.Unmarshal([]byte(raw), &links) == nil {
			// Stored handles are turned into absolute URLs so the footer never
			// emits a relative link that would resolve against the current path.
			links.X = absoluteProfile(links.X)
			links.Instagram = absoluteProfile(links.Instagram)
			links.YouTube = absoluteProfile(links.YouTube)
			settings.Social = links
		}
	}
	return settings
}

// absoluteProfile normalises a stored social value ("@nexus", "nexus.dev",
// "https://x.com/nexus") into a usable absolute URL. Anything that does not
// look like a handle or a domain is dropped rather than rendered as a broken
// relative link.
func absoluteProfile(value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(v, "http://"), strings.HasPrefix(v, "https://"):
		if u, err := url.Parse(v); err == nil && u.Host != "" {
			return u.String()
		}
		return ""
	case strings.HasPrefix(v, "@"):
		handle := strings.TrimPrefix(v, "@")
		if handle == "" || strings.ContainsAny(handle, " \t") {
			return ""
		}
		return "https://x.com/" + handle
	case strings.Contains(v, "."):
		if strings.ContainsAny(v, " \t") {
			return ""
		}
		return "https://" + v
	default:
		return ""
	}
}

// CartSummary is the header's view of the basket.
type CartSummary struct {
	Count         int
	SubtotalCents int64
	CSRFToken     string
	Delivery      string
}

// Shell is embedded by every page model: the chrome all pages share.
type Shell struct {
	Settings SiteSettings
	Nav      []catalog.CategoryView
	Cart     CartSummary
	Path     string
	Query    url.Values
	// ActiveCategory marks the current category in the navigation.
	ActiveCategory string
	Title          string
	Description    string
	Search         string
	Version        string
}

// Price formats an integer amount of cents in the shop currency.
func (s Shell) Price(cents int64) string { return formatMoney(cents, s.Settings.Currency) }

// FreeShippingRemaining reports how much more has to be added to the basket
// for free standard delivery (0 when the basket already qualifies).
func (s Shell) FreeShippingRemaining(subtotal int64) int64 {
	threshold := s.Settings.FreeShippingAt
	if threshold <= 0 || subtotal >= threshold {
		return 0
	}
	return threshold - subtotal
}

// Crumb is one breadcrumb entry.
type Crumb struct {
	Label string
	Href  string
}

// PageLink is one numbered pagination entry.
type PageLink struct {
	Label   string
	Href    string
	Current bool
}

// Chip is an "active filter" pill with its removal link.
type Chip struct {
	Label string
	Href  string
}

// SelectOption is one <option> of a select control.
type SelectOption struct {
	Value  string
	Label  string
	Choose bool
}

// Card is a product card view: the catalogue item plus the presentation bits
// the template needs (formatted price, badge, CSRF token for the quick-add
// form). Embedding the item keeps {{.Name}} and friends working.
type Card struct {
	catalog.Item
	PriceText string
	Badge     string
	CSRF      string
}

// cardBadge picks the single most useful badge for a card.
func cardBadge(item catalog.Item) string {
	switch {
	case !item.InStock:
		return "Sold out"
	case item.LowStock:
		return "Only " + strconv.Itoa(item.Stock) + " left"
	case item.Featured:
		return "Featured"
	default:
		return ""
	}
}

// buildCards converts catalogue items into card views.
func buildCards(items []catalog.Item, shell Shell) []Card {
	if len(items) == 0 {
		return nil
	}
	out := make([]Card, 0, len(items))
	for _, item := range items {
		out = append(out, Card{
			Item:      item,
			PriceText: shell.Price(item.PriceCents),
			Badge:     cardBadge(item),
			CSRF:      shell.Cart.CSRFToken,
		})
	}
	return out
}

// GalleryView is one generated product artwork.
type GalleryView struct {
	Src   string
	Alt   string
	Label string
}

// StatCard is a small number on the homepage.
type StatCard struct {
	Value string
	Label string
	Note  string
}

// RatingBar is one row of the review distribution summary.
type RatingBar struct {
	Stars   int
	Count   int
	Percent int
}

// EditorialCard is one strip of editorial copy on the homepage.
type EditorialCard struct {
	Kicker string
	Title  string
	Body   string
	Href   string
	Image  string
}

// ---------------------------------------------------------------------------
// Template helpers
// ---------------------------------------------------------------------------

// moneyFunc formats cents in the default shop currency (used by pages and the
// error screen that do not carry settings).
func moneyFunc(cents int64) string { return formatMoney(cents, "USD") }

func formatDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2 January 2006")
}

func formatDateTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2 January 2006 at 15:04 UTC")
}

// starRating renders an accessible five star display. The filled portion is
// clipped by a CSS width so half stars look right.
func starRating(rating float64, count int) template.HTML {
	if rating < 0 {
		rating = 0
	}
	if rating > 5 {
		rating = 5
	}
	pct := rating / 5 * 100
	label := strconv.FormatFloat(rating, 'f', 1, 64) + " out of 5"
	if count > 0 {
		label += ", " + strconv.Itoa(count) + " reviews"
	}
	return template.HTML(
		`<span class="stars" role="img" aria-label="` + template.HTMLEscapeString(label) + `">` +
			`<span class="stars__row" aria-hidden="true">★★★★★</span>` +
			`<span class="stars__row stars__row--fill" aria-hidden="true" style="width:` +
			fmt.Sprintf("%.1f", pct) + `%">★★★★★</span></span>`)
}

// imageSrc builds an artwork URL from a subject kind and slug. It escapes each
// path segment so a slug can never break out of the path.
func imageSrc(kind, subject string) string {
	kinds := map[string]bool{"product": true, "category": true, "brand": true, "hero": true}
	if !kinds[kind] {
		return "/img/product/unknown.svg"
	}
	subject = strings.TrimSuffix(strings.TrimSpace(subject), ".svg")
	if subject == "" {
		return "/img/product/unknown.svg"
	}
	return "/img/" + kind + "/" + url.PathEscape(subject) + ".svg"
}

// paragraphs splits a product description into real paragraphs so the template
// can render one <p> per block instead of a wall of text.
func paragraphs(text string) []string {
	raw := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n")
	out := make([]string, 0, len(raw))
	for _, block := range raw {
		trimmed := strings.TrimSpace(block)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func addInt(a, b int) int { return a + b }
func subInt(a, b int) int { return a - b }
func mulInt(a, b int) int { return a * b }
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// seq renders 1..n, used by pagination.
func seq(n int) []int {
	if n < 1 {
		return nil
	}
	out := make([]int, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, i)
	}
	return out
}

func truncate(s string, max int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max-1]) + "…"
}

// jsonld serialises structured data for a <script type="application/ld+json">
// block. html/template does not escape it because it is marked as JS, and the
// encoder escapes "</script" sequences itself.
func jsonld(v any) template.JS {
	data, err := json.Marshal(v)
	if err != nil {
		return template.JS("{}")
	}
	return template.JS(data)
}

func siteFuncs() template.FuncMap {
	return template.FuncMap{
		"money":    moneyFunc,
		"priceIn":  func(currency string, cents int64) string { return formatMoney(cents, currency) },
		"date":     formatDate,
		"datetime": formatDateTime,
		"datetimeOr": func(t *time.Time) string {
			if t == nil {
				return "just now"
			}
			return formatDateTime(*t)
		},
		"stars":            starRating,
		"add":              addInt,
		"sub":              subInt,
		"mul":              mulInt,
		"min":              minInt,
		"max":              maxInt,
		"seq":              seq,
		"truncate":         truncate,
		"imageSrc":         imageSrc,
		"lower":            strings.ToLower,
		"upper":            strings.ToUpper,
		"replace":          strings.ReplaceAll,
		"hasPrefix":        strings.HasPrefix,
		"jsonld":           jsonld,
		"imgVariants":      func() []string { return imgsvc.HeroVariants },
		"year":             func() int { return time.Now().UTC().Year() },
		"paragraphs":       paragraphs,
		"cartErrorMessage": cartErrorMessage,
		"freeShipPercent": func(subtotal, threshold int64) int {
			if threshold <= 0 {
				return 100
			}
			if subtotal >= threshold {
				return 100
			}
			return int(float64(subtotal) / float64(threshold) * 100)
		},
		"ratingPercent": func(rating float64) int {
			if rating < 0 {
				return 0
			}
			if rating > 5 {
				return 100
			}
			return int(rating/5*100 + 0.5)
		},
	}
}

// ---------------------------------------------------------------------------
// Query string helpers (URLs are the single source of truth for the catalog)
// ---------------------------------------------------------------------------

// buildQuery copies values and applies overrides, dropping empty values.
func buildQuery(base url.Values, set map[string]string, drop ...string) url.Values {
	out := url.Values{}
	for k, vs := range base {
		if k == "page" && len(vs) == 1 && vs[0] == "1" {
			continue // page 1 is the canonical form
		}
		out[k] = append([]string(nil), vs...)
	}
	for k, v := range set {
		if v == "" {
			delete(out, k)
			continue
		}
		out.Set(k, v)
	}
	for _, k := range drop {
		delete(out, k)
	}
	return out
}

// href builds a relative link from a path and query values.
func href(path string, q url.Values) string {
	encoded := q.Encode()
	if encoded == "" {
		return path
	}
	return path + "?" + encoded
}

// singleValue returns the first value or the empty string.
func singleValue(v url.Values, key string) string {
	return strings.TrimSpace(v.Get(key))
}

// multiValue returns every value for a repeated key.
func multiValue(v url.Values, key string) []string {
	out := make([]string, 0, len(v[key]))
	for _, item := range v[key] {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Cart plumbing shared by the pages
// ---------------------------------------------------------------------------

// cartSummary reads the visitor's basket without creating one: a page view
// must not allocate a cart session. Peeking rather than resolving matters for
// more than tidiness — a cookie the server no longer knows must leave the page
// token-less, because a token rendered for a session the browser will never
// name again is a token the next write will be bounced for.
func cartSummary(ctx context.Context, svc *shop.Service, r *http.Request) CartSummary {
	cookie, err := r.Cookie(shop.CartCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return CartSummary{}
	}
	sess, err := svc.CartPeek(ctx, cookie.Value)
	if err != nil || sess == nil {
		return CartSummary{}
	}
	view, err := svc.Cart(ctx, sess)
	if err != nil {
		return CartSummary{}
	}
	count := 0
	for _, line := range view.Lines {
		count += line.Quantity
	}
	return CartSummary{
		Count:         count,
		SubtotalCents: view.Totals.SubtotalCents,
		CSRFToken:     view.CSRFToken,
		Delivery:      view.DeliveryMethod,
	}
}

// cartSession resolves (and when needed creates) the cart session for a write.
func cartSession(ctx context.Context, svc *shop.Service, r *http.Request) (*store.Session, bool, error) {
	value := ""
	if cookie, err := r.Cookie(shop.CartCookieName); err == nil {
		value = strings.TrimSpace(cookie.Value)
	}
	return svc.CartSession(ctx, value)
}

// checkFormCSRF lines a plain HTML form up with the cart session, using the
// same rule the JSON API applies (shop.CheckCSRF) so the two write paths can
// never drift apart again. The form field is the authoritative carrier; the
// readable cookie is the double-submit twin.
func checkFormCSRF(sess *store.Session, r *http.Request) shop.CSRFCheck {
	cookieValue := ""
	if cookie, err := r.Cookie(shop.CSRFCookieName); err == nil {
		cookieValue = cookie.Value
	}
	formValue := strings.TrimSpace(r.FormValue("csrf_token"))
	if formValue == "" {
		formValue = strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
	}
	return shop.CheckCSRF(sess, formValue, cookieValue)
}

// errNoRows reports the standard "not found" sentinel of the store package.
func errNoRows(err error) bool { return errors.Is(err, store.ErrNotFound) }

// MessagePage is the shared view model for the 404 and 500 screens.
type MessagePage struct {
	Shell
	Status      int
	Heading     string
	Message     string
	Suggestions []catalog.CategoryView
	Code        string
}
