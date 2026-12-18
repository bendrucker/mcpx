package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var update = flag.Bool("update", false, "rewrite testdata/things.golden")

// thingsTools is Things 3.26's real tool list, saved from thingscli mcp.
func thingsTools(t *testing.T) *cacheEntry {
	t.Helper()
	data, err := os.ReadFile("testdata/things-tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var tools []*mcp.Tool
	if err := json.Unmarshal(data, &tools); err != nil {
		t.Fatal(err)
	}
	return &cacheEntry{Format: cacheFormat, Server: &mcp.Implementation{Name: "Things", Version: "3.26"}, Tools: tools}
}

// TestThingsFlags pins the commands and flags made from Things' tool list, so a change to
// the mapping, or a Things update saved into the fixture, shows up as a diff.
func TestThingsFlags(t *testing.T) {
	entry := thingsTools(t)
	names := make([]string, len(entry.Tools))
	for i, tool := range entry.Tools {
		names[i] = tool.Name
	}
	commands := aliases(names, reserved)
	sort.Slice(entry.Tools, func(i, j int) bool { return commands[entry.Tools[i].Name] < commands[entry.Tools[j].Name] })

	var b strings.Builder
	for _, tool := range entry.Tools {
		fmt.Fprintln(&b, commands[tool.Name])
		ps, flags := toolFlags(tool)
		for _, p := range ps {
			name := "(--input only)"
			if f, ok := flags[p.name]; ok {
				name = "--" + f
			}
			line := fmt.Sprintf("  %s %s", name, p.kind)
			if p.array {
				line += " repeatable"
			}
			if p.required {
				line += " required"
			}
			if len(p.enum) > 0 {
				line += " [" + strings.Join(p.enum, " ") + "]"
			}
			fmt.Fprintln(&b, line)
		}
	}
	got := b.String()

	const path = "testdata/things.golden"
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("flags differ from %s; rerun with -update and review the diff\n%s", path, got)
	}
}

// TestThingsHelp builds the command tree from Things' tool list and renders every tool's
// help, which catches flag collisions cobra would panic on.
func TestThingsHelp(t *testing.T) {
	entry := thingsTools(t)
	names := make([]string, len(entry.Tools))
	for i, tool := range entry.Tools {
		names[i] = tool.Name
	}
	for original, command := range aliases(names, reserved) {
		t.Run(original, func(t *testing.T) {
			var out, errOut bytes.Buffer
			co := callOptions{errors: "text"}
			root := newRoot("things", entry, nil, &co, system{stdout: &out, stderr: &errOut})
			root.SetArgs([]string{command, "--help"})
			root.SetOut(&out)
			root.SetErr(&errOut)
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "things "+command) {
				t.Errorf("help for %s:\n%s", command, out.String())
			}
		})
	}
}
