package cmd

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/bendrucker/mcpx/internal/cache"
	"github.com/bendrucker/mcpx/internal/schema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "rewrite testdata/everything.golden")

// everythingTools is the tool list of the MCP reference server,
// @modelcontextprotocol/server-everything 2.5.0.
func everythingTools(t *testing.T) *cache.Entry {
	t.Helper()
	data, err := os.ReadFile("testdata/everything-tools.json")
	require.NoError(t, err)
	var tools []*mcp.Tool
	require.NoError(t, json.Unmarshal(data, &tools))
	return &cache.Entry{Format: cache.Format, Server: &mcp.Implementation{Name: "mcp-servers/everything", Version: "2.5.0"}, Tools: tools}
}

// TestFixtureFlags pins the commands and flags made from the fixture's tool list, so a
// change to the mapping, or a server update saved into the fixture, shows up as a diff.
func TestFixtureFlags(t *testing.T) {
	entry := everythingTools(t)
	names := make([]string, len(entry.Tools))
	for i, tool := range entry.Tools {
		names[i] = tool.Name
	}
	commands := schema.Aliases(names, reserved)
	sort.Slice(entry.Tools, func(i, j int) bool { return commands[entry.Tools[i].Name] < commands[entry.Tools[j].Name] })

	var b strings.Builder
	for _, tool := range entry.Tools {
		fmt.Fprintln(&b, commands[tool.Name])
		ps, flags := toolFlags(tool)
		for _, p := range ps {
			name := "(--input only)"
			if f, ok := flags[p.Name]; ok {
				name = "--" + f
			}
			line := fmt.Sprintf("  %s %s", name, p.Kind)
			if p.Array {
				line += " repeatable"
			}
			if p.Required {
				line += " required"
			}
			if len(p.Enum) > 0 {
				line += " [" + strings.Join(p.Enum, " ") + "]"
			}
			fmt.Fprintln(&b, line)
		}
	}
	got := b.String()

	const path = "testdata/everything.golden"
	if *update {
		require.NoError(t, os.WriteFile(path, []byte(got), 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), got, "flags differ from %s; rerun with -update and review the diff", path)
}

// TestFixtureHelp builds the command tree from the fixture's tool list and renders every tool's
// help, which catches flag collisions cobra would panic on.
func TestFixtureHelp(t *testing.T) {
	entry := everythingTools(t)
	names := make([]string, len(entry.Tools))
	for i, tool := range entry.Tools {
		names[i] = tool.Name
	}
	for original, command := range schema.Aliases(names, reserved) {
		t.Run(original, func(t *testing.T) {
			var out, errOut bytes.Buffer
			co := callOptions{errors: "text"}
			root := newRoot("everything", entry, nil, &co, system{stdout: &out, stderr: &errOut})
			root.SetArgs([]string{command, "--help"})
			root.SetOut(&out)
			root.SetErr(&errOut)
			require.NoError(t, root.Execute())
			assert.Contains(t, out.String(), "everything "+command)
		})
	}
}
