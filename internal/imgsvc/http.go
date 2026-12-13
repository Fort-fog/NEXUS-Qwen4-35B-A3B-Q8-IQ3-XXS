package imgsvc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"nexus/internal/store"
)

// ErrUnknownSubject is returned by a Resolver when the requested product,
// category or brand does not exist. It maps to HTTP 404.
var ErrUnknownSubject = errors.New("imgsvc: unknown subject")

// Artwork is the resolved description of one subject: its palette/glyph spec
// plus a human label used for the accessible title.
type Artwork struct {
	Spec  store.ImageSpec
	Label string
}

// Resolver looks up the artwork description for a subject. The web layer
// supplies an implementation backed by the catalog service.
type Resolver interface {
	ProductArtwork(ctx context.Context, slug string) (Artwork, error)
	CategoryArtwork(ctx context.Context, slug string) (Artwork, error)
	BrandArtwork(ctx context.Context, brand string) (Artwork, error)
}

var (
	slugPattern   = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	variantRE     = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	brandPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 .,&'+()-]{0,39}$`)
	svgSuffixRE   = regexp.MustCompile(`\.svg$`)
	maxSlugLength = 80
)

// Handler serves the /img/* artwork family:
//
//	GET /img/product/{slug}.svg
//	GET /img/category/{slug}.svg
//	GET /img/hero/{variant}.svg
//	GET /img/brand/{brand}.svg
//
// Responses are cacheable: image/svg+xml, a strong ETag derived from the
// document and a one-hour public max-age. A matching If-None-Match header
// short-circuits to 304 without rendering.
type Handler struct {
	Resolver Resolver
	// MaxAge is the public cache lifetime; zero means one hour.
	MaxAge time.Duration
}

// NewHandler builds an artwork handler with the default cache policy.
func NewHandler(r Resolver) *Handler { return &Handler{Resolver: r} }

// imageCacheControl is the Cache-Control header for every artwork response.
func (h *Handler) imageCacheControl() string {
	age := h.MaxAge
	if age <= 0 {
		age = time.Hour
	}
	return fmt.Sprintf("public, max-age=%d", int(age.Seconds()))
}

// ServeHTTP dispatches one artwork request.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.Resolver == nil {
		http.Error(w, "artwork resolver not configured", http.StatusInternalServerError)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	default:
		w.Header().Set("Allow", "GET, HEAD")
		writeAPIError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}

	kind, subject, ok := parsePath(r.URL.Path)
	if !ok {
		writeAPIError(w, r, http.StatusNotFound, "not_found", "unknown artwork")
		return
	}

	var (
		art Artwork
		err error
	)
	switch kind {
	case KindProduct:
		if !validSubject(subject) {
			writeAPIError(w, r, http.StatusBadRequest, "invalid_parameter",
				"product slug must match "+slugPattern.String())
			return
		}
		art, err = h.Resolver.ProductArtwork(r.Context(), subject)
	case KindCategory:
		if !validSubject(subject) {
			writeAPIError(w, r, http.StatusBadRequest, "invalid_parameter",
				"category slug must match "+slugPattern.String())
			return
		}
		art, err = h.Resolver.CategoryArtwork(r.Context(), subject)
	case KindBrand:
		if !brandPattern.MatchString(subject) {
			writeAPIError(w, r, http.StatusBadRequest, "invalid_parameter",
				"brand must match "+brandPattern.String())
			return
		}
		art, err = h.Resolver.BrandArtwork(r.Context(), subject)
	case KindHero:
		if !variantRE.MatchString(subject) || !HeroVariant(subject) {
			writeAPIError(w, r, http.StatusBadRequest, "invalid_parameter",
				"hero variant must be one of: "+strings.Join(HeroVariants, ", "))
			return
		}
		art = Artwork{
			Spec:  store.ImageSpec{Variant: subject, Glyph: heroGlyph(subject)},
			Label: "NEXUS " + subject,
		}
	}

	if err != nil {
		if errors.Is(err, ErrUnknownSubject) || errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, r, http.StatusNotFound, "not_found", "artwork subject not found")
			return
		}
		slog.Error("imgsvc: resolve artwork", "kind", kind, "subject", subject, "err", err)
		writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "could not render artwork")
		return
	}

	// The hero variant and the brand name also steer the composition.
	opts := Options{Kind: kind, Spec: art.Spec, Label: art.Label}
	switch kind {
	case KindHero:
		opts.Variant = subject
	case KindBrand:
		opts.Label = subject
		if art.Label != "" {
			opts.Label = art.Label
		}
	}

	data, err := Render(opts)
	if err != nil {
		slog.Error("imgsvc: render artwork", "kind", kind, "subject", subject, "err", err)
		writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "could not render artwork")
		return
	}

	etag := ETag(data)
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", h.imageCacheControl())
	w.Header().Set("ETag", etag)
	w.Header().Set("Vary", "If-None-Match")

	if matchesETag(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// parsePath splits "/img/product/foo.svg" into its kind and subject. The
// subject may not contain a slash or a further dot, so the family is
// unambiguous.
func parsePath(path string) (kind Kind, subject string, ok bool) {
	rest, found := strings.CutPrefix(path, "/img/")
	if !found {
		return "", "", false
	}
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	name := parts[1]
	subject = strings.TrimSuffix(name, ".svg")
	if subject == name || subject == "" || strings.ContainsAny(subject, "/.") {
		return "", "", false
	}
	kind = Kind(parts[0])
	if !kind.Valid() {
		return "", "", false
	}
	return kind, subject, true
}

func validSubject(s string) bool {
	return len(s) <= maxSlugLength && slugPattern.MatchString(s)
}

func heroGlyph(variant string) string {
	switch variant {
	case "aurora":
		return "speaker"
	case "spotlight":
		return "camera"
	case "orbit":
		return "watch"
	case "showcase":
		return "device"
	default:
		return "headphones"
	}
}

// matchesETag reports whether the request's If-None-Match matches the tag.
func matchesETag(r *http.Request, etag string) bool {
	inm := strings.TrimSpace(r.Header.Get("If-None-Match"))
	if inm == "" {
		return false
	}
	for _, candidate := range strings.Split(inm, ",") {
		candidate = strings.TrimSpace(candidate)
		candidate = strings.TrimPrefix(candidate, "W/")
		if candidate == etag || candidate == "*" {
			return true
		}
	}
	return false
}

// apiError is the structured JSON error shared with the public JSON API.
type apiError struct {
	Error apiErrorBody `json:"error"`
}

type apiErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeAPIError writes a JSON error even on the image surface: clients that
// ask for artwork and get a JSON body can show a useful message.
func writeAPIError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(apiError{Error: apiErrorBody{Code: code, Message: message}})
}
