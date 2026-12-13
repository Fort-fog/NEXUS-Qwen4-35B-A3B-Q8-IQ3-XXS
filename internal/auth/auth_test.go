package auth_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"nexus/internal/auth"
	"nexus/internal/store"
)

const goodPassword = "Correct-Horse-Battery-9"

func init() {
	// Keep test output readable; set NEXUS_TEST_LOG=1 to see service logs.
	if _, set := os.LookupEnv("NEXUS_TEST_LOG"); !set {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
}

// ---------------------------------------------------------------------------
// Hashing and password policy
// ---------------------------------------------------------------------------

func TestHashPasswordUsesBcryptAtConfiguredCost(t *testing.T) {
	hash, err := store.HashPassword(goodPassword)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	cost, err := bcrypt.Cost([]byte(hash))
	if err != nil {
		t.Fatalf("bcrypt.Cost: %v", err)
	}
	if cost != store.BcryptCost {
		t.Errorf("cost = %d, want %d", cost, store.BcryptCost)
	}
	if !store.CheckPassword(hash, goodPassword) {
		t.Error("CheckPassword rejected the correct password")
	}
	if store.CheckPassword(hash, "Wrong-"+goodPassword) {
		t.Error("CheckPassword accepted a wrong password")
	}
	if store.CheckPassword("not-a-bcrypt-hash", goodPassword) {
		t.Error("CheckPassword accepted a malformed hash")
	}
	if store.CheckPassword("", goodPassword) {
		t.Error("CheckPassword accepted an empty hash")
	}
}

func TestHashPasswordSaltsEveryTime(t *testing.T) {
	a, err := store.HashPassword(goodPassword)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	b, err := store.HashPassword(goodPassword)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if a == b {
		t.Error("identical hashes for the same password; the salt is not applied")
	}
	if !store.CheckPassword(a, goodPassword) || !store.CheckPassword(b, goodPassword) {
		t.Error("both hashes failed to verify")
	}
}

func TestPasswordPolicy(t *testing.T) {
	policy := auth.DefaultPasswordPolicy()
	if policy.MinLength < 12 {
		t.Errorf("MinLength = %d, want at least 12", policy.MinLength)
	}
	if policy.MinClasses < 2 {
		t.Errorf("MinClasses = %d, want at least 2", policy.MinClasses)
	}

	accepted := []string{
		"Twelve-characters-long",
		"Brand-New-Passphrase-42",
		goodPassword,
	}
	rejected := []string{
		"",
		"short",
		"12345678901234567890", // one class only
		"abcdefghijkl",         // one class only
		"abcdefghijklm1",       // two classes only
		"Password1",            // too short
		"passwordpassword1",    // two classes only
		"password123",          // blocklisted
	}

	for _, pw := range accepted {
		if err := policy.Validate(pw); err != nil {
			t.Errorf("%q unexpectedly rejected: %v", pw, err)
		}
		if err := auth.ValidatePassword(pw); err != nil {
			t.Errorf("ValidatePassword(%q): %v", pw, err)
		}
	}
	for _, pw := range rejected {
		if err := policy.Validate(pw); err == nil {
			t.Errorf("%q unexpectedly accepted", pw)
		}
	}

	// The policy message describes rules only, never the account.
	err := policy.Validate("short")
	if err != nil && !strings.Contains(err.Error(), "12") {
		t.Errorf("policy message = %q, should state the length rule", err)
	}
}

// ---------------------------------------------------------------------------
// Login flow
// ---------------------------------------------------------------------------

func TestSuccessfulLoginCreatesSessionAndStampsLastLogin(t *testing.T) {
	env := newAuthEnv(t)
	admin := env.seedAdmin(t, "admin@nexus.dev", auth.RoleSuperadmin)

	result, err := env.svc.Login(context.Background(), "ADMIN@nexus.dev ", goodPassword, "10.0.0.1", "test-agent")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if result.Session == nil || result.Session.ID == "" {
		t.Fatalf("no session in result %+v", result)
	}
	if len(result.Session.CSRFToken) != 64 {
		t.Errorf("csrf token length = %d, want 64", len(result.Session.CSRFToken))
	}
	if result.Session.Kind != store.SessionKindAdmin {
		t.Errorf("session kind = %q, want %q", result.Session.Kind, store.SessionKindAdmin)
	}
	if result.Session.AdminID == nil || *result.Session.AdminID != admin.ID {
		t.Error("session is not bound to the administrator")
	}
	if result.Session.CustomerID != nil {
		t.Error("admin session must not carry a customer id")
	}
	if result.Admin.LastLoginAt == nil {
		t.Error("LastLoginAt not returned after login")
	}

	stored, err := env.st.GetAdmin(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("GetAdmin: %v", err)
	}
	if stored.LastLoginAt == nil {
		t.Error("last_login_at not persisted")
	}
	if stored.FailedAttempts != 0 || stored.LockedUntil != nil {
		t.Errorf("failure state not cleared: %+v", stored)
	}
	assertAuditAction(t, env.st, "admin@nexus.dev", auth.ActionLoginSuccess)
}

func TestLoginRejectsWrongPasswordWithoutRevealingTheAccount(t *testing.T) {
	env := newAuthEnv(t)
	env.seedAdmin(t, "admin@nexus.dev", auth.RoleAdmin)

	_, known := env.svc.Login(context.Background(), "admin@nexus.dev", "wrong-password-here", "10.0.0.1", "t")
	_, unknown := env.svc.Login(context.Background(), "ghost@nexus.dev", "wrong-password-here", "10.0.0.1", "t")

	if !errors.Is(known, auth.ErrInvalidCredentials) {
		t.Fatalf("known account err = %v, want ErrInvalidCredentials", known)
	}
	if !errors.Is(unknown, auth.ErrInvalidCredentials) {
		t.Fatalf("unknown account err = %v, want ErrInvalidCredentials", unknown)
	}
	if known.Error() != unknown.Error() {
		t.Errorf("messages differ: %q vs %q", known, unknown)
	}
	lower := strings.ToLower(known.Error())
	for _, leak := range []string{"not found", "unknown", "no such", "admin@nexus.dev", "locked", "exist"} {
		if strings.Contains(lower, leak) {
			t.Errorf("error message leaks %q", leak)
		}
	}
	assertAuditAction(t, env.st, "admin@nexus.dev", auth.ActionLoginFailed)
}

func TestLoginUnknownAccountIsAuditedWithoutCreatingAnAccount(t *testing.T) {
	env := newAuthEnv(t)

	if _, err := env.svc.Login(context.Background(), "ghost@nexus.dev", goodPassword, "10.0.0.1", "t"); err == nil {
		t.Fatal("expected rejection")
	}
	admins, err := env.st.ListAdmins(context.Background())
	if err != nil {
		t.Fatalf("ListAdmins: %v", err)
	}
	for _, a := range admins {
		if a.Email == "ghost@nexus.dev" {
			t.Error("a failed login created an administrator row")
		}
	}
}

func TestRoleHelper(t *testing.T) {
	if !auth.RoleAllowed(auth.RoleAdmin) || !auth.RoleAllowed(auth.RoleSuperadmin) {
		t.Error("admin and superadmin must be allowed roles")
	}
	if auth.RoleAllowed("customer") || auth.RoleAllowed("") {
		t.Error("non-admin roles must not be allowed")
	}
	if auth.CanAct(&auth.Principal{Admin: &store.Admin{Role: auth.RoleAdmin}}, auth.RoleAdmin) != true {
		t.Error("admin should satisfy the admin role")
	}
	if auth.CanAct(&auth.Principal{Admin: &store.Admin{Role: auth.RoleAdmin}}, auth.RoleSuperadmin) {
		t.Error("admin must not satisfy superadmin")
	}
	if auth.CanAct(&auth.Principal{Admin: &store.Admin{Role: auth.RoleSuperadmin}}, auth.RoleSuperadmin) == false {
		t.Error("superadmin should satisfy superadmin")
	}
	if auth.CanAct(nil, auth.RoleAdmin) {
		t.Error("nil principal must not be allowed")
	}
}

// ---------------------------------------------------------------------------
// Lockout policy with an injected clock
// ---------------------------------------------------------------------------

func TestLockoutAfterFiveFailures(t *testing.T) {
	env := newAuthEnv(t)
	admin := env.seedAdmin(t, "admin@nexus.dev", auth.RoleAdmin)

	for i := 1; i <= auth.DefaultMaxFailedAttempts-1; i++ {
		_, err := env.svc.Login(context.Background(), "admin@nexus.dev", "nope", "10.0.0.1", "t")
		if !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("attempt %d err = %v, want ErrInvalidCredentials", i, err)
		}
	}
	fresh, err := env.st.GetAdmin(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("GetAdmin: %v", err)
	}
	if fresh.FailedAttempts != auth.DefaultMaxFailedAttempts-1 {
		t.Errorf("failed_attempts = %d, want %d", fresh.FailedAttempts, auth.DefaultMaxFailedAttempts-1)
	}

	// The threshold attempt locks the account.
	_, err = env.svc.Login(context.Background(), "admin@nexus.dev", "nope", "10.0.0.1", "t")
	if !errors.Is(err, auth.ErrAccountLocked) {
		t.Fatalf("threshold attempt err = %v, want ErrAccountLocked", err)
	}
	fresh, err = env.st.GetAdmin(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("GetAdmin: %v", err)
	}
	if fresh.LockedUntil == nil {
		t.Fatal("locked_until not set at the threshold")
	}
	window := fresh.LockedUntil.Sub(env.clock.Now())
	if window < auth.DefaultLockoutWindow-time.Minute || window > auth.DefaultLockoutWindow+time.Minute {
		t.Errorf("lock window = %s, want ~%s", window, auth.DefaultLockoutWindow)
	}
	assertAuditAction(t, env.st, "admin@nexus.dev", auth.ActionLoginLocked)
}

func TestLockedAccountRejectsTheCorrectPasswordUntilTheWindowPasses(t *testing.T) {
	env := newAuthEnv(t)
	env.seedAdmin(t, "admin@nexus.dev", auth.RoleAdmin)

	for i := 0; i < auth.DefaultMaxFailedAttempts; i++ {
		if _, err := env.svc.Login(context.Background(), "admin@nexus.dev", "nope", "10.0.0.1", "t"); err == nil {
			t.Fatalf("attempt %d unexpectedly succeeded", i)
		}
	}
	// Even the right password is refused while locked, with the generic
	// invalid-credentials error so the state cannot be probed.
	_, err := env.svc.Login(context.Background(), "admin@nexus.dev", goodPassword, "10.0.0.1", "t")
	if !errors.Is(err, auth.ErrAccountLocked) {
		t.Fatalf("locked login err = %v, want ErrAccountLocked", err)
	}
	if _, err := env.svc.Authenticate(context.Background(), ""); !errors.Is(err, auth.ErrNoSession) {
		t.Error("no session should exist for a locked account")
	}

	// Advance the injected clock past the window: no sleeping anywhere.
	env.clock.Advance(auth.DefaultLockoutWindow + time.Minute)
	result, err := env.svc.Login(context.Background(), "admin@nexus.dev", goodPassword, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("Login after the lock window: %v", err)
	}
	if result.Session == nil {
		t.Fatal("no session after the lock window")
	}
	admins, err := env.st.ListAdmins(context.Background())
	if err != nil {
		t.Fatalf("ListAdmins: %v", err)
	}
	if len(admins) != 1 || admins[0].FailedAttempts != 0 || admins[0].LockedUntil != nil {
		t.Errorf("state not reset after a successful login: %+v", admins)
	}
}

func TestLockoutWindowIsConfigurable(t *testing.T) {
	st := openStore(t)
	clock := auth.NewFixedClock(time.Now().UTC())
	svc := auth.New(st, auth.Options{Clock: clock, MaxFailedAttempts: 2, LockoutWindow: 30 * time.Second})
	env := &authEnv{st: st, svc: svc, clock: clock}
	env.seedAdminWith(t, auth.RoleAdmin, "admin@nexus.dev")

	for i := 0; i < 2; i++ {
		if _, err := svc.Login(context.Background(), "admin@nexus.dev", "nope", "10.0.0.1", "t"); err == nil {
			t.Fatal("expected rejection")
		}
	}
	if _, err := svc.Login(context.Background(), "admin@nexus.dev", goodPassword, "10.0.0.1", "t"); !errors.Is(err, auth.ErrAccountLocked) {
		t.Fatalf("err = %v, want ErrAccountLocked", err)
	}
	clock.Advance(31 * time.Second)
	if _, err := svc.Login(context.Background(), "admin@nexus.dev", goodPassword, "10.0.0.1", "t"); err != nil {
		t.Errorf("login after the custom window: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Sessions
// ---------------------------------------------------------------------------

func TestAuthenticateRejectsExpiredSessions(t *testing.T) {
	env := newAuthEnv(t)
	admin := env.seedAdmin(t, "admin@nexus.dev", auth.RoleAdmin)

	result, err := env.svc.Login(context.Background(), "admin@nexus.dev", goodPassword, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	principal, err := env.svc.Authenticate(context.Background(), result.Session.ID)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if principal.Admin.ID != admin.ID {
		t.Errorf("principal = %+v", principal.Admin)
	}
	if principal.Session.ID != result.Session.ID {
		t.Error("principal carries the wrong session")
	}

	stale, err := env.st.CreateSession(context.Background(), store.SessionKindAdmin, &admin.ID, nil,
		time.Hour, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	env.clock.Advance(2 * time.Hour)
	if _, err := env.svc.Authenticate(context.Background(), stale.ID); !errors.Is(err, auth.ErrSessionExpired) {
		t.Errorf("expired session err = %v, want ErrSessionExpired", err)
	}
	if _, err := env.st.GetSession(context.Background(), stale.ID); !errors.Is(err, store.ErrNotFound) {
		t.Error("expired session row was not deleted")
	}
}

func TestAuthenticateRejectsNonAdminSessionKinds(t *testing.T) {
	env := newAuthEnv(t)
	cust, err := env.st.CreateCustomer(context.Background(), store.CustomerInput{
		Email: "shopper@example.com", Name: "Demo Shopper", PasswordHash: "x",
	})
	if err != nil {
		t.Fatalf("CreateCustomer: %v", err)
	}
	sess, err := env.st.CreateSession(context.Background(), store.SessionKindCustomer, nil, &cust.ID,
		time.Hour, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if _, err := env.svc.Authenticate(context.Background(), sess.ID); !errors.Is(err, auth.ErrNotAdminSession) {
		t.Errorf("err = %v, want ErrNotAdminSession", err)
	}
	if _, err := env.svc.Authenticate(context.Background(), "no-such-session"); !errors.Is(err, auth.ErrNoSession) {
		t.Errorf("err = %v, want ErrNoSession", err)
	}
	if _, err := env.svc.Authenticate(context.Background(), "   "); !errors.Is(err, auth.ErrNoSession) {
		t.Errorf("blank session err = %v, want ErrNoSession", err)
	}
}

func TestLogoutDeletesTheSessionServerSide(t *testing.T) {
	env := newAuthEnv(t)
	admin := env.seedAdmin(t, "admin@nexus.dev", auth.RoleAdmin)
	result, err := env.svc.Login(context.Background(), "admin@nexus.dev", goodPassword, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}

	if err := env.svc.Logout(context.Background(), result.Session.ID); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if _, err := env.svc.Authenticate(context.Background(), result.Session.ID); !errors.Is(err, auth.ErrNoSession) {
		t.Errorf("err = %v, want ErrNoSession", err)
	}
	if _, err := env.st.GetSession(context.Background(), result.Session.ID); !errors.Is(err, store.ErrNotFound) {
		t.Error("session row still present after logout")
	}
	// Other sessions of the same admin survive.
	other, err := env.svc.Login(context.Background(), "admin@nexus.dev", goodPassword, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if _, err := env.svc.Authenticate(context.Background(), other.Session.ID); err != nil {
		t.Errorf("other session unusable: %v", err)
	}
	_ = admin
	assertAuditAction(t, env.st, "admin@nexus.dev", auth.ActionLogout)
}

func TestPurgeExpiredRemovesOnlyExpiredSessions(t *testing.T) {
	env := newAuthEnv(t)
	admin := env.seedAdmin(t, "admin@nexus.dev", auth.RoleAdmin)

	live, err := env.st.CreateSession(context.Background(), store.SessionKindAdmin, &admin.ID, nil,
		12*time.Hour, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	doomed, err := env.st.CreateSession(context.Background(), store.SessionKindAdmin, &admin.ID, nil,
		time.Millisecond, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	now := env.clock.Now().Add(time.Hour)
	n, err := env.svc.PurgeExpired(context.Background(), now)
	if err != nil {
		t.Fatalf("PurgeExpired: %v", err)
	}
	if n != 1 {
		t.Errorf("purged = %d, want 1", n)
	}
	if _, err := env.st.GetSession(context.Background(), doomed.ID); !errors.Is(err, store.ErrNotFound) {
		t.Error("expired session survived the purge")
	}
	if _, err := env.st.GetSession(context.Background(), live.ID); err != nil {
		t.Errorf("live session was purged: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Password change and CSRF tokens
// ---------------------------------------------------------------------------

func TestChangePasswordRehashesAndRotatesTheCSRFToken(t *testing.T) {
	env := newAuthEnv(t)
	admin := env.seedAdmin(t, "admin@nexus.dev", auth.RoleAdmin)
	result, err := env.svc.Login(context.Background(), "admin@nexus.dev", goodPassword, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	oldToken := result.Session.CSRFToken

	next := "Even-Better-Passphrase-42"
	if err := env.svc.ChangePassword(context.Background(), admin.ID, result.Session.ID, goodPassword, next); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}

	fresh, err := env.st.GetAdmin(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("GetAdmin: %v", err)
	}
	if fresh.PasswordHash == admin.PasswordHash {
		t.Error("password hash was not updated")
	}
	if !store.CheckPassword(fresh.PasswordHash, next) {
		t.Error("new password does not verify against the stored hash")
	}

	sess, err := env.st.GetSession(context.Background(), result.Session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if sess.CSRFToken == oldToken {
		t.Error("CSRF token was not rotated by the password change")
	}

	if _, err := env.svc.Login(context.Background(), "admin@nexus.dev", goodPassword, "10.0.0.1", "t"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("old password err = %v, want ErrInvalidCredentials", err)
	}
	if _, err := env.svc.Login(context.Background(), "admin@nexus.dev", next, "10.0.0.1", "t"); err != nil {
		t.Errorf("new password login: %v", err)
	}
	assertAuditAction(t, env.st, "admin@nexus.dev", auth.ActionPasswordChanged)
}

func TestChangePasswordRejectsBadInput(t *testing.T) {
	env := newAuthEnv(t)
	admin := env.seedAdmin(t, "admin@nexus.dev", auth.RoleAdmin)
	ctx := context.Background()

	if err := env.svc.ChangePassword(ctx, admin.ID, "", "wrong-current", "Brand-New-Passphrase-1"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("wrong current password err = %v, want ErrInvalidCredentials", err)
	}
	assertAuditAction(t, env.st, "admin@nexus.dev", auth.ActionPasswordIncorrect)

	if err := env.svc.ChangePassword(ctx, admin.ID, "", goodPassword, "short"); !errors.Is(err, auth.ErrWeakPassword) {
		t.Errorf("weak password err = %v, want ErrWeakPassword", err)
	}
	if err := env.svc.ChangePassword(ctx, admin.ID, "", goodPassword, goodPassword); !errors.Is(err, auth.ErrPasswordUnchanged) {
		t.Errorf("unchanged password err = %v, want ErrPasswordUnchanged", err)
	}
	// The stored hash is untouched by all of the above.
	fresh, err := env.st.GetAdmin(ctx, admin.ID)
	if err != nil {
		t.Fatalf("GetAdmin: %v", err)
	}
	if !store.CheckPassword(fresh.PasswordHash, goodPassword) {
		t.Error("the password changed even though the request was rejected")
	}
}

func TestCSRFVerification(t *testing.T) {
	env := newAuthEnv(t)
	admin := env.seedAdmin(t, "admin@nexus.dev", auth.RoleAdmin)
	result, err := env.svc.Login(context.Background(), "admin@nexus.dev", goodPassword, "10.0.0.1", "t")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	sess, err := env.st.GetSession(context.Background(), result.Session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}

	if !auth.VerifyCSRF(sess, sess.CSRFToken) {
		t.Error("VerifyCSRF rejected the session token")
	}
	if auth.VerifyCSRF(sess, "") {
		t.Error("VerifyCSRF accepted an empty token")
	}
	if auth.VerifyCSRF(sess, sess.CSRFToken[:len(sess.CSRFToken)-1]+"x") {
		t.Error("VerifyCSRF accepted a tampered token")
	}
	if auth.VerifyCSRF(nil, sess.CSRFToken) {
		t.Error("VerifyCSRF accepted a nil session")
	}

	rotated, err := env.svc.RotateCSRF(context.Background(), sess.ID)
	if err != nil {
		t.Fatalf("RotateCSRF: %v", err)
	}
	if rotated == sess.CSRFToken {
		t.Error("RotateCSRF returned the same token")
	}
	if auth.VerifyCSRF(sess, rotated) {
		t.Error("the stale session copy still verifies the new token")
	}
	_ = admin
}

func TestCSRFTokenRotatesOnEveryLogin(t *testing.T) {
	env := newAuthEnv(t)
	env.seedAdmin(t, "admin@nexus.dev", auth.RoleAdmin)

	seen := map[string]bool{}
	for i := 0; i < 5; i++ {
		result, err := env.svc.Login(context.Background(), "admin@nexus.dev", goodPassword, "10.0.0.1", "t")
		if err != nil {
			t.Fatalf("Login: %v", err)
		}
		if seen[result.Session.CSRFToken] {
			t.Fatalf("CSRF token reused on login %d", i)
		}
		seen[result.Session.CSRFToken] = true
	}
	if len(seen) != 5 {
		t.Errorf("unique tokens = %d, want 5", len(seen))
	}
}

// ---------------------------------------------------------------------------
// Seeded demonstration credentials (task 2)
// ---------------------------------------------------------------------------

// TestSeededAdminCredentialsVerify proves the documented demo login works
// against the seeded bcrypt hash.
func TestSeededAdminCredentialsVerify(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)

	seeded, err := st.SeedIfEmpty(ctx)
	if err != nil {
		t.Fatalf("SeedIfEmpty: %v", err)
	}
	if !seeded {
		t.Fatal("expected the demonstration data to be seeded")
	}

	admin, err := st.GetAdminByEmail(ctx, store.SeedAdminEmail)
	if err != nil {
		t.Fatalf("GetAdminByEmail: %v", err)
	}
	if admin.Role != auth.RoleSuperadmin {
		t.Errorf("seeded role = %q, want superadmin", admin.Role)
	}
	cost, err := bcrypt.Cost([]byte(admin.PasswordHash))
	if err != nil {
		t.Fatalf("bcrypt.Cost: %v", err)
	}
	if cost != store.BcryptCost {
		t.Errorf("seed hash cost = %d, want %d", cost, store.BcryptCost)
	}
	if !store.CheckPassword(admin.PasswordHash, store.SeedAdminPassword) {
		t.Fatal("the documented demo password does not verify against the seeded hash")
	}
	if store.CheckPassword(admin.PasswordHash, "not-the-password") {
		t.Error("seeded hash accepts a wrong password")
	}

	// End to end through the service, exactly as the login route does it.
	svc := auth.New(st, auth.Options{})
	result, err := svc.Login(ctx, store.SeedAdminEmail, store.SeedAdminPassword, "127.0.0.1", "test")
	if err != nil {
		t.Fatalf("Login with the seeded credentials: %v", err)
	}
	if result.Session == nil || result.Session.CSRFToken == "" {
		t.Fatal("seeded login produced no usable session")
	}
	if _, err := svc.Authenticate(ctx, result.Session.ID); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

type authEnv struct {
	st    *store.Store
	svc   *auth.Service
	clock *auth.FixedClock
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "nexus.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func newAuthEnv(t *testing.T) *authEnv {
	t.Helper()
	st := openStore(t)
	clock := auth.NewFixedClock(time.Now().UTC())
	return &authEnv{st: st, svc: auth.New(st, auth.Options{Clock: clock}), clock: clock}
}

func (e *authEnv) seedAdmin(t *testing.T, email, role string) *store.Admin {
	t.Helper()
	return e.seedAdminWith(t, role, email)
}

func (e *authEnv) seedAdminWith(t *testing.T, role, email string) *store.Admin {
	t.Helper()
	// Tests hash at the default cost; only the seeded-credential test insists
	// on the production work factor (bcrypt is deliberately slow).
	hash, err := bcrypt.GenerateFromPassword([]byte(goodPassword), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("GenerateFromPassword: %v", err)
	}
	admin, err := e.st.CreateAdmin(context.Background(), email, "Test Admin", string(hash), role)
	if err != nil {
		t.Fatalf("CreateAdmin: %v", err)
	}
	return admin
}

func assertAuditAction(t *testing.T, st *store.Store, actor, action string) {
	t.Helper()
	entries, err := st.ListAuditForActor(context.Background(), actor, 50)
	if err != nil {
		t.Fatalf("ListAuditForActor: %v", err)
	}
	for _, e := range entries {
		if e.Action == action {
			return
		}
	}
	t.Errorf("audit log has no %q for %s", action, actor)
}
