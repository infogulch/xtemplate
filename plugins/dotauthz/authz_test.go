package dotauthz_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/plugins/dotauthz"
	"github.com/spf13/afero"

	_ "github.com/ncruces/go-sqlite3/driver"
)

func newMemFS(t *testing.T, files map[string]string) afero.Fs {
	t.Helper()
	fs := afero.NewMemMapFs()
	for name, content := range files {
		if err := afero.WriteFile(fs, name, []byte(content), 0o644); err != nil {
			t.Fatalf("write %q: %v", name, err)
		}
	}
	return fs
}

func buildInst(t *testing.T, files map[string]string, opts ...xtemplate.Option) *xtemplate.Instance {
	t.Helper()
	allOpts := append([]xtemplate.Option{xtemplate.WithTemplateFS(newMemFS(t, files))}, opts...)
	cfg, err := xtemplate.New().Options(allOpts...)
	if err != nil {
		t.Fatalf("Options: %v", err)
	}
	// Disable CrossOriginProtection so tests can issue synthetic POST/DELETE freely.
	cfg.CrossOrigin.Disabled = true
	inst, err := cfg.Instance()
	if err != nil {
		t.Fatalf("Instance: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })
	return inst
}

func doReq(inst *xtemplate.Instance, method, target, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = remoteAddr
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	inst.ServeHTTP(w, r)
	return w
}

func TestTrustedProxySpoofingProtection(t *testing.T) {
	t.Run("empty trusted_proxies treats all requests as anonymous", func(t *testing.T) {
		inst := buildInst(t, map[string]string{
			"whoami.html": `{{- meta "authz" "authenticated" -}}user={{.Auth.User}} roles={{.Auth.HasRole "admin"}}`,
		}, dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
			Name: "Auth",
		}))
		w := doReq(inst, http.MethodGet, "/whoami", "127.0.0.1:1234", map[string]string{
			"X-Remote-User": "alice",
		})
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401 (no trusted proxies configured)", w.Code)
		}
	})

	t.Run("untrusted remote addr cannot spoof user or roles", func(t *testing.T) {
		inst := buildInst(t, map[string]string{
			"whoami.html": `{{- meta "authz" "allow admin" -}}user={{.Auth.User}} roles={{.Auth.HasRole "admin"}}`,
		}, dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
			Name:           "Auth",
			TrustedProxies: []string{"127.0.0.1", "10.0.0.0/8", "::1"},
			RolesHeader:    "X-Remote-Roles",
		}))

		// Untrusted client IP spoofing headers -> 401
		w := doReq(inst, http.MethodGet, "/whoami", "203.0.113.5:54321", map[string]string{
			"X-Remote-User":  "alice",
			"X-Remote-Roles": "admin",
		})
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("untrusted IP status = %d, want 401", w.Code)
		}

		// Trusted IPv4, CIDR, IPv6, IPv4-mapped IPv6 -> 200
		for _, remote := range []string{"127.0.0.1:4321", "10.2.3.4:80", "[::1]:9999", "[::ffff:127.0.0.1]:5555"} {
			w = doReq(inst, http.MethodGet, "/whoami", remote, map[string]string{
				"X-Remote-User":  "alice",
				"X-Remote-Roles": "editor, admin",
			})
			if w.Code != http.StatusOK || w.Body.String() != "user=alice roles=true" {
				t.Errorf("remote %s: status=%d body=%q", remote, w.Code, w.Body.String())
			}
		}

		// Smuggled duplicate user header lines -> fail closed (401)
		r := httptest.NewRequest(http.MethodGet, "/whoami", nil)
		r.RemoteAddr = "127.0.0.1:4321"
		r.Header.Add("X-Remote-User", "alice")
		r.Header.Add("X-Remote-User", "bob")
		r.Header.Set("X-Remote-Roles", "admin")
		rec := httptest.NewRecorder()
		inst.ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("duplicate user headers status = %d, want 401", rec.Code)
		}
	})
}

func TestPublicSubtreesExplicitDenyAndAllHandlerKinds(t *testing.T) {
	inst := buildInst(t, map[string]string{
		".authz.html": `{{- meta "authz"
			"public GET /assets/"
			"pattern GET /assets/admin.js"
			"allow admin"
			"deny GET /private.css"
			"deny GET /api/ping"
		-}}`,
		"index.html":      `{{- meta "authz" "public" -}}HOME`,
		"secret.html":     `{{- meta "authz" "deny" -}}SECRET`,
		".events.html":    `{{define "SSE /events"}}{{- meta "authz" "authenticated" -}}data: hi{{end}}`,
		"assets/app.css":  `body{}`,
		"assets/admin.js": `alert(1)`,
		"private.css":     `secret{}`,
	},
		xtemplate.WithHandler("GET /api/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("pong"))
		})),
		dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
			Name:           "Auth",
			TrustedProxies: []string{"127.0.0.1"},
			UserRoles: map[string][]string{
				"alice": {"admin"},
				"bob":   {"viewer"},
			},
		}),
	)

	// Public landing page & public static asset
	if w := doReq(inst, http.MethodGet, "/", "203.0.113.1:1", nil); w.Code != http.StatusOK || w.Body.String() != "HOME" {
		t.Errorf("GET / status=%d body=%q", w.Code, w.Body.String())
	}
	if w := doReq(inst, http.MethodGet, "/assets/app.css", "203.0.113.1:1", nil); w.Code != http.StatusOK {
		t.Errorf("GET /assets/app.css status=%d, want 200", w.Code)
	}

	// More-specific rule overrides public subtree
	if w := doReq(inst, http.MethodGet, "/assets/admin.js", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusForbidden {
		t.Errorf("bob GET /assets/admin.js status=%d, want 403", w.Code)
	}
	if w := doReq(inst, http.MethodGet, "/assets/admin.js", "127.0.0.1:1", map[string]string{"X-Remote-User": "alice"}); w.Code != http.StatusOK {
		t.Errorf("alice GET /assets/admin.js status=%d, want 200", w.Code)
	}

	// Explicitly denied routes and traversal attempts fail closed (401 anon / 403 authed)
	for _, target := range []string{"/secret", "/private.css", "/api/ping", "/assets/../private.css", "/nonexistent"} {
		if w := doReq(inst, http.MethodGet, target, "127.0.0.1:1", nil); w.Code != http.StatusUnauthorized {
			t.Errorf("anon GET %s status=%d, want 401", target, w.Code)
		}
		if w := doReq(inst, http.MethodGet, target, "127.0.0.1:1", map[string]string{"X-Remote-User": "alice"}); w.Code != http.StatusForbidden {
			t.Errorf("alice GET %s status=%d, want 403", target, w.Code)
		}
	}

	// SSE denied before stream headers open
	w := doReq(inst, http.MethodGet, "/events", "127.0.0.1:1", map[string]string{"Accept": "text/event-stream"})
	if w.Code != http.StatusUnauthorized {
		t.Errorf("anon SSE status=%d, want 401", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); strings.Contains(ct, "text/event-stream") {
		t.Errorf("SSE Content-Type=%q must not open when denied", ct)
	}
}

func TestRouteCoverageAndCatchAll(t *testing.T) {
	t.Run("zero meta entries fails coverage check offline", func(t *testing.T) {
		cfg, err := xtemplate.New().Options(
			xtemplate.WithTemplateFS(newMemFS(t, map[string]string{
				"index.html": `HOME`,
				"style.css":  `body{}`,
			})),
			dotauthz.WithAuthz(dotauthz.DotAuthzConfig{Name: "Auth"}),
		)
		if err != nil {
			t.Fatalf("Options: %v", err)
		}
		err = cfg.Check()
		if err == nil || !strings.Contains(err.Error(), "uncovered route(s)") || !strings.Contains(err.Error(), "GET /{$}") || !strings.Contains(err.Error(), "GET /style.css") {
			t.Fatalf("Check err = %v, want uncovered routes GET /{$} and GET /style.css", err)
		}
	})

	t.Run("opt-in ServeMux catch-all covers all routes", func(t *testing.T) {
		inst := buildInst(t, map[string]string{
			".authz.html": `{{- meta "authz" "authenticated /" -}}`,
			"index.html": `HOME {{.Auth.User}}`,
			"other.html": `OTHER`,
		}, dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
			Name:           "Auth",
			TrustedProxies: []string{"127.0.0.1"},
		}))

		if w := doReq(inst, http.MethodGet, "/other", "127.0.0.1:1", nil); w.Code != http.StatusUnauthorized {
			t.Errorf("anon /other status=%d, want 401", w.Code)
		}
		if w := doReq(inst, http.MethodGet, "/other", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusOK {
			t.Errorf("bob /other status=%d, want 200", w.Code)
		}
	})

	t.Run("GET-only catch-all still flags uncovered POST route", func(t *testing.T) {
		cfg, err := xtemplate.New().Options(
			xtemplate.WithTemplateFS(newMemFS(t, map[string]string{
				".authz.html": `{{- meta "authz" "public GET /" -}}`,
				"index.html":  `{{define "POST /items"}}ok{{end}}HOME`,
			})),
			dotauthz.WithAuthz(dotauthz.DotAuthzConfig{Name: "Auth"}),
		)
		if err != nil {
			t.Fatalf("Options: %v", err)
		}
		err = cfg.Check()
		if err == nil || !strings.Contains(err.Error(), "POST /items") {
			t.Fatalf("Check err = %v, want uncovered POST /items", err)
		}
	})

	t.Run("multi-segment wildcard not falsely covered by fixed-depth rules", func(t *testing.T) {
		// Single-segment {id} does not cover /files/ or /files/a/b.
		cfg, err := xtemplate.New().Options(
			xtemplate.WithTemplateFS(newMemFS(t, map[string]string{
				".authz.html":        `{{- meta "authz" "public GET /files/{id}" -}}`,
				"files/{path...}.html": `FILE`,
			})),
			dotauthz.WithAuthz(dotauthz.DotAuthzConfig{Name: "Auth"}),
		)
		if err != nil {
			t.Fatalf("Options: %v", err)
		}
		if err := cfg.Check(); err == nil || !strings.Contains(err.Error(), "GET /files/{path...}") {
			t.Fatalf("Check err = %v, want uncovered GET /files/{path...}", err)
		}

		// Depth 0 + depth 1 still misses depth 2 (/files/a/b).
		cfg, err = xtemplate.New().Options(
			xtemplate.WithTemplateFS(newMemFS(t, map[string]string{
				".authz.html":          `{{- meta "authz" "public GET /files/{$}" "public GET /files/{a}" -}}`,
				"files/{path...}.html": `FILE`,
			})),
			dotauthz.WithAuthz(dotauthz.DotAuthzConfig{Name: "Auth"}),
		)
		if err != nil {
			t.Fatalf("Options: %v", err)
		}
		if err := cfg.Check(); err == nil || !strings.Contains(err.Error(), "GET /files/{path...}") {
			t.Fatalf("Check err = %v, want uncovered GET /files/{path...}", err)
		}

		// Subtree rule GET /files/ covers all depths of GET /files/{path...}.
		cfg, err = xtemplate.New().Options(
			xtemplate.WithTemplateFS(newMemFS(t, map[string]string{
				".authz.html":          `{{- meta "authz" "public GET /files/" -}}`,
				"files/{path...}.html": `FILE`,
			})),
			dotauthz.WithAuthz(dotauthz.DotAuthzConfig{Name: "Auth"}),
		)
		if err != nil {
			t.Fatalf("Options: %v", err)
		}
		if err := cfg.Check(); err != nil {
			t.Fatalf("expected GET /files/ to cover GET /files/{path...}, got %v", err)
		}
	})

	t.Run("methodless handler requires methodless authz rule", func(t *testing.T) {
		noop := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})
		cfg, err := xtemplate.New().Options(
			xtemplate.WithTemplateFS(newMemFS(t, map[string]string{
				".authz.html": `{{- meta "authz" "public GET /api/ping" -}}`,
			})),
			xtemplate.WithHandler("/api/ping", noop),
			dotauthz.WithAuthz(dotauthz.DotAuthzConfig{Name: "Auth"}),
		)
		if err != nil {
			t.Fatalf("Options: %v", err)
		}
		if err := cfg.Check(); err == nil || !strings.Contains(err.Error(), "/api/ping") {
			t.Fatalf("Check err = %v, want uncovered /api/ping (GET-only rule misses POST/etc.)", err)
		}

		cfg, err = xtemplate.New().Options(
			xtemplate.WithTemplateFS(newMemFS(t, map[string]string{
				".authz.html": `{{- meta "authz" "public /api/ping" -}}`,
			})),
			xtemplate.WithHandler("/api/ping", noop),
			dotauthz.WithAuthz(dotauthz.DotAuthzConfig{Name: "Auth"}),
		)
		if err != nil {
			t.Fatalf("Options: %v", err)
		}
		if err := cfg.Check(); err != nil {
			t.Fatalf("expected methodless rule to cover /api/ping, got %v", err)
		}
	})

	t.Run("hostless route not covered by host-scoped rule, wildcard not covered by literal probe", func(t *testing.T) {
		cfg, err := xtemplate.New().Options(
			xtemplate.WithTemplateFS(newMemFS(t, map[string]string{
				".authz.html": `{{- meta "authz" "public GET example.com/foo" "public GET /items/__xt_check__" -}}`,
				"foo.html":    `FOO`,
				"items/{id}.html": `ITEM`,
			})),
			dotauthz.WithAuthz(dotauthz.DotAuthzConfig{Name: "Auth"}),
		)
		if err != nil {
			t.Fatalf("Options: %v", err)
		}
		err = cfg.Check()
		if err == nil || !strings.Contains(err.Error(), "GET /foo") || !strings.Contains(err.Error(), "GET /items/{id}") {
			t.Fatalf("Check err = %v, want both GET /foo and GET /items/{id} uncovered", err)
		}
	})
}

func TestRoleHierarchyAndCycleSafety(t *testing.T) {
	inst := buildInst(t, map[string]string{
		".authz.html": `{{- meta "authz"
			"role admin editor"
			"role editor viewer"
			"role cycleA cycleB"
			"role cycleB cycleA"
		-}}`,
		"edit.html": `{{- meta "authz" "allow viewer" -}}{{define "POST /edit"}}{{- meta "authz" "allow editor" -}}EDITED{{end}}EDIT-FORM`,
		"view.html": `{{- meta "authz" "allow viewer" -}}VIEWED`,
	}, dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
		Name:           "Auth",
		TrustedProxies: []string{"127.0.0.1"},
		UserRoles: map[string][]string{
			"alice": {"admin"},
			"bob":   {"viewer"},
		},
	}))

	// Admin inherits editor -> viewer transitively.
	if w := doReq(inst, http.MethodGet, "/view", "127.0.0.1:1", map[string]string{"X-Remote-User": "alice"}); w.Code != http.StatusOK {
		t.Errorf("alice GET /view status=%d, want 200", w.Code)
	}
	if w := doReq(inst, http.MethodPost, "/edit", "127.0.0.1:1", map[string]string{"X-Remote-User": "alice"}); w.Code != http.StatusOK {
		t.Errorf("alice POST /edit status=%d, want 200", w.Code)
	}
	// Viewer cannot edit.
	if w := doReq(inst, http.MethodGet, "/view", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusOK {
		t.Errorf("bob GET /view status=%d, want 200", w.Code)
	}
	if w := doReq(inst, http.MethodPost, "/edit", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusForbidden {
		t.Errorf("bob POST /edit status=%d, want 403", w.Code)
	}
}

func TestSQLiteReBAC_QueryRoleQueryAndDotAuthz(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "rebac.sqlite")
	db, err := sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	_, err = db.Exec(`
		CREATE TABLE items (id INTEGER PRIMARY KEY, owner TEXT NOT NULL);
		INSERT INTO items (id, owner) VALUES (1, 'alice'), (2, 'bob');
		CREATE TABLE memberships (project_id TEXT NOT NULL, user_id TEXT NOT NULL, role TEXT NOT NULL);
		INSERT INTO memberships (project_id, user_id, role) VALUES
			('p1', 'bob', 'owner'),
			('p1', 'carol', 'viewer');
	`)
	if err != nil {
		t.Fatalf("seed db: %v", err)
	}

	inst := buildInst(t, map[string]string{
		".authz.html": `{{- meta "authz"
			"role owner editor"
			"role editor viewer"
		-}}`,
		"index.html": `{{- meta "authz" "authenticated" -}}can1={{.Auth.Can "DELETE" "/items/1"}} can2={{.Auth.Can "DELETE" "/items/2"}} canP1={{.Auth.Can "POST" "/projects/p1/edit"}}`,
		".routes.html": `
{{define "DELETE /items/{id}"}}
{{- meta "authz" "allow admin" -}}
{{- meta "authz" "query SELECT 1 FROM items WHERE owner = ? AND id = ?" -}}
deleted:{{.Req.PathValue "id"}}
{{- end}}

{{define "POST /projects/{id}/edit"}}
{{- meta "authz"
	"allow editor"
	"role_query SELECT role FROM memberships WHERE project_id = ? AND user_id = ?"
	"params id user"
-}}
edited:{{.Req.PathValue "id"}}
{{- end}}

{{define "GET /check/{id}"}}
{{- meta "authz" "authenticated" -}}
{{.Auth.Require "DELETE" (printf "/items/%s" (.Req.PathValue "id"))}}allowed
{{- end}}
`,
	}, dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
		Name:           "Auth",
		TrustedProxies: []string{"127.0.0.1"},
		Driver:         "sqlite3",
		ConnStr:        "file:" + dbPath,
		UserRoles: map[string][]string{
			"admin1": {"admin"},
		},
	}))

	// Ownership query (default params ["user", "id"]): bob owns item 2, not item 1.
	if w := doReq(inst, http.MethodDelete, "/items/2", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "deleted:2" {
		t.Errorf("bob DELETE /items/2 status=%d body=%q", w.Code, w.Body.String())
	}
	if w := doReq(inst, http.MethodDelete, "/items/1", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusForbidden {
		t.Errorf("bob DELETE /items/1 status=%d, want 403", w.Code)
	}
	// Admin bypasses ownership check via static allow.
	if w := doReq(inst, http.MethodDelete, "/items/2", "127.0.0.1:1", map[string]string{"X-Remote-User": "admin1"}); w.Code != http.StatusOK {
		t.Errorf("admin1 DELETE /items/2 status=%d, want 200", w.Code)
	}

	// RoleQuery (explicit params ["id", "user"]): bob has "owner" -> implies "editor" (200); carol has "viewer" (403).
	if w := doReq(inst, http.MethodPost, "/projects/p1/edit", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusOK {
		t.Errorf("bob POST /projects/p1/edit status=%d, want 200", w.Code)
	}
	if w := doReq(inst, http.MethodPost, "/projects/p1/edit", "127.0.0.1:1", map[string]string{"X-Remote-User": "carol"}); w.Code != http.StatusForbidden {
		t.Errorf("carol POST /projects/p1/edit status=%d, want 403", w.Code)
	}

	// .Auth.Can stays in sync with middleware enforcement.
	w := doReq(inst, http.MethodGet, "/", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"})
	if w.Code != http.StatusOK || w.Body.String() != "can1=false can2=true canP1=true" {
		t.Errorf("bob .Auth.Can body=%q status=%d", w.Body.String(), w.Code)
	}
	w = doReq(inst, http.MethodGet, "/", "127.0.0.1:1", map[string]string{"X-Remote-User": "carol"})
	if w.Code != http.StatusOK || w.Body.String() != "can1=false can2=false canP1=false" {
		t.Errorf("carol .Auth.Can body=%q status=%d", w.Body.String(), w.Code)
	}

	// .Auth.Require returns 403 via ErrorStatus on denial and 200 on allow.
	if w := doReq(inst, http.MethodGet, "/check/1", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusForbidden {
		t.Errorf("bob .Auth.Require /check/1 status=%d, want 403", w.Code)
	}
	if w := doReq(inst, http.MethodGet, "/check/2", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "allowed" {
		t.Errorf("bob .Auth.Require /check/2 status=%d body=%q", w.Code, w.Body.String())
	}
}

func TestGoCheckHookAndJSONConfig(t *testing.T) {
	t.Run("Go CheckFunc hook", func(t *testing.T) {
		inst := buildInst(t, map[string]string{
			".r.html": `{{define "GET /docs/{id}"}}{{- meta "authz" "check" -}}doc:{{.Req.PathValue "id"}}{{end}}`,
		}, dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
			Name:           "Auth",
			TrustedProxies: []string{"127.0.0.1"},
			Check: func(_ context.Context, req dotauthz.CheckRequest) (bool, error) {
				return req.User == "alice" && req.PathValues["id"] == "42", nil
			},
		}))

		if w := doReq(inst, http.MethodGet, "/docs/42", "127.0.0.1:1", map[string]string{"X-Remote-User": "alice"}); w.Code != http.StatusOK {
			t.Errorf("alice /docs/42 status=%d, want 200", w.Code)
		}
		if w := doReq(inst, http.MethodGet, "/docs/99", "127.0.0.1:1", map[string]string{"X-Remote-User": "alice"}); w.Code != http.StatusForbidden {
			t.Errorf("alice /docs/99 status=%d, want 403", w.Code)
		}
	})

	t.Run("CheckFunc only runs on rules with explicit check directive", func(t *testing.T) {
		calledForAdmin := false
		inst := buildInst(t, map[string]string{
			"admin.html": `{{- meta "authz" "allow admin" -}}admin-only`,
			"doc.html":   `{{- meta "authz" "allow admin" "check" -}}doc-ok`,
		}, dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
			Name:           "Auth",
			TrustedProxies: []string{"127.0.0.1"},
			Check: func(_ context.Context, req dotauthz.CheckRequest) (bool, error) {
				if req.Path == "/admin" {
					calledForAdmin = true
				}
				return true, nil
			},
		}))

		if w := doReq(inst, http.MethodGet, "/admin", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusForbidden {
			t.Fatalf("bob /admin status=%d, want 403 (Check must not run without check directive)", w.Code)
		}
		if calledForAdmin {
			t.Fatal("CheckFunc was invoked on a rule that did not declare \"check\"")
		}
		if w := doReq(inst, http.MethodGet, "/doc", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusOK {
			t.Fatalf("bob /doc status=%d, want 200 (rule declared \"check\")", w.Code)
		}
	})

	t.Run("ops-only JSON config round-trip", func(t *testing.T) {
		cfg := xtemplate.New()
		raw := `{
			"crossorigin": {"disabled": true},
			"plugins": [{
				"type": "authz",
				"name": "Auth",
				"trusted_proxies": ["127.0.0.1"]
			}]
		}`
		if err := json.Unmarshal([]byte(raw), cfg); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if _, err := cfg.Options(xtemplate.WithTemplateFS(newMemFS(t, map[string]string{
			"health.html": `{{- meta "authz" "public" -}}ok`,
			"hello.html":  `{{- meta "authz" "authenticated" -}}hi {{.Auth.User}}`,
		}))); err != nil {
			t.Fatal(err)
		}
		inst, err := cfg.Instance()
		if err != nil {
			t.Fatalf("Instance: %v", err)
		}
		defer func() { _ = inst.Close() }()

		if w := doReq(inst, http.MethodGet, "/health", "203.0.113.1:1", nil); w.Code != http.StatusOK {
			t.Errorf("/health status=%d, want 200", w.Code)
		}
		if w := doReq(inst, http.MethodGet, "/hello", "127.0.0.1:1", map[string]string{"X-Remote-User": "sam"}); w.Code != http.StatusOK || w.Body.String() != "hi sam" {
			t.Errorf("/hello status=%d body=%q", w.Code, w.Body.String())
		}
	})
}

func TestValidationErrorsOffline(t *testing.T) {
	type tc struct {
		cfg   dotauthz.DotAuthzConfig
		files map[string]string
	}
	baseFiles := map[string]string{"index.html": `{{- meta "authz" "public" -}}ok`}

	cases := map[string]tc{
		"invalid proxy IP": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth", TrustedProxies: []string{"not-an-ip"}},
			files: baseFiles,
		},
		"driver without connstr": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth", Driver: "sqlite3"},
			files: baseFiles,
		},
		"empty meta on route": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{"index.html": `{{meta "authz"}}ok`},
		},
		"empty meta in hidden file": {
			cfg: dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{
				".authz.html": `{{meta "authz"}}`,
				"index.html": `{{meta "authz" "public"}}ok`,
			},
		},
		"invalid hidden pattern": {
			cfg: dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{
				".authz.html": `{{meta "authz" "public GET /a/{id}/{id}"}}`,
				"index.html": `{{meta "authz" "public"}}ok`,
			},
		},
		"conflicting patterns between hidden and route": {
			cfg: dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{
				".authz.html": `{{meta "authz" "public GET /{$}"}}`,
				"index.html": `{{meta "authz" "authenticated"}}ok`,
			},
		},
		"deny combined with allow": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{"index.html": `{{meta "authz" "deny" "allow admin"}}ok`},
		},
		"public combined with allow": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{"index.html": `{{meta "authz" "public" "allow admin"}}ok`},
		},
		"allow star rejected with hint": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{"index.html": `{{meta "authz" "allow *"}}ok`},
		},
		"role on route rejected": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{"index.html": `{{meta "authz" "role admin member"}}ok`},
		},
		"pattern on route rejected": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{"index.html": `{{meta "authz" "pattern GET /x" "public"}}ok`},
		},
		"allow without pattern in hidden file": {
			cfg: dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{
				".authz.html": `{{meta "authz" "allow admin"}}`,
				"index.html": `{{meta "authz" "public"}}ok`,
			},
		},
		"public without pattern in hidden file": {
			cfg: dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{
				".authz.html": `{{meta "authz" "public"}}`,
				"index.html": `{{meta "authz" "public"}}ok`,
			},
		},
		"role_query without allow": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth", Driver: "sqlite3", ConnStr: "file::memory:"},
			files: map[string]string{"index.html": `{{meta "authz" "role_query SELECT 'admin'"}}ok`},
		},
		"unknown param name": {
			cfg: dotauthz.DotAuthzConfig{Name: "Auth", Driver: "sqlite3", ConnStr: "file::memory:"},
			files: map[string]string{
				".r.html": `{{define "GET /items/{id}"}}{{meta "authz" "query SELECT 1" "params wrong"}}ok{{end}}`,
			},
		},
		"params without query": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{"index.html": `{{meta "authz" "allow admin" "params user"}}ok`},
		},
		"query without DB": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{"index.html": `{{meta "authz" "query SELECT 1"}}ok`},
		},
		"check without CheckFunc": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{"index.html": `{{meta "authz" "check"}}ok`},
		},
		"unknown directive": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{"index.html": `{{meta "authz" "bogus"}}ok`},
		},
		"authenticated combined with allow": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth"},
			files: map[string]string{"index.html": `{{meta "authz" "authenticated" "allow admin"}}ok`},
		},
		"authenticated combined with query": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth", Driver: "sqlite3", ConnStr: "file::memory:"},
			files: map[string]string{"index.html": `{{meta "authz" "authenticated" "query SELECT 1"}}ok`},
		},
		"invalid ipv4-mapped ipv6 cidr": {
			cfg:   dotauthz.DotAuthzConfig{Name: "Auth", TrustedProxies: []string{"::ffff:10.0.0.0/64"}},
			files: map[string]string{"index.html": `{{meta "authz" "public"}}ok`},
		},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			cfg, err := xtemplate.New().Options(
				xtemplate.WithTemplateFS(newMemFS(t, c.files)),
				dotauthz.WithAuthz(c.cfg),
			)
			if err != nil {
				t.Fatalf("Options: %v", err)
			}
			if err := cfg.Check(); err == nil {
				t.Fatalf("case %q: expected Check error, got nil", name)
			}
		})
	}
}

func TestMultiLineRolesHeaderFailsClosed(t *testing.T) {
	inst := buildInst(t,
		map[string]string{
			"index.html": `{{meta "authz" "allow admin"}}secret`,
		},
		dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
			Name:           "Auth",
			TrustedProxies: []string{"127.0.0.1"},
			RolesHeader:    "X-Remote-Roles",
		}),
	)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Remote-User", "alice")
	req.Header.Add("X-Remote-Roles", "viewer")
	req.Header.Add("X-Remote-Roles", "admin")
	w := httptest.NewRecorder()
	inst.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("multi-line RolesHeader status = %d, want 401", w.Code)
	}
}

func TestQueryIsTruthy_FailClosed(t *testing.T) {
	db, err := sql.Open("sqlite3", "file::memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	inst := buildInst(t,
		map[string]string{
			".r.html": `
{{define "GET /f"}}{{meta "authz" "query SELECT 'f' WHERE ? != ''"}}ok{{end}}
{{define "GET /dec"}}{{meta "authz" "query SELECT '0.00' WHERE ? != ''"}}ok{{end}}
{{define "GET /one"}}{{meta "authz" "query SELECT '1' WHERE ? != ''"}}ok{{end}}
`,
		},
		dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
			Name:           "Auth",
			TrustedProxies: []string{"127.0.0.1"},
			DB:             db,
		}),
	)

	for _, tc := range []struct {
		path string
		want int
	}{
		{"/f", http.StatusForbidden},
		{"/dec", http.StatusForbidden},
		{"/one", http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("X-Remote-User", "alice")
		w := httptest.NewRecorder()
		inst.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("GET %s status = %d, want %d", tc.path, w.Code, tc.want)
		}
	}
}

func TestEncodedPathDesyncProtection(t *testing.T) {
	inst := buildInst(t, map[string]string{
		".authz.html": `{{- meta "authz"
			"public GET /files/public/"
			"deny GET /files/"
			"public GET /open/"
			"pattern GET /open/private/"
			"allow admin"
		-}}`,
		"files/{path...}.html": `file:{{.Req.PathValue "path"}}`,
		"open/{path...}.html":  `open:{{.Req.PathValue "path"}}`,
		"can.html":             `{{- meta "authz" "public" -}}can={{.Auth.Can "GET" (.Req.URL.Query.Get "p")}}`,
	}, dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
		Name:           "Auth",
		TrustedProxies: []string{"127.0.0.1"},
		UserRoles:      map[string][]string{"alice": {"admin"}, "bob": {"viewer"}},
	}))

	// Valid public paths succeed.
	if w := doReq(inst, http.MethodGet, "/files/public/readme.txt", "127.0.0.1:1", nil); w.Code != http.StatusOK || w.Body.String() != "file:public/readme.txt" {
		t.Fatalf("public file status=%d body=%q", w.Code, w.Body.String())
	}

	// Encoded dot-segments (%2e%2e) and encoded separators (%2F, %5C) must fail closed.
	attacks := []string{
		"/files/public/%2e%2e/secret.txt",
		"/files/public/%2E%2E/secret.txt",
		"/files/public/%2e/readme.txt",
		"/open/private%2Fdoc.txt",
		"/open/private%2fdoc.txt",
		"/open/private%5cdoc.txt",
		"//files/public/readme.txt",
	}
	for _, target := range attacks {
		if w := doReq(inst, http.MethodGet, target, "127.0.0.1:1", nil); w.Code != http.StatusUnauthorized {
			t.Errorf("anon GET %q status=%d, want 401", target, w.Code)
		}
		if w := doReq(inst, http.MethodGet, target, "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusForbidden {
			t.Errorf("bob GET %q status=%d, want 403", target, w.Code)
		}
	}

	// .Auth.Can rejects protocol-relative "//..." paths and denies non-canonical paths.
	if w := doReq(inst, http.MethodGet, "/can?p=/files/public/../secret.txt", "127.0.0.1:1", nil); w.Code != http.StatusOK || w.Body.String() != "can=false" {
		t.Errorf(".Auth.Can non-canonical status=%d body=%q", w.Code, w.Body.String())
	}
	if w := doReq(inst, http.MethodGet, "/can?p=//evil.com/files/public/x", "127.0.0.1:1", nil); w.Code != http.StatusInternalServerError {
		t.Errorf(".Auth.Can //host status=%d, want 500 error", w.Code)
	}
}

func TestSubdirIndexRedirectAndMultiInstanceIsolation(t *testing.T) {
	t.Run("slashless directory index redirect honors target rule", func(t *testing.T) {
		inst := buildInst(t, map[string]string{
			"index.html":       `{{- meta "authz" "public" -}}root`,
			"pub/index.html":   `{{- meta "authz" "public" -}}pub-idx`,
			"admin/index.html": `{{- meta "authz" "allow admin" -}}admin-idx`,
		}, dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
			Name:           "Auth",
			TrustedProxies: []string{"127.0.0.1"},
			UserRoles:      map[string][]string{"alice": {"admin"}, "bob": {"viewer"}},
		}))

		// Public subdir index redirects /pub -> /pub/.
		w := doReq(inst, http.MethodGet, "/pub", "127.0.0.1:1", nil)
		if w.Code < 300 || w.Code >= 400 || w.Header().Get("Location") != "/pub/" {
			t.Fatalf("GET /pub status=%d loc=%q, want 3xx to /pub/", w.Code, w.Header().Get("Location"))
		}

		// Restricted subdir index denies unauthorized /admin before redirecting, allows admin.
		if w := doReq(inst, http.MethodGet, "/admin", "127.0.0.1:1", nil); w.Code != http.StatusUnauthorized {
			t.Errorf("anon GET /admin status=%d, want 401", w.Code)
		}
		if w := doReq(inst, http.MethodGet, "/admin", "127.0.0.1:1", map[string]string{"X-Remote-User": "bob"}); w.Code != http.StatusForbidden {
			t.Errorf("bob GET /admin status=%d, want 403", w.Code)
		}
		w = doReq(inst, http.MethodGet, "/admin", "127.0.0.1:1", map[string]string{"X-Remote-User": "alice"})
		if w.Code < 300 || w.Code >= 400 || w.Header().Get("Location") != "/admin/" {
			t.Errorf("alice GET /admin status=%d loc=%q, want 3xx to /admin/", w.Code, w.Header().Get("Location"))
		}
	})

	t.Run("multiple DotAuthzConfig instances isolate context identity and Require 401", func(t *testing.T) {
		inst := buildInst(t, map[string]string{
			"index.html": `{{- meta "authz" "public" -}}a={{.AuthA.User}} b={{.AuthB.User}}`,
			"req.html":   `{{- meta "authz" "public" -}}{{.AuthA.Require "POST" "/locked"}}`,
			".r.html":    `{{define "POST /locked"}}{{- meta "authz" "authenticated" -}}ok{{end}}`,
		},
			dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
				Name:           "AuthA",
				UserHeader:     "X-User-A",
				TrustedProxies: []string{"127.0.0.1"},
			}),
			dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
				Name:           "AuthB",
				UserHeader:     "X-User-B",
				TrustedProxies: []string{"127.0.0.1"},
			}),
		)

		w := doReq(inst, http.MethodGet, "/", "127.0.0.1:1", map[string]string{
			"X-User-A": "alice",
			"X-User-B": "bob",
		})
		if w.Code != http.StatusOK || w.Body.String() != "a=alice b=bob" {
			t.Fatalf("multi-authz status=%d body=%q, want 'a=alice b=bob'", w.Code, w.Body.String())
		}

		if w := doReq(inst, http.MethodGet, "/req", "127.0.0.1:1", nil); w.Code != http.StatusUnauthorized {
			t.Errorf("anon Require status=%d, want 401", w.Code)
		}
	})

	t.Run("CheckFunc error fails closed with 500 and Reload closes owned DB", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "authz.sqlite")
		cfg, err := xtemplate.New().Options(
			xtemplate.WithTemplateFS(newMemFS(t, map[string]string{
				"index.html": `{{- meta "authz" "check" -}}ok`,
			})),
			dotauthz.WithAuthz(dotauthz.DotAuthzConfig{
				Name:           "Auth",
				TrustedProxies: []string{"127.0.0.1"},
				Driver:         "sqlite3",
				ConnStr:        "file:" + dbPath,
				Check: func(context.Context, dotauthz.CheckRequest) (bool, error) {
					return false, errors.New("backend boom")
				},
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		srv, err := cfg.Server()
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Stop()

		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "127.0.0.1:1"
		r.Header.Set("X-Remote-User", "alice")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusInternalServerError {
			t.Errorf("CheckFunc error status=%d, want 500", w.Code)
		}

		if err := srv.Reload(); err != nil {
			t.Fatalf("Reload: %v", err)
		}
	})
}
