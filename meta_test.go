package xtemplate_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/infogulch/xtemplate"
	"github.com/spf13/afero"
)

type spyMetaHandler struct {
	claim  []string
	err    error
	routes []xtemplate.RouteInfo
	calls  int
	events *[]string
	label  string
	mutate bool
}

func (s *spyMetaHandler) HandleMeta(routes []xtemplate.RouteInfo) ([]string, error) {
	s.calls++
	s.routes = routes
	if s.events != nil {
		*s.events = append(*s.events, "meta:"+s.label)
	}
	if s.mutate && len(routes) > 0 {
		routes[0].Pattern = "MUTATED"
		if len(routes[0].Meta) > 0 && len(routes[0].Meta[0].Args) > 0 {
			routes[0].Meta[0].Args[0] = "MUTATED"
		}
	}
	return s.claim, s.err
}

type spyMetaAndInit struct {
	spyMetaHandler
}

func (s *spyMetaAndInit) Init(context.Context) error {
	if s.events != nil {
		*s.events = append(*s.events, "init:"+s.label)
	}
	return nil
}

func memFS(t *testing.T, files map[string]string) afero.Fs {
	t.Helper()
	fs := afero.NewMemMapFs()
	for name, body := range files {
		if err := afero.WriteFile(fs, name, []byte(body), 0644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return fs
}

func TestMetaExtractionAndDispatch(t *testing.T) {
	fs := memFS(t, map[string]string{
		".authz.html": `{{- meta "authz" "role admin member" "public GET /style.css" -}}` + "\n" +
			`{{- meta "authz" "public GET /custom" -}}`,
		".layout.html": `{{define "layout"}}<main>{{.}}</main>{{end}}`,
		"index.html": `{{- meta "authz" "public" -}}` + "\n" +
			`{{define "POST /notes"}}{{- meta "authz" "allow member" -}}{{- meta "authz" "query SELECT 1 WHERE a < ? AND b > ?" -}}created{{end}}` + "\n" +
			`{{define "SSE /events"}}{{- meta "authz" "authenticated" -}}event: hi` + "\n\n" + `{{end}}` + "\n" +
			`<h1>Home</h1>`,
		"style.css": `body { color: black; }`,
	})

	spy := &spyMetaHandler{claim: []string{"authz"}}
	cfg, err := (&xtemplate.Config{}).Options(
		xtemplate.WithTemplateFS(fs),
		xtemplate.WithMinify(true), // verify minify preserves {{meta ...}} SQL untouched
		xtemplate.WithHandler("GET /custom", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("ok"))
		})),
		xtemplate.WithProvider(func() xtemplate.Provider { return spy }),
	)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	inst, err := cfg.Instance()
	if err != nil {
		t.Fatalf("Instance: %v", err)
	}
	defer func() { _ = inst.Close() }()

	if spy.calls != 1 {
		t.Fatalf("expected 1 HandleMeta call, got %d", spy.calls)
	}

	byKey := make(map[string]xtemplate.RouteInfo, len(spy.routes))
	for _, ri := range spy.routes {
		if ri.Path == "/.layout.html" {
			t.Fatalf("hidden file without meta should not appear in RouteInfo: %+v", ri)
		}
		key := ri.Pattern
		if key == "" {
			key = "HIDDEN:" + ri.Path
		}
		byKey[key] = ri
	}

	// Hidden file with multiple meta declarations
	hidden, ok := byKey["HIDDEN:/.authz.html"]
	if !ok {
		t.Fatalf("missing hidden /.authz.html RouteInfo; got %+v", spy.routes)
	}
	if len(hidden.Meta) != 2 ||
		!slices.Equal(hidden.Meta[0].Args, []string{"role admin member", "public GET /style.css"}) ||
		!slices.Equal(hidden.Meta[1].Args, []string{"public GET /custom"}) {
		t.Fatalf("unexpected hidden meta: %+v", hidden.Meta)
	}

	// Routed index.html
	idx, ok := byKey["GET /{$}"]
	if !ok || idx.Path != "/index.html" || len(idx.Meta) != 1 || !slices.Equal(idx.Meta[0].Args, []string{"public"}) {
		t.Fatalf("unexpected GET /{$} RouteInfo: %+v", idx)
	}

	// Routed POST define with multiple meta calls and SQL < / > preserved under minify
	post, ok := byKey["POST /notes"]
	if !ok || post.Path != "/index.html" || len(post.Meta) != 2 {
		t.Fatalf("unexpected POST /notes RouteInfo: %+v", post)
	}
	if !slices.Equal(post.Meta[1].Args, []string{"query SELECT 1 WHERE a < ? AND b > ?"}) {
		t.Fatalf("minify mangled meta SQL: %+v", post.Meta[1].Args)
	}

	// Routed SSE define registered as GET
	sse, ok := byKey["GET /events"]
	if !ok || len(sse.Meta) != 1 || !slices.Equal(sse.Meta[0].Args, []string{"authenticated"}) {
		t.Fatalf("unexpected GET /events RouteInfo: %+v", sse)
	}

	// Static file and custom handler present
	if st, ok := byKey["GET /style.css"]; !ok || st.Path != "/style.css" {
		t.Fatalf("missing static route: %+v", st)
	}
	if ch, ok := byKey["GET /custom"]; !ok || ch.Path != "" {
		t.Fatalf("missing custom handler route: %+v", ch)
	}

	// meta is a no-op at render time
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	inst.ServeHTTP(rec, req)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "<h1>Home</h1>" {
		t.Fatalf("unexpected render output: %d %q", rec.Code, rec.Body.String())
	}
}

func TestMetaLifecycleOrderAndCheck(t *testing.T) {
	fs := memFS(t, map[string]string{
		"index.html": `{{meta "authz" "public"}}ok`,
	})

	var events []string
	p := &spyMetaAndInit{spyMetaHandler: spyMetaHandler{
		claim:  []string{"authz"},
		events: &events,
		label:  "p1",
	}}
	cfg, err := (&xtemplate.Config{}).Options(
		xtemplate.WithTemplateFS(fs),
		xtemplate.WithProvider(func() xtemplate.Provider { return p }),
	)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}

	// Check runs HandleMeta but skips Init.
	if err := cfg.Check(); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !slices.Equal(events, []string{"meta:p1"}) {
		t.Fatalf("Check events = %v, want [meta:p1]", events)
	}

	// Instance runs HandleMeta before Init.
	events = nil
	inst, err := cfg.Instance()
	if err != nil {
		t.Fatalf("Instance: %v", err)
	}
	defer func() { _ = inst.Close() }()
	if !slices.Equal(events, []string{"meta:p1", "init:p1"}) {
		t.Fatalf("Instance events = %v, want [meta:p1 init:p1]", events)
	}
}

func TestMetaCalledWithZeroMetaEntries(t *testing.T) {
	fs := memFS(t, map[string]string{
		"index.html": `<h1>No meta</h1>`,
	})
	spy := &spyMetaHandler{claim: []string{"authz"}}
	cfg, err := (&xtemplate.Config{}).Options(
		xtemplate.WithTemplateFS(fs),
		xtemplate.WithProvider(func() xtemplate.Provider { return spy }),
	)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	if err := cfg.Check(); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if spy.calls != 1 || len(spy.routes) != 1 || spy.routes[0].Pattern != "GET /{$}" {
		t.Fatalf("expected HandleMeta to run even with 0 meta calls; calls=%d routes=%+v", spy.calls, spy.routes)
	}
}

func TestMetaMultipleConsumersAndCloneIsolation(t *testing.T) {
	fs := memFS(t, map[string]string{
		"index.html": `{{meta "authz" "public"}}ok`,
	})
	p1 := &spyMetaHandler{claim: []string{"authz"}, mutate: true}
	p2 := &spyMetaHandler{claim: []string{"authz"}}
	cfg, err := (&xtemplate.Config{}).Options(
		xtemplate.WithTemplateFS(fs),
		xtemplate.WithProvider(func() xtemplate.Provider { return p1 }),
		xtemplate.WithProvider(func() xtemplate.Provider { return p2 }),
	)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	if err := cfg.Check(); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(p2.routes) != 1 || p2.routes[0].Pattern != "GET /{$}" || p2.routes[0].Meta[0].Args[0] != "public" {
		t.Fatalf("p1 mutation leaked into p2: %+v", p2.routes)
	}
}

func TestMetaFailClosedUnclaimed(t *testing.T) {
	cases := []struct {
		name      string
		files     map[string]string
		providers []xtemplate.Provider
		wantErr   string
	}{
		{
			name:    "no MetaHandler configured",
			files:   map[string]string{"index.html": `{{meta "authz" "public"}}hi`},
			wantErr: `unhandled meta "authz"`,
		},
		{
			name:  "typo in meta name",
			files: map[string]string{"index.html": `{{meta "atuh" "public"}}hi`},
			providers: []xtemplate.Provider{
				&spyMetaHandler{claim: []string{"authz"}},
			},
			wantErr: `unhandled meta "atuh"`,
		},
		{
			name:    "unclaimed in hidden file",
			files:   map[string]string{".authz.html": `{{meta "authz" "role admin member"}}`, "index.html": `hi`},
			wantErr: `unhandled meta "authz" in /.authz.html`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := []xtemplate.Option{xtemplate.WithTemplateFS(memFS(t, tc.files))}
			for _, p := range tc.providers {
				p := p
				opts = append(opts, xtemplate.WithProvider(func() xtemplate.Provider { return p }))
			}
			cfg, err := (&xtemplate.Config{}).Options(opts...)
			if err != nil {
				t.Fatalf("NewConfig: %v", err)
			}
			err = cfg.Check()
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Check err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestMetaPlacementAndSyntaxErrors(t *testing.T) {
	cases := []struct {
		name    string
		tmpl    string
		wantErr string
	}{
		{
			name:    "missing name",
			tmpl:    `{{meta}}`,
			wantErr: "meta requires a string literal name",
		},
		{
			name:    "empty name",
			tmpl:    `{{meta ""}}`,
			wantErr: "meta name must not be empty",
		},
		{
			name:    "non-literal name",
			tmpl:    `{{meta .Vars "public"}}`,
			wantErr: "meta name must be a string literal",
		},
		{
			name:    "non-literal arg",
			tmpl:    `{{meta "authz" .Vars}}`,
			wantErr: "meta arguments must be string literals",
		},
		{
			name:    "numeric arg",
			tmpl:    `{{meta "authz" 42}}`,
			wantErr: "meta arguments must be string literals",
		},
		{
			name:    "variable assignment",
			tmpl:    `{{$x := meta "authz" "public"}}`,
			wantErr: "meta cannot be assigned to a variable",
		},
		{
			name:    "pipeline",
			tmpl:    `{{meta "authz" "public" | len}}`,
			wantErr: "meta cannot be used in a pipeline",
		},
		{
			name:    "nested in if",
			tmpl:    `{{if true}}{{meta "authz" "public"}}{{end}}`,
			wantErr: "meta must be a top-level action",
		},
		{
			name:    "nested in range",
			tmpl:    `{{range .Vars}}{{meta "authz" "public"}}{{end}}`,
			wantErr: "meta must be a top-level action",
		},
		{
			name:    "nested in sub-pipe",
			tmpl:    `{{printf "%s" (meta "authz" "public")}}`,
			wantErr: "meta must be a top-level action",
		},
		{
			name:    "inside partial define",
			tmpl:    `{{define "card"}}{{meta "authz" "public"}}{{end}}hi`,
			wantErr: "meta is only allowed at the top level of route templates and hidden files",
		},
		{
			name:    "inside INIT define",
			tmpl:    `{{define "INIT seed"}}{{meta "authz" "public"}}{{end}}hi`,
			wantErr: "meta is only allowed at the top level of route templates and hidden files",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := (&xtemplate.Config{}).Options(
				xtemplate.WithTemplateFS(memFS(t, map[string]string{"index.html": tc.tmpl})),
				xtemplate.WithProvider(func() xtemplate.Provider { return &spyMetaHandler{claim: []string{"authz"}} }),
			)
			if err != nil {
				t.Fatalf("NewConfig: %v", err)
			}
			err = cfg.Check()
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Check err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}
