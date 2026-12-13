# NEXUS

NEXUS is a premium electronics e-commerce platform: a cinematic, dark-themed
storefront with a full administration panel, backed by a single self-contained
Go binary and a persistent SQLite database.

## Stack

- **Backend:** Go (stdlib `net/http`, no web framework), SQLite via
  [modernc.org/sqlite](https://modernc.org/sqlite) (pure Go, no CGO).
- **Frontend:** Server-rendered pages + vanilla CSS/JS served from an
  embedded filesystem; the binary is fully self-contained.
- **Auth:** Session cookies with bcrypt password hashing
  (`golang.org/x/crypto/bcrypt`).
- **Tests:** stdlib `testing` + `httptest`.

### Why this stack

The whole application is two direct dependencies: `modernc.org/sqlite` (a pure
Go SQLite port, so there is no CGO, no C toolchain and no database server to
install) and `golang.org/x/crypto` (bcrypt for password hashing). Everything
else - routing, templates, static assets, sessions, CSRF, rate limiting, the
SVG artwork generator, the charts - is written on the standard library.

The reasoning:

- **No framework.** Go 1.22+ `net/http` has method- and pattern-aware routing,
  which is all a single-binary app of this size needs. `html/template` gives
  context-aware autoescaping, so no template engine and no sanitizer dependency
  are required.
- **SQLite is the right persistence layer.** The product is one process with
  one writer; WAL mode plus a 5 s busy timeout gives concurrency without an
  external server, and the whole state is a single file you can back up with
  `cp`.
- **No frontend build step.** The CSS is a hand-written design system and the
  JavaScript is native ES modules, both embedded with `go:embed`. There is no
  node_modules tree, no bundler and nothing to break a release.
- **Deterministic artwork.** Product, brand, category and hero imagery is
  generated as SVG from a seed, so the demo has real visuals with zero binary
  assets and no network calls at runtime.

## Layout

```
cmd/nexus/            single binary entrypoint (config, DB, HTTP server)
internal/config/      typed configuration loaded from env/flags
internal/store/       SQLite store: connections, pragmas, migrations
internal/catalog/     public catalogue: filtering, search, facets, artwork,
                      typeahead, related products and view analytics
internal/imgsvc/      deterministic SVG artwork generator (products, brands,
                      categories, hero art) - no external images, no network
internal/web/         HTTP handlers, middleware, rendering
internal/web/static/  embedded site assets (served by the self-contained binary)
internal/web/templates/site/  storefront page templates (html/template)
internal/web/static/css/   hand-written design system (no build step)
internal/web/static/js/    ES modules (no framework, no bundler)
scripts/              smoke test, storefront/admin e2e walks, latency probe
data/                 runtime SQLite database (gitignored)
```

## Getting started

### Quick start

```bash
make build && make run      # then open http://localhost:8080
```

Or without make:

```bash
go run ./cmd/nexus                                   # http://localhost:8080
# or explicitly:
go build -o bin/nexus ./cmd/nexus
NEXUS_ADDR=:8080 NEXUS_DB=data/nexus.db NEXUS_SEED=true ./bin/nexus
```

The first start creates `data/nexus.db`, applies the migrations and seeds the
demo catalogue, orders, customers and the administrator account. Seeding is
idempotent: an already populated database is left untouched.

### Demo credentials

| Role      | Email                  | Password          |
| --------- | ---------------------- | ----------------- |
| Admin     | `admin@nexus.dev`      | `NexusAdmin!2024` |
| Customer  | `ava.chen@example.com` | `NexusDemo!2024`  |

Other seeded shoppers share the customer password:
`marcus.reid@example.com`, `priya.natarajan@example.com`,
`jonas.lindqvist@example.com`, `sofia.marino@example.com`. The console lives at
`/admin`, the storefront at `/`.

Guest checkout needs no account: an order can be looked up afterwards at
`/order/<number>?email=<the e-mail used at checkout>`.

### Resetting the data

```bash
./bin/nexus -reset                    # deletes data/nexus.db (+ WAL sidecars), reseeds
rm -f data/nexus.db data/nexus.db-wal data/nexus.db-shm   # the manual equivalent
make seed                             # make target that runs the server with -reset
```

### Environment variables and flags

Every setting is available as a flag and as an environment variable; flags win.

| Flag              | Environment           | Default          | Meaning |
| ----------------- | --------------------- | ---------------- | ------- |
| `-addr`           | `NEXUS_ADDR`          | `:8080`          | listen address |
| `-db`             | `NEXUS_DB`            | `data/nexus.db`  | SQLite file path (parent directories are created) |
| `-seed`           | `NEXUS_SEED`          | `true`           | load demo data when the database is empty |
| `-reset`          | `NEXUS_RESET`         | `false`          | delete the database before start-up |
| `-log-level`      | `NEXUS_LOG_LEVEL`     | `info`           | `debug`, `info`, `warn` or `error` |
| `-static-dir`     | `NEXUS_STATIC_DIR`    | (embedded)       | serve assets from a directory instead (asset caching is disabled in that mode) |
| `-session-ttl`    | `NEXUS_SESSION_TTL`   | `12h`            | session lifetime, 1m–720h |
| `-cookie-secure`  | `NEXUS_COOKIE_SECURE` | `false`          | mark session cookies `Secure` (turn on behind TLS) |

Health probes: `GET /healthz` (process up) and `GET /readyz` (uptime).

## Storefront

Server-rendered HTML with progressive enhancement: every page works with
JavaScript disabled (plain `GET` forms and normal form posts), and the ES
modules upgrade the experience on top.

| Route | Page |
| --- | --- |
| `GET /` | cinematic hero, category showcase, featured carousel, new arrivals, best rated, editorial strip |
| `GET /c`, `GET /c/{category}` | catalog with sidebar filters, sort, chips, pagination |
| `GET /p/{slug}` (alias `/product/{slug}`) | gallery, buy box, tabs, JSON-LD, related products |
| `GET /img/view/{slug}.svg?view=angle\|detail\|scene` | additional generated gallery views |
| `GET /cart` | basket with quantity steppers, coupon and delivery choice |
| `GET /checkout`, `POST /checkout` | four-step checkout, validated on the client and the server |
| `GET /order/{number}?email=…` | order confirmation and guest lookup |
| `POST /cart/add`, `/cart/update`, `/cart/remove`, `/cart/coupon`, `/cart/delivery` | basket writes (form posts or JSON) |
| `POST /api/newsletter` | footer newsletter subscription |

Catalog state lives entirely in the query string (`q`, `category`, `brand`,
`min_price`, `max_price`, `in_stock`, `min_rating`, `featured`, `sort`, `page`,
`per_page`), so every view is shareable and works without JavaScript.

Styling is a hand-written design system in `internal/web/static/css` (CSS custom
properties, fluid type scale, 4px spacing rhythm, focus-visible rings,
`prefers-reduced-motion` support). JavaScript is plain ES modules in
`internal/web/static/js`, loaded with `type="module"`; there is no build step,
no CDN and no network dependency.

## Public JSON API

Every response is a JSON envelope: `{"data": ...}` on success and
`{"error": {"code", "message", "param"}}` with the matching HTTP status on
failure. List endpoints also carry `meta` (pagination) and `facets` (filter
counts for the sidebar).

| Endpoint | Purpose |
| --- | --- |
| `GET /api/products` | catalogue list: `q`, `category`, `brand`, `min_price`, `max_price`, `in_stock`, `min_rating`, `featured`, `sort` (`relevance`, `price_asc`, `price_desc`, `newest`, `rating`), `page`, `per_page` (capped) |
| `GET /api/products/{slug}` | one product with specifications, tags and artwork URLs |
| `GET /api/products/{slug}/related` | same category or brand, rating ordered, source excluded |
| `GET /api/categories` | categories with product counts |
| `GET /api/categories/{slug}/products` | products of one category (same filters as the list) |
| `GET /api/search/suggest?q=` | typeahead, minimum 2 characters, single-flight with a 30s cache |
| `GET /img/product/{slug}.svg` | generated product artwork |
| `GET /img/category/{slug}.svg` | generated category artwork |
| `GET /img/hero/{variant}.svg` | generated homepage hero art |
| `GET /img/brand/{brand}.svg` | generated brand mark |

Artwork is rendered from the product/category record, cached with a strong
ETag and `Cache-Control: public, max-age=3600`, and is byte-identical for the
same input.

Product views are recorded asynchronously: the request hands the event to a
buffered channel and returns, a background goroutine writes batches, and
overflow is dropped rather than applied back-pressure to the storefront.

## Shopping API

Cart, checkout, orders and customer accounts. All responses use the same JSON
envelope, all writes are CSRF protected (double-submit cookie) and all prices
are recomputed server side on every request — a client never sends a total.

Cart identity is the `nexus_cart` cookie, backed by a `sessions` row with
`kind = 'cart'`, so a basket survives a restart, and `POST /api/cart/merge`
moves an anonymous basket onto the customer account after sign-in.

| Endpoint | Purpose |
| --- | --- |
| `GET /api/cart` | lines, delivery options and the full totals breakdown |
| `POST /api/cart/items` | add a product: `{product_slug, quantity}` (409 above stock) |
| `PATCH /api/cart/items/{line_id}` | change a line quantity: `{quantity}` |
| `DELETE /api/cart/items/{line_id}` | remove one line |
| `DELETE /api/cart` | empty the cart |
| `GET /api/cart/totals` | just the price breakdown, for polling while editing |
| `POST /api/cart/delivery` | choose `standard`, `express` or `pickup` |
| `POST /api/cart/coupon` / `DELETE /api/cart/coupon` | apply or drop a promotion code |
| `POST /api/cart/merge` | merge the anonymous cart into the signed-in customer's |
| `GET` / `POST /api/checkout` | read or save the shipping address and delivery method |
| `POST /api/checkout/confirm` | place the order (atomic stock decrement, `NX-YYYYMMDD-XXXXX` number) |
| `GET /api/orders` | order history of the signed-in customer |
| `GET /api/orders/{number}?email=` | a guest order looked up by number and email |
| `POST /api/orders/{number}/cancel` | cancel while the order is pending or paid |
| `GET /api/account` | the signed-in customer |
| `POST /api/register`, `POST /api/login`, `POST /api/logout` | customer accounts |

Rules that the server enforces:

- Quantity is bounded by available stock; exceeding it returns `409`.
- Unit prices, line totals, subtotal, tax and shipping always come from the
  database and the settings table (`commerce.tax_rate`,
  `commerce.free_shipping_threshold_cents`, `commerce.flat_shipping_cents`,
  `commerce.express_shipping_cents`).
- Delivery is standard, express or pickup; standard becomes free above the
  configured threshold.
- Coupons support percentage and fixed-amount rules with an optional minimum
  subtotal, per-customer limit and expiry date. The seeder adds `NEXUS10`
  (10% off) and `WELCOME25` (25 off over 150) as working examples.
- Checkout writes the order and its items in one transaction and decrements
  stock with `UPDATE ... WHERE stock >= qty`, rolling back and returning `409`
  when the stock does not cover the basket.
- Payment is simulated: checkout records an internal `SIM-...` reference. No
  external payment provider is contacted and no card data is stored.
- Auth and checkout endpoints sit behind a per-IP token bucket and answer `429`
  with `Retry-After` once it is empty.

Cookies: `nexus_cart` is `HttpOnly`, `SameSite=Lax`; `nexus_csrf` is readable by
scripting on purpose (the double-submit pattern) and stays `SameSite=Lax`;
`nexus_customer` is `HttpOnly`. All of them add `Secure` when
`NEXUS_COOKIE_SECURE=true`.

## Administration

Sign in at `/admin/login` with the demonstration account created by the seeder:

| Field      | Value             |
| ---------- | ----------------- |
| Email      | `admin@nexus.dev` |
| Password   | `NexusAdmin!2024` |
| Role       | `superadmin`      |

Change the password from the dashboard before using anything other than the
demo data. Session and CSRF behaviour:

- Sessions are server-side rows (`sessions` table) identified by the
  `nexus_admin` cookie: `HttpOnly`, `SameSite=Lax`, `Path=/admin`,
  `Max-Age` equal to `NEXUS_SESSION_TTL` (default 12h). Set
  `NEXUS_COOKIE_SECURE=true` when serving over TLS.
- Every state-changing admin request needs the synchroniser token, sent as the
  `csrf_token` form field or the `X-CSRF-Token` header. Tokens are compared in
  constant time and rotated on login and on password change.
- Five failed sign-ins lock the account for 15 minutes; a locked account
  rejects even the correct password until the window passes.
- Sign-in success, failure, lockout, logout and password changes are written to
  the `audit_log` table.
- Expired sessions are removed lazily on presentation and by a background
  janitor (see `Server.Janitor`).
- Password policy: at least 12 characters, three of upper/lower/digit/symbol,
  with a small blocklist of obvious passwords.

### Administration console

The console itself is server-rendered Go templates plus one dependency-free ES
module (`web/js/admin.js`) and a small SVG chart engine (`web/js/charts.js`):
no framework, no bundler, no CDN. Every page works without JavaScript; the
script only adds the interactive layer on top.

| Page | Route | What it does |
| ---- | ----- | ------------ |
| Sign in | `/admin/login` | Split-screen layout with generated hero art, lockout and error messaging, no password autocomplete |
| Dashboard | `/admin` | KPI cards (revenue, orders, AOV, conversion, low stock), period selector, revenue area chart, order status donut, top products bars, category share |
| Products | `/admin/products` | Paginated searchable table, status and stock badges, bulk actions bar, create/edit form with live slug preview, spec repeater, artwork palette picker and archive confirmation |
| Categories | `/admin/categories` | Inline editable table with sort order controls |
| Inventory | `/admin/inventory` | Stock adjust with a mandatory reason, restock quick actions, movement history |
| Orders | `/admin/orders`, `/admin/orders/{id}` | Filterable table with status chips, detail page with items, totals, legal status transitions, internal notes, CSV export |
| Customers | `/admin/customers`, `/admin/customers/{id}` | Searchable table, lifetime value, order history, lock/unlock, create and edit |
| Settings | `/admin/settings` | Grouped, typed form with per-field validation feedback |
| Account | `/admin/account` | Password change and live session list |

- The synchroniser token is exposed to JavaScript through
  `<meta name="csrf-token">`; the script attaches it to `fetch` calls as
  `X-CSRF-Token`.
- Charts are drawn as inline SVG with axes, gridlines, hover tooltips, a legend
  and a keyboard-reachable data table fallback (`<details>`); the module
  honours `prefers-reduced-motion` and re-renders on resize.
- Tables have sticky headers, skeleton loading states and an `aria-live` region
  for asynchronous updates; modals trap focus and close on `Escape`.
- Destructive actions (archive, delete category, lock account, rewrite
  settings) require the `superadmin` role, enforced by the route guards.

### Administration JSON API

The dashboard talks to a JSON API under `/admin/api`. Every route is registered
from `adminapi.API.Routes()`, which is what keeps the guard, the CSRF rule and
the route audit in one place: no request reaches a handler without a verified
administrator session, and no state-changing request runs without a valid
synchroniser token (missing session `401`, missing or stale token `403`).

| Method | Path | Purpose |
| ------ | ---- | ------- |
| `GET` | `/admin/api/dashboard` | revenue/orders for today, 7d, 30d and 120d, series, status breakdown, top products and categories, low stock, recent orders |
| `GET` | `/admin/api/charts/series?metric=&range=` | one point per UTC day for the interactive charts (`revenue`, `orders`, `conversion`) |
| `GET` | `/admin/api/products` | paginated, filterable, sortable list (`q`, `category`, `stock`, `published`, `deleted`, `sort`, `page`) |
| `POST` | `/admin/api/products` | create (slug and SKU generated, uniqueness enforced) |
| `GET`/`PATCH`/`DELETE` | `/admin/api/products/{id}` | read, update, soft delete |
| `POST` | `/admin/api/products/{id}/restore` | bring a trashed product back |
| `POST` | `/admin/api/products/bulk` | publish, unpublish, move category, stock delta or delete in one call |
| `POST` | `/admin/api/products/{id}/stock` | `{delta}` or `{absolute}` plus a mandatory reason; writes an `inventory_movements` row |
| `GET`/`POST` | `/admin/api/categories` | list with product counts, create |
| `GET`/`PATCH`/`DELETE` | `/admin/api/categories/{id}` | read, update, delete (only when empty) |
| `GET` | `/admin/api/inventory/low-stock` | products at or below their threshold |
| `GET` | `/admin/api/inventory/movements` | inventory ledger, newest first |
| `GET` | `/admin/api/orders` | filter by status, dates and customer; paginated |
| `GET` | `/admin/api/orders/{id}` | one order with its items and the legal next statuses |
| `POST` | `/admin/api/orders/{id}/status` | `pending -> paid -> packed -> shipped -> delivered`, plus refund and cancel rules |
| `POST` | `/admin/api/orders/{id}/note` | append an internal note to the order history |
| `GET` | `/admin/api/orders.csv` | CSV export of the current filter, parsed by `encoding/csv` in tests |
| `GET`/`POST` | `/admin/api/customers` | searchable list, create with a bcrypt-hashed password |
| `GET`/`PATCH` | `/admin/api/customers/{id}` | shopper with order history and lifetime value; update |
| `POST` | `/admin/api/customers/{id}/lock` | lock or unlock an account |
| `GET`/`PUT` | `/admin/api/settings` | typed settings, validated per key, unknown keys rejected |
| `GET` | `/admin/api/audit` | recent administrative activity |

Behaviour worth knowing:

- Responses use a single envelope: `{data, meta}` on success and
  `{error: {code, message, fields}}` on failure. Validation failures answer
  `400` with a `fields` map keyed by field (`settings.commerce.tax_rate` for a
  nested setting), so a form can highlight every mistake at once.
- Deleting a product is soft (`deleted_at`); the trash is reachable through
  `?deleted=true` and restored with the restore route.
- Stock never goes negative: an adjustment that would is refused with `409`
  and no ledger row is written. Cancelling an order returns its units and
  records the movement against the order.
- Settings are typed (`string`, `int`, `float`, `bool`, `json`); a value is
  coerced to the declared type and range-checked before it is written.
- Writes record an `audit_log` row with the acting administrator, the entity
  and a JSON detail block.

## Roadmap

- [x] Foundation: config, store + migrations, HTTP server, middleware,
      health endpoints, smoke test.
- [x] Seed data: 24+ realistic products, categories, demo admin.
- [x] Catalogue API and generated artwork (filters, search, facets, typeahead).
- [x] Storefront: design system, homepage, catalog with filters, product pages,
      basket, checkout, order confirmation and the newsletter endpoint.
- [x] Cart and simulated checkout.
- [x] Admin auth and the administration JSON API: dashboard statistics and
      chart series, product/category/inventory/order/customer management and
      site settings.
- [x] Admin console: server-rendered dashboard, catalogue, inventory, order,
      customer, settings and account pages with in-house SVG charts.
- [x] Hardening and final polish: request ids, panic recovery, graceful
      shutdown, rate limits, cache headers, ETags, index spot check and the
      release gate (`make verify`).

## Testing

```bash
make test        # go test ./...              - unit + HTTP handler tests
make race        # go test -race ./...        - the same suite under the race detector
make vet         # go vet ./...
make fmt-check   # gofmt -s -l cmd internal   - fails when anything is unformatted
make e2e         # scripts/e2e.sh             - storefront walk
make admin-e2e   # scripts/admin-e2e.sh       - administration console walk
make perf        # scripts/perf.sh            - latency probe with a p95 budget
make verify      # fmt-check + vet + race + both e2e walks, in order
```

What each script does:

- **`scripts/e2e.sh`** builds the binary, boots it on a free port against a
  throwaway database and walks the customer journey with curl and one cookie
  jar: homepage, filtered catalog, empty search state, category page, product
  page, add to basket, forged-CSRF rejection, quantity update, invalid
  checkout (422), a real checkout, the confirmation page, guest order lookup
  (and its refusal for the wrong e-mail), newsletter, the absence of `ERROR`
  lines in the server log and a clean shutdown. **67 checks.**
- **`scripts/admin-e2e.sh`** does the same for the console without any
  JavaScript: anonymous gate, wrong password (401), sign-in with the seeded
  credentials, dashboard and chart APIs, product create/duplicate-SKU/edit,
  inventory adjustment with a reason, order status transition (including an
  illegal one), settings persistence, product archive, category creation, CSRF
  enforcement, password policy and logout. **71 checks.**
- **`scripts/perf.sh`** measures p50/p95/p99 latency for seven endpoints and
  fails when `/api/products` p95 exceeds 50 ms (override with
  `NEXUS_PERF_BUDGET_MS`).
- **`scripts/smoke.sh`** is the quick check: health, assets and the public API.

Unit tests cover configuration parsing, the store (migrations, pragmas,
repositories, seed, `EXPLAIN QUERY PLAN` index spot check), authentication
(bcrypt, lockout, expiry), the catalog (filtering, search ranking, facets),
commerce (pricing, coupons, checkout), the rate limiter, the artwork generator
and the HTTP layer (routing security audit, middleware, pages, APIs).

## Measured performance

`bash scripts/perf.sh 300` on a laptop-class machine, single process, seeded
database (24 products, ~150 orders), client and server on the same host, so the
numbers include process spawn-free loopback latency but exclude any network:

| Endpoint | p50 | p95 | p99 |
| -------- | --- | --- | --- |
| `GET /` (homepage) | 3 ms | 4 ms | 4 ms |
| `GET /api/products?per_page=24` | 1 ms | 1 ms | 2 ms |
| `GET /api/products/{slug}` | <1 ms | <1 ms | 1 ms |
| `GET /c?q=audio` (catalog page) | 2 ms | 3 ms | 3 ms |
| `GET /api/search/suggest?q=a` | <1 ms | <1 ms | <1 ms |
| `GET /img/product/{slug}.svg` | <1 ms | <1 ms | 1 ms |
| `GET /admin/api/dashboard` | 2 ms | 2 ms | 2 ms |

The committed budget - `/api/products` p95 under 50 ms - is met with a wide
margin. Cache behaviour that produces those numbers: catalog JSON carries
`Cache-Control: public, max-age=15`, generated artwork carries a strong ETag
plus `public, max-age=3600` and answers `If-None-Match` with a bodiless 304,
and the static CSS/JS bundle is served from memory with a sha256 ETag,
`public, max-age=600` and gzip for text assets.

## Operational hardening

- **Request logging with ids.** Every request gets an 8-byte random id, echoed
  back in `X-Request-Id` and logged with method, path, status, bytes, duration
  and client address.
- **Panic recovery.** Panics become a 500 in the site's own visual language (or
  JSON for `/api/*`); the stack trace is logged server-side only.
- **Graceful shutdown.** SIGINT/SIGTERM stop the listener, drain in-flight
  requests for up to 10 s, stop the session janitor, flush the buffered
  product-view recorder and then close the database.
- **Database.** WAL journal mode, `busy_timeout=5000`, foreign keys on; every
  query is parameterised (no string-built SQL anywhere - user input only ever
  reaches a `?` placeholder).
- **Sessions.** Expired rows are deleted on a background ticker and once more
  at shutdown; a fresh session id is minted on every login (session fixation
  guard) and admin logins are limited to 20 per minute per IP, checkout and
  customer sign-in to 30 per minute, and typeahead to 180 per minute.
- **Security headers.** CSP (`script-src 'self'`, no inline scripts),
  `X-Content-Type-Options: nosniff`, `X-Frame-Options: SAMEORIGIN`,
  `Referrer-Policy`, and `Cache-Control: no-store` on every authenticated
  console response.
- **Input limits.** Request bodies are size-capped (`MaxBytesReader`) and every
  field is length- and range-checked before it reaches the database.
- **XSS.** All output goes through `html/template`, which escapes per context.
  Product descriptions are markdown but are rendered as a *safe subset*: the
  body is split into paragraphs and the text is escaped, so no HTML from the
  database - or from an administrator form - can ever reach the page as markup.

## Design notes

- **One binary, one file.** Assets, templates and migrations are embedded, so
  deployment is a single executable plus a database path. There is nothing to
  install and no runtime network dependency.
- **Progressive enhancement.** Every workflow - filtering, basket edits,
  checkout, product creation, order status changes - is a plain HTML form post
  that works without JavaScript. The JavaScript only adds the nice parts
  (typeahead, cart drawer, charts, toasts) and is never required.
- **Server-rendered first, JSON alongside.** The console renders pages on the
  server and exposes the same data as JSON under `/admin/api/*`, so the
  end-to-end tests can drive the console with curl alone.
- **Money as integer cents, timestamps as RFC3339 UTC.** No float arithmetic on
  money anywhere, no timezone ambiguity in the analytics queries.
- **Charts without a chart library.** The dashboard draws its area, donut and
  bar charts as inline SVG in ~300 lines of vanilla JS, which keeps the bundle
  tiny and the CSP at `script-src 'self'`.
- **Artwork as code.** Product imagery is generated SVG derived from the
  product slug, so the catalogue looks photographed without shipping a single
  binary asset - and the images are cacheable by content hash.

## Conventions

- Go module path is `nexus`; all application code lives under `internal/`.
- Money is stored as integer cents (never floats).
- Timestamps are RFC3339 UTC.
- JSON APIs live under `/api/*`; server-rendered pages live under `/*`.
- Tests are `*_test.go` files runnable with `go test ./...`.
- Never use `time.Sleep` in tests; poll with deadlines instead.
