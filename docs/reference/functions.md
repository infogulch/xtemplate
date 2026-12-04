# Template functions

Template functions are callable from any template as `{{name args…}}`. They come from FuncMaps fixed when the instance is built. They do not see the current request; request-scoped behavior belongs on the [dot context](dot-context.md) via dot fields.

Add FuncMaps with `Config.FuncMaps` or `xtemplate.WithFuncMaps(...)`.

Three sets are present by default: xtemplate, Sprout (with Sprig-compatible names), and Go’s built-ins (stdlib).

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

[Sprout](https://docs.atom.codes/sprout) supplies string, math, date, list, dict, encoding, path, slice, and regex helpers. xtemplate registers them through Sprout's [`sprigin`](https://pkg.go.dev/github.com/go-sprout/sprout/sprigin) compatibility layer (the same registries Sprig exposed, plus Sprout's aliases), so existing templates keep working.

Examples: `toUpper`, `default`, `dict`, `list`, `date`, `toJSON`, `fromJSON` (decode a raw body from [`.Req.ReadBody`](dot-context.md#request-details-in-req)). Full catalog: [Sprout registries](https://docs.atom.codes/sprout/registries).

Both Sprout and legacy Sprig names resolve, though Sprout's canonical names are preferred: `toUpper` (not `upper`), `toInt` (not `atoi` or `int`), `toJSON` / `fromJSON` (not `toJson` / `fromJson`), `dateAgo` (not `ago`), `base64Encode` (not `b64enc`), and so on. Pipeline-friendly argument order is also preferred for `get`, `set`, `unset`, `hasKey`, `pick`, `omit`, `append`, `prepend`, `slice`, and `without` (`$dict | unset "key"`, `$list | append "x"`), though Sprig's container-first order (`unset $dict "key"`, `append $list "x"`) still works.

```html
{{.Req.FormValue "name" | default "World" | toUpper}}
{{dict "name" "Ada" | toJSON}}
{{`{"n":1}` | fromJSON}}
```

Differences from Sprig, inherited from `sprigin`:

- Functions that panicked in Sprig (deep copy, some list and random helpers) no longer crash the process.
- A helper whose name does not start with `must` does not abort the template when it returns an error. `mustFromJSON`, `mustToJSON`, and the other `must*` forms still do. Use those when bad input should fail the request. Sprig's `fail` is in this non-aborting group; use xtemplate's `failf` to stop rendering.
- Legacy Sprig names and container-first argument order are reported as warnings by `xtemplate check` and `xtemplate lsp` and logged as deprecation warnings at runtime on the instance logger. The calls still succeed.
- `get` on a missing key still returns `""` (same as Sprig). `.Vars.Get` returns `nil`.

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
