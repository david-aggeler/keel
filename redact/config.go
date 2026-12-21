package redact

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
)

var secretType = reflect.TypeFor[Secret]()
var secretURLType = reflect.TypeFor[SecretURL]()

// AddConfig registers set typed secrets under their exported configuration paths.
// Cycles terminate the current branch. Unreachable secrets and invalid paths are
// accumulated and reported by Build without exposing configuration values.
// DHF-REQ: keel/requirement-208
func (b *Builder) AddConfig(root any) *Builder {
	w := configWalk{builder: b, active: make(map[configVisit]bool), seen: make(map[string]bool)}
	w.walk(reflect.ValueOf(root), "", "")
	return b
}

type configVisit struct {
	typ reflect.Type
	ptr uintptr
}
type configWalk struct {
	builder *Builder
	active  map[configVisit]bool
	seen    map[string]bool
}

func (w *configWalk) fail(message, path string) {
	w.builder.state().configErrors = append(w.builder.state().configErrors, fmt.Errorf("keel/redact: %s %s", message, path))
}

func configHasSecret(t reflect.Type, seen map[reflect.Type]bool) bool {
	if t == secretType || t == secretURLType {
		return true
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return configHasSecret(t.Elem(), seen)
	case reflect.Map:
		return configHasSecret(t.Key(), seen) || configHasSecret(t.Elem(), seen)
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			if configHasSecret(t.Field(i).Type, seen) {
				return true
			}
		}
	}
	return false
}

func (w *configWalk) walk(v reflect.Value, path, parent string) {
	if !v.IsValid() {
		return
	}
	if v.Type() == secretType || v.Type() == secretURLType {
		if !labelPattern.MatchString(path) {
			w.fail("invalid secret label under", parent)
			return
		}
		if v.Type() == secretType {
			s := v.Interface().(Secret)
			if s.IsSet() && !w.seen[s.Expose()] {
				w.seen[s.Expose()] = true
				w.builder.AddSecret(path, s)
			}
		} else {
			s := v.Interface().(SecretURL)
			if s.IsSet() && !w.seen[s.Expose()] {
				w.seen[s.Expose()] = true
				w.builder.AddURL(path, s)
			}
		}
		return
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return
		}
		visit := configVisit{v.Type(), v.Pointer()}
		if w.active[visit] {
			return
		}
		w.active[visit] = true
		defer delete(w.active, visit)
	}
	child := func(name string) string {
		if path == "" {
			return name
		}
		return path + "." + name
	}
	// Keep diagnostic parent paths valid even when several ancestors exceed the limit.
	safe := parent
	if labelPattern.MatchString(path) {
		safe = path
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		w.walk(v.Elem(), path, parent)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() {
				if configHasSecret(f.Type, make(map[reflect.Type]bool)) {
					w.fail("unexported secret field", child(f.Name))
				}
				continue
			}
			w.walk(v.Field(i), child(f.Name), safe)
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			w.walk(v.Index(i), child(strconv.Itoa(i)), safe)
		}
	case reflect.Map:
		if configHasSecret(v.Type().Key(), make(map[reflect.Type]bool)) {
			w.fail("secret as map key under", safe)
			return
		}
		if v.Type().Key().Kind() != reflect.String {
			// No values or key renderers are invoked for unsupported key types.
			w.fail("unsupported map key type under", safe)
			return
		}
		keys := v.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
		positional := false
		for _, k := range keys {
			if !labelPattern.MatchString(k.String()) {
				positional = true
			}
		}
		for i, k := range keys {
			name := k.String()
			if positional {
				name = strconv.Itoa(i)
			}
			w.walk(v.MapIndex(k), child(name), safe)
		}
	}
}

func (b *Builder) configError() error { return errors.Join(b.state().configErrors...) }
