package dotsql_test

import (
	"database/sql"
	"html/template"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	_ "github.com/ncruces/go-sqlite3/driver"
	"github.com/spf13/afero"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/plugins/dotsql"
)

type discardResponseWriter struct {
	header http.Header
	status int
}

func (w *discardResponseWriter) Header() http.Header         { return w.header }
func (w *discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *discardResponseWriter) WriteHeader(code int)        { w.status = code }

// BenchmarkFortunes compares raw database/sql + html/template against xtemplate
// + dotsql on the TechEmpower Fortunes workload (12 DB rows + 1 injected row,
// sorted by message and rendered as an HTML-escaped table).
func BenchmarkFortunes(b *testing.B) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		b.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	b.Cleanup(func() { _ = db.Close() })

	seed := []string{
		"fortune: No such file or directory",
		"A computer scientist is someone who fixes things that aren't broken.",
		"After enough decimal places, nobody gives a damn.",
		"A bad random number generator: 1, 1, 1, 1, 1, 4.33e+67, 1, 1, 1",
		"A computer program does what you tell it to do, not what you want it to do.",
		"Emacs is a nice operating system, but I prefer UNIX. — Tom Christaensen",
		"Any program that runs right is obsolete.",
		"A list is only as strong as its weakest link. — Donald Knuth",
		"Feature: A bug with seniority.",
		"Computers make very fast, very accurate mistakes.",
		`<script>alert("This should not be displayed in a browser alert box.");</script>`,
		"フレームワークのベンチマーク",
	}
	if _, err := db.Exec(`CREATE TABLE fortune (id INTEGER PRIMARY KEY, message TEXT NOT NULL)`); err != nil {
		b.Fatalf("create table: %v", err)
	}
	for i, msg := range seed {
		if _, err := db.Exec(`INSERT INTO fortune (id, message) VALUES (?, ?)`, i+1, msg); err != nil {
			b.Fatalf("insert: %v", err)
		}
	}

	const extraMsg = "Additional fortune added at request time."
	rawTmpl := template.Must(template.New("fortunes").Parse(
		`<!DOCTYPE html><html><head><title>Fortunes</title></head><body><table><tr><th>id</th><th>message</th></tr>{{range .}}<tr><td>{{.ID}}</td><td>{{.Message}}</td></tr>{{end}}</table></body></html>`,
	))
	raw := http.NewServeMux()
	raw.HandleFunc("GET /fortunes", func(w http.ResponseWriter, r *http.Request) {
		rows, err := db.QueryContext(r.Context(), `SELECT id, message FROM fortune`)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer func() { _ = rows.Close() }()
		type fortune struct {
			ID      int
			Message string
		}
		list := make([]fortune, 0, 16)
		for rows.Next() {
			var f fortune
			if err := rows.Scan(&f.ID, &f.Message); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			list = append(list, f)
		}
		list = append(list, fortune{ID: 0, Message: extraMsg})
		slices.SortFunc(list, func(a, b fortune) int { return strings.Compare(a.Message, b.Message) })
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = rawTmpl.Execute(w, list)
	})

	// In xtemplate, sorting in SQL with UNION ALL is idiomatic for dotsql.
	const xtSrc = `<!DOCTYPE html><html><head><title>Fortunes</title></head><body><table><tr><th>id</th><th>message</th></tr>{{range .DB.QueryRows "SELECT id, message FROM (SELECT id, message FROM fortune UNION ALL SELECT 0 AS id, ? AS message) ORDER BY message" "Additional fortune added at request time."}}<tr><td>{{.id}}</td><td>{{.message}}</td></tr>{{end}}</table></body></html>`

	fs := afero.NewMemMapFs()
	if err := afero.WriteFile(fs, "fortunes.html", []byte(xtSrc), 0o644); err != nil {
		b.Fatalf("write template: %v", err)
	}
	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateFS(fs),
		xtemplate.WithLogger(slog.New(slog.DiscardHandler)),
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)
	if err != nil {
		b.Fatalf("options: %v", err)
	}
	xt, err := cfg.Server()
	if err != nil {
		b.Fatalf("server: %v", err)
	}
	b.Cleanup(xt.Stop)

	makeReq := func() *http.Request { return httptest.NewRequest(http.MethodGet, "/fortunes", nil) }
	rw, xw := httptest.NewRecorder(), httptest.NewRecorder()
	raw.ServeHTTP(rw, makeReq())
	xt.ServeHTTP(xw, makeReq())
	if rw.Code != http.StatusOK || xw.Code != http.StatusOK {
		b.Fatalf("status raw=%d xtemplate=%d, want 200", rw.Code, xw.Code)
	}
	if rw.Body.String() != xw.Body.String() {
		b.Fatalf("body mismatch:\nraw:      %s\nxtemplate: %s", rw.Body.String(), xw.Body.String())
	}

	run := func(b *testing.B, h http.Handler) {
		w := &discardResponseWriter{header: make(http.Header, 8)}
		req := makeReq()
		b.ReportAllocs()
		for b.Loop() {
			clear(w.header)
			w.status = 0
			h.ServeHTTP(w, req)
		}
	}

	b.Run("raw", func(b *testing.B) { run(b, raw) })
	b.Run("xtemplate", func(b *testing.B) { run(b, xt) })
}
