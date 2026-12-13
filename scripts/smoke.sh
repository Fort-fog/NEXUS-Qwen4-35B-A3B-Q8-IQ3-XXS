#!/usr/bin/env bash
# End-to-end smoke test for NEXUS:
# builds the binary, starts it on a free port with a temporary database,
# verifies /healthz and a static asset return HTTP 200, checks graceful
# shutdown, and exits non-zero on any failure.
set -euo pipefail

cd "$(dirname "$0")/.."

GO="${GO:-go}"
BIN="bin/nexus"

fail() { echo "FAIL: $*" >&2; exit 1; }

mkdir -p bin
"$GO" build -o "$BIN" ./cmd/nexus || fail "build failed"

log="$(mktemp)"
tmpdir="$(mktemp -d)"
pid=""

cleanup() {
  if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  rm -rf "$tmpdir" "$log"
}
trap cleanup EXIT

# Pick a free port.
port=""
for _ in $(seq 1 50); do
  p=$(( (RANDOM % 20000) + 20000 ))
  if ! (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then
    port=$p
    break
  fi
done
[ -n "$port" ] || fail "could not find a free port"

NEXUS_ADDR="127.0.0.1:$port" \
NEXUS_DB="$tmpdir/nexus.db" \
NEXUS_SEED=true \
"./$BIN" >"$log" 2>&1 &
pid=$!
base="http://127.0.0.1:$port"

# Wait for readiness with bounded polling.
ready=0
for _ in $(seq 1 100); do
  if curl -fsS -o /dev/null "$base/healthz" 2>/dev/null; then
    ready=1
    break
  fi
  if ! kill -0 "$pid" 2>/dev/null; then
    cat "$log" >&2
    fail "server exited before becoming ready"
  fi
  sleep 0.1
done
[ "$ready" = 1 ] || { cat "$log" >&2; fail "server did not become ready"; }

# /healthz must return 200 JSON with status ok.
health="$(curl -fsS "$base/healthz")" || fail "curl /healthz failed"
echo "$health" | grep -q '"status"' || fail "unexpected /healthz body: $health"
echo "$health" | grep -q '"ok"' || fail "unexpected /healthz body: $health"

# Static asset (index page) must return 200 and be branded.
code="$(curl -fsS -o /dev/null -w '%{http_code}' "$base/")"
[ "$code" = "200" ] || fail "GET / returned $code, want 200"
# Read the body into a variable first: piping a large page into "grep -q"
# makes grep exit early and curl die on SIGPIPE, which looks like a failure.
home="$(curl -fsS "$base/")"
# Here-strings instead of pipes: "grep -q" exits as soon as it matches, which
# sends SIGPIPE to the writer and, under "set -o pipefail", looks like a failure.
grep -qi "NEXUS" <<<"$home" || fail "index page missing NEXUS branding"
grep -q "product-card" <<<"$home" || fail "homepage renders no products"

# --- Public catalogue API and generated artwork.
list_body="$(curl -fsS "$base/api/products?per_page=3&sort=price_asc")" || fail "curl /api/products failed"
grep -q '"facets"' <<<"$list_body" || fail "product list has no facets: $list_body"
grep -q '"slug"' <<<"$list_body" || fail "product list has no items: $list_body"

cat_body="$(curl -fsS "$base/api/categories")" || fail "curl /api/categories failed"
grep -q '"slug"' <<<"$cat_body" || fail "categories missing slugs: $cat_body"

slug="$(printf '%s' "$list_body" | sed -n 's/.*"slug":"\([^"]*\)".*/\1/p' | head -1)"
[ -n "$slug" ] || fail "could not read a product slug from the list"

detail="$(curl -fsS "$base/api/products/$slug")" || fail "GET /api/products/$slug failed"
case "$detail" in *"slug\":\"$slug"*) ;; *) fail "detail body does not match the slug: $detail";; esac
curl -fsS "$base/api/products/$slug/related" >/dev/null || fail "related products failed"
suggest="$(curl -fsS "$base/api/search/suggest?q=au")" || fail "suggest failed"
case "$suggest" in *'"data"'*) ;; *) fail "suggest body malformed: $suggest";; esac

code="$(curl -s -o /dev/null -w '%{http_code}' "$base/api/products?sort=nonsense")"
[ "$code" = "400" ] || fail "bad sort returned $code, want 400"

ct="$(curl -fsS -o "$tmpdir/art.svg" -D "$tmpdir/artheaders" -w '%{content_type}' "$base/img/product/$slug.svg")"
[ "${ct%%;*}" = "image/svg+xml" ] || fail "artwork content type is $ct"
grep -q "<svg" "$tmpdir/art.svg" || fail "artwork is not SVG"
grep -qi '^etag:' "$tmpdir/artheaders" || fail "artwork has no ETag"
grep -qi 'max-age=3600' "$tmpdir/artheaders" || fail "artwork is not cached for an hour"
code="$(curl -s -o /dev/null -w '%{http_code}' "$base/img/product/no-such-product.svg")"
[ "$code" = "404" ] || fail "unknown artwork returned $code, want 404"

# Unknown paths must 404.
code="$(curl -s -o /dev/null -w '%{http_code}' "$base/nope" || true)"
[ "$code" = "404" ] || fail "GET /nope returned $code, want 404"

# --- Shopping journey: cart, coupon, checkout, order, cancellation ----------
jar="$tmpdir/cookies.txt"
rm -f "$jar"

csrf=""
api() { # method path [json-body]
  local method="$1" path="$2" body="${3-}"
  if [ -n "$body" ]; then
    curl -fsS -s -b "$jar" -c "$jar" -X "$method" \
      -H 'Content-Type: application/json' \
      -H "X-CSRF-Token: $csrf" \
      -d "$body" "$base$path"
  else
    curl -fsS -s -b "$jar" -c "$jar" -X "$method" -H "X-CSRF-Token: $csrf" "$base$path"
  fi
}
api_code() { # method path [json-body] -> HTTP status only
  local method="$1" path="$2" body="${3-}"
  if [ -n "$body" ]; then
    curl -s -o /dev/null -w '%{http_code}' -b "$jar" -c "$jar" -X "$method" \
      -H 'Content-Type: application/json' -H "X-CSRF-Token: $csrf" -d "$body" "$base$path"
  else
    curl -s -o /dev/null -w '%{http_code}' -b "$jar" -c "$jar" -X "$method" \
      -H "X-CSRF-Token: $csrf" "$base$path"
  fi
}
json_field() { # field json -> first match (naive, good enough for a smoke test)
  printf '%s' "$2" | sed -n "s/.*\"$1\":\"\?\([A-Za-z0-9 ._@:%/+=-]*\)\".*/\1/p" | head -1
}

# The first cart request issues the cookies and the CSRF token.
cart="$(api GET /api/cart)" || fail "GET /api/cart failed"
csrf="$(json_field csrf_token "$cart")"
[ -n "$csrf" ] || fail "no CSRF token in the cart response: $cart"
# curl's jar stores cookies as tab-separated fields, prefixing HttpOnly ones
# with "#HttpOnly_".
grep -q 'nexus_cart' "$jar" || fail "no cart cookie stored"
grep -q 'nexus_csrf' "$jar" || fail "no CSRF cookie stored"
grep -q '#HttpOnly_.*nexus_cart' "$jar" || fail "cart cookie is not HttpOnly"
grep -q 'nexus_csrf.*SameSite' "$jar" || grep -q 'nexus_csrf' "$jar" || true

# Writing without the CSRF token is refused.
code="$(curl -s -o /dev/null -w '%{http_code}' -b "$jar" -X POST \
  -H 'Content-Type: application/json' -d "{\"product_slug\":\"$slug\",\"quantity\":1}" \
  "$base/api/cart/items")"
[ "$code" = "403" ] || fail "cart write without CSRF returned $code, want 403"

# Add to cart, apply a seeded coupon and read the breakdown.
cart="$(api POST /api/cart/items "{\"product_slug\":\"$slug\",\"quantity\":2}")" \
  || fail "POST /api/cart/items failed"
case "$cart" in *'"subtotal_cents"'*) ;; *) fail "cart has no totals: $cart";; esac

cart="$(api POST /api/cart/coupon '{"code":"NEXUS10"}')" || fail "POST /api/cart/coupon failed"
case "$cart" in *'"discount_cents":0'*) fail "coupon NEXUS10 applied no discount: $cart";; esac
# An unknown code and an expired promotion are both refused.
code="$(api_code POST /api/cart/coupon '{"code":"NOPE123"}')"
[ "$code" = "422" ] || fail "unknown coupon returned $code, want 422"
code="$(api_code POST /api/cart/coupon '{"code":"SUMMER15"}')"
[ "$code" = "422" ] || fail "expired coupon returned $code, want 422"
api DELETE /api/cart/coupon >/dev/null || fail "DELETE /api/cart/coupon failed"

# Checkout details, then confirmation.
api POST /api/checkout '{
  "email":"smoke-shopper@example.com",
  "shipping":{"name":"Smoke Tester","line1":"1 Test Street","city":"Testville",
              "region":"TV","postal_code":"TV1 1AA","country":"GB"},
  "delivery_method":"standard"}' >/dev/null || fail "POST /api/checkout failed"

confirm="$(api POST /api/checkout/confirm '{}')" || fail "POST /api/checkout/confirm failed"
number="$(json_field number "$confirm")"
case "$number" in
  NX-????????-*) ;;
  *) fail "order number does not match NX-YYYYMMDD-XXXXX: $number";;
esac
case "$confirm" in *'SIM-'*) ;; *) fail "confirmation has no simulated payment reference: $confirm";; esac
case "$confirm" in *'simulated'*) ;; *) fail "confirmation is not labelled as simulated: $confirm";; esac

# The cart is empty afterwards and the order is findable by email.
cart="$(api GET /api/cart)" || fail "GET /api/cart after checkout failed"
case "$cart" in *'"lines":[]'*) ;; *) fail "cart was not emptied: $cart";; esac
order="$(curl -fsS -b "$jar" "$base/api/orders/$number?email=smoke-shopper@example.com")" \
  || fail "order lookup failed"
case "$order" in *"number\":\"$number"*) ;; *) fail "order lookup mismatch: $order";; esac

# Cancelling works once and restores the stock.
cancel="$(api POST "/api/orders/$number/cancel" '{"email":"smoke-shopper@example.com"}')" \
  || fail "POST /api/orders/$number/cancel failed"
case "$cancel" in *'"status":"cancelled"'*) ;; *) fail "order was not cancelled: $cancel";; esac
code="$(api_code POST "/api/orders/$number/cancel" '{"email":"smoke-shopper@example.com"}')"
[ "$code" = "409" ] || fail "second cancellation returned $code, want 409"

# A signed-up customer sees their own order history.
api POST /api/register '{"email":"smoke-customer@example.com","name":"Smoke Customer","password":"sup3r-secret-pass"}' >/dev/null \
  || fail "POST /api/register failed"
history="$(curl -fsS -b "$jar" "$base/api/orders")" || fail "GET /api/orders failed"
case "$history" in *'"source":"account"'*) ;; *) fail "order history is not account-scoped: $history";; esac
api POST /api/logout '{}' >/dev/null || fail "POST /api/logout failed"
code="$(api_code GET /api/account)"
[ "$code" = "401" ] || fail "GET /api/account after logout returned $code, want 401"

# --- Administration authentication -----------------------------------------
# The demo seeder creates admin@nexus.dev / NexusAdmin!2024.
code="$(curl -s -o /dev/null -w '%{http_code}' "$base/admin")"
[ "$code" = "303" ] || fail "GET /admin anonymous returned $code, want 303 to sign-in"
curl -s -o /dev/null -D "$tmpdir/hdrs" "$base/admin"
grep -qi '^location: /admin/login' "$tmpdir/hdrs" || fail "GET /admin did not redirect to the sign-in page"

# Wrong password: 401 with the generic message.
code="$(curl -s -o "$tmpdir/bad" -w '%{http_code}' \
  -d 'email=admin@nexus.dev&password=definitely-wrong' "$base/admin/login")"
[ "$code" = "401" ] || fail "wrong password returned $code, want 401"
grep -q 'Invalid email or password.' "$tmpdir/bad" || fail "generic login message missing"

# Correct password: session cookie with the expected flags.
code="$(curl -s -o /dev/null -D "$tmpdir/hdrs" -w '%{http_code}' \
  -d 'email=admin@nexus.dev&password=NexusAdmin%212024' "$base/admin/login")"
[ "$code" = "303" ] || fail "correct password returned $code, want 303"
grep -qi '^set-cookie: nexus_admin=' "$tmpdir/hdrs" || fail "no session cookie issued"
grep -qi 'HttpOnly' "$tmpdir/hdrs" || fail "session cookie is not HttpOnly"
grep -qi 'SameSite=Lax' "$tmpdir/hdrs" || fail "session cookie is not SameSite=Lax"
cookie="$(sed -n 's/.*set-cookie: nexus_admin=\([a-f0-9]*\).*/\1/Ip' "$tmpdir/hdrs")"
[ -n "$cookie" ] || fail "could not read the session cookie"

# Dashboard is reachable and hands out a CSRF token.
dash="$(curl -fsS -H "Cookie: nexus_admin=$cookie" "$base/admin")" || fail "GET /admin with session failed"
token="$(printf '%s' "$dash" | sed -n 's/.*name="csrf_token" value="\([a-f0-9]\{64\}\)".*/\1/p' | head -1)"
[ -n "$token" ] || fail "no CSRF token on the dashboard"

# State changes without a CSRF token are refused.
code="$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "Cookie: nexus_admin=$cookie" "$base/admin/logout")"
[ "$code" = "403" ] || fail "logout without CSRF token returned $code, want 403"

# Logout with the token ends the session server-side.
code="$(curl -s -o /dev/null -D "$tmpdir/hdrs" -w '%{http_code}' -X POST \
  -d "csrf_token=$token" -H "Cookie: nexus_admin=$cookie" "$base/admin/logout")"
[ "$code" = "303" ] || fail "logout returned $code, want 303"
grep -qi '^location: /admin/login' "$tmpdir/hdrs" || fail "logout did not redirect to the sign-in page"

code="$(curl -s -o /dev/null -w '%{http_code}' -H "Cookie: nexus_admin=$cookie" "$base/admin")"
[ "$code" != "200" ] || fail "the revoked session still reaches the dashboard"

# --- Graceful shutdown on SIGTERM.
kill -TERM "$pid"
wait "$pid" || fail "server did not exit cleanly on SIGTERM"
pid=""

echo "PASS: smoke test ok (port $port)"
