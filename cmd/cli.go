package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/bendrucker/mcpx/internal/cache"
	"github.com/bendrucker/mcpx/internal/schema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// reserved command names. A tool whose kebab name is one of these keeps its original name.
var reserved = map[string]bool{"tools": true, "help": true, "completion": true}

// builtin names commands that aren't tools, including cobra's hidden completion commands.
var builtin = map[string]bool{"tools": true, "help": true, "completion": true, "__complete": true, "__completeNoDesc": true}

// noFlag lists property names that get no flag, because cobra owns them; they can still
// be set with --input.
var noFlag = map[string]bool{"help": true}

func newRoot(name string, entry *cache.Entry, session *mcp.ClientSession, co *callOptions, sys system) *cobra.Command {
	if entry == nil {
		entry = &cache.Entry{}
	}
	root := &cobra.Command{
		Use:              name + " [CALL OPTION...] TOOL [FLAG...]",
		Short:            serverTitle(entry.Server),
		SilenceUsage:     true,
		SilenceErrors:    true,
		TraverseChildren: true,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usageError{fmt.Errorf("unknown tool %q", args[0])}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.CompletionOptions.HiddenDefaultCmd = true
	root.SetFlagErrorFunc(flagError)

	// classifyArgs has already read these; defining them again documents them in help and lets
	// the parser accept them.
	fs := root.Flags()
	fs.StringVar(&co.input, "input", co.input, "The tool's whole input as a JSON object, - for stdin, or @FILE. Flags after the tool override its properties.")
	fs.BoolVar(&co.all, "all", co.all, "Follow nextCursor and print each page as its own line.")
	fs.BoolVar(&co.raw, "raw", co.raw, "Print the whole tool result.")
	fs.DurationVar(&co.timeout, "timeout", co.timeout, "Give up after this long (exit 124). Defaults to MCPX_TIMEOUT or 1m.")
	fs.BoolVar(&co.refresh, "refresh", co.refresh, "Read the tool list from the server for help, not from the cache.")
	fs.StringVar(&co.errors, "errors", co.errors, "How to print errors on stderr: text or json.")
	_ = root.RegisterFlagCompletionFunc("errors", fixedCompletion("text", "json"))
	for _, f := range []string{"input", "timeout"} {
		_ = root.RegisterFlagCompletionFunc(f, cobra.NoFileCompletions)
	}

	names := make([]string, len(entry.Tools))
	for i, t := range entry.Tools {
		names[i] = t.Name
	}
	commands := schema.Aliases(names, reserved)
	for _, t := range entry.Tools {
		root.AddCommand(toolCommand(t, commands[t.Name], session, co, sys))
	}
	root.AddCommand(toolsCommand(entry, commands, sys.stdout))
	return root
}

func flagError(_ *cobra.Command, err error) error { return usageError{err} }

func noArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return usageError{fmt.Errorf("%s takes no arguments, got %q", cmd.Name(), args[0])}
	}
	return nil
}

func fixedCompletion(values ...string) cobra.CompletionFunc {
	return func(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
		return values, cobra.ShellCompDirectiveNoFileComp
	}
}

// toolFlags returns a tool's parameters and the flag name of each, by property name.
// Properties in noFlag have no flag name.
func toolFlags(t *mcp.Tool) ([]schema.Param, map[string]string) {
	inputSchema, _ := t.InputSchema.(map[string]any)
	ps := schema.Params(inputSchema)
	var names []string
	for _, p := range ps {
		if !noFlag[p.Name] {
			names = append(names, p.Name)
		}
	}
	return ps, schema.Aliases(names, noFlag)
}

func toolCommand(t *mcp.Tool, use string, session *mcp.ClientSession, co *callOptions, sys system) *cobra.Command {
	cmd := &cobra.Command{
		Use:               use,
		Short:             firstSentence(t.Description),
		Long:              t.Description,
		Args:              noArgs,
		ValidArgsFunction: cobra.NoFileCompletions,
	}
	if use != t.Name {
		cmd.Aliases = []string{t.Name}
	}
	cmd.SetFlagErrorFunc(flagError)

	ps, flagNames := toolFlags(t)
	var values []*schema.Value
	fs := cmd.Flags()
	for _, p := range ps {
		flag, ok := flagNames[p.Name]
		if !ok {
			continue
		}
		v := &schema.Value{Param: p}
		values = append(values, v)
		addFlag(fs, flag, v, false)
		if flag != p.Name && fs.Lookup(p.Name) == nil {
			addFlag(fs, p.Name, v, true)
		}
		completion := cobra.NoFileCompletions
		if len(p.Enum) > 0 {
			completion = fixedCompletion(p.Enum...)
		}
		_ = cmd.RegisterFlagCompletionFunc(flag, completion)
	}

	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if session == nil {
			return errors.New("no server session")
		}
		input, err := readInput(co.input, sys.stdin, sys.stderr)
		if err != nil {
			return usageError{err}
		}
		for _, v := range values {
			if value, ok := v.Get(); ok {
				input[v.Param.Name] = value
			}
		}
		inputSchema, _ := t.InputSchema.(map[string]any)
		if co.all && !hasProperty(inputSchema, "cursor") {
			return usageError{fmt.Errorf("--all: %s takes no cursor", t.Name)}
		}
		return call(cmd.Context(), session, t.Name, input, *co, sys.stdout)
	}
	return cmd
}

func addFlag(fs *pflag.FlagSet, name string, v *schema.Value, hidden bool) {
	fs.Var(v, name, oneLine(v.Param.Usage()))
	if v.Param.Kind == schema.Boolean && !v.Param.Array {
		fs.Lookup(name).NoOptDefVal = "true"
	}
	if hidden {
		_ = fs.MarkHidden(name)
	}
}

// readInput reads --input: inline JSON, - for stdin, or @FILE.
func readInput(spec string, stdin io.Reader, stderr io.Writer) (map[string]any, error) {
	var data []byte
	var err error
	switch {
	case spec == "":
		return map[string]any{}, nil
	case spec == "-":
		if f, ok := stdin.(*os.File); ok {
			if info, err := f.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
				fmt.Fprintln(stderr, "Reading the input JSON from the terminal; end it with Ctrl-D.")
			}
		}
		data, err = io.ReadAll(stdin)
	case strings.HasPrefix(spec, "@"):
		data, err = os.ReadFile(spec[1:])
	default:
		data = []byte(spec)
	}
	if err != nil {
		return nil, fmt.Errorf("--input: %w", err)
	}
	m, err := schema.DecodeObject(data)
	if err != nil {
		return nil, fmt.Errorf("--input: %w", err)
	}
	return m, nil
}

// call runs the tool, once or, with --all, once per page, printing each result as a line.
func call(ctx context.Context, session *mcp.ClientSession, name string, input map[string]any, co callOptions, stdout io.Writer) error {
	seen := map[string]bool{}
	for {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: input})
		if err != nil {
			// The server rejecting the arguments outright is a usage error, like a bad flag.
			if wire, ok := errors.AsType[*jsonrpc.Error](err); ok && wire.Code == jsonrpc.CodeInvalidParams {
				return usageError{err}
			}
			return sentError{err}
		}
		if res.IsError {
			if co.raw {
				if err := writeJSON(stdout, res); err != nil {
					return sentError{err}
				}
			}
			return toolError{errors.New(texts(res.Content))}
		}
		if err := writeJSON(stdout, output(res, co.raw)); err != nil {
			// The tool ran; only its result was lost.
			return sentError{err}
		}
		if !co.all {
			return nil
		}
		next := nextCursor(res.StructuredContent)
		if next == "" {
			return nil
		}
		if seen[next] {
			return sentError{fmt.Errorf("%s returned cursor %q twice", name, next)}
		}
		seen[next] = true
		input["cursor"] = next
	}
}

// output is what a successful call prints: its structured content when it has any,
// otherwise its content blocks.
func output(res *mcp.CallToolResult, raw bool) any {
	switch {
	case raw:
		return res
	case res.StructuredContent != nil:
		return res.StructuredContent
	case res.Content == nil:
		return []mcp.Content{}
	default:
		return res.Content
	}
}

func nextCursor(structured any) string {
	m, ok := structured.(map[string]any)
	if !ok {
		return ""
	}
	s, _ := m["nextCursor"].(string)
	return s
}

func texts(content []mcp.Content) string {
	var parts []string
	for _, c := range content {
		if t, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, t.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func writeJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func hasProperty(inputSchema map[string]any, name string) bool {
	props, _ := inputSchema["properties"].(map[string]any)
	_, ok := props[name]
	return ok
}

func firstSentence(s string) string {
	if i := strings.IndexAny(s, "\n"); i >= 0 {
		s = s[:i]
	}
	s = oneLine(s)
	if i := strings.Index(s, ". "); i >= 0 {
		s = s[:i+1]
	}
	return s
}

// oneLine joins whitespace runs into single spaces. Completion output separates a value
// from its description with a tab, so descriptions must hold none.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func serverTitle(info *mcp.Implementation) string {
	if info == nil {
		return ""
	}
	title := info.Title
	if title == "" {
		title = info.Name
	}
	if info.Version != "" {
		title += " " + info.Version
	}
	return title
}

// toolFlag describes one flag for the tools command, so programs need not repeat the
// mapping from schema to flags.
type toolFlag struct {
	Flag       string   `json:"flag,omitempty"`
	Property   string   `json:"property"`
	Kind       string   `json:"kind"`
	Repeatable bool     `json:"repeatable,omitempty"`
	Enum       []string `json:"enum,omitempty"`
	Required   bool     `json:"required,omitempty"`
}

type toolEntry struct {
	Command string     `json:"command"`
	Flags   []toolFlag `json:"flags"`
	*mcp.Tool
}

// toolsCommand prints the server's tools as JSON: their schemas and the command and flags
// mcpx made of each.
func toolsCommand(entry *cache.Entry, commands map[string]string, stdout io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "tools [TOOL]",
		Short: "Print the server's tools, their schemas and their flags as JSON.",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 1 {
				return usageError{errors.New("tools takes at most one tool name")}
			}
			return nil
		},
		ValidArgsFunction: func(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
			out := make([]cobra.Completion, 0, len(commands))
			for _, c := range commands {
				out = append(out, c)
			}
			slices.Sort(out)
			return out, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(_ *cobra.Command, args []string) error {
			entries := make([]toolEntry, 0, len(entry.Tools))
			for _, t := range entry.Tools {
				ps, flagNames := toolFlags(t)
				flags := make([]toolFlag, len(ps))
				for i, p := range ps {
					flags[i] = toolFlag{Property: p.Name, Kind: p.Kind.String(), Repeatable: p.Array, Enum: p.Enum, Required: p.Required}
					if f, ok := flagNames[p.Name]; ok {
						flags[i].Flag = "--" + f
					}
				}
				entries = append(entries, toolEntry{Command: commands[t.Name], Flags: flags, Tool: t})
			}
			slices.SortFunc(entries, func(a, b toolEntry) int { return strings.Compare(a.Command, b.Command) })
			if len(args) == 1 {
				for _, e := range entries {
					if e.Command == args[0] || e.Name == args[0] {
						return writeJSON(stdout, e)
					}
				}
				return usageError{fmt.Errorf("unknown tool %q", args[0])}
			}
			return writeJSON(stdout, struct {
				Mcpx     map[string]any      `json:"mcpx"`
				Server   *mcp.Implementation `json:"server,omitempty"`
				Protocol string              `json:"protocolVersion,omitempty"`
				Tools    []toolEntry         `json:"tools"`
			}{map[string]any{"version": clientVersion, "format": 1}, entry.Server, entry.Protocol, entries})
		},
	}
}

// hasTool reports whether a command line's tool name, by command or original name, is in
// the entry.
func hasTool(e *cache.Entry, name string) bool {
	names := make([]string, len(e.Tools))
	for i, t := range e.Tools {
		names[i] = t.Name
	}
	for original, command := range schema.Aliases(names, reserved) {
		if command == name || original == name {
			return true
		}
	}
	return false
}
