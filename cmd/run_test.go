package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bendrucker/mcpx/internal/cache"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fake server's schemas copy the shapes in Things 3.26's tool list: a string-or-object
// list, arrays of anyOf strings, $ref'd if/then/else items, and a property named type.
const listSchema = `{
  "type": "object", "additionalProperties": false, "required": ["list"],
  "properties": {
    "cursor": {"type": "string", "description": "The nextCursor of the previous call."},
    "list": {"description": "A built-in list or a project.", "anyOf": [
      {"type": "string", "enum": ["inbox", "today"]},
      {"type": "object", "required": ["type", "id"], "properties": {"type": {"type": "string", "enum": ["project", "area"]}, "id": {"type": "string"}}}
    ]}
  }
}`

const findSchema = `{
  "type": "object", "additionalProperties": false,
  "properties": {
    "ids": {"type": "array", "items": {"type": "string"}, "minItems": 1},
    "when": {"type": "array", "items": {"anyOf": [{"type": "string", "enum": ["today", "someday"]}, {"type": "string", "pattern": "^\\d{4}-\\d{2}-\\d{2}$"}]}},
    "types": {"type": "array", "items": {"type": "string", "enum": ["to-do", "project"]}},
    "parent": {"type": "object", "properties": {"type": {"type": "string"}, "id": {"type": "string"}}},
    "limit": {"type": "integer"},
    "archived": {"type": "boolean"},
    "input": {"type": "string"},
    "raw": {"type": "string"},
    "help": {"type": "string"}
  }
}`

const createSchema = `{
  "type": "object", "required": ["items"],
  "$defs": {
    "operation": {"type": "object", "properties": {"operation": {"enum": ["create", "update"]}},
      "if": {"properties": {"operation": {"const": "create"}}}, "then": {"required": ["attributes"]}, "else": {"required": ["id"]}}
  },
  "properties": {
    "items": {"type": "array", "items": {"$ref": "#/$defs/operation"}},
    "dryRun": {"type": "boolean"}
  }
}`

const cursorSchema = `{"type": "object", "properties": {"cursor": {"type": "string"}}}`

const echoOutput = `{"type": "object"}`

// fake is an in-process server that counts the requests it receives.
type fake struct {
	server *mcp.Server
	mu     sync.Mutex
	counts map[string]int
}

func (f *fake) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[method]
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{server: mcp.NewServer(&mcp.Implementation{Name: "Fake", Version: "1.0"}, nil), counts: map[string]int{}}
	f.server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			f.mu.Lock()
			f.counts[method]++
			f.mu.Unlock()
			return next(ctx, method, req)
		}
	})
	add := func(name, input, output string, h mcp.ToolHandler) {
		tool := &mcp.Tool{Name: name, Description: name + " does a thing.\tMore detail.", InputSchema: json.RawMessage(input)}
		if output != "" {
			tool.OutputSchema = json.RawMessage(output)
		}
		f.server.AddTool(tool, h)
	}
	echo := func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		dec := json.NewDecoder(bytes.NewReader(req.Params.Arguments))
		dec.UseNumber()
		var args map[string]any
		if err := dec.Decode(&args); err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: "{}"}},
			StructuredContent: map[string]any{"args": args},
		}, nil
	}
	add("GetListContents", listSchema, echoOutput, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct{ Cursor string }
		_ = json.Unmarshal(req.Params.Arguments, &args)
		page := map[string]any{"items": []any{"first"}, "nextCursor": "p2"}
		if args.Cursor == "p2" {
			page = map[string]any{"items": []any{"second"}}
		}
		return &mcp.CallToolResult{StructuredContent: page, Content: []mcp.Content{&mcp.TextContent{Text: "{}"}}}, nil
	})
	add("FindItems", findSchema, echoOutput, echo)
	add("CreateOrUpdateItems", createSchema, echoOutput, echo)
	add("Tools", `{"type": "object"}`, echoOutput, echo)
	add("SayHello", `{"type": "object"}`, "", func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hello"}}}, nil
	})
	add("Fail", `{"type": "object"}`, echoOutput, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "list must be one of inbox, today"}}}, nil
	})
	add("Loop", cursorSchema, echoOutput, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{StructuredContent: map[string]any{"nextCursor": "same"}}, nil
	})
	add("Slow", `{"type": "object"}`, echoOutput, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return &mcp.CallToolResult{}, nil
		}
	})
	return f
}

// harness runs mcpx against a fake server with its own cache directory.
type harness struct {
	t     *testing.T
	fake  *fake
	cache string
	dials int
}

func newHarness(t *testing.T) *harness {
	return &harness{t: t, fake: newFake(t), cache: t.TempDir()}
}

type result struct {
	code           int
	stdout, stderr string
}

func (h *harness) system(stdin string, stdout io.Writer, stderr io.Writer) system {
	return system{
		stdin:    strings.NewReader(stdin),
		stdout:   stdout,
		stderr:   stderr,
		getenv:   func(string) string { return "" },
		cacheDir: h.cache,
		endpoint: func(server []string) endpoint {
			return endpoint{label: server[0], key: "fake", dial: func(io.Writer) mcp.Transport {
				h.dials++
				serverT, clientT := mcp.NewInMemoryTransports()
				ss, err := h.fake.server.Connect(context.Background(), serverT, nil)
				if err != nil {
					h.t.Fatal(err)
				}
				h.t.Cleanup(func() { _ = ss.Close() })
				return clientT
			}}
		},
	}
}

func (h *harness) run(ctx context.Context, stdin string, args ...string) result {
	h.t.Helper()
	var out, errOut bytes.Buffer
	full := append([]string{"--name", "fake", "fake-server", "--"}, args...)
	code := run(ctx, full, h.system(stdin, &out, &errOut))
	return result{code, out.String(), errOut.String()}
}

func (h *harness) invoke(stdin string, args ...string) result {
	h.t.Helper()
	return h.run(context.Background(), stdin, args...)
}

func invoke(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	return newHarness(t).invoke(stdin, args...)
}

func TestCall(t *testing.T) {
	cases := []struct {
		Name   string
		Stdin  string
		Args   []string
		Stdout string
	}{
		{Name: "string branch", Args: []string{"get-list-contents", "--list", "today"}, Stdout: `{"items":["first"],"nextCursor":"p2"}`},
		{Name: "original names", Args: []string{"GetListContents", "--list", "today"}, Stdout: `{"items":["first"],"nextCursor":"p2"}`},
		{
			Name:   "repeatable arrays",
			Args:   []string{"find-items", "--ids", "a", "--ids", "b,c", "--when", "2026-12-18", "--types", "to-do"},
			Stdout: `{"args":{"ids":["a","b,c"],"types":["to-do"],"when":["2026-12-18"]}}`,
		},
		{Name: "object as JSON", Args: []string{"find-items", "--parent", `{"type":"project","id":"X"}`}, Stdout: `{"args":{"parent":{"id":"X","type":"project"}}}`},
		{Name: "integer kept exact", Args: []string{"find-items", "--limit", "9007199254740993"}, Stdout: `{"args":{"limit":9007199254740993}}`},
		{Name: "integer in a form JSON lacks", Args: []string{"find-items", "--limit", "+007"}, Stdout: `{"args":{"limit":7}}`},
		{Name: "bare boolean", Args: []string{"find-items", "--archived"}, Stdout: `{"args":{"archived":true}}`},
		{Name: "boolean false", Args: []string{"find-items", "--archived=false"}, Stdout: `{"args":{"archived":false}}`},
		{Name: "properties named like call options", Args: []string{"find-items", "--input", "x", "--raw", "y"}, Stdout: `{"args":{"input":"x","raw":"y"}}`},
		{
			Name:   "input from stdin with flag override",
			Stdin:  `{"items":[{"operation":"create"}],"dryRun":false}`,
			Args:   []string{"--input", "-", "create-or-update-items", "--dry-run"},
			Stdout: `{"args":{"dryRun":true,"items":[{"operation":"create"}]}}`,
		},
		{
			Name:   "repeated JSON objects",
			Args:   []string{"create-or-update-items", "--items", `{"operation":"create"}`, "--items", `{"operation":"update","id":"1"}`},
			Stdout: `{"args":{"items":[{"operation":"create"},{"id":"1","operation":"update"}]}}`,
		},
		{Name: "no structured content prints content", Args: []string{"say-hello"}, Stdout: `[{"type":"text","text":"hello"}]`},
		{Name: "reserved name keeps original", Args: []string{"Tools"}, Stdout: `{"args":{}}`},
		{Name: "property named help via input", Args: []string{"--input", `{"help":"x"}`, "find-items"}, Stdout: `{"args":{"help":"x"}}`},
		{
			Name:   "all pages",
			Args:   []string{"--all", "get-list-contents", "--list", "today"},
			Stdout: "{\"items\":[\"first\"],\"nextCursor\":\"p2\"}\n{\"items\":[\"second\"]}",
		},
		{
			Name:   "call options with values",
			Args:   []string{"--timeout=5s", "--errors", "json", "get-list-contents", "--list", "today"},
			Stdout: `{"items":["first"],"nextCursor":"p2"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			r := invoke(t, tc.Stdin, tc.Args...)
			require.Equal(t, exitOK, r.code, r.stderr)
			assert.Equal(t, tc.Stdout, strings.TrimSpace(r.stdout))
		})
	}
}

func TestCall_errors(t *testing.T) {
	cases := []struct {
		Name   string
		Args   []string
		Code   int
		Stderr string
	}{
		{Name: "tool error", Args: []string{"fail"}, Code: exitTool, Stderr: "list must be one of inbox, today"},
		{Name: "unknown tool", Args: []string{"nope"}, Code: exitUsage, Stderr: `unknown tool "nope"`},
		{Name: "unknown tool, direct", Args: []string{"--input", "{}", "Nope"}, Code: exitUsage, Stderr: "Nope"},
		{Name: "unknown flag", Args: []string{"find-items", "--nope", "x"}, Code: exitUsage, Stderr: "unknown flag: --nope"},
		{Name: "unknown call option", Args: []string{"--nope", "find-items"}, Code: exitUsage, Stderr: "unknown flag: --nope"},
		{Name: "bad integer", Args: []string{"find-items", "--limit", "x"}, Code: exitUsage, Stderr: "not an integer"},
		{Name: "bad JSON", Args: []string{"find-items", "--parent", "{"}, Code: exitUsage, Stderr: "invalid JSON"},
		{Name: "bad input", Args: []string{"--input", "[1]", "find-items"}, Code: exitUsage, Stderr: "--input"},
		{Name: "call option after tool name", Args: []string{"get-list-contents", "--all", "--list", "today"}, Code: exitUsage, Stderr: "unknown flag: --all"},
		{Name: "positional", Args: []string{"get-list-contents", "today"}, Code: exitUsage, Stderr: "takes no arguments"},
		{Name: "all without cursor", Args: []string{"--all", "find-items"}, Code: exitUsage, Stderr: "takes no cursor"},
		{Name: "bad timeout", Args: []string{"--timeout", "soon", "find-items"}, Code: exitUsage, Stderr: "--timeout"},
		{Name: "bad errors format", Args: []string{"--errors", "yaml", "find-items"}, Code: exitUsage, Stderr: "--errors"},
		{Name: "timeout", Args: []string{"--timeout", "50ms", "slow"}, Code: exitTimeout, Stderr: "timed out"},
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			r := invoke(t, "", tc.Args...)
			require.Equal(t, tc.Code, r.code, r.stderr)
			assert.Empty(t, r.stdout)
			assert.Contains(t, r.stderr, tc.Stderr)
		})
	}
}

func TestCall_repeatedCursor(t *testing.T) {
	r := invoke(t, "", "--all", "loop")
	assert.Equal(t, exitUnknown, r.code)
	assert.Equal(t, "{\"nextCursor\":\"same\"}\n{\"nextCursor\":\"same\"}", strings.TrimSpace(r.stdout), "pages before the repeat are printed")
	assert.Contains(t, r.stderr, `cursor "same" twice`)
}

func TestCall_jsonErrors(t *testing.T) {
	r := invoke(t, "", "--errors", "json", "fail")
	assert.Equal(t, exitTool, r.code)
	assert.JSONEq(t, `{"kind":"tool","message":"list must be one of inbox, today"}`, r.stderr)

	r = invoke(t, "", "--errors", "json", "find-items", "--limit", "x")
	assert.Equal(t, exitUsage, r.code)
	assert.Contains(t, r.stderr, `"kind":"usage"`)
}

func TestCall_interrupt(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	time.AfterFunc(50*time.Millisecond, func() { cancel(ErrInterrupted) })
	r := newHarness(t).run(ctx, "", "slow")
	assert.Equal(t, exitInterrupted, r.code, r.stderr)
}

type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, syscall.EPIPE }

func TestCall_closedStdout(t *testing.T) {
	h := newHarness(t)
	var errOut bytes.Buffer
	code := run(context.Background(), []string{"s", "--", "say-hello"}, h.system("", brokenPipe{}, &errOut))
	assert.Equal(t, exitPipe, code)
	assert.Empty(t, errOut.String())
}

func TestCache(t *testing.T) {
	h := newHarness(t)

	r := h.invoke("", "get-list-contents", "--help")
	require.Equal(t, exitOK, r.code)
	assert.Equal(t, 1, h.dials, "help with nothing cached reads the server")

	h.invoke("", "--help")
	h.invoke("", "__complete", "get-list-contents", "--list", "")
	assert.Equal(t, 1, h.dials, "help and completion answer from the cache")

	h.invoke("", "--refresh", "--help")
	assert.Equal(t, 2, h.dials, "--refresh reads the server")

	before := h.fake.count("tools/list")
	h.invoke("", "get-list-contents", "--list", "today")
	assert.Equal(t, before+1, h.fake.count("tools/list"), "a call reads the live tool list")

	before = h.fake.count("tools/list")
	r = h.invoke("", "--input", `{"list":"today"}`, "GetListContents")
	require.Equal(t, exitOK, r.code, r.stderr)
	assert.Equal(t, before, h.fake.count("tools/list"), "--input with an original name needs no tool list")

	r = h.invoke("", "--input", `{"list":"today"}`, "get-list-contents")
	require.Equal(t, exitOK, r.code, r.stderr)
	assert.Equal(t, before+1, h.fake.count("tools/list"), "a command name is mapped with the live list")
}

func TestCache_newTool(t *testing.T) {
	h := newHarness(t)
	stale := &cache.Entry{Format: cache.Format, Tools: []*mcp.Tool{{Name: "FindItems", InputSchema: map[string]any{"type": "object"}}}}
	require.NoError(t, cache.Write(h.cache, "fake", stale))

	r := h.invoke("", "find-items", "--help")
	require.Equal(t, exitOK, r.code)
	assert.Equal(t, 0, h.dials)

	r = h.invoke("", "get-list-contents", "--help")
	require.Equal(t, exitOK, r.code)
	assert.Equal(t, 1, h.dials, "help for a tool missing from the cache reads the server")
	assert.Contains(t, r.stdout, "--list")
}

func TestClassifyArgs(t *testing.T) {
	env := func(string) string { return "" }
	cases := []struct {
		Name  string
		Args  []string
		Route route
	}{
		{Name: "help after tool", Args: []string{"find-items", "--help"}, Route: routeHelp},
		{Name: "help as a flag value", Args: []string{"find-items", "--title", "--help"}, Route: routeCall},
		{Name: "help after a flag with =", Args: []string{"find-items", "--title=x", "-h"}, Route: routeHelp},
		{Name: "help after --", Args: []string{"find-items", "--", "--help"}, Route: routeCall},
		{Name: "boolean option value", Args: []string{"--refresh=1", "find-items"}, Route: routeCall},
		{Name: "input with a reserved name", Args: []string{"--input", "{}", "tools"}, Route: routeDirect},
		{Name: "tools", Args: []string{"tools"}, Route: routeTools},
		{Name: "completion script", Args: []string{"completion", "zsh"}, Route: routeCompletion},
		{Name: "completion", Args: []string{"__complete", "x"}, Route: routeComplete},
		{Name: "nothing", Route: routeHelp},
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			_, r, err := classifyArgs(tc.Args, env)
			require.NoError(t, err)
			assert.Equal(t, tc.Route, r)
		})
	}
}

func TestClassifyArgs_invalid(t *testing.T) {
	env := func(string) string { return "" }
	for _, args := range [][]string{{"--refresh=maybe", "x"}, {"--timeout", "0s", "x"}, {"--input"}} {
		_, _, err := classifyArgs(args, env)
		assert.Error(t, err, args)
	}

	_, _, err := classifyArgs([]string{"x"}, func(string) string { return "0" })
	assert.Error(t, err, "MCPX_TIMEOUT=0")
}

func TestCompletion(t *testing.T) {
	h := newHarness(t)

	r := h.invoke("", "completion", "zsh")
	require.Equal(t, exitOK, r.code)
	assert.True(t, strings.HasPrefix(r.stdout, "#compdef fake"))
	assert.Equal(t, 0, h.dials, "the script needs no server")

	r = h.invoke("", "__complete", "")
	assert.Equal(t, 1, h.dials, "a TAB with nothing cached reads the server once")
	assert.Contains(t, r.stdout, "get-list-contents\tGetListContents does a thing.")

	r = h.invoke("", "__complete", "get-list-contents", "--list", "")
	assert.Contains(t, r.stdout, "inbox\ntoday\n:4")
	assert.Equal(t, 1, h.dials)

	r = h.invoke("", "__complete", "--errors", "")
	assert.Contains(t, r.stdout, "text\njson\n:4")
}

func TestTools(t *testing.T) {
	r := invoke(t, "", "tools")
	require.Equal(t, exitOK, r.code, r.stderr)

	var out struct {
		Mcpx   struct{ Format int }
		Server struct{ Name, Version string }
		Tools  []struct {
			Command, Name string
			Flags         []toolFlag
		}
	}
	require.NoError(t, json.Unmarshal([]byte(r.stdout), &out))
	assert.Equal(t, 1, out.Mcpx.Format)
	assert.Equal(t, "Fake", out.Server.Name)
	require.Len(t, out.Tools, 8)
	assert.Equal(t, "Tools", out.Tools[0].Command)

	for _, tool := range out.Tools {
		if tool.Name == "GetListContents" {
			assert.Equal(t, []toolFlag{
				{Flag: "--cursor", Property: "cursor", Kind: "string"},
				{Flag: "--list", Property: "list", Kind: "string|json", Enum: []string{"inbox", "today"}, Required: true},
			}, tool.Flags)
		}
	}

	r = invoke(t, "", "tools", "find-items")
	assert.Contains(t, r.stdout, `"name":"FindItems"`)
	assert.Contains(t, r.stdout, `"property":"help","kind":"string"`, "a property with no flag is still listed")
}

func TestHelp(t *testing.T) {
	r := invoke(t, "", "get-list-contents", "--help")
	for _, want := range []string{"--list string|json", "One of: inbox, today.", "Required.", "--cursor string"} {
		assert.Contains(t, r.stdout, want)
	}

	r = invoke(t, "", "--help")
	assert.Contains(t, r.stdout, "find-items")
	assert.Contains(t, r.stdout, "FindItems does a thing.")
	assert.NotContains(t, r.stdout, "More detail", "the tool list shows only the first sentence")

	r = invoke(t, "", "find-items", "--help")
	assert.Equal(t, exitOK, r.code)
	assert.Contains(t, r.stdout, "--limit", "a property named help must not replace --help")
}

func TestParseOptions(t *testing.T) {
	opts, err := parseOptions([]string{"--name=things", "/bin/thingscli", "mcp", "--", "get-list-contents"})
	require.NoError(t, err)
	assert.Equal(t, "things", opts.name)
	assert.Equal(t, []string{"/bin/thingscli", "mcp"}, opts.server)
	assert.Equal(t, []string{"get-list-contents"}, opts.rest)

	opts, err = parseOptions([]string{"--sep", "::", "npx", "-y", "srv", "--", "x", "::", "tool"})
	require.NoError(t, err)
	assert.Equal(t, []string{"npx", "-y", "srv", "--", "x"}, opts.server)
	assert.Equal(t, []string{"tool"}, opts.rest)
}

func TestParseOptions_invalid(t *testing.T) {
	for _, args := range [][]string{{"server"}, {"--", "tool"}, {"--bogus", "s", "--"}, {"--name"}, {"--sep", "::", "s", "--", "t"}} {
		_, err := parseOptions(args)
		assert.Error(t, err, args)
	}
}

func TestRun_serverFailure(t *testing.T) {
	var out, errOut bytes.Buffer
	sys := system{stdin: strings.NewReader(""), stdout: &out, stderr: &errOut, getenv: func(string) string { return "" }, endpoint: stdio}
	code := run(context.Background(), []string{"/nonexistent/server", "--", "find-items"}, sys)
	assert.Equal(t, exitNotSent, code)
	assert.Contains(t, errOut.String(), "/nonexistent/server")
}
