# Provider: `fs`

Package: [`providers/dotfs`](https://pkg.go.dev/github.com/infogulch/xtemplate/providers/dotfs) · Provider type: `"fs"` · Caddyfile module: `xtemplate.providers.fs`

Exposes a rooted filesystem to templates (read-only by default, with opt-in streaming multipart uploads when `writable: true`).

## Capabilities

`DotProvider`, `Initializer`, `Finalizer`.

## Configuration

| JSON field | Caddyfile key | Type | Default | Notes |
|---|---|---|---|---|
| `name` | `<field>` token | `string` | *(required)* | Exported dot field name (e.g. `"FS"` → `.FS`). |
| `path` | `path` | `string` | `""` | Root directory on disk (ignored when Go `FS` is injected). `Init` stats `.` and fails if missing. |
| `writable` | `writable` | `bool` | `false` | When `false`, wraps the store in `ReadOnlyFs` and exposes `DotFs` (read-only). When `true`, exposes `DotFsRW` (adds `ReceiveFiles`) and probes create + delete on the provider root during `Init`. |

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
provider fs FS {
	path     data
	writable true
}
```

### Go

```go
dotfs.WithFs("FS", afs)         // read-only (wrapped in afero.NewReadOnlyFs)
dotfs.WithFsWritable("FS", afs) // writable (exposes DotFsRW + Init write probe)
```

## Template API

### Read methods (`DotFs`, also embedded in `DotFsRW`)

| Method | Signature | Behavior |
|---|---|---|
| `Read` | `(name string) (string, error)` | Reads the entire file relative to the provider root as a string. |
| `ReadDir` | `(path string) ([]fs.FileInfo, error)` | Lists directory entries sorted by filename. |
| `Open` | `(filename string) (afero.File, error)` | Opens a file (usable with `.Resp.ServeContent`) and tracks it so `Finalizer` closes it at end of request. |
| `Stat` | `(filename string) (fs.FileInfo, error)` | Returns `fs.FileInfo` for a path. |
| `Exists` | `(filename string) bool` | Reports whether `filename` exists. |
| `ExistsDir` | `(dirname string) bool` | Reports whether `dirname` exists and is a directory. |
| `Chroot` | `(path string) (DotFs / DotFsRW, error)` | Returns a scoped handle rooted at `path` (errors if `path` does not exist). Shares file tracking and upload state with the parent. |

### Upload method (`DotFsRW`, only when `writable: true`)

| Method | Signature | Behavior |
|---|---|---|
| `ReceiveFiles` | `(dir string, maxFiles, maxBytes int) (UploadResult, error)` | Streams a `multipart/form-data` request body into `{dir}/{request-id}/` and returns `UploadResult{Dir string, Files []UploadedFile}`. |

`UploadedFile` fields: `FormName`, `OriginalName`, `StoredName`, `Size`, `ContentType`.

## Upload semantics and security notes

- `ReceiveFiles` streams via `MultipartReader` (bounded by `http.MaxBytesReader` at `maxBytes`) rather than buffering the full upload in memory.
- File parts are stored under `{dir}/{request-id}/` with sequential basenames (`00.jpg`, `01.upload`, …) — client paths are never used as filenames. Extensions are kept only when 1–20 alphanumeric ASCII characters (lowercased); otherwise `.upload` is used.
- `dir` must be a relative path without `..` under the provider root. On failure after directory creation, the request directory is removed best-effort.
- Non-file form parts are seeded onto the request so `{{.Req.FormValue}}` works **after** `ReceiveFiles`. Always call `ReceiveFiles` **before** `.Req.FormValue` or `.Req.ParseMultipartForm`; a second call on the same request errors.
- `upload.json` is written last containing file metadata only (text form fields are omitted so secrets are not written to disk).
- Protect upload routes with [`authz`](authz.md) or an upstream auth layer; when `writable: true`, the provider root itself (not only a subdirectory) must be writable for the `Init` probe to pass.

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
