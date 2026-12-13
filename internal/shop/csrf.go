// CSRF checking for the cart, shared by the JSON API and the plain HTML form
// posts so that the two write paths can never drift apart again.
//
// The rule, in one sentence: a cart write is protected exactly when it mutates
// a cart session that already existed when the request arrived. A session the
// server had to create for this very request has a token the browser has never
// seen, so demanding one would bounce the shopper forever instead of protecting
// anything.
package shop

import (
	"crypto/subtle"

	"nexus/internal/store"
)

// CSRFCheck is the outcome of lining a submission up with the cart session.
type CSRFCheck int

const (
	// CSRFAllowed means every carrier the browser sent agrees with the stored
	// token: the request may proceed untouched.
	CSRFAllowed CSRFCheck = iota
	// CSRFHealable means the authoritative carrier matched the session but the
	// readable "nexus_csrf" cookie did not (it was cleared, or an older session
	// replaced it). The shopper is legitimate, so the request proceeds and the
	// server hands out a fresh pair of cookies.
	CSRFHealable
	// CSRFDenied means nothing the browser sent matches the session.
	CSRFDenied
)

// CheckCSRF compares the two carriers of the token against the session row.
//
// presented is the authoritative carrier: the X-CSRF-Token header on the JSON
// API, the csrf_token form field on the no-JavaScript forms. cookie is the
// readable double-submit twin. Both are compared against the token stored on
// the session, which is the only copy an attacker cannot read.
func CheckCSRF(sess *store.Session, presented, cookie string) CSRFCheck {
	if sess == nil || sess.CSRFToken == "" {
		return CSRFDenied
	}
	if presented == "" {
		return CSRFDenied
	}
	if subtle.ConstantTimeCompare([]byte(presented), []byte(sess.CSRFToken)) != 1 {
		return CSRFDenied
	}
	if subtle.ConstantTimeCompare([]byte(cookie), []byte(sess.CSRFToken)) == 1 {
		return CSRFAllowed
	}
	// The token the shopper submitted is right; only the readable copy is
	// missing or stale. Healing is safe because the submitted token could only
	// have come from a page served to this same browser.
	return CSRFHealable
}
