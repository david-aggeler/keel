// Package a reads a raw secret, which RawAccessIn reports only when a is listed.
package a

import "github.com/david-aggeler/keel/redact"

// Read exposes a raw secret.
func Read() string { return redact.NewSecret("fixture").Expose() }
