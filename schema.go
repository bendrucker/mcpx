package main

import (
	"fmt"
	"sort"
	"strings"
)

// kind is how a flag value is parsed into JSON.
type kind int

const (
	kindString     kind = iota
	kindInteger         // parsed as a JSON integer
	kindNumber          // parsed as a JSON number
	kindBoolean         // --flag or --flag=false
	kindJSON            // the value is JSON text
	kindStringJSON      // JSON text when it starts with { or [, otherwise a string
)

func (k kind) String() string {
	return [...]string{"string", "integer", "number", "boolean", "json", "string|json"}[k]
}

// param is one top-level property of a tool's input schema, as a flag.
type param struct {
	name        string // the property name sent to the server
	kind        kind
	array       bool // repeatable flag, collected into a JSON array of kind
	enum        []string
	description string
	required    bool
}

// params lists the flags for a tool's input schema, sorted by property name.
func params(schema map[string]any) []param {
	props, _ := schema["properties"].(map[string]any)
	required := map[string]bool{}
	for _, r := range asSlice(schema["required"]) {
		if s, ok := r.(string); ok {
			required[s] = true
		}
	}
	out := make([]param, 0, len(props))
	for name, raw := range props {
		s, _ := raw.(map[string]any)
		p := classify(schema, s, 0)
		p.name = name
		p.required = required[name]
		p.description, _ = s["description"].(string)
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

const maxDepth = 16

// classify decides how a property's schema is given on the command line. Only the
// property's own shape matters; anything nested inside an object is passed as JSON.
func classify(root, s map[string]any, depth int) param {
	if s == nil || depth > maxDepth {
		return param{kind: kindJSON}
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
			return param{kind: kindJSON}
		}
	}
	if len(types) > 1 {
		if contains(types, "string") && (contains(types, "object") || contains(types, "array")) {
			return param{kind: kindStringJSON, enum: enum}
		}
		return param{kind: kindJSON}
	}

	switch types[0] {
	case "string":
		return param{kind: kindString, enum: enum}
	case "integer":
		return param{kind: kindInteger}
	case "number":
		return param{kind: kindNumber}
	case "boolean":
		return param{kind: kindBoolean}
	case "array":
		items, _ := s["items"].(map[string]any)
		elem := classify(root, items, depth+1)
		if elem.array {
			// Arrays of arrays: each occurrence is one JSON array.
			return param{kind: kindJSON, array: true}
		}
		elem.array = true
		return elem
	default:
		return param{kind: kindJSON}
	}
}

// union classifies anyOf/oneOf: scalars of one type merge, a string beside an object or
// array accepts either, and anything else is JSON.
func union(root map[string]any, branches []any, depth int) param {
	var kinds []param
	for _, b := range branches {
		sub, _ := b.(map[string]any)
		if t := typeNames(sub); len(t) == 1 && t[0] == "null" {
			continue
		}
		kinds = append(kinds, classify(root, sub, depth+1))
	}
	if len(kinds) == 0 {
		return param{kind: kindJSON}
	}
	same, hasString, hasJSON, openString := true, false, false, false
	var enum []string
	for _, k := range kinds {
		if k.kind != kinds[0].kind || k.array != kinds[0].array {
			same = false
		}
		switch {
		case k.array || k.kind == kindJSON || k.kind == kindStringJSON:
			hasJSON = true
		case k.kind == kindString:
			hasString = true
			if k.enum == nil {
				openString = true
			}
			enum = append(enum, k.enum...)
		}
	}
	// A branch that takes any string makes the listed values examples, not a closed set.
	if openString {
		enum = nil
	}
	if same && kinds[0].kind != kindJSON {
		p := kinds[0]
		p.enum = enum
		return p
	}
	if hasString && hasJSON {
		return param{kind: kindStringJSON, enum: enum}
	}
	return param{kind: kindJSON}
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

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (p param) typeLabel() string {
	label := p.kind.String()
	if p.array {
		label += " (repeatable)"
	}
	return label
}

func (p param) usage() string {
	var parts []string
	if p.description != "" {
		parts = append(parts, p.description)
	}
	if len(p.enum) > 0 {
		parts = append(parts, fmt.Sprintf("One of: %s.", strings.Join(p.enum, ", ")))
	}
	if p.required {
		parts = append(parts, "Required.")
	}
	return strings.Join(parts, " ")
}
