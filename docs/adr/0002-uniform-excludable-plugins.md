---
status: accepted
---

# Every plugin is an excludable package

Core plugins live under `plugins/` (`dotauthz`, `dotbus`, `dotflags`, `dotfs`, `dotnats`, `dotsmtp`, `dotsql`) and link only when imported. The `xtemplate` package holds no plugin types or their heavy deps. “Core” means shipped by this repo, not special runtime status - same shape as any plugin package.

## Considered options

- **Keep light plugins in-core, only split heavy ones (e.g. nats).** Rejected: two-class system with no principled rule for the next plugin. Uniform packages cost a few blank imports per binary and make the import list the link manifest.

## Consequences

- Pre-1.0 break: typed config slices → one `plugins` array with a `type` discriminator (ADR-0001); symbols move to `plugins/…`.
- Default CLI/Caddy builds still blank-import the standard plugin set (ADR-0003).
