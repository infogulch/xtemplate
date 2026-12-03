# Provider: `flags`

Package: [`providers/dotflags`](https://pkg.go.dev/github.com/infogulch/xtemplate/providers/dotflags) · Provider type: `"flags"` · Caddyfile module: `xtemplate.providers.flags`

Exposes a static read-only map of string key/value pairs (feature flags, environment labels, version strings) to templates.

## Capabilities

`DotProvider`, `Documenter`.

## Configuration

| JSON field | Caddyfile syntax | Type | Default | Notes |
|---|---|---|---|---|
| `name` | `<field>` token | `string` | *(required)* | Exported dot field name (e.g. `"Flags"` → `.Flags`). |
| `values` | `<key> <value>` lines inside block | `map[string]string` | `nil` | Static key/value entries. In Caddyfile, each line takes exactly one key and one value. |

### JSON

```json
{
  "type": "flags",
  "name": "Flags",
  "values": {
    "env": "production",
    "version": "1.2.3"
  }
}
```

### Caddyfile

```Caddyfile
provider flags Flags {
	env     production
	version 1.2.3
}
```

### Go

```go
dotflags.WithFlags(dotflags.DotFlagsConfig{
	Name: "Flags",
	Values: map[string]string{
		"env":     "production",
		"version": "1.2.3",
	},
})
```

## Template API (`dotflags.DotFlags`)

| Method | Signature | Behavior |
|---|---|---|
| `Value` | `(key string) string` | Returns the configured string value for `key`, or `""` if not set. |

## Example

```html
<footer>Environment: {{.Flags.Value "env"}} · v{{.Flags.Value "version"}}</footer>
```

Integration test: [`test/templates/flags/`](../../../test/templates/flags/).
