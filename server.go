package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// version is set at build time by release tooling; it identifies the client to servers.
var version = "dev"

// completionTimeout bounds the server start that a TAB with no cache entry waits for.
const completionTimeout = 2 * time.Second

// system is everything run takes from the process, so tests can replace it.
type system struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	getenv         func(string) string
	cacheDir       string // "" disables the cache
	endpoint       func(server []string) endpoint
}

func defaultSystem() system {
	sys := system{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, getenv: os.Getenv, endpoint: stdio}
	if dir, err := os.UserCacheDir(); err == nil && os.Getenv("MCPX_NO_CACHE") == "" {
		sys.cacheDir = filepath.Join(dir, "mcpx")
	}
	return sys
}

// endpoint is a server to connect to.
type endpoint struct {
	label string // names the server in error messages
	key   string // names its cache entry; "" when it has none
	dial  func(stderr io.Writer) mcp.Transport
}

// stdio runs the server as a child process. Its stderr is passed through so its own
// diagnostics reach the caller, and it runs in its own process group so a Ctrl-C reaches
// only mcpx, which then stops it in order.
func stdio(argv []string) endpoint {
	e := endpoint{label: argv[0]}
	if path, err := exec.LookPath(argv[0]); err == nil {
		if abs, err := filepath.Abs(path); err == nil {
			parts := []string{"stdio", abs}
			// An argument naming a file, like a script, is keyed by its absolute path, so
			// the same command line run from two directories gets two entries.
			for _, arg := range argv[1:] {
				if _, err := os.Stat(arg); err == nil && !filepath.IsAbs(arg) {
					if abs, err := filepath.Abs(arg); err == nil {
						arg = abs
					}
				}
				parts = append(parts, arg)
			}
			e.key = cacheKey(parts)
		}
	}
	e.dial = func(stderr io.Writer) mcp.Transport {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stderr = stderr
		ownProcessGroup(cmd)
		return &mcp.CommandTransport{Command: cmd, TerminateDuration: 500 * time.Millisecond}
	}
	return e
}

func cacheKey(parts []string) string {
	data, _ := json.Marshal(parts)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// app runs one command line against one server.
type app struct {
	opts     options
	co       callOptions
	sys      system
	endpoint endpoint
}

func (a *app) dispatch(ctx context.Context, rt route) error {
	switch rt {
	case routeCompletion:
		return a.execute(ctx, nil, nil)
	case routeComplete:
		entry := a.cached()
		if entry == nil {
			entry, _ = a.fetch(ctx, io.Discard, completionTimeout)
		}
		return a.execute(ctx, entry, nil)
	case routeHelp:
		var entry *cacheEntry
		if !a.co.refresh {
			entry = a.cached()
		}
		// A tool added since the cache was written needs the live list to show its help.
		if name := toolName(a.opts.rest); entry != nil && name != "" && !builtin[name] && !entry.has(name) {
			entry = nil
		}
		if entry == nil {
			var err error
			if entry, err = a.fetch(ctx, a.sys.stderr, 0); err != nil {
				return err
			}
		}
		return a.execute(ctx, entry, nil)
	case routeDirect:
		// A name with a hyphen may be a command name, which only the live tool list can
		// map to the tool's name; any other name is sent as given.
		if name := toolName(a.opts.rest); !strings.Contains(name, "-") {
			return a.direct(ctx, name)
		}
		return a.dispatch(ctx, routeCall)
	default: // routeCall, routeTools
		session, err := a.connect(ctx, a.sys.stderr)
		if err != nil {
			return err
		}
		defer session.Close()
		entry, err := a.list(ctx, session)
		if err != nil {
			return err
		}
		return a.execute(ctx, entry, session)
	}
}

// execute builds the command tree from entry and runs the command line through it. A nil
// session means no tool can be called.
func (a *app) execute(ctx context.Context, entry *cacheEntry, session *mcp.ClientSession) error {
	root := newRoot(a.opts.name, entry, session, &a.co, a.sys)
	root.SetArgs(a.opts.rest)
	root.SetIn(a.sys.stdin)
	root.SetOut(a.sys.stdout)
	root.SetErr(a.sys.stderr)
	return root.ExecuteContext(ctx)
}

func (a *app) connect(ctx context.Context, stderr io.Writer) (*mcp.ClientSession, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "mcpx", Version: version}, nil)
	session, err := client.Connect(ctx, a.endpoint.dial(stderr), nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", a.endpoint.label, err)
	}
	return session, nil
}

// list reads the whole tool list and saves it to the cache.
func (a *app) list(ctx context.Context, session *mcp.ClientSession) (*cacheEntry, error) {
	entry := &cacheEntry{Format: cacheFormat, Mcpx: version, Fetched: time.Now().UTC()}
	if init := session.InitializeResult(); init != nil {
		entry.Server, entry.Protocol = init.ServerInfo, init.ProtocolVersion
	}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("%s: tools/list: %w", a.endpoint.label, err)
		}
		entry.Tools = append(entry.Tools, tool)
	}
	if a.sys.cacheDir != "" && a.endpoint.key != "" {
		// The cache only speeds up help and completion, so failing to write it is no error.
		_ = writeCache(a.sys.cacheDir, a.endpoint.key, entry)
	}
	return entry, nil
}

// fetch starts the server only to read its tool list. A limit above zero shortens the
// command's own timeout.
func (a *app) fetch(ctx context.Context, stderr io.Writer, limit time.Duration) (*cacheEntry, error) {
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	session, err := a.connect(ctx, stderr)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	return a.list(ctx, session)
}

// direct calls a tool with --input alone, so it needs no tool list.
func (a *app) direct(ctx context.Context, name string) error {
	session, err := a.connect(ctx, a.sys.stderr)
	if err != nil {
		return err
	}
	defer session.Close()
	input, err := readInput(a.co.input, a.sys.stdin, a.sys.stderr)
	if err != nil {
		return usageError{err}
	}
	return call(ctx, session, name, input, a.co, a.sys.stdout)
}

func (a *app) cached() *cacheEntry {
	if a.sys.cacheDir == "" || a.endpoint.key == "" {
		return nil
	}
	return readCache(a.sys.cacheDir, a.endpoint.key)
}
