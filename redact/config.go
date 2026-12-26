package redact

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"

	"github.com/david-aggeler/keel/internal/maskgrammar"
)

var secretType = reflect.TypeFor[Secret]()
var secretURLType = reflect.TypeFor[SecretURL]()

// AddConfig registers set typed secrets under their exported configuration paths.
// Cycles terminate the current branch. Unreachable secrets and invalid paths are
// accumulated and reported by Build without exposing configuration values.
// DHF-REQ: keel/requirement-208
func (b *Builder) AddConfig(root any) *Builder {
	w := configWalk{builder: b, active: make(map[configVisit]bool), seen: make(map[string]configRegistration)}
	w.walk(reflect.ValueOf(root), "", "")
	return b
}

type configVisit struct {
	typ    reflect.Type
	ptr    uintptr
	length int
}
type configWalk struct {
	builder *Builder
	active  map[configVisit]bool
	seen    map[string]configRegistration
}

type configRegistration struct {
	label       string
	secret, url bool
}

func configIdentity(v reflect.Value) configVisit {
	visit := configVisit{typ: v.Type(), ptr: v.Pointer()}
	if v.Kind() == reflect.Slice {
		visit.length = v.Len()
	}
	return visit
}

// Inspect dynamic contents without Interface: private fields cannot be exposed.
func configValueHasSecret(v reflect.Value, active map[configVisit]bool) bool {
	if !v.IsValid() {
		return false
	}
	if configHasSecret(v.Type(), make(map[reflect.Type]bool)) {
		return true
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return false
		}
		visit := configIdentity(v)
		if active[visit] {
			return false
		}
		active[visit] = true
		defer delete(active, visit)
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		return configValueHasSecret(v.Elem(), active)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if configValueHasSecret(v.Field(i), active) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			if configValueHasSecret(v.Index(i), active) {
				return true
			}
		}
	case reflect.Map:
		it := v.MapRange()
		for it.Next() {
			if configValueHasSecret(it.Key(), active) || configValueHasSecret(it.Value(), active) {
				return true
			}
		}
	}
	return false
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
		var raw string
		isURL := v.Type() == secretURLType
		if isURL {
			value := v.Interface().(SecretURL)
			if !value.IsSet() {
				return
			}
			raw = value.Expose()
		} else {
			value := v.Interface().(Secret)
			if !value.IsSet() {
				return
			}
			raw = value.Expose()
		}
		entry, exists := w.seen[raw]
		if exists && ((isURL && entry.url) || (!isURL && entry.secret)) {
			return
		}
		if !exists {
			if !maskgrammar.ValidLabel(path) {
				w.fail("invalid secret label under", parent)
				return
			}
			entry.label = path
		}
		if isURL {
			w.builder.AddSecretURL(entry.label, v.Interface().(SecretURL))
			entry.url = true
		} else {
			w.builder.AddSecret(entry.label, v.Interface().(Secret))
			entry.secret = true
		}
		w.seen[raw] = entry
		return
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return
		}
		visit := configIdentity(v)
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
	if maskgrammar.ValidLabel(path) {
		safe = path
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		w.walk(v.Elem(), path, parent)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() {
				if configValueHasSecret(v.Field(i), make(map[configVisit]bool)) {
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
			if configValueHasSecret(v, make(map[configVisit]bool)) {
				w.fail("unsupported map key type under", safe)
			}
			return
		}
		keys := v.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
		positional := false
		for _, k := range keys {
			if !maskgrammar.ValidLabel(k.String()) {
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
