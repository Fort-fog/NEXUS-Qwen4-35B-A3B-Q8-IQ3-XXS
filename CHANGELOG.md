# Changelog

All notable changes to NEXUS. The project follows a single rolling release: the
whole application ships as one binary (`bin/nexus`) plus one SQLite file.

## [1.0.0] - 2026-12-12

First complete release: storefront, commerce, administration console and
operations hardening.

### Storefront (public site)

- Cinematic dark-theme homepage: hero artwork, featured carousel, category
  tiles, editorial strips and a newsletter capture, all rendered server-side.
- Product catalog with brand/category/price/stock filters, six sort orders,
  pagination, active-filter chips, empty states and a relevance-ranked search
  (`/c`, `/c?q=`, `/c/{category}`).
- Detailed product pages: generated SVG gallery with thumbnails, specification
  table, price/compare-at pricing, stock state, quantity picker, related
  products, breadcrumbs and JSON-LD structured data.
- 24 realistic demo products across 6 categories, with brands, specs, prose
  descriptions and deterministic generated artwork (no binary assets).
- Guest and account shopping: cart drawer, cart page, multi-step checkout with
  address validation, shipping method selection, coupon support, order
  confirmation and guest order lookup by number + e-mail.
- Newsletter subscription endpoint with validation and rate limiting.
- Responsive layouts for desktop, tablet and mobile; no JavaScript required for
  any purchase step.

### Commerce

- Cart persisted per session (and per account), quantity updates, line removal,
  server-side pricing from integer cents.
- Coupons with percentage/fixed discounts, active-window checks and usage caps.
- Checkout as a transactional flow: stock reservation, order + order item rows,
  tax and shipping calculation, order number generation, basket clearing.
- Order lifecycle `pending -> paid -> packed -> shipped -> delivered`, plus
  `cancelled` and `refunded`, with an internal notes ledger.

### Administration console

- Session authentication with bcrypt hashing, role-based access (admin /
  superadmin), account lockout after repeated failures, session-fixation guard
  and per-IP sign-in rate limiting.
- Dashboard with KPI cards and three hand-drawn SVG chart families (revenue
  area chart, order-status donut, top-products bars) over real database data,
  switchable between 7/30/90-day windows.
- Product management: create, edit, archive/restore, duplicate-SKU detection,
  specification editor, artwork preview, publishing flag.
- Category management and inventory management with an audited movement ledger
  (delta and absolute adjustments, reasons, never-negative stock).
- Order management: filters, detail page, status transitions with validation,
  CSV export.
- Customer management: list, detail, order history, create/edit.
- Website settings: branding, hero copy, commerce constants and contact details,
  type-coerced and range-checked, reflected immediately on the storefront.
- Audit log of every administrative write.

### Operations and hardening

- Request logging with random request ids echoed in `X-Request-Id`.
- Panic recovery that never leaks stack traces to clients.
- Graceful shutdown: drain, janitor stop, analytics flush, database close.
- SQLite in WAL mode with `busy_timeout=5000`, foreign keys enforced.
- Background purge of expired sessions.
- Cache headers and strong ETags for catalog JSON, generated artwork and the
  embedded CSS/JS bundle (served from memory, gzipped).
- Security headers: restrictive CSP, `nosniff`, `X-Frame-Options`,
  `Referrer-Policy`, `no-store` on authenticated console responses.
- Rate limits on administrator sign-in, customer sign-in/registration, checkout
  and typeahead search.
- Size-capped request bodies and length/range validation on every field.
- All SQL parameterised; all HTML output escaped by `html/template`; product
  markdown rendered as a safe, escaped paragraph subset.
- `nexus -reset` to rebuild the demo database from scratch.

### Developer experience

- `make build`, `make run`, `make test`, `make race`, `make vet`, `make e2e`,
  `make admin-e2e`, `make perf`, `make verify` (the release gate).
- `scripts/e2e.sh` (67 checks), `scripts/admin-e2e.sh` (71 checks) and
  `scripts/perf.sh` (latency budget) drive the real binary over HTTP.
- Unit and HTTP tests across nine packages, including an `EXPLAIN QUERY PLAN`
  index spot check for the hot queries.
- Zero third-party runtime dependencies beyond `modernc.org/sqlite` and
  `golang.org/x/crypto`.

---

## Repairs

### step-010 / N1-yuce - static CSS and JavaScript were gzipped twice

**Defect.** Every text asset under `/static` (CSS and the JS modules) reached
the browser double-compressed. `assetServer.ServeHTTP` gzips text assets
itself and advertises `Content-Encoding: gzip`, but the request then continued
through the `withGzip` middleware, whose `gzipWriter.finish()` re-compressed
the buffered body whenever `isTextish(Content-Type)` was true and the buffer
was at least `gzipMinSize` (1024) bytes. Both conditions held for
`base.css` (10039 B), `components.css` (22509 B), `app.js` (3158 B) and
`charts.js` (19886 B), so the client decoded one gzip stream and was left
holding another. Reproduction against the pre-fix binary:

```
$ curl --compressed -i http://127.0.0.1:<port>/static/css/base.css?v=1
<first bytes of body> 00000000: 1f8b 0800 0000 0000 00ff  ...........
```

`1f 8b 08` is a gzip magic number, not CSS. Browsers therefore failed to apply
any of the stylesheet or script, and the response also carried a duplicated
`Vary: Accept-Encoding` header (the asset server sets it, the middleware added
a second one).

**Root cause.** Layered responsibility collision, not a bug in the asset
server: it correctly produces one gzip stream plus a matching
`Content-Length`. The middleware had no way to know the body was already
encoded, so it applied its own encoding on top.

**Fix** (`internal/web/server.go`, `gzipWriter.finish()`): if the downstream
handler has already set a non-empty, non-`identity` `Content-Encoding`, the
buffered body is written through untouched - the handler's `Content-Length`,
`Vary` and status are preserved and no second stream is produced. Handlers
that do not pre-compress keep the previous behaviour exactly: an ordinary text
page or JSON body of 1024 bytes or more is still gzipped once by the
middleware, and `Vary: Accept-Encoding` is now only added when it is not
already present (`hasVaryEncoding`). No change to `internal/web/staticassets.go`,
to the routing or to any other component; no new dependencies. Caching
(`Cache-Control: public, max-age=600`), strong ETags and bodiless 304
revalidation are untouched.

**Regression tests** (`internal/web/staticassets_test.go`, all through the
wired chain `env.serve` -> `srv.Handler()`, so middleware and asset server run
together):

- `TestStaticAssetsCompressExactlyOnce` - `css/base.css`, `css/components.css`,
  `js/app.js`, `js/charts.js`: `Content-Encoding: gzip`, exactly one
  `gzip.NewReader`+`ReadAll` reproduces the embedded bytes verbatim, the
  decompressed body is not itself a gzip stream, and `Content-Length` matches
  the bytes sent.
- `TestStaticAssetsUncompressedIsVerbatim` - no `Accept-Encoding`: 200, no
  `Content-Encoding`, body identical to the embedded asset.
- `TestStaticAssetsHeadGzipped` - HEAD: 200, `Content-Encoding: gzip`,
  `Content-Length` equal to the GET's, empty body.
- `TestStaticAssetsConditionalGetWithGzip` - matching `If-None-Match`: bodiless
  304; a stale tag still yields a single-gzipped 200.
- `TestGzipMiddlewareStillCompressesPlainHandlers` - the homepage is still
  gzipped exactly once and decompresses to the same HTML the uncompressed
  request returns.

Run against the pre-fix tree the new tests fail exactly where the defect
lives - `one gunzip of /static/css/base.css produced 3344 bytes, the embedded
asset has 10039` for all four assets, and `HEAD Content-Length = "3344", GET
has ""` - which is what makes them a real regression guard.

### step-011 / N1-12qb - the catalogue only worked without JavaScript

**Defect.** Step-010 had already proved the server side correct: against a
read-only copy of `data/nexus.db`, `/c`, `/c/{category}`, `/c?category=`,
`/c?q=`, `/search` and `/api/products` all answered 200, `category=audio`
returned 5 products, `brand=Auric Audio` 2, `in_stock=1` 27, `sort=price_asc`
ordered correctly and page 2 of `per_page=5` reported 27 products over 6 pages.
Everything the operator saw broken lived in the browser path, and it had three
separate causes.

1. `internal/web/static/js/filters.js` re-rendered the grid itself from
   `/api/products` instead of using the markup the server had already produced.
   The JSON has no notion of the card partial, so the replacement cards were
   wrapped one level too deep in an unstyled `<div>` (the `.catalog__grid`
   column layout no longer matched its children), they carried no
   `data-reveal` attribute (the reveal observer never picked them up) and, most
   importantly, no `csrf_token` hidden input. Adding to the basket from a
   filtered grid therefore posted without a token. The module also rewrote the
   URL with `pushState` and then reloaded the whole document on `popstate`, so
   the back button lost the filter state it had just been given.
2. The filter form and the sort form on a category page submitted to
   `/c/{slug}` and carried only their own control, so changing the order or
   ticking a brand silently discarded every other filter; the numbered
   pagination always linked back to `/c`, leaving a category page. The price
   slider took its upper bound from the last facet bucket, which is open ended
   and reports `-1`, so touching the slider submitted an inverted window and
   emptied the grid; an untouched slider submitted the whole catalogue span,
   which counted as an applied filter and lit up "Filters · active" plus a
   price chip that hid nothing.
3. `typeahead.js` returned early from its key handler when the suggestion list
   was empty, so Escape could not dismiss the "no matches" panel.

**A fourth defect surfaced while reproducing the first.** The basket page
attached `onchange="this.form.requestSubmit()"` to the quantity stepper input
and to the delivery method radios. The storefront sends
`Content-Security-Policy: ... script-src 'self'`, so the browser refuses to run
inline handlers:

```
Executing inline event handler violates the following Content Security Policy
directive 'script-src 'self''. ... The action has been blocked.
```

Four of those violations were logged on a single visit to `/cart`. The visible
consequence: the `+` / `−` steppers changed the number and nothing else, a
typed quantity only applied after finding the Update button, and the delivery
method could not be changed at all because its form has no submit button of
its own.

**The fix.**

- `internal/web/site.go` grew `siteRenderer.fragment`, which renders a page's
  `content` block without the shared chrome and marks the response
  `Cache-Control: no-store` (the body is personalised by the basket cookie).
- `storefront.catalogPage` answers `X-Nexus-Fragment: catalog` with that
  fragment, so the client installs the server's own markup and the two can
  never drift apart. `CatalogPage` carries `DefaultPath` and `HiddenQuery` for
  it.
- `filters.js` was rewritten around that fragment: controls fetch the region,
  swap it in place, restore focus into the replaced subtree, scroll back to the
  result bar and re-bind the new cards' basket forms and reveal observers.
  `pushState` still updates the URL, but `popstate` now re-renders from the
  fragment instead of reloading the document. Without JavaScript nothing
  changed: the same forms still perform a plain GET and every purchase step
  still works.
- `catalog.html` submits both control forms to the neutral catalogue path and
  mirrors the active filters in as hidden fields; `pageLinks` keeps the
  visitor's path; `hiddenQueryFields` and `filterQuery` keep the generated links
  honest.
- `internal/catalog` now reports the price span the buckets were derived from
  (`Facets.PriceMinCents` / `PriceMaxCents`), which is what a slider needs for
  a concrete upper bound. `clearWholeCatalogPriceWindow` drops a window that
  covers the whole catalogue, and `sidebarPriceMax` never exposes the `-1`
  sentinel.
- `reveal.js` shares one `IntersectionObserver` across updates instead of
  creating one per swap; `typeahead.js` closes on Escape in every state.
- The basket controls lost their inline handlers and now carry
  `data-auto-submit`, bound by `bindAutoSubmit` in `app.js`, which submits the
  enclosing form on `change`. `cart.js` also hands the add button back after a
  successful API add and ignores a second click while a request is in flight.
- `assetVersion` went 1 -> 3 so the changed modules are fetched afresh.

**Regression tests** (`internal/web/catalog_fragment_test.go`, new;
`internal/web/cart_page_test.go`, new):

- `TestCatalogFragmentMatchesTheRenderedPage` - the fragment and the full page
  render the same grid, count, chips and pagination for the same query.
- `TestCatalogFragmentCardsStayPurchaseReady` - every swapped-in card keeps its
  `.product-card` class, its link and its add-to-cart form.
- `TestCatalogFragmentCarriesTheCardCSRFToken` - each card form carries a
  `csrf_token` hidden input, which is what the client-side grid used to drop.
- `TestCatalogFragmentCarriesTitleAndDefaults` - `data-page-title` and
  `data-default-path` describe the page for the client.
- `TestCatalogFragmentCountMatchesTheAPI` - the rendered result count equals
  `/api/products`' total for the same filters.
- `TestCatalogFragmentAcceptsCategoryFromTheQuery` - `?category=` beats the
  path slug, so switching category from inside a category page works.
- `TestCatalogSortControlKeepsTheActiveFilters` - the sort form mirrors brand,
  stock, search, rating and price into hidden fields.
- `TestCatalogPriceSliderUsesInventoryBounds` - the slider's max is the most
  expensive published product, never the open-ended bucket sentinel.
- `TestCatalogIgnoresAnUntouchedPriceWindow` - a full-span window is not an
  applied filter and adds no chip.
- `TestCatalogFragmentIsPublicAndNotCached` - the fragment is reachable without
  a session and answers `no-store`.
- `TestCatalogFragmentPaginationKeepsFilters` - page links stay on the current
  path and keep the filters.
- `TestCartPageShipsNoInlineEventHandlers` - the basket page contains no
  `on*=` handler attribute at all, the quantity and delivery controls carry
  `data-auto-submit`, and the shipped `app.js` really binds it. Run against the
  pre-fix template it fails with
  `basket page ships an inline "onchange=" handler the CSP blocks`.

**Verification.** `go test ./internal/catalog/... ./internal/web/...` passes
(catalog 16.4s, web 43.4s), `bash scripts/e2e.sh` reports 67 checks passed, and
`go test -race` is clean for both packages (web needs `-timeout 25m`: the
sign-in and suggest rate-limit tests hash hundreds of passwords under the race
detector). Against the rebuilt binary in real Chrome on a temporary database
copy, the filter sidebar, chip removal, combined filters, sorting, pagination,
the mobile drawer, the typeahead and the whole purchase journey behave, with no
console error and no failed request; the order walked through the browser left
the product's stock at 59 instead of 61 and `data/nexus.db` untouched.

### step-012 / N1-1bny - a browser harness that renders the real pages

**Why.** Every earlier pass verified the product with `curl` and Go's
`httptest`, which exercise handlers and templates but never a layout engine.
The operator's acceptance test failed on exactly the things a HTTP client
cannot see: a console whose main pane never appears, a sign-in button nothing
can click, tables that run off a phone screen. Guessing from HTML is how those
survived eleven steps, so this pass adds the missing instrument instead of
another assertion about markup.

**Added.** `scripts/visual.mjs` (new, 1200 lines, zero dependencies) drives a
real headless Chrome over the DevTools Protocol using nothing but Node 24
built-ins — `node:child_process`, `node:net`, `node:fs` and the global
`WebSocket`. There is no npm package, no puppeteer and no Playwright.

- Chrome is started as `/usr/bin/google-chrome --headless=new --disable-gpu
  --remote-debugging-port=0` with a throwaway profile under `.tmp/`.
  **No `--no-sandbox`, no `--disable-setuid-sandbox`, no seccomp or namespace
  flags**: the container runs as a non-root user and headless Chrome starts
  fine with its sandbox intact, so the harness leaves every OS and browser
  protection exactly as the image ships it.
- `bin/nexus` is built when missing (`go build -o bin/nexus ./cmd/nexus`).
- `data/nexus.db`, `data/nexus.db-wal` and `data/nexus.db-shm` are copied into
  `.tmp/visual-db/` and the server is pointed at that copy with
  `NEXUS_SEED=false`. The real database is only ever read, and its checksums
  are identical before and after a run.
- The server binds a free loopback port chosen at runtime from 20000-49999
  (8080 and 18789 are refused outright) and `/healthz` is polled before the
  first navigation.
- Both children are tracked by PID. `SIGTERM` is sent to exactly the PID that
  was spawned, waited for, and escalated to `SIGKILL` only if it ignores the
  first signal; `exit`, `uncaughtException`, `unhandledRejection`, `SIGINT`
  and `SIGTERM` all run the same teardown, so no Chrome or server survives a
  crash or a Ctrl-C.
- Sign-in goes through the real form: `Input.insertText` into `#email` and
  `#password`, a real `mousePressed`/`mouseReleased` pair on the submit
  button, and the session cookie kept in the browser's own jar. The CSRF token
  is scraped from the page first. When the submit button turns out to be
  covered by another element — which it is, see below — the harness says so in
  the report and submits via the form's own `requestSubmit()` rather than
  silently pretending the click worked.
- 19 pages x 2 viewports (1440x900 and 390x844) are captured: the twelve
  console pages plus the storefront home, `/c`, `/c/audio`, a product page,
  `/cart` and `/checkout`. Detail-page identifiers are discovered from the
  running app (rendered link first, the console's own JSON API as fallback),
  never invented; a page with no real record behind it is reported and skipped.
- Per page the harness records console errors, uncaught exceptions, HTTP and
  network failures, `documentElement.scrollWidth` against the layout viewport,
  the elements that actually reach past that viewport, how many visible
  controls are covered by something else at their own centre point, and the
  resolved computed style plus matching-rule count of the main layout
  containers — a container that exists in the markup but matches no CSS rule is
  the signature of unstyled layout, and it is reported as `UNSTYLED`.
- Output: `.tmp/visual/shots/*.png`, `.tmp/visual/full/*.full.png` with
  `--full`, and `.tmp/visual/report.json`. `.tmp/` is git-ignored.
- `--strict` exits non-zero on console errors, failed requests or horizontal
  overflow; `--pages=` filters; `--list` prints the catalogue.

**What the baseline found (this is a measurement, not a claim).** 38 of 38
screenshots captured, 0 console errors, 0 uncaught exceptions, 0 failed
requests, 0 unstyled pages — and 6 pages with horizontal overflow, every one
of them an admin page at 390px: dashboard +155px, products +252px, categories
+135px, inventory +35px, orders +321px, customers +173px. The overflow is real
content, not a drawer: on `/admin/orders` the `table.data-table--sticky`
measures 686px inside a 390px viewport, and on `/admin` the `div.card` itself
is 444px wide. The same run also recorded that on `/admin/login`, at both viewports, all
five controls — brand link, both inputs, the submit button and the
back-to-storefront link — have `img.auth__art-img` on top of them at their own
centre point, so a real mouse press on the sign-in button never reaches it.
The same probe flags nine controls on each of the six storefront pages, but
those are **not** confirmed defects and this pass does not claim them as one.
Inspecting the captures shows the storefront rendering correctly at both
viewports, and the flagged items resolve to elements that are laid out behind
the hero rather than to anything a visitor can see; the header navigation
items that the probe pairs with `input#q` are adjacent to it, not underneath
it. The metric is reported verbatim in `report.json` so the repair tickets can
confirm or dismiss each entry against a real render instead of inheriting a
conclusion. The defects this pass *does* confirm visually are the six
overflowing admin pages, the sign-in overlay and the stacked console shell.

**Root cause of the broken admin shell, located.** The admin templates and
`admin.css` have drifted apart: 98 class names used by the admin templates have
no rule in any stylesheet, and 83 classes defined by `admin.css` are used by no
template at all. Two mismatches explain the worst symptoms exactly.

`layout.html:25` opens `<div class="console__grid">` while `admin.css:31`
styles `.console__body { display: flex; min-height: 100vh; }`, and no
`.console__grid` rule exists anywhere in the project. The sidebar and the main
pane therefore never become flex siblings: the sticky, `100vh`-tall sidebar
fills the first viewport and `.console__main` is pushed beneath it. The style
probe confirms it — on `/admin` at 1440x900 `.console__main` resolves to
`x: 0, y: 892, width: 1430` and `main#main` to `y: 970`, so the whole console
body starts below the fold. The dashboard screenshot is not missing content;
the content is one viewport down.

`login.html` uses fifteen `auth__*` names that `admin.css` does not define
(`auth__split`, `auth__form-pane`, `auth__inner`, `auth__title`, `auth__lede`,
`auth__eyebrow`, `auth__form`, `auth__help`, `auth__foot` and six `auth__art-*`)
while `admin.css` still styles an older `auth__aside` / `auth__main` /
`auth__card` / `auth__hint` / `auth__back` / `auth__stats` set that no template
uses. The one name that *does* match is the defect: `admin.css:539` defines
`.auth__art { position: absolute; inset: 0; width: 100%; height: 100%;
object-fit: cover; opacity: 0.85; }` for a decorative image, and `login.html:70`
applies it to a whole `<section class="auth__art">`. The section is stretched
across the viewport and painted over the form — which is exactly why all five
controls on the page report `section.auth__art` at their own centre.

Neither is a styling preference. Both are name mismatches between a template
and a stylesheet, and both can be fixed without touching the visual identity.

**Verification.** `node scripts/visual.mjs` exits 0 and writes 38 screenshots;
`node scripts/visual.mjs --strict` exits 1 on the same run because of the six
overflowing pages; `bash scripts/smoke.sh` reports `PASS: smoke test ok`.
`data/nexus.db`, `data/nexus.db-wal` and `data/nexus.db-shm` have identical
MD5 checksums before and after every run, and no Chrome or server process
survives the harness, including when it is interrupted with SIGINT.

### step-013 / N1-ogsq - three sources of truth for stock, and a ledger that never saw a sale

**Why.** Step 012 left a measurement: the console is broken visually. This pass
looks at the other half of the operator's complaint — that the numbers the
shopper sees, the numbers the API serves and the numbers in `products.stock`
were never compared against each other, and that the inventory ledger was
empty while sixteen orders existed. Everything below was measured on a copy of
`data/nexus.db` (`.tmp/triple/nexus.db`); the real database is only ever read,
and every write test ran against the copy.

**The measurement, before any change.**

- `products`: 29 rows, 27 published, 2 unpublished — `aureus-studio-14-creator`
  (stock 0) and `lumina-nova-mini` (stock 1). 6 published products sit at or
  below their `low_stock_threshold` with stock above zero, and exactly one
  product in the whole table is at zero stock: the unpublished one.
- `GET /api/products`: 27 items. `stock`, `in_stock`, `low_stock` and
  `featured` agree with the database for all 27, and neither unpublished
  product leaks into the response.
- `/c`: 27 cards, the same 27 slugs, no unpublished product. Every card badge
  matches the level in the database under `site.go`'s `cardBadge` rule
  (`Sold out` at zero, `Only N left` at or below the threshold, `Featured`
  when featured and comfortably stocked, nothing otherwise), and the
  add-to-basket form is present on exactly the in-stock cards.
- `/c?in_stock=1`: 27 products — every published product, which is the same
  set the database says has stock. The zero-stock row is unpublished, so the
  seeded storefront legitimately renders no `Sold out` card; that state is
  reachable and is now covered by a test that drives a published product to
  zero.
- All 27 `/p/{slug}` pages: correct stock badge, and the unpublished slugs
  return 404 as they should.
- `/admin/inventory`: 7 worklist rows, exactly the products at or below
  threshold including the two unpublished ones, with the stored level.
- `inventory_movements`: **0 rows**, against 16 orders and 38 order items.

**Decision: what the ledger is for.** `internal/store/orders.go` decremented
stock inside `CreateOrder` and never wrote a movement; `CancelOrder` wrote one;
`ApplyStockChange` wrote one. The seeded demo orders are inserted straight into
`orders` and `order_items` and never pass through `CreateOrder`, so no stock was
ever reserved for them and no before/after history exists to record. Writing
movement rows for the demo history would invent a `stock_before`/`stock_after`
trail that contradicts `products.stock`. The ledger therefore covers only stock
the running application moves: checkout, cancellation and administrative
adjustment. A freshly seeded database legitimately shows an empty ledger — and
the inventory screen now says that instead of implying history is missing. This
is recorded in a comment above the seeded orders in `seed.go` and pinned by a
test, so the next person to touch seeding meets the decision rather than
rediscovering it.

**Defect 1 — a checkout moved stock without leaving a trace.** `CreateOrder`
reserved units inside its transaction and committed, so `products.stock` fell
while `inventory_movements` stayed empty. The admin inventory page could
explain a cancellation but never the sale that caused it, and "never" in the
Last moved column was true for every product that had been bought. Fixed in
`internal/store/orders.go`: the reservation loop now keeps the before-value it
already read, and the same transaction inserts one movement per line —
`delta = -quantity`, `stock_before`, `stock_after`, `reason = "order NX-…
placed, N units sold"`, `actor = system`, `order_id` — so the ledger is
committed with the order or not at all. `CancelOrder` and `CreateOrder` now
share one `SystemActor` constant.

**Defect 2 — cancelling from the console did not return the stock.**
`admin_forms.go` routed every status change, `cancelled` included, to
`UpdateOrderStatus`, which stamps the status and nothing else. The administration
JSON API (`POST /admin/api/orders/{id}/cancel`) called `CancelOrder`, which
returns the units and writes a movement. Two entry points, two different
outcomes for the same operation: cancel in the browser and the units are gone
forever. The form handler now calls `CancelOrder` for cancellations, reports
`ErrNotCancellable` as the `transition` notice the console already renders, and
keeps the plain status path for every other transition.

**Defect 3 — the buy box invited orders for stock that did not exist.**
`productPage` passed `shop.MaxCartQuantity` (999) as the quantity ceiling for
every product, so a product with 4 units left offered a stepper that reached
999 and only failed when the basket was submitted. The ceiling is now
`min(stock, MaxCartQuantity)` through a small `maxBuyQuantity` helper; the
global ceiling still wins for well-stocked products and the sold-out page still
renders no buy box at all.

**What did not change.** No product was added, no stock was edited to make a
number look better, no design token, class or template structure was touched.
The only template edit is three sentences of copy on `/admin/inventory` that
describe what the ledger records.

**Tests added (all three defects were reproduced first, then re-introduced to
prove each test fails without its fix).**

- `internal/store/orders_ledger_test.go`: a checkout writes exactly one correct
  movement per line, tied to the order, ending where `products.stock` is; an
  order that lists one product on two lines chains its movements
  before -> after -> before; a place-then-cancel cycle leaves a continuous
  ledger that ends at the original level; an order for more units than stock
  leaves neither stock nor ledger rows behind.
- `internal/store/seed_test.go`: the seeded dataset carries orders and order
  items but zero movements, still contains its out-of-stock and low-stock demo
  products, and reports no last-moved time — the decision above, pinned.
- `internal/web/stock_state_test.go`: the product page's quantity ceiling
  follows the stock level (ceiling for a deep product, exact stock when low, no
  buy box at zero); catalog card badges, the sold-out card state and
  `?in_stock=1` agree with the stored level; cancelling an order through the
  console form returns the units, writes the movement and audits
  `order.status.cancelled`.

**Verification.** `go test ./internal/store/... ./internal/catalog/...
./internal/web/...` passes. `go test -race` on the same three packages is clean
but needs the timeout earlier passes already had to add for `internal/web`:
`-race -timeout 25m`, because that suite is 610 s under the race detector
(password-hashing rate-limit tests) and Go's default 10 m panics first.
`bash scripts/e2e.sh` reports 67 checks passed. The three-source comparison was
also run end to end: after a real browser-shaped checkout of 2 units the
database, the JSON API, the product page ceiling and the admin ledger all move
together, and the ledger row's `stock_after` equals `products.stock`.
`data/nexus.db` is unchanged (it is git-ignored and was only ever copied).

**One accepted lag, recorded rather than hidden.** The catalog JSON API is
served with `Cache-Control: public, max-age=15` and an ETag
(`catalogCacheSeconds`). A client that caches the response can therefore show a
stock level up to 15 seconds old. There is no server-side cache: a fresh
request is always current, which the post-checkout comparison confirms.

### step-014 / N1-0teh - two CSRF rules, and a shopper who could never check out

**Why.** Step 013 fixed the numbers. This pass walks the purchase the way the
ticket asked: a real browser and a plain form post, against a copy of
`data/nexus.db`, from a catalog card to an order confirmation and back through
order lookup. The point was to find out whether the two write paths — the
no-JavaScript `<form>` posts and the JSON API that `static/js/cart.js` drives —
enforced the *same* rule, because if they did not, a customer with an existing
basket could be bounced to `/cart?error=csrf` no matter what they did.

**The defect, read out of the code and then reproduced.** There were two
implementations of the double-submit rule and they disagreed.

- `internal/web/site.go` `verifyFormCSRF` compared the readable `nexus_csrf`
  cookie **and** the `csrf_token` form field against the session, but
  `storefront.cartWrite` only called it when a `nexus_cart` cookie was already
  present. A first-time shopper was therefore let through.
- `internal/shop/api.go` `verifyCSRF` demanded a non-empty `X-CSRF-Token`
  header **and** a non-empty cookie, both equal to the session token, on every
  write — including the write that had just created the session. A cold browser
  sends neither, so **`POST /api/cart/items` answered `403 csrf_failed` to a
  shopper who had never been given a token**, while the identical request as a
  form post succeeded. Two rules, two verdicts, one basket.
- `cartSummary` resolved the basket with `CartSession`, which *creates* a
  session. A page view therefore minted a basket, and when the server later
  forgot that session the next page view minted another one with a **new**
  token, rendered that new token into the page, and left the browser
  presenting the old cookie. The comparison could never succeed again: the
  shopper was bounced to `/cart?error=csrf` forever, and no amount of reloading
  could fix it, because the page kept showing a token for a session the browser
  would never name.
- `static/js/api.js` read the token from the cookie only, with no fallback to
  the token the page held, so once the cookie drifted the API call could not
  recover even when the rendered page was correct.

**The fix: one rule, in one place.**

- `internal/shop/csrf.go` (new) holds the rule: `CheckCSRF(sess, presented,
  cookie)` returns `CSRFAllowed`, `CSRFHealable` or `CSRFDenied`. `presented`
  is the authoritative carrier — the `X-CSRF-Token` header on the JSON API, the
  `csrf_token` field on the forms — and it is compared against the token stored
  on the session, the only copy an attacker cannot read. The cookie is the
  double-submit twin and only decides whether the response has to reissue the
  pair.
- A write that had to **create** the session is exempt. There is nothing to
  protect: the browser has never seen that session's token, and refusing would
  lock a first-time shopper out instead of stopping anything.
- `CSRFHealable` means the authoritative carrier was right and only the
  readable twin went missing or stale. The shopper is legitimate — the token
  could only have come from a page served to this same browser — so the request
  proceeds and the server hands out a fresh pair.
- `Service.CartPeek` (new) resolves a live session without ever creating one,
  and the storefront page views use it. A stale cookie now leaves the page
  token-less instead of rendering a token for a session the browser will never
  name. Sliding expiry is preserved.
- `API.cartWriteFor` resolves the session and enforces the rule in one step, so
  no handler can forget half of it. All ten mutating endpoints now go through
  it; the old per-handler `verifyCSRF` calls are gone.
- `storefront.cartWrite` and `storefront.submitCheckout` call the same
  `shop.CheckCSRF`, so the form path and the API path cannot drift apart again.
- `static/js/api.js` gains `csrfToken()`: the cookie wins, `document.body
  .dataset.csrf` is the fallback. `static/js/cart.js` gains `syncCSRFToken()`,
  which stamps the current token into every add-to-cart form and into
  `data-csrf` after each basket refresh and again on submit, so the no-JavaScript
  fallback carries exactly what the API call would have sent. The field is
  hidden; nothing visible changes.
- `assetVersion` 3 -> 4 so the updated modules are fetched.

**What did not change.** The checkout UI, its copy, its four-step layout, the
basket design and every colour, type and animation token are untouched. No
product was invented, no stock was edited to make a journey pass, and
`data/nexus.db` was only ever copied.

**Verification.**

- `internal/shop/csrf_test.go` (new) pins the rule itself and the two regressions:
  a session-creating write is accepted without a token, and a stale readable
  cookie is healed rather than rejected. A read of the API with no cookie must
  not write a session row.
- `internal/web/purchase_journey_test.go` (new) drives the real handlers with a
  cookie jar and plain form posts: a cold catalog card form is never bounced, a
  cold product-page form is never bounced, a five-case matrix proves the form
  path and the JSON path reach the **same verdict** for the same shopper state
  (and that a forged token is still refused on both), and a full form-post
  checkout is checked against the database — `products.stock` falls by exactly
  the ordered quantity, one `inventory_movements` row is written with the right
  `stock_before`/`stock_after` and tied to the order that was created, an
  oversold checkout leaves stock and ledger untouched, and a double submit does
  not sell the stock twice.
- `scripts/e2e.sh` grew from 67 to **77 checks**: the first write's redirect
  target is now inspected (a 303 to `/cart?error=csrf` used to look like a
  pass), a cold catalog card form is posted with exactly the fields the markup
  carries, the JSON API is shown to accept the token the browser holds and to
  refuse a tokenless write to an existing basket, the plain form is shown to
  reach the same verdict for that same state, and the order is checked against
  the database — stock down by the ordered quantity, a ledger row with the
  matching `stock_before`, `stock_after` and `delta`, named after the order the
  shopper was shown.
- `work/browser-journey.mjs` drives a real headless Chrome over the DevTools
  protocol against a copy of the real database: **all checks pass**, no console
  error, no failed request, no response anywhere carrying `error=csrf`, and no
  horizontal overflow at 390 px.
- **Eleven of the thirteen journey screenshots are byte-identical to the
  previous capture**, including every step of the purchase journey. The two that
  differ are the cold desktop homepage (0.147% of pixels, inside the
  featured-carousel band) and the mobile homepage (0.283%, an 8 px band behind
  the hero card). Both are the hero's auto-advancing content captured on a
  different frame; stacked crops of each were inspected and show the badge,
  pills, typography and colours lining up exactly. The visual design is
  unchanged, measured rather than asserted.
- `go test -race -count=1` is clean across `internal/shop`, `internal/store`,
  `internal/web` and `internal/web/authmiddleware`. `internal/web` measures 641 s
  under the detector and needs `-timeout 35m` to avoid Go's default 10-minute
  panic; step 013 recorded the same suite at 610 s, so this is the known
  baseline growing with the tests added since.

**Known limitation, recorded rather than hidden.** The exempt case means a
request that creates a session is accepted without a token. That is safe here
because the session it creates belongs to the requester: a third-party site
cannot make a visitor's browser present another shopper's basket, and a visitor
who already has one is on the enforced path. It does mean an attacker can make
the server allocate a session row by posting to `/cart/add` with a bogus slug;
that was already true of the plain form path and is bounded by the existing
rate limits and the expired-session janitor.

### step-015 / N1-p0eu - the console stylesheet and the console markup spoke two languages

The admin panel was not badly designed; it was unstyled. `admin.css` had grown a
vocabulary of its own (`.console__body`, `.console__content`, `.sidebar__link`,
`.topbar__crumbs`, `.auth__aside`, `.auth__card`) while the templates emitted a
different one (`.console__grid`, `.nav-list`, `.nav-item`, `.content__head`,
`.auth__split`, `.auth__form-pane`). Measured across the tree, **98 class names
used by the admin templates had no rule in any stylesheet** and **83 classes
defined by `admin.css` were used by no template at all**. Two mismatches explain
the reported symptoms exactly.

*The shell was stacked, not side-by-side.* `layout.html` opens
`<div class="console__grid" data-console-grid>`, but the stylesheet only knew
`.console__body { display: flex; min-height: 100vh }`. With no `.console__grid`
rule the sidebar and the main pane never became flex siblings, and since
`.sidebar` is `position: sticky` with `height: 100vh` it claimed the whole first
viewport: a style probe put `.console__main` at `y: 892` and `main#main` at
`y: 970`, so the entire console body rendered *below the fold*. The dashboard
screenshot showed a sidebar and an empty main area.

*The sign-in artwork covered the sign-in form.* `admin.css` defined
`.auth__art { position: absolute; inset: 0; object-fit: cover }` for a
decorative image; `login.html` applied that name to a whole `<section>`, which
stretched across the viewport and painted over every control on the page.

Both were repaired inside `admin.css` only — no framework, no build step, no
new dependency, and the storefront is untouched. The rules reuse the tokens the
console already had (`--sidebar-w`, `--topbar-h`, `--accent`, `--surface-*`,
`--line`, `--r-*`, `--fs-*`, `--s-*`, `--dur-*`) and keep the existing dark
identity:

- `.console__grid` is the flex shell again, with the sidebar sticky and
  correctly sized, and collapse plus mobile drawer behaviour driven by the
  `data-sidebar-toggle` / `data-sidebar-mobile` attributes `admin.js` already
  wires.
- The topbar lays out its menu button, breadcrumb, search and avatar menu on one
  row; the content column gets real padding and a max-width.
- The login split screen balances the form pane against the artwork pane at
  desktop and stacks cleanly on a phone.
- `.data-table`, `.kpis`, `.filters` and the rest of the page-body vocabulary are
  styled, because `admin.css` had styled `.table` and `.grid--kpis` while the
  pages emit `.data-table` and `.kpis` — which left every console table
  unstyled and wide enough to overflow a phone.

Three further defects were found by rendering rather than by reading, and fixed
the same way:

- **The last column of every console table was silently cut off.** `.card--table`
  used `overflow: hidden` to clip the table to its rounded corners, so a table
  wider than its column simply lost its tail — on `/admin/categories` the Delete
  button was sheared in half, measured at 56 px of missing width at 1440x900. The
  card is now `overflow-x: auto; overflow-y: hidden`, so a wide table scrolls
  inside its own card instead of disappearing. Corner clipping still holds.
- **Short words were being broken mid-character.** Forcing
  `overflow-wrap: anywhere` on table cells let a narrow column compress a slug
  such as `audio` into `aud` / `io`. Since the table now scrolls to its natural
  width, the forcing is unnecessary and was removed; `code` in a table is
  `white-space: nowrap` so SKUs stay on one line.
- **Dashboard tables widened the page on a phone.** They sit in ordinary cards,
  not `.card--table`, so the mobile scroll rule now covers them too
  (`.card:has(> .data-table)`), removing a 97 px horizontal overflow.

A guard rail now stops the drift recurring. `internal/web/admin_css_contract_test.go`
parses every `templates/admin/*.html`, extracts each static class name and fails
if one has no rule in `base.css`, `components.css` or `admin.css` — the three
sheets the shell actually links. Coverage is **185 of 187** classes; the two
exceptions (`flash--`, `kpi--`) are template-composed modifier prefixes that are
never a class in the DOM, and each is documented with its reason. The test also
fails on an exception that is no longer used, so the list cannot rot, and it
asserts the shell links exactly the analysed stylesheets so a fourth sheet
cannot appear unnoticed. The guard was verified to work by deleting a real rule
(`.menu__role`) and watching it fail with the offending template named.

**Verification.** `go test ./internal/web/...` passes; `bash scripts/admin-e2e.sh`
passes 71 checks, including the no-JavaScript form-post path through the
console; `node scripts/visual.mjs` renders 38/38 screenshots at 1440x900 and
390x844 with 0 console errors, 0 page errors, 0 failed requests and 0 overflowing
pages, and a geometry probe reports 0 clipped tables, 0 blocked controls and 0
horizontal overflow across the console. `go test -race -count=1 -timeout 35m
./internal/web/...` is clean at 656 s. The rendered PNGs were inspected directly,
not inferred from HTML.

**The storefront was not changed, and that is measurable.** No storefront
stylesheet, template or script appears in the diff; the only shared file touched
is `components.css`, and the change is purely additive (a new `.btn--xs` rule
that no storefront template uses). A pixel comparison of the storefront against
the pre-repair baseline does show large differences - up to 54% on some pages -
but comparing two consecutive runs of the *same* code shows differences of the
same size (58% on the mobile homepage, 43% on the desktop catalogue), so that
figure measures the harness rendering live data and an auto-advancing carousel
against itself. It is not evidence of a design change, and it is recorded here
rather than glossed over: the storefront diff cannot be read as a regression
test, and a future pass that wants one needs a frozen fixture database.
