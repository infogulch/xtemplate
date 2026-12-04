# Template + SQLite + HTMX idioms

Practical patterns for building server-rendered web applications with xtemplate templates, [`dotsql`](../reference/plugins/sql.md) (SQLite), and hypermedia frontends such as HTMX.

## Capture an inserted row ID with `INSERT ... RETURNING`

Use SQLite's `RETURNING` clause with `.DB.QueryVal` to insert a row and receive its generated ID in a single statement instead of calling `Exec` followed by `last_insert_rowid()`:

```html
{{define "POST /tasks"}}
  {{- $title := .Req.FormValue "title" | trim -}}
  {{- if eq $title "" -}}
    {{.Resp.RespondWith 422 (.X.Template "./.form-error.html" (dict "Error" "Title is required"))}}
  {{- end -}}
  {{- $id := .DB.QueryVal `INSERT INTO tasks (title) VALUES (?) RETURNING id` $title -}}
  {{.Resp.AddHeader "Location" (printf "/tasks/%v" $id)}}
  {{.Resp.RespondWith 303 ""}}
{{end}}
```

## Convert blank form inputs to `NULL` for optional foreign keys

HTML forms submit empty strings (`""`) for unset fields, and `.Req.FormValue` returns `""` when a field is missing. Passing `""` directly to a nullable `INTEGER REFERENCES ...` column fails foreign-key checks in SQLite. Convert empty strings to `NULL` inside the SQL statement with `NULLIF` and `CAST`:

```html
{{define "POST /tasks"}}
  {{- $parent := .Req.FormValue "parent_id" -}}
  {{- $id := .DB.QueryVal `
    INSERT INTO tasks (title, parent_id)
    VALUES (?, CAST(NULLIF(?, '') AS INTEGER))
    RETURNING id
  ` (.Req.FormValue "title") $parent -}}
  {{.Resp.AddHeader "Location" (printf "/tasks/%v" $id)}}
  {{.Resp.RespondWith 303 ""}}
{{end}}
```

## Put joins, aggregations, and tree queries in SQLite views

Keep templates focused on HTML rather than multi-table joins or nested subqueries. Define `CREATE VIEW IF NOT EXISTS` statements alongside your schema in an `INIT` template (remember that `INIT` templates execute in deterministic file-path and declaration order):

```html
{{define "INIT 02-views"}}
  {{- $_ := .DB.Exec `
    CREATE VIEW IF NOT EXISTS task_summary AS
    SELECT
      t.id,
      t.title,
      t.column_id,
      (SELECT count(*) FROM tasks c WHERE c.parent_id = t.id) AS child_count
    FROM tasks t
  ` -}}
{{end}}
```

Routes then query the view directly (`SELECT * FROM task_summary WHERE column_id = ?`). For hierarchical data (breadcrumbs, cycle checks, subtree counts), SQLite's `WITH RECURSIVE` CTEs work directly inside `.DB.QueryRows` or `.DB.QueryVal`.

## Materialize `QueryRows` with `collect` when you need a slice

`.DB.QueryRows` returns a single-pass `iter.Seq[map[string]any]` iterator. When a template needs `len`, indexing, or two passes over the same query result (for example, rendering column tabs and then column bodies), pipe the query through [`collect`](../reference/functions.md#xtemplate-functions):

```html
{{$cols := .DB.QueryRows `SELECT id, name FROM columns ORDER BY pos` | collect}}
<p>{{len $cols}} columns</p>
<nav>{{range $cols}}<a href="#col-{{.id}}">{{.name}}</a>{{end}}</nav>
<main>{{range $cols}}<section id="col-{{.id}}">{{.name}}</section>{{end}}</main>
```

Only `collect` finite result sets; never pass infinite streams such as `.Bus.Subscribe` or `.Flush.Repeat 0`.

## Return `4xx` HTML partials for HTMX validation errors

Buffered routes can return HTML partials with `400` or `422` status codes using `.Resp.RespondWith` (replacing the buffer) or `.Resp.SetStatus` + `{{return}}` (keeping the buffer):

```html
{{define "POST /tasks/{id}"}}
  {{- $title := .Req.FormValue "title" | trim -}}
  {{- if eq $title "" -}}
    {{.Resp.SetStatus 422}}
    <p role="alert">Title cannot be empty.</p>
    {{return}}
  {{- end -}}
  {{- $_ := .DB.Exec `UPDATE tasks SET title = ? WHERE id = ?` $title (.Req.PathValue "id") -}}
  {{template "./.task-card.html" .}}
{{end}}
```

When a buffered handler finishes with status `>= 400`, `dotsql` automatically rolls back any uncommitted transaction opened during the request (see [Plugin: `sql`](../reference/plugins/sql.md#transactions-per-request)). To persist an audit row before returning a `4xx`, call `.DB.Commit` explicitly before setting the error status.

## Watch out for Go `html/template` pitfalls

- **Dot shadowing inside `with` and `range`:** Inside a `{{range}}` or `{{with}}` block, `.` changes to the current element or value. Use `$` (`$.DB`, `$.Req`, `$.Vars`, `$.Resp`) to reach root dot fields.
- **Eager `and` / `or` evaluation:** Go's built-in `and` and `or` functions evaluate every argument before testing truthiness. Writing `{{if and $row (eq $row.status "done")}}` evaluates `$row.status` even when `$row` is `nil`. Nest `{{if}}` or use `{{with $row}}` when the second check depends on the first.
- **Type-sensitive `eq` comparisons:** SQLite integer columns scan as `int64`, route/form parameters (`.Req.PathValue`, `.Req.FormValue`) are `string`, and template integer literals like `0` are `int`. Comparing an `int64` with a `string` via `eq` returns `false` (or errors on incompatible types). Normalize both sides with `toInt64` (for numeric comparisons) or `printf "%v"` (for ID matching): `{{if eq (printf "%v" .id) $selectedID}}`.

## Related

- [Template semantics](../reference/template-semantics.md)
- [Template functions](../reference/functions.md)
- [Plugin: `sql`](../reference/plugins/sql.md)
- [How to test template apps](test-template-apps.md)
