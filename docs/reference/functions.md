# Template functions

Template functions are callable from any template as `{{name args…}}`. They come from FuncMaps fixed when the instance is built. They do not see the current request; request-scoped behavior belongs on the [dot context](dot-context.md) via dot fields.

Add FuncMaps with `Config.FuncMaps` or `xtemplate.WithFuncMaps(...)`.

Three sets are present by default: xtemplate, Sprout, and Go’s built-ins (stdlib).

## xtemplate functions

| Name | Signature | Summary |
|---|---|---|
| `markdown` | `(input any, configName ...string) (MarkdownDoc, error)` | Render CommonMark/GFM (Goldmark) to HTML; `input` may be `string`, `[]byte`, or `io.Reader`; optional front matter → `.Meta` (`map[string]any`) and `.Body` (`template.HTML`). Built-in configs: `"default"` (safe HTML) and `"unsafe"` (raw HTML passthrough). |
| `sanitizeHtml` | `(policyName string, html any) (template.HTML, error)` | Sanitize HTML with a named BlueMonday policy. Built-in policies: `"strict"`, `"ugc"`, and `"externalugc"`. `html` may be `string`, `template.HTML` (including `markdown`'s `.Body`), or `[]byte`. |
| `humanize` | `(formatType string, data any) (string, error)` | Format `"size"` (integer or base-10 string bytes → `"2.0 MB"`) or `"time"` (`time.Time`, RFC3339/RFC3339Nano, SQLite `"2006-01-02 15:04:05"` with/without zone, RFC1123Z, RFC1123, or `"time:<Go layout>"` → `"2 weeks ago"`). |
| `try` | `(fn any, args ...any) (*result, error)` | Call a fallible dot method (`try .DB "QueryRow" ...`) or template function (`try (.X.Func "humanize") ...`) and return a result with `.OK` (`bool`), `.Value` (`any`), and `.Error` (`error`) instead of aborting. |
| `return` | `() (string, error)` | Early-return successfully from the template. |
| `failf` | `(format string, args ...any) (string, error)` | Fail execution with a formatted error (not an early return). |
| `trustHtml` / `trustAttr` / `trustJS` / `trustJSStr` / `trustSrcSet` | `(s string) template.<Type>` | Mark a string as trusted for a given HTML/JS context (escapes disabled). |
| `idx` | `(idx int, arr any) (any, error)` | Index into a slice/array/string with index first (pipeline-friendly). |
| `collect` | `(seq any) (any, error)` | Drain an `iter.Seq[V]` iterator (such as `.DB.QueryRows`) into a typed slice `[]V` for `len`, indexing, or multi-pass `range` (do not pass infinite streams). |
| `meta` | `(name string, args ...string) string` | Build-time metadata directive (`{{meta "<name>" args...}}`) consumed by `MetaHandler` plugins; no-op at render time. |

Editor hover and completion documentation for all built-in xtemplate functions is generated automatically from their Go doc comments (`docs_gen.go`) and exposed via `xtemplate lsp`.

### Examples

```html
{{/* Markdown with optional front matter, composed directly with sanitizeHtml */}}
{{with markdown (.FS.Read "posts/hello.md")}}
  <h1>{{index .Meta "title"}}</h1>
  {{sanitizeHtml "ugc" .Body}}
{{end}}

{{/* Human-readable size and relative time (RFC3339, SQLite CURRENT_TIMESTAMP, or time.Time) */}}
{{humanize "size" 2048000}}
{{humanize "time" "2026-12-06 08:12:49"}}

{{/* Fallible dot method or template function via try */}}
{{$row := try .DB "QueryRow" `SELECT name FROM items WHERE id = ?` $id}}
{{if not $row.OK}}{{.Resp.ReturnStatus 404}}{{end}}
{{$ts := try (.X.Func "humanize") "time" $rawTime}}
{{if $ts.OK}}{{$ts.Value}}{{else}}{{$rawTime}}{{end}}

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
