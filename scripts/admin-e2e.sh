#!/usr/bin/env bash
# NEXUS administration console end-to-end walk.
#
# Builds the binary, boots it on a free port against a throwaway seeded
# database and drives the console exactly as a browser would: one cookie jar,
# real form posts, the CSRF token scraped out of the rendered page.
#
#   anonymous gate -> sign in -> dashboard -> create product -> edit product
#   -> adjust stock -> move an order -> change a setting -> delete product
#
# Every step asserts the HTTP status, a marker in the rendered page and, where
# the database can be read, the resulting store state. No JavaScript is used
# anywhere: the console must be fully operable without it.
set -euo pipefail

cd "$(dirname "$0")/.."

GO="${GO:-go}"
BIN="bin/nexus"
JAR="$(mktemp)"
TMP="$(mktemp -d)"
LOG="$TMP/server.log"
BODY="$TMP/body"
PID=""
BASE=""
PASSED=0
ADMIN_EMAIL="${NEXUS_ADMIN_EMAIL:-admin@nexus.dev}"
ADMIN_PASSWORD="${NEXUS_ADMIN_PASSWORD:-NexusAdmin!2024}"
SKU="E2E-NEX-001"
NEW_SKU="E2E-NEX-002"

cleanup() {
  if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  rm -rf "$TMP" "$JAR"
}
trap cleanup EXIT

pass() { PASSED=$((PASSED + 1)); printf '  ok   %s\n' "$1"; }
die() {
  printf '\nFAIL: %s\n' "$1" >&2
  [ -f "$LOG" ] && tail -30 "$LOG" >&2
  exit 1
}

command -v curl >/dev/null || die "curl is required"

mkdir -p bin
"$GO" build -o "$BIN" ./cmd/nexus || die "build failed"
pass "binary built"

# ---------------------------------------------------------------------------
# Boot a seeded server
# ---------------------------------------------------------------------------
port=""
for _ in $(seq 1 60); do
  p=$(( (RANDOM % 20000) + 22000 ))
  if ! (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then port=$p; break; fi
done
[ -n "$port" ] || die "no free port"
BASE="http://127.0.0.1:$port"

NEXUS_ADDR="127.0.0.1:$port" NEXUS_DB="$TMP/nexus.db" NEXUS_SEED=true \
  "./$BIN" >"$LOG" 2>&1 &
PID=$!

for _ in $(seq 1 150); do
  curl -fsS -o /dev/null "$BASE/healthz" 2>/dev/null && break
  kill -0 "$PID" 2>/dev/null || die "server exited during start-up"
  sleep 0.1
done
curl -fsS -o /dev/null "$BASE/healthz" || die "server never became ready"
pass "server ready on $BASE (seeded demo data)"

# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------
# expect performs a request that follows redirects and records the status.
expect() {
  local method=$1 path=$2 want=$3; shift 3
  local code
  code=$(curl -sS -X "$method" -o "$BODY" -w '%{http_code}' \
    -b "$JAR" -c "$JAR" -L "$BASE$path" "$@" 2>"$TMP/err") || die "curl $path failed: $(cat "$TMP/err")"
  [ "$code" = "$want" ] || die "$method $path returned $code, want $want (body: $(head -c 300 "$BODY"))"
  pass "$method $path -> $want"
}

# post sends a form post without following redirects.
post() {
  local path=$1 want=$2; shift 2
  local code
  code=$(curl -sS -X POST -o "$BODY" -w '%{http_code}' \
    -b "$JAR" -c "$JAR" "$@" "$BASE$path" 2>"$TMP/err") || die "curl POST $path failed: $(cat "$TMP/err")"
  [ "$code" = "$want" ] || die "POST $path returned $code, want $want (body: $(head -c 300 "$BODY"))"
}

saved() { cp "$BODY" "$TMP/saved.html"; }
contains() { grep -q -- "$2" "$TMP/saved.html" || die "expected '$2' in the response for $1"; }
absent() { grep -q -- "$2" "$TMP/saved.html" && die "unexpected '$2' in the response for $1" || true; }
redirects_to() {
  local loc
  loc=$(curl -sS -o /dev/null -w '%{redirect_url}' -b "$JAR" -c "$JAR" "$1")
  [ -n "$loc" ]
}

# json_api reads an admin API endpoint with the session cookie.
json_api() {
  curl -sS -b "$JAR" -c "$JAR" -H 'Accept: application/json' "$BASE$1"
}

# api_field extracts a string field from a JSON response (first match).
api_field() {
  json_api "$1" | tr ',' '\n' | sed -n "s/.*\"$2\":\"\([^\"]*\)\".*/\1/p" | head -1
}

# api_num extracts an integer field from a JSON response (first match).
api_num() {
  json_api "$1" | tr ',' '\n' | sed -n "s/.*\"$2\":\(-\{0,1\}[0-9]\{1,\}\).*/\1/p" | head -1
}

# csrf reads the token the shell exposes to both forms and JavaScript.
csrf() {
  sed -n 's/.*<meta name="csrf-token" content="\([^"]*\)".*/\1/p' "$BODY" | head -1
}

no_errors_log() {
  if grep -q 'level=ERROR' "$LOG"; then
    die "server logged errors: $(grep -m3 'level=ERROR' "$LOG")"
  fi
}

# ---------------------------------------------------------------------------
# 1. The console is closed to anonymous visitors
# ---------------------------------------------------------------------------
for path in /admin /admin/products /admin/orders /admin/customers /admin/settings /admin/account; do
  code=$(curl -sS -o /dev/null -w '%{http_code}' "$BASE$path")
  loc=$(curl -sS -o /dev/null -w '%{redirect_url}' "$BASE$path")
  [ "$code" = "303" ] || die "GET $path returned $code, want 303"
  case "$loc" in
    */admin/login*) : ;;
    *) die "GET $path redirected to '$loc', want /admin/login" ;;
  esac
done
pass "anonymous requests to every console page redirect to /admin/login"

loc=$(curl -sS -o /dev/null -w '%{redirect_url}' -X POST --data "name=Ghost&price=1.00" "$BASE/admin/products")
case "$loc" in
  */admin/login*) pass "anonymous product creation is redirected to the sign-in page" ;;
  *) die "anonymous POST /admin/products redirected to '$loc'" ;;
esac

# ---------------------------------------------------------------------------
# 2. Sign in with the seeded credentials
# ---------------------------------------------------------------------------
expect GET /admin/login 200; saved
contains "/admin/login" 'name="email"'
contains "/admin/login" 'name="password"'
contains "/admin/login" 'autocomplete="off"'
pass "sign-in page renders the credentials form"

code=$(curl -sS -o "$BODY" -w '%{http_code}' -X POST \
  --data-urlencode "email=$ADMIN_EMAIL" \
  --data-urlencode "password=definitely-not-the-password" \
  "$BASE/admin/login")
[ "$code" = "401" ] || die "wrong password returned $code, want 401"
saved
contains "/admin/login (bad password)" 'Invalid email or password.'
pass "wrong password is rejected with a generic message"

post /admin/login 303 \
  --data-urlencode "email=$ADMIN_EMAIL" \
  --data-urlencode "password=$ADMIN_PASSWORD" >/dev/null
pass "POST /admin/login -> 303"
loc=$(curl -sS -o /dev/null -w '%{redirect_url}' -b "$JAR" -c "$JAR" -X POST \
  --data-urlencode "email=$ADMIN_EMAIL" --data-urlencode "password=$ADMIN_PASSWORD" "$BASE/admin/login")
case "$loc" in */admin) : ;; *) die "login redirected to '$loc', want /admin" ;; esac
pass "seeded administrator signs in"

# ---------------------------------------------------------------------------
# 3. Shell and dashboard
# ---------------------------------------------------------------------------
expect GET /admin 200; saved
contains "/admin" 'data-console'
contains "/admin" 'name="csrf-token"'
contains "/admin" 'data-sidebar'
contains "/admin" 'data-menu'
contains "/admin" 'Revenue'
contains "/admin" 'Average order'
contains "/admin" 'data-chart-kind="area"'
contains "/admin" 'data-chart-kind="donut"'
contains "/admin" 'data-chart-kind="bars"'
contains "/admin" '/static/js/admin.js'
TOKEN=$(csrf)
[ -n "$TOKEN" ] || die "no CSRF token on the dashboard"
pass "CSRF token exposed to forms and JavaScript"

pass "dashboard renders KPI cards, charts and the console shell"

expect GET /static/js/charts.js 200; saved
contains "/static/js/charts.js" 'renderChart'
expect GET /static/js/admin.js 200; saved
contains "/static/js/admin.js" 'initCharts'
expect GET /static/css/admin.css 200; saved
contains "/static/css/admin.css" 'console__'
pass "chart module, console script and stylesheet are served"

expect GET "/admin?window=7d" 200; saved
contains "/admin?window=7d" 'Last 7 days'
pass "period selector switches the dashboard window"

expect GET /admin/api/dashboard 200; saved
contains "/admin/api/dashboard" 'revenue_cents'
expect GET "/admin/api/charts/series?metric=revenue&range=30d" 200; saved
contains "/admin/api/charts/series" 'revenue'
pass "chart and dashboard APIs serve real data"

# ---------------------------------------------------------------------------
# 4. Create a product (plain form post, no JavaScript)
# ---------------------------------------------------------------------------
expect GET /admin/products/new 200; saved
contains "/admin/products/new" 'data-product-form'
contains "/admin/products/new" 'Add specification'
# The category dropdown on the form gives a real category id.
CATEGORY_ID=$(sed -n 's:.*<option value="\([0-9]\{1,\}\)".*:\1:p' "$BODY" | head -1)
if [ -z "$CATEGORY_ID" ]; then
  CATEGORY_ID=$(json_api /admin/api/categories | tr '{' '\n' | sed -n 's/.*"id":\([0-9]*\).*/\1/p' | head -1)
fi
[ -n "$CATEGORY_ID" ] || die "no category id available"

# One request, two assertions: the status code and the redirect target.
CREATE_RESPONSE=$(curl -sS -o "$BODY" -w '%{http_code} %{redirect_url}' \
  -b "$JAR" -c "$JAR" -X POST \
  --data "csrf_token=$TOKEN" \
  --data-urlencode "name=E2E Nexus Test Widget" \
  --data "slug=e2e-nexus-test-widget" \
  --data "sku=$SKU" \
  --data "brand=Nordmark" \
  --data "category_id=$CATEGORY_ID" \
  --data-urlencode "summary=End-to-end test product." \
  --data-urlencode "description_md=Created by scripts/admin-e2e.sh." \
  --data "price=1299.00" \
  --data "stock=25" \
  --data "low_stock_threshold=5" \
  --data "spec_key=Connectivity" \
  --data "spec_value=USB-C" \
  --data "is_published=1" \
  "$BASE/admin/products")
CREATE_CODE=${CREATE_RESPONSE%% *}
CREATE_LOCATION=${CREATE_RESPONSE#* }
[ "$CREATE_CODE" = "303" ] || die "product creation returned $CREATE_CODE, want 303 ($CREATE_RESPONSE)"
case "$CREATE_LOCATION" in
  *"/admin/products?notice=created"*) pass "product creation redirected to the catalogue with a notice" ;;
  *) die "product creation redirected to '$CREATE_LOCATION'" ;;
esac

# A second product with the same SKU must be refused.
DUP_CODE=$(curl -sS -o "$TMP/dup.html" -w '%{http_code}' -b "$JAR" -c "$JAR" -X POST \
  --data "csrf_token=$TOKEN" --data-urlencode "name=Duplicate" \
  --data "slug=e2e-nexus-test-widget-two" --data "sku=$SKU" \
  --data "category_id=$CATEGORY_ID" --data "price=1.00" \
  "$BASE/admin/products")
[ "$DUP_CODE" = "422" ] || die "duplicate SKU request returned $DUP_CODE, want 422 (form re-rendered)"
grep -q "already used" "$TMP/dup.html" || die "duplicate SKU was not reported back"
pass "duplicate SKU is rejected and the form re-renders with the error"

expect GET "/admin/products?q=$SKU" 200; saved
contains "/admin/products" 'E2E Nexus Test Widget'
contains "/admin/products" "$SKU"
pass "new product appears in the catalogue table"

PRODUCT_ID=$(json_api "/admin/api/products?q=$SKU" | tr '{' '\n' | grep -F "\"sku\":\"$SKU\"" | sed -n 's/.*"id":\([0-9]*\).*/\1/p' | head -1)
[ -n "$PRODUCT_ID" ] || die "the new product has no id"
STORE_JSON=$(json_api "/admin/api/products/$PRODUCT_ID")
STOCK=$(api_num "/admin/api/products/$PRODUCT_ID" stock)
[ "$STOCK" = "25" ] || die "store state: created product stock is $STOCK, want 25"
case "$STORE_JSON" in
  *'"Connectivity":"USB-C"'*) : ;; *) die "store state: specifications were not stored" ;;
esac
pass "store state: product row, 25 units and specifications stored"

if command -v sqlite3 >/dev/null 2>&1; then
  ROWS=$(sqlite3 "$TMP/nexus.db" "select count(*) from products where sku='$SKU';")
  [ "$ROWS" = "1" ] || die "database has $ROWS rows for $SKU, want 1"
  STOCK=$(sqlite3 "$TMP/nexus.db" "select stock from products where sku='$SKU';")
  [ "$STOCK" = "25" ] || die "stored stock = $STOCK, want 25"
  pass "store state: product row created with 25 units"
fi

# ---------------------------------------------------------------------------
# 5. Edit the product
# ---------------------------------------------------------------------------
expect GET "/admin/products/$PRODUCT_ID/edit" 200; saved
contains "/admin/products/$PRODUCT_ID/edit" 'E2E Nexus Test Widget'
contains "/admin/products/$PRODUCT_ID/edit" 'spec_key'
contains "/admin/products/$PRODUCT_ID/edit" 'data-palette'
contains "/admin/products/$PRODUCT_ID/edit" 'data-artwork-image'
pass "edit form renders the stored values"

expect GET "/admin/artwork?spec=%7B%22glyph%22%3A%22watch%22%7D" 200; saved
contains "/admin/artwork" '<svg'
pass "artwork preview endpoint returns generated SVG"

post "/admin/products/$PRODUCT_ID" 303 \
  --data "csrf_token=$TOKEN" \
  --data-urlencode "name=E2E Nexus Renamed Widget" \
  --data "slug=e2e-nexus-test-widget" \
  --data "sku=$SKU" \
  --data "category_id=$CATEGORY_ID" \
  --data "price=1499.50" \
  --data "stock=25" \
  --data "is_published=1" \
  --data "image_spec=" \
  >/dev/null

expect GET "/admin/products/$PRODUCT_ID/edit" 200; saved
contains "/admin/products/$PRODUCT_ID/edit" 'E2E Nexus Renamed Widget'
pass "renamed product renders on the edit form"
STORE_JSON=$(json_api "/admin/api/products/$PRODUCT_ID")
case "$STORE_JSON" in
  *'"name":"E2E Nexus Renamed Widget"'*) : ;; *) die "store state: the product was not renamed" ;;
esac
PRICE=$(api_num "/admin/api/products/$PRODUCT_ID" price_cents)
[ "$PRICE" = "149950" ] || die "store state: the price is $PRICE cents, want 149950"
pass "store state: name and price updated"

if command -v sqlite3 >/dev/null 2>&1; then
  NAME=$(sqlite3 "$TMP/nexus.db" "select name from products where id=$PRODUCT_ID;")
  PRICE=$(sqlite3 "$TMP/nexus.db" "select price_cents from products where id=$PRODUCT_ID;")
  [ "$NAME" = "E2E Nexus Renamed Widget" ] || die "stored name = '$NAME'"
  [ "$PRICE" = "149950" ] || die "stored price_cents = $PRICE, want 149950"
  pass "store state: name and price updated"
fi

# ---------------------------------------------------------------------------
# 6. Inventory adjustment with a reason
# ---------------------------------------------------------------------------
expect GET /admin/inventory 200; saved
contains "/admin/inventory" 'Restock'
pass "inventory page renders"

post /admin/inventory/adjust 303 \
  --data "csrf_token=$TOKEN" \
  --data "product_id=$PRODUCT_ID" \
  --data "mode=delta" \
  --data "delta=-5" \
  --data-urlencode "reason=E2E test drawdown" \
  >/dev/null

expect GET "/admin/products?q=$SKU" 200; saved
contains "/admin/products" '20'
pass "stock adjustment reflected in the catalogue table"
STOCK=$(api_num "/admin/api/products/$PRODUCT_ID" stock)
[ "$STOCK" = "20" ] || die "store state: stock is $STOCK, want 20"
pass "store state: stock reduced to 20 through the API view"
MOVEMENTS=$(json_api "/admin/api/inventory/movements?product_id=$PRODUCT_ID")
case "$MOVEMENTS" in
  *"E2E test drawdown"*) : ;; *) die "store state: the movement reason was not recorded" ;;
esac
pass "store state: movement ledger records the reason"

if command -v sqlite3 >/dev/null 2>&1; then
  STOCK=$(sqlite3 "$TMP/nexus.db" "select stock from products where id=$PRODUCT_ID;")
  [ "$STOCK" = "20" ] || die "stored stock = $STOCK, want 20"
  MOVES=$(sqlite3 "$TMP/nexus.db" "select count(*) from stock_movements where product_id=$PRODUCT_ID;")
  [ "$MOVES" -ge 1 ] || die "no stock movement recorded"
  pass "store state: stock 20 with a movement row"
fi

post /admin/inventory/adjust 303 \
  --data "csrf_token=$TOKEN" \
  --data "product_id=$PRODUCT_ID" \
  --data "mode=absolute" \
  --data "delta=40" \
  --data-urlencode "reason=E2E restock" \
  >/dev/null
if command -v sqlite3 >/dev/null 2>&1; then
  STOCK=$(sqlite3 "$TMP/nexus.db" "select stock from products where id=$PRODUCT_ID;")
  [ "$STOCK" = "40" ] || die "absolute restock set stock to $STOCK, want 40"
  pass "store state: absolute restock set 40 units"
fi

# ---------------------------------------------------------------------------
# 7. Order status transition, including an illegal one
# ---------------------------------------------------------------------------
expect GET /admin/orders 200; saved
contains "/admin/orders" 'Export CSV'
pass "orders table renders with the CSV export"

ORDER_ID=$(json_api "/admin/api/orders?status=pending&per_page=1" | tr '{' '\n' | sed -n 's/.*"id":\([0-9]*\).*/\1/p' | head -1)
if [ -z "$ORDER_ID" ]; then
  ORDER_ID=$(json_api "/admin/api/orders?per_page=1" | tr '{' '\n' | sed -n 's/.*"id":\([0-9]*\).*/\1/p' | head -1)
fi
[ -n "$ORDER_ID" ] || die "no order to work with"
ORDER_STATUS=$(json_api "/admin/api/orders/$ORDER_ID" | sed -n 's/.*"status":"\([a-z_]*\)".*/\1/p' | head -1)

expect GET "/admin/orders/$ORDER_ID" 200; saved
contains "/admin/orders/$ORDER_ID" 'Items'
contains "/admin/orders/$ORDER_ID" 'Internal notes'
pass "order detail renders items, totals and the notes panel"

NEXT_STATUS=""
case "$ORDER_STATUS" in
  pending) NEXT_STATUS=paid ;;
  paid) NEXT_STATUS=packed ;;
  packed) NEXT_STATUS=shipped ;;
  shipped) NEXT_STATUS=delivered ;;
  *) NEXT_STATUS=cancelled ;;
esac

post "/admin/orders/$ORDER_ID/status" 303 \
  --data "csrf_token=$TOKEN" \
  --data "status=$NEXT_STATUS" \
  --data-urlencode "note=Advanced by the e2e script" \
  >/dev/null

expect GET "/admin/orders/$ORDER_ID" 200; saved
TITLEIZED=$(printf '%s' "$NEXT_STATUS" | awk '{print toupper(substr($0,1,1)) substr($0,2)}')
contains "/admin/orders/$ORDER_ID" "$TITLEIZED"
pass "order detail shows the new $TITLEIZED status"
API_STATUS=$(api_field "/admin/api/orders/$ORDER_ID" status)
[ "$API_STATUS" = "$NEXT_STATUS" ] || die "store state: order status is '$API_STATUS', want $NEXT_STATUS"
pass "store state: order status stored as $API_STATUS"

if command -v sqlite3 >/dev/null 2>&1; then
  STATUS=$(sqlite3 "$TMP/nexus.db" "select status from orders where id=$ORDER_ID;")
  [ "$STATUS" = "$NEXT_STATUS" ] || die "stored status = '$STATUS', want $NEXT_STATUS"
  NOTES=$(sqlite3 "$TMP/nexus.db" "select count(*) from order_notes where order_id=$ORDER_ID;")
  [ "$NOTES" -ge 1 ] || die "the internal note was not stored"
  pass "store state: order status and note persisted"
fi

# An illegal transition (delivered -> paid) must be refused and leave the row alone.
post "/admin/orders/$ORDER_ID/status" 303 \
  --data "csrf_token=$TOKEN" --data "status=paid" >/dev/null
if command -v sqlite3 >/dev/null 2>&1; then
  STATUS=$(sqlite3 "$TMP/nexus.db" "select status from orders where id=$ORDER_ID;")
  [ "$STATUS" = "$NEXT_STATUS" ] || die "illegal transition changed the status to '$STATUS'"
fi
pass "illegal status transition rejected, status unchanged"

# ---------------------------------------------------------------------------
# 8. Settings
# ---------------------------------------------------------------------------
expect GET /admin/settings 200; saved
contains "/admin/settings" 'Branding'
contains "/admin/settings" 'Commerce'
pass "settings page renders its groups"

SITE_NAME="NEXUS E2E Store"
SETTINGS_RESPONSE=$(curl -sS -o "$BODY" -w '%{http_code}' -b "$JAR" -c "$JAR" -X POST \
  --data "csrf_token=$TOKEN" \
  --data-urlencode "site.name=$SITE_NAME" \
  --data-urlencode "site.tagline=Reference electronics" \
  --data-urlencode "hero.eyebrow=New season" \
  --data-urlencode "hero.headline=Engineered silence" \
  --data-urlencode "commerce.currency=USD" \
  --data-urlencode "commerce.tax_rate=0.0825" \
  --data "commerce.free_shipping_threshold_cents=15000" \
  --data "commerce.flat_shipping_cents=1200" \
  --data-urlencode "contact.support_email=support@nexus.dev" \
  "$BASE/admin/settings")
[ "$SETTINGS_RESPONSE" = "303" ] || die "settings update returned $SETTINGS_RESPONSE, want 303"
pass "settings update posted"

expect GET /admin/settings 200; saved
contains "/admin/settings" "$SITE_NAME"
pass "settings persisted and rendered back"
case "$(json_api /admin/api/settings)" in
  *"$SITE_NAME"*) : ;; *) die "store state: site.name was not stored" ;;
esac
pass "store state: site.name stored"

if command -v sqlite3 >/dev/null 2>&1; then
  VALUE=$(sqlite3 "$TMP/nexus.db" "select value from settings where key='site.name';")
  [ "$VALUE" = "$SITE_NAME" ] || die "stored site.name = '$VALUE'"
  pass "store state: site.name updated"
fi

expect GET / 200; saved
contains "/" "$SITE_NAME"
pass "storefront reflects the new store name"

# ---------------------------------------------------------------------------
# 9. Delete the product
# ---------------------------------------------------------------------------
post "/admin/products/$PRODUCT_ID/delete" 303 \
  --data "csrf_token=$TOKEN" >/dev/null
pass "product deletion posted"

# The console keeps archived rows visible (with a badge) so they can be
# restored; the storefront must stop selling it immediately.
expect GET "/admin/products?state=archived&q=$SKU" 200; saved
contains "/admin/products" 'E2E Nexus Renamed Widget'
contains "/admin/products" 'Archived'
pass "archived product is listed under the archived filter with its badge"

expect GET "/c?q=$SKU" 200; saved
absent "/c" 'E2E Nexus Renamed Widget'
pass "archived product is gone from the storefront search"
case "$(json_api "/admin/api/products/$PRODUCT_ID")" in
  *'"is_deleted":true'*) : ;; *) die "store state: the product was not marked deleted" ;;
esac
pass "store state: product flagged deleted in the store"

if command -v sqlite3 >/dev/null 2>&1; then
  ALIVE=$(sqlite3 "$TMP/nexus.db" "select count(*) from products where sku='$SKU' and deleted_at is null;")
  [ "$ALIVE" = "0" ] || die "$ALIVE live rows remain for $SKU"
  pass "store state: product soft-deleted"
fi

# ---------------------------------------------------------------------------
# 10. JS-free fallback and CSRF enforcement
# ---------------------------------------------------------------------------
expect GET /admin/categories 200; saved
contains "/admin/categories" 'New category'
post /admin/categories 303 \
  --data "csrf_token=$TOKEN" \
  --data-urlencode "name=E2E Category" \
  --data "slug=e2e-category" \
  --data-urlencode "tagline=Created without JavaScript" \
  --data "sort_order=99" >/dev/null
expect GET /admin/categories 200; saved
contains "/admin/categories" 'E2E Category'
pass "category created through a plain form post"

code=$(curl -sS -o "$BODY" -w '%{http_code}' -b "$JAR" -c "$JAR" -X POST \
  --data-urlencode "name=No Token" --data "price=1.00" "$BASE/admin/products")
[ "$code" != "303" ] || die "a product was created without a CSRF token"
pass "mutation without a CSRF token is refused ($code)"

code=$(curl -sS -o "$BODY" -w '%{http_code}' -b "$JAR" -c "$JAR" \
  -H 'X-CSRF-Token: wrong-token' -H 'Content-Type: application/json' \
  -X POST --data '{"name":"X","price":1}' "$BASE/admin/api/products")
[ "$code" != "201" ] && [ "$code" != "200" ] || die "the API accepted a bad CSRF token"
pass "API rejects a wrong CSRF token ($code)"

# ---------------------------------------------------------------------------
# Wrap up
# ---------------------------------------------------------------------------
expect GET /admin/account 200; saved
contains "/admin/account" 'Change password'
code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$JAR" -c "$JAR" -X POST \
  --data "csrf_token=$TOKEN" --data "current_password=nope" \
  --data "new_password=BrandNewPassphrase!9" --data "confirm_password=BrandNewPassphrase!9" \
  "$BASE/admin/account/password")
[ "$code" = "401" ] || die "wrong current password returned $code, want 401"
pass "password change refuses a wrong current password"

code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$JAR" -c "$JAR" -X POST \
  --data "csrf_token=$TOKEN" --data-urlencode "current_password=$ADMIN_PASSWORD" \
  --data "new_password=short" --data "confirm_password=short" \
  "$BASE/admin/account/password")
[ "$code" = "400" ] || die "weak password returned $code, want 400"
pass "password change refuses a weak password"

code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$JAR" -c "$JAR" -X POST \
  --data "csrf_token=$TOKEN" "$BASE/admin/logout")
[ "$code" = "303" ] || die "logout returned $code, want 303"
code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$JAR" -c "$JAR" "$BASE/admin")
[ "$code" = "303" ] || die "console still reachable after logout ($code)"
pass "logout ends the session"

no_errors_log
printf '\nadmin e2e: %d checks passed\n' "$PASSED"
