# xtemplate

<!-- symlinked /AGENTS.md → /README.md -->

**Hypermedia web apps from a directory of Go templates.**

xtemplate is a Go server that treats templates as handlers: file-based routing, a request-scoped dot context, and first-class static files; no separate application layer.

```html
<!-- contacts.html  →  GET /contacts (SQL plugin configured as .DB) -->
<ul>
  {{range .DB.QueryRows `SELECT id, name FROM contacts`}}
  <li><a href="/contacts/{{.id}}">{{.name}}</a></li>
  {{end}}
</ul>
```

```html
<!-- contacts/{id}.html  →  GET /contacts/{id} -->
{{$id := .Req.PathValue "id"}}
{{$c := .DB.QueryRow `SELECT id, name, phone, email FROM contacts WHERE id = ?` $id}}
<form method="POST">
  <input name="name"  value="{{$c.name}}">
  <input name="phone" value="{{$c.phone}}">
  <input name="email" value="{{$c.email}}">
  <button>Update</button>
</form>

{{define "POST /contacts/{id}"}}
{{$_ := .DB.Exec `UPDATE contacts SET name=?, phone=?, email=? WHERE id = ?`
    (.Req.FormValue "name") (.Req.FormValue "phone")
    (.Req.FormValue "email") (.Req.PathValue "id")}}
{{template "/contacts/{id}.html" .}}
{{end}}
```

No route table, no handler functions. One file for the index. One file for the form and the update. Path parameters, form values, raw request bodies, and SQL all hang off the [dot context](docs/reference/dot-context.md).

**Work directly with the web's primitives: paths, requests, HTML responses, and backing data. Templates are expressive enough; they don't need to be wrapped in a framework to make an app.** [Design](docs/explanation/design.md)

## Highlights

- **File-based routing** — `admin/settings.html` serves `GET /admin/settings`; `index.html` serves the directory. [Template semantics](docs/reference/template-semantics.md)
- **Any method and pattern** — `{{define "DELETE /contact/{id}"}}` is a route. [Instance loading](docs/reference/instance-loading.md)
- **Loads once, reloads live** — parse at startup; swap an immutable instance on change. [Design](docs/explanation/design.md)
- **Extensible dot context** — per-request `.Req`, `.Resp`/`.Flush`, and `.Vars`, plus optional core plugins for transactional SQL (SQLite built in), filesystem, flags, in-process pub/sub, NATS, SMTP, and route/row-level `authz`—or bring your own in Go. [Dot context](docs/reference/dot-context.md) · [Custom plugins](docs/how-to/create-a-plugin.md)
- **Safe by default** — `html/template` escaping and default cross-origin/CSRF protection, with optional sanitize / trust helpers. [Functions](docs/reference/functions.md)
- **Static checks & editor LSP** — `xtemplate check` validates routes, template targets, `.` / `$` field/method chains, and plugin metadata offline; `xtemplate lsp` brings live diagnostics, completions, hover docs, and go-to-definition to your editor. [Dev environment](docs/how-to/dev-environment.md) · [Testing](docs/how-to/test-template-apps.md)
- **Optimal static files** — content hashes, SRI, precompressed encodings, and long-lived caching. [Instance loading](docs/reference/instance-loading.md#static-files)
- **SSE** — `{{define "SSE /path"}}` for streaming live updates. [Dot context # Flush](docs/reference/dot-context.md#streaming-control-in-flush)
- **Small, embeddable Go core** — under 5,000 lines of standard Go built on `net/http` and `html/template`; run as a CLI, Docker container, Caddy module, or `http.Handler` library. [Design](docs/explanation/design.md) · [Deployment modes](docs/reference/deployment-modes.md)

## Patterns

Handle a missing database row cleanly by [replacing the buffered response](docs/reference/dot-context.md#replace-the-response-with-respondwith) with a rendered 404 template:

```html
{{$r := try .DB "QueryRow" `SELECT name FROM contacts WHERE id = ?` (.Req.PathValue "id")}}
{{if not $r.OK}}
  {{.Resp.RespondWith 404 (.X.Template "/shared/.404.html" .)}}
{{end}}
<h1>{{$r.Value.name}}</h1>
```

Read a Markdown file via the [`fs` plugin](docs/reference/plugins/fs.md) and [render](docs/reference/functions.md#xtemplate-functions) its YAML/TOML front matter and HTML body in one pass:

```html
{{with markdown (.FS.Read "posts/hello.md")}}
  <h1>{{.Meta.title}}</h1>
  {{.Body}}
{{end}}
```

Cache-bust [static assets](docs/reference/instance-loading.md#static-files) and emit Subresource Integrity attributes from the file's content hash:

```html
{{- with $hash := .X.StaticFileHash "/assets/reset.css"}}
<link rel="stylesheet" href="/assets/reset.css?hash={{$hash}}" integrity="{{$hash}}">
{{- end}}
```

Reload open browser tabs automatically via [SSE](docs/reference/dot-context.md#streaming-control-in-flush) when the server swaps in a new instance:

```html
{{- define "SSE /reload"}}{{.Flush.WaitForServerStop}}{{.Flush.SendSSE "" "reload"}}{{end}}
<script>new EventSource("/reload").onmessage = () => location.reload()</script>
```

More complete apps: [`examples/`](examples/).

## Use cases

xtemplate is great for powering internal tools, admin dashboards, SQLite-backed hypermedia apps, and rapid git-synced prototypes where a single binary with zero build step and live reload beats full-stack ceremony. It is not a great fit for rich client-side SPAs or large multi-team Go services with heavy domain logic, though you might get a bit farther if you move complex logic into a [custom Go plugin](docs/how-to/create-a-plugin.md). See [Design # When to use xtemplate](docs/explanation/design.md#when-to-use-xtemplate) for more on the tradeoffs.

## Quick start

| If you want… | Start here |
|---|---|
| Step-by-step first app | [Getting started tutorial](docs/tutorial/getting-started.md) |
| Zero setup container | [Docker](docs/reference/deployment-modes.md#docker) |
| Local templates + live reload | [CLI](docs/reference/deployment-modes.md#install--build-cli) · [CLI flags](docs/reference/cli.md) |
| Templates from a Git remote | [CLI `--controller-type git`](docs/reference/deployment-modes.md#controller-types-one-binary) |
| Automatic HTTPS, auth, proxy | [Caddy module](docs/reference/deployment-modes.md#caddy-module) |
| Embed in your Go program | [Go library](docs/reference/deployment-modes.md#go-library) |

```shell
# CLI (live reload)
go install github.com/infogulch/xtemplate/cmd/xtemplate@latest
mkdir -p templates && echo '<h1>{{.Req.URL.Path}}</h1>' > templates/index.html
xtemplate --listen :8080
# open http://localhost:8080
```

```shell
# Docker
docker run --rm -p 8080:80 \
  -v "$PWD/templates:/app/templates:ro" \
  infogulch/xtemplate:latest
```

```Caddyfile
# Caddy
:8080
xtemplate
```

## Documentation

- [Getting started](docs/tutorial/getting-started.md) — build your first app step by step
- [Template + SQLite + HTMX idioms](docs/how-to/template-app-idioms.md) — `RETURNING`, nullable FKs, views, `collect`, `4xx` partials, and `html/template` pitfalls
- [Dev environment](docs/how-to/dev-environment.md) — live reload, Tree-sitter highlighting, `xtemplate check`, and `xtemplate lsp`
- [Testing template apps](docs/how-to/test-template-apps.md) — static checks, Hurl end-to-end suites, and in-process `httptest`
- [Deployment modes](docs/reference/deployment-modes.md) — CLI, Docker, Caddy, and Go library integration
- [Full docs index](docs/README.md) — reference, core plugins, design, and ADRs

## Public users

- [infogulch/todoxt](https://github.com/infogulch/todoxt) — Todos app built with xtemplate and htmx
- [infogulch/rssxt](https://github.com/infogulch/rssxt) — RSS reader

## Contributing

Contributors and coding agents: read [CONTRIBUTING.md](CONTRIBUTING.md) (repo map, invariants, dev setup), [CONTEXT.md](CONTEXT.md) (canonical domain glossary), and [docs/adr/](docs/adr/) before making code changes.

- **Verify changes:** Run `mise ci` before finishing (and `go generate ./...` whenever changing exported methods or doc comments on built-in dot types, `xtemplateFuncs`, or core plugins).
- **Docs style:** Do not hard-wrap Markdown prose (one paragraph or list item per line); keep the glossary and ADRs in sync with domain or architectural changes.
- **Git & PRs:** Keep commits small, atomic, and signed (`git commit -S` / `git rebase -S`). PRs merge into `master` via merge commits (not squashed), so squash fixups before merging.
