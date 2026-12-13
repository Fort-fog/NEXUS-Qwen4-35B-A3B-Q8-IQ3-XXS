package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

// TestStaticAssetsCarryCacheHeaders pins the public caching policy for the
// embedded assets: a long max-age, a strong ETag derived from the bytes.
func TestStaticAssetsCarryCacheHeaders(t *testing.T) {
	env := newTestEnv(t)

	rec := env.get("/static/css/base.css")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /static/css/base.css = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=600" {
		t.Errorf("Cache-Control = %q, want public, max-age=600", got)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || etag[0] != '"' {
		t.Fatalf("ETag = %q, want a strong quoted tag", etag)
	}
	if ct := rec.Header().Get("Content-Type"); ct == "" {
		t.Errorf("Content-Type is missing")
	}

	// The tag is stable across requests and differs between files.
	again := env.get("/static/css/base.css").Header().Get("ETag")
	if again != etag {
		t.Errorf("ETag changed between requests: %q then %q", etag, again)
	}
	other := env.get("/static/js/app.js").Header().Get("ETag")
	if other == etag {
		t.Errorf("two different assets share the ETag %q", etag)
	}
}

// TestStaticAssetsHonourIfNoneMatch proves revalidation is answered with a
// bodiless 304.
func TestStaticAssetsHonourIfNoneMatch(t *testing.T) {
	env := newTestEnv(t)

	first := env.get("/static/js/app.js")
	etag := first.Header().Get("ETag")

	req := httptest.NewRequest(http.MethodGet, "/static/js/app.js", nil)
	req.Header.Set("If-None-Match", etag)
	rec := env.serve(req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("conditional GET = %d, want 304", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("304 carried a body of %d bytes", rec.Body.Len())
	}

	// A stale tag must not short-circuit the response.
	stale := httptest.NewRequest(http.MethodGet, "/static/js/app.js", nil)
	stale.Header.Set("If-None-Match", `"000000000000"`)
	rec = env.serve(stale)
	if rec.Code != http.StatusOK {
		t.Fatalf("stale conditional GET = %d, want 200", rec.Code)
	}
	if rec.Body.Len() != first.Body.Len() {
		t.Errorf("stale conditional body = %d bytes, want %d", rec.Body.Len(), first.Body.Len())
	}
}

// TestStaticAssetsGzipText covers the compression branch of the asset server.
func TestStaticAssetsGzipText(t *testing.T) {
	env := newTestEnv(t)

	req := httptest.NewRequest(http.MethodGet, "/static/css/components.css", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := env.serve(req)
	if rec.Code != http.StatusOK {
		t.Fatalf("gzip GET = %d, want 200", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", rec.Header().Get("Content-Encoding"))
	}
	plain := env.get("/static/css/components.css")
	if rec.Body.Len() >= plain.Body.Len() {
		t.Fatalf("gzipped body (%d) is not smaller than plain (%d)", rec.Body.Len(), plain.Body.Len())
	}
}

// TestStaticAssetsFallThrough checks that unknown paths still 404 and that
// directory-ish requests are not served as files.
func TestStaticAssetsFallThrough(t *testing.T) {
	env := newTestEnv(t)

	rec := env.get("/static/missing.css")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing asset = %d, want 404", rec.Code)
	}
	rec = env.get("/static/")
	if rec.Code == http.StatusOK {
		t.Errorf("directory listing returned 200; want a non-file response")
	}
}

// TestAdminLoginIsRateLimited proves the sign-in endpoint refuses after the
// bucket is empty and says when to come back.
func TestAdminLoginIsRateLimited(t *testing.T) {
	env := newTestEnv(t)
	env.addAdmin(t, "admin@nexus.dev", testAdminPassword, "admin")

	limit := env.srv.router.authLimiter
	if limit == nil {
		t.Fatal("router has no auth limiter")
	}
	capacity := 0
	for i := 0; i < 200; i++ {
		rec := env.login(t, "admin@nexus.dev", "wrong-password")
		if rec.Code == http.StatusTooManyRequests {
			capacity = i
			if rec.Header().Get("Retry-After") == "" {
				t.Errorf("429 without Retry-After")
			}
			break
		}
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("request %d returned %d, want 401 or 429", i, rec.Code)
		}
	}
	if capacity == 0 {
		t.Fatal("sign-in was never rate limited")
	}
	t.Logf("sign-in rate limited after %d attempts", capacity+1)
}

// TestSearchSuggestIsRateLimited covers the typeahead bucket.
func TestSearchSuggestIsRateLimited(t *testing.T) {
	env := newTestEnv(t)

	denied := 0
	for i := 0; i < 400; i++ {
		rec := env.get("/api/search/suggest?q=a")
		if rec.Code == http.StatusTooManyRequests {
			denied++
		}
	}
	if denied == 0 {
		t.Fatal("suggest endpoint was never rate limited")
	}
	if rec := env.get("/api/search/suggest?q=a"); rec.Header().Get("X-RateLimit-Limit") == "" {
		t.Errorf("429 response has no X-RateLimit-Limit header")
	}
}

// embeddedAsset returns the original bytes of an embedded asset, straight out
// of the //go:embed filesystem. Every compression regression test compares
// against this so a double-compressed response can never pass by accident.
func embeddedAsset(t *testing.T, name string) []byte {
	t.Helper()
	data, err := fs.ReadFile(staticFS, "static/"+name)
	if err != nil {
		t.Fatalf("read embedded asset %s: %v", name, err)
	}
	return data
}

// gunzipOnce decompresses exactly one gzip stream and returns the result.
func gunzipOnce(t *testing.T, body []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gzip read: %v", err)
	}
	return out
}

// gzipMagic is the first two bytes of every gzip stream.
var gzipMagic = []byte{0x1f, 0x8b}

func startsWithGzipMagic(b []byte) bool {
	return len(b) >= 2 && b[0] == gzipMagic[0] && b[1] == gzipMagic[1]
}

// gzipAssetRequest issues a request for an asset with the given method and
// optional conditional header, optionally accepting gzip.
func gzipAssetRequest(method, path, ifNoneMatch string, gzipAccepted bool) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	if gzipAccepted {
		r.Header.Set("Accept-Encoding", "gzip, deflate, br")
	}
	if ifNoneMatch != "" {
		r.Header.Set("If-None-Match", ifNoneMatch)
	}
	return r
}

// TestStaticAssetsCompressExactlyOnce is the regression test for the defect
// where the asset server gzipped its text assets and the withGzip middleware
// wrapped the already compressed bytes in a second gzip stream. The whole
// request runs through the wired handler chain (env.serve -> env.srv.Handler),
// so both layers are exercised together.
func TestStaticAssetsCompressExactlyOnce(t *testing.T) {
	env := newTestEnv(t)

	assets := []string{
		"css/base.css",
		"css/components.css",
		"js/app.js",
		"js/charts.js",
	}
	for _, asset := range assets {
		t.Run(asset, func(t *testing.T) {
			original := embeddedAsset(t, asset)
			if len(original) < gzipMinSize {
				t.Fatalf("%s is only %d bytes; the compression path needs >= %d", asset, len(original), gzipMinSize)
			}
			path := "/static/" + asset

			rec := env.serve(gzipAssetRequest(http.MethodGet, path, "", true))
			if rec.Code != http.StatusOK {
				t.Fatalf("gzip GET %s = %d, want 200", path, rec.Code)
			}
			if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
				t.Fatalf("Content-Encoding = %q, want gzip", got)
			}
			body := rec.Body.Bytes()
			if !startsWithGzipMagic(body) {
				t.Fatalf("wire body does not start with the gzip magic: % x", body[:min(8, len(body))])
			}

			// Exactly one gunzip must yield the original asset bytes.
			plain := gunzipOnce(t, body)
			if !bytes.Equal(plain, original) {
				t.Fatalf("one gunzip of %s produced %d bytes, the embedded asset has %d (first difference at %d)",
					path, len(plain), len(original), firstDiff(plain, original))
			}

			// And the decompressed body must be plain CSS/JS text, never another
			// gzip stream: that is what a double compression looks like.
			if startsWithGzipMagic(plain) {
				t.Errorf("one gunzip of %s still starts with the gzip magic: % x", path, plain[:8])
			}
			if zr, err := gzip.NewReader(bytes.NewReader(plain)); err == nil {
				zr.Close()
				t.Errorf("one gunzip of %s yielded a readable gzip stream: the body is compressed twice", path)
			}

			// Content-Length announced by the handler must match the bytes sent.
			if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(body)) {
				t.Errorf("Content-Length = %q, but %d bytes were written", got, len(body))
			}
		})
	}
}

// TestStaticAssetsUncompressedIsVerbatim covers the path where the client did
// not accept gzip: no Content-Encoding and the asset byte for byte.
func TestStaticAssetsUncompressedIsVerbatim(t *testing.T) {
	env := newTestEnv(t)

	for _, asset := range []string{"css/base.css", "js/app.js"} {
		t.Run(asset, func(t *testing.T) {
			original := embeddedAsset(t, asset)
			rec := env.serve(gzipAssetRequest(http.MethodGet, "/static/"+asset, "", false))
			if rec.Code != http.StatusOK {
				t.Fatalf("plain GET = %d, want 200", rec.Code)
			}
			if got := rec.Header().Get("Content-Encoding"); got != "" {
				t.Errorf("Content-Encoding = %q, want none", got)
			}
			if !bytes.Equal(rec.Body.Bytes(), original) {
				t.Errorf("plain body differs from the embedded asset (%d vs %d bytes, first difference at %d)",
					rec.Body.Len(), len(original), firstDiff(rec.Body.Bytes(), original))
			}
		})
	}
}

// TestStaticAssetsHeadGzipped pins the bodiless HEAD response: the same
// headers and Content-Length as the GET, and no body.
func TestStaticAssetsHeadGzipped(t *testing.T) {
	env := newTestEnv(t)

	path := "/static/css/base.css"
	get := env.serve(gzipAssetRequest(http.MethodGet, path, "", true))
	head := env.serve(gzipAssetRequest(http.MethodHead, path, "", true))

	if head.Code != http.StatusOK {
		t.Fatalf("HEAD %s = %d, want 200", path, head.Code)
	}
	if got := head.Header().Get("Content-Encoding"); got != "gzip" {
		t.Errorf("HEAD Content-Encoding = %q, want gzip", got)
	}
	if got := head.Header().Get("Content-Length"); got != get.Header().Get("Content-Length") {
		t.Errorf("HEAD Content-Length = %q, GET has %q", got, get.Header().Get("Content-Length"))
	}
	if want := get.Header().Get("Content-Length"); want != "" {
		if n, err := strconv.Atoi(want); err != nil || n != get.Body.Len() {
			t.Fatalf("Content-Length %q does not match the %d bytes of the GET body", want, get.Body.Len())
		}
	}
	if head.Body.Len() != 0 {
		t.Errorf("HEAD carried a body of %d bytes", head.Body.Len())
	}
}

// TestStaticAssetsConditionalGetWithGzip makes sure revalidation still wins
// over compression: a matching ETag returns a bodiless 304.
func TestStaticAssetsConditionalGetWithGzip(t *testing.T) {
	env := newTestEnv(t)

	path := "/static/js/app.js"
	first := env.serve(gzipAssetRequest(http.MethodGet, path, "", true))
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("GET returned no ETag")
	}

	rec := env.serve(gzipAssetRequest(http.MethodGet, path, etag, true))
	if rec.Code != http.StatusNotModified {
		t.Fatalf("conditional gzip GET = %d, want 304", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("304 carried a body of %d bytes", rec.Body.Len())
	}

	// A stale tag must fall through to a single-gzip 200.
	stale := env.serve(gzipAssetRequest(http.MethodGet, path, `"000000000000"`, true))
	if stale.Code != http.StatusOK {
		t.Fatalf("stale conditional GET = %d, want 200", stale.Code)
	}
	if got := stale.Header().Get("Content-Encoding"); got != "gzip" {
		t.Errorf("stale conditional Content-Encoding = %q, want gzip", got)
	}
	if !bytes.Equal(gunzipOnce(t, stale.Body.Bytes()), embeddedAsset(t, "js/app.js")) {
		t.Errorf("stale conditional body is not the single-gzipped asset")
	}
}

// TestGzipMiddlewareStillCompressesPlainHandlers keeps the general behaviour
// for handlers that do not pre-compress: an ordinary HTML page rendered by the
// wired server is still gzipped exactly once, and its body decompresses to the
// same markup the uncompressed request returns.
func TestGzipMiddlewareStillCompressesPlainHandlers(t *testing.T) {
	env := newTestEnv(t)

	gz := env.serve(gzipAssetRequest(http.MethodGet, "/", "", true))
	if gz.Code != http.StatusOK {
		t.Fatalf("gzip GET / = %d, want 200", gz.Code)
	}
	if got := gz.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	plain := gunzipOnce(t, gz.Body.Bytes())
	if startsWithGzipMagic(plain) {
		t.Fatalf("the homepage decompressed to another gzip stream")
	}
	if !bytes.Contains(plain, []byte("<html")) {
		t.Errorf("decompressed homepage is not HTML (%d bytes)", len(plain))
	}

	raw := env.serve(gzipAssetRequest(http.MethodGet, "/", "", false))
	if !bytes.Equal(raw.Body.Bytes(), plain) {
		t.Errorf("gzip and uncompressed homepage bodies differ (%d vs %d bytes)", raw.Body.Len(), len(plain))
	}
}

// firstDiff is the index of the first differing byte, or the length of the
// shorter slice when one is a prefix of the other.
func firstDiff(a, b []byte) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}
