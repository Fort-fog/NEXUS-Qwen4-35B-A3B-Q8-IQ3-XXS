package adminapi

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Small helpers shared across the admin handlers.

// cryptoRandRead fills buf with cryptographically secure random bytes.
func cryptoRandRead(buf []byte) (int, error) { return rand.Read(buf) }

// hashPassword hashes a customer password with bcrypt.
func hashPassword(password string) string {
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		// bcrypt only fails on an over-long password or a broken source of
		// randomness; both are programming errors, so an empty hash (which
		// never matches at sign-in) is the safe outcome.
		return ""
	}
	return string(h)
}

// jsonRaw renders a stored JSON document for the response, falling back to an
// empty object when the stored value is missing or unparseable.
func jsonRaw(document string) json.RawMessage {
	if strings.TrimSpace(document) == "" {
		return json.RawMessage("{}")
	}
	var probe json.RawMessage
	if err := json.Unmarshal([]byte(document), &probe); err != nil {
		return json.RawMessage("{}")
	}
	return json.RawMessage(document)
}

// compactJSON re-renders a JSON document without its insignificant whitespace.
func compactJSON(document string) string {
	var v any
	dec := json.NewDecoder(strings.NewReader(document))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return document
	}
	out, err := json.Marshal(v)
	if err != nil {
		return document
	}
	return string(out)
}

// parseDay accepts YYYY-MM-DD (start of that UTC day) or a full RFC3339
// timestamp, which is what the console date pickers send.
func parseDay(raw string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a date", raw)
}

// clampInt keeps a value inside an inclusive range.
func clampInt(v, min, max int) int {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

// formatCount renders an integer with thousands separators for the dashboard.
func formatCount(n int) string {
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
