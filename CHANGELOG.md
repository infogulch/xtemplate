# Changelog

All notable changes to this project are documented here.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [v0.15.2] - 2026-12-07

### Added

- `xtemplate.IsFlushing(ctx)` request context helper reporting whether the active route is a flushing/SSE handler (zero-allocation flag on `requestState`). (#161)

### Changed

- `plugins/dotsql` now runs in autocommit mode on flushing/SSE routes (`xtemplate.IsFlushing(ctx)`), executing statements directly against `*sql.DB` so long-lived streams always read fresh committed snapshots and never pin connections or SQLite WAL checkpoints across events (while buffered routes keep implicit atomic per-request transactions and automatic rollback on errors or status `>= 400`). (#161)
- Consolidated and expanded `docs/how-to/template-app-idioms.md` into `docs/how-to/patterns.md`, covering inline `{{block}}` partials, `dict` vs `.Vars`, numbered SQL params (`?1`, `?2`), `ROW_NUMBER()` reordering, dual HTMX/plain-HTML mutations, `dotbus` + HTMX 4 `hx-sse` patterns, and splitting SQLite WAL read (`RDB`) and single-writer (`DB`) pools. (#160, #162)

### Fixed

- Flushed `200 OK` and `Content-Type: text/event-stream` response headers upfront in `flushingTemplateHandler` right after dot initialization (before executing streaming templates), preventing idle SSE streams from hanging on headers or timing out under `hx-sse` / reverse proxies without requiring dummy `connected` events. (#160)

## [v0.15.1] - 2026-12-06

### Changed

- `sanitizeHtml` now accepts `template.HTML` (such as `markdown`'s `.Body`) and `[]byte` in addition to `string`, so `{{sanitizeHtml "ugc" $doc.Body}}` composes directly without `printf`. (#159)
- `humanize "time"` now accepts `time.Time`, `*time.Time`, `RFC3339` / `RFC3339Nano`, SQLite `"2006-01-02 15:04:05"` (with or without timezone), `RFC1123Z`, `RFC1123`, and custom `"time:<layout>"`; `humanize "size"` now also accepts Go integer types. (#159)
- Added a static check in `internal/analyze` (`Instance()`, `xtemplate check`, `xtemplate lsp`) rejecting a string literal as the first argument to `try` (hinting at `try (.X.Func "name") ...` or `try .Plugin "Method" ...`), and expanded reference documentation for built-in functions, CLI config path resolution, and `.DB.Commit` + `bus`/SSE ordering. (#159)

### Fixed

- Preserved the matched `http.ServeMux` route pattern in `xtemplate.response.pattern` access logs when `Middleware` plugins (such as `dotauthz`) wrap the router and clone `*http.Request` via `r.WithContext`. (#159)
- Fixed `xtemplate --help` printing a raw Go pointer address for `--minify` (`[default: 0x...]`) and added dedicated subcommand help (`Description`, `Epilogue`, and usage header) for `xtemplate check --help` and `xtemplate lsp --help`, plus flag descriptions including the `--log-level` numeric scale. (#159)

## [v0.15.0] - 2026-12-06

### Changed

- **BREAKING**: Switched from Sprout's legacy `sprigin` compatibility layer to native Sprout registries (`checksum`, `conversion`, `encoding`, `env`, `filesystem`, `maps`, `network`, `numeric`, `random`, `reflect`, `regex`, `semver`, `slices`, `std`, `strings`, `time`, `uniqueid`). Legacy Sprig aliases (`upper`, `atoi`, `dir`, `fail`, …) are removed, container-first argument order (`append $list "x"`, `get $dict "k"`, `unset $dict "k"`, `slice $list 1`) is now reported as a static error in `Instance()`, `xtemplate check`, and `xtemplate lsp`, and fallible Sprout functions (`fromJSON`, `toJSON`, `parseIP`, …) abort rendering directly on error without needing `must*` prefixes (use `try` for soft handling and `failf` to abort deliberately). Sprout's own deprecated aliases (`toJson`, `fromJson`, `mustAppend`, …) still emit non-fatal warnings. (#158)
- **BREAKING**: Unexported `Config.MaterializeController` (bridged internally for `app` via `internal/ctrlhook`) to keep CLI-specific controller resolution plumbing out of the root Go API, and expanded godoc and how-to documentation for `ReturnError` and `DefaultControllerType`. (#158)
- Updated Go dependencies, including `golang.org/x/crypto` `v0.60.0`, `golang.org/x/net` `v0.63.0`, `github.com/caddyserver/caddy/v2` `v2.11.9` (and `.config/mise/ci.nu` `xcaddy` pin), `github.com/ncruces/go-sqlite3` `v0.38.2`, `github.com/nats-io/nats.go` `v1.56.0`, `github.com/spf13/afero` `v1.16.1`, `github.com/tdewolff/minify/v2` `v2.25.0`, `github.com/andybalholm/brotli` `v1.3.0`, `github.com/klauspost/compress` `v1.20.5`, `github.com/wneessen/go-mail` `v0.8.2`, and `github.com/yuin/goldmark` `v1.8.7`. (#158)

### Fixed

- Raised the `wait-listen-port` startup timeout in `.config/mise/ci.nu` from 5s to 30s and included server log output on timeout to eliminate Windows CI cold-start flakes under parallel task contention. (#158)

## [v0.14.1] - 2026-12-05

### Added

- `collect` template function (`iter.Seq[V]` -> `[]V`) for materializing single-pass iterators such as `.DB.QueryRows` when templates need `len`, indexing, or multiple passes, with static-analyzer slice element type inference and generated LSP docs. (#152)
- Non-fatal `SeverityWarning` diagnostics in `internal/analyze`, `internal/lsp`, and `xtemplate check` for deprecated Sprout/Sprig aliases and container-first Sprig argument order. (#152)
- `xtemplate.LoggerIf(ctx, level)` and `xtemplate.ResponseStatus(ctx)` request context helpers for level-gated per-request logging and buffered response status inspection in plugins. (#151, #156)
- Go microbenchmarks (`bench_test.go`, `plugins/dotsql/bench_test.go`) comparing `xtemplate` against raw `net/http` + `html/template` + `database/sql`, plus `docs/how-to/template-app-idioms.md`. (#152, #153)

### Changed

- Optimized the per-request hot path by deferring UUIDv7 request ID generation, request-scoped logger derivation, and `httpsnoop` metrics capture until needed; pooling dot boxing, built-in dot values, and `DotSQL` rows slices; precomputing quoted static ETags; and skipping empty query parsing (up to 3.2× faster plaintext and -88% allocations/req). (#153, #156)
- Enforced strict JSON decoding (`DisallowUnknownFields` and trailing-token checks) across plugin configs, controller configs, and CLI JSON config files (`app.LoadConfig`), and added nil/empty-name registration guards to `RegisterController`, `AddBlueMondayPolicy`, and `AddMarkdownConfig`. (#151, #157)
- Hardened the `Dockerfile` to run as non-root (`appuser:appuser`) on pinned `alpine:3.21` (`CGO_ENABLED=0`), tightened GitHub Actions release job permissions, consolidated `.config/mise` scripts into `.config/mise/ci.nu`, and consolidated contributor docs (`AGENTS.md` symlinked to `README.md`). (#151, #154, #155)
- Simplified and deduplicated internal code across core, `internal/analyze`, `internal/lsp`, `internal/docgen`, `internal/caddyutil`, controllers, and core plugins, and finished remaining `provider` → `plugin` terminology cleanup. (#151, #156, #157)

### Fixed

- Hardened `plugins/dotauthz`: canonicalize request/target paths matching `http.ServeMux` before rule matching, run `DotAuthzConfig.Check` only on rules explicitly declaring `"check"`, authorize directory index redirects against the index rule, and scope context keys per `DotAuthzConfig` instance. (#151)
- Fixed runtime HTTP, SSE, and SQL behavior: roll back uncommitted `dotsql` transactions when buffered HTTP response status is `>= 400`, seed `DotResp` headers from the underlying `http.ResponseWriter` and reject `1xx` statuses, emit an empty `data:` line on event-only `DotFlush.SendSSE` calls without trailing extra newlines, execute `INIT ` templates in deterministic `(file, offset)` order, serve standalone `.gz`/`.zst`/`.br` static files without route collisions, add deterministic MIME fallbacks, and emit per-encoding ETags. (#151)
- Hardened plugins and controllers: confine `dotfs` OS roots via `os.OpenRoot`, cap `DotFS.Read` at 16 MiB by default (`DefaultMaxReadBytes`) and guard against `math.MaxInt64` overflow, accept `template.HTML` in `DotSMTP.Send` and default port `465` for `tls`, seed `dotnats` default options and wrap `JetStream()` in `SafeJetStream`, clone `dotflags` values on reload, guard `idx` on nil/non-indexable inputs, redact credentials and disable ext/hooks with exponential backoff in `controllers/git`, prevent duplicate `WithOnClose` calls on failed initial reload, and handle `SIGINT`/`SIGTERM` cleanly in `app.Main`. (#151, #157)
- Fixed static analyzer, LSP, and docgen edge cases: block variable scoping across branches, callable return and map-key rules, static/extra-pattern mux conflict diagnostics, `dotauthz` error locations, LSP stdout isolation, early `--help`/`--version` handling, recursive struct cycle protection, partial hover/completions, and `DotX.Template` generated signatures. (#151)

## [v0.14.0] - 2026-12-03

### Added

- Built-in Language Server Protocol server (`xtemplate lsp` / `app.LSP`) backed by an internal offline static analyzer (`internal/analyze`), providing live diagnostics on unsaved buffers, plugin-aware completions (with whitespace-masking recovery for incomplete actions), hover documentation, go-to-definition, references, and document symbols. (#87, #149)
- Optional `Documenter` plugin capability (`MemberDoc`, `PluginDocs`, `Documenter`) with generated Go doc comments and named-parameter method signatures (`go generate ./...`) for all built-in dot types, `xtemplateFuncs`, and core plugins (`dotsql`, `dotfs`, `dotflags`, `dotbus`, `dotnats`, `dotsmtp`, `dotauthz`). (#87, #149)
- Pre-1.0 documentation suite: target sweet spot in README/Design, reference pages for all core plugins, authorization how-to, template app testing guide (Hurl + Go `httptest`), dev-environment guide (Tree-sitter highlighting, `xtemplate lsp`, coding-agent workflow), and repository `AGENTS.md`. (#86, #130, #131, #136, #149)
- Cross-platform native CI test matrix covering Linux (`amd64` + `arm64`), macOS (`arm64`), and Windows (`amd64`). (#75)

### Changed

- **BREAKING**: Renamed the capability-based extension API from `Provider` to `Plugin` (keeping `DotProvider` specifically for the dot-field capability): `Plugin`, `PluginFactory`, `PluginDocs`, `Config.Plugins`, `Config.PluginsRaw`, `WithPlugin`, `RegisterPlugin`, JSON `"plugins"`, Caddyfile `plugin <type> [<field>] { }`, Caddy modules `xtemplate.plugins.*`, and core plugin packages under `plugins/dot*`. (#149)
- **BREAKING**: Renamed `ServerController` to `Controller`, moved `Analyze` and its types out of the root public API into `internal/analyze`, and normalized pre-1.0 Go API naming across root `xtemplate` (`Route`, `StatusError`, `ID`, `RequestID`, `Logger`, `OSController`, `WithFS`, pointer `DotReq`/`DotResp`, unexported internal helpers), core plugins (Go initialisms `DotSQL`/`DotFS`/`DotNATS`/`DotSMTP`, struct `With*` options, safe `DotNATS` without exposed `Close`/`Drain`, flat NATS JSON, `int64` maxBytes), Caddy (`caddy` package, `Module`, `xtemplate.controllers.*`), and CLI/app (`--log-level`, `app.Serve` returning `error`, `app.Config.SetDefaults` returning `*Config`). (#142, #149)
- **BREAKING**: Converted `DotFlush.Repeat` to return `iter.Seq[int]` (Go 1.23+ range-over-func) so early `break` stops cleanly without leaking goroutines, and changed `DotFlush.SendSSE` / `dotbus.DotBus.Publish` to return `(string, error)` for idiomatic template error handling. (#142)
- **BREAKING**: Made `plugins/dotnats` client-only by removing embedded `nats-server/v2` support (`InProcessServerOptions` / `in_process_server_options`, Caddyfile `in_process_server`, and the `serverOpts` parameter of `dotnats.WithNATS`), significantly reducing CLI and Caddy binary sizes. Added `DotNATSConfig.Conn` on `dotnats.WithNATS` for Go callers injecting an existing `*nats.Conn`; use `plugins/dotbus` for single-binary pub/sub. (#139, #142)

### Fixed

- Hardened security and runtime correctness across the codebase: `os.OpenRoot` confinement and edge-case fixes in `plugins/dotfs`, intermediate symlink escape protection and command timeouts in `controllers/git`, fail-closed rule validation in `plugins/dotauthz`, CR/LF injection protection in `SendSSE`, multipart cleanup and `MaxBytesError` handling in `DotReq`, header/status validation in `DotResp`, reflect panic guards in `try`, `dotsql` `QueryRow`/`QueryRows` cleanup and context propagation, `WithTemplateFS` controller precedence, and `fs.WalkDir(afero.NewIOFS(...))` for Windows `embed.FS` compatibility. (#142)
- Fixed concurrency, lifecycle, and resource cleanup issues: closed zstd/gzip readers during static precompression, eliminated `Close()` data races with copy-safe `sync.OnceValue`, wired `dotnats` subscriptions/requests to instance and request contexts, eliminated `dotbus` goroutine/subscription leaks and O(N) unsubscribes, hardened `Server.Reload`/`Shutdown`/`Serve` coordination and `onClose` cleanup, drained Caddy `Cleanup` gracefully, and hardened `internal/lsp` panic recovery and shutdown handling. (#142)

## [v0.13.0] - 2026-12-02

### Added

- Build-time `{{meta "<name>" args...}}` template directive and `MetaHandler` (`HandleMeta([]RouteInfo) (handled []string, err error)`) provider capability, running before `Init` and during offline `xtemplate check` and failing closed on unclaimed meta names. (#132)
- Native ReBAC authorization provider (`providers/dotauthz` + `providers/dotauthz/caddyfile`, type `"authz"`): ops-only config (`user_header`, `roles_header`, `trusted_proxies`, `user_roles`, `driver`, `connstr`) paired with template-colocated `{{meta "authz" ...}}` route rules and hidden-file role hierarchies/subtrees, build-time route coverage verification, fail-closed `Middleware` enforcement, SQLite/SQL `query` / `role_query` and Go `CheckFunc` relation checks, `.Authz.User` / `.Authz.HasRole` / `.Authz.Can` / `.Authz.Require`, and HTMX + SQLite example (`examples/authz`). (#132)
- Build-time static template validator checking `.` / `$` field and method chains against `DotProvider.Prototype()` types and verifying `{{template}}` / literal `.X.Template` targets exist, with `file:line` diagnostics. (#129)
- `xtemplate check` CLI subcommand (and `Config.Check()` / `app.Check()`) for offline validation in CI and editor hooks without running provider `Initializer`s or `INIT` templates. (#129)
- Relative template path resolution (`./` and `../`) for `{{template}}` and `.X.Template` (including pipelines and `try .X "Template"`), rejecting paths that escape the template root. (#89)

### Changed

- Default `Minify` to `false` so parse, validation, and runtime template errors preserve original source line numbers; opt in with `minify: true` / `--minify`. (#111)
- **BREAKING**: Redesigned `Provider` as a capability-interface model (`type Provider any`), splitting dot-field contribution into `DotProvider` (`FieldName`, `Prototype`, `Value`) and adding `Middleware` (`Wrap(http.Handler) http.Handler`) and `MetaHandler` alongside `Initializer`, `Finalizer`, and `Closer`. Every configured provider is validated at `Instance` build time to implement at least one of `DotProvider`, `Middleware`, `MetaHandler`, `Initializer`, or `Closer`. `Middleware` providers wrap the router in config slice order (first = outermost), inside `CrossOriginProtection`. Caddyfile `provider <type> [<field>] { }` makes `<field>` optional for middleware-only providers. (#127)

### Fixed

- Fix `FuncTry` nil argument handling for variadic functions so passing `nil` as a variadic argument uses the slice element type instead of panicking.
- Return errors from `CrossOriginProtection.AddTrustedOrigin` during `Instance` build instead of ignoring invalid origins.
- Buffered page templates default `Content-Type` to `text/html; charset=utf-8` when the rendered body has non-whitespace content and the header was not already set by the template or the response. Empty or whitespace-only bodies and no-body statuses (`1xx`, `204`, `304`) stay unset, so action-only redirects and `204`s do not gain a `Content-Type`. An explicit `Content-Type` is preserved. `RespondWith` is unchanged: it still defaults only for non-empty `template.HTML`.

## [v0.12.0] - 2026-10-27

### Added

- `DotReq.ReadBody` reads the raw request body in templates (JSON, webhooks).
  The default limit is 1 MiB (`DefaultMaxBodyBytes`); pass a positive
  `maxBytes` to override it. Bodies over the limit fail with HTTP 413 via
  `ErrorStatus`. A successful read is repeatable in the same request.

### Changed

- Go toolchain is 1.26, matching current Caddy. Module dependencies are updated,
  including `github.com/caddyserver/caddy/v2` v2.11.7 and `github.com/ncruces/go-sqlite3`
  v0.35.6. The temporary xcaddy pins from the previous toolchain (Caddy v2.11.4
  and go-sqlite3 v0.35.0) are removed.
- Directory index routes: a missing trailing slash is redirected with **307**
  Temporary Redirect. Go 1.26's `http.ServeMux` replaced the previous 301.
- SSE flushing uses `http.ResponseController`, so `.Flush` works with Caddy
  v2.11.7 middleware writers that implement `FlushError` instead of `http.Flusher`.
- Replace Sprig (`github.com/Masterminds/sprig/v3`) with Sprout (`github.com/go-sprout/sprout` v1.1.2) via the `sprigin` compatibility layer. Existing Sprig function names and argument orders keep working, and Sprout's canonical names are available too. See [Template functions](docs/reference/functions.md). (#59)
- Pinned golangci-lint to v2.15.0

## [v0.11.0] - 2026-07-28

### Added

- **ServerController** (pluggable like providers):
  `Init(ctx, log) (sticky []Option, err)` then `Start(*Server) error` +
  `RegisterController` / `ResolveController` / `NewController`. Config holds
  optional `Controller` (JSON key `"controller"`) and a private per-build FS.
  Built-in: `os`. Optional packages: `controllers/watchfs`, `controllers/git`.
  Sticky options from Init apply to the base config; every Instance (including
  the first) is adopted only via `Server.Reload`. Nil instance → HTTP 503.
  `Start` runs after construction unlock and may call `Reload` freely.
  `watchfs` returns sticky FS opts from Init and calls empty `Reload()` on
  change from Start; `git` returns nil sticky, reloads with `WithTemplateFS` +
  `WithOnClose(RemoveAll)`, and advances last-SHA only when Reload returns nil.
- Unified CLI: single `cmd/xtemplate` + `app.LoadConfig` with pass-0
  `--controller-type` scan. Process default is `DefaultControllerType` (core
  `"os"`). Composition roots (`cmd/xtemplate`, `caddy/standard`) set it to
  `"watchfs"` for live reload; use `--controller-type os` (or an explicit
  controller block) for no watch. Optional packages only register types.
- Caddyfile `controller <type> { … }` via shared `CaddyfileBlockParser`
  (was `CaddyfileProvider`); in-tree `xtemplate.controller.os`;
  `controllers/*/caddyfile`; `caddy/standard` blank-imports controllers + providers.
- `Server.Shutdown(ctx)` for graceful stop: cancel server-owned context first
  (so SSE `WaitForServerStop` / Flush helpers observe stop), wait for in-flight
  instance requests up to `ctx`, then close providers. `Stop` is immediate
  teardown (cancelled drain context) on the same path. Addresses #96.
- `WithOnClose(fn)` registers per-instance cleanup run from `Instance.Close`
  after provider Closers (reload retire / stop). Per instance, not once per
  Server—base-config callbacks run on every retire; use `sync.Once` or
  per-Reload options for one-shot / per-build resources (e.g. temp dirs).
- `Duration` type that allows for human-readable duration parsing and formatting
  in config files.

### Fixed

- Bus: instance cancel `Kick`s subscribers (closes ranges for SSE) without
  rejecting further Publish; full `Shutdown` only in provider `Close` after
  drain.
- NATS: destroy in-process server only in `Close` after Conn drain (not on
  cancel); clean up partial Init failures; `Subscribe` teardown is race-safe.

### Changed

- **Breaking: sticky Go providers are factories**
  - `Config.Providers` is `[]ProviderFactory` (`func() Provider`);
    `WithProvider` takes a factory, not a live value
  - Each Instance / Reload materializes fresh providers (parity with JSON
    `providers` decode). Package helpers (`WithBus`, `WithSql`, …) wrap
    `WithProvider`
  - `dotsmtp.WithSMTP` takes `DotSMTPConfig` by value (frozen at option
    construction; each build clears runtime client state)
- **Breaking: template Config surface**
  - Drop public `TemplatesDir` & `Config.Reload`
  - Use `Controller` / `WithController` / `WithTemplateFS` / `WithTemplateDir`
  - `Register` → `RegisterProvider` (no alias)
  - `CaddyfileProvider` → `CaddyfileBlockParser`
  - CLI: only `cmd/xtemplate` (removed `cmd/watchfs`, `cmd/git`, plain `cmd`,
    `app/watchfs`, `app/git`)
  - Default controller is `DefaultControllerType` (not a fixed type). Full CLI
    and `caddy/standard` set it to `watchfs`; core-only builds stay `os`.
    Explicit `controller os { … }` / `--controller-type os` for no watch.
    Linking `controllers/watchfs` alone does not change the process default.
  - Legacy JSON/Caddy keys `templates_dir`, `templates_path`, `watch_dirs`,
    `watch_template_path`, `git_repo`, `git_ref`, `git_interval` hard-reject
    with migrate messages (remove ban-list before 1.0). Other unknown JSON keys
    still ignored. Ban-list runs on `Config` JSON decode (library, CLI, Caddy).

- **Server lifecycle:** `Server` owns a `serverCtx` (child of `Config.Ctx`).
  Instance contexts parent on `serverCtx`. Reload retires the old instance by
  cancelling its context, waiting for in-flight requests (default grace 5s,
  returns early when idle), then closing providers—without holding the server
  mutex during the wait. `Serve` watches `serverCtx`, retires the instance, and
  drains its local `http.Server` (not stored on `Server`). Caddy module
  `Cleanup` calls `Server.Stop`.

- **Breaking: Change dot provider API**
  - Rename base interface `DotConfig` → `Provider`
  - Renamed extension interfaces: `InitDotProvider` → `Initializer`,
    `CleanupDotProvider` → `Finalizer`
  - Added `Closer` interface for instance-stop-time cleanup
  - `Provider` now requires `Prototype() any` for field type inference,
    replacing mock `Value` call at instance build
  - Remove request bag struct passed to `Value`, replaced with separate
    `http.ResponseWriter`/`*http.Request` args. Instance context can be retained
    from `Init` when needed.
  - `Instance.Close` runs `Closer` on reload/stop; Server calls it when retiring
    an instance.

## [v0.10.1] - 2026-07-20

New core providers and writable filesystem uploads.

### Added

- `smtp` provider (`providers/dotsmtp`): synchronous send-only SMTP via
  go-mail. Template API: `Send` with To/Cc/Bcc, subject, HTML/text bodies,
  and per-send extras (`from`, attachments map). Config: host, from, port,
  auth, TLS, helo, recipient/message size limits, `send_timeout`. Caddyfile:
  `provider smtp <field> { ... }`. Included in standard CLI and
  `caddy/standard` builds. Fixes #5.
- `bus` provider (`providers/dotbus`): process-local multi-producer
  multi-consumer topic fan-out for single-process SSE / live UI.
  Template API: `Publish(topic, message)`, `Subscribe(topic)`. Optional
  `buffer` (default 16); slow subscribers drop rather than block publishers.
  Caddyfile: `provider bus <field> { buffer <n> }`. Included in standard CLI
  and `caddy/standard` builds.
- `fs` provider: optional `writable` flag (default false). When true, the
  template field is `DotFsRW` with `ReceiveFiles` for streaming multipart
  uploads onto the provider FS; when false, the field stays read-only
  (`DotFs`) and the backing FS is wrapped with afero `ReadOnlyFs`.
  Closes #8.
- `dotfs.WithFsWritable` for Go API opt-in; Caddyfile `writable true` in
  `provider fs` blocks. Init probes writability when `writable` is true.

### Changed

- `sse-chat` example: multi-user chat over the bus provider instead of a
  synthetic counter stream; browser test uses native EventSource on
  lightpanda (polyfill dropped after upstream fix). Closes #107.
- `filebrowser` example: enable writable FS and demonstrate multipart
  upload via `ReceiveFiles`.

## [v0.10.0] - 2026-07-12

Uniform provider registry and Caddyfile provider dispatch.

Replace provider slices with a uniform provider registry:

- Breaking: JSON/struct provider configs `"databases"`, `"directories"`,
  `"flags"`, and `"nats"` are removed. These dot providers are now configured by
  adding to the `providers` slice.
- Breaking: Core providers are moved out of `xtemplate` into separate packages
  in `xtemplate/providers`.
- Breaking: `DotDB` and `DotDir` providers are renamed to `DotSQL` and `DotFS`.
- Providers are registered by calling `xtemplate.Register` with their provider
  type name and a constructor function.
- While loading JSON config, the provider is looked up by matching the `"type"` field
  against registered providers and calling the constructor function.

Allow external providers to be configured via Caddyfile:

- Breaking: the default xtemplate caddy module no longer includes the default
  providers. To include them, compile the
  `github.com/infogulch/xtemplate/caddy/standard` module.
- Caddyfile providers register as a `caddy.Module` in the
  `xtemplate.providers.*` namespace with a type that implements the
  `xtemplate/caddy.CaddyfileProvider` interface.
- All core providers can be configured via Caddyfile.

Other changes:

- Removed `DotKV` as dead code. May be re-added in a future release.
- Make `Server` implement `http.Handler` directly
- Fix `CrossOrigin.Disabled` leaving `Instance.handler` nil
- Rebuild app logger after `LoadConfig` so `--loglevel` applies
- Add Caddyfile `precompress` directive
- Link pure-Go sqlite3 driver in `caddy/standard`
- Fix unknown provider import path hint
- Clarify `Config.Handlers` as peer ServeMux routes
- Clean up package names
- Add bounded context glossary, ADRs, and Diátaxis user documentation

## [v0.9.6] - 2026-07-03

- Drop withArgs, use list instead
- Convert hub examples list from js to a Go template equivalent
- Add a nushell-based SSE test harness

## [v0.9.5] - 2026-06-23

Pre-compress static files.

- Follow name change of `upload-zip-artifacts` gh action
- Add Precompress config option to pre-compress static files

## [v0.9.4] - 2026-06-22

CI Polish

- Bump remaining GitHub action versions, fixes build warnings
- Upload dist zips via `infogulch/upload-artifacts@v1`
- Dist zips are versioned with git describe when running ci on a non-tagged commit

## [v0.9.3] - 2026-06-22

- Bump GitHub action versions, fixes release ci workflow

## [v0.9.2] - 2026-06-22

Improvements to file serving, template scanning, server lifecycle, and markdown parsing.

- Serve static files via `sendfile(2)` by unwrapping afero files to the underlying `*os.File`; fixes #78
- Skip hidden directories when scanning templates
- Cancel `.Serve()` via `Config.Ctx` for clean shutdown
- Parse front matter with goldmark-frontmatter; fixes #93
  - **Breaking:** `markdown` now parses front matter and renders the body in one pass, accepting `string`/`[]byte`/`io.Reader` and returning `{.Meta, .Body}`; render plain markdown with `(markdown $s).Body`
  - **Breaking:** removed `splitFrontMatter`; use `markdown`'s `.Meta`/`.Body` instead
  - **Breaking:** only YAML (`---`) and TOML (`+++`) front matter are supported now; JSON and the YAML `...` close fence are dropped
- Cache blog post metadata in an `INIT`-built SQLite table in the blog example
- Set default HTTP server timeouts

## [v0.9.0] - 2026-06-19

Reload-driven apps, a cgo-free SQLite/afero stack, and a major test/tooling overhaul.

- Make config loading reusable and add reload-driven apps `watchfs` & `git`; fixes #76
- Split `app.Main` into reusable `LoadConfig` and `Serve`
- Add `Config.Reload` channel to trigger server reloads
- Add `Config.Handlers` to register custom handlers for routes
- Add example apps demonstrating xtemplate features
- Add `--templates-dir` as an alias for `--template-dir`
- Add `withArgs` to pass extra args to template invocations
- Add `FS.ExistsDir`
- Stream DB query rows with a Go iterator
- Switch DB driver to ncruces/go-sqlite3, dropping cgo
- Migrate the filesystem abstraction to afero
- Add Go 1.25 CORS protection
- Switch to UUIDv7 for request ids
- Log the listening address on server start and the ServeMux pattern matched
- Rename `Config.Defaults` to `SetDefaults`
- Add `AddMarkdownConfig`, deprecating the misspelled `AddMarkdownConifg`
- Default `Minify` to true and make `Config.Minify` a `*bool` so the default holds on all paths
- Make static asset encoding negotiation RFC 7231 compliant
- Fix directory index routes to serve the canonical trailing-slash URL
- Return 503 instead of panicking after `Server.Stop`
- Avoid double `WriteHeader` after `ServeContent`
- Harden `makeDot` against nil provider values; unwind partial dot values on error
- Fall back to build info for version when LDFLAGS are unset
- Remove unused NATS server/client from the Instance struct and other dead code
- caddy: implement `FuncsModules`, add minify and CORS Caddyfile directives, align `templates_dir`
- Add extensive Go, SSE, DB, NATS, caddy, and config tests; guard README examples with tests
- Enable golangci-lint (errcheck, staticcheck) and fix flagged issues
- Replace CUE build tooling with mise; migrate mise tasks to Nushell
- Bump dependencies and Go toolchain to 1.25 (matching Caddy)
- Delete TODO.md; remaining items tracked in issues

## [v0.8.4] - 2025-08-20

Documentation and test polish.

- Recover release notes for 0.6–0.8 and clean up TODOs
- Mention template embedding in features list; fixes #50
- Update readme repository layout section for caddy module changes
- Add go-arg help epilogue examples to match the readme
- Add link tag template test
- Relax match rule
- gofmt caddy package

## [v0.8.3] - 2025-06-17

Move the caddy module back into the main repo and overhaul CI/VSCode tooling.

- Move caddy module to main repo; fixes #47
- Add hello world example
- Remove migration scripts
- VSCode: listen on 8080 in launch.json, use CGO, add "run hurl" task; fixes #44
- Add debug launch profiles for xtemplate and caddy; VSCode setup to debug the test folder
- CI: fix version command, simplify testing to not require cue, allow docker push to fail, skip login when secrets are absent
- Fix static file hash example; fixes #31
- Update README CLI flags listing; fixes #30

## [v0.8.2] - 2025-01-06

Build/release fixes and dependency updates.

- Add logging to caddy tester; always upload logs in GH CI
- Build before zipping; fixes #29; add flag to build caddy with debug symbols
- Update dependencies

## [v0.8.1] - 2024-12-28

- Update dependencies

## [v0.8.0] - 2024-12-26

Simplify the dot provider configuration system.

- Refactor to simplify dot config
- Push docker tags in a loop
- Add lazy-lob-web to the list of users

## [v0.7.1] - 2024-10-09

- Fix docker push syntax
- Wrap db query error message; see #25

## [v0.7.0] - 2024-09-29

Template invocation fixes, new DotFS/try capabilities, and an LDFLAGS-driven build.

- Fix invoking INIT templates with proper dot values
- Change Instance.ServeHTTP so PathValue is set on the request context
- Enhance `try` to be able to call methods
- Add Dir method to DotFS; add sample file browser and move fs browse template to its own dir
- Add `failf` func; log initializer executions
- Adjust how terminal path patterns work
- Define app defaults in variables set via LDFLAGS; move docker build into ci.yaml with a test target
- Build and test caddy with the xtemplate plugin in CI

## [v0.6.5] - 2024-04-29

- Add JSON config option to set maxopenconns
- Add Config.Options() and Server.Stop()

## [v0.6.4] - 2024-04-08

- Add NATS request-reply functionality
- Restore go.work

## [v0.6.3] - 2024-04-07

- CI: cd into test to run tests

## [v0.6.2] - 2024-04-07

Consolidate modules and split cmd from app.

- Remove separate modules to consolidate lazy module loading
- Split cmd from app
- Only consider the root module tag as binary version; cmd uses local replacements
- Fix dockerfile

## [v0.6.1] - 2024-04-05

- Fix go.sum versions

## [v0.6.0] - 2024-04-05

Add the NATS provider and harden request/error handling.

- Add NATS and NATS KV providers (Publish, Subscribe, Get/Put/Delete/Purge/Watch)
- Add SendSSE method to DotFlush; update nats example
- Add basic multiuser chat demo
- Add a test command that runs and waits for SIGINT
- Use a private context key and add request id if missing; allow a special error to set the response status
- Split provider and values into separate files; simplify DotConfig marshalling
- Rename ConfigOverride to Option

## [v0.5.2] - 2024-03-31

- Fix git version identification

## [v0.5.1] - 2024-03-31

Expose the Go entrypoint and let .Resp serve files.

- Expose app.Main(), add version to binaries, fix docker build
- Refactor fs/resp so resp handles file serving
- Compress released zip file
- Isolate JSON coding newtypes

## [v0.5.0] - 2024-03-28

Introduce the dot provider system, JSON configuration, and the public Go API/docs.

- Create the dot provider system for customizing the template dot value; convert existing modules
- Accept JSON configuration (`--config` raw / `--config-file`), with round-trip config testing
- Add public Go API docs; expose all funcmap funcs so godoc is the primary documentation
- Factor out a builder to simplify Instance; remove Server/Instance interfaces and HandlerError
- Reorganize tests so hurl files correspond with template directories; add KV test
- Streamline README

## [v0.4.0] - 2024-03-11

Expose cleaner Instance and Server layers.

- Reorganize xtemplate to expose cleaner Config, Instance, and Server features (#3)
- Return markdown as HTML so it doesn't need the explicit `trustHtml` func
- Add library documentation; fix dockerfile

## [v0.3.3] - 2024-03-06

- Support minifying HTML templates at load time
- Set config defaults via a method; improve help output

## [v0.3.2] - 2024-03-05

- Simplify handlers; use LogAttrs; capture response metrics with httpsnoop
- Ping the db after opening it
- Point caddy at the new xtemplate-caddy module

## [v0.3.1] - 2024-02-22

- Upgrade deps; adjust default handling

## [v0.3.0] - 2024-02-22

Rewrite configuration, split out the caddy module, and add release automation.

- Rewrite config to use a simple struct; add Why and How-it-works sections to the README
- Remove the caddy module, to be republished as github.com/infogulch/xtemplate-caddy
- CI: cross-compile xtemplate and release on tag creation
- Ignore files hidden with '.' instead of '_'; allow a custom extension for template files
- Move tests to ./test; clean up CLI flags

## [v0.2.0] - 2024-02-10

Adopt Go 1.22's servemux, add SSE, and rewrite the README.

- Switch to Go 1.22, dropping the path matcher for the stdlib servemux
- Implement SSE with a client-side hot reload example
- Add instance cancellation; rename .SRI to .StaticFileHash and test static file serving
- Drop register packages; override configs on Main()
- Rewrite the README; add Dockerfile

## [v0.1.4] - 2023-10-19

Switch to functional options config and add encoding-negotiated static serving.

- Switch to functional options configuration style
- Refactor the static file handler; do encoding negotiation
- Add hurl integration tests
- Rename the bin package to cmd

## [v0.1.3] - 2023-10-13

- First pass at the integrated file server with cached SRI
- Use slog correctly; add request id; adjust logging
- Add a GitHub Actions CI job
- Fix route path mapping and a nil tx bug

## [v0.1.2] - 2023-10-12

- Wrap xtemplate into a simple CLI http server
- Clean up the caddy module and move caddy-specific docs
- Fix references to the previous repo name

## [v0.1.1] - 2023-10-09

- Fix return func

## [v0.1.0] - 2023-10-09

Initial standalone release, split out from caddy.

- Split xtemplate from caddy into standalone `xtemplate` / `xtemplate/caddy` packages
- Write a basic net/http server with a standalone demo
- Integrate a static file server with accept-encoding negotiation
- Split the watcher into a separate component; isolate caddy integration
- Refactor the router to return `http.Handler`; allow .ServeFile to serve from contextfs
- Make extrafuncs an array; switch to the functional options pattern
- Support SSE with a client-side hot reload demo
- Set up automation: build/upload binaries and hurl tests
