package authmiddleware

import (
	"net/http"
	"strings"
	"time"
)

// SessionCookiePath scopes the administrator session cookie to the admin
// surface: it is never sent to the public storefront.
const SessionCookiePath = "/admin"

// CSRFHeader is the header carrying the synchroniser token for JSON APIs.
const CSRFHeader = "X-CSRF-Token"

// CSRFField is the form field carrying the synchroniser token.
const CSRFField = "csrf_token"

// SetSessionCookie writes the administrator session cookie: HttpOnly so
// scripts cannot read it, SameSite=Lax to blunt cross-site request forgery
// and Path=/admin so it is not sent with storefront requests.
func SetSessionCookie(w http.ResponseWriter, name, value string, ttl time.Duration, secure bool) {
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     SessionCookiePath,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(ttl.Seconds()),
	})
}

// ClearSessionCookie expires the session cookie in the browser.
func ClearSessionCookie(w http.ResponseWriter, name string, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     SessionCookiePath,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
	})
}

// SessionCookieValue returns the session id from the request cookie, or "".
func SessionCookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(c.Value)
}

// csrfTokenFromRequest extracts the candidate synchroniser token from the
// request: first the header (JSON APIs), then a form field (browser posts).
func csrfTokenFromRequest(r *http.Request) string {
	if tok := strings.TrimSpace(r.Header.Get(CSRFHeader)); tok != "" {
		return tok
	}
	if r.Form == nil && r.Method != "" && isFormMethod(r.Method) {
		// The handler normally parses the form before the guard runs; parse a
		// copy here so the guard never depends on handler ordering.
		_ = r.ParseForm()
	}
	return strings.TrimSpace(r.PostFormValue(CSRFField))
}

func isFormMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

// safeMethod reports whether a method is read-only and therefore exempt from
// CSRF verification.
func safeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}
