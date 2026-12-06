package dotfs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/afero"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/plugins/dotfs"
)

func newMemFS(t *testing.T, files map[string]string) afero.Fs {
	t.Helper()
	fs := afero.NewMemMapFs()
	for name, content := range files {
		if err := afero.WriteFile(fs, name, []byte(content), 0644); err != nil {
			t.Fatalf("failed to write file %q to mem fs: %v", name, err)
		}
	}
	return fs
}

func buildInstance(t *testing.T, files map[string]string, opts ...xtemplate.Option) *xtemplate.Instance {
	t.Helper()
	fs := newMemFS(t, files)
	cfg, err := xtemplate.New().Options(append([]xtemplate.Option{xtemplate.WithTemplateFS(fs)}, opts...)...)
	if err != nil {
		t.Fatalf("failed to apply options: %v", err)
	}
	inst, err := cfg.Instance()
	if err != nil {
		t.Fatalf("failed to build instance: %v", err)
	}
	return inst
}

func doRequest(inst *xtemplate.Instance, method, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, target, nil)
	inst.ServeHTTP(w, r)
	return w
}

func TestFSPlugin(t *testing.T) {
	dataFS := newMemFS(t, map[string]string{
		"message.txt": "FILE-CONTENT",
	})
	inst := buildInstance(t,
		map[string]string{
			"read.html": `{{.Files.Read "message.txt"}}`,
		},
		dotfs.WithFS(dotfs.DotFSConfig{Name: "Files", FS: dataFS}),
	)

	w := doRequest(inst, http.MethodGet, "/read")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if body := w.Body.String(); !strings.Contains(body, "FILE-CONTENT") {
		t.Errorf("body = %q, want it to contain %q", body, "FILE-CONTENT")
	}
}

func TestInit_WritableProbeSucceedsAndNoLeftover(t *testing.T) {
	mem := afero.NewMemMapFs()
	cfg := &dotfs.DotFSConfig{Name: "FS", FS: mem, Writable: true}
	if err := cfg.Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	entries, err := afero.ReadDir(mem, ".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".xtemplate-write-probe-") {
			t.Errorf("probe file left behind: %s", e.Name())
		}
	}
}

func TestInit_WritableWithReadOnlyFsFails(t *testing.T) {
	mem := afero.NewMemMapFs()
	ro := afero.NewReadOnlyFs(mem)
	cfg := &dotfs.DotFSConfig{Name: "FS", FS: ro, Writable: true}
	err := cfg.Init(context.Background())
	if err == nil {
		t.Fatal("Init: expected error for ReadOnlyFs with writable:true")
	}
	if !strings.Contains(err.Error(), "ReadOnlyFs") && !strings.Contains(err.Error(), "not writable") {
		t.Errorf("Init error = %v, want mention of read-only/not writable", err)
	}
}

func TestInit_NonWritableWrapsReadOnly(t *testing.T) {
	mem := afero.NewMemMapFs()
	_ = afero.WriteFile(mem, "a.txt", []byte("x"), 0644)
	cfg := &dotfs.DotFSConfig{Name: "FS", FS: mem, Writable: false}
	if err := cfg.Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, ok := cfg.FS.(*afero.ReadOnlyFs); !ok {
		t.Fatalf("FS type = %T, want *afero.ReadOnlyFs", cfg.FS)
	}
	if err := afero.WriteFile(cfg.FS, "b.txt", []byte("y"), 0644); err == nil {
		t.Fatal("expected write to fail on read-only wrapped FS")
	}
}

func TestWritableFalse_ReceiveFilesUnknownField(t *testing.T) {
	dataFS := newMemFS(t, nil)
	tplFS := newMemFS(t, map[string]string{
		"routes.html": `{{define "POST /upload"}}{{.FS.ReceiveFiles "uploads" 10 1000}}{{end}}`,
	})
	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateFS(tplFS),
		dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", FS: dataFS}),
	)
	if err != nil {
		t.Fatalf("Options: %v", err)
	}
	_, err = cfg.Instance()
	if err == nil {
		t.Fatal("Instance: want build error (ReceiveFiles not on read-only DotFs), got nil")
	}
	if !strings.Contains(err.Error(), "ReceiveFiles") {
		t.Errorf("error = %v, want mention of ReceiveFiles", err)
	}
}

func TestReceiveFiles_HappyPath(t *testing.T) {
	dataFS := newMemFS(t, nil)
	inst := buildInstance(t,
		map[string]string{
			"routes.html": `{{define "POST /upload"}}
{{- $u := .FS.ReceiveFiles "uploads" 10 10485760 -}}
dir={{$u.Dir}}
files={{len $u.Files}}
title={{.Req.FormValue "title"}}
stored={{(index $u.Files 0).StoredName}}
orig={{(index $u.Files 0).OriginalName}}
{{end}}`,
		},
		dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", FS: dataFS, Writable: true}),
	)

	body, ctype := multipartBody(t,
		map[string]string{"title": "My Title"},
		[]filePart{{field: "photo", name: "My Photo.JPG", data: []byte("jpeg-bytes")}},
	)
	w := postUpload(inst, body, ctype)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %q", w.Code, w.Body.String())
	}
	out := w.Body.String()
	if !strings.Contains(out, "title=My Title") {
		t.Errorf("body = %q, want FormValue title", out)
	}
	if !strings.Contains(out, "files=1") {
		t.Errorf("body = %q, want files=1", out)
	}
	if !strings.Contains(out, "stored=00.jpg") {
		t.Errorf("body = %q, want stored=00.jpg", out)
	}
	if !strings.Contains(out, "orig=My Photo.JPG") {
		t.Errorf("body = %q, want original name", out)
	}

	rootEntries, err := afero.ReadDir(dataFS, "uploads")
	if err != nil {
		t.Fatalf("uploads dir: %v", err)
	}
	if len(rootEntries) != 1 {
		t.Fatalf("want 1 request dir under uploads, got %d", len(rootEntries))
	}
	reqDir := path.Join("uploads", rootEntries[0].Name())
	entries, err := afero.ReadDir(dataFS, reqDir)
	if err != nil {
		t.Fatalf("ReadDir %s: %v", reqDir, err)
	}
	foundUploadJSON := false
	foundFile := false
	for _, e := range entries {
		switch {
		case e.Name() == "upload.json":
			foundUploadJSON = true
			raw, err := afero.ReadFile(dataFS, path.Join(reqDir, "upload.json"))
			if err != nil {
				t.Fatalf("read upload.json: %v", err)
			}
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("upload.json: %v", err)
			}
			if _, ok := m["fields"]; ok {
				t.Error("upload.json must not contain fields key")
			}
			if m["version"].(float64) != 1 {
				t.Errorf("version = %v, want 1", m["version"])
			}
			files, ok := m["files"].([]any)
			if !ok || len(files) != 1 {
				t.Fatalf("files = %v", m["files"])
			}
			f0 := files[0].(map[string]any)
			if f0["original_name"] != "My Photo.JPG" {
				t.Errorf("original_name = %v", f0["original_name"])
			}
			if f0["stored_name"] != "00.jpg" {
				t.Errorf("stored_name = %v, want 00.jpg", f0["stored_name"])
			}
		case strings.HasSuffix(e.Name(), ".jpg"):
			foundFile = true
			data, _ := afero.ReadFile(dataFS, path.Join(reqDir, e.Name()))
			if string(data) != "jpeg-bytes" {
				t.Errorf("file content = %q", data)
			}
		}
	}
	if !foundUploadJSON {
		t.Error("missing upload.json")
	}
	if !foundFile {
		t.Error("missing stored image file")
	}
	if !strings.Contains(out, "dir="+reqDir) {
		t.Errorf("body dir want %q in %q", reqDir, out)
	}
}

func TestReceiveFiles_ExtensionPolicy(t *testing.T) {
	cases := []struct {
		name    string
		orig    string
		wantExt string
	}{
		{"normal", "photo.PNG", ".png"},
		{"empty", "noext", ".upload"},
		{"long", "x." + strings.Repeat("a", 21), ".upload"},
		{"nonascii", "x.jpeǵ", ".upload"},
		{"dots", "archive.tar.gz", ".gz"},
		{"badchars", "x.foo-bar", ".upload"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataFS := newMemFS(t, nil)
			inst := buildInstance(t,
				map[string]string{
					"routes.html": `{{define "POST /upload"}}{{$u := .FS.ReceiveFiles "up" 5 10000}}{{(index $u.Files 0).StoredName}}{{end}}`,
				},
				dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", FS: dataFS, Writable: true}),
			)
			body, ctype := multipartBody(t, nil, []filePart{{field: "f", name: tc.orig, data: []byte("d")}})
			w := postUpload(inst, body, ctype)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d body = %q", w.Code, w.Body.String())
			}
			got := strings.TrimSpace(w.Body.String())
			if !strings.HasSuffix(got, tc.wantExt) {
				t.Errorf("StoredName = %q, want suffix %q", got, tc.wantExt)
			}
		})
	}
}

func TestReceiveFiles_TooManyFiles(t *testing.T) {
	dataFS := newMemFS(t, nil)
	inst := buildInstance(t,
		map[string]string{
			"routes.html": `{{define "POST /upload"}}{{.FS.ReceiveFiles "up" 1 10000}}{{end}}`,
		},
		dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", FS: dataFS, Writable: true}),
	)
	body, ctype := multipartBody(t, nil, []filePart{
		{field: "a", name: "a.txt", data: []byte("1")},
		{field: "b", name: "b.txt", data: []byte("2")},
	})
	w := postUpload(inst, body, ctype)
	if w.Code == http.StatusOK {
		t.Fatalf("expected error status, got 200 body=%q", w.Body.String())
	}
	if ents, _ := afero.ReadDir(dataFS, "up"); len(ents) != 0 {
		t.Errorf("expected cleaned up dirs, got %v", ents)
	}
}

func TestReceiveFiles_OversizeBody(t *testing.T) {
	dataFS := newMemFS(t, nil)
	inst := buildInstance(t,
		map[string]string{
			"routes.html": `{{define "POST /upload"}}{{.FS.ReceiveFiles "up" 10 32}}{{end}}`,
		},
		dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", FS: dataFS, Writable: true}),
	)
	big := bytes.Repeat([]byte("x"), 1000)
	body, ctype := multipartBody(t, nil, []filePart{{field: "f", name: "big.bin", data: big}})
	w := postUpload(inst, body, ctype)
	if w.Code == http.StatusOK {
		t.Fatalf("expected error for oversize, got 200")
	}
}

func TestReceiveFiles_DoubleCall(t *testing.T) {
	dataFS := newMemFS(t, nil)
	inst := buildInstance(t,
		map[string]string{
			"routes.html": `{{define "POST /upload"}}
{{$u := .FS.ReceiveFiles "up" 10 10000}}
{{.FS.ReceiveFiles "up" 10 10000}}
{{end}}`,
		},
		dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", FS: dataFS, Writable: true}),
	)
	body, ctype := multipartBody(t, map[string]string{"t": "1"}, []filePart{{field: "f", name: "a.txt", data: []byte("hi")}})
	w := postUpload(inst, body, ctype)
	if w.Code == http.StatusOK {
		t.Fatalf("expected error on double ReceiveFiles, got 200 body=%q", w.Body.String())
	}
}

func TestReceiveFiles_NonMultipart(t *testing.T) {
	dataFS := newMemFS(t, nil)
	inst := buildInstance(t,
		map[string]string{
			"routes.html": `{{define "POST /upload"}}{{.FS.ReceiveFiles "up" 10 10000}}{{end}}`,
		},
		dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", FS: dataFS, Writable: true}),
	)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader("x=y"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	inst.ServeHTTP(w, r)
	if w.Code == http.StatusOK {
		t.Fatalf("expected error for non-multipart, got 200")
	}
}

func TestReceiveFiles_MidStreamFailureCleansUp(t *testing.T) {
	base := afero.NewMemMapFs()
	// failAfter 2: Init write probe uses Create once; the next Create is the
	// stored upload file and should fail so the request dir is cleaned up.
	ffs := &failAfterNCreates{Fs: base, failAfter: 2}

	inst := buildInstance(t,
		map[string]string{
			"routes.html": `{{define "POST /upload"}}{{.FS.ReceiveFiles "up" 10 10000}}{{end}}`,
		},
		dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", FS: ffs, Writable: true}),
	)
	body, ctype := multipartBody(t, nil, []filePart{{field: "f", name: "a.txt", data: []byte("hi")}})
	w := postUpload(inst, body, ctype)
	if w.Code == http.StatusOK {
		t.Fatalf("expected failure, got 200")
	}
	if ents, err := afero.ReadDir(base, "up"); err == nil && len(ents) != 0 {
		t.Errorf("expected cleanup of request dir, still have %v", ents)
	}
}

func TestConfinement_OSRootAndChroot(t *testing.T) {
	parent := t.TempDir()
	rootDir := filepath.Join(parent, "uploads")
	siblingDir := filepath.Join(parent, "uploads-secret")
	if err := os.MkdirAll(filepath.Join(rootDir, "public"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rootDir, "public_secret"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "ok.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "public", "pub.txt"), []byte("pub"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "public_secret", "key.txt"), []byte("secret-sub"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siblingDir, "key.txt"), []byte("secret-sib"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(siblingDir, "key.txt"), filepath.Join(rootDir, "escape-link.txt")); err != nil {
		t.Fatal(err)
	}

	cfg := &dotfs.DotFSConfig{Name: "FS", Path: rootDir}
	if err := cfg.Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() {
		if err := cfg.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		// Idempotent second Close.
		if err := cfg.Close(); err != nil {
			t.Errorf("second Close: %v", err)
		}
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	val, err := cfg.Value(httptest.NewRecorder(), req)
	if err != nil {
		t.Fatalf("Value: %v", err)
	}
	d := val.(dotfs.DotFS)

	// Valid read works.
	if got, err := d.Read("ok.txt"); err != nil || got != "ok" {
		t.Fatalf("Read(ok.txt) = %q, %v; want ok, nil", got, err)
	}
	// Sibling prefix escape blocked.
	if _, err := d.Read("../uploads-secret/key.txt"); err == nil {
		t.Fatal("expected sibling escape Read to fail")
	}
	// Absolute path blocked.
	if _, err := d.Read(filepath.Join(siblingDir, "key.txt")); err == nil {
		t.Fatal("expected absolute path Read to fail")
	}
	// Symlink escaping root blocked by os.OpenRoot.
	if _, err := d.Read("escape-link.txt"); err == nil {
		t.Fatal("expected symlink escape Read to fail")
	}
	// Chroot on a regular file fails.
	if _, err := d.Chroot("ok.txt"); err == nil {
		t.Fatal("expected Chroot on regular file to fail")
	}
	// Chroot sibling escape blocked.
	sub, err := d.Chroot("public")
	if err != nil {
		t.Fatalf("Chroot(public): %v", err)
	}
	if got, err := sub.Read("pub.txt"); err != nil || got != "pub" {
		t.Fatalf("sub.Read(pub.txt) = %q, %v; want pub, nil", got, err)
	}
	if _, err := sub.Read("../public_secret/key.txt"); err == nil {
		t.Fatal("expected Chroot sibling escape Read to fail")
	}
}

func TestConfinement_DotPath(t *testing.T) {
	parent := t.TempDir()
	work := filepath.Join(parent, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "outside.txt"), []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)

	cfg := &dotfs.DotFSConfig{Name: "FS", Path: "."}
	if err := cfg.Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = cfg.Close() }()

	val, err := cfg.Value(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	d := val.(dotfs.DotFS)
	if _, err := d.Read("../outside.txt"); err == nil {
		t.Fatal("expected ../outside.txt escape on Path='.' to fail")
	}
}

func postUpload(inst *xtemplate.Instance, body *bytes.Buffer, ctype string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/upload", body)
	r.Header.Set("Content-Type", ctype)
	inst.ServeHTTP(w, r)
	return w
}

type filePart struct {
	field string
	name  string
	data  []byte
}

func multipartBody(t *testing.T, fields map[string]string, files []filePart) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range files {
		pw, err := mw.CreateFormFile(f.field, f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pw.Write(f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

// failAfterNCreates wraps an afero.Fs and fails Create after N successful creates.
type failAfterNCreates struct {
	afero.Fs
	failAfter int
	creates   int
}

func (f *failAfterNCreates) Create(name string) (afero.File, error) {
	f.creates++
	if f.creates >= f.failAfter {
		return nil, io.ErrUnexpectedEOF
	}
	return f.Fs.Create(name)
}

func TestDotFS_RealOSRootWritableAndReadMethods(t *testing.T) {
	rootDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "sub", "hello.txt"), []byte("hello-root"), 0o644); err != nil {
		t.Fatal(err)
	}

	inst := buildInstance(t,
		map[string]string{
			"meta.html": `exists={{.FS.Exists "sub/hello.txt"}} dir={{.FS.ExistsDir "sub"}} stat={{(.FS.Stat "sub/hello.txt").Size}} list={{len (.FS.ReadDir "sub")}} read={{.FS.Read "sub/hello.txt" 32}}`,
			"open.html": `{{$f := .FS.Open "sub/hello.txt"}}{{.Resp.ServeContent "hello.txt" now $f}}`,
			"routes.html": `{{define "POST /upload"}}{{$sub := .FS.Chroot "sub"}}{{$u := $sub.ReceiveFiles "up" 2 10485760}}{{(index $u.Files 0).StoredName}}{{end}}`,
			"toobig.html": `{{.FS.Read "sub/hello.txt" 4}}`,
		},
		dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", Path: rootDir, Writable: true}),
	)
	t.Cleanup(func() { _ = inst.Close() })

	if w := doRequest(inst, http.MethodGet, "/meta"); w.Code != http.StatusOK || w.Body.String() != "exists=true dir=true stat=10 list=1 read=hello-root" {
		t.Fatalf("/meta status=%d body=%q", w.Code, w.Body.String())
	}
	if w := doRequest(inst, http.MethodGet, "/open"); w.Code != http.StatusOK || w.Body.String() != "hello-root" {
		t.Fatalf("/open status=%d body=%q", w.Code, w.Body.String())
	}
	if w := doRequest(inst, http.MethodGet, "/toobig"); w.Code != http.StatusInternalServerError {
		t.Fatalf("/toobig status=%d, want 500 when exceeding maxBytes", w.Code)
	}

	// Real osRootFS writable upload under Chroot + XSS extension downgrade.
	body, ctype := multipartBody(t, map[string]string{"note": "ok"}, []filePart{
		{field: "f", name: "payload.html", data: []byte("<script>alert(1)</script>")},
	})
	w := postUpload(inst, body, ctype)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "0.upload" {
		t.Fatalf("upload status=%d body=%q, want 200 0.upload", w.Code, w.Body.String())
	}

	// Oversized non-file form field must fail closed with 400 despite 10 MiB disk maxBytes.
	bigFieldBody, bigCT := multipartBody(t, map[string]string{"huge": strings.Repeat("A", (1<<20)+128)}, nil)
	if w := postUpload(inst, bigFieldBody, bigCT); w.Code != http.StatusBadRequest {
		t.Fatalf("oversized non-file form field status=%d, want 400", w.Code)
	}
}

func TestDotFS_ReadRejectsMaxInt64(t *testing.T) {
	mem := afero.NewMemMapFs()
	if err := afero.WriteFile(mem, "a.txt", []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &dotfs.DotFSConfig{Name: "FS", FS: mem}
	if err := cfg.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	val, err := cfg.Value(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := val.(dotfs.DotFS).Read("a.txt", math.MaxInt64); err == nil {
		t.Fatal("expected error for maxBytes == math.MaxInt64, got nil")
	}
}
