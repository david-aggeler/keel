//go:build special

package db

// Sync reads the key in a file for the build tag special only.
func Sync() { _ = key.Cleartext() }
