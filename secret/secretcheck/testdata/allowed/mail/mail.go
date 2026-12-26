// Package mail has cleartext access in two functions.
package mail

import "github.com/david-aggeler/keel/secret"

// Send reads a secret.
func Send() { _ = secret.Value{}.Cleartext() }

// Receive uses a secret.
func Receive() { _ = secret.Value{}.Use(nil) }
