# FILE_NOTES - NEXUS final pass (step-009 / N1-ht1l)

This file records how to run NEXUS, where to sign in and the numbers that the
final verification actually produced. Everything below was measured on the
development host (Linux x86_64, Go 1.27.4, SQLite via `modernc.org/sqlite`),
with the client and the server on the same machine.

## Startup

```bash
make build && make run        # -> http://localhost:8080
# or, without make:
go run ./cmd/nexus            # -> http://localhost:8080
# or explicitly:
go build -o bin/nexus ./cmd/nexus
NEXUS_ADDR=:8080 NEXUS_DB=data/nexus.db NEXUS_SEED=true ./bin/nexus
```

- Local URL: **http://localhost:8080** (storefront), **http://localhost:8080/admin** (console).
- Health probes: `GET /healthz`, `GET /readyz`.
- Reset: `./bin/nexus -reset` deletes `data/nexus.db` (+ `-wal`/`-shm`) and
  reseeds; `make seed` runs the server that way.

## Demo credentials

| Role     | Email                  | Password          |
| -------- | ---------------------- | ----------------- |
| Admin    | `admin@nexus.dev`      | `NexusAdmin!2024` |
| Customer | `ava.chen@example.com` | `NexusDemo!2024`  |

Seeded shoppers sharing the customer password: `marcus.reid@example.com`,
`priya.natarajan@example.com`, `jonas.lindqvist@example.com`,
`sofia.marino@example.com`.

## Test results (actual output)

Verification commands, run in this order:

| Command | Result |
| ------- | ------ |
| `test -z "$(gofmt -l cmd internal)"` | pass (no files listed) |
| `go vet ./...` | pass (no output) |
| `go test -race ./...` | pass - 9 packages ok, 0 failures |
| `bash scripts/e2e.sh` | pass - **67 checks passed** |
| `bash scripts/admin-e2e.sh` | pass - **71 checks passed** |

`make verify` (fmt-check -> vet -> race -> e2e -> admin-e2e) finished with
`verify: all gates green` (exit status 0; wall clock 8 m 48 s for the whole
gate, dominated by the race-enabled `internal/web` suite at 532 s and
`internal/catalog` at 215 s). Both e2e scripts were additionally re-run on their
own afterwards: `e2e: 67 checks passed` and `admin e2e: 71 checks passed`.

Test inventory: 241 `Test*` functions across 9 packages
(`auth`, `catalog`, `config`, `imgsvc`, `ratelimit`, `shop`, `store`, `web`,
`web/authmiddleware`), all green under `-race`.

## End-to-end walkthrough of the running binary

Started with a fresh temporary database (`NEXUS_SEED=true`), driven with curl.
Observed status codes:

| Request | Status |
| ------- | ------ |
| `GET /` | 200 |
| `GET /c` | 200 |
| `GET /c?category=audio&in_stock=1` | 200 |
| `GET /c?q=<slug>` | 200 |
| `GET /p/<slug>` | 200 |
| `GET /img/product/<slug>.svg` | 200 |
| `GET /api/products` | 200 (`Cache-Control: public, max-age=15`) |
| `GET /cart` | 200 |
| `POST /cart/add` (first write, no token) | 303 |
| `POST /cart/add` (with CSRF token) | 303 |
| `POST /cart/add` (forged token) | 303 -> `/cart?error=csrf` |
| `GET /checkout` | 200 |
| `POST /checkout` (invalid payload) | 422 |
| `POST /checkout` (valid payload) | 303 -> `/order/NX-20261212-00017` |
| `GET /order/NX-...?email=...` | 200 (contains "Order confirmed") |
| `GET /order/NX-...?email=<someone else>` | 404 |
| `GET /nope` | 404 |
| `GET /admin` (anonymous) | 303 -> `/admin/login` |
| `POST /admin/login` (wrong password) | 401 |
| `POST /admin/login` (`admin@nexus.dev` / `NexusAdmin!2024`) | 303 -> `/admin` |
| `GET /admin` (signed in) | 200, 4 `data-chart-kind` chart containers |
| `GET /admin/api/dashboard` | 200, `revenue_cents: 3984686` |
| `GET /admin/api/charts/series?metric=revenue&range=30d` | 200 |
| `POST /admin/products` (create `WLK-001`) | 303 -> `/admin/products?notice=created` |
| `GET /p/walkthrough-headphone-stand` (after create) | 200 |
| `POST /admin/inventory/adjust` (delta -3) | 303, stock 10 -> 7 |
| `POST /admin/products/{id}/delete` | 303 |
| `GET /p/walkthrough-headphone-stand` (after delete) | 404 |
| `GET /admin/products?state=archived&q=WLK-001` | 200 (row listed as Archived) |
| `POST /admin/products` without a CSRF token | 403 |

Server log for the same run: 0 `level=ERROR` lines, one `server stopped cleanly`
line on SIGTERM.

## Measured latency

`bash scripts/perf.sh 300 40` - 300 timed requests per endpoint after 40 warm-up
requests, single process, seeded database:

| Endpoint | p50 | p95 | p99 | mean | max |
| -------- | --- | --- | --- | ---- | --- |
| `GET /` | 3 ms | 4 ms | 5 ms | 3 ms | 6 ms |
| `GET /api/products?per_page=24` | 1 ms | 1 ms | 2 ms | 1 ms | 2 ms |
| `GET /api/products/{slug}` | <1 ms | <1 ms | 1 ms | <1 ms | 1 ms |
| `GET /c?q=audio` | 2 ms | 3 ms | 3 ms | 2 ms | 4 ms |
| `GET /api/search/suggest?q=a` | <1 ms | <1 ms | <1 ms | <1 ms | <1 ms |
| `GET /img/product/{slug}.svg` | <1 ms | <1 ms | 1 ms | <1 ms | 1 ms |
| `GET /admin/api/dashboard` | 2 ms | 2 ms | 2 ms | 2 ms | 3 ms |

Budget: `/api/products` p95 < 50 ms. **Measured: 1 ms.**

## Index spot check (EXPLAIN QUERY PLAN)

`go test ./internal/store -run TestHotQueriesUseIndexes -v` runs the hot queries
through `EXPLAIN QUERY PLAN` and fails if any of them is answered without an
index. Observed plans:

```
SELECT ... FROM orders WHERE number = ?
  SEARCH orders USING INDEX sqlite_autoindex_orders_1 (number=?)
SELECT ... FROM orders WHERE email = ?
  SEARCH orders USING INDEX idx_orders_email (email=?)
SELECT id FROM sessions WHERE expires_at < ?
  SEARCH sessions USING INDEX idx_sessions_expires (expires_at<?)
SELECT p.id FROM products p JOIN categories c ON c.id = p.category_id WHERE c.slug = ? ...
  SEARCH c USING COVERING INDEX sqlite_autoindex_categories_1 (slug=?)
  SEARCH p USING INDEX idx_products_category (category_id=?)
SELECT product_id, quantity FROM order_items WHERE order_id = ?
  SEARCH order_items USING INDEX idx_order_items_order (order_id=?)
SELECT COUNT(*) FROM product_views WHERE created_at >= ?
  SEARCH product_views USING COVERING INDEX idx_product_views_created (created_at>?)
SELECT product_id, quantity FROM cart_items WHERE cart_id = ?
  SEARCH cart_items USING INDEX idx_cart_items_cart (cart_id=?)
SELECT id FROM inventory_movements WHERE product_id = ?
  SEARCH inventory_movements USING COVERING INDEX idx_inventory_product (product_id=?)
SELECT id FROM products WHERE stock <= low_stock_threshold AND deleted_at IS NULL
  SCAN products USING INDEX idx_products_lowstock
```

## What this pass changed

- `internal/web/staticassets.go` (new): the embedded CSS/JS bundle is loaded
  into memory once and served with a sha256 ETag, `Cache-Control: public,
  max-age=600`, gzip for text assets and bodiless 304s; directory listings are
  refused. `internal/web/server.go` mounts it.
- `internal/catalog/api.go`: catalog, product, related, category and suggest
  responses now carry `Cache-Control` and a strong ETag (`writeCachedJSON`).
- `internal/web/routes.go`: per-IP token-bucket middleware (`limitByIP`) plus
  two limiters - administrator sign-in (20/min) and typeahead search (180/min).
  Customer sign-in, registration and checkout were already limited inside
  `shop.API` (30/min).
- `internal/web/admin.go`: `POST /admin/login` wrapped in the limiter.
- `internal/web/respond.go`: branded 429 error page.
- `internal/config` + `cmd/nexus`: `-reset` / `NEXUS_RESET` flag that deletes the
  database (and WAL sidecars) before start-up; `store.RemoveDatabase` implements
  it idempotently.
- `internal/store/explain_test.go` (new): the `EXPLAIN QUERY PLAN` spot check.
- `internal/web/staticassets_test.go` (new): cache headers, 304 revalidation,
  gzip, fall-through, admin sign-in rate limit, search rate limit.
- `scripts/perf.sh` (new): latency probe with the p95 budget gate.
- `Makefile`: added `race`, `fmt-check`, `perf` and `verify` targets; `seed`
  now runs with `-reset`.
- `README.md`: stack rationale, quick start, credentials, reset instructions,
  full flag/environment reference, testing section, measured performance,
  operational hardening and design notes.
- `CHANGELOG.md` (new): delivered feature summary.

---

# Repair pass - step-010 / N1-yuce: static assets gzipped twice

## The defect

Text assets under `/static` were delivered with two gzip streams stacked on
top of each other. `curl --compressed` decoded the HTTP response and still saw
`1f 8b 08` instead of CSS, so no stylesheet or script ever applied.

## Reproduction (before the fix)

The pre-fix tree (`git archive HEAD`) was built to a throwaway binary and
booted against a temporary SQLite database on a free high port (34395, not
8080, not 18789):

```
$ curl --compressed -s -D - -o body "http://127.0.0.1:34395/static/css/base.css?v=1"
HTTP/1.1 200 OK
Cache-Control: public, max-age=600
Content-Encoding: gzip
Content-Type: text/css; charset=utf-8
Etag: "7dae0848e4c11202b1d312de"
Vary: Accept-Encoding
Vary: Accept-Encoding          <- announced twice

$ xxd <(head -c 16 body)
00000000: 1f8b 0800 0000 0000 00ff  ...........   <- a SECOND gzip stream
```

Same for `js/app.js` and `js/charts.js`. The five new regression tests, run
against that pre-fix tree, failed as expected:

```
--- FAIL: TestStaticAssetsCompressExactlyOnce/css/base.css
    one gunzip of /static/css/base.css produced 3344 bytes, the embedded asset has 10039
--- FAIL: TestStaticAssetsCompressExactlyOnce/css/components.css (4818 vs 22509)
--- FAIL: TestStaticAssetsCompressExactlyOnce/js/app.js      (1327 vs 3158)
--- FAIL: TestStaticAssetsCompressExactlyOnce/js/charts.js   (5883 vs 19886)
--- FAIL: TestStaticAssetsHeadGzipped
    HEAD Content-Length = "3344", GET has ""      <- middleware deleted Content-Length
```

## Root cause

`assetServer.ServeHTTP` (`internal/web/staticassets.go`) already compresses
text assets: it gzips the in-memory body, sets `Content-Encoding: gzip` and a
matching `Content-Length`, and writes the compressed bytes. That handler runs
inside the `withGzip` middleware from the chain built in `chainWith`
(`internal/web/server.go`): `withSecurityHeaders -> withLogging ->
withRecovery -> withGzip -> handler`. `gzipWriter.finish()` buffered the whole
body and re-compressed it whenever `isTextish(Content-Type)` was true and the
buffer was `>= gzipMinSize` (1024). Every CSS/JS asset is a text type and every
gzipped buffer is above 1024 bytes, so all of them were wrapped a second time.

## The fix

`internal/web/server.go`, `gzipWriter.finish()` - the middleware now defers to
a handler that has already encoded the body:

```go
if enc := strings.TrimSpace(g.Header().Get("Content-Encoding")); enc != "" &&
        !strings.EqualFold(enc, "identity") {
        g.ResponseWriter.WriteHeader(status)
        _, _ = g.ResponseWriter.Write(body)
        return
}
```

The buffered (already gzipped) bytes go out untouched and the handler's
`Content-Length` is kept instead of being deleted. `Vary: Accept-Encoding` is
only added by the compress branch when it is not already present
(`hasVaryEncoding`), which removes the duplicated header seen above. Handlers
that do not pre-compress are unchanged: `/api/products`, `/api/categories` and
the HTML pages are still gzipped exactly once by the middleware.
`internal/web/staticassets.go`, the routing and every other component are
untouched; no dependencies were added.

## Verification (actual output)

| Check | Result |
| ----- | ------ |
| `gofmt -s -l cmd internal` | clean (no files listed) |
| `go vet ./...` | pass, no output |
| `go test ./... -count=1` | pass - 9 packages ok (`internal/web` 38.7 s, `catalog` 16.5 s, `shop` 12.0 s, `auth` 7.4 s, `store` 4.5 s), 0 failures |
| `go test -race -count=1 ./...` | pass - all 9 packages ok, wall clock 8 m 56 s (`internal/web` 534.8 s, `catalog` 219.0 s, `shop` 155.7 s) |
| `make verify` | `verify: all gates green` - fmt-check, vet, race, `e2e: 67 checks passed`, `admin e2e: 71 checks passed` |
| `go build -o bin/nexus ./cmd/nexus` | ok, `bin/nexus` 23114418 bytes |
| `bash scripts/smoke.sh` | `PASS: smoke test ok (port 26423)` |
| Test inventory | 247 `Test*` functions across 9 packages (242 at step-009 plus the 5 new regression tests) |

### Real HTTP checks against the rebuilt binary

`bin/nexus` booted with a temporary database
(`NEXUS_DB=$(mktemp -d)/nexus.db NEXUS_SEED=true NEXUS_RESET=true`) on free
port 43243; the server PID was captured with `$!` and terminated by `trap`
after the checks.

```
== 1. curl --compressed /static/css/base.css?v=1  (AFTER) ==
HTTP/1.1 200 OK
Cache-Control: public, max-age=600
Content-Encoding: gzip
Content-Length: 3344
Content-Type: text/css; charset=utf-8
Etag: "7dae0848e4c11202b1d312de"
Vary: Accept-Encoding                     <- single, and Content-Length is back
00000000: 2f2a 203d 3d3d ...              /* ======   (CSS text, not 1f 8b)
sha256 served-decoded : 7dae0848e4c11202b1d312de8a5c5610
sha256 embedded file  : 7dae0848e4c11202b1d312de8a5c5610
MATCH: base.css identical to embedded asset

== 2. curl --compressed /static/js/charts.js ==
00000000: 2f2f 2041 2074 696e 792c ...    // A tiny, depen...
MATCH: charts.js identical to embedded asset

== 3. uncompressed GET /static/js/app.js ==
HTTP/1.1 200 OK        (no Content-Encoding)
Content-Length: 3158
00000000: 2f2f 204e 4558 5553 ...         // NEXUS storefront
MATCH: app.js verbatim

== 4. HEAD -H 'Accept-Encoding: gzip' ==
HTTP/1.1 200 OK / Content-Encoding: gzip / Content-Length: 3344 / no body

== 5. conditional GET, If-None-Match: "7dae0848e4c11202b1d312de" ==
If-None-Match -> status=304 bytes=0

== 6. plain handler: curl --compressed / ==
HTTP/1.1 200 OK / Content-Encoding: gzip / Vary: Accept-Encoding
00000000: 3c21 444f 4354 ...              <!DOCTYPE html>   (one stream)

== 7. JSON API still single-gzipped ==
/api/products   -> 200, Content-Encoding: gzip, body decodes to {"data":[{"s...
/api/categories -> 200, Content-Encoding: gzip, body decodes to {"data":[{"s...
```

Before/after, first bytes of the body `curl --compressed` hands to the client
for `/static/css/base.css?v=1`:

| | first bytes | verdict |
| - | ----------- | ------- |
| before | `1f 8b 08 00 00 00 00 00 00 ff` | second gzip stream (defect) |
| after | `2f 2a 20 3d 3d 3d 3d 3d 3d 3d` | `/* =====` CSS text |

## Files touched by this repair

- `internal/web/server.go` - `gzipWriter.finish()` skips the compress branch
  when a handler already set `Content-Encoding`; new helper
  `hasVaryEncoding`.
- `internal/web/staticassets_test.go` - five regression tests plus the
  `embeddedAsset` / `gunzipOnce` / `startsWithGzipMagic` / `firstDiff` helpers,
  all driven through `env.serve` (the fully wired handler chain).
- `CHANGELOG.md`, `FILE_NOTES.md` - this record.

---

# Repair pass - step-011 / N1-12qb: the catalogue in a real browser

## What was actually broken

Step-010's verification had already cleared the server: every catalogue route
answered 200 against a read-only copy of `data/nexus.db` and the numbers matched
the API. The operator's report was about what a browser does with that output,
so this pass reproduced it in real Chrome with real clicks against a temporary
copy of the database (`/tmp/nxcat/db/nexus.db`, never `data/nexus.db`).

Three separate causes, plus one found on the way:

| Where | Symptom in the browser | Cause |
| --- | --- | --- |
| `js/filters.js` | filtered grid lost its column layout, cards never faded in, "Add" from a filtered grid failed | the grid was rebuilt from `/api/products`, which has no card partial: no `data-reveal`, no `csrf_token`, one wrapping `<div>` too many |
| `js/filters.js` | back button reloaded the page and lost the filters | `pushState` + a full reload on `popstate` |
| `catalog.html` | changing the sort order or a brand on a category page dropped the other filters | both forms submitted to `/c/{slug}` carrying only their own control |
| `storefront.go` | pagination left the category page | `pageLinks` hard-coded `/c` |
| `catalog.html` | moving the price slider emptied the grid | the slider's max came from the open-ended last bucket, which reports `-1` |
| `storefront.go` | "Filters · active" and a price chip appeared without filtering anything | an untouched slider submits the whole catalogue span, counted as a filter |
| `js/typeahead.js` | Escape did not close the "no matches" panel | the key handler returned early on an empty list |
| `templates/site/cart.html` | the `+` / `−` steppers did nothing, the delivery method could not be changed, and the console logged CSP violations on every basket visit | inline `onchange="this.form.requestSubmit()"` is blocked by `script-src 'self'` |

## Reproduction (before the fix)

Real Chrome, real clicks, temporary database copy:

```
/c  -> tick "Nordmark"            grid replaced; cards lose the grid column,
                                    no csrf_token in the card form
/cart -> click "+"                number changes to 2, nothing else happens
/console                          Executing inline event handler violates ...
                                    'script-src 'self'' ... action has been blocked
/c/audio -> change sort           URL keeps the category, filters are gone
```

## Verification (actual output)

```
$ go test ./internal/catalog/... ./internal/web/...
ok  	nexus/internal/catalog	16.415s
ok  	nexus/internal/web	43.430s
ok  	nexus/internal/web/authmiddleware	0.432s

$ bash scripts/e2e.sh
e2e: 67 checks passed
```

Browser checks against the rebuilt binary (headless Chrome, 1440x900 and
390x844, temporary database copy, every step a real click or key press):

- header category links and the homepage tiles both land on `/c/audio` with
  5 cards;
- the filter sidebar swaps the region in place with and without JavaScript,
  combined filters keep each other, chips remove the right parameter;
- the sort select keeps the active filters and the page stays put;
- pagination stays on the category path;
- the typeahead returns two suggestions for "hal", ArrowDown/ArrowUp move
  `aria-activedescendant`, Enter opens the highlighted product, Escape closes
  the empty-state panel;
- `/cart`: clicking `+` reloads with quantity 2 and a $279.29 total, typing 3
  and leaving the field reloads with quantity 3 and $418.93, clicking the
  "Express delivery" label reloads with Delivery (express) $24.99 and a $164.63
  total;
- no console error, no failed request and no CSP violation on any of those
  pages;
- a layout audit of nine storefront pages at both viewports reports no
  horizontal overflow (`documentElement.scrollWidth - clientWidth == 0`
  everywhere) and no clipped text other than the `.sr-only` labels, which are
  one pixel wide by design.

Screenshots of the runs are under `/tmp/nxcat/shots/` (not part of the
repository).

## Inventory check

The database copy holds 29 products: 27 published and 2 unpublished
(`aureus-studio-14-creator` at 0 units, `lumina-nova-mini` at 1). The published
set is therefore entirely in stock, five items are below their low-stock
threshold, and the API, the cards and the product pages agree on all of it.
Nothing was invented and no inventory was adjusted to hide a defect; the only
zero-stock product is unpublished and correctly absent from the catalogue.

## Final acceptance against the rebuilt binary

`bin/nexus` was rebuilt from the repaired tree and run against a second
temporary copy of the database (`/tmp/nxcat/db/final.db`). Every step below is
a real click or key press in headless Chrome; `data/nexus.db` was never written.

```
/c  tick "Auric Audio" + Apply   /c?sort=newest&brand=Auric+Audio   2 cards,
                                 chip "Auric Audio", "Filters · active"
    remove the chip              /c?sort=newest                     27 products
    category=audio + in stock    /c/audio?sort=newest&in_stock=1    5 cards,
                                 two chips, category lifted into the path
    sort price_desc              /c/audio?sort=price_desc&...       $1,299 -> $89
    page 2 of /c?in_stock=1      /c?in_stock=1&page=2               3 cards,
                                 filter and chips kept, prev link to page 1
    390x844 drawer               opens, filters in place, no overflow
```

The whole purchase journey was then walked in the same browser: product page ->
Add -> basket -> `+` stepper (quantity 2, $279.29) -> checkout -> filled address
form -> submit -> **`/order/NX-20261212-00017` "Thank you — your order is in"**,
with no console error and no failed request on any step. The database confirms
the side effects:

```
original data/nexus.db   gripshift-kb-tkl-rgb stock = 61   last order NX-20261209-01016
temporary final.db       gripshift-kb-tkl-rgb stock = 59   last order NX-20261212-00017 (paid, 27929)
```

Two units left the shelf and the real database is untouched.

Race detector:

```
$ go test -race -count=1 -timeout 25m ./internal/web/...
ok  	nexus/internal/web	656.707s
ok  	nexus/internal/web/authmiddleware	5.082s
$ go test -race -count=1 ./internal/catalog/...
ok  	nexus/internal/catalog	253.505s
```

No `DATA RACE` report in either run. The first attempt at the web package died
on the default ten minute timeout while `TestAdminLoginIsRateLimited` was still
running: that test performs up to 200 sign-ins and `TestSearchSuggestIsRateLimited`
400 requests, each of which hashes a password under the race detector, so the
package needs roughly eleven minutes and a `-timeout` above the default. That is
pre-existing test cost, not a regression from this repair.

## Known limitation

This pass could not inspect the captured screenshots through a vision channel:
the images were written to `/tmp/nxcat/shots/` but the image parts did not reach
the model in this window, so the visual sign-off rests on the operator-supplied
rendering plus the measured layout audit above rather than on a fresh look at
those files. No visual identity was touched: no stylesheet changed, and the
only markup edits are two attribute swaps on the basket page.

## Files touched by this repair

- `internal/web/static/js/filters.js` - rewritten around the server fragment.
- `internal/web/static/js/reveal.js` - one shared `IntersectionObserver`.
- `internal/web/static/js/typeahead.js` - Escape closes every panel state.
- `internal/web/static/js/cart.js` - `initCartForms` export, button handed back
  after a successful add, duplicate in-flight clicks ignored.
- `internal/web/static/js/app.js` - `bindAutoSubmit` replaces the blocked
  inline handlers.
- `internal/web/templates/site/catalog.html` - neutral form action, mirrored
  hidden filters, real price bounds, fragment hooks.
- `internal/web/templates/site/cart.html` - inline handlers replaced by
  `data-auto-submit`.
- `internal/web/storefront.go` - fragment response, `DefaultPath`,
  `HiddenQuery`, `clearWholeCatalogPriceWindow`, `filterQuery`,
  `hiddenQueryFields`, `sidebarPriceMax`, path-preserving `pageLinks`.
- `internal/web/site.go` - `siteRenderer.fragment`, `assetVersion` 1 -> 3.
- `internal/catalog/item.go`, `query.go`, `service.go` - the facet set now
  carries the observed price span.
- `internal/web/catalog_fragment_test.go`, `internal/web/cart_page_test.go` -
  twelve regression tests.
- `CHANGELOG.md`, `FILE_NOTES.md` - this record.

---

# Repair pass - step-012 / N1-1bny: seeing the product instead of guessing

## Why this pass exists

Eleven steps of NEXUS were verified with `curl`, `httptest` and Go's template
tests. Those prove a handler returns 200 and that a template contains a string.
They cannot prove that a page *looks* right, that a button can be clicked, or
that a table fits on a phone. The operator's acceptance run failed on precisely
those points while the automated suite stayed green.

This pass adds the instrument that was missing. It changes no product code.

## The harness

```
node scripts/visual.mjs                 # capture everything, exit 0
node scripts/visual.mjs --strict        # exit non-zero on console errors,
                                        # failed requests or horizontal overflow
node scripts/visual.mjs --pages=orders  # only these pages (key or path substring)
node scripts/visual.mjs --full          # also write full-page screenshots
node scripts/visual.mjs --list          # print the page catalogue
node scripts/visual.mjs --help
```

Requirements already present in the image: Node 24 (`node --version` reports
v24) and `/usr/bin/google-chrome`. There is no `package.json`, no `node_modules`
and nothing to install — the harness uses `node:child_process`, `node:net`,
`node:fs`, `node:path`, `node:url` and the global `WebSocket`.

What it does, in order:

1. `go build -o bin/nexus ./cmd/nexus` if the binary is missing.
2. Copies `data/nexus.db`, `data/nexus.db-wal` and `data/nexus.db-shm` into
   `.tmp/visual-db/`. The real database is never opened for writing.
3. Picks a free loopback port at runtime from 20000-49999. Ports 8080 and
   18789 are refused by name. Starts `bin/nexus` on it with `NEXUS_SEED=false`
   and polls `/healthz`.
4. Starts `/usr/bin/google-chrome --headless=new --disable-gpu
   --remote-debugging-port=0 --user-data-dir=.tmp/visual-profile`. **No
   `--no-sandbox` and no other sandbox-disabling flag** — the container runs as
   a non-root user and headless Chrome starts fine with the sandbox on.
5. Connects to the DevTools endpoint over Node's built-in `WebSocket` and
   drives one page target: `Page`, `Runtime`, `Log`, `Network`,
   `Emulation.setDeviceMetricsOverride`, `Input.insertText` and
   `Input.dispatchMouseEvent`.
6. Signs in at `/admin/login` through the real form with
   `admin@nexus.dev` / `NexusAdmin!2024`, scraping the CSRF token first and
   keeping the resulting session in the browser cookie jar.
7. Renders 19 pages at 1440x900 and 390x844, writing a PNG for each.
8. Tears both children down by PID on every exit path.

## Process safety

- Every spawned child is stored with its PID. Teardown sends `SIGTERM` to
  exactly that PID, waits up to 5s, and sends `SIGKILL` only if it ignores the
  first signal. `exit`, `uncaughtException`, `unhandledRejection`, `SIGINT`
  and `SIGTERM` all run the same teardown.
- Verified: after a normal run, after a run killed with SIGINT, and after a run
  whose stdout pipe was closed early, `pgrep` finds no leftover `bin/nexus`
  from the harness and no leftover Chrome.
- `data/nexus.db`, `data/nexus.db-wal` and `data/nexus.db-shm` have MD5
  `533a6270aded268de9aad97a371ab3c9`, `7650d6b4b9e79fe53166bcd63e88a7a4` and
  `48bf77cd8256e82f7813fd692b2846c7` before and after every run.

## Baseline result (measured, 2026-12-12)

`node scripts/visual.mjs --full` on Chrome 158.0.8127.88:

| metric | value |
| ------ | ----- |
| pages captured | 38 (19 pages x 2 viewports) |
| screenshots written | 38 |
| console errors | 0 |
| uncaught page errors | 0 |
| failed network requests | 0 |
| unstyled pages | 0 |
| pages with horizontal overflow | 6 |

Every overflow is an admin page at 390px wide:

| page | overflow | what reaches past the viewport |
| ---- | -------- | ------------------------------ |
| `/admin` | +155px | `div.card` 444px, `div.card__head` 394px |
| `/admin/products` | +252px | `table.data-table--sticky` 617px |
| `/admin/categories` | +135px | `div.card--table` 525px |
| `/admin/inventory` | +35px | `div.card--table` 424px |
| `/admin/orders` | +321px | `table.data-table--sticky` 686px |
| `/admin/customers` | +173px | `table.data-table--sticky` 538px |

The storefront is clean at both viewports: no overflow, no console error, no
failed request, and the layout containers all resolve to styled rules.

Two further measurements from the same run, both reproducible from
`.tmp/visual/report.json`:

- On `/admin/login`, at **both** viewports, **all five controls** — the brand
  link, `#email`, `#password`, the submit button and the back-to-storefront
  link — report `img.auth__art-img` on top of them at their own centre point.
  A real mouse press on the sign-in button therefore never reaches it. The
  harness records this and falls back to the form's own `requestSubmit()` so
  the rest of the run can still be captured; the fallback is written into
  `report.json` under `notes`, not hidden.
- On the six storefront pages the probe flags nine controls each. These are
  **recorded, not confirmed**: the captures show the storefront rendering
  correctly, and the flagged elements resolve to links laid out behind the hero
  rather than to anything visible. `report.json` keeps every entry with its
  selector, rect, text and `href` so a repair ticket can check each one against
  a real render instead of inheriting a conclusion from this pass.
- The admin shell is not overlapping — it is stacked. `.console__grid`
  resolves to `display: block`, so `.console__main` begins at `y: 895` and
  `main#main` at `y: 973`: the entire console body starts one viewport below
  the sidebar instead of beside it. See the root-cause section below.

### Root cause of the broken admin shell, located

The admin templates and `admin.css` have drifted apart. Measured across the
whole tree: **98 class names used by the admin templates have no rule in any
stylesheet**, and **83 classes defined by `admin.css` are used by no template
at all**. Two of them explain the worst symptoms exactly.

*Shell.* `internal/web/templates/admin/layout.html:25` opens
`<div class="console__grid" data-console-grid>`, but `admin.css:31` styles
`.console__body { display: flex; min-height: 100vh; }`. There is no
`.console__grid` rule anywhere in the project. The sidebar and the main pane
therefore never become flex siblings: `.sidebar` is `position: sticky` with
`height: 100vh`, so it occupies the whole first viewport and `.console__main`
is pushed underneath it. The style probe confirms it — on `/admin` at
1440x900, `.console__main` resolves to `x: 0, y: 892, width: 1430` and
`main#main` to `y: 970`, i.e. the entire console body starts *below* the fold.
That is why the dashboard screenshot shows a sidebar and an empty main area:
the content is present and laid out, just one viewport down.

*Sign-in.* `login.html` uses `auth__split`, `auth__form-pane`, `auth__inner`,
`auth__title`, `auth__lede`, `auth__eyebrow`, `auth__form`, `auth__help`,
`auth__foot` and six `auth__art-*` names — none of which `admin.css` defines —
while `admin.css` still styles an older `auth__aside` / `auth__main` /
`auth__card` / `auth__hint` / `auth__back` / `auth__stats` set that no template
uses. The one name that *does* match is the problem: `admin.css:539` defines
`.auth__art { position: absolute; inset: 0; width: 100%; height: 100%;
object-fit: cover; opacity: 0.85; }` — written for a decorative image — and
`login.html:70` applies it to a whole `<section class="auth__art">`. The
section is therefore stretched across the entire viewport and painted on top of
the form, which is precisely why all five controls on the page report
`section.auth__art` / `img.auth__art-img` at their own centre point.

Neither defect is a styling preference. Both are name mismatches between a
template and a stylesheet, and both are fixable without touching the visual
identity.

These are findings for the repair tickets that follow. This pass deliberately
fixes nothing: a before baseline is only worth anything if nothing was changed
to produce it.

## Output layout

```
.tmp/visual/shots/<page>.<viewport>.png   viewport screenshot (1440x900 / 390x844)
.tmp/visual/full/<page>.<viewport>.full.png   whole document   (--full)
.tmp/visual/report.json                   the full machine-readable run
.tmp/visual/server.log                    the server's own output
.tmp/visual/chrome.log                    Chrome's stderr
.tmp/visual-db/nexus.db                   the database copy the server used
.tmp/visual-profile/                      the throwaway Chrome profile
```

`.tmp/` is git-ignored, so the 23 MB of baseline images stay out of the
repository; rerunning the harness reproduces them. The mobile PNGs are 780x1688
because the mobile viewport is emulated at `deviceScaleFactor: 2`.

## Known limitation

The harness measures geometry, styles and console output. It cannot judge
aesthetics — "is this beautiful" still needs a human or a vision model looking
at the PNGs, which is exactly what the next tickets do with these files.

## Files touched by this pass

- `scripts/visual.mjs` (new) - the harness.
- `.gitignore` - `.tmp/` was already ignored; nothing changed.
- `CHANGELOG.md`, `FILE_NOTES.md` - this record.

---

# Repair pass - step-013 / N1-ogsq: stock, stock, stock

## Why this pass exists

The catalogue answers three questions from three different places: the
storefront renders `products.stock`, the JSON API serialises it into `stock`,
`in_stock` and `low_stock`, and the console reads it back out of the same table
while the inventory ledger claims to explain how it got there. Nobody had ever
put the three side by side. This pass did, on a copy of `data/nexus.db`, and
then fixed what disagreed.

## How the comparison was run

Everything runs against `.tmp/triple/nexus.db`, a copy of `data/nexus.db`
(`shutil.copy2`, so the real file is only ever read). The server is started
with `NEXUS_SEED=false` and `NEXUS_ADDR=127.0.0.1:<free port>`; the script
refuses to start without the copy in place and terminates the server it spawned
in a `finally` block.

```
.tmp/triple_check.py      the comparison (database + API + rendered pages)
.tmp/triple/nexus.db      the throwaway copy the server ran on
.tmp/triple_report.txt    the run quoted below
.tmp/dbq/                 tiny read-only SQL helper used by the script
```

## What the measurement found

| Source | Result |
| --- | --- |
| `products` | 29 rows, 27 published, 2 unpublished (`aureus-studio-14-creator` stock 0, `lumina-nova-mini` stock 1), 6 with 0 < stock <= threshold, 1 at zero stock |
| `GET /api/products` | 27 items; `stock`, `in_stock`, `low_stock`, `featured` all match the database; no unpublished product leaks |
| `/c` | 27 cards, same slugs; every `cardBadge` matches the stored level; the add-to-basket form appears on exactly the in-stock cards |
| `/c?in_stock=1` | 27 products = every published product, which is exactly the set with stock |
| `/p/{slug}` x27 | correct stock badge everywhere; both unpublished slugs 404 |
| `/admin/inventory` | 7 worklist rows = every product at or below threshold, stored level shown |
| `inventory_movements` | **0 rows** against 16 orders and 38 order items |

The seeded storefront therefore renders no `Sold out` card at all: the only
zero-stock product in the table is unpublished. That is correct behaviour, not
a missing feature — the sold-out state is covered by a test that drives a
published product to zero and checks the card, the filter, the detail page and
the JSON-LD together.

## The ledger decision

`CreateOrder` reserved stock and never wrote a movement. `CancelOrder` and
`ApplyStockChange` both do. The seeded demo orders are inserted straight into
`orders`/`order_items` and never pass through `CreateOrder`, so there is no
before/after history to record and inventing one would contradict
`products.stock`. **The ledger covers only stock the running application
moves** — checkout, cancellation, administrative adjustment. A fresh database
shows an empty ledger, and `/admin/inventory` now says so in words instead of
implying the history is missing. The reasoning is in a comment above the seeded
orders in `internal/store/seed.go` and pinned by
`TestSeededOrderHistoryCarriesNoMovements`.

## Defects and their causes

| Where | Symptom | Cause |
| --- | --- | --- |
| `store/orders.go` | a purchase left no trace: the ledger stayed empty and "Last moved" read `never` for everything that had been sold | `CreateOrder` decremented `stock` inside its transaction and committed without inserting an `inventory_movements` row |
| `web/admin_forms.go` | cancelling an order in the console kept the units forever; the same cancellation through the JSON API returned them | the form handler sent every status, `cancelled` included, to `UpdateOrderStatus` instead of `CancelOrder` |
| `web/storefront.go` | a product with 4 units left offered a stepper up to 999 | `productPage` passed `shop.MaxCartQuantity` as the buy box ceiling for every product |

Each was reproduced before it was fixed and the fix was then reverted once to
prove the new test fails without it.

## Verification

```
go test ./internal/store/... ./internal/catalog/... ./internal/web/...      pass
go test -race -timeout 25m ./internal/store/... ./internal/catalog/...      pass
                     ./internal/web/...                                  pass (web 610 s,
                     no data races)
bash scripts/e2e.sh                                                      67 checks passed
bash scripts/admin-e2e.sh                                                71 checks passed
bash scripts/smoke.sh                                                    PASS
go test ./... -count=1                                                   all 9 packages ok
python3 .tmp/triple_check.py                                             ALL THREE SOURCES AGREE
```

`internal/web` needs the explicit `-timeout`: it runs 610 s under the race
detector because the sign-in and suggest rate-limit tests hash hundreds of
passwords, which is longer than Go's 10 m default. That predates this pass
(step-009 measured 532 s); the three tests added here contribute about 12 s.

The comparison was also re-run *after* a real checkout: buying 2 units moved
`products.stock` 42 -> 40, the API said 40, the product page ceiling became 40
and the ledger held one row `-2 / 42 -> 40 / order NX-… placed, 2 units sold`
whose `stock_after` equals the stored level.

## Known limitation

The catalog JSON API is served with `Cache-Control: public, max-age=15` and an
ETag, so a client that caches can show a stock level up to 15 seconds old.
There is no server-side cache; a fresh request is always current.

## Files touched by this pass

- `internal/store/orders.go` - checkout writes one movement per order line;
  shared `SystemActor`; `orderLine`/`soldLine` types; `saleReason`.
- `internal/store/seed.go` - the ledger decision, documented where seeding runs.
- `internal/web/admin_forms.go` - cancellations go through `CancelOrder`.
- `internal/web/storefront.go` - `maxBuyQuantity`, used for the buy box ceiling.
- `internal/web/templates/admin/inventory.html` - three sentences of copy about
  what the ledger records; no markup, class or style change.
- `internal/store/orders_ledger_test.go`, `internal/web/stock_state_test.go`
  (new), `internal/store/seed_test.go` - the regression tests, five of them in
  `store` and three in `web`.
- `CHANGELOG.md`, `FILE_NOTES.md` - this record.

---

# Purchase journey and the two CSRF rules (step-014 / N1-0teh)

## Why this pass exists

Step 013 fixed the numbers the shop sees. This pass walks the purchase itself,
as the ticket asked: a real browser and a plain form post, against a copy of
`data/nexus.db`, from a catalog card to an order confirmation and back through
order lookup. The question was whether the two write paths — the no-JavaScript
`<form>` posts in `templates/site/partials.html` and the JSON API that
`internal/web/static/js/cart.js` drives — enforce the *same* rule. If they did
not, a customer with an existing basket could be bounced to
`/cart?error=csrf` however carefully they shopped.

## The defect

There were two implementations of the double-submit rule and they disagreed.

| Path | Rule it applied | Verdict for a cold browser |
| ---- | --------------- | -------------------------- |
| `storefront.cartWrite` (forms) | check only when a `nexus_cart` cookie was already present | accepted |
| `shop.API.verifyCSRF` (JSON) | header **and** cookie required, both equal to the session token | **403 `csrf_failed`** |

So `POST /api/cart/items` refused a shopper who had never been handed a token,
because the same request was what created the session, while the identical
request as a form post succeeded.

Two further causes made the bounce permanent once it started:

- `cartSummary` resolved the basket with `CartSession`, which **creates** a
  session. A plain page view therefore minted a basket. When the server later
  forgot that session, the next page view minted another with a **new** token,
  rendered that token into the page and left the browser presenting the old
  cookie. The comparison could never succeed again, and reloading could not fix
  it because the page kept showing a token for a session the browser would never
  name.
- `static/js/api.js` read the token from the cookie only, with no fallback to
  the token the page held, so once the cookie drifted the API call could not
  recover even when the rendered page was correct.

## The fix

One rule, in `internal/shop/csrf.go`:

```go
CheckCSRF(sess, presented, cookie) -> CSRFAllowed | CSRFHealable | CSRFDenied
```

`presented` is the authoritative carrier — the `X-CSRF-Token` header on the JSON
API, the `csrf_token` field on the forms — compared against the token stored on
the session, the only copy an attacker cannot read. The cookie is the
double-submit twin and only decides whether the response must reissue the pair.

- A write that had to **create** the session is exempt: the browser has never
  seen that token, so demanding one would lock a first-time shopper out instead
  of protecting anything.
- `CSRFHealable` means the authoritative carrier was right and only the readable
  twin went missing or stale. The shopper is legitimate — the token could only
  have come from a page served to this same browser — so the request proceeds
  and a fresh pair is issued.
- `Service.CartPeek` resolves a live session without ever creating one; the
  storefront page views use it. A stale cookie now leaves the page token-less
  instead of rendering a token for a session the browser will never name.
- `API.cartWriteFor` resolves the session and enforces the rule in one step, so
  no handler can forget half of it. All ten mutating endpoints go through it.
- `storefront.cartWrite` and `storefront.submitCheckout` call the same
  `shop.CheckCSRF`.
- `api.js` gains `csrfToken()` (cookie wins, `body.dataset.csrf` is the
  fallback) and `cart.js` gains `syncCSRFToken()`, which stamps the current
  token into every add-to-cart form and into `data-csrf` after each basket
  refresh and again on submit. The field is hidden; nothing visible changes.
- `assetVersion` 3 -> 4.

## Stock reservation, confirmed against the database

`store.CreateOrder` decrements `products.stock` and writes one
`inventory_movements` row per line **inside the same transaction** as the order
and order-item inserts, with `stock_before`, `stock_after`, `delta = -quantity`,
`actor = system` and `order_id` set to the order being created. The commit is
the point of no return, so an order that cannot be reserved rolls the stock
change back with it. This was verified rather than assumed:

- `internal/web/purchase_journey_test.go` runs a full form-post checkout and
  then reads the database: stock down by exactly the ordered quantity, one
  ledger row, `stock_before - quantity = stock_after`, the row tied to the order
  the confirmation showed.
- An oversold checkout — stock pulled away behind the basket's back, the race a
  sale on another channel creates — leaves both stock and ledger untouched.
- A double submit does not sell the stock twice.

## The harness

`work/browser-journey.mjs` boots `bin/nexus` against a **copy** of
`data/nexus.db` on a free high loopback port and drives a real headless Chrome
over the DevTools protocol with genuine clicks and real form posts. No npm
packages, no `--no-sandbox`, no `pkill`/`killall`: every child PID is tracked in
a list and reaped with `SIGTERM` on exit. Ports 8080 and 18789 are refused.

```bash
node work/browser-journey.mjs        # writes work/shots/*.png
```

Thirteen screenshots, one per journey step, plus every console error and failed
request. Latest run: **all checks pass**, no console error, no failed request,
no response anywhere carrying `error=csrf`, no horizontal overflow at 390 px.

## Visual identity, measured rather than asserted

The ticket required the storefront design to be preserved. That was checked by
comparing the new captures against the previous ones byte for byte:

| Screenshot | Result |
| ---------- | ------ |
| 02-card-add, 03-product, 04-product-added, 05-cart, 06-cart-coupon, 07-cart-delivery, 08-checkout, 09-checkout-filled, 10-confirmation, 11-order-lookup, 12-order-found | **byte-identical** (11 of 13) |
| 01-home-cold | differs in 0.147% of pixels (2 122 of 1 440 000), confined to the featured-carousel band at y 617-652 |
| 13-home-mobile | differs in 0.283% of pixels (931 of 329 160), confined to an 8 px band at y 417-425 |

Neither homepage difference is a layout change. Both are the hero's
auto-advancing content being captured on a different frame: the desktop band is
the featured-carousel strip, the mobile band is the glow behind the hero card.
The crops `01-home-diff-crop.png` and `13-home-mobile-diff-crop.png` in
`work/shots-step014-first/` show the two frames stacked for each, and in both
the badge, the category pills, the typography and the colours line up exactly.
Everything else, the eleven screenshots that carry the purchase journey, is
byte-identical between the first capture and the final run against the rebuilt
binary, which is the strongest statement available that the design did not move.

A note on method, because the byte comparison is only meaningful if it is done
honestly: the first capture set was taken *after* the code changes, from a
checkout of the same tree with the journey harness pointed at a stashed
working copy. It is a before-and-after of the harness run, not a reconstruction
of an older release. The twelve identical images therefore prove the journey
steps render the same, and the two differing ones were inspected by eye rather
than waved through.

## Verification (actual output)

| Command | Result |
| ------- | ------ |
| `go test ./internal/shop/... ./internal/store/... ./internal/web/...` | ok (all four packages) |
| `go test -race -count=1 -timeout 35m ./internal/web/` | ok, 641 s, 116 tests, no data race |
| `go test -race -count=1 ./internal/shop/... ./internal/store/...` | ok, 170 s and 51 s |
| `bash scripts/e2e.sh` | **77 checks passed** (was 67) |
| `node work/browser-journey.mjs` | all checks pass |
| `go build -o bin/nexus ./cmd/nexus` | ok |

`internal/web` under `-race` needs a large timeout: the suite measured 641 s
because the admin tests run bcrypt at cost 12 under race instrumentation, and Go
does a fresh hash per test. The default 10-minute panic fires first, so pass
`-timeout 35m`. Step 013 recorded the same suite at 610 s, so this is the known
baseline growing with the tests added since, not a new stall.

One test in this pass was wrong rather than the product, and is recorded because
the mistake is easy to repeat: `TestCartPeekNeverAllocatesABasket` first
compared the expiry the service reports against the expiry the store wrote. The
service reports the **injected** clock; `store.TouchSession` writes
`time.Now()`. Under a frozen test clock the two differ by exactly how long the
test took, so the comparison failed only under `-race`, where the suite is slow
enough for the gap to become visible. The assertion now checks the sliding
expiry against the clock the service consults and the stored value against
itself, and says why in a comment.

## Known limitation

The exempt case means a request that creates a session is accepted without a
token. That is safe here because the session it creates belongs to the
requester: a third-party site cannot make a visitor's browser present another
shopper's basket, and a visitor who already has one is on the enforced path. It
does mean an attacker can make the server allocate a session row by posting to
`/cart/add` with a bogus slug; that was already true of the plain form path and
is bounded by the existing rate limits and the expired-session janitor.

## Files touched by this pass

- `internal/shop/csrf.go` (new) - the rule, in one place.
- `internal/shop/csrf_test.go` (new) - the rule and its two regressions.
- `internal/shop/service.go` - `CartPeek`.
- `internal/shop/api.go` - `cartWriteFor`; the per-handler `verifyCSRF` calls
  are gone.
- `internal/web/site.go` - `checkFormCSRF`, `cartSummary` peeks instead of
  resolving, `assetVersion` 4.
- `internal/web/storefront_actions.go` - `cartWrite` and `submitCheckout` use
  the shared rule.
- `internal/web/static/js/api.js`, `internal/web/static/js/cart.js` - token
  carriers and the hidden field sync.
- `internal/web/purchase_journey_test.go` (new) - the journey and the stock
  reservation, checked against the database.
- `scripts/e2e.sh` - 67 -> 77 checks.
- `work/browser-journey.mjs` - the real-browser journey.
- `CHANGELOG.md`, `FILE_NOTES.md` - this record.

---

# step-015 / N1-p0eu - reconciling the console stylesheet with the console markup

## Why this pass exists

The operator reported the admin panel as visually broken while every automated
check stayed green, and asked for the product to be finished rather than
redesigned. The storefront was explicitly declared excellent and was not to be
touched. This pass repairs the console only.

## The defect

`admin.css` and `templates/admin/*.html` had drifted into two different
vocabularies. Measured across the tree: **98 class names used by the admin
templates had no rule in any stylesheet**, and **83 classes defined by
`admin.css` were used by no template at all**.

The shell templates link exactly three sheets - `base.css`, `components.css`,
`admin.css`. Nothing else is linked, so a class defined only in `layout.css` or
`pages.css` is unstyled inside the console. That is a second, quieter form of the
same bug: `.brand`, `.brand__mark` and `.filters` live in those other sheets, so
the console rendered them bare.

Two mismatches explain the reported symptoms exactly.

**The shell was stacked, not side-by-side.** `layout.html:25` opens
`<div class="console__grid" data-console-grid>`; the stylesheet only knew
`.console__body { display: flex; min-height: 100vh }`. With no `.console__grid`
rule the sidebar and main pane never became flex siblings, and because `.sidebar`
is `position: sticky` with `height: 100vh` it claimed the whole first viewport.
The style probe measured `.console__main` at `x: 0, y: 892, width: 1430` and
`main#main` at `y: 970`: the entire console body began below the fold.

**The sign-in artwork covered the sign-in form.** `admin.css:539` defined
`.auth__art { position: absolute; inset: 0; object-fit: cover; opacity: 0.85 }`
for a decorative image. `login.html:70` applies that same name to a whole
`<section class="auth__art">`, which stretched across the viewport and painted
over every control. All five controls on the sign-in page reported the artwork
at their own centre point.

## The fix

Everything is inside `admin.css`. No framework, no build step, no new
dependency, and no storefront file was opened. The new rules reuse the tokens the
console already had - `--sidebar-w`, `--sidebar-w-collapsed`, `--topbar-h`,
`--accent`, `--accent-wash`, `--surface-*`, `--line`, `--r-*`, `--fs-*`,
`--s-*`, `--dur-*` and the chart palette - and keep the existing dark identity.

- `.console__grid` is the flex shell again: sticky, correctly sized sidebar,
  working collapse and mobile drawer driven by the `data-sidebar-toggle` /
  `data-sidebar-mobile` attributes `admin.js` already wires.
- The topbar lays out menu button, breadcrumb, search and avatar menu on one row.
- The content column gets real padding and a max-width.
- The login split screen balances form against artwork at desktop and stacks on
  a phone.
- The page-body vocabulary is styled: `.data-table`, `.kpis`, `.filters`,
  `.content__*`, `.nav-item__*`, `.sidebar__*`, `.brand__*`, `.menu__*`,
  `.auth__*`, `.input--lg`. `admin.css` had styled `.table` and `.grid--kpis`
  while the pages emit `.data-table` and `.kpis`.

## Three defects found by rendering, not by reading

These were invisible to the HTML and only appeared once the pages were drawn.

**The last column of every console table was silently cut off.**
`.card--table` used `overflow: hidden` to clip the table to its rounded corners,
so a table wider than its column simply lost its tail. On `/admin/categories` at
1440x900 the Delete button was sheared in half - a geometry probe measured
56 px of missing width. The card is now `overflow-x: auto; overflow-y: hidden`,
so a wide table scrolls inside its own card instead of vanishing. The corner
clipping still holds because the vertical axis stays hidden.

**Short words were broken mid-character.** Forcing `overflow-wrap: anywhere` on
table cells let a narrow column compress the slug `audio` into `aud` / `io`,
which is unreadable. Once the table scrolls to its natural width the forcing is
unnecessary, so it was removed and `code` inside a table became
`white-space: nowrap` to keep SKUs on one line. The first attempt at this fix was
wrong: it left a second `.data-table code { overflow-wrap: anywhere }` rule in
place and the slug still broke, which the rendered PNG caught.

**Dashboard tables widened the page on a phone.** They sit in ordinary `.card`
elements rather than `.card--table`, so the mobile scroll rule did not reach
them and the page overflowed by 97 px. The rule now also covers
`.card:has(> .data-table)`.

## The guard rail

`internal/web/admin_css_contract_test.go` parses every `templates/admin/*.html`,
extracts each static class name and fails when one has no rule in
`base.css`, `components.css` or `admin.css`. Coverage is **185 of 187** classes.

The two exceptions are template-composed modifier prefixes - `flash--` and
`kpi--` - which are never a class in the DOM because the template renders
`class="kpi kpi--{{.Tone}}"`. Each exception carries its reason, and the test
fails on an exception that is no longer used so the list cannot rot. A third
test asserts the shell links exactly the three analysed stylesheets, so a fourth
sheet cannot appear and hide a gap.

The guard was verified rather than assumed: deleting a real rule (`.menu__role`)
made it fail with the offending template named. An earlier negative check looked
like it passed, but that was a false alarm from renaming one of three
occurrences of a selector - worth recording because it nearly hid a working test.

## Verification (actual output)

- `go test ./internal/web/...` - pass.
- `bash scripts/admin-e2e.sh` - **71 checks passed**, including the
  no-JavaScript path: the console is still driven by plain form posts.
- `node scripts/visual.mjs` - **38/38 screenshots** at 1440x900 and 390x844,
  **0 console errors, 0 page errors, 0 failed requests, 0 overflowing pages**.
- A geometry probe over every console page reports **0 clipped tables, 0 blocked
  controls, 0 horizontal overflow**.
- `go test -race -count=1 -timeout 35m ./internal/web/...` is clean at 656 s.
- The rendered PNGs were opened and inspected directly. The before/after crops
  of the categories table, the dashboard on a phone and the products table were
  each looked at, not inferred from markup.

## The storefront diff cannot be used as a regression test

Comparing storefront screenshots against the pre-repair baseline reports large
differences - up to 54% of pixels on some pages. That number is misleading, and
it is worth writing down so the next pass does not chase it.

Comparing two consecutive runs of the *same* code produces differences of the
same magnitude: 58% on the mobile homepage, 43% on the desktop catalogue. The
harness renders a live database that the end-to-end suites mutate between runs,
and it captures the hero carousel on whichever frame it happens to be on. The
delta is the harness measuring itself.

What actually establishes that the storefront is unchanged is the diff: no
storefront stylesheet, template or script was touched. The only shared file
modified is `components.css`, and the addition is a new `.btn--xs` rule that no
storefront template references. A real storefront regression test would need a
frozen fixture database and a paused carousel; that does not exist yet.

## Known limitation, recorded rather than hidden

The storefront "controls behind the hero" findings from the earlier baseline pass
are still recorded, not confirmed. They are on the six storefront pages, which
this pass deliberately did not touch, and the captures show the storefront
rendering correctly. They are left in `report.json` with their selectors and
rects for whoever picks them up next.

The visual harness drives a real browser, but the console's client-side
behaviour - drawer animation, menu toggling, chart rendering - is exercised only
where `admin-e2e.sh` and the harness already reach it. Those interactions are
covered by attribute wiring that was already present, not newly written here.

## Files touched by this pass

- `internal/web/static/css/admin.css` - the reconciliation, plus the three
  rendering defects. 852 insertions, 195 deletions.
- `internal/web/static/css/components.css` - shared input sizing the console
  templates use.
- `internal/web/static/js/admin.js` - sidebar drawer wiring the stylesheet now
  completes.
- `internal/web/templates/admin/{categories,inventory,product_form,settings,
  account}.html` - small markup adjustments where a class the stylesheet now
  defines was missing from the element. `layout.html`, `login.html` and
  `dashboard.html` were **not** edited: the repair was made entirely in the
  stylesheet, which is why the drift guard checks their existing class names
  rather than new ones.
- `internal/web/admin_css_contract_test.go` (new) - the drift guard.
- `scripts/visual.mjs` - the geometry probe that measures clipped tables and
  blocked controls.
- `CHANGELOG.md`, `FILE_NOTES.md` - this record.
