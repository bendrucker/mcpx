// Package schema decides how each top-level property of an MCP tool's JSON Schema
// input is given on the command line, and parses flag text into JSON for it.
package schema

import (
	"fmt"
	"slices"
	"strings"
)

// Kind is how a flag value is parsed into JSON.
type Kind int

const (
	String       Kind = iota
	Integer           // parsed as a JSON integer
	Number            // parsed as a JSON number
	Boolean           // --flag or --flag=false
	JSON              // the value is JSON text
	StringOrJSON      // JSON text when it starts with { or [, otherwise a string
)

func (k Kind) String() string {
	return [...]string{"string", "integer", "number", "boolean", "json", "string|json"}[k]
}

// Param is one top-level property of a tool's input schema, as a flag.
type Param struct {
	Name        string // the property name sent to the server
	Kind        Kind
	Array       bool // repeatable flag, collected into a JSON array of Kind
	Enum        []string
	Description string
	Required    bool
}

// Params lists the flags for a tool's input schema, sorted by property name.
func Params(schema map[string]any) []Param {
	props, _ := schema["properties"].(map[string]any)
	required := map[string]bool{}
	for _, r := range asSlice(schema["required"]) {
		if s, ok := r.(string); ok {
			required[s] = true
		}
	}
	out := make([]Param, 0, len(props))
	for name, raw := range props {
		s, _ := raw.(map[string]any)
		p := classify(schema, s, 0)
		p.Name = name
		p.Required = required[name]
		p.Description, _ = s["description"].(string)
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Param) int { return strings.Compare(a.Name, b.Name) })
	return out
}

const maxDepth = 16

// classify decides how a property's schema is given on the command line. Only the
// property's own shape matters; anything nested inside an object is passed as JSON.
func classify(root, s map[string]any, depth int) Param {
	if s == nil || depth > maxDepth {
		return Param{Kind: JSON}
	}
	if ref, ok := s["$ref"].(string); ok {
		return classify(root, resolve(root, ref), depth+1)
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if branches := asSlice(s[key]); len(branches) > 0 {
			return union(root, branches, depth)
		}
	}
	if items := asSlice(s["allOf"]); len(items) == 1 {
		sub, _ := items[0].(map[string]any)
		return classify(root, sub, depth+1)
	}

	enum := enumStrings(s)
	types := typeNames(s)
	if len(types) == 0 {
		switch {
		case enum != nil:
			types = []string{"string"}
		case s["properties"] != nil:
			types = []string{"object"}
		case s["items"] != nil:
			types = []string{"array"}
		default:
			return Param{Kind: JSON}
		}
	}
	if len(types) > 1 {
		if slices.Contains(types, "string") && (slices.Contains(types, "object") || slices.Contains(types, "array")) {
			return Param{Kind: StringOrJSON, Enum: enum}
		}
		return Param{Kind: JSON}
	}

	switch types[0] {
	case "string":
		return Param{Kind: String, Enum: enum}
	case "integer":
		return Param{Kind: Integer}
	case "number":
		return Param{Kind: Number}
	case "boolean":
		return Param{Kind: Boolean}
	case "array":
		items, _ := s["items"].(map[string]any)
		elem := classify(root, items, depth+1)
		if elem.Array {
			// Arrays of arrays: each occurrence is one JSON array.
			return Param{Kind: JSON, Array: true}
		}
		elem.Array = true
		return elem
	default:
		return Param{Kind: JSON}
	}
}

// union classifies anyOf/oneOf: scalars of one type merge, a string beside an object or
// array accepts either, and anything else is JSON.
func union(root map[string]any, branches []any, depth int) Param {
	var kinds []Param
	for _, b := range branches {
		sub, _ := b.(map[string]any)
		if t := typeNames(sub); len(t) == 1 && t[0] == "null" {
			continue
		}
		kinds = append(kinds, classify(root, sub, depth+1))
	}
	if len(kinds) == 0 {
		return Param{Kind: JSON}
	}
	same, hasString, hasJSON, openString := true, false, false, false
	var enum []string
	for _, k := range kinds {
		if k.Kind != kinds[0].Kind || k.Array != kinds[0].Array {
			same = false
		}
		switch {
		case k.Array || k.Kind == JSON || k.Kind == StringOrJSON:
			hasJSON = true
		case k.Kind == String:
			hasString = true
			if k.Enum == nil {
				openString = true
			}
			enum = append(enum, k.Enum...)
		}
	}
	// A branch that takes any string makes the listed values examples, not a closed set.
	if openString {
		enum = nil
	}
	if same && kinds[0].Kind != JSON {
		p := kinds[0]
		p.Enum = enum
		return p
	}
	if hasString && hasJSON {
		return Param{Kind: StringOrJSON, Enum: enum}
	}
	return Param{Kind: JSON}
}

// resolve follows a local reference such as #/$defs/todo or #/definitions/todo.
func resolve(root map[string]any, ref string) map[string]any {
	path, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil
	}
	var cur any = root
	for _, part := range strings.Split(path, "/") {
		part = strings.NewReplacer("~1", "/", "~0", "~").Replace(part)
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[part]
	}
	m, _ := cur.(map[string]any)
	return m
}

func typeNames(s map[string]any) []string {
	switch t := s["type"].(type) {
	case string:
		if t == "null" {
			return []string{"null"}
		}
		return []string{t}
	case []any:
		var out []string
		for _, v := range t {
			if name, ok := v.(string); ok && name != "null" {
				out = append(out, name)
			}
		}
		return out
	}
	return nil
}

func enumStrings(s map[string]any) []string {
	values := asSlice(s["enum"])
	if c, ok := s["const"]; ok {
		values = []any{c}
	}
	if values == nil {
		return nil
	}
	out := []string{}
	for _, v := range values {
		str, ok := v.(string)
		if !ok {
			return nil
		}
		out = append(out, str)
	}
	return out
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

// Usage is the flag's help text: the description, the allowed values, and whether it
// is required.
func (p Param) Usage() string {
	var parts []string
	if p.Description != "" {
		parts = append(parts, p.Description)
	}
	if len(p.Enum) > 0 {
		parts = append(parts, fmt.Sprintf("One of: %s.", strings.Join(p.Enum, ", ")))
	}
	if p.Required {
		parts = append(parts, "Required.")
	}
	return strings.Join(parts, " ")
}
