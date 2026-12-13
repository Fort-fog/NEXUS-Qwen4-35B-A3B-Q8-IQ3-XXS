package web

// Cached, conditional delivery of the embedded (or on-disk) static assets.
//
// The site ships a handful of CSS and JS modules that never change during a
// release, so every request for them is answered from memory with a strong
// ETag, a long public max-age and - for clients that already hold the entity -
// a bare 304. Text assets are gzipped for clients that ask for it.

import (
	"nexus/internal/config"

	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

// staticMaxAge is how long browsers may keep an asset without revalidating.
const staticMaxAge = 10 * time.Minute

// staticMaxSize guards against accidentally serving a huge file from memory.
const staticMaxSize = 4 << 20

// assetServer holds the asset bytes once and serves them forever. The map is
// immutable after construction, so readers need no lock.
type assetServer struct {
	// files maps the URL path ("/static/css/base.css") to its bytes.
	files map[string][]byte
	// etags maps the same path to its strong entity tag.
	etags map[string]string
	// fallback serves anything not in files (on-disk overrides, unknown paths).
	fallback http.Handler
}

// newAssetServer loads dir ("/static") out of fsys into memory.
func newAssetServer(fsys fs.FS, fallback http.Handler) *assetServer {
	a := &assetServer{files: map[string][]byte{}, etags: map[string]string{}, fallback: fallback}
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil || len(data) > staticMaxSize {
			return nil
		}
		url := "/static/" + strings.TrimPrefix(path.Clean("/"+p), "/")
		a.files[url] = data
		a.etags[url] = assetETag(data)
		return nil
	})
	return a
}

// assetETag is the strong entity tag for a document: sha256 of the bytes.
func assetETag(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:12]) + `"`
}

// ServeHTTP implements http.Handler.
func (a *assetServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fallback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Directory-ish requests are never listed: only real files are served.
		if a.fallback != nil && r.URL.Path != "/static" && !strings.HasSuffix(r.URL.Path, "/") {
			// The fallback is a file server on the "static" sub-directory, so
			// the "/static" prefix has to come off again.
			http.StripPrefix("/static", a.fallback).ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		fallback(w, r)
		return
	}
	body, ok := a.files[r.URL.Path]
	if !ok {
		fallback(w, r)
		return
	}

	h := w.Header()
	h.Set("Content-Type", assetContentType(r.URL.Path))
	h.Set("Cache-Control", "public, max-age="+strconv.Itoa(int(staticMaxAge.Seconds())))
	h.Set("Vary", "Accept-Encoding")
	etag := a.etags[r.URL.Path]
	h.Set("ETag", etag)
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if !acceptsGzip(r) || !isTextish(h.Get("Content-Type")) || len(body) < gzipMinSize {
		h.Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(body)
		return
	}

	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(body)
	_ = zw.Close()
	h.Set("Content-Encoding", "gzip")
	h.Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(buf.Bytes())
}

// assetContentType guesses the media type from the extension, defaulting to
// plain text so a mis-typed asset can never be sniffed into execution.
func assetContentType(name string) string {
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		return ct
	}
	return "text/plain; charset=utf-8"
}

// newStaticHandler returns the asset handler for cfg: the in-memory server
// when the embedded assets are used, a plain file server when a development
// directory overrides them (so edits show up immediately).
func newStaticHandler(cfg config.Config) http.Handler {
	if cfg.StaticDir != "" {
		if fi, err := os.Stat(cfg.StaticDir); err == nil && fi.IsDir() {
			slog.Warn("static dir override active; asset caching disabled", "dir", cfg.StaticDir)
			return http.FileServer(http.Dir(cfg.StaticDir))
		}
		slog.Warn("static dir override ignored; using embedded assets",
			"dir", cfg.StaticDir)
	}
	fsys := mustSub(staticFS, "static")
	return newAssetServer(fsys, http.FileServerFS(fsys))
}

// compile-time guard: assetServer really is an http.Handler and the helpers
// used above keep their signatures.
var _ http.Handler = (*assetServer)(nil)
