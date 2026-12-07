package dotsql_test

import (
	"bufio"
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	"github.com/spf13/afero"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/plugins/dotbus"
	"github.com/infogulch/xtemplate/plugins/dotsql"
)

// buildInstance builds an Instance from an in-memory template fs and any extra
// options, failing the test if construction fails.
func buildInstance(t *testing.T, files map[string]string, opts ...xtemplate.Option) *xtemplate.Instance {
	t.Helper()
	fs := afero.NewMemMapFs()
	for name, content := range files {
		if err := afero.WriteFile(fs, name, []byte(content), 0644); err != nil {
			t.Fatalf("failed to write file %q to mem fs: %v", name, err)
		}
	}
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

// newTestDB returns an in-memory sqlite DB seeded with a users table containing
// two rows. MaxOpenConns(1) keeps the single connection (and therefore the
// in-memory database) alive across the test's queries.
func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("failed to open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.Exec(`CREATE TABLE users (name TEXT)`); err != nil {
		t.Fatalf("failed to create table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO users (name) VALUES ('alice'), ('bob')`); err != nil {
		t.Fatalf("failed to seed rows: %v", err)
	}
	return db
}

func countUsers(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM users`).Scan(&n); err != nil {
		t.Fatalf("failed to count users: %v", err)
	}
	return n
}

// TestDotSql_Query exercises the read path: a template queries the seeded DB and
// renders a scalar result.
func TestDotSql_Query(t *testing.T) {
	db := newTestDB(t)
	inst := buildInstance(t,
		map[string]string{
			"count.html": `{{.DB.QueryVal "SELECT count(*) FROM users"}}`,
		},
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)

	w := doRequest(inst, http.MethodGet, "/count")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if got := strings.TrimSpace(w.Body.String()); got != "2" {
		t.Errorf("count body = %q, want %q", got, "2")
	}
}

// TestDotSql_QueryRowsStream renders every row yielded by the QueryRows iterator.
func TestDotSql_QueryRowsStream(t *testing.T) {
	db := newTestDB(t)
	inst := buildInstance(t,
		map[string]string{
			"names.html": `{{range .DB.QueryRows "SELECT name FROM users ORDER BY name"}}{{.name}},{{end}}`,
		},
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)

	w := doRequest(inst, http.MethodGet, "/names")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if got := w.Body.String(); got != "alice,bob," {
		t.Errorf("body = %q, want %q", got, "alice,bob,")
	}
}

// TestDotSql_QueryRowsIterationError verifies that an error encountered partway
// through iterating the QueryRows result aborts template execution cleanly.
func TestDotSql_QueryRowsIterationError(t *testing.T) {
	db := newTestDB(t)
	inst := buildInstance(t,
		map[string]string{
			"boom.html": `{{range .DB.QueryRows "SELECT 1 AS n UNION ALL SELECT abs(-9223372036854775808)"}}{{.n}}{{end}}`,
		},
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)

	w := doRequest(inst, http.MethodGet, "/boom")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusInternalServerError)
	}
}

// TestDotSql_QueryRowWrongCount verifies QueryRow rejects results that don't
// contain exactly one row.
func TestDotSql_QueryRowWrongCount(t *testing.T) {
	db := newTestDB(t)
	for _, tc := range []struct {
		name  string
		query string
	}{
		{"zero rows", "SELECT name FROM users WHERE name='nobody'"},
		{"multiple rows", "SELECT name FROM users"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := buildInstance(t,
				map[string]string{
					"row.html": `{{$r := .DB.QueryRow "` + tc.query + `"}}{{$r.name}}`,
				},
				dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
			)

			w := doRequest(inst, http.MethodGet, "/row")
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want %d", w.Code, http.StatusInternalServerError)
			}
		})
	}
}

// TestDotSql_AutoCommit verifies the implicit transaction is committed when the
// template completes without error, persisting writes.
func TestDotSql_AutoCommit(t *testing.T) {
	db := newTestDB(t)
	inst := buildInstance(t,
		map[string]string{
			"insert.html": `{{$_ := .DB.Exec "INSERT INTO users (name) VALUES ('carol')"}}ok`,
		},
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)

	w := doRequest(inst, http.MethodGet, "/insert")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if n := countUsers(t, db); n != 3 {
		t.Errorf("row count after commit = %d, want 3", n)
	}
}

// TestDotSql_RollbackOnError verifies the implicit transaction is rolled back
// when the template fails after a write.
func TestDotSql_RollbackOnError(t *testing.T) {
	db := newTestDB(t)
	inst := buildInstance(t,
		map[string]string{
			"fail.html": `{{$_ := .DB.Exec "INSERT INTO users (name) VALUES ('dave')"}}{{failf "boom"}}`,
		},
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)

	w := doRequest(inst, http.MethodGet, "/fail")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusInternalServerError)
	}
	if n := countUsers(t, db); n != 2 {
		t.Errorf("row count after rollback = %d, want 2 (insert should have been rolled back)", n)
	}
}

func TestDotSql_TryQueryRowCatchesStepError(t *testing.T) {
	db := newTestDB(t)
	inst := buildInstance(t,
		map[string]string{
			"try.html": `{{$r := try .DB "QueryRow" "SELECT abs(-9223372036854775808)"}}{{if $r.OK}}unexpected-ok{{else}}caught-error{{end}}`,
		},
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)

	w := doRequest(inst, http.MethodGet, "/try")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (try should catch QueryRow step error)", w.Code)
	}
	if got := strings.TrimSpace(w.Body.String()); got != "caught-error" {
		t.Errorf("body = %q, want caught-error", got)
	}
}

func TestDotSql_UnconsumedQueryRowsClosedBeforeCommit(t *testing.T) {
	db := newTestDB(t)
	inst := buildInstance(t,
		map[string]string{
			"skip.html": `{{$_ := .DB.QueryRows "SELECT name FROM users"}}ok`,
		},
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)

	w := doRequest(inst, http.MethodGet, "/skip")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "ok" {
		t.Fatalf("status=%d body=%q, want 200 ok", w.Code, w.Body.String())
	}
	// Subsequent request on single-conn SQLite must succeed without locked/busy errors.
	if n := countUsers(t, db); n != 2 {
		t.Errorf("countUsers = %d, want 2", n)
	}
}

func TestDotSQL_OwnedDBLifecycleAndManualTx(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "owned.sqlite")
	fs := afero.NewMemMapFs()
	files := map[string]string{
		".init.html": `{{define "INIT setup"}}{{$_ := .DB.Exec "CREATE TABLE IF NOT EXISTS items (name TEXT)"}}{{end}}`,
		"commit.html": `{{$_ := .DB.Exec "INSERT INTO items (name) VALUES ('kept')"}}{{$_ := .DB.Commit}}ok`,
		"rb.html":     `{{$_ := .DB.Exec "INSERT INTO items (name) VALUES ('dropped')"}}{{$_ := .DB.Rollback}}ok`,
		"count.html":  `{{.DB.QueryVal "SELECT count(*) FROM items"}}`,
	}
	for k, v := range files {
		if err := afero.WriteFile(fs, k, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateFS(fs),
		dotsql.WithSQL(dotsql.DotSQLConfig{
			Name:         "DB",
			Driver:       "sqlite3",
			ConnStr:      "file:" + dbPath,
			MaxOpenConns: 1,
		}),
	)
	if err != nil {
		t.Fatalf("Options: %v", err)
	}
	srv, err := cfg.Server()
	if err != nil {
		t.Fatalf("Server: %v", err)
	}
	t.Cleanup(func() { srv.Stop() })

	for _, p := range []string{"/commit", "/rb"} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %q", p, w.Code, w.Body.String())
		}
	}

	// Reload isolates owned DBs cleanly and persists committed rows across reload.
	if err := srv.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/count", nil))
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "1" {
		t.Fatalf("GET /count = %d %q, want 200 1", w.Code, w.Body.String())
	}
}

func TestDotSQL_RollbackOn4xxAnd5xxStatuses(t *testing.T) {
	db := newTestDB(t)
	inst := buildInstance(t,
		map[string]string{
			"rw400.html":  `{{$_ := .DB.Exec "INSERT INTO users (name) VALUES ('bad1')"}}{{.Resp.RespondWith 400 "invalid"}}`,
			"rs422.html":  `{{$_ := .DB.Exec "INSERT INTO users (name) VALUES ('bad2')"}}{{.Resp.ReturnStatus 422}}unprocessable`,
			"set500.html": `{{$_ := .DB.Exec "INSERT INTO users (name) VALUES ('bad3')"}}{{.Resp.SetStatus 500}}err`,
			"rw303.html":  `{{$_ := .DB.Exec "INSERT INTO users (name) VALUES ('redirected')"}}{{.Resp.RespondWith 303 ""}}`,
			"audit.html":  `{{$_ := .DB.Exec "INSERT INTO users (name) VALUES ('audited')"}}{{$_ := .DB.Commit}}{{$_ := .DB.Exec "INSERT INTO users (name) VALUES ('rolled-back')"}}{{.Resp.RespondWith 403 "denied"}}`,
			"dupcol.html": `{{.DB.QueryVal "SELECT 1, 2"}}`,
		},
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)

	if w := doRequest(inst, http.MethodGet, "/rw400"); w.Code != 400 || w.Body.String() != "invalid" {
		t.Fatalf("/rw400 = %d %q, want 400 invalid", w.Code, w.Body.String())
	}
	if w := doRequest(inst, http.MethodGet, "/rs422"); w.Code != 422 {
		t.Fatalf("/rs422 = %d, want 422", w.Code)
	}
	if w := doRequest(inst, http.MethodGet, "/set500"); w.Code != 500 {
		t.Fatalf("/set500 = %d, want 500", w.Code)
	}
	if n := countUsers(t, db); n != 2 {
		t.Fatalf("countUsers after 4xx/5xx responses = %d, want 2 (all rolled back)", n)
	}

	// < 400 early return still commits by default.
	if w := doRequest(inst, http.MethodGet, "/rw303"); w.Code != 303 {
		t.Fatalf("/rw303 = %d, want 303", w.Code)
	}
	if n := countUsers(t, db); n != 3 {
		t.Fatalf("countUsers after 303 = %d, want 3", n)
	}

	// Explicit .DB.Commit before >= 400 persists the committed tx while rolling back subsequent uncommitted work.
	if w := doRequest(inst, http.MethodGet, "/audit"); w.Code != 403 {
		t.Fatalf("/audit = %d, want 403", w.Code)
	}
	if n := countUsers(t, db); n != 4 {
		t.Fatalf("countUsers after explicit Commit + 403 = %d, want 4", n)
	}

	// Multi-column QueryVal with colliding anonymous column names must fail.
	if w := doRequest(inst, http.MethodGet, "/dupcol"); w.Code != http.StatusInternalServerError {
		t.Fatalf("/dupcol = %d, want 500", w.Code)
	}
}

func TestDotSQL_InitRejectsEmptyConfig(t *testing.T) {
	cfg := xtemplate.New()
	cfg.PluginsRaw = append(cfg.PluginsRaw, []byte(`{"type":"sql","name":"DB","driver":"sqlite3"}`))
	if _, err := cfg.Options(xtemplate.WithTemplateFS(afero.NewMemMapFs())); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Instance(); err == nil {
		t.Fatal("expected Init error when connstr is missing")
	}
}

// TestDotSQL_QueryRowsCollect verifies that collecting .DB.QueryRows into a
// slice supports len, indexing, and multi-pass iteration with no map or BLOB
// byte-slice aliasing across rows.
func TestDotSQL_QueryRowsCollect(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("failed to open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.Exec(`CREATE TABLE items (id INTEGER, name TEXT, raw BLOB, opt TEXT)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO items (id, name, raw, opt) VALUES (1, 'alpha', X'6161', NULL), (2, 'beta', X'626262', 'set'), (3, 'gamma', X'6363', NULL)`); err != nil {
		t.Fatalf("seed items: %v", err)
	}

	inst := buildInstance(t,
		map[string]string{
			"collect.html": `{{- $rows := .DB.QueryRows "SELECT id, name, raw, opt FROM items ORDER BY id" | collect -}}
len={{len $rows}};first={{(index $rows 0).name}};last={{(index $rows 2).name}};pass1={{range $rows}}{{.id}}:{{.name}}:{{printf "%s" .raw}}:{{.opt}}|{{end}};pass2={{range $rows}}{{.name}},{{end}}`,
		},
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)

	w := doRequest(inst, http.MethodGet, "/collect")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%q", w.Code, w.Body.String())
	}
	want := "len=3;first=alpha;last=gamma;pass1=1:alpha:aa:|2:beta:bbb:set|3:gamma:cc:|;pass2=alpha,beta,gamma,"
	if got := w.Body.String(); got != want {
		t.Errorf("body =\n  %q\nwant:\n  %q", got, want)
	}
}

// TestDotSQL_SSEAutocommitSeesFreshWrites verifies that SSE/flushing handlers
// run DotSQL statements in autocommit mode without holding a transaction open:
// concurrent writes succeed even with MaxOpenConns(1) and WAL subscribers see
// fresh committed snapshots on every iteration without calling .DB.Commit.
func TestDotSQL_SSEAutocommitSeesFreshWrites(t *testing.T) {
	cases := []struct {
		name  string
		open  func(t *testing.T) *sql.DB
	}{
		{
			name: "memory_single_conn",
			open: newTestDB,
		},
		{
			name: "wal_multi_conn",
			open: func(t *testing.T) *sql.DB {
				t.Helper()
				dsn := "file:" + filepath.Join(t.TempDir(), "wal.sqlite") + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
				db, err := sql.Open("sqlite3", dsn)
				if err != nil {
					t.Fatalf("open wal sqlite: %v", err)
				}
				t.Cleanup(func() { _ = db.Close() })
				if _, err := db.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO users (name) VALUES ('alice'), ('bob')`); err != nil {
					t.Fatalf("seed wal db: %v", err)
				}
				return db
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := tc.open(t)
			inst := buildInstance(t,
				map[string]string{
					".routes.html": `
{{- define "SSE /events"}}
{{- $ch := .Bus.Subscribe "users"}}
{{- .Flush.SendSSE "" (printf "init=%v" (.DB.QueryVal "SELECT count(*) FROM users"))}}
{{- range $ch}}
{{- $.Flush.SendSSE "" (printf "count=%v" ($.DB.QueryVal "SELECT count(*) FROM users"))}}
{{- end}}
{{- end}}
{{- define "POST /users"}}
{{- $_ := .DB.Exec "INSERT INTO users (name) VALUES (?)" (.Req.FormValue "name")}}
{{- $_ := .DB.Commit}}
{{- $_ := .Bus.Publish "users" "changed"}}
ok
{{- end}}`,
				},
				dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
				dotbus.WithBus(dotbus.DotBusConfig{Name: "Bus", Buffer: 8}),
			)

			srv := httptest.NewServer(inst)
			t.Cleanup(srv.Close)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			t.Cleanup(cancel)

			req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Accept", "text/event-stream")
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatalf("GET /events: %v", err)
			}
			t.Cleanup(func() { _ = resp.Body.Close() })

			sc := bufio.NewScanner(resp.Body)
			waitData := func(want string) {
				t.Helper()
				for sc.Scan() {
					if sc.Text() == "data: "+want {
						return
					}
				}
				t.Fatalf("stream ended before %q (err=%v)", want, sc.Err())
			}

			waitData("init=2")

			for _, step := range []struct {
				name string
				want string
			}{
				{"carol", "count=3"},
				{"dave", "count=4"},
			} {
				postResp, err := srv.Client().Post(srv.URL+"/users?name="+step.name, "", nil)
				if err != nil {
					t.Fatalf("POST /users (%s): %v", step.name, err)
				}
				_ = postResp.Body.Close()
				if postResp.StatusCode != http.StatusOK {
					t.Fatalf("POST /users (%s) status = %d, want 200", step.name, postResp.StatusCode)
				}
				waitData(step.want)
			}
		})
	}
}

func TestDotSQL_SSEUnconsumedQueryRowsClosed(t *testing.T) {
	db := newTestDB(t)
	inst := buildInstance(t,
		map[string]string{
			".events.html": `{{define "SSE /skip"}}{{$_ := .DB.QueryRows "SELECT name FROM users"}}{{.Flush.SendSSE "" "ok"}}{{end}}`,
		},
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)

	r := httptest.NewRequest(http.MethodGet, "/skip", nil)
	r.Header.Set("Accept", "text/event-stream")
	w := httptest.NewRecorder()
	inst.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data: ok") {
		t.Fatalf("SSE /skip = %d %q, want 200 data: ok", w.Code, w.Body.String())
	}
	if n := countUsers(t, db); n != 2 {
		t.Errorf("countUsers = %d, want 2", n)
	}
}
