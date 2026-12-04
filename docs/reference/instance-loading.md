# Instance loading

How an instance is built from a template root: walking files, parsing templates, hashing static files, and registering routes. An instance is immutable after load; a reload builds a new instance and swaps it in.

On a **Server**, every Instance is built through `Server.Reload`. When no instance is loaded yet, the Server answers HTTP 503. Standalone **`Config.Instance`** requires a resolved template FS (`WithTemplateFS` / `WithTemplateDir`).

## Walking the root directory

While an instance is loading, xtemplate walks the private build-root FS. For Server reloads the root is sticky base, then per-call options (`WithTemplateFS` / `WithTemplateDir`). Controllers such as `os` / `watchfs` set sticky in `Init`; `git` supplies FS on each Reload.

- Files matching `Config.TemplateExtension` (default `.html`) are parsed into the instance's template namespace: each becomes a path template (and may define additional define templates).
- All other files are static files (served as-is), except compressed siblings of static files (`.gz`, `.zst`, `.br`) which become alternate encodings of the identity file.
- Hidden **directories** (names starting with `.`, e.g. `.git`) are skipped when walking, so their contents are not loaded.
- Hidden **file basenames** (e.g. `.env`, `.htaccess`) under a normal directory: non-templates are **not** registered as static routes (so secrets like `.env` are not public). Path templates with hidden basenames are still parsed into the global namespace (so you can `{{template "/shared/.head.html" .}}`) but are not given a file-based GET route. Never place secrets under the template root.

## Path templates (from disk)

Each matching file under the template root is read once, optionally minified, and parsed into the instance’s global template namespace.

### Minification

When `minify` is true (default `false`), HTML sources for path templates are minified at load time with [tdewolff/minify](https://github.com/tdewolff/minify) before parse. Minification is off by default so parse, validation, and runtime errors preserve original file and line numbers. This is a build-time transform of the template source, not a per-response filter.

### Static validation

After templates are parsed and dot providers' `Prototype()` types are assembled, xtemplate walks every parsed template tree to validate:

- Field and method chains on `.` and `$` against registered `DotProvider` prototypes (with graceful fallback for dynamic `map` / interface values and polymorphic reusable `{{define}}` templates).
- Existence of `{{template "name"}}` targets and literal `.X.Template "name"` targets (including resolved `./` and `../` relative paths).
- Top-level `{{meta "<name>" args...}}` placement, string-literal arguments, `MetaHandler.HandleMeta` validation (such as `dotauthz` rule compilation and route coverage), and fail-closed rejection of unclaimed meta keys.
- Route pattern syntax and conflicts on `ServeMux`.

Run `xtemplate check` to execute this validation offline in CI or editor hooks without running plugin `Initializer`s or `INIT` templates.

### Initialization templates

Any template whose name begins with `INIT ` (note the trailing space) is an initialization template. After the instance is fully built each initialization template is executed once in deterministic order — lexical template file path, then top-to-bottom declaration order within each file (so hidden files such as `/.init.html` run before normal route templates) — with a synthetic request and the **buffered** dot context (`.Resp` is available; `.Flush` is not). Its output is discarded. An error fails the load (or reload), so the previous instance stays live if this was a reload.

Typical use: seed schema.

```html
{{define "INIT contacts-setup"}}
{{$_ := .DB.Exec `CREATE TABLE IF NOT EXISTS contacts (
  id INTEGER PRIMARY KEY, name TEXT NOT NULL, phone TEXT)`}}
{{end}}
```

## Static files

Static files are read at startup to calculate their content checksums, which are cached in memory so templates can emit content-addressed, SRI-enabled URLs from a single lookup (`.X.StaticFileHash`).

Serving uses the real filesystem when available (including `sendfile`-style optimizations via the Go standard library). Clients can negotiate compressed encodings when alternate files exist.

### Precompressed static files

If siblings of a static file exist with extensions `.gz`, `.zst`, or `.br`, they are treated as pre-compressed encodings of the identity file. At load time xtemplate decompresses them and checks that the content hash matches the identity; a mismatch is a load error. At request time, content negotiation selects an encoding the client accepts.

Example layout:

```
templates/assets/reset.css
templates/assets/reset.css.gz
templates/assets/reset.css.br
```

### Precompression during initialization

`Config.Precompress` (CLI: `--precompress`, repeatable) can generate compressed variants at load time for encodings `gzip`, `zstd`, and `br`. Existing precompressed siblings are left alone. Useful when you do not want to commit compressed static files to the repo.

## Routing

Routes are registered on an `http.ServeMux` using Go 1.22+ patterns.

### File-based routing

For a path template (the whole file is the template named by its path):

1. Extension is stripped (`TemplateExtension`).
2. Files named `index` or `index{$}` handle the directory (canonical trailing slash URL). A request for the slashless path is redirected there with 307 Temporary Redirect (`http.ServeMux` since Go 1.26).
3. Hidden basenames (leading `.`) get no route.
4. Pattern is `GET` + cleaned path.

```
File path:              ServeMux pattern:
.
├── index.html          GET /{$}   (i.e. GET /)
├── todos.html          GET /todos
├── admin
│   └── settings.html   GET /admin/settings
├── posts
│   └── {slug}.html     GET /posts/{slug}
└── shared
    └── .head.html      (loaded, not routed)
```

Path placeholders in file names become ServeMux wildcards and are available as `.Req.PathValue`.

### Define-based routing

A `{{define}}` whose name matches `METHOD path` registers that route:

| Name prefix | Handler kind |
|---|---|
| `GET`, `POST`, `PUT`, `PATCH`, `DELETE` | Buffered template handler (`.Resp` available) |
| `SSE` | Flushing handler (`.Flush` available); registered as `GET` for the path. Clients that don't include `text/event-stream` in `Accept` are rejected with `406`. |

```html
{{define "GET /contact/{id}"}}
  {{$c := .DB.QueryRow `SELECT name, phone FROM contacts WHERE id=?` (.Req.PathValue "id")}}
  <div>{{$c.name}} - {{$c.phone}}</div>
{{end}}

{{define "DELETE /contact/{id}"}}
  {{$_ := .DB.Exec `DELETE FROM contacts WHERE id=?` (.Req.PathValue "id")}}
  {{.Resp.SetStatus 204}}
{{end}}

{{define "SSE /live-updates"}}
  {{/* stream with .Flush */}}
{{end}}
```

These named defines are used for routing, but they are also available for ordinary template invocation.

Define names that are not routes (e.g. `navbar`) are ordinary templates invocable with `{{template "navbar" .}}`.

## Related

- [Template semantics](template-semantics.md) - execution and invocation
- [Dot context](dot-context.md) - per-request `.`
- [Design](../explanation/design.md) - why this model
