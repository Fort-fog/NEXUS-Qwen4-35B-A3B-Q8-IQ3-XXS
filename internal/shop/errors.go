package shop

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"nexus/internal/store"
)

// Sentinel errors of the shopping service. The HTTP layer maps each of them
// onto a status code and a stable machine-readable code, so the storefront can
// react without parsing prose.
var (
	// ErrNotFound means the referenced resource does not exist.
	ErrNotFound = store.ErrNotFound
	// ErrInvalidInput means a request field failed validation.
	ErrInvalidInput = errors.New("shop: invalid input")
	// ErrStockShort means the requested quantity exceeds available stock.
	ErrStockShort = errors.New("shop: not enough stock")
	// ErrCouponRejected means the coupon cannot be applied.
	ErrCouponRejected = errors.New("shop: coupon rejected")
	// ErrCouponMinSubtotal means the cart is below a coupon's minimum.
	ErrCouponMinSubtotal = errors.New("shop: coupon minimum subtotal not reached")
	// ErrCartEmpty means the operation needs a non-empty cart.
	ErrCartEmpty = errors.New("shop: cart is empty")
	// ErrCSRF means the double-submit token did not match.
	ErrCSRF = errors.New("shop: csrf token mismatch")
	// ErrUnauthorised means the caller must sign in.
	ErrUnauthorised = errors.New("shop: authentication required")
	// ErrNotCancellable means the order is past the cancellation window.
	ErrNotCancellable = store.ErrNotCancellable
	// ErrBadCredentials means the email/password pair is wrong.
	ErrBadCredentials = errors.New("shop: invalid credentials")
	// ErrRateLimited means the client exhausted its token bucket.
	ErrRateLimited = errors.New("shop: rate limited")
	// ErrAccountExists means the email is already registered.
	ErrAccountExists = errors.New("shop: account already exists")
)

// FieldError names one rejected request field.
type FieldError struct {
	Field   string
	Message string
}

func (f FieldError) Error() string {
	if f.Field == "" {
		return f.Message
	}
	return f.Field + ": " + f.Message
}

// ValidationErrors is a set of rejected fields, returned as one error.
type ValidationErrors []FieldError

func (v ValidationErrors) Error() string {
	parts := make([]string, 0, len(v))
	for _, f := range v {
		parts = append(parts, f.Error())
	}
	return strings.Join(parts, "; ")
}

// Fields returns the field -> message map used by the JSON error envelope.
func (v ValidationErrors) Fields() map[string]string {
	out := make(map[string]string, len(v))
	for _, f := range v {
		out[f.Field] = f.Message
	}
	return out
}

// errInvalid builds a single-field validation error.
func errInvalid(field, format string, args ...any) error {
	return ValidationErrors{{Field: field, Message: fmt.Sprintf(format, args...)}}
}

// httpStatus maps a service error onto an HTTP status and a stable code.
func httpStatus(err error) (int, string) {
	switch {
	case err == nil:
		return http.StatusOK, ""
	case errors.Is(err, ErrRateLimited):
		return http.StatusTooManyRequests, "rate_limited"
	case errors.Is(err, ErrCSRF):
		return http.StatusForbidden, "csrf_failed"
	case errors.Is(err, ErrUnauthorised):
		return http.StatusUnauthorized, "unauthorised"
	case errors.Is(err, ErrNotCancellable):
		return http.StatusConflict, "order_not_cancellable"
	case errors.Is(err, ErrStockShort):
		return http.StatusConflict, "insufficient_stock"
	case errors.Is(err, ErrCouponMinSubtotal):
		return http.StatusConflict, "coupon_minimum_not_reached"
	case errors.Is(err, ErrCouponRejected):
		return http.StatusUnprocessableEntity, "coupon_rejected"
	case errors.Is(err, ErrCartEmpty):
		return http.StatusConflict, "cart_empty"
	case errors.Is(err, ErrAccountExists):
		return http.StatusConflict, "account_exists"
	case errors.Is(err, ErrBadCredentials):
		return http.StatusUnauthorized, "invalid_credentials"
	case errors.Is(err, store.ErrConflict):
		return http.StatusConflict, "conflict"
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound, "not_found"
	}
	var ve ValidationErrors
	if errors.As(err, &ve) {
		return http.StatusBadRequest, "validation_failed"
	}
	var fe *FieldError
	if errors.As(err, &fe) {
		return http.StatusBadRequest, "validation_failed"
	}
	return http.StatusInternalServerError, "internal_error"
}
