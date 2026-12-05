# Contributing

<!-- symlinked /CONTRIBUTING.md → /docs/contributing.md -->

Guide for human contributors and coding agents working on `xtemplate`.

## Start here

- Read the [glossary](/docs/reference/glossary.md) (symlinked at [`CONTEXT.md`](/CONTEXT.md)) for canonical domain terms. Use `Plugin` for the capability-based instance extension (`DotProvider` specifically for the dot-field capability) and `Controller` for the server-scoped reload driver.
- Check [`docs/adr/`](/docs/adr/) before changing core architecture (init registries, reload swap semantics, Caddyfile dispatch, server controllers).

## Repository structure

| Package | Description |
|---|---|
| `github.com/infogulch/xtemplate` | Core library: Server, Instance, controllers, plugins |
| `./app/` | `app.Main`; configures and starts xtemplate from CLI args and JSON config |
| `./cmd/xtemplate/` | Standalone binary; blank-imports plugins + controllers; calls `app.Main` |
| `./controllers/*/` | Optional template controllers (watchfs, git) |
| `./caddy/` | Caddy module; xtemplate as HTTP middleware |
| `./plugins/*/` | Core plugin packages (self-register plugin types) |
| `./internal/analyze/` | Offline template AST validator, symbol/scope analyzer, and diagnostics engine |
| `./internal/lsp/` | Built-in Language Server Protocol server (`xtemplate lsp`) |
| `./internal/docgen/` | Code generator for `docs_gen.go` (`go generate ./...`) |
| `./test/` | Main integration test suite |
| `./examples/*/` | Running example apps and integration tests |

## Suggested reading paths

### Application startup

- [`cmd/xtemplate/main.go`](/cmd/xtemplate/main.go) - Package main; blank-imports plugins/controllers; calls `app.Main`
- [`app/app.go`](/app/app.go) - Parses cli & json configs and runs `Server.Serve`
- [`config.go`](/config.go) - xtemplate's configuration struct
- [`server.go`](/server.go) - Builds and manages instances
- [`instance.go`](/instance.go) - Immutable instance that responds to HTTP requests
- [`build.go`](/build.go) - Builds an instance from config

### HTTP request handling

- [`server.go:Server.ServeHTTP`](/server.go) - Server HTTP handler, dispatches to the current instance handler
- [`instance.go:Instance.ServeHTTP`](/instance.go) - Instance request handler
- [`handlers.go`](/handlers.go) - Individual handlers for buffered template rendering, static files & content negotiation, and flushing template handlers.

### Builtin dot providers (dot context)

- [`dot.go`](/dot.go) - `Plugin` and capability interfaces (`DotProvider`, `Middleware`, `MetaHandler`, `Initializer`, `Finalizer`, `Closer`, `Documenter`)
- [`dot_instance.go`](/dot_instance.go) - `.X` (instance)
- [`dot_req.go`](/dot_req.go) - `.Req`
- [`dot_vars.go`](/dot_vars.go) - `.Vars` (request scratch map)
- [`dot_resp.go`](/dot_resp.go) - `.Resp` (buffered handlers)
- [`dot_flush.go`](/dot_flush.go) - `.Flush` (flushing handlers)

### Plugin authoring

- [`dot.go`](/dot.go) - plugin and capability interfaces (see Builtin dot providers above)
- [`plugins.go`](/plugins.go) - Plugin type registry (`RegisterPlugin`, `resolvePlugins`)
- [`plugins/dotsql/sql.go`](/plugins/dotsql/sql.go) - Core SQL plugin package
- [`examples/dotprovider/`](/examples/dotprovider/) - Custom dot provider plugin example

## Key invariants and gotchas

- **Server vs. Instance lifecycle:** `Controller` is server-scoped (attached once per `Server`, lives across reloads). `Plugin` is instance-scoped (materialized fresh per `Instance` / `Reload` from a `PluginFactory` so overlapping generations share no mutable state).
- **Cross-platform template paths:** Virtual template root paths must use `path.*` and `fs.WalkDir(afero.NewIOFS(...), ".", ...)` — never `filepath.*` or `afero.Walk` — because `embed.FS` / `afero.FromIOFS` rejects Windows backslashes.
- **Copy-safe exported config structs:** Do not embed `sync.Once` or `sync.Mutex` by value on exported config structs (`go vet` `copylocks`). Prefer `closeOnce func() error` initialized with `sync.OnceValue(...)`.
- **Keep tooling out of root public API:** Offline static analysis and LSP internals belong under `internal/analyze` and `internal/lsp`, not exported from root `xtemplate`.

## Docs style

Do not hard-wrap prose. One paragraph (or list item) per line; headings, tables, and fenced code stay as-is. GitHub reflows the rendered view. Keep [`docs/reference/glossary.md`](/docs/reference/glossary.md) and [`docs/adr/`](/docs/adr/) in sync when changing domain terms or architectural decisions.

## Development setup

Requires [mise](https://mise.jdx.dev/).

```shell
mise install  # installs tool versions pinned in .config/mise/config.toml (Go, hurl, Nushell, xcaddy)
```

## Test and build with mise

Prefer running the full `mise ci` pipeline before finishing changes. For fast inner-loop iteration while developing, run targeted tasks (`mise run gotest`, `mise run lint-go`, `mise run test-cli`, `mise run test-examples`, or `go test -race ./...`), then finish with `mise ci`.

```shell
mise test             # run all 14 lint/test tasks. ~2:30m clean, ~30s typical
mise ci               # full pipeline: test (above) and build dist

# run a specific suite
mise run gotest       # run all Go unit tests ~1s
mise run test-docker  # build and test the Docker image

# view all available tasks:
mise tasks
```

Whenever you change exported methods or doc comments on built-in dot types (`DotX`, `DotReq`, `DotVars`, `DotResp`, `DotFlush`), `xtemplateFuncs`, or core plugins under `plugins/dot*`, regenerate `docs_gen.go`:

```shell
go generate ./...
```

## CI pipeline

Github Actions runner executes `mise ci` with some caching and artifact upload helper actions.

## Git and PR workflow

- **Semi-linear history via merge commits:** Pull requests are merged into `master` with merge commits (`Create a merge commit`), not squashed — every commit on a PR branch remains visible in history.
- **Clean, atomic commits:** Organize work into small, self-contained commits that each build and pass checks. Squash fixups into their parent commit (and rebase onto `master` when needed) before merging rather than leaving noisy follow-up fix commits.
- **Commit signing:** Sign commits locally (`git commit -S` / `git rebase -S`).
