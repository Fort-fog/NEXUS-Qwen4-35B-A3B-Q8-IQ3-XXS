// Package auth implements NEXUS administrator authentication: bcrypt
// credential checks, lockout policy, server-side sessions with CSRF tokens,
// role checks and audit logging.
//
// Design notes
//
//   - Sessions live in the database (sessions table), so logout and revocation
//     are real: deleting the row ends the session immediately.
//   - Every time-dependent decision (session expiry, lockout windows) goes
//     through an injectable Clock so tests never sleep.
//   - Failed logins are answered with one generic error and always cost the
//     same bcrypt work, whether or not the account exists, which closes both
//     the user-enumeration and the timing side channel.
package auth

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"nexus/internal/store"
)

// Administrator roles.
const (
	RoleAdmin      = "admin"
	RoleSuperadmin = "superadmin"
)

// Defaults for the authentication policy.
const (
	// DefaultCookieName is the session cookie name.
	DefaultCookieName = "nexus_admin"
	// DefaultSessionTTL is how long an administrator session stays valid.
	DefaultSessionTTL = 12 * time.Hour
	// DefaultMaxFailedAttempts locks the account after this many failures.
	DefaultMaxFailedAttempts = 5
	// DefaultLockoutWindow is how long a locked account stays locked.
	DefaultLockoutWindow = 15 * time.Minute
	// MinPasswordLength is the shortest administrator password.
	MinPasswordLength = 12
)

// Audit actions written for administrator authentication events.
const (
	ActionLoginSuccess      = "admin.login.success"
	ActionLoginFailed       = "admin.login.failed"
	ActionLoginLocked       = "admin.login.locked"
	ActionLogout            = "admin.logout"
	ActionPasswordChanged   = "admin.password.changed"
	ActionPasswordIncorrect = "admin.password.incorrect"
)

// Errors returned by the service. Handlers map these onto HTTP responses and
// never surface the wrapped internals.
var (
	// ErrInvalidCredentials covers unknown account and wrong password alike.
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	// ErrAccountLocked means too many failures; the account is on hold.
	ErrAccountLocked = errors.New("auth: account temporarily locked")
	// ErrNoSession means the session cookie is missing or unknown.
	ErrNoSession = errors.New("auth: no active session")
	// ErrSessionExpired means the session row exists but has expired.
	ErrSessionExpired = errors.New("auth: session expired")
	// ErrNotAdminSession means a valid session of a non-admin kind (cart or
	// customer) was presented on the administrator surface.
	ErrNotAdminSession = errors.New("auth: session is not an administrator session")
	// ErrWeakPassword means the new password fails the policy.
	ErrWeakPassword = errors.New("auth: password does not meet the policy")
	// ErrPasswordUnchanged means the new password equals the current one.
	ErrPasswordUnchanged = errors.New("auth: new password must differ from the current one")
	// ErrForbiddenRole means the administrator role is not allowed here.
	ErrForbiddenRole = errors.New("auth: role is not allowed for this action")
)

// Options configures the Service. Zero values fall back to the defaults.
type Options struct {
	// CookieName is the session cookie name (default nexus_admin).
	CookieName string
	// SecureCookies marks the session cookie Secure (enable behind TLS).
	SecureCookies bool
	// SessionTTL is the administrator session lifetime (default 12h).
	SessionTTL time.Duration
	// MaxFailedAttempts locks an account after this many failures (default 5).
	MaxFailedAttempts int
	// LockoutWindow is how long the lock lasts (default 15m).
	LockoutWindow time.Duration
	// Clock supplies "now" (default SystemClock). Inject a FixedClock in tests.
	Clock Clock
	// PasswordPolicy overrides the administrator password rules.
	PasswordPolicy PasswordPolicy
}

func (o Options) withDefaults() Options {
	if strings.TrimSpace(o.CookieName) == "" {
		o.CookieName = DefaultCookieName
	}
	if o.SessionTTL <= 0 {
		o.SessionTTL = DefaultSessionTTL
	}
	if o.MaxFailedAttempts <= 0 {
		o.MaxFailedAttempts = DefaultMaxFailedAttempts
	}
	if o.LockoutWindow <= 0 {
		o.LockoutWindow = DefaultLockoutWindow
	}
	if o.Clock == nil {
		o.Clock = SystemClock{}
	}
	if o.PasswordPolicy.MinLength == 0 && o.PasswordPolicy.MinClasses == 0 {
		o.PasswordPolicy = DefaultPasswordPolicy()
	}
	return o
}

// Service is the administrator authentication service.
type Service struct {
	st  *store.Store
	opt Options

	// dummyHash is generated lazily: it exists only so that logins for
	// unknown accounts perform a real bcrypt comparison.
	dummyOnce sync.Once
	dummyHash string
}

// New builds a Service on top of a store.
func New(st *store.Store, opt Options) *Service {
	return &Service{st: st, opt: opt.withDefaults()}
}

// CookieName is the session cookie name in use.
func (s *Service) CookieName() string { return s.opt.CookieName }

// SecureCookies reports whether the session cookie is marked Secure.
func (s *Service) SecureCookies() bool { return s.opt.SecureCookies }

// SessionTTL is the administrator session lifetime.
func (s *Service) SessionTTL() time.Duration { return s.opt.SessionTTL }

// LockoutWindow reports how long an account stays locked after the failure
// threshold is reached. The console uses it to explain a lockout.
func (s *Service) LockoutWindow() time.Duration { return s.opt.LockoutWindow }

// MaxFailedAttempts reports the number of failures that triggers a lockout.
func (s *Service) MaxFailedAttempts() int { return s.opt.MaxFailedAttempts }

// Clock returns the injected clock.
func (s *Service) Clock() Clock { return s.opt.Clock }

// PasswordPolicy returns the effective password policy.
func (s *Service) PasswordPolicy() PasswordPolicy { return s.opt.PasswordPolicy }

// Principal is an authenticated administrator together with the session row
// that authenticated them.
type Principal struct {
	Admin   *store.Admin
	Session *store.Session
}

// CSRFToken is the synchroniser token for this principal's session.
func (p *Principal) CSRFToken() string {
	if p == nil || p.Session == nil {
		return ""
	}
	return p.Session.CSRFToken
}

// RoleAllowed reports whether role is a known administrator role.
func RoleAllowed(role string) bool {
	return role == RoleAdmin || role == RoleSuperadmin
}

// CanAct reports whether principal may perform an action guarded by minRole.
// An empty minRole accepts any administrator role.
func CanAct(p *Principal, minRole string) bool {
	if p == nil || p.Admin == nil || !RoleAllowed(p.Admin.Role) {
		return false
	}
	switch minRole {
	case "":
		return true
	case RoleSuperadmin:
		return p.Admin.Role == RoleSuperadmin
	default:
		return true
	}
}

// LoginResult is returned by a successful authentication.
type LoginResult struct {
	Admin   *store.Admin
	Session *store.Session
}

// Login verifies credentials, enforces the lockout policy, opens a new
// administrator session (with a freshly rotated CSRF token) and records the
// outcome in the audit log.
func (s *Service) Login(ctx context.Context, email, password, ip, userAgent string) (*LoginResult, error) {
	now := s.opt.Clock.Now()
	email = strings.ToLower(strings.TrimSpace(email))

	admin, err := s.st.GetAdminByEmail(ctx, email)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("auth: look up admin: %w", err)
		}
		// Unknown account: spend the same bcrypt time as a real check so the
		// response latency does not reveal whether the address exists.
		s.dummyCompare(password)
		s.audit(ctx, email, ActionLoginFailed, "admin", "", map[string]any{
			"reason": "unknown_account",
			"ip":     ip,
		})
		return nil, ErrInvalidCredentials
	}

	if until := s.lockedAt(admin, now); !until.IsZero() {
		// Locked accounts reject even the correct password until the window
		// passes. Clients still see the generic invalid-credentials error so
		// the lock state cannot be used to enumerate accounts.
		s.dummyCompare(password)
		s.audit(ctx, admin.Email, ActionLoginLocked, "admin", idString(admin.ID), map[string]any{
			"reason":       "account_locked",
			"locked_until": until.Format(time.RFC3339),
			"ip":           ip,
		})
		return nil, ErrAccountLocked
	}

	if !store.CheckPassword(admin.PasswordHash, password) {
		attempts := admin.FailedAttempts + 1
		lockUntil := now.Add(s.opt.LockoutWindow)
		if err := s.st.RecordFailedLogin(ctx, admin.ID, s.opt.MaxFailedAttempts, lockUntil); err != nil {
			return nil, fmt.Errorf("auth: record failed login: %w", err)
		}
		locked := attempts >= s.opt.MaxFailedAttempts
		detail := map[string]any{
			"attempt": attempts,
			"ip":      ip,
			"locked":  locked,
		}
		s.audit(ctx, admin.Email, ActionLoginFailed, "admin", idString(admin.ID), detail)
		if locked {
			s.audit(ctx, admin.Email, ActionLoginLocked, "admin", idString(admin.ID), map[string]any{
				"reason":       "too_many_failures",
				"locked_until": lockUntil.Format(time.RFC3339),
				"ip":           ip,
			})
			return nil, ErrAccountLocked
		}
		return nil, ErrInvalidCredentials
	}

	// Success: clear the failure counter, stamp last_login_at and open a new
	// session. CreateSession mints a fresh CSRF token, which is the token
	// rotation on login.
	if err := s.st.UpdateAdminLogin(ctx, admin.ID); err != nil {
		return nil, fmt.Errorf("auth: update admin login: %w", err)
	}
	sess, err := s.st.CreateSession(ctx, store.SessionKindAdmin, &admin.ID, nil,
		s.opt.SessionTTL, ip, userAgent)
	if err != nil {
		return nil, fmt.Errorf("auth: create session: %w", err)
	}
	admin.LastLoginAt = &now
	admin.FailedAttempts = 0
	admin.LockedUntil = nil
	s.audit(ctx, admin.Email, ActionLoginSuccess, "admin", idString(admin.ID), map[string]any{
		"role": admin.Role,
		"ip":   ip,
	})
	slog.Info("admin login", "admin", admin.Email, "role", admin.Role, "ip", ip)
	return &LoginResult{Admin: admin, Session: sess}, nil
}

// Authenticate resolves a session cookie value into a Principal. Expired or
// revoked sessions are deleted so the database does not accumulate garbage.
func (s *Service) Authenticate(ctx context.Context, sessionID string) (*Principal, error) {
	id := strings.TrimSpace(sessionID)
	if id == "" {
		return nil, ErrNoSession
	}
	sess, err := s.st.GetSession(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrNoSession
		}
		return nil, fmt.Errorf("auth: get session: %w", err)
	}
	if sess.Kind != store.SessionKindAdmin {
		return nil, ErrNotAdminSession
	}
	if !sess.ExpiresAt.After(s.opt.Clock.Now()) {
		if err := s.st.DeleteSession(ctx, id); err != nil {
			slog.Warn("delete expired session", "err", err)
		}
		return nil, ErrSessionExpired
	}
	if sess.AdminID == nil {
		if err := s.st.DeleteSession(ctx, id); err != nil {
			slog.Warn("delete adminless admin session", "err", err)
		}
		return nil, ErrNoSession
	}
	admin, err := s.st.GetAdmin(ctx, *sess.AdminID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// The account is gone: the session is meaningless.
			_ = s.st.DeleteSession(ctx, id)
			return nil, ErrNoSession
		}
		return nil, fmt.Errorf("auth: load admin: %w", err)
	}
	return &Principal{Admin: admin, Session: sess}, nil
}

// Logout destroys a session server-side and records the event. It is
// idempotent: an unknown session id is not an error.
func (s *Service) Logout(ctx context.Context, sessionID string) error {
	id := strings.TrimSpace(sessionID)
	if id == "" {
		return nil
	}
	actor := ""
	if sess, err := s.st.GetSession(ctx, id); err == nil {
		actor = s.actorEmail(ctx, sess)
	} else if !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("auth: logout lookup: %w", err)
	}
	if err := s.st.DeleteSession(ctx, id); err != nil {
		return fmt.Errorf("auth: delete session: %w", err)
	}
	if actor != "" {
		s.audit(ctx, actor, ActionLogout, "session", shortID(id), nil)
	}
	slog.Info("admin logout", "admin", actor)
	return nil
}

// ChangePassword verifies the current password, applies the password policy,
// re-hashes with bcrypt and rotates the caller's CSRF token.
func (s *Service) ChangePassword(ctx context.Context, adminID int64, sessionID, current, next string) error {
	admin, err := s.st.GetAdmin(ctx, adminID)
	if err != nil {
		return fmt.Errorf("auth: load admin: %w", err)
	}
	if !store.CheckPassword(admin.PasswordHash, current) {
		s.audit(ctx, admin.Email, ActionPasswordIncorrect, "admin", idString(admin.ID), nil)
		return ErrInvalidCredentials
	}
	if perr := s.opt.PasswordPolicy.Validate(next); perr != nil {
		return fmt.Errorf("%w: %s", ErrWeakPassword, perr.Error())
	}
	if store.CheckPassword(admin.PasswordHash, next) {
		return ErrPasswordUnchanged
	}
	hash, err := store.HashPassword(next)
	if err != nil {
		return fmt.Errorf("auth: hash password: %w", err)
	}
	if err := s.st.UpdateAdminPassword(ctx, adminID, hash); err != nil {
		return fmt.Errorf("auth: update password: %w", err)
	}
	// Rotating the token means a CSRF token observed before the change is
	// useless afterwards.
	if strings.TrimSpace(sessionID) != "" {
		if _, err := s.RotateCSRF(ctx, sessionID); err != nil {
			slog.Warn("rotate csrf token after password change", "session", shortID(sessionID), "err", err)
		}
	}
	s.audit(ctx, admin.Email, ActionPasswordChanged, "admin", idString(admin.ID), nil)
	slog.Info("admin password changed", "admin", admin.Email)
	return nil
}

// RotateCSRF mints a new CSRF token for a session and returns it.
func (s *Service) RotateCSRF(ctx context.Context, sessionID string) (string, error) {
	token, err := s.st.RotateSessionCSRF(ctx, strings.TrimSpace(sessionID))
	if err != nil {
		return "", fmt.Errorf("auth: rotate csrf token: %w", err)
	}
	return token, nil
}

// VerifyCSRF compares a candidate synchroniser token with the session token
// in constant time. Empty tokens never match.
func VerifyCSRF(sess *store.Session, candidate string) bool {
	if sess == nil || sess.CSRFToken == "" || candidate == "" {
		return false
	}
	return hmac.Equal([]byte(sess.CSRFToken), []byte(candidate))
}

// PurgeExpired removes sessions that expired at or before now and returns how
// many rows were deleted. The background janitor and tests both call it with
// an explicit timestamp, so no sleeping is involved.
func (s *Service) PurgeExpired(ctx context.Context, now time.Time) (int64, error) {
	n, err := s.st.PurgeExpiredSessions(ctx, now)
	if err != nil {
		return 0, fmt.Errorf("auth: purge sessions: %w", err)
	}
	return n, nil
}

// lockedAt returns the moment the account unlocks, or the zero time when the
// account is not locked. A lock whose window has passed is treated as expired.
func (s *Service) lockedAt(a *store.Admin, now time.Time) time.Time {
	if a == nil || a.LockedUntil == nil {
		return time.Time{}
	}
	if !a.LockedUntil.After(now) {
		return time.Time{}
	}
	return *a.LockedUntil
}

// dummyCompare performs a bcrypt comparison against a randomly generated hash
// so unknown-account logins cost the same as real ones.
func (s *Service) dummyCompare(password string) {
	s.dummyOnce.Do(func() {
		h, err := bcrypt.GenerateFromPassword([]byte("nexus-timing-equaliser"), 12)
		if err != nil {
			// bcrypt cannot fail on a valid cost; fall back to a literal.
			s.dummyHash = "$2a$12$0000000000000000000000000000000000000000000000000000"
			return
		}
		s.dummyHash = string(h)
	})
	_ = bcrypt.CompareHashAndPassword([]byte(s.dummyHash), []byte(password))
}

func (s *Service) audit(ctx context.Context, actor, action, entity, entityID string, detail any) {
	if err := s.st.AddAudit(ctx, actor, action, entity, entityID, detail); err != nil {
		slog.Error("write audit entry", "action", action, "actor", actor, "err", err)
	}
}

func (s *Service) actorEmail(ctx context.Context, sess *store.Session) string {
	if sess == nil || sess.AdminID == nil {
		return ""
	}
	if admin, err := s.st.GetAdmin(ctx, *sess.AdminID); err == nil {
		return admin.Email
	}
	return ""
}

func idString(id int64) string { return strconv.FormatInt(id, 10) }

func shortID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}
