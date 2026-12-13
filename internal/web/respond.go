package web

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
)

// errorEnvelope is the structured JSON error shape used by /api/*.
type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeJSON serialises v as a JSON response with the given status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(v); err != nil {
		// Headers are already out; nothing sensible left to do but log.
		slog.Error("writeJSON: encode failed", "err", err)
	}
}

// writeError writes the structured error envelope {"error":{"code","message"}}.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorEnvelope{Error: errorBody{Code: code, Message: message}})
}

// errorPage is a minimal branded error page (404/500). The full storefront
// design arrives with the homepage task; this keeps errors on-brand.
const errorPageHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>%d &middot; NEXUS</title>
<style>
  :root { color-scheme: dark; }
  * { margin: 0; box-sizing: border-box; }
  body {
    min-height: 100vh; display: flex; align-items: center; justify-content: center;
    background: #0a0a0f; color: #e8e8ee;
    font-family: "Segoe UI", system-ui, -apple-system, sans-serif;
  }
  .card { text-align: center; padding: 3rem 2rem; }
  .code {
    font-size: clamp(4rem, 12vw, 8rem); font-weight: 800; letter-spacing: -0.05em;
    background: linear-gradient(120deg, #7dd3fc, #a78bfa, #f472b6);
    -webkit-background-clip: text; background-clip: text; color: transparent;
  }
  h1 { font-size: 1.4rem; font-weight: 600; margin-top: 0.5rem; }
  p { margin-top: 0.75rem; color: #9a9aa8; max-width: 34rem; }
  a {
    display: inline-block; margin-top: 2rem; padding: 0.7rem 1.6rem;
    border: 1px solid #3a3a4a; border-radius: 999px; color: #e8e8ee;
    text-decoration: none; transition: border-color .2s ease, transform .2s ease;
  }
  a:hover { border-color: #7dd3fc; transform: translateY(-1px); }
</style>
</head>
<body>
  <div class="card">
    <div class="code">%d</div>
    <h1>%s</h1>
    <p>%s</p>
    <a href="/">Back to NEXUS</a>
  </div>
</body>
</html>
`

// errorCopy holds per-status titles and messages.
var errorCopy = map[int][2]string{
	http.StatusNotFound: {"Page not found",
		"The page you are looking for doesn&rsquo;t exist or has been moved."},
	http.StatusTooManyRequests: {"Too many requests",
		"You have made too many requests in a short time. Please wait a moment and try again."},
	http.StatusInternalServerError: {"Something went wrong",
		"An unexpected error occurred on our side. The team has been notified."},
}

// renderErrorPage writes a branded HTML error page.
func renderErrorPage(w http.ResponseWriter, status int) {
	copy, ok := errorCopy[status]
	title, msg := copy[0], copy[1]
	if !ok {
		title = http.StatusText(status)
		msg = "An error occurred while processing your request."
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, errorPageHTML, status, status, title, msg)
}
