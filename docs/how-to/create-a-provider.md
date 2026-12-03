# How to create a custom provider

If your app needs dot fields, HTTP middleware, build-time route/metadata inspection, or instance lifecycle hooks not covered by the [core providers](../reference/glossary.md#providers), implement a provider: a component that implements one or more capability interfaces (`DotProvider`, `Middleware`, `MetaHandler`, `Initializer`, `Closer`).

A complete runnable example: [`examples/dotprovider`](../../examples/dotprovider/).

## Ways to attach a provider

Every path produces an `xtemplate.Provider` value (validated at instance build to implement at least one capability interface). Pick by how the provider is configured:

- **Custom provider** - implement capability interface(s) and pass a **factory** via `WithProvider` (or append to `Config.Providers`). Best for app-specific code next to `main`. Not selectable from JSON or Caddyfile.
- **Provider package** - self-register a type from `init()` so JSON can decode `"type"`. Required when the binary must resolve providers from config (CLI or Caddy JSON).
- **Caddyfile provider** - a Caddy module under `xtemplate.providers.*` that parses `provider <type> [<field>] { }` into JSON.

## 1. Implement capability interfaces

`xtemplate.Provider` is `any`; at instance build time xtemplate asserts the capability interfaces your type implements (and rejects types implementing none, catching pointer-vs-value receiver mistakes).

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
// shopProvider is the provider config (here: no extra settings).
type shopProvider struct{}

func (shopProvider) FieldName() string                                     { return "Shop" }
func (shopProvider) Prototype() any                                        { return Shop{} }
func (shopProvider) Value(http.ResponseWriter, *http.Request) (any, error) { return Shop{}, nil }
```

- `FieldName` chooses the dot field on the dot context. It must be a unique, non-empty, exported, valid Go identifier (e.g. `Shop`, not `shop` or `""` or `1Shop` or `Shop-Data`) and must not collide with builtins (`X`, `Req`, `Vars`, `Resp`, `Flush`).
- `Prototype` must return a non-nil value of the same concrete type that `Value` returns. It is discarded after type inference.
- Methods on the value returned by `Value` are callable from templates (`{{.Shop.Product 1}}`).

### `Middleware` (wrap the HTTP router)

Implement `Middleware` to wrap the instance HTTP handler before routing (template, SSE, static, and custom handlers). Configured middlewares are applied in slice order: the first configured provider is the outermost wrapper (runs first on the request and last on the response), inside `CrossOriginProtection`.

```go
type Middleware interface {
	Wrap(next http.Handler) http.Handler
}
```

A provider may implement `Middleware` alone (no dot field), `DotProvider` alone, or both (e.g. middleware sets a header and stores request state in `r.Context()` that `DotProvider.Value` exposes to templates).

### `MetaHandler` (inspect routes and `{{meta}}`)

Implement `MetaHandler` to inspect all registered routes (templates, SSE, static files, `WithHandler`) and consume top-level `{{meta "<name>" args...}}` declarations from route templates and hidden files (where `RouteInfo.Pattern == ""`). `HandleMeta` runs once per instance build and during `Config.Check()` before `Initializer.Init`, so validation works offline. Return the meta key names your provider handles; any meta key present in templates that no `MetaHandler` claims fails the build closed.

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

Optional: implement `Initializer` for instance-scoped setup (open connections, validate config). The instance context is cancelled on reload/stop; retain it on the provider if request-time code must observe reload/stop (do not expect it on `Value`). Prefer cooperative stop on cancel; destroy owned resources in `Closer.Close` after drain when possible.

```go
type Initializer interface {
	Init(context.Context) error // save ctx on the provider if needed later
}
```

Optional (for `DotProvider`s): implement `Finalizer` for per-request teardown after template execution (commit / rollback, close handles, write buffered status). The core SQL provider uses this.

```go
type Finalizer interface {
	Finalize(v any, err error) error // v is the value Value returned for the request
}
```

Optional: implement `Closer` to release instance-scoped resources when the instance is retired (reload or stop). Prefer this when the provider owns connections; context cancellation alone is easy to forget.

```go
type Closer interface {
	Close() error
}
```

## 2a. Custom provider: `WithProvider`

A custom provider is user Go code attached to the config without appearing in the type registry. `WithProvider` takes a **factory** (`func() Provider`) so each Instance / Reload build gets a fresh provider value (same isolation as JSON `providers` decoding). Do not stick a single live `Provider` pointer across reloads.

```go
app.Main(xtemplate.WithProvider(func() xtemplate.Provider {
	return shopProvider{}
}))
// or: cfg.Options(xtemplate.WithProvider(...)); cfg.Server() / cfg.Instance()
// or append factories to Config.Providers
```

On instance load, xtemplate invokes each factory, builds the dot context struct to include your field, and runs optional `Init`. On every request, `Value` runs before the template executes.

No JSON `"type"` is involved: the factory produces a `Provider` directly.

## 2b. Provider package: xtemplate registry (`providers.go`)

To configure the provider from JSON (`"providers": [{ "type": "…" }]`) which supports both xtemplate CLI and Caddy JSON config, in a provider package, call `xtemplate.RegisterProvider` with a constructor that returns a value implementing `xtemplate.Provider` and supporting Go JSON unmarshalling:

```go
package shop

import (
	"net/http"

	"github.com/infogulch/xtemplate"
)

func init() {
	// "shop" is the provider type - JSON discriminator and Caddyfile token.
	xtemplate.RegisterProvider("shop", func() xtemplate.Provider {
		return &ShopConfig{}
	})
}

// ShopConfig is the provider config: type-specific settings + field name.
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

1. `RegisterProvider(name, ctor)`: maps a provider type string to a constructor. Call only from `init()`; duplicate names panic.
2. At instance build, `resolveProviders` peeks each entry’s `"type"`, looks up the constructor, re-decodes into the concrete type, and returns `[]Provider` for the instance. See [`providers.go`](../../providers.go).

Opt the type into a binary by blank-importing the package (same pattern as the standard provider set under `cmd`):

```go
import _ "example.com/myapp/providers/shop"
```

Once registered and imported:

```json
{
  "providers": [
    { "type": "shop", "name": "Shop" }
  ]
}
```

Unknown `"type"` fails at instance build with a hint to import the package that registers it if it matches the name of a core provider.

## 2c. Caddyfile provider: `provider <type> [<field>] { }`

To configure a provider from a Caddyfile `provider <type> [<field>] { }` block, register a Caddy module under `xtemplate.providers.*` that parses the block into a `json.RawMessage`. Dispatch injects `"type"` (and `"name"` when `<field>` is given; omit `<field>` for middleware-only providers); instance load still decodes that JSON through the xtemplate type registry. The two registries are independent and only share the JSON intermediate form.

Mirror the layout under `providers/dotsql/caddyfile/` and blank-import it in your Caddy build. See [`caddy/README.md`](../../caddy/README.md) and [ADR 0003](../adr/0003-caddyfile-provider-dispatch-via-caddy-module-registry.md).

## 3. Complete custom-provider example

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

type shopProvider struct{}

func (shopProvider) FieldName() string { return "Shop" }
func (shopProvider) Prototype() any    { return Shop{} }
func (shopProvider) Value(http.ResponseWriter, *http.Request) (any, error) {
	return Shop{}, nil
}

func main() {
	app.Main(xtemplate.WithProvider(func() xtemplate.Provider {
		return shopProvider{}
	}))
}
```

```html
{{range .Shop.Products}}
  <li>{{.Name}}: <em>{{.Price}}</em></li>
{{end}}
```

See [`examples/dotprovider`](../../examples/dotprovider/) for the full program and tests. Core provider packages under [`providers/`](../../providers/) show registry + JSON field tags in production form.

## Related

- [Glossary - Providers](../reference/glossary.md#providers)
- [Dot context](../reference/dot-context.md)
- [Configuration](../reference/configuration.md)
- [Custom build](custom-build.md) - blank-import provider packages into a binary
- [ADR 0001 - Global init registry](../adr/0001-global-init-registry-for-dot-providers.md)
- [ADR 0003 - Caddyfile provider dispatch](../adr/0003-caddyfile-provider-dispatch-via-caddy-module-registry.md)
- [ADR 0006 - Reflection-assembled dot context](../adr/0006-reflection-assembled-dot-context.md)
