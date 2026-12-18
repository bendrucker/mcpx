package main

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

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
	tests := []struct {
		name   string
		stdin  string
		args   []string
		stdout string
	}{
		{"string branch", "", []string{"get-list-contents", "--list", "today"}, `{"items":["first"],"nextCursor":"p2"}`},
		{"original names", "", []string{"GetListContents", "--list", "today"}, `{"items":["first"],"nextCursor":"p2"}`},
		{"repeatable arrays", "", []string{"find-items", "--ids", "a", "--ids", "b,c", "--when", "2026-12-18", "--types", "to-do"},
			`{"args":{"ids":["a","b,c"],"types":["to-do"],"when":["2026-12-18"]}}`},
		{"object as JSON", "", []string{"find-items", "--parent", `{"type":"project","id":"X"}`}, `{"args":{"parent":{"id":"X","type":"project"}}}`},
		{"integer kept exact", "", []string{"find-items", "--limit", "9007199254740993"}, `{"args":{"limit":9007199254740993}}`},
		{"integer in a form JSON lacks", "", []string{"find-items", "--limit", "+007"}, `{"args":{"limit":7}}`},
		{"bare boolean", "", []string{"find-items", "--archived"}, `{"args":{"archived":true}}`},
		{"boolean false", "", []string{"find-items", "--archived=false"}, `{"args":{"archived":false}}`},
		{"properties named like call options", "", []string{"find-items", "--input", "x", "--raw", "y"}, `{"args":{"input":"x","raw":"y"}}`},
		{"input from stdin with flag override", `{"items":[{"operation":"create"}],"dryRun":false}`,
			[]string{"--input", "-", "create-or-update-items", "--dry-run"}, `{"args":{"dryRun":true,"items":[{"operation":"create"}]}}`},
		{"repeated JSON objects", "", []string{"create-or-update-items", "--items", `{"operation":"create"}`, "--items", `{"operation":"update","id":"1"}`},
			`{"args":{"items":[{"operation":"create"},{"id":"1","operation":"update"}]}}`},
		{"no structured content prints content", "", []string{"say-hello"}, `[{"type":"text","text":"hello"}]`},
		{"reserved name keeps original", "", []string{"Tools"}, `{"args":{}}`},
		{"property named help via input", "", []string{"--input", `{"help":"x"}`, "find-items"}, `{"args":{"help":"x"}}`},
		{"all pages", "", []string{"--all", "get-list-contents", "--list", "today"},
			"{\"items\":[\"first\"],\"nextCursor\":\"p2\"}\n{\"items\":[\"second\"]}"},
		{"call options with values", "", []string{"--timeout=5s", "--errors", "json", "get-list-contents", "--list", "today"}, `{"items":["first"],"nextCursor":"p2"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := invoke(t, tt.stdin, tt.args...)
			if r.code != exitOK {
				t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
			}
			if got := strings.TrimSpace(r.stdout); got != tt.stdout {
				t.Errorf("stdout\n got %s\nwant %s", got, tt.stdout)
			}
		})
	}
}

func TestErrors(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		code   int
		stderr string
	}{
		{"tool error", []string{"fail"}, exitTool, "list must be one of inbox, today"},
		{"unknown tool", []string{"nope"}, exitUsage, `unknown tool "nope"`},
		{"unknown tool, direct", []string{"--input", "{}", "Nope"}, exitUsage, "Nope"},
		{"unknown flag", []string{"find-items", "--nope", "x"}, exitUsage, "unknown flag: --nope"},
		{"unknown call option", []string{"--nope", "find-items"}, exitUsage, "unknown flag: --nope"},
		{"bad integer", []string{"find-items", "--limit", "x"}, exitUsage, "not an integer"},
		{"bad JSON", []string{"find-items", "--parent", "{"}, exitUsage, "invalid JSON"},
		{"bad input", []string{"--input", "[1]", "find-items"}, exitUsage, "--input"},
		{"call option after tool name", []string{"get-list-contents", "--all", "--list", "today"}, exitUsage, "unknown flag: --all"},
		{"positional", []string{"get-list-contents", "today"}, exitUsage, "takes no arguments"},
		{"all without cursor", []string{"--all", "find-items"}, exitUsage, "takes no cursor"},
		{"repeated cursor", []string{"--all", "loop"}, exitUnknown, `cursor "same" twice`},
		{"bad timeout", []string{"--timeout", "soon", "find-items"}, exitUsage, "--timeout"},
		{"bad errors format", []string{"--errors", "yaml", "find-items"}, exitUsage, "--errors"},
		{"timeout", []string{"--timeout", "50ms", "slow"}, exitTimeout, "timed out"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := invoke(t, "", tt.args...)
			if r.code != tt.code {
				t.Fatalf("exit %d, want %d, stderr %q", r.code, tt.code, r.stderr)
			}
			if r.stdout != "" && tt.code != exitUnknown {
				t.Errorf("stdout %q, want nothing", r.stdout)
			}
			if !strings.Contains(r.stderr, tt.stderr) {
				t.Errorf("stderr %q, want %q", r.stderr, tt.stderr)
			}
		})
	}
}

func TestJSONErrors(t *testing.T) {
	r := invoke(t, "", "--errors", "json", "fail")
	var line struct{ Kind, Message string }
	if err := json.Unmarshal([]byte(r.stderr), &line); err != nil {
		t.Fatalf("stderr %q: %v", r.stderr, err)
	}
	if r.code != exitTool || line.Kind != "tool" || line.Message != "list must be one of inbox, today" {
		t.Errorf("exit %d, %+v", r.code, line)
	}

	r = invoke(t, "", "--errors", "json", "find-items", "--limit", "x")
	if r.code != exitUsage || !strings.Contains(r.stderr, `"kind":"usage"`) {
		t.Errorf("exit %d, stderr %q", r.code, r.stderr)
	}
}

func TestInterrupt(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	time.AfterFunc(50*time.Millisecond, func() { cancel(errInterrupted) })
	r := newHarness(t).run(ctx, "", "slow")
	if r.code != exitInterrupted {
		t.Errorf("exit %d, stderr %q", r.code, r.stderr)
	}
}

type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, syscall.EPIPE }

func TestClosedStdout(t *testing.T) {
	h := newHarness(t)
	var errOut bytes.Buffer
	code := run(context.Background(), []string{"s", "--", "say-hello"}, h.system("", brokenPipe{}, &errOut))
	if code != exitPipe || errOut.Len() != 0 {
		t.Errorf("exit %d, stderr %q", code, errOut.String())
	}
}

func TestCache(t *testing.T) {
	h := newHarness(t)

	// With nothing cached, help reads the tool list from the server.
	if r := h.invoke("", "get-list-contents", "--help"); r.code != exitOK || h.dials != 1 {
		t.Fatalf("exit %d, dials %d", r.code, h.dials)
	}
	// Then help and completion answer from the cache.
	h.invoke("", "--help")
	h.invoke("", "__complete", "get-list-contents", "--list", "")
	if h.dials != 1 {
		t.Errorf("dials %d after cached help and completion, want 1", h.dials)
	}
	// --refresh goes back to the server.
	h.invoke("", "--refresh", "--help")
	if h.dials != 2 {
		t.Errorf("dials %d after --refresh, want 2", h.dials)
	}
	// Calls always read the live tool list, even with a cache.
	before := h.fake.count("tools/list")
	h.invoke("", "get-list-contents", "--list", "today")
	if got := h.fake.count("tools/list"); got != before+1 {
		t.Errorf("tools/list count %d, want %d", got, before+1)
	}
	// --input with a tool's original name needs no tool list at all.
	before = h.fake.count("tools/list")
	r := h.invoke("", "--input", `{"list":"today"}`, "GetListContents")
	if r.code != exitOK || h.fake.count("tools/list") != before {
		t.Errorf("direct call: exit %d, stderr %q, tools/list %d", r.code, r.stderr, h.fake.count("tools/list")-before)
	}
	// A command name is mapped with the live list, never the cache.
	r = h.invoke("", "--input", `{"list":"today"}`, "get-list-contents")
	if r.code != exitOK || h.fake.count("tools/list") != before+1 {
		t.Errorf("direct call by command name: exit %d, stderr %q", r.code, r.stderr)
	}
}

func TestHelpForNewTool(t *testing.T) {
	h := newHarness(t)
	stale := &cacheEntry{Format: cacheFormat, Tools: []*mcp.Tool{{Name: "FindItems", InputSchema: map[string]any{"type": "object"}}}}
	if err := writeCache(h.cache, "fake", stale); err != nil {
		t.Fatal(err)
	}
	if r := h.invoke("", "find-items", "--help"); r.code != exitOK || h.dials != 0 {
		t.Fatalf("cached tool: exit %d, dials %d", r.code, h.dials)
	}
	if r := h.invoke("", "get-list-contents", "--help"); r.code != exitOK || h.dials != 1 || !strings.Contains(r.stdout, "--list") {
		t.Errorf("tool missing from the cache: exit %d, dials %d, stdout %q", r.code, h.dials, r.stdout)
	}
}

func TestRouting(t *testing.T) {
	env := func(string) string { return "" }
	tests := []struct {
		args []string
		want route
	}{
		{[]string{"find-items", "--help"}, routeHelp},
		{[]string{"find-items", "--title", "--help"}, routeCall},
		{[]string{"find-items", "--title=x", "-h"}, routeHelp},
		{[]string{"find-items", "--", "--help"}, routeCall},
		{[]string{"--refresh=1", "find-items"}, routeCall},
		{[]string{"--input", "{}", "tools"}, routeDirect},
		{[]string{"tools"}, routeTools},
		{[]string{"completion", "zsh"}, routeCompletion},
		{[]string{"__complete", "x"}, routeComplete},
		{nil, routeHelp},
	}
	for _, tt := range tests {
		_, got, err := classifyArgs(tt.args, env)
		if err != nil || got != tt.want {
			t.Errorf("classifyArgs(%q) = %v, %v; want %v", tt.args, got, err, tt.want)
		}
	}
	for _, bad := range [][]string{{"--refresh=maybe", "x"}, {"--timeout", "0s", "x"}} {
		if _, _, err := classifyArgs(bad, env); err == nil {
			t.Errorf("classifyArgs(%q) succeeded", bad)
		}
	}
	if _, _, err := classifyArgs([]string{"x"}, func(string) string { return "0" }); err == nil {
		t.Error("MCPX_TIMEOUT=0 accepted")
	}
}

func TestReservedToolNames(t *testing.T) {
	got := aliases([]string{"help", "Tools", "GetItems"}, reserved)
	want := map[string]string{"help": "help-tool", "Tools": "Tools", "GetItems": "get-items"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("aliases[%q] = %q, want %q", k, got[k], v)
		}
	}
}

func TestCompletion(t *testing.T) {
	h := newHarness(t)

	r := h.invoke("", "completion", "zsh")
	if r.code != exitOK || !strings.Contains(r.stdout, "#compdef fake") || h.dials != 0 {
		t.Fatalf("completion zsh: exit %d, dials %d, stdout %.80q", r.code, h.dials, r.stdout)
	}

	// With no cache entry, a TAB starts the server once.
	r = h.invoke("", "__complete", "")
	if h.dials != 1 || !strings.Contains(r.stdout, "get-list-contents\tGetListContents does a thing.") {
		t.Errorf("dials %d, stdout %q", h.dials, r.stdout)
	}
	r = h.invoke("", "__complete", "get-list-contents", "--list", "")
	if !strings.Contains(r.stdout, "inbox\ntoday\n:4") || h.dials != 1 {
		t.Errorf("enum completion: dials %d, stdout %q", h.dials, r.stdout)
	}
	r = h.invoke("", "__complete", "--errors", "")
	if !strings.Contains(r.stdout, "text\njson\n:4") {
		t.Errorf("call option completion: %q", r.stdout)
	}
}

func TestToolsCommand(t *testing.T) {
	r := invoke(t, "", "tools")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	var out struct {
		Mcpx   struct{ Format int }
		Server struct{ Name, Version string }
		Tools  []struct {
			Command, Name string
			Flags         []toolFlag
		}
	}
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.Mcpx.Format != 1 || out.Server.Name != "Fake" || len(out.Tools) != 8 || out.Tools[0].Command != "Tools" {
		t.Fatalf("unexpected tools output: %+v", out)
	}
	for _, tool := range out.Tools {
		if tool.Name != "GetListContents" {
			continue
		}
		want := []toolFlag{
			{Flag: "--cursor", Property: "cursor", Kind: "string"},
			{Flag: "--list", Property: "list", Kind: "string|json", Enum: []string{"inbox", "today"}, Required: true},
		}
		got, _ := json.Marshal(tool.Flags)
		wantJSON, _ := json.Marshal(want)
		if string(got) != string(wantJSON) {
			t.Errorf("flags\n got %s\nwant %s", got, wantJSON)
		}
	}

	r = invoke(t, "", "tools", "find-items")
	if !strings.Contains(r.stdout, `"name":"FindItems"`) || !strings.Contains(r.stdout, `"property":"help","kind":"string"`) {
		t.Errorf("tools find-items: %s", r.stdout)
	}
}

func TestHelp(t *testing.T) {
	r := invoke(t, "", "get-list-contents", "--help")
	for _, want := range []string{"--list string|json", "One of: inbox, today.", "Required.", "--cursor string"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("help missing %q:\n%s", want, r.stdout)
		}
	}
	r = invoke(t, "", "--help")
	if !strings.Contains(r.stdout, "find-items") || !strings.Contains(r.stdout, "FindItems does a thing.") || strings.Contains(r.stdout, "More detail") {
		t.Errorf("root help:\n%s", r.stdout)
	}
	r = invoke(t, "", "find-items", "--help")
	if r.code != exitOK || !strings.Contains(r.stdout, "--limit") {
		t.Errorf("a property named help must not replace --help:\n%s", r.stdout)
	}
}

func TestOptions(t *testing.T) {
	for _, args := range [][]string{{"server"}, {"--", "tool"}, {"--bogus", "s", "--"}, {"--name"}, {"--sep", "::", "s", "--", "t"}} {
		if _, err := parseOptions(args); err == nil {
			t.Errorf("parseOptions(%q) succeeded", args)
		}
	}
	opts, err := parseOptions([]string{"--name=things", "/bin/thingscli", "mcp", "--", "get-list-contents"})
	if err != nil || opts.name != "things" || strings.Join(opts.server, " ") != "/bin/thingscli mcp" || opts.rest[0] != "get-list-contents" {
		t.Errorf("parseOptions: %+v, %v", opts, err)
	}
	opts, err = parseOptions([]string{"--sep", "::", "npx", "-y", "srv", "--", "x", "::", "tool"})
	if err != nil || strings.Join(opts.server, " ") != "npx -y srv -- x" || strings.Join(opts.rest, " ") != "tool" {
		t.Errorf("--sep: %+v, %v", opts, err)
	}
}

func TestServerFailure(t *testing.T) {
	var out, errOut bytes.Buffer
	sys := system{stdin: strings.NewReader(""), stdout: &out, stderr: &errOut, getenv: func(string) string { return "" }, endpoint: stdio}
	code := run(context.Background(), []string{"/nonexistent/server", "--", "find-items"}, sys)
	if code != exitNotSent || !strings.Contains(errOut.String(), "/nonexistent/server") {
		t.Errorf("exit %d, stderr %q", code, errOut.String())
	}
}
