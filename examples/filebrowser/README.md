# filebrowser example

Lists a directory and shows file contents using the `.FS` `fs` plugin (`.FS.ReadDir`, `.FS.Read`, `.FS.Exists`, `.FS.ExistsDir`). With `"writable": true`, each listing also offers multipart upload via `.FS.ReceiveFiles` (files land under `{dir}/{request-id}/` with sequential names and an `upload.json` manifest).

> [!WARNING]
> This demo omits authentication so it runs standalone. Protect writable upload routes with [`authz`](../../docs/reference/plugins/authz.md) or an upstream auth gateway in production, and serve untrusted uploads with `Content-Disposition: attachment` or from a separate origin.

```sh
mise run example-filebrowser
```

Then open http://localhost:9004/

```sh
mise run test-example-filebrowser
```
