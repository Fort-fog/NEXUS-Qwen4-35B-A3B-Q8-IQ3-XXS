package adminapi

import (
	"fmt"
	"strings"
	"time"
)

// This file holds the presentation helpers shared by the admin endpoints:
// money is stored as integer cents and only formatted here, timestamps are
// always rendered in UTC RFC3339 so the console can parse them.

// currencySymbols maps the currencies the demo catalog uses.
var currencySymbols = map[string]string{
	"USD": "$", "EUR": "\u20ac", "GBP": "\u00a3", "JPY": "\u00a5", "CHF": "CHF ",
}

// formatCents renders integer cents as a display price ("$1,299.00").
func formatCents(cents int64, currency string) string {
	symbol, ok := currencySymbols[strings.ToUpper(currency)]
	if !ok {
		symbol = strings.ToUpper(currency) + " "
	}
	neg := cents < 0
	v := cents
	if neg {
		v = -v
	}
	whole := v / 100
	digits := fmt.Sprintf("%d", whole)
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	b.WriteString(symbol)
	for i := 0; i < len(digits); i++ {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(digits[i])
	}
	fmt.Fprintf(&b, ".%02d", v%100)
	return b.String()
}

// formatTime renders a timestamp for the console (empty for the zero value).
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// pct renders a ratio as a percentage with one decimal, guarding division by
// zero (the dashboard shows 0% when there is no traffic yet).
func pct(numerator, denominator int64) float64 {
	if denominator <= 0 {
		return 0
	}
	return float64(numerator) / float64(denominator) * 100
}
