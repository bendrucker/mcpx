# mcpx design

mcpx is a Go CLI that turns any MCP server’s tools into shell commands at runtime and prints JSON. Things 3.26’s `thingscli mcp` is the first server, reached through a `things` wrapper. No existing tool covers this well enough to adopt. The questions at the end are left open for later versions.

## Goals and non-goals

One machine-readable interface for TUIs, Rex plugins and scripts, built from whatever an MCP server reports about itself.

Goals:

- **Generic:** every subcommand and flag comes from `tools/list` at runtime. The code knows nothing about Things or any other server’s schema.
- **Stable contract:** JSON on stdout, errors on stderr, exit codes that separate tool errors, usage errors and transport failures.
- **Fast where people wait:** `--help` and TAB completion work from a cache without starting the server.
- **stdio first, streamable HTTP next:** local servers like Things come first; remote servers follow without changing the command shape.

Non-goals for v1:

- A chat or agent REPL.
- Client-side JSON Schema validation. Things already returns a clear `isError` message for bad input.
- MCP resources and prompts. Things exposes neither.
- A long-running daemon that keeps server sessions open between commands.

## Build vs adopt

No existing tool combines a native binary, a subcommand per tool, and schema-driven flags and completions, so mcpx is worth building. The table covers the closest candidates as of Dec 18 2026, from their source and READMEs; none was run.

| Tool | Language | Command shape | Main gap |
| --- | --- | --- | --- |
| [knowsuchagency/mcp2cli](https://github.com/knowsuchagency/mcp2cli) | Python | Subcommand per tool, kebab flags, `--stdin` JSON merge, HTTP with OAuth, 1h tools cache | Python runtime; no completions; array flags don’t repeat; every error exits 1 |
| [galachad/mcp2cli](https://github.com/galachad/mcp2cli) | Rust | `call <tool> --arg k=v`, static binary, list cache | One `call` verb, so no per-tool help or flag completion; no `$ref` handling |
| [openclaw/mcporter](https://github.com/openclaw/mcporter) | TypeScript | `call server.tool --key value`; per-server CLIs by code generation | Needs Node; exit codes 0 and 1 only |
| [simonfxr/mcp-to-command](https://github.com/simonfxr/mcp-to-command) | Go | `srv -- tool --flag`, repeatable arrays | Text output, no structured content, no cache, every error exits 1 |
| [mcpcurl](https://github.com/github/github-mcp-server) | Go | Subcommand per tool | Scalar flags only, stdio only; an internal dev tool |
| [f/mcptools](https://github.com/f/mcptools), [avelino/mcp](https://github.com/avelino/mcp) | Go, Rust | One JSON argument per call | No per-property flags |

The closest fit is knowsuchagency/mcp2cli. Adopting it and contributing repeatable arrays, exit codes and completions would work for scripting, but its Python startup is the cost a TUI or completion can’t absorb.

Ideas borrowed: exit codes 124 for timeout and 130 for interrupt (galachad), a cache keyed on the server’s argv or URL (both mcp2cli tools), and keeping strings literal whenever the schema says string (mcporter).

## Invocation

A server is named on the command line and bound to a short name by a one-line wrapper; there is no config file.

```
mcpx [--name N] [--sep TOKEN] <server argv | URL> -- [call options] <tool> [tool flags]
```

- **Server:** an argv for stdio, or a URL for streamable HTTP: `https://`, or `http://` on a loopback address only.
- **Separator:** the first `--` ends the server argv. A server whose own argv contains `--` (common with `npx` and `uvx`) picks another token with `--sep`.
- **Call options** sit between the separator and the tool name: `--input`, `--all`, `--raw`, `--timeout` (or `MCPX_TIMEOUT`), `--refresh` and `--errors json`. There they can’t collide with a tool property, and a wrapper user can still set them per call.
- **`--name`** sets the program name in help and completion scripts.

The Things binding lives in dotfiles as `bin/things`:

```sh
exec mcpx --name things /Applications/Things3.app/Contents/MacOS/thingscli mcp -- "$@"
```

Everyday forms are `things get-list-contents --list today`, `things --timeout 5s --all find-items --types to-do`, and `things tools`.

## Mapping tools and schemas to commands

JSON input is the full contract and flags are sugar for top-level properties; anything a flag can't express goes through `--input`.

| Schema shape | Flag form | Example |
| --- | --- | --- |
| string, integer, number | Typed flag. Integers stay exact; strings are never coerced | `--limit 10`, `--title 042` |
| boolean | Bare flag or `=false` | `--archived`, `--archived=false` |
| enum, const, anyOf of string enums | String flag; values listed in help and completion, not checked locally | `--list today` |
| array of scalars or enums | Repeatable flag, no comma splitting | `--ids A --ids B` |
| object, `$ref`, if/then/else | One JSON value | `--parent '{"type":"project","id":"X"}'` |
| array of objects | Repeatable flag, one JSON object each | `--items '{…}' --items '{…}'` |
| string or object (anyOf) | A value starting with `{` or `[` is JSON, anything else the string | `--list today` or `--list '{"type":"area","id":"X"}'` |
| whole input | `--input JSON`, `--input -` for stdin, `--input @file` | `--input - create-or-update-items` |

Rules:

- **Names:** tools and properties become kebab-case (`GetListContents` → `get-list-contents`, `dryRun` → `--dry-run`), and the original name always works too. A kebab name that collides with another one, with the commands `tools`, `help` or `completion`, or with the flags `--help` and `-h`, falls back to the original name.
- **Stable names for code:** kebab names are for people, since a server update that adds a colliding name can change one. Scripts and plugins use the original names, or `--input` with the original tool name.
- **Merge:** flags overlay the top-level keys of `--input`. A flag wins over the same key in JSON.
- **Required properties** are marked in help but not enforced; the server reports what is missing.
- **String-or-object flags** read a value starting with `{` or `[` as JSON. A literal string that starts that way goes through `--input`.
- **Not in v1:** positional arguments, dotted flags for nested objects (`--parent.id`), and local schema validation.

Things' `CreateOrUpdateItems` (25 `$defs`, if/then/else operations) is realistically called with `--input`, and that is fine: the flag tree exists for the common read calls.

## Output, errors and exit codes

Each result is one compact JSON value per line on stdout. Errors go to stderr as text, or as one JSON line with `--errors json`, and the exit code says whether a write may have happened.

- **Success:** the result's `structuredContent` whenever it has one, otherwise its `content` array. This never depends on a cached schema. A content array can hold an image in base64 (Things' `ScreenshotWindow`), so a line can run to several MB.
- **`--raw`:** the whole `CallToolResult`.
- **Tool error (`isError`):** its text goes to stderr. With `--raw`, the full result also goes to stdout.
- **`--errors json`:** stderr gets `{"kind":"tool|usage|transport|unknown","message":"…","code":-32602}`. Consumers branch on the exit code or `kind`, never on message text, which a server may localize.
- **`--all`** can print some pages and then fail. stdout then holds only whole lines.
- **Introspection:** `tools` prints `{"mcpx":{"version":"…","format":1},"server":{…},"tools":[…]}`. Each tool carries its schemas and the flag mapping mcpx computed (flag name, kind, repeatable, enum), so a plugin never reimplements it.

| Exit | Meaning | Safe to retry? |
| --- | --- | --- |
| 0 | Success | n/a |
| 1 | The tool returned `isError` | Yes |
| 2 | Usage: unknown tool or flag, a bad value, or the server's invalid-params error (-32602) | Yes, after fixing |
| 3 | Transport failure before the request was sent: the server wouldn't start or the handshake failed | Yes |
| 4 | Transport failure after the request was sent | Unknown, a write may have happened |
| 124 | Ran past `--timeout` (default 1 minute) | Unknown |
| 130 | Interrupted by a signal | Unknown |

Shutdown is orderly: the server runs in its own process group so Ctrl-C reaches only mcpx, which cancels the call, closes the server's stdin, and stops it after 500 ms. A closed stdout (`| head -1`) is handled the same way. Server stderr passes through, except during completion. `--input -` on a terminal prints a hint instead of waiting silently.

## Tools cache

The cache serves help and completion; a real call always reads the live tool list, so a stale cache can never change what a call sends or prints.

| Command | Starts the server? | How it uses the cache |
| --- | --- | --- |
| `--help`, TAB | Only when there is no entry at all | Serves the entry even if stale, rather than make a person wait |
| Tool call | Yes | Reads `tools/list` live in the same session (one local round trip inside the \~45 ms spawn) and rewrites the entry if it changed |
| `--input` with the original tool name | Yes | Skips `tools/list` entirely: sending JSON needs no schema |
| `tools` | Yes | Live, and rewrites the entry |
| `completion zsh` | No | Not at all: the script holds no tool names |

- **Where:** one JSON file per server under the user cache directory (`~/Library/Caches/mcpx` on macOS), written with `os.CreateTemp` in the same directory and renamed, so parallel runs never read half a file.
- **Key:** for stdio, a hash of the resolved absolute executable path (`exec.LookPath`) and its arguments. For HTTP, the URL plus a hash of the header values, since two tokens can see different tools.
- **Contents:** cache format version, mcpx version, the tool list, `serverInfo`, protocol version and fetch time.
- **Freshness:** every real call refreshes the entry, so normal use keeps it current with no TTL or version check. `--refresh` forces a fetch and `MCPX_NO_CACHE=1` skips the cache.
- **Pruning:** entries unused for 30 days are deleted, which cleans up after edited wrappers.

## Completions

Each wrapper installs a static completion script once, and every TAB calls back into mcpx, which answers from the cache without starting the server.

- **Install:** dotfiles generates `things completion zsh` into `fpath`; bash and fish work the same way through cobra. Generating the script never connects to the server.
- **On TAB:** the script runs the hidden `things __complete …` command, which answers from the cache, stale or not. Only with no entry at all does it connect, with a 2 second limit, completing nothing if that fails. Server stderr is discarded so nothing prints into the prompt.
- **Cost:** the wrapper’s `sh`, a Go start and one JSON read, an estimated 10 to 15 ms (to be measured on the Studio).
- **What completes:** subcommands with the first sentence of each description, flags with theirs, and enum values for any flag whose schema lists them. Tabs and newlines are stripped from descriptions, since cobra uses a tab as its separator.
- **Bare `mcpx`** completes only its own options; tool completion needs a wrapper.

Values from live data, like project and area names for `--list`, aren’t in any schema. A later version could let a wrapper name a tool call that lists a flag’s values, which keeps the server knowledge in the wrapper rather than in mcpx.

## Transports and auth

stdio ships first. Streamable HTTP follows with static headers; OAuth and any long-running helper wait for a server that needs them and for measured latency.

- **stdio (v1):** the official Go SDK’s `CommandTransport`, one session per command. The server starts with plain `exec.Command`, since `CommandContext` would SIGKILL it mid-write on timeout, and the SDK’s terminate delay drops from 5 seconds to 500 ms.
- **Things, measured Dec 18 on the Studio:** 8 concurrent `thingscli mcp` sessions each returned the Today list correctly, with Things.app running. Not yet measured: what happens with Things.app quit, including whether `thingscli` launches it.
- **Streamable HTTP (v1.1):** the SDK’s `StreamableClientTransport`, one session per command. That costs TLS, `initialize`, the call and a session DELETE, an estimated 200 to 500 ms that needs measuring before any TUI depends on it.
- **Headers:** `--header 'Name: value'`, plus `--header-env Name=VAR` and `--header @file` to keep secrets out of `ps`.
- **OAuth:** deferred. The SDK has an authorization-code client (`auth.AuthorizationCodeHandler`), so it can be added when a server needs it.
- **SSE (the 2024 transport):** not planned.

## Pagination

`--all` follows `nextCursor` until it runs out and prints each page as its own line (NDJSON), so a consumer can stream pages without waiting for the last.

- It applies to any tool whose input has a `cursor` property and whose `structuredContent` returns `nextCursor`; on any other tool it’s a usage error. In Things that’s `FindItems`, `GetListContents` and `GetWindowContents`.
- Pages are fetched one after another, so edits made in between can skip or repeat items.
- A cursor seen twice stops the loop with exit 4, so a buggy server can’t spin forever.
- Without `--all`, `--cursor` is an ordinary flag and the caller pages by hand.

## Testing

Unit tests run against an in-process fake server; a fixture of Things’ real tool list guards the mapping; behavior with the real server is checked by hand on the Studio.

- **Fake server:** the SDK’s in-memory transport with tools whose schemas copy Things’ hard cases: string-or-object `list`, `$ref` with if/then/else, arrays of objects, a property named `type`, a paginated tool, an `isError` tool, and a tool without an output schema. Tests cover every row of the mapping table, every exit code, `--input` merging, `--all`, `tools`, help and completion output.
- **Process tests:** a small stdio server binary built in the tests checks timeout, Ctrl-C, a closed stdout and a server that dies mid-call, each against its exit code.
- **Fixture:** Things’ `tools/list` saved from the Studio into `testdata/`, with a golden test of the flags each tool gets. A Things update that changes the mapping shows up as a diff.
- **On the Studio:** reads freely; writes only to create and then delete one clearly labelled test to-do. Also measured: cached `--help` and TAB times, and behavior with Things.app quit.

## Open questions

These are left for later versions, with the direction agreed so far.

1. **Interactive TUIs.** Proposed: Rex plugins and scripts shell out to `things` for one-off calls and periodic refreshes. When a TUI needs a call per keystroke, add a `stream` mode: one session, JSON requests on stdin and results on stdout, one per line. The alternative is the in-process TypeScript client from dotfiles#1210 for interactive views.
2. **HTTP calls and the cache.** Proposed: decide once HTTP latency is measured whether a call may trust a recent cache entry and skip `tools/list`.
3. **Completing live values** like project names. Proposed: later, through a wrapper option that names a tool call.
