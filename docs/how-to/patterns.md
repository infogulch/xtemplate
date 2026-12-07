# Patterns

Recommended patterns and pitfalls to avoid when writing xtemplate apps with core plugins ([`sql`](../reference/plugins/sql.md), [`fs`](../reference/plugins/fs.md), [`bus`](../reference/plugins/bus.md)), static files, and hypermedia frontends such as HTMX.

## Template composition

### Define reusable partials inline with `{{block}}`

Define swappable fragments inline on the page that renders them with `{{block "name" arg}}...{{end}}` instead of parking them in a separate `.helpers.html` file. `block` registers `"name"` globally and renders it in place, so pages read top-to-bottom while other routes still call `{{template "name" ...}}`:

```html
<!-- templates/items/{id}.html -->
{{block "item-description" (dict "Dot" . "Item" $item "Edit" false)}}
  <section id="description">{{.Item.description}}</section>
{{end}}

{{define "POST /items/{id}/description"}}
  {{- $_ := .DB.Exec `UPDATE items SET description = ? WHERE id = ?` (.Req.FormValue "description") (.Req.PathValue "id") -}}
  {{- $item := .DB.QueryRow `SELECT * FROM item_details WHERE id = ?` (.Req.PathValue "id") -}}
  {{template "item-description" (dict "Dot" . "Item" $item "Edit" false)}}
{{end}}
```

### Pass inputs via `dict`; reserve `.Vars` for out-params; prefer `{{template}}` over `.X.Template`

Reserve [`.Vars`](../reference/dot-context.md#request-scratch-in-vars) for subroutines that need out-params (like a `load-item` helper that aborts `404` or calls `.Vars.Set "item" $row`). Pass partial inputs explicitly via `(dict "Dot" . "Item" $item ...)` rather than mutating `.Vars` as a global scratchpad.

Prefer `{{template "name" ...}}` over `.X.Template`: it streams directly without allocating a string and works inside `dict`-parameterized helpers (relative-path rewriting only applies to direct `.X.Template` / `$.X.Template`, not `$d.X.Template`). Use `.X.Template` only when you need rendered HTML as a string:

- **Discarding an already-written buffer** via `.Resp.RespondWith` (if nothing has been written yet, use `{{template ...}}` + `.Resp.ReturnStatus`).
- **Passing HTML to another plugin** (e.g. `.Email.Send` or `.Bus.Publish`).
- **Catching render errors** with `try .X "Template" ...`.

## SQLite and data

### Split read and write pools for SQLite WAL concurrency

Under concurrent writes, two SQLite WAL connections that start `BEGIN DEFERRED` with a `SELECT` and upgrade to `UPDATE` fail immediately with `SQLITE_BUSY` (ignoring `busy_timeout`). Declare two `sql` plugins: a single-connection `BEGIN IMMEDIATE` writer (`DB`) that serializes writes cleanly in Go's pool, and an unlimited read-only pool (`RDB`) for concurrent reads:

```Caddyfile
plugin sql DB {
	driver         sqlite3
	connstr        "file:./app.sqlite?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)"
	max_open_conns 1
}

plugin sql RDB {
	driver  sqlite3
	connstr "file:./app.sqlite?_pragma=busy_timeout(5000)&_pragma=query_only(ON)"
}
```

- Declare `DB` before `RDB` and use `_pragma=query_only(ON)` (not `mode=ro`) so `DB` creates the database and enables `WAL` on first boot before `RDB` opens.
- On write routes (`POST`/`DELETE`), keep all pre-commit reads on `.DB` and call `{{$_ := .DB.Commit}}` before rendering any partial that queries `.RDB`—querying `.RDB` before `.DB.Commit` opens a read transaction pinned to the pre-write WAL snapshot, so later `.RDB` reads in the same request will not see the write.

### Capture inserted IDs with `INSERT ... RETURNING`

Use `RETURNING id` with `.DB.QueryVal` instead of `Exec` + `last_insert_rowid()`:

```html
{{- $id := .DB.QueryVal `INSERT INTO tasks (title) VALUES (?) RETURNING id` $title -}}
```

### Convert blank form inputs to `NULL` for optional foreign keys

Unset form fields submit `""`, which violates nullable `INTEGER REFERENCES` foreign keys. Convert blanks inside SQL with `NULLIF`:

```html
{{- $id := .DB.QueryVal `
  INSERT INTO tasks (title, parent_id) VALUES (?, CAST(NULLIF(?, '') AS INTEGER)) RETURNING id
` (.Req.FormValue "title") (.Req.FormValue "parent_id") -}}
```

### Filter nullable parents and optional params with numbered SQL params

Avoid combinatorial `if/else` SQL branches by combining SQLite `IS` (which matches `NULL`) with numbered positional parameters (`?1`, `?2`, `?3`). Never mix `?` and `?1` in the same query:

```html
{{- $items := .DB.QueryRows `
  SELECT * FROM task_summary
  WHERE parent_id IS CAST(NULLIF(?1, '') AS INTEGER)
    AND (?2 = '' OR column_id = CAST(?2 AS INTEGER))
    AND (?3 = '' OR title LIKE '%' || ?3 || '%' OR description LIKE '%' || ?3 || '%')
  ORDER BY position ASC, id ASC
` $parentID $filterCol $q | collect -}}
```

### Reorder rows atomically with `ROW_NUMBER()` CTEs

Keep manual/drag-and-drop ordering gapless in one SQL statement inside `dotsql`'s per-request transaction:

```html
{{- $_ := .DB.Exec `
  WITH ordered AS (
    SELECT id, ROW_NUMBER() OVER (ORDER BY position ASC, id ASC) - 1 AS rn
    FROM tasks WHERE parent_id IS ?1 AND column_id = ?2 AND id != ?3
  )
  UPDATE tasks
  SET position = (SELECT CASE WHEN rn < ?4 THEN rn ELSE rn + 1 END FROM ordered WHERE ordered.id = tasks.id)
  WHERE id IN (SELECT id FROM ordered)
` $item.parent_id $newColID $item.id $targetPos -}}
{{- $_ := .DB.Exec `UPDATE tasks SET column_id = ?, position = ? WHERE id = ?` $newColID $targetPos $item.id -}}
```

### Put joins, aggregations, and tree queries in SQLite views

Define views alongside your schema in an `INIT` template (which runs in deterministic file/declaration order) so routes query a flat table shape; use inline `WITH RECURSIVE` CTEs for per-item trees like breadcrumbs:

```html
{{define "INIT 02-views"}}
  {{- $_ := .DB.Exec `
    CREATE VIEW IF NOT EXISTS task_summary AS
    SELECT t.id, t.title, t.column_id,
           (SELECT count(*) FROM tasks c WHERE c.parent_id = t.id) AS child_count
    FROM tasks t
  ` -}}
{{end}}
```

### Materialize `QueryRows` with `collect` only when you need a slice

`.DB.QueryRows` returns a single-pass `iter.Seq`. Pipe through [`collect`](../reference/functions.md#xtemplate-functions) only when you need `len`, indexing, `toJSON`, or multiple passes; leave single-pass `{{range}}` loops uncollected and never `collect` infinite streams (`.Bus.Subscribe`, `.Flush.Repeat 0`):

```html
{{$cols := .DB.QueryRows `SELECT id, name FROM columns ORDER BY pos` | collect}}
<p>{{len $cols}} columns</p>
<nav>{{range $cols}}<a href="#col-{{.id}}">{{.name}}</a>{{end}}</nav>
<main>{{range $cols}}<section id="col-{{.id}}">{{.name}}</section>{{end}}</main>
```

## HTMX and live updates

### Serve both HTMX and plain HTML with `HX-Request` and `<hx-partial>`

Return a morphed partial plus an out-of-band `<hx-partial>` toast on HTMX requests, and a `303 See Other` redirect for plain form submissions:

```html
{{define "POST /tasks"}}
  {{- $title := .Req.FormValue "title" | trim -}}
  {{- $_ := .DB.Exec `INSERT INTO tasks (title) VALUES (?)` $title -}}
  {{- if eq (.Req.Header.Get "HX-Request") "true" -}}
    {{template "task-list" .}}
    <hx-partial hx-target="#toasts" hx-swap="beforeend"><div class="toast">Created "{{$title}}"</div></hx-partial>
  {{- else -}}
    {{.Resp.AddHeader "Location" "/"}}{{.Resp.RespondWith 303 ""}}
  {{- end -}}
{{end}}
```

### Return `4xx` HTML partials for validation errors

Render an error partial and finish with `.Resp.ReturnStatus` (or `.Resp.SetStatus` + `{{return}}`). Any buffered status `>= 400` automatically rolls back uncommitted `dotsql` transactions (call `.DB.Commit` first if you must persist something before failing):

```html
{{define "POST /tasks/{id}"}}
  {{- $title := .Req.FormValue "title" | trim -}}
  {{- if eq $title "" -}}<p role="alert">Title cannot be empty.</p>{{.Resp.ReturnStatus 422}}{{- end -}}
  {{- $_ := .DB.Exec `UPDATE tasks SET title = ? WHERE id = ?` $title (.Req.PathValue "id") -}}
  {{template "task-card" .}}
{{end}}
```

### Broadcast live updates with `dotbus` and HTMX 4 `hx-sse`

Always commit before publishing (`{{$_ := .DB.Commit}}` then `.Bus.Publish`) so subscribers immediately see the write. SSE routes flush `200 text/event-stream` headers automatically before template execution. Choose between two delivery styles depending on whether tabs hold client-side state:

**Direct HTML push (1 hop, no `hx-trigger` wiring):** render the fragment per subscriber with `$.X.Template` inside `{{range}}` so each tab gets its own `.Authz` view, and send an **unnamed** SSE event (`""`) so HTMX 4 `hx-sse` swaps `<hx-partial>` directly. `dotsql` runs in autocommit mode on SSE routes, so each iteration reads fresh committed data without pinning a transaction:

```html
{{define "SSE /events"}}
  {{- range .Bus.Subscribe "board:root" -}}
    {{- $.Flush.SendSSE "" ($.X.Template "board-partial" $) -}}
  {{- end -}}
{{end}}
```

**Named event + `hx-trigger` (preserves client filters/edits & debounces bursts):** publish a bare event name (`"board"`, `"comments"`) and let each section re-fetch itself with `hx-include` and `delay:`—zero custom `EventSource` JS and no `.DB` queries inside SSE handlers:

```html
{{define "SSE /events"}}
  {{- range .Bus.Subscribe "board:root" -}}{{$.Flush.SendSSE . "1"}}{{- end -}}
{{end}}
```

```html
<body hx-sse:connect="/events" hx-swap="none">
  <section id="board" hx-get="/board" hx-include="find .board-filter"
           hx-trigger="board from:body delay:120ms" hx-target="#board" hx-swap="outerMorph">...</section>
</body>
```

### Auto-reload browser tabs on instance swap

Block an SSE handler on [`.Flush.WaitForServerStop`](../reference/dot-context.md#streaming-control-in-flush) so open tabs reload automatically whenever xtemplate swaps in a new instance:

```html
{{- define "SSE /reload"}}{{.Flush.WaitForServerStop}}{{.Flush.SendSSE "" "reload"}}{{end}}
<script>new EventSource("/reload").onmessage = () => location.reload()</script>
```

## Files and static assets

### Render Markdown files with YAML/TOML front matter

Read via [`dotfs`](../reference/plugins/fs.md) and parse front matter + HTML body in one call with [`markdown`](../reference/functions.md#xtemplate-functions) (wrap `.Body` in `sanitizeHtml "ugc"` for untrusted input):

```html
{{with markdown (.FS.Read "posts/hello.md")}}<h1>{{.Meta.title}}</h1>{{.Body}}{{end}}
```

### Cache-bust static assets with Subresource Integrity

`.X.StaticFileHash` returns a [static file](../reference/instance-loading.md#static-files)'s SRI content hash—pass it in `?hash=` to enable long-lived `Cache-Control` caching and in `integrity=` for Subresource Integrity:

```html
{{- with .X.StaticFileHash "/assets/reset.css"}}
<link rel="stylesheet" href="/assets/reset.css?hash={{.}}" integrity="{{.}}">
{{- end}}
```

## Go `html/template` pitfalls

- **Dot shadowing:** Inside `range` or `with`, `.` changes to the current value; use `$` (`$.DB`, `$.Req`, `$.Vars`, `$.Resp`) to reach root dot fields.
- **Eager `and` / `or`:** Go evaluates every argument before checking truthiness—`{{if and $row (eq $row.status "done")}}` evaluates `$row.status` when `$row` is `nil`. Nest `{{if}}` or use `{{with $row}}`.
- **Type-sensitive `eq`:** SQLite integers scan as `int64`, `.Req.FormValue`/`.Req.PathValue` return `string`, and template literals are `int`. Normalize with `toInt64` (numeric) or `printf "%v"` (IDs): `{{if eq (printf "%v" .id) $selectedID}}`.

## Related

- [Template semantics](../reference/template-semantics.md)
- [Template functions](../reference/functions.md)
- [Plugin: `sql`](../reference/plugins/sql.md)
- [Plugin: `fs`](../reference/plugins/fs.md)
- [Plugin: `bus`](../reference/plugins/bus.md)
- [How to test template apps](test-template-apps.md)
