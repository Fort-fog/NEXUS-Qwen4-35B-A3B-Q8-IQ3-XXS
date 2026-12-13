package catalog

import (
	"database/sql"
	"strings"
	"time"
)

// scanRow scans one product row. When withRelevance is true the query is
// expected to carry the trailing relevance expression.
func scanRow(sc *sql.Rows, withRelevance bool) (row, error) {
	var r row
	var relevance sql.NullFloat64
	dest := []any{
		&r.ID, &r.Slug, &r.SKU, &r.Name, &r.Brand, &r.CategoryID,
		&r.CategorySlug, &r.CategoryName, &r.Summary, &r.DescriptionMD, &r.PriceCents, &r.CompareAt,
		&r.Currency, &r.Stock, &r.LowThreshold, &r.Rating, &r.ReviewCount,
		&r.Featured, &r.ImageSpec, &r.SpecsJSON, &r.CreatedAt,
	}
	if withRelevance {
		dest = append(dest, &relevance)
	}
	if err := sc.Scan(dest...); err != nil {
		return row{}, errBadScan
	}
	r.Relevance = relevance
	return r, nil
}

// timeLayouts are the timestamp shapes the store may hand back (SQLite
// CURRENT_TIMESTAMP and Go's own RFC3339 serialisation).
var timeLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05",
	"2006-01-02",
}

// parseTime parses a stored timestamp, tolerating both SQLite and Go formats.
func parseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range timeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// fnv32a is FNV-1a, used for stable brand palettes.
func fnv32a(s string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}
