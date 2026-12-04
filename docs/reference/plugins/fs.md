# Plugin: `fs`

Package: [`plugins/dotfs`](https://pkg.go.dev/github.com/infogulch/xtemplate/plugins/dotfs) · Plugin type: `"fs"` · Caddyfile module: `xtemplate.plugins.fs`

Exposes a rooted filesystem to templates (read-only by default, with opt-in streaming multipart uploads when `writable: true`).

## Capabilities

`DotProvider`, `Initializer`, `Finalizer`, `Closer`, `Documenter`.

## Configuration

| JSON field | Caddyfile key | Type | Default | Notes |
|---|---|---|---|---|
| `name` | `<field>` token | `string` | *(required)* | Exported dot field name (e.g. `"FS"` → `.FS`). |
| `path` | `path` | `string` | `""` | Root directory on disk, confined against symlink escape via `os.OpenRoot` (ignored when Go `FS` is injected). `Init` stats `.` and fails if missing. |
| `writable` | `writable` | `bool` | `false` | When `false`, wraps the store in `ReadOnlyFs` and exposes `DotFS` (read-only). When `true`, exposes `DotFSRW` (adds `ReceiveFiles`) and probes create + delete on the plugin root during `Init`. |
| *(Go only)* `FS` | — | `afero.Fs` | `nil` | Injected filesystem (takes precedence over `path`). |

### JSON

```json
{
  "type": "fs",
  "name": "FS",
  "path": "data",
  "writable": false
}
```

### Caddyfile

```Caddyfile
plugin fs FS {
	path     data
	writable true
}
```

### Go

```go
dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", FS: afs})                 // read-only (wrapped in afero.NewReadOnlyFs)
dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", FS: afs, Writable: true}) // writable (exposes DotFSRW + Init write probe)
```

## Template API

### Read methods (`DotFS`, also embedded in `DotFSRW`)

| Method | Signature | Behavior |
|---|---|---|
| `Read` | `(name string, maxBytes ...int64) (string, error)` | Reads `name` relative to the plugin root as a string (bounded to 16 MiB `DefaultMaxReadBytes` by default; pass a positive `maxBytes` to override). |
| `ReadDir` | `(path string) ([]fs.FileInfo, error)` | Lists directory entries sorted by filename. |
| `Open` | `(filename string) (afero.File, error)` | Opens a file (usable with `.Resp.ServeContent`) and tracks it so `Finalizer` closes it at end of request. |
| `Stat` | `(filename string) (fs.FileInfo, error)` | Returns `fs.FileInfo` for a path. |
| `Exists` | `(filename string) bool` | Reports whether `filename` exists. |
| `ExistsDir` | `(dirname string) bool` | Reports whether `dirname` exists and is a directory. |
| `Chroot` | `(dir string) (DotFS / DotFSRW, error)` | Returns a scoped handle rooted at `dir` (errors if `dir` does not exist or is not a directory). Shares file tracking and upload state with the parent. |

### Upload method (`DotFSRW`, only when `writable: true`)

| Method | Signature | Behavior |
|---|---|---|
| `ReceiveFiles` | `(dir string, maxFiles int, maxBytes int64) (UploadResult, error)` | Streams a `multipart/form-data` request body into `{dir}/{request-id}/` and returns `UploadResult{Dir string, Files []UploadedFile}`. |

`UploadedFile` fields: `FormName`, `OriginalName`, `StoredName`, `Size`, `ContentType`.

## Upload semantics and security notes

- `ReceiveFiles` streams via `MultipartReader` (bounded by `http.MaxBytesReader` at `maxBytes`) rather than buffering the full upload in memory.
- File parts are stored under `{dir}/{request-id}/` with sequential basenames (`00.jpg`, `01.upload`, …) — client paths are never used as filenames. Extensions are kept only when 1–20 alphanumeric ASCII characters (lowercased); otherwise `.upload` is used.
- `dir` must be a relative path without `..` under the provider root. On failure after directory creation, the request directory is removed best-effort.
- Non-file form parts are seeded onto the request so `{{.Req.FormValue}}` works **after** `ReceiveFiles`. Always call `ReceiveFiles` **before** `.Req.FormValue` or `.Req.ParseMultipartForm`; a second call on the same request errors.
- `upload.json` is written last containing file metadata only (text form fields are omitted so secrets are not written to disk).
- Protect upload routes with [`authz`](authz.md) or an upstream auth layer; when `writable: true`, the plugin root itself (not only a subdirectory) must be writable for the `Init` probe to pass. Never serve untrusted uploaded files inline from your main app origin without `Content-Disposition: attachment` or strict content-type allowlisting.

## Example

```html
{{- define "POST /upload"}}
{{$u := .FS.ReceiveFiles "uploads" 10 10485760}}
{{$title := .Req.FormValue "title"}}
{{.Resp.AddHeader "Location" (printf "/files/%s" $u.Dir)}}
{{.Resp.ReturnStatus 303}}
{{end}}
```

Complete app: [`examples/filebrowser`](../../../examples/filebrowser/).
