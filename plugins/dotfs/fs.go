// Package dotfs is the core filesystem [xtemplate] dot provider (type "fs").
//
// # Config
//
// JSON / provider config fields:
//
//   - name (required): dot field name, e.g. "FS" → {{.FS}}
//   - path: root directory on disk when FS is not injected in Go
//   - writable (bool, default false): when true, the per-request value is
//     [DotFSRW] (read methods plus [DotFSRW.ReceiveFiles]); when false, [DotFS]
//     only and the store is wrapped with [afero.NewReadOnlyFs]
//
// Go: [WithFS]. Caddyfile: writable true inside
// provider fs … { }.
//
// When writable is true, [DotFSConfig.Init] probes that the provider root can
// create and delete a file; instance load fails otherwise. The root itself must
// be writable (not only a subdirectory). Put auth in front of open upload routes.
//
// # Read API ([DotFS] / embedded in [DotFSRW])
//
// Read, ReadDir, Open, Stat, Exists, ExistsDir, Chroot.
//
// # Upload API ([DotFSRW.ReceiveFiles])
//
// Template signature: ReceiveFiles dir maxFiles maxBytes → [UploadResult]
//
// All three arguments are required. Streams multipart/form-data (MultipartReader,
// not ParseMultipartForm) so large files are not fully buffered in memory.
//
//   - File parts (non-empty client filename) are stored under {dir}/{request-id}/
//     with sequential basenames (00.jpg, 01.upload, …)—never the client path.
//   - Non-file parts are seeded onto the request Form/PostForm/MultipartForm.Value
//     so {{.Req.FormValue}} works after ReceiveFiles. Call ReceiveFiles before
//     FormValue or ParseMultipartForm; a second call on the same request errors.
//   - upload.json is written last with file metadata only (no text form fields;
//     those may hold secrets). Original filenames appear in the manifest for
//     debugging and may themselves be sensitive.
//   - Stored extension: path.Ext of the original basename; body length 1–20 and
//     charset [a-zA-Z0-9], lowercased; otherwise .upload.
//   - dir must be a relative path without ".." under the provider root.
//   - On failure after mkdir, the request directory is removed best-effort.
//
// Success and failure are logged at debug on the request logger.
//
// Example:
//
//	{{- define "POST /upload"}}
//	{{$u := .FS.ReceiveFiles "uploads" 10 10485760}}
//	{{$title := .Req.FormValue "title"}}
//	{{.Resp.AddHeader "Location" (printf "/files/%s" $u.Dir)}}
//	{{.Resp.ReturnStatus 303}}
//	{{end}}
//
// Runnable demo (list, read, and upload): examples/filebrowser.
package dotfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/infogulch/xtemplate"
	"github.com/spf13/afero"
)

const (
	maxPooledBufCap     = 64 << 10 // 64 KiB; drop larger buffers instead of pinning in bufPool
	maxReadBufferGrow   = 1 << 24  // 16 MiB pre-allocation cap for Read
	defaultMaxReadBytes = 64 << 20 // 64 MiB default safety cap for DotFS.Read
)

var bufPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func init() {
	xtemplate.RegisterPlugin("fs", func() xtemplate.Plugin { return &DotFSConfig{} })
}

// WithFS creates an [xtemplate.Option] that adds a filesystem dot provider to
// the config. cfg is copied by value when WithFS is called; each Instance /
// Reload build gets a fresh [DotFSConfig]. Set either cfg.FS or cfg.Path (or
// leave both empty to root at "."). Set cfg.Writable to enable [DotFSRW] and
// [DotFSRW.ReceiveFiles].
func WithFS(cfg DotFSConfig) xtemplate.Option {
	return xtemplate.WithPlugin(func() xtemplate.Plugin {
		cp := cfg
		cp.root = nil
		cp.closeOnce = nil
		return &cp
	})
}

// DotFSConfig configures an xtemplate dot field to provide file system access
// to templates.
//
// When Writable is false (default), the template field is a [DotFS] with
// read-only methods and the backing FS is wrapped with [afero.NewReadOnlyFs].
// When Writable is true, the field is a [DotFSRW] that includes [DotFSRW.ReceiveFiles],
// and Init probes that the root can create and delete files. The provider root
// must be writable when Writable is true (not only a subdirectory).
type DotFSConfig struct {
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	Writable bool     `json:"writable"`
	FS       afero.Fs `json:"-"`

	root      *os.Root
	closeOnce func() error
}

var (
	_ xtemplate.DotProvider = &DotFSConfig{}
	_ xtemplate.Initializer = &DotFSConfig{}
	_ xtemplate.Finalizer   = &DotFSConfig{}
	_ xtemplate.Closer      = &DotFSConfig{}
)

func (c *DotFSConfig) FieldName() string { return c.Name }

func (p *DotFSConfig) Prototype() any {
	if p.Writable {
		return DotFSRW{}
	}
	return DotFS{}
}

func (p *DotFSConfig) Init(ctx context.Context) error {
	if p.FS == nil {
		dir := p.Path
		if dir == "" {
			dir = "."
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			return fmt.Errorf("failed to open fs root %q: %w", p.Path, err)
		}
		p.root = root
		p.closeOnce = sync.OnceValue(root.Close)
		p.FS = &osRootFS{root: root}
	}

	if !p.Writable {
		if _, ok := p.FS.(*afero.ReadOnlyFs); !ok {
			p.FS = afero.NewReadOnlyFs(p.FS)
		}
		return nil
	}

	if err := probeWritable(p.FS, p.rootHint()); err != nil {
		_ = p.Close()
		return err
	}
	return nil
}

// Close releases the underlying [os.Root] handle if one was opened by [Init].
func (p *DotFSConfig) Close() error {
	if p.closeOnce != nil {
		return p.closeOnce()
	}
	return nil
}

func (p *DotFSConfig) rootHint() string {
	if p.Path != "" {
		return p.Path
	}
	if p.Name != "" {
		return p.Name
	}
	return "(injected FS)"
}

// probeWritable verifies the backing FS can create and delete a file under the
// provider root. Called only from Init when writable is true.
func probeWritable(afs afero.Fs, pathHint string) error {
	if _, ok := afs.(*afero.ReadOnlyFs); ok {
		return fmt.Errorf("fs provider root %q is wrapped with ReadOnlyFs; writable: true requires a writable filesystem", pathHint)
	}

	name := ".xtemplate-write-probe-" + uuid.NewString()
	f, err := afs.Create(name)
	if err != nil {
		return fmt.Errorf("fs provider root %q is not writable (create probe failed): %w", pathHint, err)
	}
	// Best-effort remove on any exit path (including panic) so the probe file
	// does not linger when possible.
	removed := false
	defer func() {
		if !removed {
			_ = afs.Remove(name)
		}
	}()
	if err := f.Close(); err != nil {
		return fmt.Errorf("fs provider root %q is not writable (close probe failed): %w", pathHint, err)
	}
	if err := afs.Remove(name); err != nil {
		return fmt.Errorf("fs provider root %q is not writable (remove probe failed): %w", pathHint, err)
	}
	removed = true
	return nil
}

func (p *DotFSConfig) Value(w http.ResponseWriter, r *http.Request) (any, error) {
	opened := make([]afero.File, 0)
	base := DotFS{
		fs:     p.FS,
		log:    xtemplate.Logger(r.Context()),
		opened: &opened,
	}
	if p.Writable {
		received := false
		return DotFSRW{
			DotFS:    base,
			w:        w,
			r:        r,
			received: &received,
		}, nil
	}
	return base, nil
}

func (p *DotFSConfig) Finalize(a any, err error) error {
	var d DotFS
	switch v := a.(type) {
	case DotFS:
		d = v
	case DotFSRW:
		d = v.DotFS
	default:
		return err
	}

	if d.opened == nil {
		return err
	}
	var errs []error
	for _, file := range *d.opened {
		if cerr := file.Close(); cerr != nil && !errors.Is(cerr, fs.ErrClosed) {
			errs = append(errs, cerr)
		}
	}
	*d.opened = nil
	if len(errs) != 0 {
		d.log.Warn("failed to close files", slog.Any("errors", errors.Join(errs...)))
	}
	return err
}

// DotFS provides read-only template access to a filesystem rooted at a
// configured path. Write/upload methods are not present; use [DotFSRW] via
// writable: true.
type DotFS struct {
	fs  afero.Fs
	log *slog.Logger
	// opened is a request-scoped slice pointer shared across Chroot copies so
	// every file opened during template execution is closed in Finalize without
	// hashing arbitrary afero.File interface values in a map.
	opened *[]afero.File
}

// DotFSRW embeds [DotFS] for the shared read method set and adds request-scoped
// state for [DotFSRW.ReceiveFiles]. Returned when the fs provider is configured
// with writable: true.
type DotFSRW struct {
	DotFS
	w http.ResponseWriter
	r *http.Request
	// received is a pointer so Chroot copies share the one-call-per-request flag.
	received *bool
}

// Chroot returns a copy of the filesystem with root changed to path.
func (d DotFS) Chroot(dir string) (DotFS, error) {
	clean, err := cleanRelPath(dir)
	if err != nil {
		return DotFS{}, fmt.Errorf("failed to chroot to %#v: %w", dir, err)
	}
	fi, err := d.fs.Stat(clean)
	if err != nil {
		return DotFS{}, fmt.Errorf("failed to chroot to %#v: %w", dir, err)
	}
	if !fi.IsDir() {
		return DotFS{}, fmt.Errorf("failed to chroot to %#v: not a directory", dir)
	}
	return DotFS{
		fs:     &subFS{base: d.fs, prefix: clean},
		log:    d.log,
		opened: d.opened,
	}, nil
}

// Chroot returns a copy of the filesystem with root changed to path. The
// result remains writable under the chroot and shares upload request state
// with the parent.
func (d DotFSRW) Chroot(dir string) (DotFSRW, error) {
	base, err := d.DotFS.Chroot(dir)
	if err != nil {
		return DotFSRW{}, err
	}
	return DotFSRW{
		DotFS:    base,
		w:        d.w,
		r:        d.r,
		received: d.received,
	}, nil
}

// ReadDir reads the directory named by dirname and returns a list of directory
// entries sorted by filename.
func (d DotFS) ReadDir(dir string) ([]fs.FileInfo, error) {
	clean, err := cleanRelPath(dir)
	if err != nil {
		return nil, err
	}
	return afero.ReadDir(d.fs, clean)
}

// Exists returns true if filename can be opened successfully.
func (d DotFS) Exists(filename string) bool {
	clean, err := cleanRelPath(filename)
	if err != nil {
		return false
	}
	_, err = d.fs.Stat(clean)
	return err == nil
}

// ExistsDir returns true if dirname exists and is a directory.
func (d DotFS) ExistsDir(dirname string) bool {
	clean, err := cleanRelPath(dirname)
	if err != nil {
		return false
	}
	s, err := d.fs.Stat(clean)
	return err == nil && s.IsDir()
}

// Stat returns Stat of a filename.
//
// Note: if you intend to read the file afterwards, calling .Open instead may
// be more efficient.
func (d DotFS) Stat(filename string) (fs.FileInfo, error) {
	clean, err := cleanRelPath(filename)
	if err != nil {
		return nil, err
	}
	return d.fs.Stat(clean)
}

// Read returns the contents of a filename relative to the FS root as a string.
// An optional maxBytes argument caps how many bytes may be read into memory
// (default 64 MiB).
func (d DotFS) Read(name string, maxBytes ...int64) (string, error) {
	limit := int64(defaultMaxReadBytes)
	switch len(maxBytes) {
	case 0:
	case 1:
		if maxBytes[0] <= 0 {
			return "", fmt.Errorf("Read: maxBytes must be positive, got %d", maxBytes[0])
		}
		limit = maxBytes[0]
	default:
		return "", fmt.Errorf("Read: expected at most one maxBytes argument, got %d", len(maxBytes))
	}

	clean, err := cleanRelPath(name)
	if err != nil {
		return "", err
	}

	file, err := d.fs.Open(clean)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()

	stat, err := file.Stat()
	if err != nil {
		return "", err
	}
	if stat.IsDir() {
		return "", fmt.Errorf("read %s: is a directory", clean)
	}
	if stat.Size() > limit {
		return "", fmt.Errorf("read %s: file size %d exceeds limit %d", clean, stat.Size(), limit)
	}

	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer func() {
		if buf.Cap() <= maxPooledBufCap {
			bufPool.Put(buf)
		}
	}()

	if sz := stat.Size(); sz > 0 {
		if sz > maxReadBufferGrow {
			sz = maxReadBufferGrow
		}
		buf.Grow(int(sz))
	}

	n, err := io.Copy(buf, io.LimitReader(file, limit+1))
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", fmt.Errorf("read %s: file exceeds limit %d bytes", clean, limit)
	}

	return buf.String(), nil
}

// Open opens the named file and tracks it for cleanup at end-of-request.
func (d DotFS) Open(filename string) (afero.File, error) {
	clean, err := cleanRelPath(filename)
	if err != nil {
		return nil, fmt.Errorf("failed to open file at path %#v: %w", filename, err)
	}
	file, err := d.fs.Open(clean)
	if err != nil {
		return nil, fmt.Errorf("failed to open file at path %#v: %w", filename, err)
	}

	d.log.Debug("opened file", slog.String("filename", filename))
	if d.opened != nil {
		*d.opened = append(*d.opened, file)
	}

	return file, nil
}

// cleanRelPath validates and normalizes a path relative to a confined root.
// Empty string normalizes to ".". Rejects absolute paths, "..", backslashes,
// drive letters, and NUL bytes.
func cleanRelPath(p string) (string, error) {
	if p == "" {
		return ".", nil
	}
	if strings.ContainsRune(p, 0) || strings.Contains(p, "\\") {
		return "", fmt.Errorf("invalid path %q", p)
	}
	if strings.HasPrefix(p, "/") || (len(p) >= 2 && p[1] == ':') {
		return "", fmt.Errorf("path must be relative: %q", p)
	}
	cleaned := path.Clean(p)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("path escapes root: %q", p)
	}
	return cleaned, nil
}

// osRootFS adapts stdlib *os.Root to afero.Fs for kernel-enforced confinement.
type osRootFS struct {
	root *os.Root
}

func (f *osRootFS) Create(name string) (afero.File, error) {
	clean, err := cleanRelPath(name)
	if err != nil {
		return nil, err
	}
	return f.root.Create(clean)
}

func (f *osRootFS) Mkdir(name string, perm os.FileMode) error {
	clean, err := cleanRelPath(name)
	if err != nil {
		return err
	}
	return f.root.Mkdir(clean, perm)
}

func (f *osRootFS) MkdirAll(p string, perm os.FileMode) error {
	clean, err := cleanRelPath(p)
	if err != nil {
		return err
	}
	return f.root.MkdirAll(clean, perm)
}

func (f *osRootFS) Open(name string) (afero.File, error) {
	clean, err := cleanRelPath(name)
	if err != nil {
		return nil, err
	}
	return f.root.Open(clean)
}

func (f *osRootFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	clean, err := cleanRelPath(name)
	if err != nil {
		return nil, err
	}
	return f.root.OpenFile(clean, flag, perm)
}

func (f *osRootFS) Remove(name string) error {
	clean, err := cleanRelPath(name)
	if err != nil {
		return err
	}
	return f.root.Remove(clean)
}

func (f *osRootFS) RemoveAll(p string) error {
	clean, err := cleanRelPath(p)
	if err != nil {
		return err
	}
	return f.root.RemoveAll(clean)
}

func (f *osRootFS) Rename(oldname, newname string) error {
	oldClean, err := cleanRelPath(oldname)
	if err != nil {
		return err
	}
	newClean, err := cleanRelPath(newname)
	if err != nil {
		return err
	}
	return f.root.Rename(oldClean, newClean)
}

func (f *osRootFS) Stat(name string) (os.FileInfo, error) {
	clean, err := cleanRelPath(name)
	if err != nil {
		return nil, err
	}
	return f.root.Stat(clean)
}

func (f *osRootFS) Name() string { return "osRootFS" }

func (f *osRootFS) Chmod(name string, mode os.FileMode) error {
	clean, err := cleanRelPath(name)
	if err != nil {
		return err
	}
	return f.root.Chmod(clean, mode)
}

func (f *osRootFS) Chown(name string, uid, gid int) error {
	clean, err := cleanRelPath(name)
	if err != nil {
		return err
	}
	return f.root.Chown(clean, uid, gid)
}

func (f *osRootFS) Chtimes(name string, atime, mtime time.Time) error {
	clean, err := cleanRelPath(name)
	if err != nil {
		return err
	}
	return f.root.Chtimes(clean, atime, mtime)
}

// subFS confines an afero.Fs to a validated relative subdirectory without
// afero.BasePathFs's prefix-escape and "."-escape bugs.
type subFS struct {
	base   afero.Fs
	prefix string
}

func (s *subFS) join(name string) (string, error) {
	clean, err := cleanRelPath(name)
	if err != nil {
		return "", err
	}
	if s.prefix == "." {
		return clean, nil
	}
	if clean == "." {
		return s.prefix, nil
	}
	return path.Join(s.prefix, clean), nil
}

func (s *subFS) Create(name string) (afero.File, error) {
	p, err := s.join(name)
	if err != nil {
		return nil, err
	}
	return s.base.Create(p)
}

func (s *subFS) Mkdir(name string, perm os.FileMode) error {
	p, err := s.join(name)
	if err != nil {
		return err
	}
	return s.base.Mkdir(p, perm)
}

func (s *subFS) MkdirAll(dir string, perm os.FileMode) error {
	p, err := s.join(dir)
	if err != nil {
		return err
	}
	return s.base.MkdirAll(p, perm)
}

func (s *subFS) Open(name string) (afero.File, error) {
	p, err := s.join(name)
	if err != nil {
		return nil, err
	}
	return s.base.Open(p)
}

func (s *subFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	p, err := s.join(name)
	if err != nil {
		return nil, err
	}
	return s.base.OpenFile(p, flag, perm)
}

func (s *subFS) Remove(name string) error {
	p, err := s.join(name)
	if err != nil {
		return err
	}
	return s.base.Remove(p)
}

func (s *subFS) RemoveAll(dir string) error {
	p, err := s.join(dir)
	if err != nil {
		return err
	}
	return s.base.RemoveAll(p)
}

func (s *subFS) Rename(oldname, newname string) error {
	oldP, err := s.join(oldname)
	if err != nil {
		return err
	}
	newP, err := s.join(newname)
	if err != nil {
		return err
	}
	return s.base.Rename(oldP, newP)
}

func (s *subFS) Stat(name string) (os.FileInfo, error) {
	p, err := s.join(name)
	if err != nil {
		return nil, err
	}
	return s.base.Stat(p)
}

func (s *subFS) Name() string { return "subFS" }

func (s *subFS) Chmod(name string, mode os.FileMode) error {
	p, err := s.join(name)
	if err != nil {
		return err
	}
	return s.base.Chmod(p, mode)
}

func (s *subFS) Chown(name string, uid, gid int) error {
	p, err := s.join(name)
	if err != nil {
		return err
	}
	return s.base.Chown(p, uid, gid)
}

func (s *subFS) Chtimes(name string, atime, mtime time.Time) error {
	p, err := s.join(name)
	if err != nil {
		return err
	}
	return s.base.Chtimes(p, atime, mtime)
}
