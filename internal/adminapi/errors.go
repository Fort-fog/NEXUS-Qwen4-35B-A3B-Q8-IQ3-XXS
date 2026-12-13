package adminapi

import (
	"errors"
	"fmt"
	"strings"
)

// Domain sentinels of the administration API. They carry a human-readable
// message already, so the HTTP layer can surface them directly.
var (
	// errCategoryNotEmpty means a category still has products attached.
	errCategoryNotEmpty = errors.New("category still has products")
	// errIllegalTransition means an order status change is not allowed.
	errIllegalTransition = errors.New("that status change is not allowed")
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

// ValidationErrors is the set of rejected fields of one request. It is
// returned as a single error so handlers can accumulate every mistake and
// report them together (400 with a field -> message map).
type ValidationErrors []FieldError

func (v ValidationErrors) Error() string {
	parts := make([]string, 0, len(v))
	for _, f := range v {
		parts = append(parts, f.Error())
	}
	return strings.Join(parts, "; ")
}

// Fields returns the field -> message map used in the error envelope. The
// first message wins so a field is never reported twice.
func (v ValidationErrors) Fields() map[string]string {
	out := make(map[string]string, len(v))
	for _, f := range v {
		if _, seen := out[f.Field]; seen {
			continue
		}
		out[f.Field] = f.Message
	}
	return out
}

// validator accumulates field errors.
type validator struct {
	errs []FieldError
}

// Add records one field error.
func (v *validator) Add(field, format string, args ...any) {
	v.errs = append(v.errs, FieldError{Field: field, Message: fmt.Sprintf(format, args...)})
}

// AddIf records an error only when it is not nil.
func (v *validator) AddIf(field string, err error) {
	if err != nil {
		v.Add(field, "%s", err.Error())
	}
}

// Err returns the accumulated field errors (nil when everything validated).
func (v *validator) Err() ValidationErrors { return v.errs }

// check returns nil or the accumulated validation errors. The concrete
// ValidationErrors type (never an interface holding a nil slice) is returned
// so callers can pass it straight to the error envelope.
func (v *validator) check() ValidationErrors {
	if len(v.errs) == 0 {
		return nil
	}
	return ValidationErrors(v.errs)
}
