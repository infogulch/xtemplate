# Agents

Instructions for coding agents working on the `xtemplate` repository.

## Start here

- Read [`docs/reference/glossary.md`](docs/reference/glossary.md) (symlinked at `CONTEXT.md`) for canonical domain terms. Use `Plugin` for the capability-based instance extension (`DotProvider` specifically for the dot-field capability) and `Controller` for the server-scoped reload driver.
- Read [`docs/contributing.md`](docs/contributing.md) (symlinked at `CONTRIBUTING.md`) for repository layout, reading paths, and documentation style.
- Check [`docs/adr/`](docs/adr/) before changing core architecture (init registries, reload swap semantics, Caddyfile dispatch, server controllers).

## Verification workflow

Prefer running the full `mise ci` pipeline before finishing changes:

```shell
mise ci
```

For fast inner-loop iteration while developing, run targeted tasks (`mise run gotest`, `mise run lint-go`, `mise run test-cli`, `mise run test-examples`, or `go test -race ./...`), then finish with `mise ci`.

Whenever you change exported methods or doc comments on built-in dot types (`DotX`, `DotReq`, `DotVars`, `DotResp`, `DotFlush`), `xtemplateFuncs`, or core plugins under `plugins/dot*`, regenerate `docs_gen.go`:

```shell
go generate ./...
```

## Key invariants and gotchas

- **Server vs. Instance lifecycle:** `Controller` is server-scoped (attached once per `Server`, lives across reloads). `Plugin` is instance-scoped (materialized fresh per `Instance` / `Reload` from a `PluginFactory` so overlapping generations share no mutable state).
- **Cross-platform template paths:** Virtual template root paths must use `path.*` and `fs.WalkDir(afero.NewIOFS(...), ".", ...)` — never `filepath.*` or `afero.Walk` — because `embed.FS` / `afero.FromIOFS` rejects Windows backslashes.
- **Copy-safe exported config structs:** Do not embed `sync.Once` or `sync.Mutex` by value on exported config structs (`go vet` `copylocks`). Prefer `closeOnce func() error` initialized with `sync.OnceValue(...)`.
- **Keep tooling out of root public API:** Offline static analysis and LSP internals belong under `internal/analyze` and `internal/lsp`, not exported from root `xtemplate`.
- **Docs style:** Do not hard-wrap prose in Markdown files (one paragraph or list item per line). Keep `docs/reference/glossary.md` and `docs/adr/` in sync when changing domain terms or architectural decisions.

## Git and PR workflow

- **Semi-linear history via merge commits:** Pull requests are merged into `master` with merge commits (`Create a merge commit`), not squashed — every commit on a PR branch remains visible in history.
- **Clean, atomic commits:** Organize work into small, self-contained commits that each build and pass checks. Squash fixups into their parent commit (and rebase onto `master` when needed) before merging rather than leaving noisy follow-up fix commits.
- **Commit signing:** Sign commits locally (`git commit -S` / `git rebase -S`).
