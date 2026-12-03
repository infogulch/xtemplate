# Contributing

<!-- symlinked /CONTRIBUTING.md → /docs/contributing.md -->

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

Reference the [glossary](/docs/reference/glossary.md) for xtemplate terminology.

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

## Docs style

Do not hard-wrap prose. One paragraph (or list item) per line; headings, tables, and fenced code stay as-is. GitHub reflows the rendered view.

## Development setup

Requires [mise](https://mise.jdx.dev/).

```shell
mise install  # installs tool versions pinned in .config/mise/config.toml (Go, hurl, Nushell, xcaddy)
```

## Test and build with mise

```shell
mise test             # run all 14 lint/test tasks. ~2:30m clean, ~30s typical
mise ci               # full pipeline: test (above) and build dist

# run a specific suite
mise run gotest       # run all Go unit tests ~1s
mise run test-docker  # build and test the Docker image

# view all available tasks:
mise tasks
```

## CI pipeline

Github Actions runner executes `mise ci` with some caching and artifact upload helper actions.
