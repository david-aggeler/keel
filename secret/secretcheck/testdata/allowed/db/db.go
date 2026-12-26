package db

import "github.com/david-aggeler/keel/secret"

var key secret.Value
var dsn = key.Cleartext()

type Pool struct{}

func (*Pool) Connect() { _ = key.Use(nil) }
func Open()            { _ = key.Cleartext() }
func Close()           {}
