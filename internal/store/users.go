package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// HashPassword hashes a password with bcrypt at BcryptCost.
func HashPassword(password string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(password), BcryptCost)
	if err != nil {
		return "", fmt.Errorf("store: hash password: %w", err)
	}
	return string(h), nil
}

// CheckPassword compares a plaintext password against a bcrypt hash.
func CheckPassword(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// ---------------------------------------------------------------------------
// Customers
// ---------------------------------------------------------------------------

const customerCols = `id, email, name, password_hash, phone, address_json, created_at, last_login_at,
	locked, locked_at, locked_reason`

func scanCustomer(scan func(dest ...any) error) (*Customer, error) {
	var (
		c         Customer
		lastLogin sql.NullString
		createdAt string
		locked    int
		lockedAt  sql.NullString
	)
	if err := scan(&c.ID, &c.Email, &c.Name, &c.PasswordHash, &c.Phone, &c.AddressJSON,
		&createdAt, &lastLogin, &locked, &lockedAt, &c.LockedReason); err != nil {
		return nil, err
	}
	c.Locked = locked != 0
	c.CreatedAt, _ = parseTS(createdAt)
	if t, err := parseTSOrNull(lastLogin); err == nil {
		c.LastLoginAt = t
	}
	if t, err := parseTSOrNull(lockedAt); err == nil {
		c.LockedAt = t
	}
	return &c, nil
}

// ListCustomers returns a searchable page of customers.
func (s *Store) ListCustomers(ctx context.Context, search string, page, pageSize int) ([]Customer, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 200 {
		pageSize = 200
	}
	where := ""
	var args []any
	if q := strings.TrimSpace(search); q != "" {
		like := "%" + escapeLIKE(q) + "%"
		where = ` WHERE email LIKE ? ESCAPE '\' OR name LIKE ? ESCAPE '\'`
		args = append(args, like, like)
	}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM customers`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count customers: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+customerCols+` FROM customers`+where+` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`,
		append(append([]any{}, args...), pageSize, (page-1)*pageSize)...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list customers: %w", err)
	}
	defer rows.Close()
	var out []Customer
	for rows.Next() {
		c, err := scanCustomer(rows.Scan)
		if err != nil {
			return nil, 0, fmt.Errorf("store: list customers: %w", err)
		}
		out = append(out, *c)
	}
	return out, total, rows.Err()
}

// GetCustomer fetches a customer by id.
func (s *Store) GetCustomer(ctx context.Context, id int64) (*Customer, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+customerCols+` FROM customers WHERE id = ?`, id)
	c, err := scanCustomer(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: customer %d", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get customer: %w", err)
	}
	return c, nil
}

// GetCustomerByEmail fetches a customer by unique email.
func (s *Store) GetCustomerByEmail(ctx context.Context, email string) (*Customer, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+customerCols+` FROM customers WHERE email = ?`,
		strings.ToLower(strings.TrimSpace(email)))
	c, err := scanCustomer(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: customer %q", ErrNotFound, email)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get customer by email: %w", err)
	}
	return c, nil
}

// CreateCustomer inserts a customer.
func (s *Store) CreateCustomer(ctx context.Context, in CustomerInput) (*Customer, error) {
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	if in.Email == "" {
		return nil, errors.New("store: customer email is required")
	}
	if in.AddressJSON == "" {
		in.AddressJSON = "{}"
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO customers (email, name, password_hash, phone, address_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		in.Email, in.Name, in.PasswordHash, in.Phone, in.AddressJSON, tsUTC(time.Now()))
	if err != nil {
		return nil, wrapConstraintError("create customer", err)
	}
	return s.GetCustomerByEmail(ctx, in.Email)
}

// UpdateCustomer replaces the writable fields of a customer.
func (s *Store) UpdateCustomer(ctx context.Context, id int64, in CustomerInput) (*Customer, error) {
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	if in.Email == "" {
		return nil, errors.New("store: customer email is required")
	}
	if in.AddressJSON == "" {
		in.AddressJSON = "{}"
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE customers SET email=?, name=?, password_hash=?, phone=?, address_json=? WHERE id = ?`,
		in.Email, in.Name, in.PasswordHash, in.Phone, in.AddressJSON, id)
	if err != nil {
		return nil, wrapConstraintError("update customer", err)
	}
	return s.GetCustomer(ctx, id)
}

// TouchCustomerLogin records a successful customer login.
func (s *Store) TouchCustomerLogin(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE customers SET last_login_at = ? WHERE id = ?`, tsUTC(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: touch customer login: %w", err)
	}
	return nil
}

// DeleteCustomer removes a customer; historical orders keep their email
// (customer_id is set to NULL by the schema).
func (s *Store) DeleteCustomer(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM customers WHERE id = ?`, id)
	if err != nil {
		return wrapConstraintError("delete customer", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: customer %d", ErrNotFound, id)
	}
	return nil
}

// CustomerLifetimeValue sums delivered+paid order totals for a customer.
func (s *Store) CustomerLifetimeValue(ctx context.Context, customerID int64) (int64, error) {
	var total sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT SUM(total_cents) FROM orders
		 WHERE customer_id = ? AND status IN ('paid', 'packed', 'shipped', 'delivered')`,
		customerID).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("store: lifetime value: %w", err)
	}
	return total.Int64, nil
}

// ---------------------------------------------------------------------------
// Admins
// ---------------------------------------------------------------------------

const adminCols = `id, email, name, password_hash, role, failed_attempts, locked_until, created_at, last_login_at`

func scanAdmin(scan func(dest ...any) error) (*Admin, error) {
	var (
		a            Admin
		locked, last sql.NullString
		createdAt    string
	)
	if err := scan(&a.ID, &a.Email, &a.Name, &a.PasswordHash, &a.Role,
		&a.FailedAttempts, &locked, &createdAt, &last); err != nil {
		return nil, err
	}
	a.CreatedAt, _ = parseTS(createdAt)
	if t, err := parseTSOrNull(locked); err == nil {
		a.LockedUntil = t
	}
	if t, err := parseTSOrNull(last); err == nil {
		a.LastLoginAt = t
	}
	return &a, nil
}

// GetAdminByEmail fetches an admin by unique email (login lookups).
func (s *Store) GetAdminByEmail(ctx context.Context, email string) (*Admin, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+adminCols+` FROM admins WHERE email = ?`,
		strings.ToLower(strings.TrimSpace(email)))
	a, err := scanAdmin(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: admin %q", ErrNotFound, email)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get admin by email: %w", err)
	}
	return a, nil
}

// GetAdmin fetches an admin by id.
func (s *Store) GetAdmin(ctx context.Context, id int64) (*Admin, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+adminCols+` FROM admins WHERE id = ?`, id)
	a, err := scanAdmin(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: admin %d", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("store: get admin: %w", err)
	}
	return a, nil
}

// ListAdmins returns all admins ordered by id.
func (s *Store) ListAdmins(ctx context.Context) ([]Admin, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+adminCols+` FROM admins ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list admins: %w", err)
	}
	defer rows.Close()
	var out []Admin
	for rows.Next() {
		a, err := scanAdmin(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("store: list admins: %w", err)
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// CreateAdmin inserts an admin account.
func (s *Store) CreateAdmin(ctx context.Context, email, name, passwordHash, role string) (*Admin, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return nil, errors.New("store: admin email is required")
	}
	if role == "" {
		role = "admin"
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO admins (email, name, password_hash, role, created_at) VALUES (?, ?, ?, ?, ?)`,
		email, name, passwordHash, role, tsUTC(time.Now()))
	if err != nil {
		return nil, wrapConstraintError("create admin", err)
	}
	return s.GetAdminByEmail(ctx, email)
}

// UpdateAdminLogin records a successful login: clears failed attempts and
// the lock, and stamps last_login_at.
func (s *Store) UpdateAdminLogin(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE admins SET failed_attempts = 0, locked_until = NULL, last_login_at = ? WHERE id = ?`,
		tsUTC(time.Now()), id)
	if err != nil {
		return fmt.Errorf("store: update admin login: %w", err)
	}
	return nil
}

// RecordFailedLogin increments the failed-attempt counter and, once the
// threshold is reached, locks the account until the given time.
func (s *Store) RecordFailedLogin(ctx context.Context, id int64, threshold int, lockUntil time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE admins
		 SET failed_attempts = failed_attempts + 1,
		     locked_until = CASE WHEN failed_attempts + 1 >= ? THEN ? ELSE locked_until END
		 WHERE id = ?`,
		threshold, tsUTC(lockUntil), id)
	if err != nil {
		return fmt.Errorf("store: record failed login: %w", err)
	}
	return nil
}

// UnlockAdmin clears the lock and the failed-attempt counter.
func (s *Store) UnlockAdmin(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE admins SET failed_attempts = 0, locked_until = NULL WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: unlock admin: %w", err)
	}
	return nil
}

// UpdateAdminPassword replaces the password hash.
func (s *Store) UpdateAdminPassword(ctx context.Context, id int64, passwordHash string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE admins SET password_hash = ? WHERE id = ?`, passwordHash, id)
	if err != nil {
		return fmt.Errorf("store: update admin password: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Customer administration
// ---------------------------------------------------------------------------

// SetCustomerLocked suspends or restores a shopper account. The lock reason
// is recorded for the audit trail and the admin panel.
func (s *Store) SetCustomerLocked(ctx context.Context, id int64, locked bool, reason string) (*Customer, error) {
	var (
		lockedAt  sql.NullString
		lockedVal int
	)
	if locked {
		lockedAt = sql.NullString{String: tsUTC(time.Now()), Valid: true}
		lockedVal = 1
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE customers SET locked = ?, locked_at = ?, locked_reason = ? WHERE id = ?`,
		lockedVal, lockedAt, strings.TrimSpace(reason), id)
	if err != nil {
		return nil, wrapConstraintError("lock customer", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, fmt.Errorf("%w: customer %d", ErrNotFound, id)
	}
	return s.GetCustomer(ctx, id)
}

// CustomerNames resolves a batch of customer ids to display names in one
// query (order lists show the shopper without an N+1 lookup). Ids without a
// row are simply absent from the map.
func (s *Store) CustomerNames(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	ids = dedupeIDs(ids)
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, COALESCE(NULLIF(name, ''), email) FROM customers WHERE id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: customer names: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("store: scan customer name: %w", err)
		}
		out[id] = name
	}
	return out, rows.Err()
}

// dedupeIDs removes duplicates and non-positive ids while keeping order.
func dedupeIDs(ids []int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
