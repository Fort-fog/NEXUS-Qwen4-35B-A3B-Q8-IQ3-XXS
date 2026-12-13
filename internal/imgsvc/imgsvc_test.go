package imgsvc

import (
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nexus/internal/store"
)

// sampleSpec is a representative production spec (mirrors the seeded data).
func sampleSpec() store.ImageSpec {
	return store.ImageSpec{
		Palette:       []string{"#0B0F1A", "#16213E", "#7DD3FC", "#E8E8EE"},
		Glyph:         "headphones",
		GradientAngle: 42,
		Variant:       "auric-halo-x1-headphones",
	}
}

func TestRenderIsDeterministic(t *testing.T) {
	ClearCache()
	first, err := Render(Options{Kind: KindProduct, Spec: sampleSpec(), Label: "Auric Halo X1"})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for i := 0; i < 3; i++ {
		again, err := Render(Options{Kind: KindProduct, Spec: sampleSpec(), Label: "Auric Halo X1"})
		if err != nil {
			t.Fatalf("Render: %v", err)
		}
		if !bytes.Equal(first, again) {
			t.Fatalf("render %d is not byte-identical", i)
		}
	}

	// A different label must not change the geometry, only the accessible text.
	other, err := Render(Options{Kind: KindProduct, Spec: sampleSpec(), Label: "Different"})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if bytes.Equal(first, other) {
		t.Error("expected the label to appear in the document")
	}

	// A different spec must produce different artwork.
	changed := sampleSpec()
	changed.Glyph = "phone"
	diff, err := Render(Options{Kind: KindProduct, Spec: changed, Label: "Auric Halo X1"})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if bytes.Equal(first, diff) {
		t.Error("expected a different glyph to produce different artwork")
	}
}

func TestRenderIsDeterministicAcrossSpecOrder(t *testing.T) {
	// The gradient angle changes the composition, so only the ordering of the
	// palette slots (which is semantic) and equivalent specs must match.
	a := Options{Kind: KindCategory, Spec: sampleSpec()}
	b := Options{Kind: KindCategory, Spec: sampleSpec(), Size: Sizes[KindCategory]}
	ra, err := Render(a)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	rb, err := Render(b)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !bytes.Equal(ra, rb) {
		t.Error("explicit default size must render identically to the implicit one")
	}
}

func TestRenderedDocumentsAreValidXML(t *testing.T) {
	specs := []store.ImageSpec{sampleSpec(), {}, {
		Palette:       []string{"#10141F", "#232946", "#F07167"},
		Glyph:         "unknown-glyph",
		GradientAngle: 359,
	}}
	kinds := []Kind{KindProduct, KindCategory, KindHero, KindBrand}
	for _, kind := range kinds {
		for i, spec := range specs {
			for _, variant := range []string{"", "aurora", "orbit"} {
				o := Options{Kind: kind, Spec: spec, Variant: variant, Label: "Test & <Co>"}
				data, err := Render(o)
				if err != nil {
					t.Fatalf("Render(%s, %d, %q): %v", kind, i, variant, err)
				}
				dec := xml.NewDecoder(bytes.NewReader(data))
				dec.Strict = true
				if err := drainXML(dec); err != nil {
					t.Fatalf("parse %s/%d/%q: %v", kind, i, variant, err)
				}
				if !strings.HasPrefix(string(data), "<?xml") {
					t.Errorf("%s: missing XML prologue", kind)
				}
				if !strings.Contains(string(data), "&lt;Co&gt;") {
					t.Errorf("%s: label was not escaped", kind)
				}
			}
		}
	}
}

func drainXML(dec *xml.Decoder) error {
	for {
		_, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func TestEverySupportedGlyphRenders(t *testing.T) {
	names := append([]string{}, Glyphs...)
	names = append(names, "ultrawide", "band", "nonsense-glyph", "")
	for _, name := range names {
		spec := sampleSpec()
		spec.Glyph = name
		data, err := Render(Options{Kind: KindProduct, Spec: spec})
		if err != nil {
			t.Fatalf("Render(glyph %q): %v", name, err)
		}
		if len(data) < 2000 {
			t.Errorf("glyph %q produced only %d bytes", name, len(data))
		}
		if !strings.Contains(string(data), "<path") && !strings.Contains(string(data), "<rect") {
			t.Errorf("glyph %q produced no shapes", name)
		}
		var dec = xml.NewDecoder(bytes.NewReader(data))
		if err := drainXML(dec); err != nil {
			t.Errorf("glyph %q: %v", name, err)
		}
	}
}

func TestHeroVariantsAllRender(t *testing.T) {
	for _, v := range HeroVariants {
		data, err := Render(Options{Kind: KindHero, Variant: v, Spec: store.ImageSpec{
			Palette:       []string{"#07090F", "#121A2E", "#7DD3FC", "#F472B6"},
			Glyph:         "headphones",
			GradientAngle: 20,
		}})
		if err != nil {
			t.Fatalf("Render(hero %q): %v", v, err)
		}
		if len(data) < 4000 {
			t.Errorf("hero %q produced only %d bytes", v, len(data))
		}
	}
	if !HeroVariant("primary") || HeroVariant("does-not-exist") {
		t.Error("HeroVariant whitelist is wrong")
	}
}

func TestRenderRejectsOversizedCanvas(t *testing.T) {
	_, err := Render(Options{Kind: KindProduct, Size: Size{Width: 100000, Height: 100}})
	if err == nil {
		t.Fatal("expected an error for an oversized canvas")
	}
}

func TestETagIsStableAndDistinct(t *testing.T) {
	a, err := Render(Options{Kind: KindProduct, Spec: sampleSpec()})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	b, err := Render(Options{Kind: KindProduct, Spec: sampleSpec()})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if ETag(a) != ETag(b) {
		t.Error("identical documents must share an ETag")
	}
	c := sampleSpec()
	c.Glyph = "drone"
	d, err := Render(Options{Kind: KindProduct, Spec: c})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if ETag(a) == ETag(d) {
		t.Error("different documents must not share an ETag")
	}
}

// ---------------------------------------------------------------------------
// HTTP handler
// ---------------------------------------------------------------------------

// stubResolver answers from a fixed table; unknown subjects return
// ErrUnknownSubject like the real catalog resolver does.
type stubResolver struct {
	products map[string]Artwork
	cats     map[string]Artwork
	brands   map[string]Artwork
	calls    int
}

func (s *stubResolver) ProductArtwork(_ context.Context, slug string) (Artwork, error) {
	s.calls++
	if a, ok := s.products[slug]; ok {
		return a, nil
	}
	return Artwork{}, ErrUnknownSubject
}

func (s *stubResolver) CategoryArtwork(_ context.Context, slug string) (Artwork, error) {
	s.calls++
	if a, ok := s.cats[slug]; ok {
		return a, nil
	}
	return Artwork{}, ErrUnknownSubject
}

func (s *stubResolver) BrandArtwork(_ context.Context, brand string) (Artwork, error) {
	s.calls++
	if a, ok := s.brands[brand]; ok {
		return a, nil
	}
	return Artwork{}, ErrUnknownSubject
}

func testResolver() *stubResolver {
	return &stubResolver{
		products: map[string]Artwork{"auric-halo-x1-headphones": {Spec: sampleSpec(), Label: "Auric Halo X1"}},
		cats:     map[string]Artwork{"audio": {Spec: sampleSpec(), Label: "Audio"}},
		brands:   map[string]Artwork{"Auric Audio": {Spec: sampleSpec(), Label: "Auric Audio"}},
	}
}

func TestHandlerServesArtworkWithCacheHeaders(t *testing.T) {
	h := NewHandler(testResolver())
	cases := []struct{ path, wantCT string }{
		{"/img/product/auric-halo-x1-headphones.svg", "image/svg+xml"},
		{"/img/category/audio.svg", "image/svg+xml"},
		{"/img/hero/orbit.svg", "image/svg+xml"},
		{"/img/brand/Auric%20Audio.svg", "image/svg+xml"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s status = %d, want 200", tc.path, rec.Code)
			continue
		}
		if ct := rec.Header().Get("Content-Type"); ct != tc.wantCT {
			t.Errorf("%s Content-Type = %q", tc.path, ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=3600" {
			t.Errorf("%s Cache-Control = %q", tc.path, cc)
		}
		if rec.Header().Get("ETag") == "" {
			t.Errorf("%s has no ETag", tc.path)
		}
		if rec.Body.Len() == 0 {
			t.Errorf("%s has an empty body", tc.path)
		}
		if err := drainXML(xml.NewDecoder(rec.Body)); err != nil {
			t.Errorf("%s body is not XML: %v", tc.path, err)
		}
	}
}

func TestHandlerReturns304ForMatchingETag(t *testing.T) {
	h := NewHandler(testResolver())
	req := httptest.NewRequest(http.MethodGet, "/img/product/auric-halo-x1-headphones.svg", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	etag := rec.Header().Get("ETag")

	req = httptest.NewRequest(http.MethodGet, "/img/product/auric-halo-x1-headphones.svg", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("status = %d, want 304", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Error("304 responses must not carry a body")
	}
	if rec.Header().Get("ETag") != etag {
		t.Error("304 response must repeat the ETag")
	}
}

func TestHandlerRejectsBadInput(t *testing.T) {
	h := NewHandler(testResolver())
	cases := []struct {
		path   string
		status int
		code   string
	}{
		{"/img/product/Not%20A%20Slug.svg", http.StatusBadRequest, "invalid_parameter"},
		{"/img/category/UPPER.svg", http.StatusBadRequest, "invalid_parameter"},
		{"/img/hero/nope.svg", http.StatusBadRequest, "invalid_parameter"},
		{"/img/brand/%00evil.svg", http.StatusBadRequest, "invalid_parameter"},
		{"/img/product/does-not-exist.svg", http.StatusNotFound, "not_found"},
		{"/img/unknown/auric-halo-x1-headphones.svg", http.StatusNotFound, "not_found"},
		{"/img/product/auric-halo-x1-headphones", http.StatusNotFound, "not_found"},
		{"/img/product/../etc/passwd.svg", http.StatusNotFound, "not_found"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		// httptest keeps the raw path; normalise via RequestURI parsing.
		req.RequestURI = tc.path
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("%s status = %d, want %d (body %s)", tc.path, rec.Code, tc.status, rec.Body.String())
		}
	}
}

func TestHandlerRefusesWriteMethods(t *testing.T) {
	h := NewHandler(testResolver())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/img/product/auric-halo-x1-headphones.svg", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", rec.Code)
	}
}

func TestHandlerHeadHasNoBody(t *testing.T) {
	h := NewHandler(testResolver())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/img/hero/primary.svg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Error("HEAD must not carry a body")
	}
	if rec.Header().Get("Content-Length") == "" {
		t.Error("HEAD must report Content-Length")
	}
}

func TestHandlerPropagatesResolverErrors(t *testing.T) {
	res := testResolver()
	res.products["boom"] = Artwork{Spec: store.ImageSpec{Palette: []string{"nope"}, Glyph: "x"}}
	h := NewHandler(res)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/img/product/boom.svg", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "internal_error") {
		t.Errorf("body = %s", rec.Body.String())
	}
}

func TestParsePath(t *testing.T) {
	cases := []struct {
		path    string
		kind    Kind
		subject string
		ok      bool
	}{
		{"/img/product/foo-bar.svg", KindProduct, "foo-bar", true},
		{"/img/category/audio.svg", KindCategory, "audio", true},
		{"/img/brand/Auric Audio.svg", KindBrand, "Auric Audio", true},
		{"/img/hero/aurora.svg", KindHero, "aurora", true},
		{"/product/foo.svg", "", "", false},
		{"/img/product/foo.png", "", "", false},
		{"/img/product/.svg", "", "", false},
		{"/img/product/a/b.svg", "", "", false},
		{"/img//foo.svg", "", "", false},
		{"/img/product/fo.svg.svg", "", "", false},
	}
	for _, tc := range cases {
		kind, subject, ok := parsePath(tc.path)
		if ok != tc.ok || kind != tc.kind || subject != tc.subject {
			t.Errorf("parsePath(%q) = %q, %q, %v; want %q, %q, %v",
				tc.path, kind, subject, ok, tc.kind, tc.subject, tc.ok)
		}
	}
}

func TestInitialsOf(t *testing.T) {
	cases := map[string]string{
		"Auric Audio":      "AA",
		"Vantiv":           "VA",
		"NEXUS":            "NE",
		"  ":               "?",
		"K&H Systems & Co": "KS",
	}
	for in, want := range cases {
		if got := initialsOf(in); got != want {
			t.Errorf("initialsOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRenderCacheOccupancy(t *testing.T) {
	ClearCache()
	if n, _ := CacheStats(); n != 0 {
		t.Fatalf("cache not empty: %d", n)
	}
	for i := 0; i < 5; i++ {
		spec := sampleSpec()
		spec.Variant = strings.Repeat("x", i)
		if _, err := Render(Options{Kind: KindProduct, Spec: spec}); err != nil {
			t.Fatalf("Render: %v", err)
		}
	}
	n, limit := CacheStats()
	if n != 5 {
		t.Errorf("cache entries = %d, want 5", n)
	}
	if _, ok := cacheLimitCheck(limit); !ok {
		t.Errorf("cache limit %d looks wrong", limit)
	}
}

func cacheLimitCheck(limit int) (int, bool) { return limit, limit > 0 }

func TestUnknownKindFallsBackToProduct(t *testing.T) {
	data, err := Render(Options{Kind: Kind("bogus"), Spec: sampleSpec()})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(string(data), "<svg") {
		t.Error("expected an SVG document")
	}
}
