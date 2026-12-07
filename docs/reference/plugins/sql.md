# Plugin: `sql`

Package: [`plugins/dotsql`](https://pkg.go.dev/github.com/infogulch/xtemplate/plugins/dotsql) · Plugin type: `"sql"` · Caddyfile module: `xtemplate.plugins.sql`

Exposes a per-request SQL handle with automatic transaction management to templates.

## Capabilities

`DotProvider`, `Initializer`, `Finalizer`, `Closer`, `Documenter`.

## Configuration

| JSON field | Caddyfile key | Type | Default | Notes |
|---|---|---|---|---|
| `name` | `<field>` token | `string` | *(required)* | Exported dot field name (e.g. `"DB"` → `.DB`). |
| `driver` | `driver` | `string` | `""` | Registered `database/sql` driver name (e.g. `"sqlite3"`). Standard builds include `sqlite3` (`ncruces/go-sqlite3`); other drivers require a [custom build](../../how-to/custom-build.md). |
| `connstr` | `connstr` | `string` | `""` | Driver-specific connection string / DSN. |
| `max_open_conns` | `max_open_conns` | `int` | `0` | Passed to `(*sql.DB).SetMaxOpenConns` (`0` = unlimited; negative values error). |
| *(Go only)* `DB` | — | `*sql.DB` | `nil` | Pre-opened connection pool (not closed when the instance retires). |
| *(Go only)* `TxOptions` | — | `*sql.TxOptions` | `nil` | Optional isolation level and read-only flag passed to `BeginTx`. |

### JSON

```json
{
  "type": "sql",
  "name": "DB",
  "driver": "sqlite3",
  "connstr": "file:./app.sqlite?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)",
  "max_open_conns": 1
}
```

### Caddyfile

```Caddyfile
plugin sql DB {
	driver         sqlite3
	connstr        file:./app.sqlite
	max_open_conns 1
}
```

### Go

```go
dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}) // injects an existing *sql.DB (not closed on instance retire)
```

## Template API (`*dotsql.DotSQL`)

| Method | Signature | Behavior |
|---|---|---|
| `QueryRows` | `(query string, params ...any) (iter.Seq[map[string]any], error)` | Lazily streams result rows as `map[string]any` for `{{range}}`; only one row is held in memory at a time. Pipe through [`collect`](../functions.md#xtemplate-functions) when you need `len`, indexing, or multiple passes. Scan errors abort template execution. |
| `QueryRow` | `(query string, params ...any) (map[string]any, error)` | Returns a single row as `map[string]any`. Errors if the query returns 0 or more than 1 row. |
| `QueryVal` | `(query string, params ...any) (any, error)` | Returns a single scalar cell. Errors unless the query returns exactly 1 row and 1 column. |
| `Exec` | `(query string, params ...any) (sql.Result, error)` | Executes a statement (`INSERT`, `UPDATE`, `DELETE`, DDL) and returns `sql.Result`. |
| `Commit` | `() (string, error)` | Commits the current request transaction early and returns `""`. |
| `Rollback` | `() (string, error)` | Rolls back the current request transaction early and returns `""`. |

## Transaction lifecycle and notes

- On buffered routes (`GET`, `POST`, …, `INIT`), a request transaction (`BeginTx`) is opened lazily on the first `Query*` or `Exec` call, not on requests that never touch `.DB`.
- On flushing/SSE routes ([`xtemplate.IsFlushing`](https://pkg.go.dev/github.com/infogulch/xtemplate#IsFlushing)), `.DB` runs each statement directly in autocommit mode without opening a request transaction, so long-lived streams always read fresh committed snapshots and never pin connections or SQLite WAL checkpoints across events (`Commit` / `Rollback` are no-ops).
- When buffered template execution finishes without error and the HTTP status is `< 400`, `Finalizer` commits any open transaction automatically. On template error **or** when a buffered handler responds with HTTP status `>= 400` (via `.Resp.SetStatus`, `.Resp.ReturnStatus`, or `.Resp.RespondWith`), `Finalizer` rolls back any uncommitted transaction automatically. Call `{{$_ := .DB.Commit}}` explicitly before setting a `>= 400` status if you intentionally want writes (such as audit log rows) to persist on an error response.
- If a buffered handler inserts or updates a row via `.DB` and another plugin on a separate connection (such as [`authz`](authz.md) `.Authz.Can`) or an SSE subscriber notified via [`bus`](bus.md) `.Bus.Publish` must read that row immediately, call `{{$_ := .DB.Commit}}` first.
- Use `try .DB "QueryRow" ...` when a missing row should render a `404` via `.Resp.RespondWith` instead of aborting with `500`.
- `Init` calls `db.PingContext(ctx)` and fails instance load if the database is unreachable. `Close` closes pools opened via `driver`/`connstr` but leaves Go-injected `DB` handles open.

## Example

```html
{{define "INIT contacts-setup"}}
{{$_ := .DB.Exec `CREATE TABLE IF NOT EXISTS contacts (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`}}
{{end}}

<ul>
  {{range .DB.QueryRows `SELECT id, name FROM contacts ORDER BY name`}}
  <li><a href="/contacts/{{.id}}">{{.name}}</a></li>
  {{end}}
</ul>
```

Complete app: [`examples/contacts`](../../../examples/contacts/).
