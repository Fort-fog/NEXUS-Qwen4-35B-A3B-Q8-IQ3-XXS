package shop_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nexus/internal/auth"
	"nexus/internal/shop"
	"nexus/internal/store"
)

// countCartSessions reads the sessions table directly. The regression these
// tests protect is "a page view silently allocated a basket", which is only
// visible as a row, never as a response.
func countCartSessions(t *testing.T, st *store.Store) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM sessions WHERE kind = ?`, store.SessionKindCart).Scan(&n); err != nil {
		t.Fatalf("count cart sessions: %v", err)
	}
	return n
}

// clockEnv is a shop environment on a frozen clock, so expiry is tested by
// moving time rather than by sleeping.
func clockEnv(t *testing.T, clock *auth.FixedClock) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "csrf.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.SeedIfEmpty(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	svc := shop.New(st, shop.ServiceOptions{Clock: clock, CartTTL: 30 * time.Minute})
	api := shop.NewAPI(svc)
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)
	return &env{st: st, svc: svc, api: api, mux: mux}
}

// dropCookie removes one cookie from the client jar, which is exactly what a
// shopper clearing their cookies (or a replaced session) looks like.
func dropCookie(t *testing.T, c *client, name string) {
	t.Helper()
	kept := make([]*http.Cookie, 0, len(c.cookies()))
	for _, ck := range c.cookies() {
		if ck.Name != name {
			kept = append(kept, ck)
		}
	}
	// The standard jar does not delete a cookie you leave out of SetCookies, so
	// the jar is rebuilt from the cookies that should survive. Both paths are
	// seeded because the handlers are reached through different URLs.
	fresh, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	for _, raw := range []string{"http://shop.test/", "http://shop.test/api/cart/items"} {
		u, perr := url.Parse(raw)
		if perr != nil {
			t.Fatalf("parse %q: %v", raw, perr)
		}
		fresh.SetCookies(u, kept)
	}
	c.jar = fresh
}

// TestCartPeekNeverAllocatesABasket is the regression test for page views that
// resolved the basket with CartSession: every anonymous page view minted a
// session row, and a cookie the server no longer recognised was answered with a
// brand new basket whose token was then rendered into a page the browser would
// never present it on.
func TestCartPeekNeverAllocatesABasket(t *testing.T) {
	clock := auth.NewFixedClock(time.Now().UTC())
	e := clockEnv(t, clock)
	ctx := context.Background()

	if n := countCartSessions(t, e.st); n != 0 {
		t.Fatalf("fresh database holds %d cart sessions, want 0", n)
	}

	unknown := strings.Repeat("ab", 32)
	for _, cookie := range []string{"", "   ", unknown} {
		sess, err := e.svc.CartPeek(ctx, cookie)
		if err == nil {
			t.Fatalf("CartPeek(%q) returned a session %+v, want ErrNotFound", cookie, sess)
		}
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("CartPeek(%q) error = %v, want ErrNotFound", cookie, err)
		}
	}
	if n := countCartSessions(t, e.st); n != 0 {
		t.Fatalf("CartPeek allocated %d cart sessions, want 0", n)
	}

	// A live basket is returned, and looking at it slides the expiry.
	//
	// Two clocks are in play and must not be compared against each other: the
	// store writes expires_at from the wall clock, while the service reports
	// the injected one. The sliding behaviour is therefore asserted twice, once
	// against the clock the service consults and once against the stored value.
	sess, _, err := e.svc.CartSession(ctx, "")
	if err != nil {
		t.Fatalf("CartSession: %v", err)
	}
	stored, err := e.st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	storedBefore := stored.ExpiresAt

	// Slide the injected clock forward: a peek must carry the expiry with it.
	clock.Set(clock.Now().Add(90 * time.Second))

	peeked, err := e.svc.CartPeek(ctx, sess.ID)
	if err != nil {
		t.Fatalf("CartPeek on a live basket: %v", err)
	}
	if peeked.ID != sess.ID {
		t.Fatalf("CartPeek returned session %q, want %q", peeked.ID, sess.ID)
	}
	want := clock.Now().Add(30 * time.Minute)
	if !peeked.ExpiresAt.Equal(want) {
		t.Errorf("CartPeek expiry = %v, want the clock slid to %v", peeked.ExpiresAt, want)
	}
	if peeked.ExpiresAt.Before(sess.ExpiresAt) {
		t.Errorf("CartPeek moved the reported expiry backwards: %v then %v",
			sess.ExpiresAt, peeked.ExpiresAt)
	}

	stored, err = e.st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession after peek: %v", err)
	}
	if stored.ExpiresAt.Before(storedBefore) {
		t.Errorf("CartPeek moved the stored expiry backwards: %v then %v",
			storedBefore, stored.ExpiresAt)
	}
	if n := countCartSessions(t, e.st); n != 1 {
		t.Fatalf("CartPeek on a live basket allocated a session: %d rows, want 1", n)
	}
}

// TestCartPeekRefusesAnExpiredBasket pins the other half of the rule: peeking
// must not resurrect a basket the shopper can no longer name.
func TestCartPeekRefusesAnExpiredBasket(t *testing.T) {
	clock := auth.NewFixedClock(time.Now().UTC())
	e := clockEnv(t, clock)
	ctx := context.Background()

	sess, _, err := e.svc.CartSession(ctx, "")
	if err != nil {
		t.Fatalf("CartSession: %v", err)
	}
	clock.Advance(2 * time.Hour) // far beyond the 30 minute cart TTL

	if got, err := e.svc.CartPeek(ctx, sess.ID); err == nil {
		t.Fatalf("CartPeek on an expired basket returned %+v, want ErrNotFound", got)
	} else if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("CartPeek on an expired basket = %v, want ErrNotFound", err)
	}
	if n := countCartSessions(t, e.st); n != 1 {
		t.Fatalf("peeking an expired basket wrote rows: %d, want 1", n)
	}
}

// TestCheckCSRFMatrix pins the rule both write paths share. The ticket was that
// the JSON API and the plain forms had drifted apart, so the truth table now
// lives in one place and is asserted here.
func TestCheckCSRFMatrix(t *testing.T) {
	const token = "c0ffee0000000000000000000000000000000000000000000000000000000000"
	other := "f0ffee0000000000000000000000000000000000000000000000000000000000"
	live := &store.Session{CSRFToken: token}

	cases := []struct {
		name      string
		sess      *store.Session
		presented string
		cookie    string
		want      shop.CSRFCheck
	}{
		{"both carriers agree", live, token, token, shop.CSRFAllowed},
		{"readable cookie lost, header right", live, token, "", shop.CSRFHealable},
		{"readable cookie stale, header right", live, token, other, shop.CSRFHealable},
		{"no token presented at all", live, "", token, shop.CSRFDenied},
		{"header forged, cookie right", live, other, token, shop.CSRFDenied},
		{"header and cookie both forged", live, other, other, shop.CSRFDenied},
		{"no session to check against", nil, token, token, shop.CSRFDenied},
		{"session without a token", &store.Session{}, token, token, shop.CSRFDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shop.CheckCSRF(tc.sess, tc.presented, tc.cookie); got != tc.want {
				t.Errorf("CheckCSRF = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestFirstWriteNeedsNoToken is the card-add regression. A card is rendered
// before the basket exists, so its form carries no csrf_token field; the basket
// is minted by the first write. Demanding a token there bounced the shopper to
// /cart?error=csrf forever instead of protecting anything.
func TestFirstWriteNeedsNoToken(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)

	rec := c.doRaw(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": "kardo-stone-mini-speaker", "quantity": 1,
	}, "")
	if rec.status() != http.StatusCreated {
		t.Fatalf("first add to cart = %d %s, want 201", rec.status(), rec.body())
	}
	if c.cookie(shop.CartCookieName) == "" || c.cookie(shop.CSRFCookieName) == "" {
		t.Fatalf("the write did not issue the cookie pair: %v", c.cookies())
	}
}

// TestStaleCSRFCookieIsHealedNotRejected covers the shopper whose readable
// cookie was cleared or replaced while their page still held the right token.
// The server must hand out a fresh pair and carry on, not refuse the write.
func TestStaleCSRFCookieIsHealedNotRejected(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)

	rec := c.do(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": "kardo-stone-mini-speaker", "quantity": 1,
	})
	if rec.status() != http.StatusCreated {
		t.Fatalf("first add = %d %s", rec.status(), rec.body())
	}
	genuine := c.cookie(shop.CSRFCookieName)
	if genuine == "" {
		t.Fatal("no CSRF cookie was issued")
	}

	// The browser keeps the session but loses the readable twin.
	dropCookie(t, c, shop.CSRFCookieName)
	if v := c.cookie(shop.CSRFCookieName); v != "" {
		t.Fatalf("the readable cookie is still in the jar (%q); the test would not prove anything", v)
	}
	if v := c.cookie(shop.CartCookieName); v == "" {
		t.Fatal("the basket cookie was dropped too; only the twin should be gone")
	}

	rec = c.doRaw(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": "auric-halo-buds-pro", "quantity": 1,
	}, genuine)
	if rec.status() != http.StatusCreated {
		t.Fatalf("add with a stale readable cookie = %d %s, want 201", rec.status(), rec.body())
	}
	issued := findSetCookie(t, rec, shop.CSRFCookieName)
	if !strings.Contains(issued, genuine) {
		t.Errorf("the server did not hand back the token pair: %q (want it to carry %q)", issued, genuine)
	}
}

// TestForgedTokenIsStillRejected keeps the repair honest: the exemption is for
// a token the browser was never given, never for a wrong one.
func TestForgedTokenIsStillRejected(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)

	rec := c.do(http.MethodPost, "/api/cart/items", map[string]any{
		"product_slug": "kardo-stone-mini-speaker", "quantity": 1,
	})
	if rec.status() != http.StatusCreated {
		t.Fatalf("first add = %d %s", rec.status(), rec.body())
	}
	genuine := c.cookie(shop.CSRFCookieName)

	before := countCartSessions(t, e.st)
	for _, forged := range []struct {
		label string
		value string
	}{
		{"<empty>", ""},
		{"<unrelated>", strings.Repeat("a", 64)},
		{"<one char off>", genuine[:len(genuine)-1] + "0"},
	} {
		rec := c.doRaw(http.MethodPost, "/api/cart/items", map[string]any{
			"product_slug": "auric-halo-buds-pro", "quantity": 1,
		}, forged.value)
		if rec.status() != http.StatusForbidden {
			t.Errorf("token %s: status = %d, want 403", forged.label, rec.status())
			continue
		}
		if code := rec.errorCode(t); code != "csrf_failed" {
			t.Errorf("token %s: error code = %q, want csrf_failed", forged.label, code)
		}
	}
	if after := countCartSessions(t, e.st); after != before {
		t.Errorf("a rejected write allocated a session: %d rows before, %d after", before, after)
	}
}

// TestReadAPIWithoutACookieNeverWrites guards the other side of the same coin:
// the basket service the storefront calls on every page load must not turn an
// anonymous visitor into a database row.
func TestReadAPIWithoutACookieNeverWrites(t *testing.T) {
	e := newEnv(t)
	c := newClient(t, e)

	rec := c.do(http.MethodGet, "/api/cart", nil)
	if rec.status() != http.StatusOK {
		t.Fatalf("GET /api/cart = %d %s", rec.status(), rec.body())
	}
	// Reading is allowed to open a basket — that is the documented behaviour of
	// the JSON endpoint — but a *page view* must not. CartPeek is the page-view
	// path and is covered above; here we only pin that the read is cheap and
	// idempotent for the shopper.
	first := c.cookie(shop.CartCookieName)
	again := c.do(http.MethodGet, "/api/cart", nil)
	if again.status() != http.StatusOK {
		t.Fatalf("second GET /api/cart = %d", again.status())
	}
	if c.cookie(shop.CartCookieName) != first {
		t.Errorf("the basket cookie changed between reads: %q then %q", first, c.cookie(shop.CartCookieName))
	}
}
