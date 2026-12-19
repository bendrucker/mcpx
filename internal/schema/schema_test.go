package schema

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKebab(t *testing.T) {
	cases := map[string]string{
		"GetFileContents": "get-file-contents",
		"dryRun":          "dry-run",
		"getURLList":      "get-url-list",
		"snake_case":      "snake-case",
		"already-kebab":   "already-kebab",
		"ID":              "id",
		"v2Items":         "v2-items",
	}

	for name, want := range cases {
		assert.Equal(t, want, Kebab(name), name)
	}
}

func TestAliases(t *testing.T) {
	reserved := map[string]bool{"help": true, "tools": true}
	got := Aliases([]string{"GetItems", "get_items", "Tools", "help", "List"}, reserved)

	assert.Equal(t, map[string]string{
		"GetItems":  "GetItems",
		"get_items": "get_items",
		"Tools":     "Tools",
		"help":      "help-tool",
		"List":      "list",
	}, got)
}

func TestParams(t *testing.T) {
	cases := []struct {
		Name   string
		Schema string
		Param  Param
	}{
		{Name: "string", Schema: `{"type":"string"}`, Param: Param{Kind: String}},
		{Name: "integer", Schema: `{"type":"integer"}`, Param: Param{Kind: Integer}},
		{Name: "nullable number", Schema: `{"type":["number","null"]}`, Param: Param{Kind: Number}},
		{Name: "boolean", Schema: `{"type":"boolean"}`, Param: Param{Kind: Boolean}},
		{Name: "enum", Schema: `{"enum":["a","b"]}`, Param: Param{Kind: String, Enum: []string{"a", "b"}}},
		{Name: "const", Schema: `{"const":"a"}`, Param: Param{Kind: String, Enum: []string{"a"}}},
		{Name: "object", Schema: `{"type":"object"}`, Param: Param{Kind: JSON}},
		{Name: "array of strings", Schema: `{"type":"array","items":{"type":"string"}}`, Param: Param{Kind: String, Array: true}},
		{Name: "array of objects", Schema: `{"type":"array","items":{"type":"object"}}`, Param: Param{Kind: JSON, Array: true}},
		{Name: "array of arrays", Schema: `{"type":"array","items":{"type":"array","items":{"type":"string"}}}`, Param: Param{Kind: JSON, Array: true}},
		{
			Name:   "enum or object",
			Schema: `{"anyOf":[{"type":"string","enum":["inbox","today"]},{"type":"object"}]}`,
			Param:  Param{Kind: StringOrJSON, Enum: []string{"inbox", "today"}},
		},
		{
			Name:   "enum or pattern",
			Schema: `{"anyOf":[{"type":"string","enum":["today"]},{"type":"string","pattern":"^\\d+$"}]}`,
			Param:  Param{Kind: String},
		},
		{Name: "enums merge", Schema: `{"oneOf":[{"enum":["a"]},{"enum":["b"]}]}`, Param: Param{Kind: String, Enum: []string{"a", "b"}}},
		{Name: "mixed scalars", Schema: `{"anyOf":[{"type":"string"},{"type":"integer"}]}`, Param: Param{Kind: JSON}},
		{Name: "ref", Schema: `{"$ref":"#/$defs/when"}`, Param: Param{Kind: String, Enum: []string{"today", "someday"}}},
		{Name: "ref to a missing def", Schema: `{"$ref":"#/$defs/missing"}`, Param: Param{Kind: JSON}},
		{Name: "no type", Schema: `{}`, Param: Param{Kind: JSON}},
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			var prop map[string]any
			require.NoError(t, json.Unmarshal([]byte(tc.Schema), &prop))
			root := map[string]any{
				"$defs":      map[string]any{"when": map[string]any{"enum": []any{"today", "someday"}}},
				"properties": map[string]any{"p": prop},
				"required":   []any{"p"},
			}

			ps := Params(root)
			require.Len(t, ps, 1)
			want := tc.Param
			want.Name, want.Required = "p", true
			assert.Equal(t, want, ps[0])
		})
	}
}

func TestParams_selfReference(t *testing.T) {
	root := map[string]any{
		"$defs":      map[string]any{"node": map[string]any{"$ref": "#/$defs/node"}},
		"properties": map[string]any{"p": map[string]any{"$ref": "#/$defs/node"}},
	}
	assert.Equal(t, []Param{{Name: "p", Kind: JSON}}, Params(root))
}

func TestValue(t *testing.T) {
	cases := []struct {
		Name  string
		Param Param
		Args  []string
		JSON  string
		Error string
	}{
		{Name: "string stays literal", Param: Param{Kind: String}, Args: []string{"007"}, JSON: `"007"`},
		{Name: "integer", Param: Param{Kind: Integer}, Args: []string{"9007199254740993"}, JSON: `9007199254740993`},
		{Name: "integer forms JSON lacks", Param: Param{Kind: Integer}, Args: []string{"+007"}, JSON: `7`},
		{Name: "not an integer", Param: Param{Kind: Integer}, Args: []string{"1.5"}, Error: "not an integer"},
		{Name: "number", Param: Param{Kind: Number}, Args: []string{"1.50"}, JSON: `1.50`},
		{Name: "not a number", Param: Param{Kind: Number}, Args: []string{"NaN"}, Error: "not a number"},
		{Name: "boolean", Param: Param{Kind: Boolean}, Args: []string{"false"}, JSON: `false`},
		{Name: "JSON", Param: Param{Kind: JSON}, Args: []string{`{"a":1}`}, JSON: `{"a":1}`},
		{Name: "two JSON values", Param: Param{Kind: JSON}, Args: []string{`{} {}`}, Error: "more than one value"},
		{Name: "string or JSON, string", Param: Param{Kind: StringOrJSON}, Args: []string{"today"}, JSON: `"today"`},
		{Name: "string or JSON, JSON", Param: Param{Kind: StringOrJSON}, Args: []string{` {"id":"x"}`}, JSON: `{"id":"x"}`},
		{Name: "repeatable", Param: Param{Kind: String, Array: true}, Args: []string{"a", "b,c"}, JSON: `["a","b,c"]`},
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			v := &Value{Param: tc.Param}
			var err error
			for _, arg := range tc.Args {
				if err = v.Set(arg); err != nil {
					break
				}
			}
			if tc.Error != "" {
				assert.ErrorContains(t, err, tc.Error)
				return
			}
			require.NoError(t, err)

			got, set := v.Get()
			require.True(t, set)
			data, err := json.Marshal(got)
			require.NoError(t, err)
			assert.JSONEq(t, tc.JSON, string(data))
		})
	}
}

func TestValue_unset(t *testing.T) {
	_, set := (&Value{Param: Param{Kind: String}}).Get()
	assert.False(t, set)
}

func TestDecodeObject(t *testing.T) {
	m, err := DecodeObject([]byte(" \n"))
	require.NoError(t, err)
	assert.Empty(t, m)

	m, err = DecodeObject([]byte(`{"n":1.0}`))
	require.NoError(t, err)
	assert.Equal(t, json.Number("1.0"), m["n"])

	_, err = DecodeObject([]byte(`[1]`))
	assert.ErrorContains(t, err, "must be a JSON object")
}
