//go:build special

package db

func Sync() { _ = key.Cleartext() }
