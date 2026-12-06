package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/infogulch/xtemplate"
	_ "github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/controllers/watchfs"
	_ "github.com/infogulch/xtemplate/plugins/dotflags"
	"github.com/spf13/afero"
)

func TestLoadConfig_GetsArgsFromOSArgs(t *testing.T) {
	savedArgs := os.Args
	defer func() { os.Args = savedArgs }()
	os.Args = []string{"xtemplate", "--listen", ":7777"}
	config, err := LoadConfig(nil)
	if err != nil {
		t.Fatalf("LoadConfig error: %v", err)
	}
	if config.Listen != ":7777" {
		t.Errorf("Listen = %q, want %q (from OS args)", config.Listen, ":7777")
	}
}

func TestArgsMinifyDefault(t *testing.T) {
	// Empty slice (not nil): nil would use os.Args and pick up go test flags.
	config, err := LoadConfig([]string{})
	if err != nil {
		t.Fatalf("LoadConfig error: %v", err)
	}
	if config.Minify == nil || *config.Minify {
		t.Errorf("Minify = %v, want non-nil false by default", config.Minify)
	}

	config, err = LoadConfig([]string{"--minify"})
	if err != nil {
		t.Fatalf("LoadConfig error: %v", err)
	}
	if config.Minify == nil || !*config.Minify {
		t.Errorf("Minify = %v, want non-nil true when --minify", config.Minify)
	}
}

func TestLoadConfig_NoControllers(t *testing.T) {
	config, err := LoadConfig([]string{"--listen", ":5555"})
	if err != nil {
		t.Fatalf("LoadConfig error: %v", err)
	}
	if config.Listen != ":5555" {
		t.Errorf("Listen = %q, want %q", config.Listen, ":5555")
	}
}

func TestLoadConfig_JSONApplied(t *testing.T) {
	config, err := LoadConfig([]string{"-c", `{"minify":true,"listen":":9999"}`})
	if err != nil {
		t.Fatalf("LoadConfig error: %v", err)
	}
	if config.Listen != ":9999" {
		t.Errorf("Listen = %q, want %q (from JSON arg)", config.Listen, ":9999")
	}
	if config.Minify == nil || !*config.Minify {
		t.Errorf("Minify = %v, want non-nil true (from JSON arg)", config.Minify)
	}
}

func TestLoadConfig_JSONOmittingListenKeepsDefault(t *testing.T) {
	// Config files often omit listen; Docker relies on SetDefaults / ldflags.
	config, err := LoadConfig([]string{"-c", `{"minify":false,"controller":{"type":"os","path":"templates"}}`})
	if err != nil {
		t.Fatalf("LoadConfig error: %v", err)
	}
	if config.Listen != defaultListenAddress {
		t.Errorf("Listen = %q, want default %q when JSON omits listen", config.Listen, defaultListenAddress)
	}
}

func TestLoadConfig_CLIOverridesJSON(t *testing.T) {
	argv := []string{"-c", `{"listen":":9999"}`, "--listen", ":7777"}
	config, err := LoadConfig(argv)
	if err != nil {
		t.Fatalf("LoadConfig error: %v", err)
	}
	if config.Listen != ":7777" {
		t.Errorf("Listen = %q, want %q (CLI must override JSON)", config.Listen, ":7777")
	}
}

func TestLoadConfig_FileController(t *testing.T) {
	tmpFileName, cleanup := mkTemp(t, "conf-*.json", `{"listen":":1234","controller":{"type":"os","path":"hello"}}`)
	defer cleanup()
	config, err := LoadConfig([]string{"-f", tmpFileName})
	if err != nil {
		t.Fatalf("LoadConfig error: %v", err)
	}
	if config.Listen != ":1234" {
		t.Errorf("Listen = %q, want %q (from config file)", config.Listen, ":1234")
	}
	if _, ok := config.Controller.(*xtemplate.OSController); !ok {
		t.Errorf("Controller = %T, want *OSController", config.Controller)
	}
	if config.ControllerRaw != nil {
		t.Error("ControllerRaw should be cleared after materialize")
	}
}

func TestLoadConfig_CLIControllerTypeWinsOverJSON(t *testing.T) {
	// CLI --controller-type overrides JSON controller.type (CLI > JSON).
	config, err := LoadConfig([]string{
		"-c", `{"controller":{"type":"os","path":"templates"}}`,
		"--controller-type", "watchfs",
	})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if _, ok := config.Controller.(*watchfs.Controller); !ok {
		t.Errorf("Controller = %T, want *watchfs.Controller (CLI wins)", config.Controller)
	}
	if config.ControllerRaw != nil {
		t.Error("ControllerRaw should be cleared after materialize")
	}
}

func mkTemp(t *testing.T, name, content string) (string, func()) {
	tmpFile, err := os.CreateTemp("", name)
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	tmpFileName := tmpFile.Name()
	n, err := tmpFile.Write([]byte(content))
	if err != nil || n != len(content) {
		t.Fatalf("failed to write temp file: %v", err)
	}
	return tmpFileName, func() {
		err := tmpFile.Close()
		if err != nil {
			t.Fatalf("failed to close temp file: %v", err)
		}
		err = os.Remove(tmpFileName)
		if err != nil {
			t.Errorf("failed to remove temp file: %v", err)
		}
	}
}

func TestLoadConfig_LoggerSetWithConfig(t *testing.T) {
	config, err := LoadConfig([]string{"-c", `{"listen":":9999"}`})
	if err != nil {
		t.Fatalf("Parse error: %v", err)
	}
	if config.Logger == nil {
		t.Fatal("LoadConfig returned config with nil Logger after decoding config")
	}
}

func TestLoadConfig_BadJSON(t *testing.T) {
	config, err := LoadConfig([]string{"-c", `{not valid json`})
	if err == nil {
		t.Error("expected an error for malformed JSON, got nil")
	}
	if config == nil || config.Logger == nil {
		t.Error("expected Logger to be set after loading config even with bad JSON, got nil")
	}
}

func TestLoadConfig_DefaultFollowsDefaultControllerType(t *testing.T) {
	prev := xtemplate.DefaultControllerType
	xtemplate.DefaultControllerType = "watchfs"
	t.Cleanup(func() { xtemplate.DefaultControllerType = prev })

	config, err := LoadConfig([]string{"--listen", ":0"})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if _, ok := config.Controller.(*watchfs.Controller); !ok {
		t.Errorf("Controller = %T, want *watchfs.Controller (DefaultControllerType)", config.Controller)
	}
}

func TestLoadConfig_CoreDefaultIsOS(t *testing.T) {
	prev := xtemplate.DefaultControllerType
	xtemplate.DefaultControllerType = "os"
	t.Cleanup(func() { xtemplate.DefaultControllerType = prev })

	config, err := LoadConfig([]string{"--listen", ":0"})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if _, ok := config.Controller.(*xtemplate.OSController); !ok {
		t.Errorf("Controller = %T, want *OSController", config.Controller)
	}
}

func TestLoadConfig_ExplicitUnregisteredControllerErrors(t *testing.T) {
	_, err := LoadConfig([]string{"--controller-type", "not_a_linked_controller"})
	if err == nil {
		t.Fatal("expected error for explicit unregistered --controller-type")
	}
}

func TestCheck_CLI(t *testing.T) {
	t.Run("valid positional dir", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(`<p>{{.Req.URL.Path}}</p>`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := Check([]string{dir}); err != nil {
			t.Fatalf("Check(%s) = %v, want nil", dir, err)
		}
	})

	t.Run("invalid template reports file and line", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("line1\n{{.Req.BogusMethod}}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := Check([]string{"--template-dir", dir})
		if err == nil {
			t.Fatal("Check = nil, want validation error")
		}
		if !strings.Contains(err.Error(), "/index.html:2") || !strings.Contains(err.Error(), "BogusMethod") {
			t.Errorf("error = %q, want /index.html:2 and BogusMethod", err.Error())
		}
	})

	t.Run("validates config file with os controller", func(t *testing.T) {
		dir := t.TempDir()
		tplDir := filepath.Join(dir, "tpl")
		if err := os.MkdirAll(tplDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tplDir, "index.html"), []byte(`{{template "missing" .}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(dir, "config.json")
		if err := os.WriteFile(cfgPath, []byte(`{"controller":{"type":"os","path":`+strconv.Quote(tplDir)+`}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		err := Check([]string{"-f", cfgPath})
		if err == nil || !strings.Contains(err.Error(), `undefined template "missing"`) {
			t.Fatalf("Check(-f) = %v, want undefined template error", err)
		}
	})

	t.Run("deprecated Sprout alias warns without failing check", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("line1\n{{dict \"a\" 1 | toJson}}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var warnBuf bytes.Buffer
		if err := check([]string{dir}, &warnBuf); err != nil {
			t.Fatalf("check(%s) = %v, want nil on warning-only template", dir, err)
		}
		got := warnBuf.String()
		if !strings.Contains(got, "warning: /index.html:2:") || !strings.Contains(got, `"toJson"`) {
			t.Errorf("warning output = %q, want warning at /index.html:2 for toJson", got)
		}
	})
}

func TestLoadConfig_LogLevelZeroPreserved(t *testing.T) {
	cfg, err := LoadConfig([]string{"-c", `{"log_level": 0}`})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.LogLevel == nil || *cfg.LogLevel != 0 {
		t.Fatalf("LogLevel = %v, want 0", cfg.LogLevel)
	}

	defCfg, err := LoadConfig([]string{})
	if err != nil {
		t.Fatalf("LoadConfig default: %v", err)
	}
	if defCfg.LogLevel == nil || *defCfg.LogLevel != -2 {
		t.Fatalf("default LogLevel = %v, want -2", defCfg.LogLevel)
	}
}

func TestLoadConfig_WithTemplateFSOverrideNotClobbered(t *testing.T) {
	// Run in an empty temp dir with no ./templates directory on disk.
	t.Chdir(t.TempDir())

	cfg, err := LoadConfig([]string{})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	mem := afero.NewMemMapFs()
	if err := afero.WriteFile(mem, "index.html", []byte("EMBEDDED-OK"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Options(xtemplate.WithTemplateFS(mem)); err != nil {
		t.Fatalf("Options: %v", err)
	}
	srv, err := cfg.Server()
	if err != nil {
		t.Fatalf("Server: %v", err)
	}
	defer srv.Stop()

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "EMBEDDED-OK") {
		t.Fatalf("GET / = %d %q, want 200 EMBEDDED-OK", w.Code, w.Body.String())
	}
}

func TestLSP_AutoDiscoverWorkspaceConfig(t *testing.T) {
	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	if err := os.MkdirAll(tplDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tplDir, "index.html"), []byte(`<h1>{{.Flags.Value "env"}}</h1>`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgJSON := `{"controller":{"type":"os","path":"templates"},"plugins":[{"type":"flags","name":"Flags","values":{"env":"dev"}}]}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfgJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- LSP([]string{}, c2sR, s2cW)
		_ = s2cW.Close()
	}()

	send := func(msg any) {
		body, _ := json.Marshal(msg)
		var buf bytes.Buffer
		fmt.Fprintf(&buf, "Content-Length: %d\r\n\r\n", len(body))
		buf.Write(body)
		if _, err := c2sW.Write(buf.Bytes()); err != nil {
			t.Fatal(err)
		}
	}

	br := bufio.NewReader(s2cR)
	readResp := func(wantID string) json.RawMessage {
		for {
			length := -1
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					t.Fatal(err)
				}
				line = strings.TrimRight(line, "\r\n")
				if line == "" {
					break
				}
				if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Content-Length") {
					length, _ = strconv.Atoi(strings.TrimSpace(v))
				}
			}
			body := make([]byte, length)
			if _, err := io.ReadFull(br, body); err != nil {
				t.Fatal(err)
			}
			var env struct {
				ID     json.RawMessage `json:"id"`
				Result json.RawMessage `json:"result"`
			}
			_ = json.Unmarshal(body, &env)
			if string(env.ID) == wantID {
				return env.Result
			}
		}
	}

	send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"rootPath": dir}})
	_ = readResp("1")
	send(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}})

	indexPath := filepath.ToSlash(filepath.Join(tplDir, "index.html"))
	if !strings.HasPrefix(indexPath, "/") {
		indexPath = "/" + indexPath
	}
	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "textDocument/hover",
		"params": map[string]any{
			"textDocument": map[string]any{"uri": "file://" + indexPath},
			"position":     map[string]any{"line": 0, "character": 15},
		},
	})
	res := readResp("2")
	if !strings.Contains(string(res), "Value(key string) string") {
		t.Fatalf("expected Flags.Value hover from auto-discovered config.json, got %s", string(res))
	}

	send(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "shutdown"})
	_ = readResp("3")
	send(map[string]any{"jsonrpc": "2.0", "method": "exit"})
	_ = c2sW.Close()
	if err := <-done; err != nil {
		t.Fatalf("LSP() error = %v", err)
	}
}

func TestLoadConfig_ShortInlineFlagsAndServe(t *testing.T) {
	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	if err := os.MkdirAll(tplDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tplDir, "index.html"), []byte("SERVE-OK"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "cfg.json")
	if err := os.WriteFile(cfgPath, []byte(`{"template_extension":".gohtml"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig([]string{"-f=" + cfgPath, `-c={"listen":"127.0.0.1:0"}`, "-t", tplDir, "--controller-type=os"})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.TemplateExtension != ".gohtml" || cfg.Listen != "127.0.0.1:0" {
		t.Fatalf("TemplateExtension=%q Listen=%q", cfg.TemplateExtension, cfg.Listen)
	}

	// Verify "--" stops flagValues scanning.
	vals, err := flagValues([]string{"-c=first", "--", "-c=ignored"}, "-c", "--config")
	if err != nil || len(vals) != 1 || vals[0] != "first" {
		t.Fatalf("flagValues with '--' = %v, %v; want [first], nil", vals, err)
	}

	// Exercise app.Serve with context cancel.
	cfg2, err := LoadConfig([]string{"-l", "127.0.0.1:0", "-t", tplDir, "--controller-type", "os"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- Serve(cfg2, xtemplate.WithContext(ctx))
	}()
	time.Sleep(40 * time.Millisecond)
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Serve returned %v, want nil", err)
	}
}

type blockingReader struct{}

func (blockingReader) Read([]byte) (int, error) {
	panic("LSP preflight flags should not read from stdin")
}

func TestLSP_PreflightFlagsAndWorkspaceConfigResolution(t *testing.T) {
	var out bytes.Buffer
	if err := LSP([]string{"--help"}, blockingReader{}, &out); err != nil {
		t.Fatalf("LSP(--help): %v", err)
	}
	if !strings.Contains(out.String(), "Usage:") {
		t.Fatalf("expected help output, got %q", out.String())
	}

	out.Reset()
	if err := LSP([]string{"--version"}, blockingReader{}, &out); err != nil {
		t.Fatalf("LSP(--version): %v", err)
	}
	if strings.TrimSpace(out.String()) == "" {
		t.Fatal("expected non-empty version output")
	}

	if err := LSP([]string{"--no-such-flag"}, blockingReader{}, &out); err == nil {
		t.Fatal("expected error for unknown flag in LSP")
	}

	// Relative -f resolved against workspaceRoot (with debug log_level: -8 not polluting stdout).
	ws := t.TempDir()
	sub := filepath.Join(ws, "sub")
	if err := os.MkdirAll(filepath.Join(sub, "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "config.json"), []byte(`{"log_level":-8,"template_extension":".tmpl"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, tplDir, err := loadLSPConfig(ws, "", []string{"-f", "sub/config.json"}, nil)
	if err != nil {
		t.Fatalf("loadLSPConfig relative -f: %v", err)
	}
	if cfg.TemplateExtension != ".tmpl" || tplDir != filepath.Join(sub, "templates") {
		t.Fatalf("cfg.TemplateExtension=%q tplDir=%q", cfg.TemplateExtension, tplDir)
	}

	// Bare workspaceRoot without templates/ subdir falls back to workspaceRoot.
	bareWS := t.TempDir()
	if err := os.WriteFile(filepath.Join(bareWS, "index.html"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, bareTplDir, err := loadLSPConfig(bareWS, "", nil, nil)
	if err != nil {
		t.Fatalf("loadLSPConfig bare workspace: %v", err)
	}
	if bareTplDir != bareWS {
		t.Fatalf("bareTplDir = %q, want %q", bareTplDir, bareWS)
	}
}

func TestLoadConfig_RejectsUnknownAndTrailingJSON(t *testing.T) {
	if _, err := LoadConfig([]string{"-c", `{"minfy":true}`}); err == nil {
		t.Fatal("expected error for unknown top-level JSON field, got nil")
	}
	if _, err := LoadConfig([]string{"-c", `{"minify":true} {"listen":":9999"}`}); err == nil {
		t.Fatal("expected error for trailing JSON content, got nil")
	}
}

func TestCLIHelp_CleanDefaultsAndSubcommands(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     string
		args     []string
		want     []string
		notWant  []string
	}{
		{
			name:    "root help formats minify default cleanly",
			mode:    "",
			args:    []string{"--help"},
			want:    []string{"[default: false]", "[default: -2]", "-4=debug", "Subcommands:"},
			notWant: []string{"[default: 0x", "DefaultControllerType"},
		},
		{
			name:    "root help with merged JSON minify does not leak pointer",
			mode:    "",
			args:    []string{"-c", `{"minify":true,"log_level":4}`, "--help"},
			want:    []string{"[default: false]", "[default: -2]"},
			notWant: []string{"[default: 0x"},
		},
		{
			name:    "check subcommand help",
			mode:    "check",
			args:    []string{"--help"},
			want:    []string{"check", "Validate templates, routes, and plugin references offline"},
			notWant: []string{"[default: 0x", "Listen on port 80"},
		},
		{
			name:    "lsp subcommand help",
			mode:    "lsp",
			args:    []string{"--help"},
			want:    []string{"lsp", "Language Server Protocol server over stdio"},
			notWant: []string{"[default: 0x", "Listen on port 80"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			_, err := loadConfig(tc.args, "", tc.mode, io.Discard, &out, false)
			if !errors.Is(err, errHelpOrVersion) {
				t.Fatalf("loadConfig(%v) err = %v, want errHelpOrVersion", tc.args, err)
			}
			got := out.String()
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("help missing %q:\n%s", w, got)
				}
			}
			for _, nw := range tc.notWant {
				if strings.Contains(got, nw) {
					t.Errorf("help unexpectedly contains %q:\n%s", nw, got)
				}
			}
		})
	}
}
