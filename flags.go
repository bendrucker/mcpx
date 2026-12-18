package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// value is a pflag.Value that turns command-line text into the JSON for one property.
type value struct {
	param param
	set   bool
	one   any   // the value of a single-valued flag
	many  []any // the values of a repeatable flag
}

func (v *value) String() string { return "" }

func (v *value) Type() string {
	if v.param.kind == kindBoolean && !v.param.array {
		return "bool"
	}
	return v.param.kind.String()
}

func (v *value) Set(text string) error {
	parsed, err := parse(v.param.kind, text)
	if err != nil {
		return err
	}
	v.set = true
	if v.param.array {
		v.many = append(v.many, parsed)
	} else {
		v.one = parsed
	}
	return nil
}

// json is the property's value for the call, valid once set.
func (v *value) json() any {
	if v.param.array {
		return v.many
	}
	return v.one
}

func parse(k kind, text string) (any, error) {
	switch k {
	case kindString:
		return text, nil
	case kindInteger:
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not an integer", text)
		}
		// Re-emitted so that forms ParseInt accepts but JSON doesn't, like +5 or 007,
		// never reach the encoder.
		return json.Number(strconv.FormatInt(n, 10)), nil
	case kindNumber:
		if !json.Valid([]byte(text)) {
			return nil, fmt.Errorf("%q is not a number", text)
		}
		if _, err := strconv.ParseFloat(text, 64); err != nil {
			return nil, fmt.Errorf("%q is not a number", text)
		}
		return json.Number(text), nil
	case kindBoolean:
		b, err := strconv.ParseBool(text)
		if err != nil {
			return nil, fmt.Errorf("%q is not true or false", text)
		}
		return b, nil
	case kindStringJSON:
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

// decodeObject parses a whole tool input given with --input.
func decodeObject(data []byte) (map[string]any, error) {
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
