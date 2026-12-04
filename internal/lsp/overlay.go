package lsp

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/spf13/afero"
)

// overlayFS layers unsaved in-memory editor buffers on top of a base afero.Fs
// without touching disk. Newly created unsaved files also appear in directory
// listings so fs.WalkDir discovers them.
type overlayFS struct {
	afero.Fs
	files map[string][]byte // keyed by clean slash-relative path without leading '/'
}

func newOverlayFS(base afero.Fs, docs map[string][]byte) afero.Fs {
	if len(docs) == 0 {
		return base
	}
	cp := make(map[string][]byte, len(docs))
	for k, v := range docs {
		clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(k, "\\", "/")), "/")
		if clean == "" || clean == "." {
			continue
		}
		cp[clean] = v
	}
	return &overlayFS{Fs: base, files: cp}
}

func (o *overlayFS) norm(name string) string {
	clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(name, "\\", "/")), "/")
	if clean == "." {
		return ""
	}
	return clean
}

func (o *overlayFS) Open(name string) (afero.File, error) {
	key := o.norm(name)
	if data, ok := o.files[key]; ok {
		return newMemFile(path.Base(key), data), nil
	}
	f, err := o.Fs.Open(name)
	if err != nil {
		// Synthesize virtual directories needed to reach unsaved files.
		if o.hasDirPrefix(key) {
			return &overlayDir{name: key, entries: o.dirEntries(key, nil)}, nil
		}
		return nil, err
	}
	fi, statErr := f.Stat()
	if statErr == nil && fi.IsDir() {
		baseEntries, readErr := f.Readdir(-1)
		_ = f.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, readErr
		}
		return &overlayDir{name: key, entries: o.dirEntries(key, baseEntries)}, nil
	}
	return f, nil
}

func (o *overlayFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_APPEND|os.O_CREATE|os.O_TRUNC) != 0 {
		return nil, os.ErrPermission
	}
	return o.Open(name)
}

func (o *overlayFS) Stat(name string) (os.FileInfo, error) {
	key := o.norm(name)
	if data, ok := o.files[key]; ok {
		return memFileInfo{name: path.Base(key), size: int64(len(data))}, nil
	}
	fi, err := o.Fs.Stat(name)
	if err != nil && o.hasDirPrefix(key) {
		return memFileInfo{name: path.Base(key), isDir: true}, nil
	}
	return fi, err
}

func (o *overlayFS) hasDirPrefix(dir string) bool {
	if dir == "" {
		return len(o.files) > 0
	}
	prefix := dir + "/"
	for k := range o.files {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

func (o *overlayFS) dirEntries(dir string, base []os.FileInfo) []os.FileInfo {
	byName := make(map[string]os.FileInfo, len(base))
	for _, e := range base {
		byName[e.Name()] = e
	}
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	for k, data := range o.files {
		if prefix != "" && !strings.HasPrefix(k, prefix) {
			continue
		}
		rest := strings.TrimPrefix(k, prefix)
		if rest == "" {
			continue
		}
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			sub := rest[:slash]
			if _, exists := byName[sub]; !exists {
				byName[sub] = memFileInfo{name: sub, isDir: true}
			}
		} else {
			byName[rest] = memFileInfo{name: rest, size: int64(len(data))}
		}
	}
	out := make([]os.FileInfo, 0, len(byName))
	for _, fi := range byName {
		out = append(out, fi)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

type memFileInfo struct {
	name  string
	size  int64
	isDir bool
}

func (m memFileInfo) Name() string { return m.name }
func (m memFileInfo) Size() int64  { return m.size }
func (m memFileInfo) Mode() fs.FileMode {
	if m.isDir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (m memFileInfo) ModTime() time.Time { return time.Time{} }
func (m memFileInfo) IsDir() bool        { return m.isDir }
func (m memFileInfo) Sys() any           { return nil }

type memFile struct {
	*bytes.Reader
	name string
	size int64
}

func newMemFile(name string, data []byte) *memFile {
	return &memFile{Reader: bytes.NewReader(data), name: name, size: int64(len(data))}
}

func (f *memFile) Close() error                       { return nil }
func (f *memFile) Name() string                       { return f.name }
func (f *memFile) Stat() (os.FileInfo, error)         { return memFileInfo{name: f.name, size: f.size}, nil }
func (f *memFile) Readdir(int) ([]os.FileInfo, error) { return nil, os.ErrInvalid }
func (f *memFile) Readdirnames(int) ([]string, error) { return nil, os.ErrInvalid }
func (f *memFile) Sync() error                        { return nil }
func (f *memFile) Truncate(int64) error               { return os.ErrPermission }
func (f *memFile) Write([]byte) (int, error)          { return 0, os.ErrPermission }
func (f *memFile) WriteAt([]byte, int64) (int, error) { return 0, os.ErrPermission }
func (f *memFile) WriteString(string) (int, error)    { return 0, os.ErrPermission }

type overlayDir struct {
	name    string
	entries []os.FileInfo
	offset  int
}

func (d *overlayDir) Close() error               { return nil }
func (d *overlayDir) Name() string               { return d.name }
func (d *overlayDir) Stat() (os.FileInfo, error) { return memFileInfo{name: path.Base(d.name), isDir: true}, nil }
func (d *overlayDir) Read([]byte) (int, error)   { return 0, io.EOF }
func (d *overlayDir) ReadAt([]byte, int64) (int, error) {
	return 0, io.EOF
}
func (d *overlayDir) Seek(int64, int) (int64, error) { return 0, nil }
func (d *overlayDir) Readdir(count int) ([]os.FileInfo, error) {
	if count <= 0 {
		out := d.entries[d.offset:]
		d.offset = len(d.entries)
		return out, nil
	}
	if d.offset >= len(d.entries) {
		return nil, io.EOF
	}
	end := min(d.offset+count, len(d.entries))
	out := d.entries[d.offset:end]
	d.offset = end
	return out, nil
}
func (d *overlayDir) Readdirnames(count int) ([]string, error) {
	entries, err := d.Readdir(count)
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names, err
}
func (d *overlayDir) Sync() error                        { return nil }
func (d *overlayDir) Truncate(int64) error               { return os.ErrPermission }
func (d *overlayDir) Write([]byte) (int, error)          { return 0, os.ErrPermission }
func (d *overlayDir) WriteAt([]byte, int64) (int, error) { return 0, os.ErrPermission }
func (d *overlayDir) WriteString(string) (int, error)    { return 0, os.ErrPermission }
