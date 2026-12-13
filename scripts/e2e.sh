#!/usr/bin/env bash
# Storefront end-to-end walk for NEXUS.
#
# Builds the binary, boots it on a free port against a throwaway database and
# walks the whole customer journey exactly as a browser would (one cookie jar,
# real form posts, CSRF token scraped out of the rendered page):
#
#   homepage -> catalog (filtered) -> product -> add to basket -> basket
#   -> checkout -> order confirmation -> order lookup -> newsletter
#
# Every request must return the status code it is expected to return; any other
# status, a missing marker in a page, a 5xx in the server log or a missing order
# row fails the script.
set -euo pipefail

cd "$(dirname "$0")/.."

GO="${GO:-go}"
BIN="bin/nexus"
JAR="$(mktemp)"
TMP="$(mktemp -d)"
LOG="$TMP/server.log"
PID=""
BASE=""
PASSED=0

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
# Boot
# ---------------------------------------------------------------------------
port=""
for _ in $(seq 1 60); do
  p=$(( (RANDOM % 20000) + 21000 ))
  if ! (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then port=$p; break; fi
done
[ -n "$port" ] || die "no free port"
BASE="http://127.0.0.1:$port"

NEXUS_ADDR="127.0.0.1:$port" NEXUS_DB="$TMP/nexus.db" NEXUS_SEED=true \
  "./$BIN" >"$LOG" 2>&1 &
PID=$!

for _ in $(seq 1 120); do
  curl -fsS -o /dev/null "$BASE/healthz" 2>/dev/null && break
  kill -0 "$PID" 2>/dev/null || die "server exited during start-up"
  sleep 0.1
done
curl -fsS -o /dev/null "$BASE/healthz" || die "server never became ready"
pass "server ready on $BASE"

# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------
# expect METHOD PATH WANT_CODE [curl args...] -> prints body to $BODY
BODY="$TMP/body"
# expect performs the request, writes the body to $BODY and records the check.
# The caller inspects $BODY (or a copy) afterwards, never a pipeline out of this
# function, so a partial read can never look like a failure.
expect() {
  local method=$1 path=$2 want=$3; shift 3
  local code
  code=$(curl -sS -X "$method" -o "$BODY" -w '%{http_code}' \
    -b "$JAR" -c "$JAR" -L "$BASE$path" "$@" 2>"$TMP/err") || die "curl $path failed: $(cat "$TMP/err")"
  if [ "$code" != "$want" ]; then
    die "$method $path returned $code, want $want (body: $(head -c 200 "$BODY"))"
  fi
  pass "$method $path -> $want"
}

# body copies the last response body somewhere a grep can safely read.
saved() { cp "$BODY" "$TMP/saved.html"; }

# expect_status prints the status without following redirects (used for POSTs).
expect_status() {
  local method=$1 path=$2 want=$3; shift 3
  local code
  code=$(curl -sS -X "$method" -o "$BODY" -w '%{http_code}' \
    -b "$JAR" -c "$JAR" "$BASE$path" "$@" 2>"$TMP/err") || die "curl $path failed"
  [ "$code" = "$want" ] || die "$method $path returned $code, want $want"
  pass "$method $path -> $want"
}

hidden() { sed -n "s/.*name=\"$1\" value=\"\([^\"]*\)\".*/\1/p" "$BODY" | head -1; }

no_errors_log() {
  if grep -q 'level=ERROR' "$LOG"; then
    die "server logged errors: $(grep -m3 'level=ERROR' "$LOG")"
  fi
}

# ---------------------------------------------------------------------------
# 1. Public pages render
# ---------------------------------------------------------------------------
expect GET / 200; saved
grep -qi 'nexus' "$TMP/saved.html" || die "homepage has no NEXUS branding"
grep -qi 'data-catalog-root\|carousel' "$TMP/saved.html" || die "homepage has no storefront chrome"
pass "homepage contains branding and storefront chrome"

expect GET /c 200; saved
grep -q 'data-catalog-root' "$TMP/saved.html" || die "catalog page has no grid root"
grep -q 'data-filters' "$TMP/saved.html" || die "catalog page has no filter form"
pass "catalog page renders with filters"

expect GET "/c?brand=Nordmark&min_price=10000&max_price=400000&in_stock=1&sort=price_asc&page=1" 200; saved
grep -q 'product-card' "$TMP/saved.html" || die "filtered catalog page has no products"
grep -q 'chip' "$TMP/saved.html" || die "active filter chips missing"
pass "filtered catalog renders products and chips"

expect GET "/c?q=nonsense-query-xyz" 200; saved
grep -qi 'empty' "$TMP/saved.html" || die "catalog search has no empty state"
pass "empty search state renders"

expect GET "/c?sort=bogus" 200; saved
grep -q 'data-catalog-root' "$TMP/saved.html" || die "bad sort broke the catalog page"
pass "unknown sort falls back safely"

expect GET /c/audio 200; saved
grep -qi '<title>Audio' "$TMP/saved.html" || die "category page missing its name"
grep -q 'product-card' "$TMP/saved.html" || die "category page has no products"
pass "category page renders"

expect GET /cart 200; saved
grep -qi 'basket' "$TMP/saved.html" || die "basket page did not render"
pass "basket page renders"

expect GET /checkout 200; saved
grep -qi 'empty\|basket' "$TMP/saved.html" || die "empty-basket checkout page is blank"
pass "checkout with an empty basket explains itself"

expect GET /order 200; saved
grep -qi 'order' "$TMP/saved.html" || die "order lookup page did not render"
pass "order lookup renders"

expect GET /static/css/base.css 200; saved
grep -q ':root' "$TMP/saved.html" || die "css did not render"
pass "stylesheet served"
expect GET /static/js/app.js 200; saved
grep -q 'initCart' "$TMP/saved.html" || die "entry module missing"
pass "javascript module served"

expect GET /nope 404 >/dev/null
expect GET /p/does-not-exist 404 >/dev/null
pass "unknown pages return 404"

# ---------------------------------------------------------------------------
# 2. Catalog -> product -> basket
# ---------------------------------------------------------------------------
SLUG=$(curl -fsS "$BASE/api/products?sort=price_asc&per_page=1" \
  | sed -n 's/.*"slug":"\([^"]*\)".*/\1/p' | head -1)
[ -n "$SLUG" ] || die "could not pick a product from the catalog API"
pass "picked product $SLUG"

expect GET "/p/$SLUG" 200; saved
grep -q 'application/ld+json' "$TMP/saved.html" || die "product page has no structured data"
grep -q 'data-add-to-cart' "$TMP/saved.html" || die "product page has no add-to-cart form"
grep -q 'data-gallery-thumb' "$TMP/saved.html" || die "product page has no gallery"
pass "product page renders with JSON-LD, gallery and buy box"
expect GET "/product/$SLUG" 200 >/dev/null
pass "canonical product alias works"
expect GET "/img/view/$SLUG.svg" 200 >/dev/null
pass "generated gallery view served"

# The first basket write creates the session and hands back the CSRF twin; a
# brand new visitor therefore does not need a token yet. The redirect target is
# checked as well as the status: a 303 to /cart?error=csrf would have looked
# exactly like a success while throwing the shopper out.
FIRST_LOC=$(curl -sS -o /dev/null -w '%{redirect_url}' -c "$JAR" -b "$JAR" \
  -X POST "$BASE/cart/add" \
  --data-urlencode "product_slug=$SLUG" --data-urlencode "quantity=2")
case "$FIRST_LOC" in
  *"/cart?error=csrf"*) die "a tokenless first write was bounced: $FIRST_LOC" ;;
  "") die "the first write did not redirect" ;;
  *) pass "basket session created by the first write ($FIRST_LOC)" ;;
esac

# ---------------------------------------------------------------------------
# 2b. The card form, posted exactly as the rendered markup carries it
# ---------------------------------------------------------------------------
# A card is rendered before the basket exists, so its form has no csrf_token
# field. That is the defect this guards: the browser posts what it was given,
# and the server must not bounce a shopper for a token they were never handed.
JAR2="$(mktemp)"
expect GET /c 200; saved
if grep -q 'class="quick-add"[^>]*>[^<]*<input[^>]*name="csrf_token"' "$TMP/saved.html"; then
  die "a cold catalog page must not render a CSRF token into the card forms"
fi
pass "cold catalog cards carry no CSRF token"

CARD_LOC=$(curl -sS -o /dev/null -w '%{redirect_url}' -c "$JAR2" -b "$JAR2" \
  -X POST "$BASE/cart/add" \
  --data-urlencode "product_slug=$SLUG" --data-urlencode "quantity=1" \
  --data-urlencode "next=stay")
case "$CARD_LOC" in
  *"/cart?error=csrf"*) die "the cold card form was bounced: $CARD_LOC" ;;
  "") die "the cold card form did not redirect" ;;
  *) pass "cold card form accepted without a token ($CARD_LOC)" ;;
esac

# The same shopper state through the JSON API must reach the same verdict, in
# both directions: the token the browser holds is accepted, and a tokenless
# write to a basket that already exists is refused.
TOK2=$(awk '/nexus_csrf/{print $NF}' "$JAR2" | head -1)
[ -n "$TOK2" ] || die "no CSRF cookie in the second jar"
CODE=$(curl -sS -o "$TMP/json" -w '%{http_code}' -c "$JAR2" -b "$JAR2" \
  -X POST "$BASE/api/cart/items" -H 'Content-Type: application/json' \
  -H "X-CSRF-Token: $TOK2" \
  --data "{\"product_slug\":\"$SLUG\",\"quantity\":1}")
[ "$CODE" = "201" ] || die "JSON add with the cookie token returned $CODE: $(head -c 200 "$TMP/json")"
pass "JSON API accepts the token the browser holds"

# Drop the readable twin but keep the basket: a write with no token at all.
grep -v 'nexus_csrf' "$JAR2" > "$TMP/jar3" && mv "$TMP/jar3" "$JAR2"
CODE=$(curl -sS -o "$TMP/json" -w '%{http_code}' -c "$JAR2" -b "$JAR2" \
  -X POST "$BASE/api/cart/items" -H 'Content-Type: application/json' \
  --data "{\"product_slug\":\"$SLUG\",\"quantity\":1}")
[ "$CODE" = "403" ] || die "a tokenless JSON write to an existing basket returned $CODE, want 403"
pass "tokenless JSON write to an existing basket is refused"

# The plain form reaches the same verdict for the same state: the basket is
# still there, so a write with no token is bounced rather than accepted.
FORM_LOC=$(curl -sS -o /dev/null -w '%{redirect_url}' -c "$JAR2" -b "$JAR2" \
  -X POST "$BASE/cart/add" \
  --data-urlencode "product_slug=$SLUG" --data-urlencode "quantity=1")
case "$FORM_LOC" in
  *"/cart?error=csrf"*) pass "form and JSON agree: tokenless write bounced ($FORM_LOC)" ;;
  *) die "the form accepted a tokenless write the JSON API refused: $FORM_LOC" ;;
esac
rm -f "$JAR2"

# A second write with a forged token must be refused and send the visitor back
# to the basket with an explanation.
BAD_LOC=$(curl -sS -o /dev/null -b "$JAR" -c "$JAR" -w '%{redirect_url}' \
  -X POST "$BASE/cart/add" \
  --data-urlencode "product_slug=$SLUG" --data-urlencode "quantity=1" \
  --data-urlencode "csrf_token=forged-token")
case "$BAD_LOC" in
  *"/cart?error=csrf"*) pass "forged CSRF token refused: $BAD_LOC" ;;
  *) die "forged CSRF token was not refused (redirect: $BAD_LOC)" ;;
esac

expect GET /cart 200; saved
CSRF=$(hidden csrf_token)
[ -n "$CSRF" ] || die "basket page has no CSRF token"
pass "CSRF token present on the basket page"

expect_status POST /cart/add 303 \
  --data-urlencode "product_slug=$SLUG" --data-urlencode "quantity=1" \
  --data-urlencode "csrf_token=$CSRF"
expect GET /cart 200; saved
grep -q 'data-cart-line' "$TMP/saved.html" || die "basket does not show a line after adding"
grep -q "$SLUG" "$TMP/saved.html" || die "basket does not show the product that was added"
pass "add to basket works without JavaScript"

expect_status POST /cart/update 303 \
  --data-urlencode "line_id=$(sed -n 's/.*name="line_id" value="\([^"]*\)".*/\1/p' "$BODY" | head -1)" \
  --data-urlencode "quantity=1" --data-urlencode "csrf_token=$CSRF"
expect GET /cart 200; saved
grep -q 'data-cart-line' "$TMP/saved.html" || die "line disappeared after the update"
pass "line quantity update works"

# ---------------------------------------------------------------------------
# 3. Checkout (no-JS form post) -> confirmation
# ---------------------------------------------------------------------------
expect GET /checkout 200; saved
grep -q 'data-checkout' "$TMP/saved.html" || die "checkout form missing"
pass "checkout page renders"

CSRF=$(hidden csrf_token)
[ -n "$CSRF" ] || die "checkout page has no CSRF token"

EMAIL="e2e-$(date +%s)@nexus.dev"
expect_status POST /checkout 422 \
  --data-urlencode "email=not-an-email" --data-urlencode "name=J" \
  --data-urlencode "line1=x" --data-urlencode "city=" --data-urlencode "region=" \
  --data-urlencode "postal_code=1" --data-urlencode "country=XYZ" \
  --data-urlencode "delivery_method=standard" --data-urlencode "csrf_token=$CSRF"
pass "invalid checkout is rejected with 422"
grep -q 'is required\|valid email' "$BODY" || die "validation errors are not shown"
pass "server-side validation messages rendered"

# Read the inventory the basket is about to draw on, and the quantity it holds,
# so the reservation can be checked against the database afterwards.
# The quantity the server itself will charge for, read from the basket API so
# the check compares the database against what the checkout was given.
ORDER_QTY_SEEN=$(curl -fsS -b "$JAR" -c "$JAR" "$BASE/api/cart" \
  | sed -n 's/.*"quantity":\([0-9]*\).*/\1/p' | head -1)
[ -n "$ORDER_QTY_SEEN" ] || die "could not read the ordered quantity from the basket API"
expect GET /cart 200; saved
expect GET "/api/products/$SLUG" 200; saved
STOCK_BEFORE=$(sed -n 's/.*"stock":\([0-9]*\).*/\1/p' "$TMP/saved.html" | head -1)
[ -n "$STOCK_BEFORE" ] || die "could not read the product stock from the API"

LOCATION=$(curl -sS -o /dev/null -w '%{redirect_url}' -b "$JAR" -c "$JAR" \
  -X POST "$BASE/checkout" \
  --data-urlencode "email=$EMAIL" \
  --data-urlencode "name=E2E Tester" \
  --data-urlencode "line1=14 Atelier Row" \
  --data-urlencode "city=London" \
  --data-urlencode "region=Greater London" \
  --data-urlencode "postal_code=E1 6QP" \
  --data-urlencode "country=GB" \
  --data-urlencode "delivery_method=standard" \
  --data-urlencode "notes=Leave with the concierge" \
  --data-urlencode "csrf_token=$CSRF")
case "$LOCATION" in
  */order/NX-*) pass "checkout redirected to $LOCATION" ;;
  "") die "checkout POST did not redirect" ;;
  *) die "unexpected redirect: $LOCATION" ;;
esac

ORDER_PATH=$(printf '%s' "$LOCATION" | sed "s#^$BASE##")
expect GET "$ORDER_PATH" 200; saved
grep -q 'Order confirmed' "$TMP/saved.html" || die "confirmation page missing"
pass "order confirmation page renders"

NUMBER=$(printf '%s' "$ORDER_PATH" | sed -n 's#/order/\([^/?]*\).*#\1#p')
[ -n "$NUMBER" ] || die "no order number in $ORDER_PATH"

# The order must be visible to a guest who knows the number and the email,
# and hidden from someone who does not.
expect GET "/order/$NUMBER?email=$EMAIL" 200; saved
grep -q 'Order confirmed' "$TMP/saved.html" || die "guest lookup failed"
pass "order lookup with email works"
expect GET "/order/$NUMBER?email=someone-else@example.com" 404 >/dev/null
pass "other people's orders stay private"

expect GET /cart 200; saved
if grep -q 'data-cart-line' "$TMP/saved.html"; then
  die "basket was not cleared after checkout"
fi
pass "basket cleared after checkout"

# ---------------------------------------------------------------------------
# 3b. The order really reserved stock, and the ledger says so
# ---------------------------------------------------------------------------
# The reservation is read straight out of the database, not out of a page: the
# product must have lost exactly the ordered units and inventory_movements must
# record the same move against the order that was created.
DBQ=""
if command -v sqlite3 >/dev/null; then
  DBQ="sqlite3"
elif command -v python3 >/dev/null; then
  DBQ="python3"
fi

if [ -n "$DBQ" ]; then
  q() {
    if [ "$DBQ" = "sqlite3" ]; then
      sqlite3 "$TMP/nexus.db" "$1" 2>/dev/null
    else
      python3 -c 'import sqlite3,sys
con = sqlite3.connect(sys.argv[1])
for row in con.execute(sys.argv[2]):
    print("|".join("" if v is None else str(v) for v in row))' \
        "$TMP/nexus.db" "$1" 2>/dev/null
    fi
  }

  ORDER_QTY=$ORDER_QTY_SEEN
  AFTER=$(q "select stock from products where slug='$SLUG';")
  [ -n "$AFTER" ] || die "could not read the stock after the order"
  [ "$AFTER" = "$((STOCK_BEFORE - ORDER_QTY))" ] || \
    die "stock fell from $STOCK_BEFORE to $AFTER, expected a drop of $ORDER_QTY"
  pass "products.stock fell by the ordered $ORDER_QTY ($STOCK_BEFORE -> $AFTER)"

  ROW=$(q "select m.stock_before, m.stock_after, coalesce(m.order_id, 0), m.delta
           from inventory_movements m
           join products p on p.id = m.product_id
           where p.slug='$SLUG'
           order by m.id desc limit 1;")
  [ -n "$ROW" ] || die "no inventory_movements row for $SLUG"
  MOV_BEFORE=$(printf '%s' "$ROW" | cut -d'|' -f1)
  MOV_AFTER=$(printf '%s' "$ROW" | cut -d'|' -f2)
  MOV_ORDER=$(printf '%s' "$ROW" | cut -d'|' -f3)
  MOV_DELTA=$(printf '%s' "$ROW" | cut -d'|' -f4)

  [ "$MOV_BEFORE" = "$STOCK_BEFORE" ] || \
    die "ledger stock_before is $MOV_BEFORE, expected $STOCK_BEFORE"
  [ "$MOV_AFTER" = "$AFTER" ] || \
    die "ledger stock_after is $MOV_AFTER, expected $AFTER"
  [ "$MOV_ORDER" != "0" ] && [ -n "$MOV_ORDER" ] || \
    die "the ledger row is not tied to an order"
  [ "$MOV_DELTA" = "-$ORDER_QTY" ] || \
    die "the ledger delta is $MOV_DELTA, want -$ORDER_QTY"
  [ "$(q "select count(*) from orders where id=$MOV_ORDER;")" = "1" ] || \
    die "the ledger row points at a missing order"
  pass "inventory_movements records $MOV_BEFORE -> $MOV_AFTER against order $MOV_ORDER"

  # The order the ledger names must be the order the shopper was shown.
  [ "$(q "select number from orders where id=$MOV_ORDER;")" = "$NUMBER" ] || \
    die "the ledger names a different order than the confirmation showed"
  pass "the ledger names order $NUMBER"
else
  # Neither reader available: prove the reservation through the public API.
  EXPECTED=$((STOCK_BEFORE - ORDER_QTY))
  expect GET "/api/products/$SLUG" 200; saved
  grep -q "\"stock\":$EXPECTED[,}]" "$TMP/saved.html" || \
    die "API stock is not $EXPECTED after ordering $ORDER_QTY_SEEN (was $STOCK_BEFORE)"
  pass "API reports the stock falling by the ordered $ORDER_QTY_SEEN"
fi

# ---------------------------------------------------------------------------
# 4. Newsletter + order persisted in the database
# ---------------------------------------------------------------------------
expect_status POST /api/newsletter 200 \
  -H 'Content-Type: application/json' --data "{\"email\":\"e2e-$RANDOM@nexus.dev\"}"
pass "newsletter endpoint accepts a subscriber"
expect_status POST /api/newsletter 400 -H 'Content-Type: application/json' --data '{"email":"nope"}'
pass "newsletter endpoint rejects a bad address"

if command -v sqlite3 >/dev/null; then
  ROWS=$(sqlite3 "$TMP/nexus.db" "select count(*) from orders;" 2>/dev/null || echo "")
  [ -n "$ROWS" ] && [ "$ROWS" != "0" ] || die "no orders persisted in the database"
  pass "orders table holds $ROWS rows"
else
  # No sqlite3 binary: the confirmation page above is the proof, but also make
  # sure the API surface agrees.
  expect GET "/api/orders/$NUMBER?email=$EMAIL" 200 >/dev/null
  pass "order readable through the API"
fi

no_errors_log
pass "server log is clean"

# ---------------------------------------------------------------------------
# 5. Graceful shutdown
# ---------------------------------------------------------------------------
kill "$PID" 2>/dev/null || true
for _ in $(seq 1 60); do kill -0 "$PID" 2>/dev/null || break; sleep 0.1; done
kill -0 "$PID" 2>/dev/null && die "server did not shut down"
grep -q 'server stopped cleanly' "$LOG" || die "no clean shutdown message"
pass "graceful shutdown"

printf '\ne2e: %d checks passed\n' "$PASSED"
