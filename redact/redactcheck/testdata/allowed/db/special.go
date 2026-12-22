//go:build special

package db

func Sync() { secret.Expose() }
