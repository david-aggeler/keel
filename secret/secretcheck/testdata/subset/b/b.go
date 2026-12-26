// Package b does not compile, which NoCleartextAccessIn reports only when b is listed.
package b

var x int = "wrong"
