# mcpx [![tests](https://github.com/bendrucker/mcpx/actions/workflows/test.yaml/badge.svg?branch=main)](https://github.com/bendrucker/mcpx/actions/workflows/test.yaml)

> Call any MCP server's tools from the shell

mcpx reads a server's tool list and turns each tool into a subcommand and each top-level input property into a flag, so nothing about a server is built in. Every result is JSON on stdout.

```sh
mcpx --name things /Applications/Things3.app/Contents/MacOS/thingscli mcp -- get-list-contents --list today
```

The design and the reasons behind it are in [docs/design.md](docs/design.md).

## Installing

```sh
GOPRIVATE=github.com/bendrucker/mcpx go install github.com/bendrucker/mcpx@latest
```

GOPRIVATE makes go fetch the module with git, which it needs while the repo is private.

## Usage

<!-- go run . --help -->
```
usage: mcpx [--name NAME] [--sep TOKEN] SERVER [ARG...] -- [--input JSON] [--all] [--raw] [--timeout DURATION] [--refresh] [--errors text|json] TOOL [FLAG...]
```

Everything before `--` starts the server. A server whose own arguments contain `--` takes another separator with `--sep`.

Bind a server to a name with a wrapper script:

```sh
#!/bin/sh
exec mcpx --name things /Applications/Things3.app/Contents/MacOS/thingscli mcp -- "$@"
```

Then:

```sh
things --help                                    # the server's tools
things get-list-contents --help                  # one tool's flags
things get-list-contents --list today
things --all find-items --types to-do            # every page, one JSON line each
things --input - create-or-update-items < ops.json
things tools                                     # tools, schemas and flags as JSON
```

### Call options

Call options go between the separator and the tool name, so they never collide with a tool's own properties.

| Option | Effect |
| --- | --- |
| `--input JSON` | The tool's whole input as a JSON object, `-` for stdin, or `@FILE`. Flags after the tool override its top-level keys. |
| `--all` | Follow `nextCursor` and print each page as its own line. Only for tools with a `cursor` property. |
| `--raw` | Print the whole `CallToolResult`. |
| `--timeout DURATION` | Give up after this long (default `1m`, or `MCPX_TIMEOUT`). |
| `--refresh` | Read the tool list from the server for help instead of the cache. |
| `--errors json` | Print errors on stderr as one JSON line: `{"kind":"tool\|usage\|transport\|unknown","message":"…","code":…}`. |

### Flags

| Schema | Flag |
| --- | --- |
| string, integer, number | `--limit 10`; integers stay exact and strings are never coerced |
| boolean | `--archived`, `--archived=false` |
| enum | a string flag; values shown in help and completion |
| array of scalars | repeat the flag: `--ids A --ids B` |
| object, `$ref`, array of objects | JSON per flag (repeat it for arrays) |
| string or object | JSON when the value starts with `{` or `[`, otherwise the string |

Tool and flag names are kebab-case, and the original names always work. Scripts should use the original names, because a kebab name falls back to the original when a server adds a colliding name. `--input` with an original tool name and no flags skips reading the tool list. A tool named `tools`, `help` or `completion` gets a `-tool` suffix, and a property named `help` can only be set through `--input`.

## Output

- Success prints the result's `structuredContent`, or its `content` array when it has none, as one compact JSON line.
- A tool error prints the tool's message on stderr; with `--raw` the full result also goes to stdout.
- With `--all`, stdout may hold some complete pages before a failure.

| Exit | Meaning | Safe to retry? |
| --- | --- | --- |
| 0 | Success | |
| 1 | The tool returned `isError` | Yes |
| 2 | Usage error, including the server's invalid-params error | After fixing |
| 3 | The server failed before the call was sent | Yes |
| 4 | The server failed after the call was sent | Unknown |
| 124 | `--timeout` passed | Unknown |
| 130 | Interrupted | Unknown |
| 141 | stdout was closed | Unknown |

## Cache and completion

Help and completion read a cached copy of the server's tool list, so they don't start the server. A real call always reads the live list and refreshes the cache. Entries live in the user cache directory (`~/Library/Caches/mcpx` on macOS) and are deleted after 30 days unused. `MCPX_NO_CACHE=1` turns the cache off.

Completion scripts come from the wrapper and never go stale, because they ask mcpx on every TAB:

```sh
things completion zsh > "${fpath[1]}/_things"
```

bash and fish work the same way.

## License

MIT © [Ben Drucker](https://www.bendrucker.me)
