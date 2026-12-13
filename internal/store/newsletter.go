package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
)

// ErrInvalidEmail is returned when a newsletter address cannot be parsed.
var ErrInvalidEmail = errors.New("store: invalid email address")

// NewsletterSubscriber is one address on the product newsletter list.
type NewsletterSubscriber struct {
	ID        int64
	Email     string
	Source    string
	CreatedAt time.Time
}

// NormaliseEmail lower-cases and trims an address so that "Ada@Example.COM "
// and "ada@example.com" collapse to the same row. It rejects anything that is
// not a parseable address.
func NormaliseEmail(email string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(email))
	if trimmed == "" || len(trimmed) > maxEmailLength {
		return "", ErrInvalidEmail
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil {
		return "", ErrInvalidEmail
	}
	normalised := strings.ToLower(strings.TrimSpace(addr.Address))
	if normalised == "" || normalised != trimmed {
		return "", ErrInvalidEmail
	}
	return normalised, nil
}

// maxEmailLength mirrors the products/customers convention.
const maxEmailLength = 254

// SubscribeNewsletter records an address. The second return value reports
// whether the row was created, which lets the caller tell a new subscriber
// from somebody who had already signed up.
func (s *Store) SubscribeNewsletter(ctx context.Context, email, source string) (NewsletterSubscriber, bool, error) {
	normalised, err := NormaliseEmail(email)
	if err != nil {
		return NewsletterSubscriber{}, false, err
	}
	if strings.TrimSpace(source) == "" {
		source = "footer"
	}
	now := time.Now().UTC()

	var sub NewsletterSubscriber
	var created string
	err = s.db.QueryRowContext(ctx, `
		SELECT id, email, source, created_at FROM newsletter_subscribers WHERE email = ?`,
		normalised).Scan(&sub.ID, &sub.Email, &sub.Source, &created)
	if err == nil {
		sub.CreatedAt, _ = parseTS(created)
		return sub, false, nil
	}
	switch {
	case err == nil:
		return sub, false, nil
	case !errors.Is(err, sql.ErrNoRows):
		return NewsletterSubscriber{}, false, fmt.Errorf("store: look up subscriber: %w", err)
	}

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO newsletter_subscribers (email, source, created_at) VALUES (?, ?, ?)`,
		normalised, source, now.UTC().Format(time.RFC3339Nano))
	if err != nil {
		// A concurrent insert of the same address is not an error for us.
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			var raw string
			if err := s.db.QueryRowContext(ctx, `
				SELECT id, email, source, created_at FROM newsletter_subscribers WHERE email = ?`,
				normalised).Scan(&sub.ID, &sub.Email, &sub.Source, &raw); err != nil {
				return NewsletterSubscriber{}, false, fmt.Errorf("store: reload subscriber: %w", err)
			}
			sub.CreatedAt, _ = parseTS(raw)
			return sub, false, nil
		}
		return NewsletterSubscriber{}, false, fmt.Errorf("store: insert subscriber: %w", err)
	}
	id, _ := res.LastInsertId()
	return NewsletterSubscriber{ID: id, Email: normalised, Source: source, CreatedAt: now}, true, nil
}

// NewsletterSubscribers lists the list, newest first.
func (s *Store) NewsletterSubscribers(ctx context.Context, limit, offset int) ([]NewsletterSubscriber, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, email, source, created_at FROM newsletter_subscribers
		ORDER BY id DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("store: list subscribers: %w", err)
	}
	defer rows.Close()

	var out []NewsletterSubscriber
	for rows.Next() {
		var sub NewsletterSubscriber
		var raw string
		if err := rows.Scan(&sub.ID, &sub.Email, &sub.Source, &raw); err != nil {
			return nil, fmt.Errorf("store: scan subscriber: %w", err)
		}
		sub.CreatedAt, _ = parseTS(raw)
		out = append(out, sub)
	}
	return out, rows.Err()
}

// NewsletterCount reports how many addresses are on the list.
func (s *Store) NewsletterCount(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM newsletter_subscribers`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count subscribers: %w", err)
	}
	return n, nil
}
