# How to create a custom plugin

If your app needs dot fields, HTTP middleware, build-time route/metadata inspection, or instance lifecycle hooks not covered by the [core plugins](../reference/glossary.md#plugins), implement a plugin: a component that implements one or more capability interfaces (`DotProvider`, `Middleware`, `MetaHandler`, `Initializer`, `Closer`).

A complete runnable example: [`examples/dotprovider`](../../examples/dotprovider/).

## Ways to attach a plugin

Every path produces an `xtemplate.Plugin` value (validated at instance build to implement at least one capability interface). Pick by how the plugin is configured:

- **Custom plugin** - implement capability interface(s) and pass a **factory** via `WithPlugin` (or append to `Config.Plugins`). Best for app-specific code next to `main`. Not selectable from JSON or Caddyfile.
- **Plugin package** - self-register a type from `init()` so JSON can decode `"type"`. Required when the binary must resolve plugins from config (CLI or Caddy JSON).
- **Caddyfile plugin** - a Caddy module under `xtemplate.plugins.*` that parses `plugin <type> [<field>] { }` into JSON.

## 1. Implement capability interfaces

`xtemplate.Plugin` is `any`; at instance build time xtemplate asserts the capability interfaces your type implements (and rejects types implementing none, catching pointer-vs-value receiver mistakes).

### `DotProvider` (contribute a dot field)

Every dot provider has a field name, a prototype for type inference, and a per-request value step:

```go
type DotProvider interface {
	FieldName() string                                     // name of the dot field, e.g. "Shop" → {{.Shop}}
	Prototype() any                                        // non-nil typed zero; used only for reflection at instance build
	Value(http.ResponseWriter, *http.Request) (any, error) // once per request; assigned to the dot field
}
```

```go
// shopPlugin is the plugin config (here: no extra settings).
type shopPlugin struct{}

func (shopPlugin) FieldName() string                                     { return "Shop" }
func (shopPlugin) Prototype() any                                        { return Shop{} }
func (shopPlugin) Value(http.ResponseWriter, *http.Request) (any, error) { return Shop{}, nil }
```

- `FieldName` chooses the dot field on the dot context. It must be a unique, non-empty, exported, valid Go identifier (e.g. `Shop`, not `shop` or `""` or `1Shop` or `Shop-Data`) and must not collide with builtins (`X`, `Req`, `Vars`, `Resp`, `Flush`).
- `Prototype` must return a non-nil value of the same concrete type that `Value` returns. It is discarded after type inference.
- Methods on the value returned by `Value` are callable from templates (`{{.Shop.Product 1}}`).
- **Early returns, HTTP status errors, and request helpers:** A dot method (or custom `WithFuncMaps` function) can return `xtemplate.ReturnError{}` to stop template execution immediately as a successful early return (matching `return` and `.Resp.ReturnStatus`, useful for e.g. redirect/auth guards), or wrap `xtemplate.StatusError(code)` to turn an error into a specific HTTP status code. Use `xtemplate.LoggerIf(r.Context(), level)`, `xtemplate.RequestID(r.Context())`, `xtemplate.ResponseStatus(r.Context())`, and `xtemplate.IsFlushing(r.Context())` to access request-scoped logging, ID, buffered response status, and streaming mode.

### `Middleware` (wrap the HTTP router)

Implement `Middleware` to wrap the instance HTTP handler before routing (template, SSE, static, and custom handlers). Configured middlewares are applied in slice order: the first configured plugin is the outermost wrapper (runs first on the request and last on the response), inside `CrossOriginProtection`.

```go
type Middleware interface {
	Wrap(next http.Handler) http.Handler
}
```

A plugin may implement `Middleware` alone (no dot field), `DotProvider` alone, or both (e.g. middleware sets a header and stores request state in `r.Context()` that `DotProvider.Value` exposes to templates).

### `MetaHandler` (inspect routes and `{{meta}}`)

Implement `MetaHandler` to inspect all registered routes (templates, SSE, static files, `WithHandler`) and consume top-level `{{meta "<name>" args...}}` declarations from route templates and hidden files (where `RouteInfo.Pattern == ""`). `HandleMeta` runs once per instance build and during `Config.Check()` before `Initializer.Init`, so validation works offline. Return the meta key names your plugin handles; any meta key present in templates that no `MetaHandler` claims fails the build closed.

```go
type Meta struct {
	Name string
	Args []string
}

type RouteInfo struct {
	Pattern string // ServeMux pattern, or "" for hidden files with meta
	Path    string // template/static path, or "" for WithHandler
	Meta    []Meta
}

type MetaHandler interface {
	HandleMeta([]RouteInfo) (handled []string, err error)
}
```

### `Initializer`, `Finalizer`, and `Closer`

Optional: implement `Initializer` for instance-scoped setup (open connections, validate config). The instance context is cancelled on reload/stop; retain it on the plugin if request-time code must observe reload/stop (do not expect it on `Value`). Prefer cooperative stop on cancel; destroy owned resources in `Closer.Close` after drain when possible.

```go
type Initializer interface {
	Init(context.Context) error // save ctx on the plugin if needed later
}
```

Optional (for `DotProvider`s): implement `Finalizer` for per-request teardown after template execution (commit / rollback, close handles, write buffered status). The core SQL plugin uses this.

```go
type Finalizer interface {
	Finalize(v any, err error) error // v is the value Value returned for the request
}
```

Optional: implement `Closer` to release instance-scoped resources when the instance is retired (reload or stop). Prefer this when the plugin owns connections; context cancellation alone is easy to forget.

```go
type Closer interface {
	Close() error
}
```

### `Documenter` (hover and completion docs for `xtemplate lsp`)

Optional: implement `Documenter` to expose Markdown descriptions and named-parameter method signatures for your dot field and any `{{meta}}` keys to `xtemplate lsp` (without `Documenter`, the LSP still completes exported fields and methods via `reflect` on `Prototype()`).

```go
type Documenter interface {
	Docs() PluginDocs
}
```

## 2a. Custom plugin: `WithPlugin`

A custom plugin is user Go code attached to the config without appearing in the type registry. `WithPlugin` takes a **factory** (`func() Plugin`) so each Instance / Reload build gets a fresh plugin value (same isolation as JSON `plugins` decoding). Do not stick a single live `Plugin` pointer across reloads.

```go
app.Main(xtemplate.WithPlugin(func() xtemplate.Plugin {
	return shopPlugin{}
}))
// or: cfg.Options(xtemplate.WithPlugin(...)); cfg.Server() / cfg.Instance()
// or append factories to Config.Plugins
```

On instance load, xtemplate invokes each factory, builds the dot context struct to include your field, and runs optional `Init`. On every request, `Value` runs before the template executes.

No JSON `"type"` is involved: the factory produces a `Plugin` directly.

## 2b. Plugin package: xtemplate registry (`plugins.go`)

To configure the plugin from JSON (`"plugins": [{ "type": "…" }]`) which supports both xtemplate CLI and Caddy JSON config, in a plugin package, call `xtemplate.RegisterPlugin` with a constructor that returns a value implementing `xtemplate.Plugin` and supporting Go JSON unmarshalling:

```go
package shop

import (
	"net/http"

	"github.com/infogulch/xtemplate"
)

func init() {
	// "shop" is the plugin type - JSON discriminator and Caddyfile token.
	xtemplate.RegisterPlugin("shop", func() xtemplate.Plugin {
		return &ShopConfig{}
	})
}

// ShopConfig is the plugin config: type-specific settings + field name.
type ShopConfig struct {
	Name string `json:"name"` // dot field name, e.g. "Shop"
	// … other settings …
}

func (c *ShopConfig) FieldName() string { return c.Name }
func (c *ShopConfig) Prototype() any    { return Shop{} }
func (c *ShopConfig) Value(http.ResponseWriter, *http.Request) (any, error) {
	return Shop{}, nil
}
```

Here's how the registry works:

1. `RegisterPlugin(name, ctor)`: maps a plugin type string to a constructor. Call only from `init()`; duplicate names panic.
2. At instance build, `resolvePlugins` peeks each entry’s `"type"`, looks up the constructor, re-decodes into the concrete type, and returns `[]Plugin` for the instance. See [`plugins.go`](../../plugins.go).

Opt the type into a binary by blank-importing the package (same pattern as the standard plugin set under `cmd`):

```go
import _ "example.com/myapp/plugins/shop"
```

Once registered and imported:

```json
{
  "plugins": [
    { "type": "shop", "name": "Shop" }
  ]
}
```

Unknown `"type"` fails at instance build with a hint to import the package that registers it if it matches the name of a core plugin.

## 2c. Caddyfile plugin: `plugin <type> [<field>] { }`

To configure a plugin from a Caddyfile `plugin <type> [<field>] { }` block, register a Caddy module under `xtemplate.plugins.*` that parses the block into a `json.RawMessage`. Dispatch injects `"type"` (and `"name"` when `<field>` is given; omit `<field>` for middleware-only plugins); instance load still decodes that JSON through the xtemplate type registry. The two registries are independent and only share the JSON intermediate form.

Mirror the layout under `plugins/dotsql/caddyfile/` and blank-import it in your Caddy build. See [`caddy/README.md`](../../caddy/README.md) and [ADR 0003](../adr/0003-caddyfile-plugin-dispatch-via-caddy-module-registry.md).

## 3. Complete custom-plugin example

```go
package main

import (
	"net/http"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/app"
)

type Product struct {
	ID    int
	Name  string
	Price string
}

// Shop is the value assigned to the dot field (e.g. {{.Shop}}).
type Shop struct{}

func (Shop) Products() []Product {
	return []Product{{1, "Widget", "$9.99"}}
}

type shopPlugin struct{}

func (shopPlugin) FieldName() string { return "Shop" }
func (shopPlugin) Prototype() any    { return Shop{} }
func (shopPlugin) Value(http.ResponseWriter, *http.Request) (any, error) {
	return Shop{}, nil
}

func main() {
	app.Main(xtemplate.WithPlugin(func() xtemplate.Plugin {
		return shopPlugin{}
	}))
}
```

```html
{{range .Shop.Products}}
  <li>{{.Name}}: <em>{{.Price}}</em></li>
{{end}}
```

See [`examples/dotprovider`](../../examples/dotprovider/) for the full program and tests. Core plugin packages under [`plugins/`](../../plugins/) show registry + JSON field tags in production form.

## Related

- [Glossary - Plugins](../reference/glossary.md#plugins)
- [Dot context](../reference/dot-context.md)
- [Configuration](../reference/configuration.md)
- [Custom build](custom-build.md) - blank-import plugin packages into a binary
- [ADR 0001 - Global init registry for plugins](../adr/0001-global-init-registry-for-plugins.md)
- [ADR 0003 - Caddyfile plugin and controller dispatch](../adr/0003-caddyfile-plugin-dispatch-via-caddy-module-registry.md)
- [ADR 0006 - Reflection-assembled dot context](../adr/0006-reflection-assembled-dot-context.md)
