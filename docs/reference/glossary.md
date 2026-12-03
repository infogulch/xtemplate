# Glossary

<!-- symlinked /CONTEXT.md → /docs/reference/glossary.md -->

Domain terms for xtemplate. Behavior and APIs live in the rest of the [docs](/docs/README.md) and [Design](/docs/explanation/design.md).

## Lifecycle

**Server**: Long-lived request handler that owns an optional immutable sticky template root, the current instance (or nil), and serializes reload. When no instance is loaded yet (or after stop), `ServeHTTP` returns HTTP 503.

**Instance**: Immutable snapshot of a loaded template root (exposed as `.X`). Built at startup or on reload; never mutated in place. Controllers never attach to Instance—only a resolved template FS.

**Reload**: Build a new instance from the sticky base plus per-call options and swap it in atomically. Every successful instance (including the first when sticky is set) is adopted only through Reload. In-flight requests finish on the old instance. Ephemeral `WithTemplateFS`/`WithTemplateDir` apply only to that build; empty Reload rebuilds from sticky.

**Sticky base**: Base Server config after construction (including options returned from `Controller.Init`, typically a sticky template root via `WithTemplateFS`/`Dir`). Never updated by later Reloads; ephemeral Reload options apply only to that build.

**Controller**: Optional server-scoped component attached once per Server (`Config.Controller`, JSON `"controller"`). Lives across reloads: `Init` returns sticky options; `Start` may call `server.Reload`. Built-ins: `os`; optional: `watchfs`, `git`. When unset, Server uses **`DefaultControllerType`** (core `"os"`; CLI/standard builds often `"watchfs"`). Contrast with **Plugin** (instance-scoped).

**Template root**: Directory (`fs.FS`) of templates and static files that defines the app.

## Templates

**Path template**: Named by its path under the template root (default extension `.html`). Implies a `GET` route with the extension stripped.

**Define template**: Named by `{{define "..."}}`. A name that is a method + path pattern is a route; otherwise it is a reusable template. _Avoid_: partial, sub-template, template block

**Static file**: Non-template file under the template root, served as-is (identity plus optional precompressed siblings sharing a content checksum). _Avoid_: asset, resource

**Initialization template**: A defined template whose name starts with `INIT `; run once at instance build, not as a route. Output discarded; error aborts the build. _Avoid_: template initializer, INIT template

**Dot context** (dot): Per-request value of `.`, assembled from dot providers. Sole channel for request data, response control, and data sources.

**Template function**: Stateless FuncMap entry (`{{myFunc x}}`). Defaults: Go builtins, Sprout (Sprig-compatible names), xtemplate additions. Not request-scoped (contrast: dot providers / plugins).

**Early return**: Deliberate successful halt mid-template (`return`, `.Resp.ReturnStatus`, `.Resp.RespondWith`, some `.Flush` helpers). Not an error. _Avoid_: abort, halt, ReturnError (as the user-facing name)

**Response replace**: Client-facing outcome that discards the main template buffer and commits an explicit status and body (`.Resp.RespondWith`, `.Resp.ServeContent`). Contrast with keep-buffer early return (`.Resp.ReturnStatus` / `return`), which still sends whatever the template wrote.

## Routing

**Route**: Method + path pattern (`http.ServeMux`) on the instance router. From path templates or define-template names; pseudo-method `SSE` selects a flushing handler.

**Buffered handler**: Default template handler; buffers output so status and headers can change mid-execution.

**Flushing handler**: Streaming template handler for `SSE` routes; uses `.Flush`.

## Plugins

**Plugin**: Pluggable instance-scoped component participating in an Instance's lifecycle and request pipeline (`Plugin = any`). Materialized fresh per Instance / Reload from a `PluginFactory` (or decoded JSON). Must implement at least one capability interface: `DotProvider`, `Middleware`, `MetaHandler`, `Initializer`, or `Closer` (plus optional `Finalizer` for dot providers and `Documenter` for editor tooling). _Avoid_: provider (for the umbrella concept; reserve "dot provider" for `DotProvider`).

**Dot provider**: A plugin implementing `DotProvider` to contribute one named field on the per-request dot (`{{.Field}}`): field name, prototype type, and per-request value.

**Middleware plugin**: A plugin implementing `Middleware` (`Wrap(http.Handler) http.Handler`) to wrap the instance router in config slice order (first = outermost), inside `CrossOriginProtection`. May also implement `DotProvider`.

**Dot field**: That field's name (`FieldName`); unique per instance.

**Plugin type**: Registry key / JSON `"type"` that selects the constructor.

**Builtin dot provider**: Supplied by xtemplate: `.X`, `.Req`, and `.Vars` always; `.Resp` on buffered handlers; `.Flush` on flushing handlers.

**Request vars** (`.Vars`): Per-request scratch `map[string]any` for out-params between define-templates. Not a session or flash store.

**Core plugin**: Package under `xtemplate/plugins` (`authz`, `sql`, `fs`, `flags`, `bus`, `nats`, `smtp`).

**Standard plugin set**: Types included in release binaries (`cmd/xtemplate`). For Caddy, blank-import `xtemplate/caddy/standard`.

**Plugin package**: Go package that self-registers a plugin type in `init()`.

**Custom plugin**: User Go code attached via `Config.Plugins` / `WithPlugin` as a factory (`func() Plugin`), not via the type registry. Factories run on each Instance / Reload so Init/Close stay per-instance.

**Plugin config**: Type, field name, and type-specific settings (JSON via the registry, or produced by a factory / package helper).

**Caddyfile plugin**: Caddy module `xtemplate.plugins.*` that parses `plugin <type> [<field>] { }` into config JSON.

## Builds and CI

Tooling and tasks are managed with [mise](https://mise.jdx.dev/) in [`.config/mise/config.toml`](/.config/mise/config.toml). Tasks are standalone Nushell scripts under [`.config/mise/tasks/`](/.config/mise/tasks/). Agents and developers should run `mise trust && mise install`, then `mise run test` or `mise run ci`. See [Contributing](/docs/contributing.md) for the task list and what CI runs.
