# Plugin: `authz`

Package: [`plugins/dotauthz`](https://pkg.go.dev/github.com/infogulch/xtemplate/plugins/dotauthz) · Plugin type: `"authz"` · Caddyfile module: `xtemplate.plugins.authz` · Meta key: `"authz"`

Zero-dependency, fail-closed ReBAC authorization provider. Combines HTTP middleware enforcement (before templates, SSE, static files, or custom handlers run), build-time `{{meta "authz" ...}}` policy parsing and route coverage verification, and `.Authz` template helpers that share one compiled Go 1.22+ `http.ServeMux` rule table.

For a task-oriented setup walkthrough, see [How to add ReBAC authorization](../../how-to/authorization.md).

## Capabilities

`DotProvider`, `Middleware`, `MetaHandler`, `Initializer`, `Closer`, `Documenter`.

## Configuration (ops-only)

Operational settings live in JSON, Caddyfile, or Go config; authorization policy (route rules, public paths, role hierarchy) lives in templates via `{{meta "authz" ...}}`.

| JSON field | Caddyfile key | Type | Default | Notes |
|---|---|---|---|---|
| `name` | `<field>` token | `string` | *(required)* | Exported dot field name (e.g. `"Authz"` → `.Authz`). |
| `user_header` | `user_header` | `string` | `"X-Remote-User"` | HTTP header carrying the authenticated user ID. Trusted only when `r.RemoteAddr` matches `trusted_proxies`; duplicate header lines fail closed (treated as anonymous). |
| `roles_header` | `roles_header` | `string` | `""` | Optional HTTP header carrying comma-separated role names. Trusted only when `r.RemoteAddr` matches `trusted_proxies`. |
| `trusted_proxies` | `trusted_proxies <ip/cidr...>` | `[]string` | `nil` | Proxy IP addresses or CIDR prefixes whose identity headers are trusted (e.g. `"127.0.0.1"`, `"::1"`, `"10.0.0.0/8"`). Empty means **no proxy is trusted** (all requests are anonymous). |
| `user_roles` | `user_roles <user> <role...>` (repeatable) | `map[string][]string` | `nil` | Static per-deployment user-to-role assignments (e.g. bootstrap admins when the upstream proxy only sends a user header). |
| `driver` | `driver` | `string` | `""` | `database/sql` driver name for `query` / `role_query` checks (ignored when Go `DB` is set). |
| `connstr` | `connstr` | `string` | `""` | SQL connection string (both `driver` and `connstr` are required together when configuring SQL). |
| *(Go only)* `DB` | — | `*sql.DB` | `nil` | Injected SQL pool (not closed by `Close`). |
| *(Go only)* `Check` | — | `CheckFunc` | `nil` | Optional Go hook `func(context.Context, CheckRequest) (bool, error)` invoked **only** on rules that explicitly declare `"check"` (after any static `"allow"` / SQL checks on that rule did not already grant access). |

> [!WARNING]
> When `trusted_proxies` is non-empty, your upstream reverse proxy **must** strip or overwrite incoming `user_header` and `roles_header` headers from untrusted clients on every forwarded request; otherwise a client connecting *through* that trusted proxy could inject forged identity headers.

### JSON

```json
{
  "type": "authz",
  "name": "Authz",
  "user_header": "X-Remote-User",
  "trusted_proxies": ["127.0.0.1", "::1"],
  "user_roles": {
    "alice": ["admin"],
    "bob": ["member"]
  },
  "driver": "sqlite3",
  "connstr": "file:./app.sqlite?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
}
```

### Caddyfile

```Caddyfile
plugin authz Authz {
	user_header     X-Remote-User
	trusted_proxies 127.0.0.1 ::1
	user_roles      alice admin
	user_roles      bob member
	driver          sqlite3
	connstr         file:./app.sqlite
}
```

### Go

```go
dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
	Name:           "Authz",
	TrustedProxies: []string{"127.0.0.1", "::1"},
	DB:             db,
})
```

## Policy directives (`{{meta "authz" ...}}`)

Rules live at the top level of route templates (file-based or `{{define "METHOD /path"}}`) and hidden template files (such as `templates/.authz.html`). Each string argument is parsed as `"<verb> <rest>"` via `strings.Cut(arg, " ")`, preserving SQL spaces verbatim. Multiple `{{meta "authz" ...}}` calls on the same route accumulate into one rule.

| Clause | Allowed in | Meaning |
|---|---|---|
| `"public"` | route or after `"pattern"` | Allow all requests including anonymous. Cannot be combined with other clauses. |
| `"public <pattern>"` | hidden file | Shorthand public rule for a Go 1.22+ `ServeMux` pattern (e.g. `"public GET /assets/"`). |
| `"authenticated"` | route or after `"pattern"` | Allow any authenticated (non-empty) user. Cannot be combined with other clauses. |
| `"authenticated <pattern>"` | hidden file | Shorthand authenticated rule (e.g. `"authenticated /"` as a catch-all). |
| `"deny"` | route or after `"pattern"` | Always deny (`401` anonymous, `403` authenticated) while satisfying route coverage. Cannot be combined with other clauses. |
| `"deny <pattern>"` | hidden file | Shorthand explicit deny rule. |
| `"check"` / `"check <pattern>"` | route / hidden file | Opt this rule into calling `DotAuthzConfig.Check` (evaluated only on rules that explicitly declare `"check"`, after any `"allow"` / SQL clauses on the same rule; build fails if `Check` is `nil`). |
| `"role <parent> <child...>"` | hidden file only | Transitive role hierarchy (`parent` implies `child...`; cycle-safe). |
| `"pattern <mux-pattern>"` | hidden file only | Target `ServeMux` pattern for subsequent clauses in the same `{{meta "authz" ...}}` call. |
| `"allow <roles...>"` | route or after `"pattern"` | Grant access if the user holds any listed role (expanded through the role hierarchy). |
| `"query <sql>"` | route or after `"pattern"` | SQL existence/ownership check evaluated when static roles did not already allow. Access is granted if a row is returned with a truthy first column (`true`, non-zero number, non-empty string other than `"0"`/`"false"`). |
| `"role_query <sql>"` | route or after `"pattern"` | SQL query returning resource-scoped role name(s), expanded through the role hierarchy and matched against `"allow"`. Requires `"allow"`. |
| `"params <names...>"` | with `query` / `role_query` | Positional SQL argument sources: `"user"`, `"method"`, `"path"`, or any `{wildcard}` present in the route pattern. Defaults to `["user"]` followed by pattern wildcards in order. |

## Route coverage and enforcement

- **Build-time coverage (`HandleMeta`):** runs before `Init` and during offline `xtemplate check`. Verifies every registered route (templates, SSE, static files, and `WithHandler`) is 100% covered by compiled rules on `dotauthz`'s internal `ServeMux` (checking methods, hosts, wildcards, and all depths of subtrees / `{path...}`). Uncovered routes fail the build.
- **No implicit `default` option:** use standard `ServeMux` catch-all patterns in `.authz.html` when you want an explicit default (e.g. `{{meta "authz" "authenticated /"}}` or `{{meta "authz" "public GET /"}}`).
- **Runtime statuses:** `Wrap` runs before routing (including before SSE headers open and before static files serve). Denial returns `401 Unauthorized` for anonymous requests and `403 Forbidden` for authenticated users; SQL or `CheckFunc` errors fail closed with `500 Internal Server Error`.

## Template API (`*dotauthz.DotAuthz`)

| Field / Method | Signature | Behavior |
|---|---|---|
| `User` | `string` | Authenticated user ID, or `""` if anonymous / untrusted proxy. |
| `Roles` | `[]string` | Sorted effective static roles (from `roles_header` + `user_roles`, expanded through the role hierarchy). |
| `HasRole` | `(role string) bool` | Reports whether `role` is in `Roles`. |
| `Can` | `(method, path string) (bool, error)` | Evaluates the exact same rule table, role hierarchy, SQL queries, and `CheckFunc` as the HTTP middleware for `(method, path)` on the current request's host. |
| `Require` | `(method, path string) (string, error)` | Calls `Can(method, path)`; returns `""` on allow or `xtemplate.StatusError` (`401` / `403`) on denial. |

## Transaction visibility note

Because `dotauthz` queries its own `*sql.DB` connection while [`sql`](sql.md) runs inside an uncommitted per-request transaction until `Finalize`, a template that inserts a row with `.DB.Exec` and immediately checks `.Authz.Can` against that new row must call `{{$_ := .DB.Commit}}` first.

## Example

```html
{{/* templates/.authz.html */}}
{{- meta "authz"
  "role admin member"
  "public GET /assets/"
-}}
```

```html
{{/* templates/index.html */}}
{{- meta "authz" "public" -}}

{{define "DELETE /notes/{id}"}}
{{- meta "authz"
  "allow admin"
  "query SELECT 1 FROM notes WHERE id = ? AND owner = ?"
  "params id user"
-}}
{{$_ := .DB.Exec "DELETE FROM notes WHERE id = ?" (.Req.PathValue "id")}}
{{template "note-list" .}}
{{end}}
```

Complete app: [`examples/authz`](../../../examples/authz/).
