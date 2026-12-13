package shop

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"nexus/internal/store"
)

// Customer session and password rules. The customer policy is deliberately
// lighter than the administrator policy (which requires 12 characters and
// three character classes): shoppers get a strong-but-usual rule, and the
// endpoints are rate limited and bcrypt-protected.
const (
	// MinCustomerPassword is the shortest accepted customer password.
	MinCustomerPassword = 8
	// MaxCustomerPassword bounds the password length so a huge input cannot
	// turn into unbounded bcrypt work.
	MaxCustomerPassword = 200
)

// CustomerAccount is the public shape of a signed-in shopper.
type CustomerAccount struct {
	ID        int64      `json:"id"`
	Email     string     `json:"email"`
	Name      string     `json:"name"`
	CreatedAt time.Time  `json:"created_at"`
	LastLogin *time.Time `json:"last_login_at,omitempty"`
}

// AccountView is the response of register/login/me.
type AccountView struct {
	Customer  CustomerAccount `json:"customer"`
	CSRFToken string          `json:"csrf_token"`
	SessionID string          `json:"-"`
}

func (c *CustomerAccount) fromCustomer(cust *store.Customer) {
	c.ID = cust.ID
	c.Email = cust.Email
	c.Name = cust.Name
	c.CreatedAt = cust.CreatedAt
	c.LastLogin = cust.LastLoginAt
}

// RegisterRequest is the payload of POST /api/register.
type RegisterRequest struct {
	Email    string `json:"email"`
	Name     string `json:"name"`
	Password string `json:"password"`
}

// LoginRequest is the payload of POST /api/login.
type LoginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// validateCustomerCredentials checks the register/login input.
func validateCustomerCredentials(email, password string) (string, error) {
	var errs ValidationErrors
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		errs = append(errs, FieldError{Field: "email", Message: "is required"})
	} else if _, err := mail.ParseAddress(email); err != nil || len(email) > 254 {
		errs = append(errs, FieldError{Field: "email", Message: "must be a valid email address"})
	}
	runes := []rune(password)
	if len(runes) < MinCustomerPassword {
		errs = append(errs, FieldError{Field: "password",
			Message: fmt.Sprintf("must be at least %d characters", MinCustomerPassword)})
	}
	if len(runes) > MaxCustomerPassword {
		errs = append(errs, FieldError{Field: "password",
			Message: fmt.Sprintf("must be at most %d characters", MaxCustomerPassword)})
	}
	if len(errs) > 0 {
		return "", errs
	}
	return email, nil
}

// Register creates a customer account and signs the shopper in.
func (s *Service) Register(ctx context.Context, req RegisterRequest, ip, userAgent string) (*AccountView, error) {
	email, err := validateCustomerCredentials(req.Email, req.Password)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = strings.Split(email, "@")[0]
	}
	if _, err := s.st.GetCustomerByEmail(ctx, email); err == nil {
		// Do not leak which emails exist beyond the necessary "already
		// registered" signal, which the sign-up form must show anyway.
		return nil, fmt.Errorf("%w: an account already exists for %s", ErrAccountExists, email)
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("shop: hash password: %w", err)
	}
	cust, err := s.st.CreateCustomer(ctx, store.CustomerInput{
		Email:        email,
		Name:         name,
		PasswordHash: string(hash),
	})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, fmt.Errorf("%w: an account already exists for %s", ErrAccountExists, email)
		}
		return nil, err
	}
	return s.startCustomerSession(ctx, cust, ip, userAgent)
}

// Login verifies the credentials and signs the shopper in.
func (s *Service) Login(ctx context.Context, req LoginRequest, ip, userAgent string) (*AccountView, error) {
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" || req.Password == "" {
		return nil, fmt.Errorf("%w", ErrBadCredentials)
	}
	cust, err := s.st.GetCustomerByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// Still cost the same bcrypt work as a real check so the response
			// time does not reveal whether the account exists.
			_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(req.Password))
			return nil, fmt.Errorf("%w", ErrBadCredentials)
		}
		return nil, err
	}
	if bcrypt.CompareHashAndPassword([]byte(cust.PasswordHash), []byte(req.Password)) != nil {
		return nil, fmt.Errorf("%w", ErrBadCredentials)
	}
	return s.startCustomerSession(ctx, cust, ip, userAgent)
}

// dummyHash is a valid bcrypt hash of a random string, used to equalise the
// work done for unknown accounts.
var dummyHash = []byte("$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy")

func (s *Service) startCustomerSession(ctx context.Context, cust *store.Customer, ip, userAgent string) (*AccountView, error) {
	sess, err := s.st.CreateSession(ctx, store.SessionKindCustomer, nil, &cust.ID,
		s.opt.CustomerTTL, ip, userAgent)
	if err != nil {
		return nil, fmt.Errorf("shop: create customer session: %w", err)
	}
	if err := s.st.TouchCustomerLogin(ctx, cust.ID); err != nil {
		// Not fatal: the account exists and the password matched.
		_ = err
	}
	now := s.now()
	cust.LastLoginAt = &now
	return &AccountView{
		Customer:  customerAccountOf(cust),
		CSRFToken: sess.CSRFToken,
		SessionID: sess.ID,
	}, nil
}

func customerAccountOf(cust *store.Customer) CustomerAccount {
	var acc CustomerAccount
	acc.fromCustomer(cust)
	return acc
}

// Logout ends a customer session.
func (s *Service) Logout(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	return s.DropSession(ctx, sessionID)
}

// CustomerFromSession resolves the signed-in customer, if any.
//
// The session must be of kind "customer" and unexpired; anything else yields
// nil so storefront pages can render both anonymously and signed in.
func (s *Service) CustomerFromSession(ctx context.Context, sessionID string) (*store.Customer, error) {
	if sessionID == "" {
		return nil, nil
	}
	sess, err := s.st.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if sess.Kind != store.SessionKindCustomer || sess.CustomerID == nil {
		return nil, nil
	}
	if !sess.ExpiresAt.After(s.now()) {
		_ = s.DropSession(ctx, sess.ID)
		return nil, nil
	}
	cust, err := s.st.GetCustomer(ctx, *sess.CustomerID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			_ = s.DropSession(ctx, sess.ID)
			return nil, nil
		}
		return nil, err
	}
	return cust, nil
}

// SessionFrom loads any session by id (used for cart resolution in handlers).
func (s *Service) SessionFrom(ctx context.Context, id string) (*store.Session, error) {
	if id == "" {
		return nil, nil
	}
	sess, err := s.st.GetSession(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return sess, nil
}
