package catalog

import (
	"errors"
	"fmt"

	"nexus/internal/store"
)

// ErrNotFound is returned when a slug does not resolve to a published
// storefront resource. It is an alias of store.ErrNotFound so both layers can
// be checked with errors.Is.
var ErrNotFound = store.ErrNotFound

// ValidationError describes one rejected request parameter. The web layer maps
// it onto a 400 response carrying the parameter name, which is what the
// storefront filter UI needs to highlight the offending control.
type ValidationError struct {
	Param   string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Param == "" {
		return "catalog: " + e.Message
	}
	return fmt.Sprintf("catalog: invalid %s: %s", e.Param, e.Message)
}

// errBadScan wraps a row scanning failure.
var errBadScan = errors.New("catalog: scan row")

// invalid builds a *ValidationError with a formatted message.
func invalid(param, format string, args ...any) *ValidationError {
	return &ValidationError{Param: param, Message: fmt.Sprintf(format, args...)}
}

// asValidation extracts a validation error from an error chain.
func asValidation(err error) (*ValidationError, bool) {
	var v *ValidationError
	if errors.As(err, &v) {
		return v, true
	}
	return nil, false
}
