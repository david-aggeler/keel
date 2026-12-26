package log

import (
	"log/slog"
	"reflect"
	"sync"

	"github.com/david-aggeler/keel/secret"
)

// cleartextMarker replaces a whole attribute value that is or holds a set
// secret.Cleartext.
const cleartextMarker = "[REDACTED:cleartext]"

var cleartextType = reflect.TypeFor[secret.Cleartext]()

// cleartextTypes caches, per type, whether a value of it can hold a
// Cleartext. A type that cannot is decided once and then skipped.
var cleartextTypes sync.Map // reflect.Type -> bool

// typeCanHoldCleartext reports whether a value of t can hold a Cleartext:
// the type is Cleartext, or reaches it or an interface through fields,
// pointers, slices, arrays or map keys and values.
func typeCanHoldCleartext(t reflect.Type) bool {
	if v, ok := cleartextTypes.Load(t); ok {
		return v.(bool)
	}
	result := typeReachesCleartext(t, map[reflect.Type]bool{})
	cleartextTypes.Store(t, result)
	return result
}

func typeReachesCleartext(t reflect.Type, seen map[reflect.Type]bool) bool {
	if t == cleartextType || t.Kind() == reflect.Interface {
		return true
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return typeReachesCleartext(t.Elem(), seen)
	case reflect.Map:
		return typeReachesCleartext(t.Key(), seen) || typeReachesCleartext(t.Elem(), seen)
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			if typeReachesCleartext(t.Field(i).Type, seen) {
				return true
			}
		}
	}
	return false
}

// holdsCleartext reports whether x is or holds a set secret.Cleartext. It
// walks fields (also unexported ones), pointers, interfaces, slices, arrays,
// and map keys and values by reflection only: it calls no method of x, so no
// LogValue, Error, formatter or marshaler runs. A pointer cycle ends the walk
// of its branch.
//
// DHF-REQ: keel/requirement-212
func holdsCleartext(x any) bool {
	if x == nil {
		return false
	}
	v := reflect.ValueOf(x)
	if !typeCanHoldCleartext(v.Type()) {
		return false
	}
	return valueHoldsCleartext(v, map[cleartextVisit]bool{})
}

type cleartextVisit struct {
	typ reflect.Type
	ptr uintptr
	len int
}

func valueHoldsCleartext(v reflect.Value, active map[cleartextVisit]bool) bool {
	if !v.IsValid() || !typeCanHoldCleartext(v.Type()) {
		return false
	}
	if v.Type() == cleartextType {
		return cleartextSet(v)
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return false
		}
		visit := cleartextVisit{typ: v.Type(), ptr: v.Pointer()}
		if v.Kind() == reflect.Slice {
			visit.len = v.Len()
		}
		if active[visit] {
			return false
		}
		active[visit] = true
		defer delete(active, visit)
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		return valueHoldsCleartext(v.Elem(), active)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if valueHoldsCleartext(v.Field(i), active) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			if valueHoldsCleartext(v.Index(i), active) {
				return true
			}
		}
	case reflect.Map:
		it := v.MapRange()
		for it.Next() {
			if valueHoldsCleartext(it.Key(), active) || valueHoldsCleartext(it.Value(), active) {
				return true
			}
		}
	}
	return false
}

// cleartextSet reports whether a Cleartext value is set. A value reached
// through an unexported field cannot be converted back to an interface, so
// the test reads the nil-ness of the carrier's one func field. A layout this
// code does not know counts as set: the pass fails closed.
func cleartextSet(v reflect.Value) bool {
	if v.CanInterface() {
		return !v.Interface().(secret.Cleartext).IsZero()
	}
	if v.NumField() == 1 && v.Field(0).Kind() == reflect.Func {
		return !v.Field(0).IsNil()
	}
	return true
}

// cleartextValue returns the marker value for v when v, other than a group,
// is or holds a set Cleartext.
func cleartextValue(v slog.Value) (slog.Value, bool) {
	switch v.Kind() {
	case slog.KindAny, slog.KindLogValuer:
		if holdsCleartext(v.Any()) {
			return slog.StringValue(cleartextMarker), true
		}
	}
	return v, false
}
