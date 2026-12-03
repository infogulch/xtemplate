# Provider: `sql`

Package: [`providers/dotsql`](https://pkg.go.dev/github.com/infogulch/xtemplate/providers/dotsql) · Provider type: `"sql"` · Caddyfile module: `xtemplate.providers.sql`

Exposes a per-request SQL handle with automatic transaction management to templates.

## Capabilities

`DotProvider`, `Initializer`, `Finalizer`, `Closer`, `Documenter`.

## Configuration

| JSON field | Caddyfile key | Type | Default | Notes |
|---|---|---|---|---|
| `name` | `<field>` token | `string` | *(required)* | Exported dot field name (e.g. `"DB"` → `.DB`). |
| `driver` | `driver` | `string` | `""` | Registered `database/sql` driver name (e.g. `"sqlite3"`). Standard builds include `sqlite3` (`ncruces/go-sqlite3`); other drivers require a [custom build](../../how-to/custom-build.md). |
| `connstr` | `connstr` | `string` | `""` | Driver-specific connection string / DSN. |
| `max_open_conns` | `max_open_conns` | `int` | `0` | Passed to `(*sql.DB).SetMaxOpenConns` (`0` = unlimited). |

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
provider sql DB {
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
| `QueryRows` | `(query string, params ...any) (iter.Seq[map[string]any], error)` | Lazily streams result rows as `map[string]any` for `{{range}}`; only one row is held in memory at a time. Scan errors abort template execution. |
| `QueryRow` | `(query string, params ...any) (map[string]any, error)` | Returns a single row as `map[string]any`. Errors if the query returns 0 or more than 1 row. |
| `QueryVal` | `(query string, params ...any) (any, error)` | Returns a single scalar cell. Errors unless the query returns exactly 1 row and 1 column. |
| `Exec` | `(query string, params ...any) (sql.Result, error)` | Executes a statement (`INSERT`, `UPDATE`, `DELETE`, DDL) and returns `sql.Result`. |
| `Commit` | `() (string, error)` | Commits the current request transaction early and returns `""`. |
| `Rollback` | `() (string, error)` | Rolls back the current request transaction early and returns `""`. |

## Transaction lifecycle and notes

- A request transaction (`BeginTx`) is opened lazily on the first `Query*` or `Exec` call, not on requests that never touch `.DB`.
- When template execution finishes without error, `Finalizer` commits any open transaction automatically; on error, it rolls back automatically.
- If a handler inserts or updates a row via `.DB` and another provider on a separate connection (such as [`authz`](authz.md) `.Authz.Can`) must read that row later in the same template, call `{{$_ := .DB.Commit}}` first.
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
