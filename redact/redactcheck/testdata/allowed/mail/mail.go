package mail

import "github.com/david-aggeler/keel/redact"

func Send()    { redact.Secret{}.Expose() }
func Receive() { redact.Secret{}.Reader() }
