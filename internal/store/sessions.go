package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Session kinds.
const (
	SessionKindAdmin    = "admin"
	SessionKindCustomer = "customer"
	SessionKindCart     = "cart"
)

// randomHex returns n random bytes encoded as hex.
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("store: generate random token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// CreateSession starts a server-side session. The id is 32 random bytes
// (64 hex chars); a separate CSRF token is generated for admin and customer
// sessions. Because sessions live in the database, logout and revocation
// are real: deleting the row ends the session immediately.
func (s *Store) CreateSession(ctx context.Context, kind string, adminID, customerID *int64,
	ttl time.Duration, ip, userAgent string) (*Session, error) {
	if ttl <= 0 {
		return nil, errors.New("store: session ttl must be positive")
	}
	id, err := randomHex(32)
	if err != nil {
		return nil, err
	}
	csrf, err := randomHex(32)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	expires := now.Add(ttl)
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO sessions (id, kind, admin_id, customer_id, csrf_token, expires_at, created_at, ip, user_agent)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, kind, adminID, customerID, csrf, tsUTC(expires), tsUTC(now), ip, truncate(userAgent, 512))
	if err != nil {
		return nil, fmt.Errorf("store: create session: %w", err)
	}
	return s.GetSession(ctx, id)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

const sessionCols = `id, kind, admin_id, customer_id, csrf_token, expires_at, created_at, ip, user_agent`

func scanSession(scan func(dest ...any) error) (*Session, error) {
	var (
		sess                 Session
		adminID, customerID  sql.NullInt64
		expiresAt, createdAt string
	)
	if err := scan(&sess.ID, &sess.Kind, &adminID, &customerID, &sess.CSRFToken,
		&expiresAt, &createdAt, &sess.IP, &sess.UserAgent); err != nil {
		return nil, err
	}
	if adminID.Valid {
		sess.AdminID = &adminID.Int64
	}
	if customerID.Valid {
		sess.CustomerID = &customerID.Int64
	}
	sess.ExpiresAt, _ = parseTS(expiresAt)
	sess.CreatedAt, _ = parseTS(createdAt)
	return &sess, nil
}

// GetSession loads a session row. Callers must check ExpiresAt.
func (s *Store) GetSession(ctx context.Context, id string) (*Session, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+sessionCols+` FROM sessions WHERE id = ?`, id)
	sess, err := scanSession(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: session", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get session: %w", err)
	}
	return sess, nil
}

// DeleteSession destroys a session (logout / revocation).
func (s *Store) DeleteSession(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete session: %w", err)
	}
	return nil
}

// DeleteUserSessions revokes every session belonging to an admin or customer.
func (s *Store) DeleteUserSessions(ctx context.Context, adminID, customerID *int64) error {
	var conds []string
	var args []any
	if adminID != nil {
		conds = append(conds, "admin_id = ?")
		args = append(args, *adminID)
	}
	if customerID != nil {
		conds = append(conds, "customer_id = ?")
		args = append(args, *customerID)
	}
	if len(conds) == 0 {
		return errors.New("store: DeleteUserSessions requires an admin or customer id")
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM sessions WHERE `+strings.Join(conds, " OR "), args...)
	if err != nil {
		return fmt.Errorf("store: delete user sessions: %w", err)
	}
	return nil
}

// PurgeExpiredSessions deletes sessions that expired at or before now and
// returns how many were removed. Exposed with an explicit clock so tests
// and background tickers never need sleeps.
func (s *Store) PurgeExpiredSessions(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, tsUTC(now))
	if err != nil {
		return 0, fmt.Errorf("store: purge sessions: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// RotateSessionCSRF replaces the CSRF token of an existing session and
// returns the new token. Rotation happens on login (a fresh token per
// session), after a password change and whenever a caller wants to invalidate
// a token that may have leaked.
func (s *Store) RotateSessionCSRF(ctx context.Context, id string) (string, error) {
	token, err := randomHex(32)
	if err != nil {
		return "", err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET csrf_token = ? WHERE id = ?`, token, id)
	if err != nil {
		return "", fmt.Errorf("store: rotate session csrf token: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return "", fmt.Errorf("%w: session", ErrNotFound)
	}
	return token, nil
}

// TouchSession extends the expiry of a session to now+ttl (sliding sessions).
func (s *Store) TouchSession(ctx context.Context, id string, ttl time.Duration) error {
	if ttl <= 0 {
		return errors.New("store: session ttl must be positive")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET expires_at = ? WHERE id = ?`,
		tsUTC(time.Now().Add(ttl)), id)
	if err != nil {
		return fmt.Errorf("store: touch session: %w", err)
	}
	return nil
}
