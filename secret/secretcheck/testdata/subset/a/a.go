// Package a reads cleartext, which NoCleartextAccessIn reports only when a is listed.
package a

import "github.com/david-aggeler/keel/secret"

// Read returns the write-only form of a secret.
func Read() secret.Cleartext { return secret.New("fixture").Cleartext() }
