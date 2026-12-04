---
status: accepted
---

# Server controllers

Reload behavior was forked across adapters (`TemplatesDir` / `TemplatesFS` / `Reload`, `app/watchfs`, `app/git`, Caddy `WatchTemplatePath`). Plugins already solve optional linking + JSON + Caddyfile. Controllers use the same registry pattern so CLI and Caddy share implementations without multiple `cmd/*` and `caddy/*` packages:

- Optional config-selected **`Controller`** per Server, self-registered via `RegisterController` (`type` → ctor). JSON/Caddyfile key is `"controller"`.
- Config: `Controller` + `ControllerRaw` + per-build `TemplateFS`.
- Interface:

  ```go
  type Controller interface {
      Init(ctx context.Context, log *slog.Logger) (sticky []Option, err error)
      Start(server *Server) error
  }
  ```

  `Init` returns sticky base options. `Start` runs after sticky apply and may call `server.Reload`.
- **Sticky base** from `Init` (or `WithTemplateFS`/`WithTemplateDir`) is fixed at construction. Ephemeral Reload options apply only to that build.
- **`Server.Reload` is the only adopt path.** Nil instance → HTTP 503.
- Controllers are **Server-only**. Standalone `Instance` requires a resolved template FS.
- Built-in `os`; optional `watchfs`, `git`. In-process FS via `WithTemplateFS`.
- **`DefaultControllerType`** (core `"os"`). Binaries set it (`cmd/xtemplate`, `caddy/standard` → `"watchfs"`). Packages only register types.
- Unified CLI + Caddyfile `controller <type> { }`. Related: ADR-0001, ADR-0003, ADR-0004.

## Considered options

- **Single `Start(ctx, log, *Server) (sticky, err)`** that both returned sticky options and started background work. Rejected: sticky was applied only after return, under the construction mutex, so controllers could not call `Reload` before returning (deadlock). Splitting `Init`/`Start` makes `Reload` safe in `Start` without special casing.
- **Optional packages reassigning `DefaultControllerType` in `init`** (e.g. blank-import `watchfs` flips the process default). Rejected: registration and product default are separate concerns; only composition roots set the default.
- **Placeholder / fake template FS for “not ready”** instead of nil instance + HTTP 503. Rejected.
- **Making `Controller` a capability on `Plugin`.** Rejected: plugins are Instance-scoped (recreated fresh from a `PluginFactory` on every `Reload` so overlapping generations share no mutable state), whereas a Controller is Server-scoped (created once per Server, outlives every Instance, and drives `server.Reload`). Merging the two lifecycles into one `Plugins` bag blurs that isolation boundary and complicates `DefaultControllerType`, CLI flag binding, and `Config.Instance()` rejecting controllers.
- **Channel-based `Config.Reload`** and separate `app/git` / `app/watchfs` entrypoints instead of one controller interface shared by CLI and Caddy. Rejected.

## Consequences

- Breaking change from channel-based sources and the older public dir/FS/Reload fields; unknown JSON keys in Caddy and plugin configs are rejected.
