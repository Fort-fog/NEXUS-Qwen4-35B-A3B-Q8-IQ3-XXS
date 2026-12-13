package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"nexus/internal/imgsvc"
)

// API exposes the catalogue over JSON. The handlers are plain methods so the
// web server can register them on its own mux (and the route audit keeps
// seeing them), while Register is provided for standalone mounting.
type API struct {
	svc *Service
	// maxRelated caps the related-products query from the query string.
	maxRelated int
}

// NewAPI builds the JSON API for a catalogue service.
func NewAPI(svc *Service) *API { return &API{svc: svc, maxRelated: 8} }

// Service exposes the underlying catalogue service.
func (a *API) Service() *Service { return a.svc }

// Images returns the generated artwork handler (/img/...).
func (a *API) Images() *imgsvc.Handler { return imgsvc.NewHandler(a.svc) }

// Register mounts every public catalogue route on mux using Go's pattern
// routing.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/products", a.ListProducts)
	mux.HandleFunc("GET /api/products/{slug}", a.ShowProduct)
	mux.HandleFunc("GET /api/products/{slug}/related", a.RelatedProducts)
	mux.HandleFunc("GET /api/categories", a.ListCategories)
	mux.HandleFunc("GET /api/categories/{slug}/products", a.CategoryProducts)
	mux.HandleFunc("GET /api/search/suggest", a.SuggestHandler)
	// The artwork handler parses the path itself and enforces its own method
	// and cache policy, so it is mounted wholesale.
	mux.Handle("/img/", a.Images())
}

// dataEnvelope is the success envelope. List endpoints add pagination meta and
// the facet counts the filter sidebar needs.
type dataEnvelope struct {
	Data   any       `json:"data"`
	Meta   *metaBody `json:"meta,omitempty"`
	Facets *Facets   `json:"facets,omitempty"`
}

type metaBody struct {
	Total      int `json:"total"`
	Page       int `json:"page"`
	PerPage    int `json:"per_page"`
	TotalPages int `json:"total_pages"`
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Param   string            `json:"param,omitempty"`
	Fields  map[string]string `json:"fields,omitempty"`
}

// writeJSON writes a JSON body.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("catalog api: encode response", "err", err)
	}
}

// Catalog cache windows, in seconds.
const (
	catalogCacheSeconds  = 15
	categoryCacheSeconds = 60
)

// writeCachedJSON writes a JSON body with a short public cache window and a
// strong ETag, answering a matching If-None-Match with a bodiless 304. The
// catalog is read-heavy and tolerates a few seconds of staleness, which makes
// it the natural place for conditional responses.
func writeCachedJSON(w http.ResponseWriter, r *http.Request, status int, maxAge int, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		writeJSON(w, http.StatusInternalServerError, errorEnvelope{
			Error: errorBody{Code: "internal_error", Message: "could not encode response"},
		})
		return
	}
	body := buf.Bytes()
	etag := `"` + strconv.FormatUint(uint64(sha256.Sum256(body)[0]), 16) + "-" +
		strconv.Itoa(len(body)) + `"`
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "public, max-age="+strconv.Itoa(maxAge))
	h.Set("ETag", etag)
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// writeError writes the structured error envelope.
func writeError(w http.ResponseWriter, status int, code, message, param string) {
	writeJSON(w, status, errorEnvelope{Error: errorBody{Code: code, Message: message, Param: param}})
}

// statusFor maps a service error onto an HTTP status code.
func statusFor(err error) int {
	var v *ValidationError
	switch {
	case errors.As(err, &v):
		return http.StatusBadRequest
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}

// errorCode names the error for clients.
func errorCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusNotFound:
		return "not_found"
	default:
		return "internal_error"
	}
}

// writeServiceError logs and writes a failure in the structured envelope.
func writeServiceError(w http.ResponseWriter, r *http.Request, err error) {
	status := statusFor(err)
	var v *ValidationError
	if errors.As(err, &v) {
		writeError(w, status, "bad_request", v.Message, v.Param)
		return
	}
	if status >= 500 {
		slog.Error("catalog api: request failed",
			"method", r.Method, "path", r.URL.Path, "err", err)
	}
	writeError(w, status, errorCode(status), "The request could not be completed.", "")
}

// methodGuard rejects anything but GET/HEAD.
func methodGuard(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed",
			"Only GET is supported on this endpoint.", "")
		return false
	}
	return true
}

// ListProducts serves GET /api/products.
func (a *API) ListProducts(w http.ResponseWriter, r *http.Request) {
	if !methodGuard(w, r) {
		return
	}
	f, err := ParseFilters(r.URL.Query())
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	res, err := a.svc.Products(r.Context(), f)
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	writeCachedJSON(w, r, http.StatusOK, catalogCacheSeconds, listEnvelope(res))
}

// listEnvelope shapes a paginated list response.
func listEnvelope(res *Result) dataEnvelope {
	return dataEnvelope{
		Data: res.Items,
		Meta: &metaBody{
			Total:      res.Total,
			Page:       res.Page,
			PerPage:    res.PerPage,
			TotalPages: res.TotalPages,
		},
		Facets: &res.Facets,
	}
}

// ShowProduct serves GET /api/products/{slug}.
func (a *API) ShowProduct(w http.ResponseWriter, r *http.Request) {
	if !methodGuard(w, r) {
		return
	}
	slug := r.PathValue("slug")
	item, err := a.svc.Product(r.Context(), slug)
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	writeCachedJSON(w, r, http.StatusOK, catalogCacheSeconds, dataEnvelope{Data: item})
}

// RelatedProducts serves GET /api/products/{slug}/related.
func (a *API) RelatedProducts(w http.ResponseWriter, r *http.Request) {
	if !methodGuard(w, r) {
		return
	}
	limit := a.maxRelated
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "bad_request",
				"limit must be a positive integer.", "limit")
			return
		}
		limit = n
	}
	items, err := a.svc.Related(r.Context(), r.PathValue("slug"), limit)
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	writeCachedJSON(w, r, http.StatusOK, catalogCacheSeconds, dataEnvelope{Data: items})
}

// ListCategories serves GET /api/categories.
func (a *API) ListCategories(w http.ResponseWriter, r *http.Request) {
	if !methodGuard(w, r) {
		return
	}
	cats, err := a.svc.Categories(r.Context())
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	writeCachedJSON(w, r, http.StatusOK, categoryCacheSeconds, dataEnvelope{Data: cats})
}

// CategoryProducts serves GET /api/categories/{slug}/products.
func (a *API) CategoryProducts(w http.ResponseWriter, r *http.Request) {
	if !methodGuard(w, r) {
		return
	}
	q := r.URL.Query()
	f, err := ParseFilters(q)
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	res, err := a.svc.CategoryProducts(r.Context(), r.PathValue("slug"), f)
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	writeCachedJSON(w, r, http.StatusOK, catalogCacheSeconds, listEnvelope(res))
}

// SuggestHandler serves GET /api/search/suggest?q=.
//
// Suggestions are computed at most once per distinct query inside the cache
// window and concurrent duplicates are collapsed onto the in-flight
// computation, which is the server-side half of the debounce; the storefront
// also debounces the input field.
func (a *API) SuggestHandler(w http.ResponseWriter, r *http.Request) {
	if !methodGuard(w, r) {
		return
	}
	q := r.URL.Query().Get("q")
	if len([]rune(strings.TrimSpace(q))) < SuggestMinChars {
		writeJSON(w, http.StatusOK, dataEnvelope{Data: []Suggestion{}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	out, err := a.svc.Suggest(ctx, q)
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=15")
	writeJSON(w, http.StatusOK, dataEnvelope{Data: out})
}
