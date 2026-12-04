package xtemplate

import (
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/spf13/afero"
)

type discardResponseWriter struct {
	header http.Header
	status int
}

func (w *discardResponseWriter) Header() http.Header         { return w.header }
func (w *discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *discardResponseWriter) WriteHeader(code int)        { w.status = code }

func benchServer(b *testing.B, files map[string]string, opts ...Option) *Server {
	b.Helper()
	fs := afero.NewMemMapFs()
	for name, content := range files {
		if err := afero.WriteFile(fs, name, []byte(content), 0o644); err != nil {
			b.Fatalf("write %q: %v", name, err)
		}
	}
	base := []Option{
		WithTemplateFS(fs),
		WithLogger(slog.New(slog.DiscardHandler)),
	}
	cfg, err := New().Options(append(base, opts...)...)
	if err != nil {
		b.Fatalf("options: %v", err)
	}
	srv, err := cfg.Server()
	if err != nil {
		b.Fatalf("server: %v", err)
	}
	b.Cleanup(srv.Stop)
	return srv
}

func assertSameResponse(b *testing.B, raw, xt http.Handler, makeReq func() *http.Request) {
	b.Helper()
	rw, xw := httptest.NewRecorder(), httptest.NewRecorder()
	raw.ServeHTTP(rw, makeReq())
	xt.ServeHTTP(xw, makeReq())
	if rw.Code != http.StatusOK || xw.Code != http.StatusOK {
		b.Fatalf("status raw=%d xtemplate=%d, want 200", rw.Code, xw.Code)
	}
	if rw.Body.String() != xw.Body.String() {
		b.Fatalf("body mismatch:\nraw:      %q\nxtemplate: %q", rw.Body.String(), xw.Body.String())
	}
}

func benchServe(b *testing.B, h http.Handler, makeReq func() *http.Request) {
	w := &discardResponseWriter{header: make(http.Header, 8)}
	req := makeReq()
	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		w.status = 0
		h.ServeHTTP(w, req)
	}
}

func benchServeParallel(b *testing.B, h http.Handler, makeReq func() *http.Request) {
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		w := &discardResponseWriter{header: make(http.Header, 8)}
		req := makeReq()
		for pb.Next() {
			clear(w.header)
			w.status = 0
			h.ServeHTTP(w, req)
		}
	})
}

func BenchmarkPlaintext(b *testing.B) {
	const src = "Hello, World!"
	tmpl := template.Must(template.New("index").Parse(src))
	raw := http.NewServeMux()
	raw.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = tmpl.Execute(w, nil)
	})
	xt := benchServer(b, map[string]string{"index.html": src})
	makeReq := func() *http.Request { return httptest.NewRequest(http.MethodGet, "/", nil) }
	assertSameResponse(b, raw, xt, makeReq)

	b.Run("raw", func(b *testing.B) { benchServe(b, raw, makeReq) })
	b.Run("xtemplate", func(b *testing.B) { benchServe(b, xt, makeReq) })
	b.Run("raw_parallel", func(b *testing.B) { benchServeParallel(b, raw, makeReq) })
	b.Run("xtemplate_parallel", func(b *testing.B) { benchServeParallel(b, xt, makeReq) })
}

type benchRow struct {
	ID      int
	Message string
}

type benchDataProvider struct {
	rows []benchRow
}

func (p benchDataProvider) FieldName() string                                     { return "Data" }
func (p benchDataProvider) Prototype() any                                        { return p }
func (p benchDataProvider) Value(http.ResponseWriter, *http.Request) (any, error) { return p, nil }
func (p benchDataProvider) Rows() []benchRow                                      { return p.rows }

func makeBenchRows(n int) []benchRow {
	rows := make([]benchRow, n)
	for i := range rows {
		rows[i] = benchRow{
			ID:      i + 1,
			Message: fmt.Sprintf(`Item #%d: <script>alert("xss")</script> & "quotes"`, i+1),
		}
	}
	return rows
}

func BenchmarkTemplate(b *testing.B) {
	rows := makeBenchRows(100)
	const rowPartial = `{{define "row"}}<tr><td>{{.ID}}</td><td>{{.Message}}</td></tr>{{end}}`
	const rawSrc = rowPartial + `<!doctype html><html><body><table>{{range .}}{{template "row" .}}{{end}}</table></body></html>`
	const xtSrc = rowPartial + `<!doctype html><html><body><table>{{range .Data.Rows}}{{template "row" .}}{{end}}</table></body></html>`

	tmpl := template.Must(template.New("index").Parse(rawSrc))
	raw := http.NewServeMux()
	raw.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = tmpl.Execute(w, rows)
	})
	xt := benchServer(b, map[string]string{"index.html": xtSrc}, WithPlugin(func() Plugin {
		return benchDataProvider{rows: rows}
	}))
	makeReq := func() *http.Request { return httptest.NewRequest(http.MethodGet, "/", nil) }
	assertSameResponse(b, raw, xt, makeReq)

	b.Run("raw", func(b *testing.B) { benchServe(b, raw, makeReq) })
	b.Run("xtemplate", func(b *testing.B) { benchServe(b, xt, makeReq) })
	b.Run("raw_parallel", func(b *testing.B) { benchServeParallel(b, raw, makeReq) })
	b.Run("xtemplate_parallel", func(b *testing.B) { benchServeParallel(b, xt, makeReq) })
}

func BenchmarkStatic(b *testing.B) {
	css := strings.Repeat("body { color: #333; margin: 0; padding: 0; }\n", 90) // ~4 KiB
	raw := http.FileServerFS(fstest.MapFS{
		"assets/app.css": &fstest.MapFile{Data: []byte(css)},
	})
	xt := benchServer(b, map[string]string{"assets/app.css": css}, func(c *Config) error {
		c.Precompress = []string{"gzip"}
		return nil
	})
	makeReq := func() *http.Request { return httptest.NewRequest(http.MethodGet, "/assets/app.css", nil) }
	makeGzipReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/assets/app.css", nil)
		r.Header.Set("Accept-Encoding", "gzip")
		return r
	}
	assertSameResponse(b, raw, xt, makeReq)

	b.Run("raw", func(b *testing.B) { benchServe(b, raw, makeReq) })
	b.Run("xtemplate", func(b *testing.B) { benchServe(b, xt, makeReq) })
	b.Run("xtemplate_gzip", func(b *testing.B) { benchServe(b, xt, makeGzipReq) })
}
