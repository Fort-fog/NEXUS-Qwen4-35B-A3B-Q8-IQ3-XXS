package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Setting types recorded in the settings.type column.
const (
	SettingTypeString = "string"
	SettingTypeInt    = "int"
	SettingTypeFloat  = "float"
	SettingTypeBool   = "bool"
	SettingTypeJSON   = "json"
)

// Setting keys used by the storefront and admin panel.
const (
	SettingSiteName     = "site.name"
	SettingSiteTagline  = "site.tagline"
	SettingHeroEyebrow  = "hero.eyebrow"
	SettingHeroHeadline = "hero.headline"
	SettingHeroSubhead  = "hero.subheadline"
	SettingHeroCTA      = "hero.cta_label"
	SettingAnnounceOn   = "announcement.enabled"
	SettingAnnounceText = "announcement.text"
	SettingCurrency     = "commerce.currency"
	SettingTaxRate      = "commerce.tax_rate"
	SettingFreeShipAt   = "commerce.free_shipping_threshold_cents"
	SettingFlatShip     = "commerce.flat_shipping_cents"
	SettingExpressShip  = "commerce.express_shipping_cents"
	SettingPickupNote   = "commerce.pickup_note"
	SettingSupportEmail = "contact.support_email"
	SettingSocials      = "socials"
)

// GetSetting fetches a single setting value.
func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: setting %q", ErrNotFound, key)
	}
	if err != nil {
		return "", fmt.Errorf("store: get setting: %w", err)
	}
	return value, nil
}

// GetSettings returns the whole settings table as a key -> value map.
func (s *Store) GetSettings(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings ORDER BY key ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: get settings: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("store: get settings: %w", err)
		}
		out[k] = v
	}
	return out, rows.Err()
}

// ListSettings returns full setting rows (with type) for the admin UI.
func (s *Store) ListSettings(ctx context.Context) ([]Setting, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value, type, updated_at FROM settings ORDER BY key ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list settings: %w", err)
	}
	defer rows.Close()
	var out []Setting
	for rows.Next() {
		var st Setting
		var updatedAt string
		if err := rows.Scan(&st.Key, &st.Value, &st.Type, &updatedAt); err != nil {
			return nil, fmt.Errorf("store: list settings: %w", err)
		}
		st.UpdatedAt, _ = parseTS(updatedAt)
		out = append(out, st)
	}
	return out, rows.Err()
}

// SetSetting upserts one setting with an explicit type.
func (s *Store) SetSetting(ctx context.Context, key, value, settingType string) error {
	if key == "" {
		return errors.New("store: setting key is required")
	}
	if settingType == "" {
		settingType = SettingTypeString
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings (key, value, type, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, type = excluded.type, updated_at = excluded.updated_at`,
		key, value, settingType, tsUTC(time.Now()))
	if err != nil {
		return fmt.Errorf("store: set setting: %w", err)
	}
	return nil
}

// SetSettings upserts a batch of string settings in one transaction.
func (s *Store) SetSettings(ctx context.Context, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin settings tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	now := tsUTC(time.Now())
	for k, v := range values {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO settings (key, value, type, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			k, v, SettingTypeString, now); err != nil {
			return fmt.Errorf("store: set setting %q: %w", k, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit settings: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Audit log
// ---------------------------------------------------------------------------

// AddAudit appends an audit entry. detail is marshalled to JSON; a nil or
// empty detail becomes {}.
func (s *Store) AddAudit(ctx context.Context, actor, action, entity, entityID string, detail any) error {
	detailJSON := "{}"
	if detail != nil {
		if b, err := json.Marshal(detail); err == nil {
			detailJSON = string(b)
		}
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO audit_log (actor, action, entity, entity_id, detail_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		actor, action, entity, entityID, detailJSON, tsUTC(time.Now()))
	if err != nil {
		return fmt.Errorf("store: add audit: %w", err)
	}
	return nil
}

// ListAudit returns the most recent audit entries, newest first.
func (s *Store) ListAudit(ctx context.Context, limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, actor, action, entity, entity_id, detail_json, created_at
		 FROM audit_log ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list audit: %w", err)
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var createdAt string
		if err := rows.Scan(&e.ID, &e.Actor, &e.Action, &e.Entity, &e.EntityID, &e.DetailJSON, &createdAt); err != nil {
			return nil, fmt.Errorf("store: list audit: %w", err)
		}
		e.CreatedAt, _ = parseTS(createdAt)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Product views (traffic analytics)
// ---------------------------------------------------------------------------

// RecordProductView increments view analytics for a product.
func (s *Store) RecordProductView(ctx context.Context, productID int64) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO product_views (product_id, created_at) VALUES (?, ?)`,
		productID, tsUTC(time.Now()))
	if err != nil {
		return fmt.Errorf("store: record product view: %w", err)
	}
	return nil
}

// ProductViewCount returns total views for a product.
func (s *Store) ProductViewCount(ctx context.Context, productID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM product_views WHERE product_id = ?`, productID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: product view count: %w", err)
	}
	return n, nil
}

// ListAuditForActor returns the most recent audit entries written by one
// actor (an administrator email), newest first.
func (s *Store) ListAuditForActor(ctx context.Context, actor string, limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, actor, action, entity, entity_id, detail_json, created_at
		 FROM audit_log WHERE actor = ? ORDER BY id DESC LIMIT ?`, actor, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list audit for actor: %w", err)
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var createdAt string
		if err := rows.Scan(&e.ID, &e.Actor, &e.Action, &e.Entity, &e.EntityID, &e.DetailJSON, &createdAt); err != nil {
			return nil, fmt.Errorf("store: list audit for actor: %w", err)
		}
		e.CreatedAt, _ = parseTS(createdAt)
		out = append(out, e)
	}
	return out, rows.Err()
}
