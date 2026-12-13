package adminapi

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"nexus/internal/store"
)

// settingDef describes one known setting: its stored type and how to check a
// value. Unknown keys are rejected outright, so a typo can never create a
// setting the storefront will never read.
type settingDef struct {
	Type     string
	Label    string
	Hint     string
	Validate func(string) (string, error)
}

var (
	currencyRE = regexp.MustCompile(`^[A-Z]{3}$`)
	emailKeyRE = regexp.MustCompile(`^[^@\s]+@[^@\s.]+\.[^@\s]{2,}$`)
)

// stringValidator builds a bounded text validator.
func stringValidator(label, hint string, max int) func(string) (string, error) {
	return func(v string) (string, error) {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return "", fmt.Errorf("%s is required", label)
		}
		if len([]rune(trimmed)) > max {
			return "", fmt.Errorf("%s must be at most %d characters", label, max)
		}
		if strings.ContainsAny(trimmed, "\x00\r") {
			return "", fmt.Errorf("%s must not contain control characters", label)
		}
		return trimmed, nil
	}
}

// boolValidator accepts the JSON spellings the console sends.
func boolValidator(label string) func(string) (string, error) {
	return func(v string) (string, error) {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "on":
			return "true", nil
		case "false", "0", "no", "off":
			return "false", nil
		}
		return "", fmt.Errorf("%s must be true or false", label)
	}
}

// intValidator bounds an integer setting.
func intValidator(label, hint string, min, max int64) func(string) (string, error) {
	return func(v string) (string, error) {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return "", fmt.Errorf("%s must be a whole number (%s)", label, hint)
		}
		if n < min || n > max {
			return "", fmt.Errorf("%s must be between %d and %d", label, min, max)
		}
		return strconv.FormatInt(n, 10), nil
	}
}

// floatValidator bounds a decimal setting to a fixed precision.
func floatValidator(label, hint string, min, max float64, places int) func(string) (string, error) {
	return func(v string) (string, error) {
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return "", fmt.Errorf("%s must be a number (%s)", label, hint)
		}
		if f < min || f > max {
			return "", fmt.Errorf("%s must be between %s and %s", label,
				strconv.FormatFloat(min, 'f', -1, 64), strconv.FormatFloat(max, 'f', -1, 64))
		}
		return strconv.FormatFloat(f, 'f', places, 64), nil
	}
}

// emailValidator checks a contact address.
func emailValidator(label string) func(string) (string, error) {
	return func(v string) (string, error) {
		trimmed := strings.ToLower(strings.TrimSpace(v))
		if !emailKeyRE.MatchString(trimmed) {
			return "", fmt.Errorf("%s must be a valid email address", label)
		}
		return trimmed, nil
	}
}

// currencyValidator checks an ISO code.
func currencyValidator(label string) func(string) (string, error) {
	return func(v string) (string, error) {
		trimmed := strings.ToUpper(strings.TrimSpace(v))
		if !currencyRE.MatchString(trimmed) {
			return "", fmt.Errorf("%s must be a three-letter currency code such as USD", label)
		}
		return trimmed, nil
	}
}

// jsonValidator accepts a JSON object of string values.
func jsonValidator(label string, maxKeys int) func(string) (string, error) {
	return func(v string) (string, error) {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return "{}", nil
		}
		var doc map[string]any
		dec := json.NewDecoder(strings.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return "", fmt.Errorf("%s must be a JSON object", label)
		}
		if len(doc) > maxKeys {
			return "", fmt.Errorf("%s must have at most %d entries", label, maxKeys)
		}
		for k, val := range doc {
			if _, ok := val.(string); !ok {
				return "", fmt.Errorf("%s entries must be strings (%q is not)", label, k)
			}
		}
		return compactJSON(trimmed), nil
	}
}

// settingSchema is the complete, closed set of settings the API accepts.
func settingSchema() map[string]settingDef {
	return map[string]settingDef{
		store.SettingSiteName: {
			Type: store.SettingTypeString, Label: "site name", Hint: "shown in the header and title bar",
			Validate: stringValidator("site name", "", 80),
		},
		store.SettingSiteTagline: {
			Type: store.SettingTypeString, Label: "site tagline", Hint: "one line under the wordmark",
			Validate: stringValidator("site tagline", "", 160),
		},
		store.SettingHeroEyebrow: {
			Type: store.SettingTypeString, Label: "hero eyebrow", Hint: "small line above the hero headline",
			Validate: stringValidator("hero eyebrow", "", 80),
		},
		store.SettingHeroHeadline: {
			Type: store.SettingTypeString, Label: "hero headline", Hint: "the cinematic headline",
			Validate: stringValidator("hero headline", "", 120),
		},
		store.SettingHeroSubhead: {
			Type: store.SettingTypeString, Label: "hero subheadline", Hint: "one or two supporting sentences",
			Validate: stringValidator("hero subheadline", "", 400),
		},
		store.SettingHeroCTA: {
			Type: store.SettingTypeString, Label: "hero call to action", Hint: "the primary hero button label",
			Validate: stringValidator("hero call to action", "", 40),
		},
		store.SettingAnnounceOn: {
			Type: store.SettingTypeBool, Label: "announcement bar", Hint: "show or hide the top bar",
			Validate: boolValidator("announcement.enabled"),
		},
		store.SettingAnnounceText: {
			Type: store.SettingTypeString, Label: "announcement text", Hint: "the message shown in the bar",
			Validate: stringValidator("announcement.text", "", 240),
		},
		store.SettingCurrency: {
			Type: store.SettingTypeString, Label: "currency", Hint: "ISO code used for display and checkout",
			Validate: currencyValidator("commerce.currency"),
		},
		store.SettingTaxRate: {
			Type: store.SettingTypeFloat, Label: "tax rate", Hint: "decimal fraction, e.g. 0.0825",
			Validate: floatValidator("commerce.tax_rate", "a decimal such as 0.0825", 0, 0.5, 4),
		},
		store.SettingFreeShipAt: {
			Type: store.SettingTypeInt, Label: "free shipping threshold", Hint: "cents",
			Validate: intValidator("commerce.free_shipping_threshold_cents", "cents", 0, 10_000_000),
		},
		store.SettingFlatShip: {
			Type: store.SettingTypeInt, Label: "standard shipping", Hint: "cents",
			Validate: intValidator("commerce.flat_shipping_cents", "cents", 0, 100_000),
		},
		store.SettingExpressShip: {
			Type: store.SettingTypeInt, Label: "express shipping", Hint: "cents",
			Validate: intValidator("commerce.express_shipping_cents", "cents", 0, 100_000),
		},
		store.SettingPickupNote: {
			Type: store.SettingTypeString, Label: "pickup note", Hint: "shown for store collection",
			Validate: stringValidator("commerce.pickup_note", "", 400),
		},
		store.SettingSupportEmail: {
			Type: store.SettingTypeString, Label: "support email", Hint: "shown in the footer and receipts",
			Validate: emailValidator("contact.support_email"),
		},
		store.SettingSocials: {
			Type: store.SettingTypeJSON, Label: "social links", Hint: "handle per network",
			Validate: jsonValidator("socials", 8),
		},
	}
}

// settingView is one settings row as the console renders it.
type settingView struct {
	Key       string `json:"key"`
	Value     string `json:"value"`
	Type      string `json:"type"`
	Label     string `json:"label"`
	Hint      string `json:"hint"`
	Typed     any    `json:"typed"`
	UpdatedAt string `json:"updated_at"`
}

// typedValue converts a stored value into its JSON-native form.
func typedValue(typ, value string) any {
	switch typ {
	case store.SettingTypeBool:
		b, err := strconv.ParseBool(value)
		if err != nil {
			return value
		}
		return b
	case store.SettingTypeInt:
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			return n
		}
		return value
	case store.SettingTypeFloat:
		if f, err := strconv.ParseFloat(value, 64); err == nil {
			return f
		}
		return value
	case store.SettingTypeJSON:
		return jsonRaw(value)
	default:
		return value
	}
}

// GetSettings GET /admin/api/settings
func (a *API) GetSettings(w http.ResponseWriter, r *http.Request) {
	rows, err := a.st.ListSettings(r.Context())
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	schema := settingSchema()
	out := make([]settingView, 0, len(rows))
	for _, row := range rows {
		def, known := schema[row.Key]
		typ := row.Type
		if known && typ != def.Type {
			// A legacy row may carry the wrong type; the schema wins so the
			// console renders the right control.
			typ = def.Type
		}
		out = append(out, settingView{
			Key: row.Key, Value: row.Value, Type: typ, Label: def.Label, Hint: def.Hint,
			Typed: typedValue(typ, row.Value), UpdatedAt: formatTime(row.UpdatedAt),
		})
	}
	writePage(w, http.StatusOK, out, len(out), 1, len(out), nil)
}

// PutSettings PUT /admin/api/settings
//
// Accepts a partial map of known keys. Every value is validated against the
// schema before anything is written, so a batch either applies completely or
// is rejected with field-level errors.
func (a *API) PutSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if len(req.Settings) == 0 {
		writeValidation(w, "settings", ValidationErrors{
			{Field: "settings", Message: "must contain at least one key"},
		})
		return
	}
	if len(req.Settings) > 64 {
		writeValidation(w, "settings", ValidationErrors{
			{Field: "settings", Message: "must contain at most 64 keys"},
		})
		return
	}
	schema := settingSchema()
	var v validator
	updates := map[string]string{}
	types := map[string]string{}

	for key, raw := range req.Settings {
		def, known := schema[key]
		if !known {
			v.Add("settings."+key, "is not a recognised setting")
			continue
		}
		// A JSON string is accepted for any type; numbers and booleans are
		// accepted for the matching types only.
		var text string
		var scalar any
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		if err := dec.Decode(&scalar); err != nil {
			v.Add("settings."+key, "must be a string, number, boolean or JSON object")
			continue
		}
		switch typed := scalar.(type) {
		case string:
			text = typed
		case json.Number:
			if def.Type != store.SettingTypeInt && def.Type != store.SettingTypeFloat {
				v.Add("settings."+key, "must be a string for a %s setting", def.Type)
				continue
			}
			text = typed.String()
		case bool:
			if def.Type != store.SettingTypeBool {
				v.Add("settings."+key, "must be a string for a %s setting", def.Type)
				continue
			}
			text = strconv.FormatBool(typed)
		case map[string]any:
			// A JSON object is only meaningful for the json-typed settings.
			if def.Type != store.SettingTypeJSON {
				v.Add("settings."+key, "must be a string for a %s setting", def.Type)
				continue
			}
			text = compactJSON(string(raw))
		case []any:
			v.Add("settings."+key, "must be a JSON object, not an array")
			continue
		default:
			v.Add("settings."+key, "must be a string, number, boolean or JSON object")
			continue
		}
		canonical, err := def.Validate(text)
		if err != nil {
			v.Add("settings."+key, "%s", err.Error())
			continue
		}
		updates[key] = canonical
		types[key] = def.Type
	}
	if err := v.check(); err != nil {
		writeValidation(w, "settings", err)
		return
	}

	before, err := a.st.GetSettings(r.Context())
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	for key, value := range updates {
		if err := a.st.SetSetting(r.Context(), key, value, types[key]); err != nil {
			writeStoreError(w, r, err)
			return
		}
	}

	changed := make([]string, 0, len(updates))
	for key, value := range updates {
		if before[key] != value {
			changed = append(changed, key)
		}
	}
	a.audit(r, "settings.updated", "setting", "", map[string]any{
		"keys": changed, "requested": len(updates), "changed": len(changed),
	})
	a.GetSettings(w, r)
}

// ListAudit GET /admin/api/audit
func (a *API) ListAudit(w http.ResponseWriter, r *http.Request) {
	limit := clampInt(queryInt(r, "limit", 50), 1, 200)
	entries, err := a.st.ListAudit(r.Context(), limit)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	writePage(w, http.StatusOK, entries, len(entries), 1, len(entries), map[string]any{"limit": limit})
}
