package log

import (
	"encoding"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
)

// checkedValue keeps the original for injected handlers and immutable renderings
// for built-in sinks. No application method is called after the record pass.
// DHF-REQ: keel/requirement-212
type checkedValue struct {
	original slog.Value
	json     []byte
	text     string
}

func (v checkedValue) MarshalJSON() ([]byte, error) { return v.json, nil }
func (v checkedValue) String() string               { return v.text }

func (p *redactionPass) checkAny(v slog.Value) slog.Value {
	value := v.Any()
	if err, ok := value.(error); ok {
		return slog.StringValue(p.scan(err.Error()))
	}
	if b, ok := value.([]byte); ok {
		text := string(b)
		clean := p.scan(text)
		if text != clean {
			return slog.StringValue(clean)
		}
		raw, _ := json.Marshal(b)
		return slog.AnyValue(checkedValue{original: v, json: raw, text: text})
	}
	raw, err := json.Marshal(value)
	if err != nil && strings.Contains(err.Error(), "encountered a cycle") {
		return v
	}
	// Call application methods directly: fmt and slog otherwise recover panics
	// into diagnostic strings which can include the panic payload.
	text := ""
	if s, ok := value.(fmt.Stringer); ok {
		text = s.String()
	}
	if m, ok := value.(encoding.TextMarshaler); ok {
		b, err := m.MarshalText()
		if err != nil {
			return slog.StringValue("[REDACTED:render_error]")
		}
		text = string(b)
	}
	plain := fmt.Sprint(value)
	verbose := fmt.Sprintf("%+v", value)
	if strings.Contains(plain, "%!v(PANIC=") || strings.Contains(verbose, "%!v(PANIC=") {
		return slog.StringValue("[REDACTED:render_error]")
	}
	if text == "" {
		text = plain
	}
	renderings := []string{string(raw), text, plain, verbose}
	for _, s := range renderings {
		clean := p.scan(s)
		if clean != s {
			return slog.StringValue(clean)
		}
	}
	if err != nil {
		return slog.AnyValue(checkedValue{original: v, json: []byte(`null`), text: text})
	}
	return slog.AnyValue(checkedValue{original: v, json: raw, text: text})
}
