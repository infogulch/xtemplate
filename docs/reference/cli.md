# CLI reference

Flag inventory for the standalone binary, and how the `app` package loads config.

Related:

- When to use each controller type and how to install or run: [Deployment modes](deployment-modes.md).
- Field meanings, plugins, and JSON/Caddyfile/library shapes: [Configuration](configuration.md).
- Custom binaries: [Custom build](../how-to/custom-build.md).

## Binary

One entrypoint: [`cmd/xtemplate`](../../cmd/xtemplate). It blank-imports core plugins and optional controllers (`watchfs`, `git`), then sets [`DefaultControllerType`](https://pkg.go.dev/github.com/infogulch/xtemplate#DefaultControllerType) to **`watchfs`**, so the release CLI defaults to live reload. Override with `--controller-type` or JSON `"controller": {"type":…}`.

```shell
go install github.com/infogulch/xtemplate/cmd/xtemplate@latest
# or
go build -o xtemplate ./cmd/xtemplate
```

## Config loading

[`app.LoadConfig`](../../app/app.go) runs a fixed pipeline: argv bootstrap (pass 0: `--controller-type`, `-f`/`--config-file`, `-c`/`--config`) → merge JSON → materialize controller (CLI `--controller-type` > JSON `controller.type` > [`DefaultControllerType`](https://pkg.go.dev/github.com/infogulch/xtemplate#DefaultControllerType)) → parse CLI flags into app + controller dest (go-arg handles `--help` / `--version`) → finalize logger. After load, `Controller` is set and `ControllerRaw` is cleared. Pass 0 is hand-scanned because go-arg needs the concrete controller type before full parse (type-specific flags).

Effective type when omitted from CLI and JSON: [`xtemplate.DefaultControllerType`](https://pkg.go.dev/github.com/infogulch/xtemplate#DefaultControllerType) (core `"os"`; release CLI sets `"watchfs"`).

Precedence (later wins): defaults → `-f` files → `-c` fragments → CLI flags. Relative paths inside config files (such as `controller.path`, SQLite `connstr`, and `fs.path`) resolve relative to the **process working directory**, not the config file's parent directory (when running `xtemplate check -f /other/dir/config.json`, `cd` into that directory or pass explicit paths).

When both JSON `"controller"."type"` and `--controller-type` are set, **CLI wins**. If the types differ, JSON `ControllerRaw` is discarded and flags bind to a zero controller of the CLI type (path and other fields from JSON are not carried over).

## Flags

### App-level

| Flag | Default | Meaning |
|---|---|---|
| `-l`, `--listen` | `0.0.0.0:8080` | Listen address (Docker often `:80` via ldflag) |
| `--log-level` | `-2` | Numeric `slog` level (lower is more verbose; see [Log levels](#log-levels)) |
| `-c`, `--config` | | Inline JSON (repeatable); later wins |
| `-f`, `--config-file` | | JSON config file (repeatable); later wins |
| `--controller-type` | `DefaultControllerType` | Active controller type; CLI wins over JSON `controller.type` when both set |
| `-h`, `--help` | | Help (lists registered controller types and the effective default) |
| `--version` | | Version string |

### Log levels

`--log-level` (or JSON `"log_level"`) sets the minimum numeric [`slog.Level`](https://pkg.go.dev/log/slog#Level) written to stdout:

| Value | `slog` level | What is logged |
|---|---|---|
| `-4` | `Debug` | Everything: incoming request headers, SQL queries and durations, template/static internals |
| `-2` *(default)* | `Debug+2` | Per-request `"request served"` access log (status, duration, bytes, pattern) plus lifecycle logs |
| `0` | `Info` | Instance load, reload, and shutdown lifecycle only (quiet during normal requests) |
| `4` | `Warn` | Warnings (deprecated Sprout aliases, template execution errors) and errors |
| `8` | `Error` | Errors only |

### Core / shared template options

| Flag | Applies when | Default | Meaning |
|---|---|---|---|
| `-t`, `--template-dir` | `os`, `watchfs`, `git` (subdir) | `templates` | Path on that controller |
| `--template-ext` | always | `.html` | Extension for path-template files |
| `-m`, `--minify` | always | `false` | Minify HTML templates at load (`--minify` to enable) |
| `--precompress` | always | none | Pre-compress static files (`gzip`, `zstd`, `br`; repeatable) |
| `--ldelim` / `--rdelim` | always | `{{` / `}}` | Template delimiters |

### Controller-specific (only for the effective type)

| Flag | Type | Default | Meaning |
|---|---|---|---|
| `--watch` | `watchfs` | none | Extra watch dirs (repeatable); templates `Path` always watched |
| `--debounce` | `watchfs` | `200ms` | FS event debounce |
| `--git-repo` | `git` | required | Repository URL or path |
| `--git-ref` | `git` | (remote default) | Branch / tag / ref |
| `--git-interval` | `git` | `15s` | Poll interval |

## Validation (`xtemplate check`)

`xtemplate check` validates templates, routes, and plugin references offline (without starting a server, calling plugin `Initializer`s, or executing `INIT` templates) and exits non-zero on error. Non-fatal warnings (such as deprecated Sprout aliases) are printed to stderr without failing the exit code. It forces `minify=false` so diagnostics report exact file and line numbers.

Accepts all standard config flags (`-f`, `-c`, `-t`, `--template-ext`, `--ldelim`, `--rdelim`) plus an optional leading template directory path:

```shell
# Validate templates in ./templates
./xtemplate check

# Validate a specific directory
./xtemplate check ./public

# Validate templates against plugins declared in config.json (CI / editor hook)
./xtemplate check -f config.json
```

## Language server (`xtemplate lsp`)

`xtemplate lsp` starts a Language Server Protocol (LSP) server over stdin/stdout for editor diagnostics, plugin-aware completions, hover documentation, go-to-definition, references, and document symbols. Like `check`, it runs offline (never opens databases, runs `INIT` templates, or binds a port) and reflects the exact plugins and `FuncMap`s linked into the binary.

Accepts the same config flags as `check` plus an optional leading template directory path. When invoked with no arguments, it auto-discovers `config.json`, `xtemplate.json`, or `templates/` in the editor's workspace root:

```shell
# Auto-discover config.json / xtemplate.json / templates in the editor workspace
./xtemplate lsp

# Explicit config file
./xtemplate lsp -f config.json
```

Editor setup snippets: [How to set up your development environment](../how-to/dev-environment.md#built-in-lsp-xtemplate-lsp).

## Examples

```shell
# Listen on port 80 (release CLI default is watchfs — live reload)
./xtemplate --listen :80

# Templates from a custom directory
./xtemplate --template-dir public

# No auto-reload
./xtemplate --controller-type os

# watchfs explicitly; also watch ./data
./xtemplate --controller-type watchfs --watch data

# git controller
./xtemplate --controller-type git --git-repo https://example.com/site.git --git-ref main

# Config file
./xtemplate -f config.json
```
