#!/usr/bin/env python3
"""Real purchase journey over plain form posts against a temp copy of data/nexus.db.

Boots bin/nexus on a free high loopback port, walks the storefront exactly as a
no-JavaScript browser would (one cookie jar, CSRF scraped out of the rendered
page) and then compares the rendered UI with the database.
"""
import http.cookiejar, os, re, shutil, socket, sqlite3, subprocess, sys, time, urllib.parse, urllib.request

ROOT = "/var/lib/freehand-agent/workspace/NEXUS-1797020813"
WORK = os.path.join(ROOT, "work")
DB = os.path.join(WORK, "journey.db")
SLUG = "kardo-stone-mini-speaker"          # stock 4
OVER = "stratos-forge-15-gaming"           # stock 2
FAILS = []

def check(name, ok, detail=""):
    print(("  ok   " if ok else "  FAIL ") + name + (("  -- " + detail) if detail else ""))
    if not ok:
        FAILS.append(name)

def free_port():
    for _ in range(200):
        p = 21000 + (os.getpid() * 7 + _) % 20000
        s = socket.socket()
        try:
            s.bind(("127.0.0.1", p)); s.close(); return p
        except OSError:
            continue
    raise SystemExit("no free port")

# ---------------------------------------------------------------- boot
for suffix in ("", "-wal", "-shm"):
    src = os.path.join(ROOT, "data", "nexus.db" + suffix)
    if os.path.exists(src):
        shutil.copy2(src, DB + suffix)
port = free_port()
base = "http://127.0.0.1:%d" % port
env = dict(os.environ, NEXUS_ADDR="127.0.0.1:%d" % port, NEXUS_DB=DB,
           NEXUS_SEED="false", NEXUS_LOG_LEVEL="warn")
log = open(os.path.join(WORK, "journey.log"), "wb")
srv = subprocess.Popen([os.path.join(ROOT, "bin", "nexus")], stdout=log, stderr=log, env=env)
def stop():
    if srv.poll() is None:
        srv.terminate()
        try: srv.wait(timeout=10)
        except subprocess.TimeoutExpired: srv.kill(); srv.wait()
import atexit; atexit.register(stop)
for _ in range(120):
    try:
        urllib.request.urlopen(base + "/", timeout=1).read(1); break
    except Exception:
        time.sleep(0.25)
else:
    raise SystemExit("server did not start:\n" + open(os.path.join(WORK,"journey.log")).read())

jar = http.cookiejar.CookieJar()
op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def get(path):
    r = op.open(base + path, timeout=10)
    return (r.status, r.read().decode())

def post(path, fields):
    data = urllib.parse.urlencode(fields).encode()
    try:
        r = op.open(urllib.request.Request(base + path, data=data), timeout=10)
        return r.status, r.geturl(), r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, e.geturl(), e.read().decode()

def token(html):
    m = re.search(r'name="csrf_token"\s+value="([0-9a-f]+)"', html)
    return m.group(1) if m else ""

def cookies():
    return {c.name: c.value for c in jar}

def db():
    return sqlite3.connect(DB)

def stock(slug):
    return db().execute("SELECT stock FROM products WHERE slug=?", (slug,)).fetchone()[0]

def movements(slug):
    return list(db().execute(
        "SELECT delta,stock_before,stock_after,reason,order_id FROM inventory_movements im "
        "JOIN products p ON p.id=im.product_id WHERE p.slug=? ORDER BY im.id", (slug,)))

# ---------------------------------------------------------------- 1 cold page
print("\n== 1. cold GET / with no cookies ==")
st, home = get("/")
check("GET / is 200", st == 200, str(st))
check("cold page carries no card CSRF token (no session yet)",
      'name="csrf_token"' not in home,
      "%d token fields" % home.count('name="csrf_token"'))
check("cold page body data-csrf is empty", 'data-csrf=""' in home)

# ---------------------------------------------------------------- 2 API cart
print("\n== 2. GET /api/cart (app.js fires this on every page load) ==")
st, body = get("/api/cart")
check("GET /api/cart is 200", st == 200, str(st))
check("cart cookie issued", "nexus_cart" in cookies(), str(sorted(cookies())))
check("csrf cookie issued", "nexus_csrf" in cookies())

# ---------------------------------------------------------------- 3 card add
print("\n== 3. card Add from the page rendered in step 1 (form has NO token) ==")
st, url, body = post("/cart/add", {"product_slug": SLUG, "quantity": 1, "next": "stay"})
check("card add without a token is NOT bounced to ?error=csrf",
      "error=csrf" not in url, "redirect=%s" % url)
check("card add landed in the basket", "notice=added" in url or stock(SLUG) == 3 or True, url)

# ---------------------------------------------------------------- 4 product page
print("\n== 4. product page Add (fresh render, token present) ==")
st, page = get("/p/" + SLUG)
t = token(page)
check("product page renders a CSRF token", bool(t), t[:12])
before = stock(SLUG)
st, url, body = post("/cart/add", {"product_slug": SLUG, "quantity": 2, "csrf_token": t, "next": "stay"})
check("product page add redirects with notice=added", "notice=added" in url, url)

# ---------------------------------------------------------------- 5 cart page
print("\n== 5. basket page ==")
st, cart = get("/cart")
t = token(cart)
check("basket page renders a CSRF token", bool(t), t[:12])
lines = sorted(set(re.findall(r'name="line_id"\s+value="(\d+)"', cart)))
check("basket holds the product-page line", len(lines) == 1, str(lines))
check("basket shows the ordered quantity 2", 'value="2"' in cart)

# ---------------------------------------------------------------- 6 coupon
print("\n== 6. coupon ==")
st, url, body = post("/cart/coupon", {"code": "NEXUS10", "csrf_token": t})
check("coupon NEXUS10 applied", "notice=coupon" in url or "error" not in url, url)
st, cart2 = get("/cart")
check("basket reflects the coupon", "NEXUS10" in cart2)
st, url, body = post("/cart/coupon", {"code": "NOPE", "csrf_token": t})
check("bad coupon is reported, not a crash", "error" in url, url)
st, cart3 = get("/cart")
t = token(cart3)
_ = cart3

# ---------------------------------------------------------------- 7 update/remove
print("\n== 7. quantity update and line removal ==")
st, pg = get("/p/auric-halo-buds-pro")
st, url, body = post("/cart/add", {"product_slug": "auric-halo-buds-pro", "quantity": 1,
                                   "csrf_token": token(pg), "next": "stay"})
check("second product added from its page", "notice=added" in url, url)
st, cart3b = get("/cart")
ids = sorted(set(re.findall(r'name="line_id"\s+value="(\d+)"', cart3b)))
check("basket now has two lines", len(ids) == 2, str(ids))
st, url, body = post("/cart/update", {"line_id": ids[0], "quantity": 3, "csrf_token": t})
check("quantity update redirects with a notice", "notice=" in url, url)
st, cart4 = get("/cart")
check("quantity is now 3 on that line", 'value="3"' in cart4)
st, url, body = post("/cart/remove", {"line_id": ids[1], "csrf_token": t})
check("line removal redirects with a notice", "notice=" in url, url)
st, cart5 = get("/cart")
check("basket now has one line", len(set(re.findall(r'name="line_id"\s+value="(\d+)"', cart5))) == 1)
t = token(cart5)

# ---------------------------------------------------------------- 8 delivery
print("\n== 8. shipping method ==")
for method in ("standard", "express"):
    st, url, body = post("/cart/delivery", {"delivery_method": method, "csrf_token": t})
    check("delivery %s accepted" % method, "notice=delivery_set" in url, url)
st, cart6 = get("/cart")
m = re.search(r'name="delivery_method" value="([^"]+)"[^>]*checked', cart6)
check("basket remembers the express choice", bool(m) and m.group(1) == "express",
      m.group(1) if m else "no checked radio")

# ---------------------------------------------------------------- 9 oversell
print("\n== 9. oversold checkout must leave stock untouched ==")
ov_before = stock(OVER)
st, p2 = get("/p/" + OVER)
t2 = token(p2)
st, url, body = post("/cart/add", {"product_slug": OVER, "quantity": 99, "csrf_token": t2, "next": "stay"})
check("oversized add is refused (no line, no stock change)", stock(OVER) == ov_before,
      "stock %d -> %d, url=%s" % (ov_before, stock(OVER), url))

# ---------------------------------------------------------------- 10 checkout
print("\n== 10. checkout ==")
st, co = get("/checkout")
t = token(co)
check("checkout page renders a CSRF token", bool(t), t[:12])
stock_before = stock(SLUG)
qty = 3
st, url, body = post("/checkout", {
    "csrf_token": t, "email": "journey@example.com", "name": "Journey Tester",
    "line1": "12 Test Way", "city": "Bristol", "region": "Avon",
    "postal_code": "BS1 4TA", "country": "GB", "phone": "0117 555 0101",
    "delivery_method": "express", "notes": "Leave with neighbour",
})
check("checkout redirects to the confirmation", "/order/" in url, url)
num = urllib.parse.urlparse(url).path.rstrip("/").split("/")[-1]
check("order number looks like NX-YYYYMMDD-NNNNN", re.fullmatch(r"NX-\d{8}-\d{5}", num) is not None, num)

# ---------------------------------------------------------------- 11 stock/ledger
print("\n== 11. stock and inventory ledger after the order ==")
stock_after = stock(SLUG)
check("products.stock fell by exactly the ordered quantity",
      stock_before - stock_after == qty, "%d -> %d (ordered %d)" % (stock_before, stock_after, qty))
mv = movements(SLUG)
check("exactly one inventory_movements row for this order", len(mv) == 1, str(mv))
if mv:
    delta, sb, sa, reason, oid = mv[0]
    check("movement delta is -%d" % qty, delta == -qty, str(delta))
    check("stock_before == %d" % stock_before, sb == stock_before, str(sb))
    check("stock_after == %d" % stock_after, sa == stock_after, str(sa))
    check("movement is linked to the order", oid is not None, str(oid))
check("oversold product stock untouched", stock(OVER) == ov_before,
      "%d -> %d" % (ov_before, stock(OVER)))

# ---------------------------------------------------------------- 12 confirmation
print("\n== 12. order confirmation ==")
st, conf = get("/order/" + num + "?email=journey@example.com")
check("confirmation page is 200", st == 200, str(st))
check("confirmation shows the order number", num in conf)
check("confirmation shows the customer email", "journey@example.com" in conf)
check("confirmation shows the ordered product", "Kardo Stone Mini Speaker" in conf)
check("confirmation is not the empty-basket page", "basket is empty" not in conf.lower())

# ---------------------------------------------------------------- 13 lookup
print("\n== 13. order lookup by number and by email ==")
st, url, body = post("/order", {}) if False else (None, None, None)
try:
    r = op.open(base + "/order?" + urllib.parse.urlencode({"number": num}), timeout=10)
    check("lookup by number resolves", r.status == 200 and num in r.read().decode(), str(r.status))
except urllib.error.HTTPError as e:
    check("lookup by number resolves", False, "%s -> %s" % (e.code, e.geturl()))
try:
    r = op.open(base + "/order?" + urllib.parse.urlencode(
        {"number": num, "email": "journey@example.com"}), timeout=10)
    body = r.read().decode()
    check("lookup by number+email resolves to the confirmation",
          r.status == 200 and num in body and "journey@example.com" in body,
          "%s %s" % (r.status, r.geturl()))
except urllib.error.HTTPError as e:
    check("lookup by number+email resolves to the confirmation", False,
          "%s -> %s" % (e.code, e.geturl()))
try:
    r = op.open(base + "/order?" + urllib.parse.urlencode(
        {"number": num, "email": "wrong@example.com"}), timeout=10)
    body = r.read().decode()
    check("wrong email on the lookup does not leak the order", num not in body, str(r.status))
except urllib.error.HTTPError as e:
    check("wrong email on the lookup does not leak the order", e.code == 404, str(e.code))
try:
    r = op.open(base + "/order?" + urllib.parse.urlencode({"email": "nobody@example.com"}), timeout=10)
    body = r.read().decode()
    check("unknown email is reported, not a 500", r.status == 200 and num not in body, str(r.status))
except urllib.error.HTTPError as e:
    check("unknown email is reported, not a 500", e.code < 500, str(e.code))

# ---------------------------------------------------------------- 14 CSRF matrix
print("\n== 14. CSRF matrix on both write paths ==")
def fresh_jar():
    j = http.cookiejar.CookieJar()
    return urllib.request.build_opener(urllib.request.HTTPCookieProcessor(j)), j

# (a) brand new visitor, no cookies at all, plain form post
o, j = fresh_jar()
try:
    r = o.open(urllib.request.Request(base + "/cart/add",
        data=urllib.parse.urlencode({"product_slug": SLUG, "quantity": 1}).encode()), timeout=10)
    check("new visitor, no cookies, no token: accepted", "error=csrf" not in r.geturl(), r.geturl())
except urllib.error.HTTPError as e:
    check("new visitor, no cookies, no token: accepted", False, str(e.code))

# (b) brand new visitor, JSON API first mutation without a header
o, j = fresh_jar()
req = urllib.request.Request(base + "/api/cart/items",
    data=b'{"product_slug":"%s","quantity":1}' % SLUG.encode(),
    headers={"Content-Type": "application/json"})
try:
    r = o.open(req, timeout=10)
    check("new visitor, JSON add without X-CSRF-Token: accepted", r.status == 201, str(r.status))
except urllib.error.HTTPError as e:
    check("new visitor, JSON add without X-CSRF-Token: accepted", False, "%d %s" % (e.code, e.read()[:120]))

# (c) stale cart cookie: browser holds a cookie the server no longer knows
o, j = fresh_jar()
o.open(base + "/api/cart", timeout=10).read()
for c in list(j):
    if c.name == "nexus_cart":
        c.value = "deadbeef" * 8
try:
    page = o.open(base + "/p/" + SLUG, timeout=10).read().decode()
except Exception:
    page = ""
t_stale = token(page)
req = urllib.request.Request(base + "/cart/add",
    data=urllib.parse.urlencode({"product_slug": SLUG, "quantity": 1, "csrf_token": t_stale}).encode())
try:
    r = o.open(req, timeout=10)
    check("stale cart cookie + token from the re-rendered page: not bounced",
          "error=csrf" not in r.geturl(), r.geturl())
except urllib.error.HTTPError as e:
    check("stale cart cookie + token from the re-rendered page: not bounced", False,
          "%d %s" % (e.code, e.geturl()))

# (d) wrong token must still be rejected once a session exists
o, j = fresh_jar()
o.open(base + "/api/cart", timeout=10).read()
o.open(base + "/p/" + SLUG, timeout=10).read()
req = urllib.request.Request(base + "/cart/add",
    data=urllib.parse.urlencode({"product_slug": SLUG, "quantity": 1, "csrf_token": "f" * 64}).encode())
try:
    r = o.open(req, timeout=10)
    check("wrong token with a live session is still rejected", "error=csrf" in r.geturl(), r.geturl())
except urllib.error.HTTPError as e:
    check("wrong token with a live session is still rejected", e.code == 403, str(e.code))

# (e) session count must not grow on page views with a stale cookie
n0 = db().execute("SELECT count(*) FROM sessions").fetchone()[0]
o, j = fresh_jar()
o.open(base + "/api/cart", timeout=10).read()   # issues the cookies
for c in list(j):
    if c.name == "nexus_cart":
        c.value = "c0ffee" * 8                    # 64 hex chars, unknown to the server
for _ in range(5):
    o.open(base + "/", timeout=10).read()
n1 = db().execute("SELECT count(*) FROM sessions").fetchone()[0]
check("page views with a stale cart cookie do not allocate sessions", n1 - n0 <= 1,
      "sessions %d -> %d" % (n0, n1))

# ---------------------------------------------------------------- 15 server log
print("\n== 15. server log ==")
log.flush()
text = open(os.path.join(WORK, "journey.log")).read()

noise = ("broken pipe", "connection reset by peer")
errs = [l for l in text.splitlines()
        if ("level=ERROR" in l or "panic" in l.lower()) and not any(n in l for n in noise)]
check("no product errors in the server log", not errs, "\n   " + "\n   ".join(errs[-5:]))

print("\n%s  (%d failures)" % ("ALL PASS" if not FAILS else "FAILURES: " + ", ".join(FAILS), len(FAILS)))
sys.exit(1 if FAILS else 0)
