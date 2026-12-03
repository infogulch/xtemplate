---
status: accepted
---

# Global `init()` registry for plugins

Plugin packages self-register a plugin type string → constructor (`PluginFactory`) in a package-level map (`plugins.go`) from `init()` via `RegisterPlugin`. Config resolution peeks each JSON entry’s `"type"`, constructs, and re-decodes. A binary’s linked set is exactly the packages it imports. The map is write-once at init (Go’s happens-before), then read-only.

## Considered options

- **Explicit registry on `Config`, register in `main`.** Rejected: `xcaddy` generates `main`, so Caddy builds have nowhere to call `Register`. A global `init()` registry serves both CLI and Caddy (same idea as Caddy’s own modules).

## Consequences

- `"type"` is reserved on plugin config JSON; don’t put a user field there (Caddyfile path errors; registry decode overwrites - see ADR-0003).
- Unknown type / bad settings fail at instance build (`resolvePlugins`), not at earlier CLI/JSON parse alone.
