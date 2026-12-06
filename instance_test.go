package xtemplate

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/infogulch/xtemplate/internal/analyze"
	"github.com/spf13/afero"
)

// newMemFS returns an in-memory afero.Fs populated with the given files. Each
// key is a path and each value is the file's contents.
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

// buildInstance builds an Instance from an in-memory template fs and any extra
// options, failing the test if construction fails.
func buildInstance(t *testing.T, files map[string]string, opts ...Option) *Instance {
	t.Helper()
	fs := newMemFS(t, files)
	cfg, err := New().Options(append([]Option{WithTemplateFS(fs)}, opts...)...)
	if err != nil {
		t.Fatalf("failed to apply options: %v", err)
	}
	inst, err := cfg.Instance()
	if err != nil {
		t.Fatalf("failed to build instance: %v", err)
	}
	return inst
}

// doRequest issues an in-process request against the instance and returns the
// recorder.
func doRequest(inst *Instance, method, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, target, nil)
	inst.ServeHTTP(w, r)
	return w
}

func TestServeHTTP_IndexRoute(t *testing.T) {
	inst := buildInstance(t, map[string]string{
		"index.html": "INDEX-MARKER",
	})

	w := doRequest(inst, http.MethodGet, "/")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if body := w.Body.String(); !strings.Contains(body, "INDEX-MARKER") {
		t.Errorf("body = %q, want it to contain %q", body, "INDEX-MARKER")
	}
}

func TestServeHTTP_DirIndexRoute(t *testing.T) {
	inst := buildInstance(t, map[string]string{
		"dir/index.html": "DIR-INDEX-MARKER",
	})

	// The directory's index is served at its canonical trailing-slash URL.
	w := doRequest(inst, http.MethodGet, "/dir/")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /dir/ status = %d, want %d", w.Code, http.StatusOK)
	}
	if body := w.Body.String(); !strings.Contains(body, "DIR-INDEX-MARKER") {
		t.Errorf("body = %q, want it to contain %q", body, "DIR-INDEX-MARKER")
	}

	// ServeMux auto-redirects the slashless form to the canonical URL.
	// Go 1.26 uses 307 Temporary Redirect (previously 301).
	w = doRequest(inst, http.MethodGet, "/dir")
	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("GET /dir status = %d, want %d", w.Code, http.StatusTemporaryRedirect)
	}
	if loc := w.Header().Get("Location"); loc != "/dir/" {
		t.Errorf("GET /dir Location = %q, want %q", loc, "/dir/")
	}

	// The index route is an exact match, NOT a subtree: unmatched sub-paths 404.
	w = doRequest(inst, http.MethodGet, "/dir/nonexistent")
	if w.Code != http.StatusNotFound {
		t.Errorf("GET /dir/nonexistent status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestServeHTTP_NamedFileRoute(t *testing.T) {
	inst := buildInstance(t, map[string]string{
		"hello.html": "HELLO-MARKER",
	})

	w := doRequest(inst, http.MethodGet, "/hello")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if body := w.Body.String(); !strings.Contains(body, "HELLO-MARKER") {
		t.Errorf("body = %q, want it to contain %q", body, "HELLO-MARKER")
	}
}

func TestServeHTTP_HiddenFileNotRouted(t *testing.T) {
	inst := buildInstance(t, map[string]string{
		".secret.html": "SECRET-MARKER",
	})

	w := doRequest(inst, http.MethodGet, "/.secret")
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestServeHTTP_StaticFileAndHash(t *testing.T) {
	const css = "body { color: red; }\n"
	inst := buildInstance(t, map[string]string{
		"style.css": css,
		// template that exposes the precomputed hash of the static file
		"hash.html": `{{.X.StaticFileHash "/style.css"}}`,
	})

	// Static asset is served with the right content type and an Etag.
	w := doRequest(inst, http.MethodGet, "/style.css")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if got := w.Body.String(); got != css {
		t.Errorf("body = %q, want %q", got, css)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/css; charset=utf-8" {
		t.Errorf("Content-Type = %q, want %q", ct, "text/css; charset=utf-8")
	}
	etag := w.Header().Get("Etag")
	if etag == "" {
		t.Fatalf("Etag header is empty, want a hash")
	}
	if !strings.HasPrefix(etag, `"sha384-`) {
		t.Errorf("Etag = %q, want it to start with %q", etag, `"sha384-`)
	}

	// The hash exposed to templates matches the Etag value (sans quotes).
	w2 := doRequest(inst, http.MethodGet, "/hash")
	if w2.Code != http.StatusOK {
		t.Fatalf("hash template status = %d, want %d", w2.Code, http.StatusOK)
	}
	wantHash := strings.Trim(etag, `"`)
	if got := strings.TrimSpace(w2.Body.String()); got != wantHash {
		t.Errorf("StaticFileHash = %q, want %q", got, wantHash)
	}
}

func TestServer_EmptyFSWithHandler(t *testing.T) {
	// xtemplate must build from an empty FS (zero routes) so a server can start
	// before its templates are available, and custom handlers must still serve.
	hit := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		w.WriteHeader(http.StatusNoContent)
	})

	server := buildServer(t, map[string]string{}, WithHandler("POST /hook", handler))
	defer server.Stop()

	w := httptest.NewRecorder()
	server.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/hook", nil))
	if !hit {
		t.Error("custom handler was not invoked")
	}
	if w.Code != http.StatusNoContent {
		t.Errorf("status = %d, want %d", w.Code, http.StatusNoContent)
	}
}

func TestInstance_SkipsHiddenDirs(t *testing.T) {
	inst := buildInstance(t, map[string]string{
		"index.html":         "VISIBLE",
		".git/secret.html":   "SECRET",
		".git/config.txt":    "junk",
		".hidden/static.txt": "hidden static",
		"normaldir/a.html":   "hello",
	})

	// .html is stripped from route paths and index maps to the dir root.
	for _, target := range []string{"/", "/normaldir/a"} {
		if w := doRequest(inst, http.MethodGet, target); w.Code != http.StatusOK {
			t.Errorf("visible route %s status = %d, want %d", target, w.Code, http.StatusOK)
		}
	}
	for _, target := range []string{"/.git/secret.html", "/.git/config.txt", "/.hidden/static.txt"} {
		if w := doRequest(inst, http.MethodGet, target); w.Code != http.StatusNotFound {
			t.Errorf("hidden route %s status = %d, want %d", target, w.Code, http.StatusNotFound)
		}
	}
}

// TestInstance_SkipsHiddenStaticBasenames ensures files like .env under a
// normal directory are not registered as public static routes.
func TestInstance_SkipsHiddenStaticBasenames(t *testing.T) {
	inst := buildInstance(t, map[string]string{
		"index.html":        "ok",
		".env":              "SECRET=1",
		"config/.htpasswd":  "user:hash",
		"assets/app.css":    "body{}",
		"shared/.head.html": `{{define "head"}}H{{end}}`,
		"use-head.html":     `{{template "head" .}}`,
	})

	for _, target := range []string{"/.env", "/config/.htpasswd"} {
		if w := doRequest(inst, http.MethodGet, target); w.Code != http.StatusNotFound {
			t.Errorf("hidden static %s status = %d, want %d", target, w.Code, http.StatusNotFound)
		}
	}
	if w := doRequest(inst, http.MethodGet, "/assets/app.css"); w.Code != http.StatusOK {
		t.Errorf("visible static status = %d, want %d", w.Code, http.StatusOK)
	}
	// Hidden template basenames still parse into the namespace for {{template}}.
	if w := doRequest(inst, http.MethodGet, "/use-head"); w.Code != http.StatusOK || w.Body.String() != "H" {
		t.Errorf("hidden template define: status=%d body=%q", w.Code, w.Body.String())
	}
}

func TestServer_ReloadSwapsContent(t *testing.T) {
	server := buildServer(t, map[string]string{"index.html": "V1"})
	defer server.Stop()

	get := func() string {
		w := httptest.NewRecorder()
		server.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return w.Body.String()
	}

	if body := get(); !strings.Contains(body, "V1") {
		t.Fatalf("before reload body = %q, want it to contain V1", body)
	}

	if err := server.Reload(WithTemplateFS(newMemFS(t, map[string]string{"index.html": "V2"}))); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if body := get(); !strings.Contains(body, "V2") {
		t.Fatalf("after reload body = %q, want it to contain V2", body)
	}
}

func TestServer_Lifecycle(t *testing.T) {
	server := buildServer(t, map[string]string{
		"index.html": "INDEX-MARKER",
	})

	inst := server.Instance()
	if inst == nil {
		t.Fatalf("server.Instance() = nil after build, want non-nil")
	}

	// Requests routed through the handler reach the current instance.
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	server.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}

	// Reload succeeds and yields a non-nil (possibly new) instance.
	if err := server.Reload(); err != nil {
		t.Fatalf("server.Reload() failed: %v", err)
	}
	if server.Instance() == nil {
		t.Fatalf("server.Instance() = nil after Reload, want non-nil")
	}

	// After Stop the instance pointer is cleared (new requests get 503).
	server.Stop()
	if server.Instance() != nil {
		t.Errorf("server.Instance() = %v after Stop, want nil", server.Instance())
	}
}

func TestServer_HandlerAfterStop(t *testing.T) {
	server := buildServer(t, map[string]string{
		"index.html": "INDEX-MARKER",
	})

	server.Stop()

	// Routing a request through the handler after Stop must not panic and must
	// respond with 503 Service Unavailable instead of dereferencing a nil
	// instance.
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("handler panicked after Stop: %v", p)
		}
	}()
	server.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
}

// Native Sprout registries provide canonical names and pipeline-friendly
// argument order (without the sprigin compatibility layer).
func TestSproutNativeFuncs(t *testing.T) {
	year := strconv.Itoa(time.Now().Year())
	inst := buildInstance(t, map[string]string{
		"index.html": `
NAME={{.Req.FormValue "name" | default "World" | toUpper}}
LIST={{list "a" "b" | join ","}}
JSON={{dict "k" "v" | toJSON}}
ROUND={{` + "`" + `{"n":1}` + "`" + ` | fromJSON | toJSON}}
YEAR={{now | date "2006"}}
PORT={{splitList ":" "h:80" | last | default "80" | toInt}}
{{- $d := dict "a" "1" "b" "2" -}}
{{- $d = $d | unset "a" -}}
HAS_A={{if $d | hasKey "a"}}yes{{else}}no{{end}}
B={{index $d "b"}}
{{- $l := list "a" "b" "c" -}}
PIPE={{$l | slice 1 | join ","}}
DIR={{pathDir "/a/b/c.txt"}}
REGEX={{"foo-123" | regexReplaceAll "[0-9]+" "N"}}
IP={{ipIsLoopback "127.0.0.1"}}
RAND={{randAlphaNum 8 | len}}
MISSING=[{{dict "a" "1" | get "missing"}}]
MD={{(markdown "hi **there**").Body}}
`,
	})
	w := doRequest(inst, http.MethodGet, "/")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body %q", w.Code, http.StatusOK, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{
		"NAME=WORLD",
		"LIST=a,b",
		"YEAR=" + year,
		"PORT=80",
		"HAS_A=no",
		"B=2",
		"PIPE=b,c",
		"DIR=/a/b",
		"REGEX=foo-N",
		"IP=true",
		"RAND=8",
		"MISSING=[]",
		"<strong>there</strong>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body = %q, want it to contain %q", body, want)
		}
	}
	// JSON is HTML-escaped by html/template.
	if !strings.Contains(body, "JSON=") || !strings.Contains(body, "k") || !strings.Contains(body, "ROUND=") || !strings.Contains(body, "n") {
		t.Errorf("body = %q, want JSON keys from toJSON and fromJSON", body)
	}
}

func TestSproutErrorsAbortAndSprigRemoved(t *testing.T) {
	t.Run("fromJSON aborts on invalid JSON", func(t *testing.T) {
		inst := buildInstance(t, map[string]string{
			"index.html": `{{fromJSON "not-json"}}`,
		})
		w := doRequest(inst, http.MethodGet, "/")
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want %d; body %q", w.Code, http.StatusInternalServerError, w.Body.String())
		}
	})

	t.Run("legacy sprig names are not registered", func(t *testing.T) {
		for _, expr := range []string{`{{upper "hi"}}`, `{{atoi "42"}}`, `{{fail "boom"}}`} {
			cfg, err := New().Options(WithTemplateFS(newMemFS(t, map[string]string{"index.html": expr})))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cfg.Instance(); err == nil {
				t.Errorf("Instance(%s) succeeded, want undefined function error", expr)
			}
		}
	})

	t.Run("failf aborts", func(t *testing.T) {
		inst := buildInstance(t, map[string]string{
			"index.html": `{{failf "boom"}}`,
		})
		w := doRequest(inst, http.MethodGet, "/")
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want %d; body %q", w.Code, http.StatusInternalServerError, w.Body.String())
		}
	})
}

func TestFromIOFS_NestedWalk(t *testing.T) {
	// fstest.MapFS enforces fs.ValidPath (forward slashes only), matching embed.FS on Windows.
	mfs := fstest.MapFS{
		"index.html":        {Data: []byte("HOME")},
		"sub/page.html":     {Data: []byte("SUBPAGE")},
		"assets/app.css":    {Data: []byte("body{color:red}")},
		"assets/.env":       {Data: []byte("SECRET=1")},
		".hidden/leak.txt":  {Data: []byte("NOPE")},
		".hidden/page.html": {Data: []byte("NOPE")},
	}
	tfs := afero.FromIOFS{FS: mfs}

	cfg, err := New().Options(WithTemplateFS(tfs))
	if err != nil {
		t.Fatalf("Options failed: %v", err)
	}
	inst, err := cfg.Instance()
	if err != nil {
		t.Fatalf("Instance() on FromIOFS failed: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	for _, tc := range []struct {
		path string
		code int
		body string
	}{
		{"/", http.StatusOK, "HOME"},
		{"/sub/page", http.StatusOK, "SUBPAGE"},
		{"/assets/app.css", http.StatusOK, "body{color:red}"},
		{"/assets/.env", http.StatusNotFound, ""},
		{"/.hidden/leak.txt", http.StatusNotFound, ""},
		{"/.hidden/page", http.StatusNotFound, ""},
	} {
		w := doRequest(inst, http.MethodGet, tc.path)
		if w.Code != tc.code {
			t.Errorf("GET %s: status = %d, want %d", tc.path, w.Code, tc.code)
		}
		if tc.body != "" && w.Body.String() != tc.body {
			t.Errorf("GET %s: body = %q, want %q", tc.path, w.Body.String(), tc.body)
		}
	}

	an, err := analyze.Config(cfg)
	if err != nil {
		t.Fatalf("analyze.Config() on FromIOFS failed: %v", err)
	}
	if len(an.Diagnostics) != 0 {
		t.Errorf("analyze.Config() diagnostics = %v, want none", an.Diagnostics)
	}
	if _, ok := an.Files["/sub/page.html"]; !ok {
		t.Errorf("analyze.Config() missing /sub/page.html, got keys: %v", an.Files)
	}
}

func TestStaticFile_SiblingExtensionsAndMIMETypes(t *testing.T) {
	mfs := fstest.MapFS{
		"assets/app.js":     {Data: []byte("export const x = 1;\n")},
		"assets/app.js.map": {Data: []byte(`{"version":3}`)},
		"assets/mod.mjs":    {Data: []byte("export default 42;\n")},
		"assets/icon.svg":   {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
		"assets/data.json":  {Data: []byte(`{"ok":true}`)},
		"assets/mod.wasm":   {Data: []byte("\x00asm\x01\x00\x00\x00")},
		"assets/font.woff2": {Data: []byte("wOF2dummy")},
		"assets/README":     {Data: []byte("plain readme")},
		"assets/README.txt": {Data: []byte("text readme")},
	}
	cfg, err := New().Options(WithFS(mfs), func(c *Config) error {
		c.Precompress = []string{"gzip"}
		return nil
	})
	if err != nil {
		t.Fatalf("Options: %v", err)
	}
	inst, err := cfg.Instance()
	if err != nil {
		t.Fatalf("Instance: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	cases := []struct {
		path     string
		wantCT   string
		wantBody string
	}{
		{"/assets/app.js", "text/javascript; charset=utf-8", "export const x = 1;\n"},
		{"/assets/app.js.map", "application/json", `{"version":3}`},
		{"/assets/mod.mjs", "text/javascript; charset=utf-8", "export default 42;\n"},
		{"/assets/icon.svg", "image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg"></svg>`},
		{"/assets/data.json", "application/json", `{"ok":true}`},
		{"/assets/mod.wasm", "application/wasm", "\x00asm\x01\x00\x00\x00"},
		{"/assets/font.woff2", "font/woff2", "wOF2dummy"},
		{"/assets/README", "text/plain; charset=utf-8", "plain readme"},
		{"/assets/README.txt", "text/plain; charset=utf-8", "text readme"},
	}
	for _, tc := range cases {
		w := doRequest(inst, http.MethodGet, tc.path)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200", tc.path, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); ct != tc.wantCT {
			t.Errorf("GET %s: Content-Type = %q, want %q", tc.path, ct, tc.wantCT)
		}
		if w.Body.String() != tc.wantBody {
			t.Errorf("GET %s: body = %q, want %q", tc.path, w.Body.String(), tc.wantBody)
		}
	}

	// Identity and gzip representations must carry distinct strong ETags (RFC 9110 §8.8.3.3).
	wId := doRequest(inst, http.MethodGet, "/assets/app.js")
	rGz := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	rGz.Header.Set("Accept-Encoding", "gzip")
	wGz := httptest.NewRecorder()
	inst.ServeHTTP(wGz, rGz)
	if wGz.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", wGz.Header().Get("Content-Encoding"))
	}
	if wId.Header().Get("Etag") == "" || wId.Header().Get("Etag") == wGz.Header().Get("Etag") {
		t.Errorf("identity ETag %q and gzip ETag %q must differ", wId.Header().Get("Etag"), wGz.Header().Get("Etag"))
	}
}

type initOrderPlugin struct {
	order *[]string
}

func (p initOrderPlugin) FieldName() string { return "Track" }
func (p initOrderPlugin) Prototype() any    { return p }
func (p initOrderPlugin) Value(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Context() == nil {
		return nil, strconv.ErrSyntax
	}
	return p, nil
}
func (p initOrderPlugin) Record(step string) string {
	*p.order = append(*p.order, step)
	return ""
}

func TestInitTemplates_DeterministicOrder(t *testing.T) {
	// Run multiple builds to ensure map iteration cannot reorder INIT templates:
	// sorted by (file path, declaration offset within file).
	for range 10 {
		var order []string
		_ = buildInstance(t, map[string]string{
			".01-schema.html": `
{{define "INIT users"}}{{.Track.Record "1"}}{{end}}
{{define "INIT posts"}}{{.Track.Record "2"}}{{end}}
{{define "INIT comments"}}{{.Track.Record "3"}}{{end}}
`,
			".02-seed.html": `{{define "INIT aaa-seed"}}{{.Track.Record "4"}}{{end}}`,
			"index.html":    `{{define "INIT 000-route"}}{{.Track.Record "5"}}{{end}}ok`,
		}, WithPlugin(func() Plugin { return initOrderPlugin{order: &order} }))

		if got := strings.Join(order, ","); got != "1,2,3,4,5" {
			t.Fatalf("INIT execution order = %q, want 1,2,3,4,5", got)
		}
	}
}

func TestRequestIDAndLogger_LazySemantics(t *testing.T) {
	var logBuf bytes.Buffer
	baseLog := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	var gotRID1, gotRID2 string
	inst := buildInstance(t, map[string]string{"index.html": "ok"},
		WithLogger(baseLog),
		WithHandler("GET /probe", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			Logger(ctx).WithGroup("sub").Info("hello", "k", "v")
			gotRID1 = RequestID(ctx)
			gotRID2 = RequestID(ctx)
			_, _ = w.Write([]byte("ok"))
		})),
	)

	// 1. Fresh request generates one consistent UUID and emits serve.requestid
	// as a sibling of sub (not nested under sub).
	logBuf.Reset()
	w := doRequest(inst, http.MethodGet, "/probe")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if gotRID1 == "" || gotRID1 != gotRID2 {
		t.Fatalf("RequestID = %q / %q, want non-empty identical ID", gotRID1, gotRID2)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logBuf.Bytes()), &rec); err != nil {
		t.Fatalf("unmarshal log %q: %v", logBuf.String(), err)
	}
	serve, ok := rec["serve"].(map[string]any)
	if !ok || serve["requestid"] != gotRID1 {
		t.Fatalf("log serve.requestid = %#v, want %q (full: %s)", rec["serve"], gotRID1, logBuf.String())
	}
	sub, ok := rec["sub"].(map[string]any)
	if !ok || sub["k"] != "v" {
		t.Fatalf("log sub = %#v, want k=v", rec["sub"])
	}
	if _, nested := sub["serve"]; nested {
		t.Fatalf("serve group unexpectedly nested under sub: %s", logBuf.String())
	}

	// 2. Upstream Caddy request ID is preserved in both RequestID and Logger.
	logBuf.Reset()
	const upstreamID = "caddy-req-123"
	ctx := context.WithValue(context.Background(), "vars", map[string]any{"uuid": upstreamID}) //nolint:staticcheck // matches Caddy context key
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/probe", nil)
	w = httptest.NewRecorder()
	inst.ServeHTTP(w, r)
	if gotRID1 != upstreamID {
		t.Fatalf("RequestID with upstream = %q, want %q", gotRID1, upstreamID)
	}
	rec = nil
	if err := json.Unmarshal(bytes.TrimSpace(logBuf.Bytes()), &rec); err != nil {
		t.Fatalf("unmarshal log %q: %v", logBuf.String(), err)
	}
	if serve, _ := rec["serve"].(map[string]any); serve["requestid"] != upstreamID {
		t.Fatalf("log serve.requestid with upstream = %#v, want %q", serve["requestid"], upstreamID)
	}
}

func TestLoggerIf(t *testing.T) {
	var logBuf bytes.Buffer
	baseLog := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	var debugOK, infoOK, lazyAllocated bool
	inst := buildInstance(t, map[string]string{"index.html": "ok"},
		WithLogger(baseLog),
		WithHandler("GET /check", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			var log *slog.Logger
			log, debugOK = LoggerIf(ctx, slog.LevelDebug)
			if log != nil {
				t.Errorf("LoggerIf(Debug) returned non-nil logger at Info level")
			}
			// Disabled LoggerIf must not allocate requestState.lazyLog.
			st := ctx.Value(requestStateKey{}).(*requestState)
			lazyAllocated = st.lazyLog != nil

			if log, ok := LoggerIf(ctx, slog.LevelInfo); ok {
				infoOK = true
				log.Info("enabled")
			}
			_, _ = w.Write([]byte("ok"))
		})),
	)

	w := doRequest(inst, http.MethodGet, "/check")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if debugOK {
		t.Error("LoggerIf(Debug) = true at Info level, want false")
	}
	if lazyAllocated {
		t.Error("disabled LoggerIf(Debug) allocated requestState.lazyLog")
	}
	if !infoOK || !strings.Contains(logBuf.String(), `"msg":"enabled"`) {
		t.Fatalf("LoggerIf(Info) failed to emit log: infoOK=%v buf=%q", infoOK, logBuf.String())
	}

	// DiscardHandler fast-path avoids allocating lazyLog even via Logger(ctx).
	discardLog := slog.New(slog.DiscardHandler)
	discardInst := buildInstance(t, map[string]string{"index.html": "ok"},
		WithLogger(discardLog),
		WithHandler("GET /discard", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			st := ctx.Value(requestStateKey{}).(*requestState)
			if got := Logger(ctx); got != st.baseLog || st.lazyLog != nil {
				t.Errorf("Logger(ctx) with DiscardHandler allocated lazyLog=%v (got %p, want %p)", st.lazyLog, got, st.baseLog)
			}
			if log, ok := LoggerIf(ctx, slog.LevelError); ok || log != nil {
				t.Errorf("LoggerIf(Error) with DiscardHandler = (%v, %v), want (nil, false)", log, ok)
			}
			_, _ = w.Write([]byte("ok"))
		})),
	)
	doRequest(discardInst, http.MethodGet, "/discard")

	// Fallback path for non-request contexts (e.g. INIT templates or nil ctx).
	initCtx := context.WithValue(context.Background(), loggerKey, baseLog)
	if log, ok := LoggerIf(initCtx, slog.LevelDebug); ok || log != nil {
		t.Errorf("LoggerIf(initCtx, Debug) = (%v, %v), want (nil, false)", log, ok)
	}
	if log, ok := LoggerIf(initCtx, slog.LevelWarn); !ok || log != baseLog {
		t.Errorf("LoggerIf(initCtx, Warn) = (%v, %v), want (%v, true)", log, ok, baseLog)
	}
}

type ctxCloneMiddleware struct{}

func (ctxCloneMiddleware) Wrap(next http.Handler) http.Handler {
	type k struct{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), k{}, "v")))
	})
}

func TestAccessLogPatternPreservedWithMiddleware(t *testing.T) {
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: levelDebug2}))
	inst := buildInstance(t, map[string]string{
		"index.html":      "home",
		"items/{id}.html": "item {{.Req.PathValue \"id\"}}",
	},
		WithLogger(log),
		WithPlugin(func() Plugin { return ctxCloneMiddleware{} }),
	)

	doRequest(inst, http.MethodGet, "/")
	doRequest(inst, http.MethodGet, "/items/42")

	got := logBuf.String()
	for _, want := range []string{`pattern="GET /{$}"`, `pattern="GET /items/{id}"`} {
		if !strings.Contains(got, want) {
			t.Errorf("access log missing %s:\n%s", want, got)
		}
	}
}
