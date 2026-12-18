// Command mcpx calls the tools of an MCP server from the shell. Each tool the server
// lists becomes a subcommand, and each top-level input property a flag.
//
//	mcpx [--name NAME] [--sep TOKEN] SERVER [ARG...] -- [CALL OPTION...] TOOL [FLAG...]
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/bendrucker/mcpx/cmd"
)

// version is set at release.
var version = "dev"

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
				cancel(cmd.ErrInterrupted)
			}
		}
	}()
	os.Exit(cmd.Run(ctx, os.Args[1:], version))
}
