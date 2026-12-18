package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// callOptions are the options between the separator and the tool name. They are read here,
// before the command tree exists, because they decide whether the server is started at all.
// The tree defines the same flags, so its help lists them and its parser accepts them.
type callOptions struct {
	input   string
	all     bool
	raw     bool
	refresh bool
	timeout time.Duration
	errors  string
}

// route is what a command line needs from the server.
type route int

const (
	routeHelp       route = iota // help or a usage error: the tool list, cached if possible
	routeCall                    // a tool call: a session and the live tool list
	routeDirect                  // --input and a bare tool name: a session, no tool list
	routeTools                   // the tools command: the live tool list
	routeComplete                // shell completion: the cached tool list, quietly
	routeCompletion              // the completion script: no tool list
)

var valueOptions = map[string]bool{"--input": true, "--timeout": true, "--errors": true}
var boolOptions = map[string]bool{"--all": true, "--raw": true, "--refresh": true}

func classifyArgs(rest []string, getenv func(string) string) (callOptions, route, error) {
	co := callOptions{timeout: time.Minute, errors: "text"}
	if env := getenv("MCPX_TIMEOUT"); env != "" {
		if err := co.set("--timeout", env); err != nil {
			return co, 0, fmt.Errorf("MCPX_TIMEOUT: %w", err)
		}
	}
	if len(rest) > 0 && (rest[0] == "__complete" || rest[0] == "__completeNoDesc") {
		return co, routeComplete, nil
	}

	i := 0
	help := false
	for ; i < len(rest) && strings.HasPrefix(rest[i], "-"); i++ {
		name, val, hasVal := strings.Cut(rest[i], "=")
		switch {
		case name == "-h" || name == "--help":
			help = true
		case boolOptions[name]:
			on := true
			if hasVal {
				var err error
				if on, err = strconv.ParseBool(val); err != nil {
					return co, 0, fmt.Errorf("%s: %q is not true or false", name, val)
				}
			}
			switch name {
			case "--all":
				co.all = on
			case "--raw":
				co.raw = on
			case "--refresh":
				co.refresh = on
			}
		case valueOptions[name]:
			if !hasVal {
				if i+1 >= len(rest) {
					return co, 0, fmt.Errorf("flag needs an argument: %s", name)
				}
				i++
				val = rest[i]
			}
			if err := co.set(name, val); err != nil {
				return co, 0, err
			}
		default:
			// An unknown option before the tool: let the command tree report it.
			return co, routeHelp, nil
		}
	}
	if help || i == len(rest) {
		return co, routeHelp, nil
	}
	tool, after := rest[i], rest[i+1:]
	if co.input != "" && len(after) == 0 {
		return co, routeDirect, nil
	}
	if asksHelp(after) {
		return co, routeHelp, nil
	}
	switch tool {
	case "help":
		return co, routeHelp, nil
	case "completion":
		return co, routeCompletion, nil
	case "tools":
		return co, routeTools, nil
	}
	return co, routeCall, nil
}

// asksHelp reports whether the arguments after the tool name surely ask for help. A -h
// or --help that may be a flag's value, because it follows a flag with no =, isn't sure;
// that command line goes to the server, and the command tree decides.
func asksHelp(after []string) bool {
	for i, a := range after {
		if a == "--" {
			return false
		}
		if a != "-h" && a != "--help" {
			continue
		}
		if i == 0 {
			return true
		}
		prev := after[i-1]
		if !strings.HasPrefix(prev, "-") || strings.Contains(prev, "=") {
			return true
		}
	}
	return false
}

func (co *callOptions) set(name, val string) error {
	switch name {
	case "--input":
		co.input = val
	case "--timeout":
		d, err := time.ParseDuration(val)
		if err != nil {
			return fmt.Errorf("--timeout: %w", err)
		}
		if d <= 0 {
			return fmt.Errorf("--timeout must be positive")
		}
		co.timeout = d
	case "--errors":
		if val != "text" && val != "json" {
			return fmt.Errorf("--errors must be text or json, got %q", val)
		}
		co.errors = val
	}
	return nil
}

// toolName returns the tool name in a command line that classifyArgs routed to routeDirect.
func toolName(rest []string) string {
	for i := 0; i < len(rest); i++ {
		name, _, hasVal := strings.Cut(rest[i], "=")
		switch {
		case valueOptions[name] && !hasVal:
			i++
		case strings.HasPrefix(rest[i], "-"):
		default:
			return rest[i]
		}
	}
	return ""
}
