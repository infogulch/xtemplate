# xtemplate examples

Small, self-contained apps that each demonstrate one xtemplate feature.

The quickest way to explore them is to start everything at once:

```sh
mise run examples
```

This launches all eight examples plus the [`hub`](./hub/) landing page at <http://localhost:9000> with links to each one. Press Ctrl+C to stop them all.

If one of those ports is already taken, pass a different base port; everything shifts up from there (the hub takes the base, each example the base + its offset):

```sh
mise run examples 9100
```

To run just one as a dev server instead, use `mise run example-<name>` and open the listed URL.

| Example | Feature | Run task | Port | URL |
|---|---|---|---|---|
| [`hub`](./hub/) | Landing page linking all running example apps | `mise run example-hub` | 9000 | <http://localhost:9000/> |
| [`contacts`](./contacts/) | File-based routing + custom method routes + `.DB` (sqlite CRUD) | `mise run example-contacts` | 9001 | <http://localhost:9001/> |
| [`sse-chat`](./sse-chat/) | Multi-user SSE chat with `.Bus` + `.Flush` | `mise run example-sse-chat` | 9002 | <http://localhost:9002/> |
| [`blog`](./blog/) | Optimal static file serving: content-hash cache-busting + Subresource Integrity (`.X.StaticFileHash`) | `mise run example-blog` | 9003 | <http://localhost:9003/> |
| [`filebrowser`](./filebrowser/) | Filesystem dot provider (`.FS` list/read + `ReceiveFiles` upload) | `mise run example-filebrowser` | 9004 | <http://localhost:9004/> |
| [`embedded`](./embedded/) | Single-binary deployment with `//go:embed` (custom build) | `mise run example-embedded` | 9005 | <http://localhost:9005/> |
| [`dotprovider`](./dotprovider/) | Custom dot provider exposing Go code to templates (custom build) | `mise run example-dotprovider` | 9006 | <http://localhost:9006/> |
| [`datastar`](./datastar/) | Datastar client + SSE `datastar-patch-elements` (shared SQLite counter) | `mise run example-datastar` | 9007 | <http://localhost:9007/> |
| [`authz`](./authz/) | Native ReBAC authz middleware + `.Authz.Can` synced with HTMX UI and SQLite | `mise run example-authz` | 9008 | <http://localhost:9008/> |

## How these are wired

- **CLI examples** (`hub`, `contacts`, `sse-chat`, `blog`, `filebrowser`, `datastar`, `authz`) run the default CLI binary built by `mise run build-cli` (`dist/xtemplate`) against a `config.json` in the example directory (with `watchfs` live reload by default).
- **Custom Go examples** (`embedded`, `dotprovider`) are custom Go programs (their own `main.go` calling `app.Main(...)`) and have their own `build-example-<name>` task.

Each example has:

- A `templates/` directory (the template root).
- A `tests/*.hurl` smoke test. Following the convention of the main suite, the `.hurl` files hardcode `localhost:8080`; the harness remaps that to the example's real port with `--connect-to`, so the same files work no matter which port the example listens on.

## Tasks

- `mise run example-<name>` - run the example as a foreground dev server.
- `mise run test-example-<name>` - build, serve on an ephemeral port, run its hurl suite, tear down.
- `mise run test-examples` - run every example's integration test (included in `mise run test` / `mise run ci`).
