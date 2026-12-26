// Package db has cleartext access in Open, Pool.Connect and dsn.
package db

import "github.com/david-aggeler/keel/secret"

var key secret.Value
var dsn = key.Cleartext()

// Pool is a connection pool.
type Pool struct{}

// Connect uses the key.
func (*Pool) Connect() { _ = key.Use(nil) }

// Open reads the key.
func Open() { _ = key.Cleartext() }

// Close has no cleartext access.
func Close() {}
