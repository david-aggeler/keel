package db

import "github.com/david-aggeler/keel/redact"

var secret redact.Secret
var dsn = secret.Expose()

type Pool struct{}

func (*Pool) Connect() { secret.Reader() }
func Open()            { secret.Expose() }
func Close()           {}
