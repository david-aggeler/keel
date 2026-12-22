package m

import "github.com/david-aggeler/keel/redact"

var s redact.Secret
var u redact.SecretURL
var initial = s.Expose()

type embedded struct{ redact.Secret }
type decoy struct{}

func (decoy) Expose() {}
func (decoy) Reader() {}
func Uses() {
	s.Expose()
	u.Expose()
	func() { s.Reader() }()
	_ = s.Expose
	_ = redact.Secret.Expose
	embedded{}.Expose()
	decoy{}.Expose()
	decoy{}.Reader()
	_ = s.ApplyBearer(nil)
}
func Close() {}
