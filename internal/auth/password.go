package auth

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// PasswordPolicy describes the administrator password rules.
type PasswordPolicy struct {
	// MinLength is the shortest accepted password (runes, not bytes).
	MinLength int
	// MinClasses is how many of the four character classes must be present.
	MinClasses int
}

// Character classes counted by the policy.
const (
	classUpper  = "upper case letters"
	classLower  = "lower case letters"
	classDigit  = "numbers"
	classSymbol = "symbols"
)

// DefaultPasswordPolicy requires 12 characters covering at least three of the
// four character classes, plus a small blocklist of obviously weak passwords.
func DefaultPasswordPolicy() PasswordPolicy {
	return PasswordPolicy{MinLength: MinPasswordLength, MinClasses: 3}
}

// weakPasswords is a tiny blocklist of passwords that satisfy the length and
// class rules but carry no real entropy.
var weakPasswords = map[string]bool{
	"password":      true,
	"password1":     true,
	"password123":   true,
	"passw0rd":      true,
	"changeme":      true,
	"changeme123":   true,
	"letmein":       true,
	"adminadmin":    true,
	"qwertyuiop":    true,
	"123456789012":  true,
	"nexusadmin":    true,
	"nexusnexus":    true,
	"administrator": true,
}

// Validate reports whether password satisfies the policy. The returned error
// text is safe to show to the user: it describes the rules, never the
// account.
func (p PasswordPolicy) Validate(password string) error {
	if len([]rune(password)) < p.MinLength {
		return fmt.Errorf("password must be at least %d characters long", p.MinLength)
	}
	if strings.TrimSpace(password) == "" {
		return errors.New("password must not be blank")
	}
	classes := 0
	missing := []string{}
	if containsClass(password, unicode.IsUpper) {
		classes++
	} else {
		missing = append(missing, classUpper)
	}
	if containsClass(password, unicode.IsLower) {
		classes++
	} else {
		missing = append(missing, classLower)
	}
	if containsClass(password, unicode.IsDigit) {
		classes++
	} else {
		missing = append(missing, classDigit)
	}
	if containsClass(password, isSymbol) {
		classes++
	} else {
		missing = append(missing, classSymbol)
	}
	if classes < p.MinClasses {
		return fmt.Errorf("password must mix at least %d of: %s (missing %s)",
			p.MinClasses, strings.Join(classNames(), ", "), strings.Join(missing, ", "))
	}
	if weakPasswords[strings.ToLower(password)] {
		return errors.New("password is too common; choose something less predictable")
	}
	return nil
}

// ValidatePassword checks a password against the default policy.
func ValidatePassword(password string) error {
	return DefaultPasswordPolicy().Validate(password)
}

func containsClass(s string, pred func(rune) bool) bool {
	for _, r := range s {
		if pred(r) {
			return true
		}
	}
	return false
}

func isSymbol(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsSpace(r)
}

func classNames() []string {
	return []string{classUpper, classLower, classDigit, classSymbol}
}
