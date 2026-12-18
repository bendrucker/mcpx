// Command mcpx calls the tools of an MCP server from the shell. It turns each tool the
// server lists into a subcommand and each top-level input property into a flag, so nothing
// about a server is built in.
//
//	mcpx [--name NAME] [--sep TOKEN] SERVER [ARG...] -- [CALL OPTION...] TOOL [FLAG...]
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// Exit codes. Codes 3 and 4 tell a caller whether a write may have happened.
const (
	exitOK          = 0
	exitTool        = 1   // the tool ran and reported an error
	exitUsage       = 2   // the command line is wrong
	exitNotSent     = 3   // the server failed before the tool call was sent
	exitUnknown     = 4   // the server failed after the tool call was sent
	exitTimeout     = 124 // --timeout passed; the outcome is unknown
	exitInterrupted = 130 // SIGINT or SIGTERM; the outcome is unknown
	exitPipe        = 141 // stdout was closed
)

const usageLine = "usage: mcpx [--name NAME] [--sep TOKEN] SERVER [ARG...] -- [--input JSON] [--all] [--raw] [--timeout DURATION] [--refresh] [--errors text|json] TOOL [FLAG...]"

var (
	errTimeout     = errors.New("timed out")
	errInterrupted = errors.New("interrupted")
)

// usageError is a wrong command line, caught before anything is sent.
type usageError struct{ error }

// toolError is a tool result with isError set; its text is the tool's own message.
type toolError struct{ error }

// sentError is a failure after a tools/call request went out, so the tool may have run.
type sentError struct{ error }

// closedError is a write to a stdout that was closed, as by head.
type closedError struct{ error }

func (e usageError) Unwrap() error  { return e.error }
func (e toolError) Unwrap() error   { return e.error }
func (e sentError) Unwrap() error   { return e.error }
func (e closedError) Unwrap() error { return e.error }

// stdout marks write errors from a closed stdout, so they can be told apart from a broken
// pipe to the server.
type stdout struct{ w io.Writer }

func (s stdout) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if errors.Is(err, syscall.EPIPE) {
		err = closedError{err}
	}
	return n, err
}

func main() {
	ctx, cancel := context.WithCancelCause(context.Background())
	signals := make(chan os.Signal, 1)
	// Receiving SIGPIPE turns a write to a closed stdout into an EPIPE error instead of
	// killing mcpx before it can stop the server. The signal itself is dropped, since it
	// also comes for a broken pipe to the server.
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGPIPE)
	go func() {
		for s := range signals {
			if s != syscall.SIGPIPE {
				cancel(errInterrupted)
			}
		}
	}()
	os.Exit(run(ctx, os.Args[1:], defaultSystem()))
}

// options come before the separator that ends the server command.
type options struct {
	name   string
	sep    string
	server []string
	rest   []string // everything after the separator
}

func parseOptions(args []string) (options, error) {
	opts := options{name: "mcpx", sep: "--"}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") && args[0] != opts.sep {
		flag, val, hasVal := strings.Cut(args[0], "=")
		if flag != "--name" && flag != "--sep" {
			return opts, fmt.Errorf("unknown option %s before the server command", flag)
		}
		if !hasVal {
			if len(args) < 2 {
				return opts, fmt.Errorf("%s needs a value", flag)
			}
			val, args = args[1], args[1:]
		}
		args = args[1:]
		if val == "" {
			return opts, fmt.Errorf("%s needs a value", flag)
		}
		if flag == "--name" {
			opts.name = val
		} else {
			opts.sep = val
		}
	}
	sep := -1
	for i, a := range args {
		if a == opts.sep {
			sep = i
			break
		}
	}
	if sep < 0 {
		return opts, fmt.Errorf("missing %s after the server command", opts.sep)
	}
	if sep == 0 {
		return opts, errors.New("missing the server command")
	}
	opts.server, opts.rest = args[:sep], args[sep+1:]
	return opts, nil
}

// run is the whole program.
func run(ctx context.Context, args []string, sys system) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(sys.stdout, usageLine)
		return exitOK
	}
	opts, err := parseOptions(args)
	if err != nil {
		fmt.Fprintf(sys.stderr, "mcpx: %v\n%s\n", err, usageLine)
		return exitUsage
	}
	co, rt, err := classifyArgs(opts.rest, sys.getenv)
	if err != nil {
		return report(ctx, sys.stderr, opts.name, co.errors, usageError{err})
	}
	ctx, cancel := context.WithTimeoutCause(ctx, co.timeout, errTimeout)
	defer cancel()
	sys.stdout = stdout{sys.stdout}
	a := &app{opts: opts, co: co, sys: sys, endpoint: sys.endpoint(opts.server)}
	return report(ctx, sys.stderr, opts.name, co.errors, a.dispatch(ctx, rt))
}

// report prints err to stderr and returns its exit code.
func report(ctx context.Context, stderr io.Writer, name, format string, err error) int {
	if err == nil {
		return exitOK
	}
	code, kind := classifyError(ctx, err)
	if code == exitPipe {
		return code
	}
	msg := err.Error()
	if format == "json" {
		line := struct {
			Kind    string `json:"kind"`
			Message string `json:"message"`
			Code    *int64 `json:"code,omitempty"`
		}{Kind: kind, Message: msg}
		if wire, ok := errors.AsType[*jsonrpc.Error](err); ok {
			line.Code = &wire.Code
		}
		data, _ := json.Marshal(line)
		fmt.Fprintf(stderr, "%s\n", data)
		return code
	}
	if kind == "tool" {
		if msg != "" {
			fmt.Fprintln(stderr, msg)
		}
		return code
	}
	if ctx.Err() != nil && code != exitNotSent && code != exitUnknown {
		msg = fmt.Sprintf("%s (%v)", msg, context.Cause(ctx))
	}
	fmt.Fprintf(stderr, "%s: %s\n", name, msg)
	return code
}

// classifyError maps an error to its exit code and its kind for --errors json.
func classifyError(ctx context.Context, err error) (int, string) {
	if _, ok := errors.AsType[closedError](err); ok {
		return exitPipe, "unknown"
	}
	if ctx.Err() != nil {
		switch context.Cause(ctx) {
		case errInterrupted:
			return exitInterrupted, "unknown"
		case errTimeout:
			return exitTimeout, "unknown"
		}
	}
	if _, ok := errors.AsType[toolError](err); ok {
		return exitTool, "tool"
	}
	if _, ok := errors.AsType[usageError](err); ok {
		return exitUsage, "usage"
	}
	if _, ok := errors.AsType[sentError](err); ok {
		return exitUnknown, "unknown"
	}
	return exitNotSent, "transport"
}
