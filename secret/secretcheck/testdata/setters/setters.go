// Package setters has one function per row of keel/ac-1104.
package setters

import (
	"net/http"

	"github.com/david-aggeler/keel/secret"
)

type H http.Header

func (h H) Set(k, v string) { http.Header(h).Set(k, v) }

type E struct{ http.Header }

type A = http.Header

type custom struct{}

func (custom) Set(string, string) {}

func Header(v secret.Value, req *http.Request) {
	_ = v.ApplyBearer(req.Header)
}

func Basic(v secret.Value) {
	h := http.Header{}
	_ = v.ApplyBasic(h, "u")
}

func Defined(v secret.Value) {
	_ = v.ApplyBearer(H{})
}

func Embedded(v secret.Value) {
	_ = v.ApplyBearer(E{Header: http.Header{}})
}

func Alias(v secret.Value) {
	_ = v.ApplyBearer(A{})
}

func Interface(v secret.Value, req *http.Request) {
	var s secret.HeaderSetter = req.Header
	_ = v.ApplyBearer(s)
}

func Custom(v secret.Value) {
	_ = v.ApplyBearer(custom{})
}

func MethodValue(v secret.Value) {
	_ = v.ApplyBasic
}

func MethodExpression() {
	_ = secret.Value.ApplyBearer
}
