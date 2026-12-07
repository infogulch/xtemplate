# xtemplate documentation

xtemplate is a web server that turns a directory of Go templates into a web application.

See [glossary](reference/glossary.md) for terminology used throughout.

### Tutorials

- [Getting started](tutorial/getting-started.md) - build your first xtemplate app

### How-to guides

- [Custom build](how-to/custom-build.md) - drivers, embed, FuncMaps, plugins
- [Create a custom plugin](how-to/create-a-plugin.md)
- [Add authentication with caddy-security](how-to/auth-caddy-security.md)
- [Add ReBAC authorization with `dotauthz`](how-to/authorization.md)
- [Set up your development environment](how-to/dev-environment.md) - live reload loop, Tree-sitter highlighting, editor diagnostics
- [Patterns](how-to/patterns.md) - recommended patterns and common pitfalls for real xtemplate apps (SQLite queries, inline `{{block}}` partials, live SSE, `html/template` gotchas)
- [Test template apps](how-to/test-template-apps.md)

### Reference

- [Glossary](reference/glossary.md) - bounded context / terminology
- [Deployment modes](reference/deployment-modes.md) - Docker, CLI (plain/watchfs/git), Caddy, library
- [CLI reference](reference/cli.md)
- [Configuration](reference/configuration.md)
- [Instance loading](reference/instance-loading.md)
- [Template semantics](reference/template-semantics.md)
- [Dot context](reference/dot-context.md)
- [Template functions](reference/functions.md)
- Core plugins: [`sql`](reference/plugins/sql.md) · [`fs`](reference/plugins/fs.md) · [`flags`](reference/plugins/flags.md) · [`bus`](reference/plugins/bus.md) · [`nats`](reference/plugins/nats.md) · [`smtp`](reference/plugins/smtp.md) · [`authz`](reference/plugins/authz.md)

### Explanation

- [Design](explanation/design.md)
- [Project history](explanation/history.md)

## Development

- [Contributing guide](contributing.md)

### Architecture decision records

Architecturally relevant decisions with rationale and consequences. See [ADR](https://adr.github.io/).

1. [Global init registry for plugins](adr/0001-global-init-registry-for-plugins.md)
2. [Uniform excludable plugins](adr/0002-uniform-excludable-plugins.md)
3. [Caddyfile plugin and controller dispatch via caddy module registry](adr/0003-caddyfile-plugin-dispatch-via-caddy-module-registry.md)
4. [Reload swaps a new immutable instance](adr/0004-reload-swaps-a-new-immutable-instance.md)
5. [Buffered vs flushing handlers](adr/0005-buffered-vs-flushing-handlers.md)
6. [Reflection-assembled dot context](adr/0006-reflection-assembled-dot-context.md)
7. [Server controllers](adr/0007-server-controller.md)
