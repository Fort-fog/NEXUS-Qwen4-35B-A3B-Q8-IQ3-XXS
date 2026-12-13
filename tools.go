//go:build tools

// Package tools pins build-tool dependencies that are not imported by
// application code yet (bcrypt is wired in by the auth task). Keeping the
// import here ensures `go mod tidy` does not drop golang.org/x/crypto.
package tools

import _ "golang.org/x/crypto/bcrypt"
