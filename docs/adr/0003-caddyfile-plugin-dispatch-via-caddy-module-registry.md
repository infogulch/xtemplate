---
status: accepted
---

# Caddyfile plugin and controller dispatch via Caddy’s module registry

Caddyfile `plugin <type> [<field>] { }` and `controller <type> { }` are JSON adapters only. Modules under `xtemplate.plugins.*` / `xtemplate.controllers.*` implement `CaddyfileBlockParser` (formerly `CaddyfileProvider`). Dispatch looks up the module by type, asserts the interface, invokes `ParseCaddyfile`, then injects reserved keys (`type`/`name` for plugins; `type` for controllers) into `PluginsRaw` / `ControllerRaw`. This is separate from the plugin/controller type registries (ADR-0001, ADR-0007) and doesn't force Caddy into those packages (ADR-0002).

## Considered options

- **`ParseBlock` on `Plugin` in the plugin package.** Rejected: couples every plugin to Caddy.
- **Core `BlockParser` hiding Caddy helpers.** Rejected: Caddyfile concepts leak into `xtemplate`; authors lose real `httpcaddyfile.Helper` APIs.
- **Separate Caddy-side register map.** Rejected: prefer Caddy’s module registry (same pattern as `xtemplate.funcs.*`).

## Consequences

- Only `plugins/*/caddyfile` packages import Caddy; `plugins/<type>` stays Caddy-free.
- `caddy/standard` blank-imports caddyfile packages for the default set for one-`--with` builds.
- Injected `"type"` / `"name"` must not appear in parser output (parse error).
- Core plugins' Caddyfile config options are a curated subset of JSON; the complete config surface is available via JSON / Go API.
