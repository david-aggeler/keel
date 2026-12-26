package mail

import "github.com/david-aggeler/keel/secret"

func Send()    { _ = secret.Value{}.Cleartext() }
func Receive() { _ = secret.Value{}.Use(nil) }
