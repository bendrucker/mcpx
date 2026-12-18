package schema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Value is a pflag.Value that turns command-line text into the JSON for one property.
type Value struct {
	Param Param
	set   bool
	one   any   // the value of a single-valued flag
	many  []any // the values of a repeatable flag
}

func (v *Value) String() string { return "" }

// Type names the value in help. pflag treats "bool" as a flag that needs no value.
func (v *Value) Type() string {
	if v.Param.Kind == Boolean && !v.Param.Array {
		return "bool"
	}
	return v.Param.Kind.String()
}

func (v *Value) Set(text string) error {
	parsed, err := parse(v.Param.Kind, text)
	if err != nil {
		return err
	}
	v.set = true
	if v.Param.Array {
		v.many = append(v.many, parsed)
	} else {
		v.one = parsed
	}
	return nil
}

// Get returns the property's JSON value and whether the flag was given.
func (v *Value) Get() (any, bool) {
	if v.Param.Array {
		return v.many, v.set
	}
	return v.one, v.set
}

func parse(k Kind, text string) (any, error) {
	switch k {
	case String:
		return text, nil
	case Integer:
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not an integer", text)
		}
		// Re-emitted so that forms ParseInt accepts but JSON doesn't, like +5 or 007,
		// never reach the encoder.
		return json.Number(strconv.FormatInt(n, 10)), nil
	case Number:
		if !json.Valid([]byte(text)) {
			return nil, fmt.Errorf("%q is not a number", text)
		}
		if _, err := strconv.ParseFloat(text, 64); err != nil {
			return nil, fmt.Errorf("%q is not a number", text)
		}
		return json.Number(text), nil
	case Boolean:
		b, err := strconv.ParseBool(text)
		if err != nil {
			return nil, fmt.Errorf("%q is not true or false", text)
		}
		return b, nil
	case StringOrJSON:
		trimmed := strings.TrimSpace(text)
		if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
			return text, nil
		}
		return decodeJSON(text)
	default:
		return decodeJSON(text)
	}
}

func decodeJSON(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("invalid JSON: more than one value")
	}
	return out, nil
}

// DecodeObject parses a whole tool input, as given with --input. Empty input is an
// empty object, and numbers keep their exact text.
func DecodeObject(data []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}, nil
	}
	v, err := decodeJSON(string(data))
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("--input must be a JSON object")
	}
	return m, nil
}
