# How to add ReBAC authorization with `dotauthz`

This guide adds fail-closed route and row-level authorization to an xtemplate app using [`plugins/dotauthz`](../reference/plugins/authz.md), keeping operational wiring in config and authorization policy colocated with routes in templates.

**Prerequisites:** an upstream reverse proxy or auth gateway (such as Caddy with [`caddy-security`](auth-caddy-security.md), Authelia, OAuth2-Proxy, or Tailscale) that authenticates users and sets an identity header like `X-Remote-User`. `dotauthz` handles **authorization** (AuthZ), not login or session management.

## 1. Configure operational settings

Add the `"authz"` provider to `config.json` (or Caddyfile) with your trusted proxy IPs/CIDRs, header names, any per-deployment bootstrap roles, and the SQLite/SQL database used for row-level checks.

```json
{
  "plugins": [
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
    },
    {
      "type": "sql",
      "name": "DB",
      "driver": "sqlite3",
      "connstr": "file:./app.sqlite?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
    }
  ]
}
```

If your reverse proxy also asserts roles (for example, OIDC groups in `X-Remote-Roles`), set `"roles_header": "X-Remote-Roles"` instead of or alongside `user_roles`. Leave `trusted_proxies` scoped tightly to your proxy's IP or subnet—requests from any other `RemoteAddr` are treated as anonymous so clients cannot spoof headers.

> [!WARNING]
> Configure your upstream reverse proxy to overwrite or strip incoming `user_header` and `roles_header` headers from external clients on every request (including unauthenticated requests) so clients reaching `xtemplate` through a trusted proxy cannot spoof identity headers.

## 2. Declare shared roles and static-asset rules in `.authz.html`

Create a hidden template file `templates/.authz.html` for policy that does not belong to a single route: your role hierarchy and static asset subtrees.

```html
{{- meta "authz"
  "role admin member"
  "public GET /assets/"
-}}
```

Here, `admin` transitively implies `member`, and every static file under `/assets/` is publicly readable. If you want an explicit catch-all default for all other routes, add a standard `ServeMux` pattern such as `"authenticated /"` (or `"public GET /"` to leave only writes requiring per-route rules). Omitting a catch-all is stricter: every new route must declare its own rule or the build fails.

## 3. Colocate authorization rules on each route

Place `{{meta "authz" ...}}` at the top level of each path template and routed `{{define}}`. Each rule inherits its enclosing route pattern automatically.

```html
{{- meta "authz" "public" -}}

{{define "GET /notes"}}
{{- meta "authz" "authenticated" -}}
{{template "note-list" .}}
{{end}}

{{define "POST /notes"}}
{{- meta "authz" "allow member" -}}
...
{{end}}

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

For `DELETE /notes/{id}`, `dotauthz` checks static roles first (`admin` is allowed immediately), then falls back to the SQL ownership query bound with the `{id}` path value and current user. To use resource-scoped roles from a membership table instead of a boolean ownership check, pair `"allow"` with `"role_query"`:

```html
{{define "POST /projects/{id}/edit"}}
{{- meta "authz"
  "allow editor"
  "role_query SELECT role FROM memberships WHERE project_id = ? AND user_id = ?"
  "params id user"
-}}
...
{{end}}
```

## 4. Keep UI controls in sync with `.Authz.Can`

Use `.Authz.Can` inside templates so forms, links, and HTMX buttons appear only when the middleware will allow the corresponding request:

```html
{{if .Authz.Can "POST" "/notes"}}
<form hx-post="/notes" hx-target="#notes" hx-swap="outerHTML">
  <input name="title" required>
  <button type="submit">Add note</button>
</form>
{{end}}

{{range .DB.QueryRows "SELECT id, title FROM notes ORDER BY id"}}
  {{$delPath := printf "/notes/%v" .id}}
  {{if $.Authz.Can "DELETE" $delPath}}
  <button hx-delete="{{$delPath}}" hx-target="#notes" hx-swap="outerHTML">Delete</button>
  {{end}}
{{end}}
```

If a route inserts a row with `.DB.Exec` and immediately re-renders a fragment that calls `.Authz.Can` on the new row, commit first so `.Authz`'s separate database connection sees the row:

```html
{{$_ := .DB.Exec "INSERT INTO notes (owner, title) VALUES (?, ?)" .Authz.User $title}}
{{$_ := .DB.Commit}}
{{template "note-list" .}}
```

## 5. Validate rules and route coverage offline

Run `xtemplate check` in CI or before committing:

```shell
xtemplate check -f config.json
```

Without opening the database or running `INIT` templates, `xtemplate check` validates all `{{meta "authz" ...}}` syntax, verifies SQL `params` names against each route's `{wildcards}`, fails closed on typos like `{{meta "athz" ...}}`, and fails if any template, SSE, static file, or custom handler route lacks an authz rule.

## Related

- [Plugin reference: `authz`](../reference/plugins/authz.md) — full config, clause, and template API reference
- [Add authentication with `caddy-security`](auth-caddy-security.md) — pairing Caddy authentication in front of xtemplate
- [Complete HTMX + SQLite demo (`examples/authz`)](../../examples/authz/)
