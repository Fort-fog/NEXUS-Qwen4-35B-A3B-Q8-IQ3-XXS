package authmiddleware

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
)

// errorEnvelope mirrors the storefront JSON error shape so the admin API and
// the browser pages fail in the same language.
type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeError writes the structured JSON error envelope.
func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(errorEnvelope{Error: errorBody{Code: code, Message: message}}); err != nil {
		slog.Error("authmiddleware: write error", "err", err)
	}
}

// wantsJSON reports whether the client expects JSON rather than HTML. The
// admin API lives under /admin/api, and clients can also ask explicitly with
// Accept or X-Requested-With.
func wantsJSON(r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/admin/api") {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Requested-With")), "xmlhttprequest") {
		return true
	}
	accept := r.Header.Get("Accept")
	if strings.Contains(accept, "application/json") {
		return true
	}
	// Only trust the content type when it is unambiguously JSON; a form post
	// must still get the friendly HTML page.
	ct := r.Header.Get("Content-Type")
	return strings.HasPrefix(ct, "application/json")
}
