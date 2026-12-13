#!/usr/bin/env bash
# Real purchase journey over plain form posts against a temp copy of the DB.
set -uo pipefail
ROOT=/var/lib/freehand-agent/workspace/NEXUS-1797020813
WORK=$ROOT/work
DB=$WORK/journey.db
rm -f "$DB" "$WORK/journey.log"
cp "$ROOT/data/nexus.db" "$DB"
PORT=$(( (RANDOM % 2000) + 21000 ))
BASE="http://127.0.0.1:$PORT"
JAR=$WORK/journey.jar
rm -f "$JAR"

"$ROOT/bin/nexus" serve -addr "127.0.0.1:$PORT" -db "$DB" -no-browser >"$WORK/journey.log" 2>&1 &
SRV=$!
trap 'kill "$SRV" 2>/dev/null; wait "$SRV" 2>/dev/null' EXIT
for i in $(seq 1 60); do curl -sf -o /dev/null "$BASE/healthz" && break; sleep 0.25; done

req() { # req METHOD PATH [data...]
  local m=$1 p=$2; shift 2
  curl -s -b "$JAR" -c "$JAR" -X "$m" "$BASE$p" "$@"
}
tok() { grep -oP 'name="csrf_token" value="\K[a-f0-9]+' | head -1; }
code() { curl -s -o /dev/null -w '%{http_code}' -b "$JAR" -c "$JAR" "$@"; }

echo "== baseline stock =="
sqlite3 "$DB" "SELECT p.slug, p.stock, im.quantity, im.stock_before, im.stock_after, im.reason
  FROM inventory_movements im JOIN products p ON p.id=im.product_id
  WHERE p.slug IN ('aurora-floor-lamp','kestrel-task-stool','halcyon-linen-throw')
  ORDER BY im.id;" 2>/dev/null || python3 - "$DB" <<'PY'
import sqlite3,sys
c=sqlite3.connect(sys.argv[1])
for r in c.execute("SELECT p.slug,p.stock FROM products p WHERE p.slug IN ('aurora-floor-lamp','kestrel-task-stool','halcyon-linen-throw')"):
    print(r)
for r in c.execute("SELECT im.id,im.product_id,im.quantity,im.stock_before,im.stock_after,im.reason,im.created_at FROM inventory_movements im ORDER BY im.id DESC LIMIT 5"):
    print(r)
PY

echo
echo "== 1. cold GET / (no cookies): card markup token presence =="
req GET / > "$WORK/j-home.html"
echo "   data-csrf on body: $(grep -oP 'data-csrf="\K[^"]*' "$WORK/j-home.html" | head -1 | cut -c1-12)"
echo "   card csrf_token fields: $(grep -c 'name="csrf_token"' "$WORK/j-home.html")"

echo
echo "== 2. GET /api/cart (what app.js does on every page load) =="
req GET /api/cart -H 'accept: application/json' | head -c 200; echo
echo "   cookies now: $(grep -c nexus_ "$JAR" || true)"

echo
echo "== 3. card Add from the page rendered in step 1 (NO token in the form) =="
CSRF=$(grep -oP 'name="nexus_cart\s+\K[^;]+' "$JAR" | head -1)
curl -s -o /dev/null -w '   -> %{http_code} %{redirect_url}\n' -b "$JAR" -c "$JAR" -X POST "$BASE/cart/add" \
  --data-urlencode "product_slug=aurora-floor-lamp" --data-urlencode "quantity=1" --data-urlencode "next=stay"

echo
echo "== 4. product page Add (fresh page render, token present) =="
req GET /p/aurora-floor-lamp > "$WORK/j-p.html"
T=$(tok < "$WORK/j-p.html")
echo "   token on product page: ${T:0:12}…"
curl -s -o /dev/null -w '   add  -> %{http_code} %{redirect_url}\n' -b "$JAR" -c "$JAR" -X POST "$BASE/cart/add" \
  --data-urlencode "product_slug=aurora-floor-lamp" --data-urlencode "quantity=2" --data-urlencode "csrf_token=$T" --data-urlencode "next=stay"

echo
echo "== 5. cart page: token, lines, totals =="
req GET /cart > "$WORK/j-cart.html"
T=$(tok < "$WORK/j-cart.html")
echo "   token on cart page: ${T:0:12}…"
grep -oP 'data-cart-line="\d+"' "$WORK/j-cart.html" | sort -u | sed 's/^/   line /'
grep -oP '(?<=<dt)[^<]+|(?<=basket__total)[^<]*' "$WORK/j-cart.html" | head -0
python3 - "$WORK/j-cart.html" <<'PY'
import re,sys
h=open(sys.argv[1]).read()
for m in re.finditer(r'basket__(?:subtotal|shipping|discount|total)[^>]*>\s*([^<]{1,20})<', h):
    print('   ', m.group(0)[:80].replace('\n',' '))
PY

echo
echo "== 6. coupon =="
for c in WELCOME10 NEXUS5 FREESHIP; do
  curl -s -o /dev/null -w "   $c -> %{http_code} %{redirect_url}\n" -b "$JAR" -c "$JAR" -X POST "$BASE/cart/coupon" \
    --data-urlencode "code=$c" --data-urlencode "csrf_token=$T"
done

echo
echo "== 7. quantity update + remove =="
LID=$(grep -oP 'name="line_id" value="\K[^"]+' "$WORK/j-cart.html" | head -1)
echo "   line_id=$LID"
curl -s -o /dev/null -w '   update qty=1 -> %{http_code} %{redirect_url}\n' -b "$JAR" -c "$JAR" -X POST "$BASE/cart/update" \
  --data-urlencode "line_id=$LID" --data-urlencode "quantity=1" --data-urlencode "csrf_token=$T"
req GET /cart > "$WORK/j-cart2.html"
echo "   lines after update: $(grep -c 'data-cart-line=' "$WORK/j-cart2.html")"
L2=$(grep -oP 'name="line_id" value="\K[^"]+' "$WORK/j-cart2.html" | head -1)
curl -s -o /dev/null -w '   remove -> %{http_code} %{redirect_url}\n' -b "$JAR" -c "$JAR" -X POST "$BASE/cart/remove" \
  --data-urlencode "line_id=$L2" --data-urlencode "csrf_token=$T"

echo
echo "== 8. delivery method =="
req GET /cart > "$WORK/j-cart3.html"
T=$(tok < "$WORK/j-cart3.html")
for m in standard express; do
  curl -s -o /dev/null -w "   $m -> %{http_code} %{redirect_url}\n" -b "$JAR" -c "$JAR" -X POST "$BASE/cart/delivery" \
    --data-urlencode "method=$m" --data-urlencode "csrf_token=$T"
done

echo
echo "== 9. checkout =="
req GET /checkout > "$WORK/j-co.html"
T=$(tok < "$WORK/j-co.html")
echo "   token: ${T:0:12}…"
STOCK_BEFORE=$(python3 -c "
import sqlite3;c=sqlite3.connect('$DB')
print(c.execute(\"SELECT stock FROM products WHERE slug='aurora-floor-lamp'\").fetchone()[0])")
echo "   aurora-floor-lamp stock before: $STOCK_BEFORE"
curl -s -o /dev/null -w '   submit -> %{http_code} %{redirect_url}\n' -b "$JAR" -c "$JAR" -X POST "$BASE/checkout" \
  --data-urlencode "csrf_token=$T" \
  --data-urlencode "email=journey@example.com" \
  --data-urlencode "name=Journey Tester" \
  --data-urlencode "line1=12 Test Way" \
  --data-urlencode "city=Bristol" --data-urlencode "region=Avon" \
  --data-urlencode "postal_code=BS1 4TA" --data-urlencode "country=GB" \
  --data-urlencode "phone=0117 555 0101" \
  --data-urlencode "delivery_method=standard" --data-urlencode "notes=Leave with neighbour"

echo
echo "== 10. order confirmation =="
req GET "/order/NEX-$(python3 -c "
import sqlite3;c=sqlite3.connect('$DB')
print(c.execute('SELECT number FROM orders ORDER BY id DESC LIMIT 1').fetchone()[0].split('-')[1])")" > "$WORK/j-conf.html" 2>/dev/null
NUM=$(python3 -c "
import sqlite3;c=sqlite3.connect('$DB')
r=c.execute('SELECT number FROM orders ORDER BY id DESC LIMIT 1').fetchone()
print(r[0] if r else 'NONE')")
echo "   order number: $NUM"
req GET "/order/$NUM" > "$WORK/j-conf.html"
echo "   confirmation status: $(grep -oP '<h1[^>]*>\K[^<]+' "$WORK/j-conf.html" | head -1)"
echo "   lines on confirmation: $(grep -c 'conf__\|order-line' "$WORK/j-conf.html")"

echo
echo "== 11. order lookup by number and by email =="
curl -s -o /dev/null -w '   GET /order/{num}      -> %{http_code}\n' -b "$JAR" "$BASE/order/$NUM"
curl -s -o /dev/null -w '   GET /order?number=    -> %{http_code} %{redirect_url}\n' -b "$JAR" "$BASE/order?number=$NUM"
curl -s -o /dev/null -w '   GET /order?email=     -> %{http_code} %{redirect_url}\n' -b "$JAR" "$BASE/order?email=journey@example.com"
curl -s -o /dev/null -w '   GET /order?bogus      -> %{http_code} %{redirect_url}\n' -b "$JAR" "$BASE/order?email=nobody@example.com"

echo
echo "== 12. stock + ledger after the order =="
python3 - "$DB" <<PY
import sqlite3
c=sqlite3.connect("$DB")
print("   aurora-floor-lamp stock after:", c.execute("SELECT stock FROM products WHERE slug='aurora-floor-lamp'").fetchone()[0])
print("   ordered qty:", c.execute("SELECT SUM(oi.quantity) FROM order_items oi JOIN orders o ON o.id=oi.order_id WHERE o.number='$NUM'").fetchone()[0])
for r in c.execute("""SELECT im.id,p.slug,im.quantity,im.stock_before,im.stock_after,im.reason,im.created_at
  FROM inventory_movements im JOIN products p ON p.id=im.product_id ORDER BY im.id DESC LIMIT 5"""):
    print("   movement:", r)
for r in c.execute("SELECT number,status,total_cents,coupon_code,delivery_method,email FROM orders ORDER BY id DESC LIMIT 3"):
    print("   order:", r)
PY
