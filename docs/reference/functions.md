# Template functions

Template functions are callable from any template as `{{name args…}}`. They come from FuncMaps fixed when the instance is built. They do not see the current request; request-scoped behavior belongs on the [dot context](dot-context.md) via dot fields.

Add FuncMaps with `Config.FuncMaps` or `xtemplate.WithFuncMaps(...)`.

Three sets are present by default: xtemplate, Sprout, and Go’s built-ins (stdlib).

## xtemplate functions

| Name | Summary |
|---|---|
| `markdown` | Render CommonMark/GFM (Goldmark) to HTML; optional front matter → `.Meta` / `.Body` |
| `sanitizeHtml` | Sanitize HTML with a named BlueMonday policy (`strict`, `ugc`, `externalugc`, …) |
| `humanize` | Human-readable `size` (bytes) or `time` (relative) strings |
| `try` | Call a fallible func/method and get a result object instead of aborting |
| `return` | Early-return successfully from the template |
| `failf` | Fail execution with a formatted error (not an early return) |
| `trustHtml` / `trustAttr` / `trustJS` / `trustJSStr` / `trustSrcSet` | Mark a string as trusted for a given context (escapes disabled) |
| `idx` | Index into a slice/array/string with index first (pipeline-friendly) |
| `collect` | Drain an `iter.Seq[V]` iterator (such as `.DB.QueryRows`) into a typed slice `[]V` for `len`, indexing, or multi-pass `range` (do not pass infinite streams) |
| `meta` | Build-time metadata directive (`{{meta "<name>" args...}}`) consumed by `MetaHandler` plugins; no-op at render time |

Editor hover and completion documentation for all built-in xtemplate functions is generated automatically from their Go doc comments (`docs_gen.go`) and exposed via `xtemplate lsp`.

### Examples

```html
{{/* Markdown with optional front matter */}}
{{with markdown (.FS.Read "posts/hello.md")}}
  <h1>{{index .Meta "title"}}</h1>
  {{.Body}}
{{end}}

{{/* Sanitize untrusted HTML */}}
{{sanitizeHtml "ugc" .userHTML}}

{{/* Human-readable size */}}
{{humanize "size" "2048000"}}

{{/* Materialize a single-pass iterator when you need len, indexing, or multiple ranges */}}
{{$rows := .DB.QueryRows `SELECT id, name FROM items` | collect}}
<p>{{len $rows}} items</p>

{{/* Early success exit */}}
{{if not .ok}}{{return}}{{end}}

{{/* Hard failure */}}
{{if eq (.Req.FormValue "name") ""}}{{failf "name is required"}}{{end}}
```

Register extra BlueMonday policies or Goldmark configs globally with `AddBlueMondayPolicy` and `AddMarkdownConfig` if needed (see godoc).

## Sprout functions

[Sprout](https://docs.atom.codes/sprout) supplies string, math, date, list, dict, encoding, path, slice, regex, network, checksum, semver, random, env, and UUID helpers. xtemplate registers all 17 stable native Sprout registries directly (`checksum`, `conversion`, `encoding`, `env`, `filesystem`, `maps`, `network`, `numeric`, `random`, `reflect`, `regex`, `semver`, `slices`, `std`, `strings`, `time`, and `uniqueid`), without the legacy `sprigin` compatibility layer, deprecated `regexp`, `backward`, or `crypto` registries.

Examples: `toUpper`, `default`, `dict`, `list`, `date`, `toJSON`, `fromJSON` (decode a raw body from [`.Req.ReadBody`](dot-context.md#request-details-in-req)), `pathDir`, `regexReplaceAll`, `parseIP`, `uuidv7`. Full catalog: [Sprout registries](https://docs.atom.codes/sprout/registries).

```html
{{.Req.FormValue "name" | default "World" | toUpper}}
{{dict "name" "Ada" | toJSON}}
{{`{"n":1}` | fromJSON}}
{{$d := dict "a" 1 "b" 2 | unset "a"}}
{{$l := list "a" "b" "c" | slice 1}}
```

Key behavior of native Sprout in xtemplate:

- **Pipeline-friendly argument order:** Container and target arguments always come last — including `get`, `set`, `unset`, `hasKey`, `pick`, `omit`, `append`, `prepend`, `slice`, `without`, and `regex*` (`$dict | unset "key"`, `$list | append "x"`, `$str | regexReplaceAll "[0-9]+" "N"`). Passing the container first (`get $dict "key"`, `append $list "x"`) is reported as an error by `xtemplate check` and `xtemplate lsp`.
- **Errors abort rendering directly:** Fallible helpers like `fromJSON`, `toJSON`, and `parseIP` return real Go errors without needing `must*` prefixes. Use xtemplate's `try` when you want to handle an error inside a template, and `failf` to abort deliberately.
- **Deprecated Sprout aliases:** Sprout's own deprecated aliases (such as `toJson`, `fromJson`, or `mustAppend`) are reported as warnings by `xtemplate check` and `xtemplate lsp` and logged as deprecation warnings at runtime on the instance logger.
- **`get` on a missing key:** Returns `""`. Prefer `.Vars.Get` (returns `nil`) / `.Vars.Has` when working with `.Vars`.
- **Extra registries in Go:** Go callers can add optional Sprout registries (such as `sprout/registry/crypto`) or custom functions via `xtemplate.WithFuncMaps(...)`.

## Go built-in functions

Go's template builtins: `and`, `or`, `not`, `eq`, `lt`, `index`, `printf`, `len`, `slice`, `urlquery`, and the rest. See [text/template - Functions](https://pkg.go.dev/text/template#hdr-Functions).

## Dot fields vs template functions

| | Template functions | Dot fields (from dot providers) |
|---|---|---|
| Call style | `{{markdown x}}` | `{{.DB.QueryRow …}}` |
| Request access | No | Yes |
| Configuration | `FuncMaps` at load | Plugin config / `WithPlugin` / registry |
| Best for | Pure transforms | I/O and response control |

See also [Template semantics](template-semantics.md).
