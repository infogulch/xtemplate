package dotnats_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/spf13/afero"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/plugins/dotnats"
)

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
	t.Cleanup(func() { _ = inst.Close() })
	return inst
}

func doRequest(inst *xtemplate.Instance, method, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, target, nil)
	inst.ServeHTTP(w, r)
	return w
}

// startTestNats starts a test-only NATS server listening on an ephemeral
// localhost port and returns its client URL and a connected *nats.Conn.
func startTestNats(t *testing.T) (string, *nats.Conn) {
	t.Helper()
	srv, err := server.NewServer(&server.Options{
		Host: "127.0.0.1",
		Port: -1,
	})
	if err != nil {
		t.Fatalf("failed to create test nats server: %v", err)
	}
	srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		srv.Shutdown()
		t.Fatal("test nats server did not become ready")
	}
	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		srv.Shutdown()
		t.Fatalf("failed to connect to test nats server: %v", err)
	}
	t.Cleanup(func() {
		nc.Close()
		srv.Shutdown()
	})
	return srv.ClientURL(), nc
}

func TestDotNats_RequestAndPublish(t *testing.T) {
	_, nc := startTestNats(t)
	if _, err := nc.Subscribe("echo", func(m *nats.Msg) {
		_ = m.Respond([]byte("pong"))
	}); err != nil {
		t.Fatalf("failed to subscribe responder: %v", err)
	}
	got := make(chan string, 1)
	if _, err := nc.Subscribe("events", func(m *nats.Msg) {
		got <- string(m.Data)
	}); err != nil {
		t.Fatalf("failed to subscribe: %v", err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}

	inst := buildInstance(t,
		map[string]string{
			"req.html": `{{$m := .Nats.Request "echo" "ping"}}{{printf "%s" $m.Data}}`,
			"pub.html": `{{$_ := .Nats.Publish "events" "hello"}}ok`,
		},
		dotnats.WithNATS(dotnats.DotNATSConfig{Name: "Nats", Conn: nc}),
	)

	w := doRequest(inst, http.MethodGet, "/req")
	if w.Code != http.StatusOK || w.Body.String() != "pong" {
		t.Fatalf("GET /req: status=%d body=%q", w.Code, w.Body.String())
	}

	w = doRequest(inst, http.MethodGet, "/pub")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pub: status=%d", w.Code)
	}

	select {
	case msg := <-got:
		if msg != "hello" {
			t.Errorf("received %q, want %q", msg, "hello")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for published message")
	}
}

func TestDotNats_SubscribeSSE(t *testing.T) {
	url, nc := startTestNats(t)

	inst := buildInstance(t,
		map[string]string{
			"index.html": `{{define "SSE /stream"}}{{$.Flush.SendSSE "" "ready"}}{{range .Nats.Subscribe "chat"}}{{$.Flush.SendSSE "" (printf "%s" .Data)}}{{end}}{{end}}ok`,
		},
		dotnats.WithNATS(dotnats.DotNATSConfig{Name: "Nats", ConnOptions: &nats.Options{Url: url}}),
	)

	srv := httptest.NewServer(inst)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("GET /stream: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	sc := bufio.NewScanner(resp.Body)
	waitLine := func(want string) {
		t.Helper()
		for sc.Scan() {
			if sc.Text() == want {
				return
			}
		}
		t.Fatalf("stream ended before %q (err=%v)", want, sc.Err())
	}

	waitLine("data: ready")
	// Give the NATS subscription a moment to reach the server before publishing.
	time.Sleep(50 * time.Millisecond)
	if err := nc.Publish("chat", []byte("hi-nats")); err != nil {
		t.Fatal(err)
	}
	waitLine("data: hi-nats")
}

func TestDotNats_JSONConfig(t *testing.T) {
	url, _ := startTestNats(t)

	var ncCfg dotnats.DotNATSConfig
	if err := json.Unmarshal([]byte(`{"name":"Nats","conn_options":{"Url":"`+url+`"}}`), &ncCfg); err != nil {
		t.Fatalf("DotNATSConfig Unmarshal: %v", err)
	}
	if ncCfg.ConnOptions == nil || !ncCfg.ConnOptions.AllowReconnect || ncCfg.ConnOptions.DrainTimeout == 0 {
		t.Fatalf("ConnOptions defaults not seeded: %+v", ncCfg.ConnOptions)
	}

	cfg := xtemplate.New()
	raw := `{"plugins":[{"type":"nats","name":"Nats","conn_options":{"Url":"` + url + `"}}]}`
	if err := json.Unmarshal([]byte(raw), cfg); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	fs := afero.NewMemMapFs()
	if err := afero.WriteFile(fs, "pub.html", []byte(`{{$_ := .Nats.Publish "t" "v"}}ok`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := afero.WriteFile(fs, "jsconn.html", []byte(`{{.Nats.JetStream.Conn}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Options(xtemplate.WithTemplateFS(fs)); err != nil {
		t.Fatal(err)
	}
	inst, err := cfg.Instance()
	if err != nil {
		t.Fatalf("Instance: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	if w := doRequest(inst, http.MethodGet, "/pub"); w.Code != http.StatusOK || w.Body.String() != "ok" {
		t.Fatalf("GET /pub: status=%d body=%q", w.Code, w.Body.String())
	}
	if w := doRequest(inst, http.MethodGet, "/jsconn"); w.Code != http.StatusInternalServerError {
		t.Fatalf("GET /jsconn: status=%d, want 500 (JetStream.Conn must not be exposed)", w.Code)
	}
}

// TestDotNats_ReloadIsolatesInstances ensures sticky WithNats factories open
// a fresh owned Conn per Reload so retiring the previous instance does not
// close resources used by the live instance.
func TestDotNats_ReloadIsolatesInstances(t *testing.T) {
	url, _ := startTestNats(t)

	fs := afero.NewMemMapFs()
	if err := afero.WriteFile(fs, "pub.html", []byte(`{{$_ := .Nats.Publish "events" "hi"}}ok`), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateFS(fs),
		dotnats.WithNATS(dotnats.DotNATSConfig{Name: "Nats", ConnOptions: &nats.Options{Url: url}}),
	)
	if err != nil {
		t.Fatalf("Options: %v", err)
	}
	srv, err := cfg.Server()
	if err != nil {
		t.Fatalf("Server: %v", err)
	}
	t.Cleanup(func() { srv.Stop() })

	publishOK := func(label string) {
		t.Helper()
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/pub", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: GET /pub status = %d, want 200 (body=%q)", label, w.Code, w.Body.String())
		}
	}

	publishOK("initial")
	if err := srv.Reload(); err != nil {
		t.Fatalf("Reload 1: %v", err)
	}
	publishOK("after reload 1")
	if err := srv.Reload(); err != nil {
		t.Fatalf("Reload 2: %v", err)
	}
	publishOK("after reload 2")
}

func TestDotNats_Errors(t *testing.T) {
	if _, err := xtemplate.New().Options(dotnats.WithNATS(dotnats.DotNATSConfig{Name: "Nats"})); err == nil {
		t.Fatal("expected error for missing Conn/ConnOptions")
	}
	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateFS(afero.NewMemMapFs()),
		xtemplate.WithPlugin(func() xtemplate.Plugin { return &dotnats.DotNATSConfig{Name: "Nats"} }),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Instance(); err == nil || !strings.Contains(err.Error(), "no nats client") {
		t.Fatalf("expected missing config error, got %v", err)
	}
}

func TestDotNats_ReloadDrainsSSEPromptly(t *testing.T) {
	url, _ := startTestNats(t)

	fs := afero.NewMemMapFs()
	if err := afero.WriteFile(fs, "index.html", []byte(
		`{{define "SSE /stream"}}{{$.Flush.SendSSE "" "ready"}}{{range .Nats.Subscribe "chat"}}{{$.Flush.SendSSE "" (printf "%s" .Data)}}{{end}}{{end}}ok`,
	), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateFS(fs),
		dotnats.WithNATS(dotnats.DotNATSConfig{Name: "Nats", ConnOptions: &nats.Options{Url: url}}),
	)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := cfg.Server()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Stop() })

	httpSrv := httptest.NewServer(srv)
	t.Cleanup(httpSrv.Close)

	req, err := http.NewRequest(http.MethodGet, httpSrv.URL+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := httpSrv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if sc.Text() == "data: ready" {
			break
		}
	}

	// Reload should unblock the active .Nats.Subscribe range promptly (<2s, well under 5s grace).
	start := time.Now()
	if err := srv.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Reload with active NATS SSE took %s, want < 2s (should drain promptly)", elapsed)
	}
}
