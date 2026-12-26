// Package setters has one function per row of keel/ac-1104.
package setters

import (
	"net/http"

	"github.com/david-aggeler/keel/secret"
)

// H is a defined type over http.Header.
type H http.Header

// Set sets a header field.
func (h H) Set(k, v string) { http.Header(h).Set(k, v) }

// E embeds http.Header.
type E struct{ http.Header }

// A is an alias of http.Header.
type A = http.Header

type custom struct{}

func (custom) Set(string, string) {}

// Header passes req.Header.
func Header(v secret.Value, req *http.Request) {
	_ = v.ApplyBearer(req.Header)
}

// Basic passes an http.Header variable.
func Basic(v secret.Value) {
	h := http.Header{}
	_ = v.ApplyBasic(h, "u")
}

// Defined passes a defined type over http.Header.
func Defined(v secret.Value) {
	_ = v.ApplyBearer(H{})
}

// Embedded passes a struct that embeds http.Header.
func Embedded(v secret.Value) {
	_ = v.ApplyBearer(E{Header: http.Header{}})
}

// Alias passes an alias of http.Header.
func Alias(v secret.Value) {
	_ = v.ApplyBearer(A{})
}

// Interface passes a secret.HeaderSetter interface value.
func Interface(v secret.Value, req *http.Request) {
	var s secret.HeaderSetter = req.Header
	_ = v.ApplyBearer(s)
}

// Custom passes a setter type of its own.
func Custom(v secret.Value) {
	_ = v.ApplyBearer(custom{})
}

// MethodValue takes ApplyBasic as a method value.
func MethodValue(v secret.Value) {
	_ = v.ApplyBasic
}

// MethodExpression takes ApplyBearer as a method expression.
func MethodExpression() {
	_ = secret.Value.ApplyBearer
}
