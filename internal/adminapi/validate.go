package adminapi

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"nexus/internal/store"
)

// Shape rules for generated and supplied identifiers.
var (
	slugRE = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	skuRE  = regexp.MustCompile(`^[A-Z0-9][A-Z0-9-]{2,31}$`)
	// nonAlphanum collapses runs of separators during slugification.
	nonAlphanum = regexp.MustCompile(`[^a-z0-9]+`)
	emailRE     = regexp.MustCompile(`^[^@\s]+@[^@\s.]+\.[^@\s]{2,}$`)
)

// Length ceilings. They exist so a stray paste cannot fill a column with
// megabytes of prose, and so the console shows a precise error instead of a
// database failure.
const (
	maxNameLen        = 200
	maxBrandLen       = 120
	maxSlugLen        = 120
	maxSummaryLen     = 600
	maxDescriptionLen = 20000
	maxCurrencyLen    = 3
	maxReasonLen      = 240
	maxNoteLen        = 2000
	maxSpecsKeys      = 40
	maxSpecKeyLen     = 60
	maxSpecValueLen   = 200
	maxCategoryName   = 120
	maxTaglineLen     = 200
)

// Slugify renders an arbitrary display name as a URL slug: lowercase, ASCII,
// single dashes, no leading or trailing separator. An empty result (a name
// made only of punctuation) yields "".
func Slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	// Fold accents so "C\u00e2ble Audiophile" becomes "cable-audiophile".
	folds := strings.NewReplacer(
		"\u00e9", "e", "\u00e8", "e", "\u00ea", "e", "\u00eb", "e",
		"\u00e0", "a", "\u00e2", "a", "\u00e4", "a", "\u00e5", "a",
		"\u00f6", "o", "\u00f4", "o", "\u00fc", "u", "\u00fa", "u",
		"\u00f9", "u", "\u00ee", "i", "\u00ef", "i", "\u00e7", "c",
		"\u00f1", "n", "\u00df", "s",
	)
	s = folds.Replace(s)
	s = nonAlphanum.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

// uniqueSlug appends -2, -3, ... until base is free. The first candidate is
// used as-is, which keeps the first product of a name canonical.
func uniqueSlug(base string, taken func(string) (bool, error)) (string, error) {
	if base == "" {
		return "", fmt.Errorf("a slug could not be derived from that name")
	}
	candidate := base
	for i := 2; i <= 999; i++ {
		ok, err := taken(candidate)
		if err != nil {
			return "", err
		}
		if !ok {
			return candidate, nil
		}
		candidate = fmt.Sprintf("%s-%d", base, i)
		if len(candidate) > maxSlugLen {
			candidate = candidate[:maxSlugLen]
		}
	}
	return "", fmt.Errorf("no free slug could be derived from %q", base)
}

// brandToken reduces a brand name to a 3-letter uppercase token.
func brandToken(brand string) string {
	letters := make([]rune, 0, 4)
	for _, r := range strings.ToUpper(brand) {
		if r >= 'A' && r <= 'Z' {
			letters = append(letters, r)
		}
		if len(letters) == 3 {
			break
		}
	}
	for len(letters) < 3 {
		letters = append(letters, 'X')
	}
	return string(letters)
}

// GenerateSKU builds a readable SKU from the brand and product name:
// "Aurora Studio Headphones" by Aurora -> "AUR-STU-HP".
func GenerateSKU(brand, name string) string {
	parts := make([]string, 0, 3)
	if tok := brandToken(brand); tok != "" {
		parts = append(parts, tok)
	}
	words := strings.Fields(strings.ToLower(name))
	initial := func(w string) string {
		for _, r := range w {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return strings.ToUpper(string(r))
			}
		}
		return ""
	}
	for _, w := range words {
		if len(parts) >= 3 {
			break
		}
		if inits := initial(w); inits != "" {
			parts = append(parts, inits)
		}
	}
	if len(parts) < 2 {
		parts = append(parts, "IT")
	}
	return strings.Join(parts, "-")
}

// uniqueSKU keeps a generated SKU free: a two-digit sequence first, then a
// numeric tail, so SKUs stay short and unique.
func uniqueSKU(base string, taken func(string) (bool, error)) (string, error) {
	base = strings.ToUpper(strings.TrimSpace(base))
	if base == "" {
		return "", fmt.Errorf("a SKU could not be derived")
	}
	for i := 1; i <= 99; i++ {
		candidate := fmt.Sprintf("%s-%02d", base, i)
		ok, err := taken(candidate)
		if err != nil {
			return "", err
		}
		if !ok && skuRE.MatchString(candidate) {
			return candidate, nil
		}
	}
	// Last resort: a stable numeric suffix derived from the base text.
	h := fnv.New32a()
	_, _ = h.Write([]byte(base))
	candidate := fmt.Sprintf("%s-%04d", base, h.Sum32()%10000)
	ok, err := taken(candidate)
	if err != nil {
		return "", err
	}
	if !ok {
		return candidate, nil
	}
	return "", fmt.Errorf("no free SKU could be derived from %q", base)
}

// ---------------------------------------------------------------------------
// Field validators
// ---------------------------------------------------------------------------

// validateText checks a required/optional text field.
func validateText(v *validator, field, value string, required bool, max int) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		if required {
			v.Add(field, "is required")
		}
		return ""
	}
	if n := len([]rune(trimmed)); n > max {
		v.Add(field, "must be at most %d characters (got %d)", max, n)
		return trimmed
	}
	// Control characters break CSV exports and JSON rendering.
	for _, r := range trimmed {
		if r < 0x20 && r != '\n' && r != '\t' {
			v.Add(field, "must not contain control characters")
			return trimmed
		}
	}
	return trimmed
}

// validateEmail checks a shopper email.
func validateEmail(v *validator, field, value string, required bool) string {
	trimmed := strings.ToLower(strings.TrimSpace(value))
	if trimmed == "" {
		if required {
			v.Add(field, "is required")
		}
		return ""
	}
	if len(trimmed) > 254 || !emailRE.MatchString(trimmed) {
		v.Add(field, "must be a valid email address")
		return trimmed
	}
	return trimmed
}

// validateSlug checks a supplied slug ("" is allowed: it is generated).
func validateSlug(v *validator, field, value string, required bool) string {
	trimmed := strings.ToLower(strings.TrimSpace(value))
	if trimmed == "" {
		if required {
			v.Add(field, "is required")
		}
		return ""
	}
	if len(trimmed) > maxSlugLen {
		v.Add(field, "must be at most %d characters", maxSlugLen)
		return trimmed
	}
	if !slugRE.MatchString(trimmed) {
		v.Add(field, "may only contain lowercase letters, digits and single dashes")
		return trimmed
	}
	return trimmed
}

// validateSKU checks a supplied SKU ("" is allowed: it is generated).
func validateSKU(v *validator, field, value string, required bool) string {
	trimmed := strings.ToUpper(strings.TrimSpace(value))
	if trimmed == "" {
		if required {
			v.Add(field, "is required")
		}
		return ""
	}
	if !skuRE.MatchString(trimmed) {
		v.Add(field, "must be 3-32 characters of uppercase letters, digits and dashes")
		return trimmed
	}
	return trimmed
}

// validateInt checks an integer bound.
func validateInt(v *validator, field string, value, min, max int) {
	if value < min || value > max {
		v.Add(field, "must be between %d and %d (got %d)", min, max, value)
	}
}

// validatePriceCents checks a money amount.
func validatePriceCents(v *validator, field string, value int64) {
	const maxCents = 100_000_000 // $1,000,000.00
	if value < 0 {
		v.Add(field, "must not be negative")
		return
	}
	if value > maxCents {
		v.Add(field, "must be at most %d cents", maxCents)
	}
}

// validateSpecsJSON validates and normalises a specs document. Only a JSON
// object of string or number values is accepted; keys are sorted so the
// stored document is stable.
func validateSpecsJSON(v *validator, raw string) (string, map[string]any) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}", map[string]any{}
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var doc map[string]json.RawMessage
	if err := dec.Decode(&doc); err != nil {
		v.Add("specs", "must be a JSON object of string or number values")
		return "{}", map[string]any{}
	}
	if dec.More() {
		v.Add("specs", "must be a single JSON object")
		return "{}", map[string]any{}
	}
	if len(doc) > maxSpecsKeys {
		v.Add("specs", "must have at most %d entries (got %d)", maxSpecsKeys, len(doc))
	}
	out := map[string]any{}
	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		if len([]rune(k)) > maxSpecKeyLen {
			v.Add("specs."+k, "must be at most %d characters", maxSpecKeyLen)
			continue
		}
		if strings.TrimSpace(k) == "" {
			v.Add("specs", "keys must not be empty")
			continue
		}
		var s string
		if err := json.Unmarshal(doc[k], &s); err == nil {
			if len([]rune(s)) > maxSpecValueLen {
				v.Add("specs."+k, "must be at most %d characters", maxSpecValueLen)
				continue
			}
			out[k] = s
			fmt.Fprintf(&b, "%s:%s", jsonString(k), jsonString(s))
			continue
		}
		var n json.Number
		if err := json.Unmarshal(doc[k], &n); err == nil {
			f, err := n.Float64()
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				v.Add("specs."+k, "must be a finite number")
				continue
			}
			out[k] = string(n) // keep the literal representation
			fmt.Fprintf(&b, "%s:%s", jsonString(k), n.String())
			continue
		}
		v.Add("specs."+k, "must be a string or a number")
	}
	b.WriteByte('}')
	if b.Len() == 1 {
		return "{}", map[string]any{}
	}
	return b.String(), out
}

// jsonString is a tiny, dependency-free JSON string encoder for the small
// documents assembled above (specs only ever hold short scalars).
func jsonString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}

// validateImageSpecJSON validates an image spec document, allowing "".
func validateImageSpecJSON(v *validator, field, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if err := store.ValidateImageSpec(trimmed); err != nil {
		v.Add(field, "%s", strings.TrimPrefix(err.Error(), "image spec: "))
		return ""
	}
	return trimmed
}

// deriveImageSpec builds a product artwork spec from its category so new
// products get cinematic artwork without operator input.
func deriveImageSpec(cat *store.Category, name string) string {
	fallback := &store.ImageSpec{
		Palette:       []string{"#0B0F1A", "#16213E", "#E8B34B"},
		Glyph:         "hub",
		GradientAngle: 40,
	}
	if cat == nil || strings.TrimSpace(cat.ImageSpec) == "" {
		return mustMarshalSpec(fallback)
	}
	var parsed store.ImageSpec
	if err := json.Unmarshal([]byte(cat.ImageSpec), &parsed); err != nil {
		return mustMarshalSpec(fallback)
	}
	if len(parsed.Palette) < 2 {
		parsed.Palette = fallback.Palette
	}
	if len(parsed.Palette) > 5 {
		parsed.Palette = parsed.Palette[:5]
	}
	if !slugRE.MatchString(parsed.Glyph) || parsed.Glyph == "" {
		parsed.Glyph = fallback.Glyph
	}
	if parsed.GradientAngle < 0 || parsed.GradientAngle >= 360 {
		h := fnv.New32a()
		_, _ = h.Write([]byte(name))
		parsed.GradientAngle = int(h.Sum32() % 360)
	}
	parsed.Variant = ""
	return mustMarshalSpec(&parsed)
}

func mustMarshalSpec(s *store.ImageSpec) string {
	raw, err := store.MarshalImageSpec(s)
	if err != nil {
		return `{"palette":["#0B0F1A","#16213E","#E8B34B"],"glyph":"hub","gradient_angle":40}`
	}
	return raw
}

// validateCurrency checks an ISO-4217 style code.
func validateCurrency(v *validator, field, value string) string {
	trimmed := strings.ToUpper(strings.TrimSpace(value))
	if trimmed == "" {
		return "USD"
	}
	if len(trimmed) != maxCurrencyLen || trimmed != strings.ToUpper(trimmed) ||
		!regexp.MustCompile(`^[A-Z]{3}$`).MatchString(trimmed) {
		v.Add(field, "must be a three-letter currency code such as USD")
		return ""
	}
	return trimmed
}

// validateReason checks a stock movement reason.
func validateReason(v *validator, field, value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		v.Add(field, "is required: every stock change records why")
		return ""
	}
	if n := len([]rune(trimmed)); n > maxReasonLen {
		v.Add(field, "must be at most %d characters (got %d)", maxReasonLen, n)
	}
	return trimmed
}
