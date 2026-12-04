# How to test template apps

Because routing, SQL queries, authorization rules, and HTML live directly in `.html` templates, testing an xtemplate app means testing three layers: offline static checks, end-to-end HTTP flows, and (when you have Go in the repo) fast in-process `httptest` tests.

## 1. Run offline static checks (`xtemplate check`)

Start every test run and CI job with `xtemplate check`. It parses every template, validates `.` / `$` field and method chains against configured plugin prototypes, checks `{{template}}` and `.X.Template` targets, rejects unclaimed `{{meta}}` declarations, and verifies `dotauthz` route coverage—without opening databases or running `INIT` templates.

```shell
xtemplate check -f config.json
```

If your app has no `config.json`, pass the templates directory directly:

```shell
xtemplate check templates
```

A non-zero exit code reports `file:line` diagnostics suitable for editor hooks and pre-commit checks.

## 2. Test pure template repos with Hurl (no Go code required)

For template-only repositories, [Hurl](https://hurl.dev/) runs declarative HTTP assertions (status codes, headers, HTML substrings, regex captures, form submissions, and cookies) against a real `xtemplate` process.

1. Write a `.hurl` test file describing an end-to-end user flow (see [`examples/contacts/tests/contacts.hurl`](../../examples/contacts/tests/contacts.hurl) and [`examples/authz/tests/authz.hurl`](../../examples/authz/tests/authz.hurl)):

```hurl
GET http://localhost:8080/
HTTP 200
[Asserts]
body contains "<h1>Contacts</h1>"
body contains "No contacts yet."

POST http://localhost:8080/contacts
[FormParams]
name: Ada Lovelace
phone: 555-0100
HTTP 303
[Asserts]
header "Location" == "/"

GET http://localhost:8080/
HTTP 200
[Captures]
id: regex "/contacts/(\\d+)/delete"
[Asserts]
body contains "Ada Lovelace"

POST http://localhost:8080/contacts/{{id}}/delete
HTTP 303

GET http://localhost:8080/
HTTP 200
[Asserts]
body not contains "Ada Lovelace"
```

2. Run `xtemplate` against a fresh working directory or disposable SQLite file, execute `hurl --test`, and stop the server:

```shell
tmp=$(mktemp -d)
cp -r config.json templates "$tmp/"
(cd "$tmp" && xtemplate --config-file config.json --listen 127.0.0.1:18080) &
pid=$!
trap 'kill "$pid" 2>/dev/null; rm -rf "$tmp"' EXIT

# Wait briefly for startup, then remap localhost:8080 to the ephemeral port.
sleep 0.5
hurl --test --connect-to localhost:8080:127.0.0.1:18080 tests/*.hurl
```

Using `--connect-to` keeps `localhost:8080` hardcoded in `.hurl` files while allowing CI jobs to run suites in parallel on ephemeral ports (`--listen :0`).

> [!TIP]
> Because `xtemplate` defaults to `--log-level -2` (one `"request served"` access log line per request to stdout), subprocess test harnesses that spawn `xtemplate` with captured pipes should pass `--log-level 0` (or `4`) or redirect stdout/stderr to a file rather than an unread OS pipe so the pipe buffer cannot fill up and stall the server during long test runs.

## 3. Test in-process with Go `httptest` and in-memory SQLite

When your repo already includes Go (for a custom plugin, embedded binary, or Go test runner), build an `*xtemplate.Instance` directly inside a `*_test.go` file. There are no sockets, no sleeps, and each test gets an isolated in-memory SQLite database.

```go
package contacts_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/plugins/dotsql"

	_ "github.com/ncruces/go-sqlite3/driver"
)

func TestContactsCRUD(t *testing.T) {
	db, err := sql.Open("sqlite3", "file::memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	// Pin to 1 connection so all queries share the same in-memory database.
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateDir("templates"),
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if err := cfg.Check(); err != nil {
		t.Fatalf("check: %v", err)
	}

	inst, err := cfg.Instance()
	if err != nil {
		t.Fatalf("instance: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	form := url.Values{"name": {"Ada Lovelace"}, "phone": {"555-0100"}}
	req := httptest.NewRequest(http.MethodPost, "/contacts", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	inst.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("POST /contacts: got %d, want 303", w.Code)
	}

	w = httptest.NewRecorder()
	inst.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Ada Lovelace") {
		t.Fatalf("GET /: status=%d body=%q", w.Code, w.Body.String())
	}
}
```

### Practical notes for `httptest`

- **SQLite in-memory pools:** always call `db.SetMaxOpenConns(1)` with `file::memory:` (or use a per-test temp file via `filepath.Join(t.TempDir(), "test.sqlite")`). If `database/sql` opens a second connection to `file::memory:`, SQLite creates a separate empty database.
- **Multiple plugins sharing SQLite (e.g. `sql` + `authz`):** pass the same `*sql.DB` to both `dotsql.WithSQL` and `dotauthz.WithAuthz`—or use a `t.TempDir()` SQLite file with `?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)` so concurrent reads from `dotauthz` do not block on `MaxOpenConns(1)`.
- **Cross-origin headers:** `httptest.NewRequest` omits `Origin` and `Sec-Fetch-Site`, which Go's `CrossOriginProtection` allows by default; when testing cross-origin rejections explicitly, set `Origin` / `Sec-Fetch-Site` on the request.
- **Trusted proxy headers with `dotauthz`:** set `req.RemoteAddr = "127.0.0.1:12345"` and `req.Header.Set("X-Remote-User", "alice")` alongside `TrustedProxies: []string{"127.0.0.1"}`.

See the complete runnable Go test in [`examples/contacts/contacts_test.go`](../../examples/contacts/contacts_test.go) alongside the Hurl suite in [`examples/contacts/tests/contacts.hurl`](../../examples/contacts/tests/contacts.hurl).

## Related

- [CLI reference: `xtemplate check`](../reference/cli.md)
- [Instance loading: static validation](../reference/instance-loading.md#static-validation)
- [Examples test suites](../../examples/README.md)
