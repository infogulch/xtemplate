package caddy

import (
	"context"
	"encoding/json"
	"html/template"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caddyserver/caddy/v2"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

func TestModuleRegistered(t *testing.T) {
	mi, err := caddy.GetModule("http.handlers.xtemplate")
	if err != nil {
		t.Fatalf("module http.handlers.xtemplate not registered: %v", err)
	}
	if _, ok := mi.New().(*Module); !ok {
		t.Fatalf("module New() returned %T, want *Module", mi.New())
	}
}

// TestModuleUnmarshalJSON guards that the Config surface remains reachable
// through the embedded Config when configuring via Caddy JSON.
func TestModuleUnmarshalJSON(t *testing.T) {
	const cfg = `{
		"minify": true,
		"controller": {"type": "os", "path": "templates"},
		"funcs_modules": ["testfuncs"],
		"crossorigin": {
			"disabled": false,
			"trusted_origins": ["https://a.example"],
			"insecure_bypass_patterns": ["/hook"]
		},
		"providers": [
			{"type": "sql", "name": "DB", "driver": "sqlite3", "connstr": "file:./test.sqlite"},
			{"type": "fs", "name": "FS", "path": "data"},
			{"type": "flags", "name": "Flags", "values": {"a": "1"}}
		]
	}`

	var m Module
	if err := json.Unmarshal([]byte(cfg), &m); err != nil {
		t.Fatalf("failed to unmarshal module config: %v", err)
	}

	if m.Minify == nil || !*m.Minify {
		t.Errorf("Minify = %v, want non-nil true", m.Minify)
	}
	if len(m.ControllerRaw) == 0 {
		t.Error("ControllerRaw empty, want controller object")
	}
	if got := m.FuncsModules; !equalStrings(got, []string{"testfuncs"}) {
		t.Errorf("FuncsModules = %v, want [testfuncs]", got)
	}
	if got := m.CrossOrigin.TrustedOrigins; !equalStrings(got, []string{"https://a.example"}) {
		t.Errorf("TrustedOrigins = %v, want [https://a.example]", got)
	}
	if got := m.CrossOrigin.InsecureBypassPatterns; !equalStrings(got, []string{"/hook"}) {
		t.Errorf("InsecureBypassPatterns = %v, want [/hook]", got)
	}
	if len(m.ProvidersRaw) != 3 {
		t.Errorf("ProvidersRaw len = %d, want 3", len(m.ProvidersRaw))
	}
}

// TestServer_ControllerRaw_ViaModuleConfig ensures Caddy-style ControllerRaw is honored
// when Config.Server runs (not only when app.LoadConfig materializes).
func TestServer_ControllerRaw_ViaModuleConfig(t *testing.T) {
	dir := t.TempDir()
	marker := "CADDY-CONTROLLER-RAW"
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]string{"type": "os", "path": dir})
	if err != nil {
		t.Fatal(err)
	}
	f := false
	m := &Module{}
	m.ControllerRaw = raw
	m.Minify = &f
	m.SetDefaults()

	srv, err := m.Server()
	if err != nil {
		t.Fatalf("Server: %v", err)
	}
	defer srv.Stop()

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%q", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), marker) {
		t.Errorf("body = %q, want %s", w.Body.String(), marker)
	}
}

// testFuncsModule is a minimal xtemplate.funcs module used to exercise the
// FuncsModules resolution path.
type testFuncsModule struct{}

func (testFuncsModule) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "xtemplate.funcs.testfuncs",
		New: func() caddy.Module { return testFuncsModule{} },
	}
}

func (testFuncsModule) Funcs() template.FuncMap {
	return template.FuncMap{"testfunc": func() string { return "hello" }}
}

func init() {
	caddy.RegisterModule(testFuncsModule{})
}

func TestResolveFuncsModules(t *testing.T) {
	fps, err := resolveFuncsModules([]string{"testfuncs"})
	if err != nil {
		t.Fatalf("resolveFuncsModules([testfuncs]) = %v, want nil", err)
	}
	if len(fps) != 1 {
		t.Fatalf("got %d providers, want 1", len(fps))
	}

	if _, err := resolveFuncsModules([]string{"does_not_exist"}); err == nil {
		t.Error("resolveFuncsModules([does_not_exist]) = nil error, want an error")
	}
}

func TestProvisionFuncsModules(t *testing.T) {
	fps, err := resolveFuncsModules([]string{"testfuncs"})
	if err != nil {
		t.Fatalf("resolveFuncsModules error: %v", err)
	}
	funcMaps, err := provisionFuncsModules(caddy.Context{}, fps)
	if err != nil {
		t.Fatalf("provisionFuncsModules error: %v", err)
	}
	if len(funcMaps) != 1 {
		t.Fatalf("got %d func maps, want 1", len(funcMaps))
	}
	if _, ok := funcMaps[0]["testfunc"]; !ok {
		t.Errorf("func map = %v, want it to contain 'testfunc'", funcMaps[0])
	}
}

var testCleanerCalls atomic.Int32

type testCleanerFuncsModule struct{}

func (testCleanerFuncsModule) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "xtemplate.funcs.testcleaner",
		New: func() caddy.Module { return &testCleanerFuncsModule{} },
	}
}
func (*testCleanerFuncsModule) Funcs() template.FuncMap {
	return template.FuncMap{"cleanhello": func() string { return "CLEAN-OK" }}
}
func (*testCleanerFuncsModule) Cleanup() error {
	testCleanerCalls.Add(1)
	return nil
}

func init() {
	caddy.RegisterModule(testCleanerFuncsModule{})
}

func TestModuleLifecycle_ProvisionServeCleanup(t *testing.T) {
	testCleanerCalls.Store(0)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("{{cleanhello}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]string{"type": "os", "path": dir})
	if err != nil {
		t.Fatal(err)
	}
	f := false
	m := &Module{FuncsModules: []string{"testcleaner"}}
	m.ControllerRaw = raw
	m.Minify = &f

	if err := m.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	ctx, cancel := caddy.NewContext(caddy.Context{Context: context.Background()})
	defer cancel()
	if err := m.Provision(ctx); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	w := httptest.NewRecorder()
	if err := m.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil), nil); err != nil {
		t.Fatalf("ServeHTTP: %v", err)
	}
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "CLEAN-OK" {
		t.Fatalf("GET / = %d %q, want 200 CLEAN-OK", w.Code, w.Body.String())
	}

	if err := m.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if got := testCleanerCalls.Load(); got != 1 {
		t.Errorf("FuncsProvider Cleanup calls = %d, want 1", got)
	}
}
