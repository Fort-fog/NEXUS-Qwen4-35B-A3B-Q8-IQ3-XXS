package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"

	"nexus/internal/catalog"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The catalogue controls re-render the grid in place: they ask the server for
// the catalogue body without the chrome and splice it into the page. Those
// tests pin the contract the client relies on, because a drift between the two
// markups is exactly what made the storefront feel unreliable.

// fragment asks for the catalogue body of a URL.
func (e *storefrontEnv) fragment(t *testing.T, path string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(fragmentHeader, fragmentCatalog)
	rec := e.serve(req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s (fragment): status %d, want 200 (body %.200s)", path, rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("GET %s (fragment): content type %q, want text/html", path, ct)
	}
	body := rec.Body.String()
	if strings.Contains(body, "template:") || strings.Contains(body, "runtime error") {
		t.Fatalf("GET %s (fragment): template error in body: %.300s", path, body)
	}
	return body
}

var (
	fragmentCardRE  = regexp.MustCompile(`<article[^>]*data-slug="([^"]+)"`)
	resultCountRE   = regexp.MustCompile(`data-result-count>(\d+)<`)
	pageTitleRE     = regexp.MustCompile(`<title>([^<]*)</title>`)
	defaultPathRE   = regexp.MustCompile(`data-default-path="([^"]*)"`)
	pageTitleAttrRE = regexp.MustCompile(`data-page-title="([^"]*)"`)
	hiddenInputRE   = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)"`)
	priceMinAttrRE  = regexp.MustCompile(`name="min_price"[^>]*min="(\d+)"[^>]*max="(\d+)"`)
	rangeLabelRE    = regexp.MustCompile(`data-price-min-label>([^<]*)<`)
	rangeMaxLabelRE = regexp.MustCompile(`data-price-max-label>([^<]*)<`)
)

// slugsOf lists the products a catalogue body renders, in order.
func slugsOf(t *testing.T, body string) []string {
	t.Helper()
	matches := fragmentCardRE.FindAllStringSubmatch(body, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

func countOf(t *testing.T, body string) int {
	t.Helper()
	m := resultCountRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no result count in body: %.300s", body)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatalf("result count %q: %v", m[1], err)
	}
	return n
}

// TestCatalogFragmentMatchesTheRenderedPage checks the in-place body carries
// exactly the products the full page renders, and nothing else.
func TestCatalogFragmentMatchesTheRenderedPage(t *testing.T) {
	e := newStorefrontEnv(t)
	paths := []string{
		"/c",
		"/c?brand=Gripshift",
		"/c?category=audio&sort=price_asc",
		"/c?in_stock=1&min_rating=4.5",
		"/c?q=halo",
		"/c?page=2",
		"/search?q=keyboard",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			full := e.assertOK(t, path)
			frag := e.fragment(t, path)

			if strings.Contains(frag, "<html") || strings.Contains(frag, "<head") {
				t.Fatalf("%s: fragment carries page chrome", path)
			}
			if !strings.Contains(frag, "data-catalog-root") {
				t.Fatalf("%s: fragment has no catalogue root for the client to bind", path)
			}
			want, got := slugsOf(t, full), slugsOf(t, frag)
			if strings.Join(want, ",") != strings.Join(got, ",") {
				t.Fatalf("%s: fragment renders %v, page renders %v", path, got, want)
			}
			if countOf(t, full) != countOf(t, frag) {
				t.Fatalf("%s: fragment count %d, page count %d", path, countOf(t, frag), countOf(t, full))
			}
		})
	}
}

// TestCatalogFragmentCardsStayPurchaseReady is the regression for the client
// re-rendering cards itself: the server partial is the only markup that keeps
// the basket working, so every card in the fragment must arrive with the
// attributes the reveal animation and the add-to-basket post need.
func TestCatalogFragmentCardsStayPurchaseReady(t *testing.T) {
	e := newStorefrontEnv(t)
	frag := e.fragment(t, "/c?in_stock=1")
	cards := strings.Split(frag, `<article class="card card--hover product-card"`)
	if len(cards) < 2 {
		t.Fatalf("expected several cards in the fragment, got %d", len(cards)-1)
	}
	for i, card := range cards[1:] {
		card = card[:strings.Index(card, "</article>")]
		if !strings.Contains(card, "data-reveal") {
			t.Errorf("card %d lost data-reveal, so it stays invisible after an in-place update", i)
		}
		if !strings.Contains(card, `action="/cart/add"`) || !strings.Contains(card, "data-add-to-cart") {
			t.Errorf("card %d has no add-to-basket form", i)
		}
		if !strings.Contains(card, `name="product_slug"`) || !strings.Contains(card, `name="quantity"`) {
			t.Errorf("card %d add form lost its fields", i)
		}
	}
}

// TestCatalogFragmentCarriesTheCardCSRFToken checks the double-submit token
// reaches the cards of a visitor who already has a basket session, which is
// what lets the plain no-JavaScript form post through.
func TestCatalogFragmentCarriesTheCardCSRFToken(t *testing.T) {
	e := newStorefrontEnv(t)
	slug := e.slug(t)

	// A plain post creates the basket session and its CSRF cookie.
	add := e.serve(formRequest(t, "/cart/add", url.Values{
		"product_slug": {slug}, "quantity": {"1"},
	}))
	if add.Code != http.StatusSeeOther {
		t.Fatalf("add to basket: status %d, want 303", add.Code)
	}
	cookies := cartCookies(t, add)

	req := httptest.NewRequest(http.MethodGet, "/c?in_stock=1", nil)
	req.Header.Set(fragmentHeader, fragmentCatalog)
	addCookies(t, req, cookies)
	rec := e.serve(req)
	if rec.Code != http.StatusOK {
		t.Fatalf("fragment: status %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Count(body, `name="csrf_token"`) < strings.Count(body, `data-add-to-cart`) {
		t.Fatal("cards of a signed-in basket session are missing the CSRF token")
	}

	// And the token really is accepted by the plain form post.
	form := url.Values{
		"product_slug": {slug}, "quantity": {"1"},
		"csrf_token": {cartCSRF(t, cookies)},
	}
	postReq := formRequest(t, "/cart/add", form)
	addCookies(t, postReq, cookies)
	post := e.serve(postReq)
	if post.Code != http.StatusSeeOther {
		t.Fatalf("add with CSRF token: status %d, want 303 (body %.200s)", post.Code, post.Body.String())
	}
}

func csrfTokenOf(t *testing.T, body string) string {
	t.Helper()
	for _, m := range hiddenInputRE.FindAllStringSubmatch(body, -1) {
		if m[1] == "csrf_token" && m[2] != "" {
			return m[2]
		}
	}
	t.Fatal("no csrf_token in body")
	return ""
}

// TestCatalogFragmentCarriesTitleAndDefaults checks the two pieces of state
// the client cannot infer from the fragment itself: the tab title and the path
// the filter controls submit to.
func TestCatalogFragmentCarriesTitleAndDefaults(t *testing.T) {
	e := newStorefrontEnv(t)
	cases := []struct {
		path, defaultPath, category string
	}{
		{"/c", "/c", ""},
		{"/c?brand=Gripshift", "/c", ""},
		// A category page submits to the catalogue itself and carries the
		// category along, which is what lets the client rebuild /c/<slug>.
		{"/c/audio", "/c", "audio"},
		{"/search?q=halo", "/search", ""},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			full := e.assertOK(t, tc.path)
			frag := e.fragment(t, tc.path)

			want := pageTitleRE.FindStringSubmatch(full)
			if want == nil {
				t.Fatalf("%s: no <title> on the page", tc.path)
			}
			got := pageTitleAttrRE.FindStringSubmatch(frag)
			if got == nil {
				t.Fatalf("%s: fragment carries no data-page-title", tc.path)
			}
			if got[1] != want[1] {
				t.Errorf("%s: fragment title %q, page title %q", tc.path, got[1], want[1])
			}
			if dp := defaultPathRE.FindStringSubmatch(frag); dp == nil || dp[1] != tc.defaultPath {
				t.Errorf("%s: data-default-path = %v, want %q", tc.path, dp, tc.defaultPath)
			}
			if tc.category != "" && !strings.Contains(frag, `name="category" value="`+tc.category+`"`) {
				t.Errorf("%s: the filter form does not carry the category", tc.path)
			}
		})
	}
}

// TestCatalogFragmentCountMatchesTheAPI checks the rendered result count is
// the same number the JSON the client also reads reports.
func TestCatalogFragmentCountMatchesTheAPI(t *testing.T) {
	e := newStorefrontEnv(t)
	queries := []string{
		"", "brand=Gripshift", "category=audio", "in_stock=1",
		"sort=price_asc&in_stock=1", "q=halo", "min_rating=4.5&category=audio",
	}
	for _, q := range queries {
		t.Run(q, func(t *testing.T) {
			frag := e.fragment(t, "/c?"+q)
			shown := countOf(t, frag)

			apiPath := "/api/products?" + q
			rec := e.get(apiPath)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status %d", apiPath, rec.Code)
			}
			var payload struct {
				Meta struct {
					Total int `json:"total"`
				} `json:"meta"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode %s: %v", apiPath, err)
			}
			if shown != payload.Meta.Total {
				t.Fatalf("%s: rendered %d products, API reports %d", q, shown, payload.Meta.Total)
			}
			if cards := len(slugsOf(t, frag)); cards > shown {
				t.Fatalf("%s: rendered %d cards for %d products", q, cards, shown)
			}
		})
	}
}

// TestCatalogFragmentAcceptsCategoryFromTheQuery covers the URL the client
// pushes when the visitor switches category from inside the catalogue: the
// category travels as a parameter, so the fragment must honour it.
func TestCatalogFragmentAcceptsCategoryFromTheQuery(t *testing.T) {
	e := newStorefrontEnv(t)
	slug := e.category(t)

	viaPath := e.fragment(t, "/c/"+slug)
	viaQuery := e.fragment(t, "/c?category="+slug)
	if strings.Join(slugsOf(t, viaPath), ",") != strings.Join(slugsOf(t, viaQuery), ",") {
		t.Fatalf("/c/%s and /c?category=%s render different products", slug, slug)
	}
	if countOf(t, viaPath) != countOf(t, viaQuery) {
		t.Fatalf("/c/%s reports %d, /c?category=%s reports %d", slug, countOf(t, viaPath), slug, countOf(t, viaQuery))
	}
	if !strings.Contains(viaQuery, `name="category" value="`+slug+`"`) {
		t.Errorf("the category fragment does not carry its own category")
	}
}

// TestCatalogSortControlKeepsTheActiveFilters checks the sort control cannot
// silently drop the rest of the query, with or without JavaScript.
func TestCatalogSortControlKeepsTheActiveFilters(t *testing.T) {
	e := newStorefrontEnv(t)
	body := e.fragment(t, "/c?brand=Gripshift&in_stock=1&min_rating=4.5")

	form := sortFormOf(t, body)
	fields := map[string]string{}
	for _, m := range hiddenInputRE.FindAllStringSubmatch(form, -1) {
		fields[m[1]] = m[2]
	}
	for name, want := range map[string]string{
		"brand": "Gripshift", "in_stock": "1", "min_rating": "4.5",
	} {
		if got := fields[name]; got != want {
			t.Errorf("sort form hidden %s = %q, want %q (form: %s)", name, got, want, form)
		}
	}
	if !strings.Contains(form, `action="/c"`) {
		t.Errorf("sort form posts to %s", form)
	}
	// The no-JavaScript fallback has to stay reachable.
	if !strings.Contains(form, "<noscript>") || !strings.Contains(form, `type="submit"`) {
		t.Error("sort form has no no-JavaScript submit fallback")
	}
}

func sortFormOf(t *testing.T, body string) string {
	t.Helper()
	start := strings.Index(body, `class="catalog__sort"`)
	if start < 0 {
		t.Fatal("no sort control in body")
	}
	open := strings.LastIndex(body[:start], "<form")
	end := strings.Index(body[start:], "</form>")
	if open < 0 || end < 0 {
		t.Fatal("sort control is not a form")
	}
	return body[open : start+end+len("</form>")]
}

// TestCatalogPriceSliderUsesInventoryBounds checks the slider spans the real
// catalogue instead of a made-up range, and that the labels read the same
// numbers without JavaScript.
func TestCatalogPriceSliderUsesInventoryBounds(t *testing.T) {
	e := newStorefrontEnv(t)

	rec := e.get("/api/products?per_page=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/products: status %d", rec.Code)
	}
	var payload struct {
		Facets struct {
			PriceMinCents int64 `json:"price_min_cents"`
			PriceMaxCents int64 `json:"price_max_cents"`
			Prices        []struct {
				MinCents int64 `json:"min_cents"`
			} `json:"prices"`
		} `json:"facets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode facets: %v", err)
	}
	if payload.Facets.PriceMaxCents <= payload.Facets.PriceMinCents {
		t.Fatalf("implausible price bounds: %+v", payload.Facets)
	}

	body := e.fragment(t, "/c")
	m := priceMinAttrRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no price slider in the fragment")
	}
	if len(payload.Facets.Prices) == 0 {
		t.Fatal("the API reports no price buckets")
	}
	floor := payload.Facets.Prices[0].MinCents
	if m[1] != strconv.FormatInt(floor, 10) {
		t.Errorf("slider min = %s, the cheapest bucket starts at %d", m[1], floor)
	}
	if got, want := m[2], strconv.FormatInt(payload.Facets.PriceMaxCents, 10); got != want {
		t.Errorf("slider max = %s, the dearest product costs %s", got, want)
	}
	// The old hard-coded ceiling is what made the slider useless.
	if m[2] == strconv.FormatInt(catalog.MaxPriceCents, 10) {
		t.Errorf("slider max is the hard-coded %d ceiling, not the inventory", catalog.MaxPriceCents)
	}

	minLabel := rangeLabelRE.FindStringSubmatch(body)
	maxLabel := rangeMaxLabelRE.FindStringSubmatch(body)
	if minLabel == nil || maxLabel == nil {
		t.Fatal("no price labels in the fragment")
	}
	if minLabel[1] == maxLabel[1] || minLabel[1] == "" || maxLabel[1] == "" {
		t.Errorf("price labels read %q / %q without JavaScript", minLabel[1], maxLabel[1])
	}
	if !strings.Contains(maxLabel[1], "$") {
		t.Errorf("price labels are not money: %q / %q", minLabel[1], maxLabel[1])
	}

	// A chosen window is echoed back into the labels and the sliders.
	narrow := e.fragment(t, "/c?min_price=50000&max_price=100000")
	if v := rangeLabelRE.FindStringSubmatch(narrow); v == nil || v[1] != "$500.00" {
		t.Errorf("chosen window labels: %v", v)
	}
	if v := rangeMaxLabelRE.FindStringSubmatch(narrow); v == nil || v[1] != "$1,000.00" {
		t.Errorf("chosen window labels: %v", v)
	}
}

// TestCatalogIgnoresAnUntouchedPriceWindow checks a slider nobody moved does
// not narrow the catalogue, whichever side of the swap it lands on.
func TestCatalogIgnoresAnUntouchedPriceWindow(t *testing.T) {
	e := newStorefrontEnv(t)
	plain := e.fragment(t, "/c")
	wide := e.fragment(t, "/c?min_price=0&max_price=99999900")

	if countOf(t, plain) != countOf(t, wide) {
		t.Fatalf("untouched window: %d products, plain catalogue %d", countOf(t, wide), countOf(t, plain))
	}
	if strings.Contains(wide, `class="chip"`) != strings.Contains(plain, `class="chip"`) {
		t.Error("an untouched price window renders a different set of chips")
	}
	// The chips are the only visible trace of a filter, so an untouched
	// window must leave the rail exactly as bare as the plain catalogue.
	if chips := chipLabels(t, wide); len(chips) != 0 {
		t.Errorf("untouched price window left chips behind: %v", chips)
	}

	real := e.fragment(t, "/c?min_price=100000&max_price=200000")
	if countOf(t, real) >= countOf(t, plain) {
		t.Fatalf("a real price window still returns everything: %d of %d", countOf(t, real), countOf(t, plain))
	}
	if chips := chipLabels(t, real); len(chips) == 0 {
		t.Error("a real price window renders no chip")
	}
}

func chipLabels(t *testing.T, body string) []string {
	t.Helper()
	re := regexp.MustCompile(`class="chip"[^>]*>([^<]*)`)
	out := []string{}
	for _, m := range re.FindAllStringSubmatch(body, -1) {
		out = append(out, strings.TrimSpace(m[1]))
	}
	return out
}

// TestCatalogFragmentIsPublicAndNotCached checks the in-place body is ordinary
// public storefront content: no administrator session, and never replayed from
// a cache because it is personalised by the basket.
func TestCatalogFragmentIsPublicAndNotCached(t *testing.T) {
	e := newStorefrontEnv(t)
	req := httptest.NewRequest(http.MethodGet, "/c", nil)
	req.Header.Set(fragmentHeader, fragmentCatalog)
	rec := e.serve(req)
	if rec.Code != http.StatusOK {
		t.Fatalf("anonymous fragment: status %d", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("fragment Cache-Control = %q, want no-store", cc)
	}
	if body := rec.Body.String(); strings.Contains(body, "admin") && strings.Contains(body, "Console") {
		t.Error("fragment leaks administrator markup")
	}

	// An unknown fragment request still gets the full page, so a stale client
	// never receives a half page.
	other := httptest.NewRequest(http.MethodGet, "/c", nil)
	other.Header.Set(fragmentHeader, "nonsense")
	full := e.serve(other)
	if !strings.Contains(full.Body.String(), "<html") {
		t.Error("unknown fragment value did not fall back to the full page")
	}
}

// TestCatalogFragmentPaginationKeepsFilters checks page links carry the active
// filters through an in-place update.
func TestCatalogFragmentPaginationKeepsFilters(t *testing.T) {
	e := newStorefrontEnv(t)
	first := e.fragment(t, "/c?in_stock=1&per_page=5")
	second := e.fragment(t, "/c?in_stock=1&per_page=5&page=2")

	if countOf(t, first) != countOf(t, second) {
		t.Fatalf("page 1 reports %d, page 2 reports %d", countOf(t, first), countOf(t, second))
	}
	if len(slugsOf(t, first)) == 0 || len(slugsOf(t, second)) == 0 {
		t.Fatal("a paginated catalogue rendered no cards")
	}
	for _, body := range []string{first, second} {
		if !strings.Contains(body, "in_stock=1") {
			t.Error("pagination dropped the in_stock filter")
		}
	}
	if !strings.Contains(second, `class="pagination"`) {
		t.Error("page 2 renders no pagination")
	}
}
