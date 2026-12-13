package authmiddleware

import (
	"html/template"
	"net/http"
)

// deniedPageHTML is the friendly page shown when a browser request is
// refused: an expired sign-in, a stale CSRF token or a role that is not
// allowed to perform a destructive action. It is deliberately on-brand with
// the rest of the admin panel.
const deniedPageHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Status}} &middot; NEXUS Admin</title>
<style>
  :root { color-scheme: dark; }
  * { margin: 0; box-sizing: border-box; }
  body {
    min-height: 100vh; display: flex; align-items: center; justify-content: center;
    background: radial-gradient(1200px 600px at 50% -10%, #1b1b2f 0%, #0a0a0f 60%);
    color: #e8e8ee;
    font-family: "Segoe UI", system-ui, -apple-system, sans-serif;
    padding: 2rem;
  }
  .card {
    width: min(34rem, 100%); padding: 2.5rem; border-radius: 18px;
    background: rgba(20, 20, 30, 0.82); border: 1px solid #26263a;
    box-shadow: 0 30px 80px rgba(0, 0, 0, 0.55); text-align: center;
  }
  .code {
    font-size: 3.4rem; font-weight: 800; letter-spacing: -0.04em;
    background: linear-gradient(120deg, #7dd3fc, #a78bfa, #f472b6);
    -webkit-background-clip: text; background-clip: text; color: transparent;
  }
  h1 { font-size: 1.25rem; font-weight: 600; margin-top: 0.6rem; }
  p { margin-top: 0.9rem; color: #9a9aa8; line-height: 1.6; }
  .actions { margin-top: 2rem; display: flex; gap: 0.75rem; justify-content: center; flex-wrap: wrap; }
  a {
    display: inline-block; padding: 0.7rem 1.5rem; border-radius: 999px;
    border: 1px solid #3a3a4a; color: #e8e8ee; text-decoration: none;
    transition: border-color .2s ease, transform .2s ease, background .2s ease;
  }
  a.primary { border-color: #7dd3fc; background: rgba(125, 211, 252, 0.12); }
  a:hover { transform: translateY(-1px); border-color: #a78bfa; }
</style>
</head>
<body>
  <main class="card">
    <div class="code">{{.Status}}</div>
    <h1>{{.Title}}</h1>
    <p>{{.Message}}</p>
    <div class="actions">
      <a class="primary" href="/admin">Back to the dashboard</a>
      <a href="/admin/login">Sign in again</a>
    </div>
  </main>
</body>
</html>
`

type deniedView struct {
	Status  int
	Title   string
	Message template.HTML
}

var deniedTmpl = template.Must(template.New("denied").Parse(deniedPageHTML))

// renderDeniedPage writes the branded refusal page.
func renderDeniedPage(w http.ResponseWriter, status int, title, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	// The messages are constants defined in this package, never user input.
	_ = deniedTmpl.Execute(w, deniedView{
		Status:  status,
		Title:   title,
		Message: template.HTML(template.HTMLEscapeString(message)),
	})
}
