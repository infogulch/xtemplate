package xtemplate

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRelativeTemplateInvocations(t *testing.T) {
	t.Run("template directive ./ and ../", func(t *testing.T) {
		inst := buildInstance(t, map[string]string{
			"shared/.head.html": `HEAD:{{.Req.URL.Path}}`,
			"posts/.card.html":  `CARD`,
			"posts/show.html": `{{template "../shared/.head.html" .}}|{{template "./.card.html" .}}|{{template "global" .}}
{{define "global"}}GLOBAL{{end}}`,
			"posts/routes.html": `{{define "GET /posts/action"}}{{template "./.card.html" .}}+{{template "../shared/.head.html" .}}{{end}}`,
		})

		w := doRequest(inst, http.MethodGet, "/posts/show")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /posts/show status=%d body=%q", w.Code, w.Body.String())
		}
		if got := strings.TrimSpace(w.Body.String()); got != "HEAD:/posts/show|CARD|GLOBAL" {
			t.Errorf("body = %q, want HEAD:/posts/show|CARD|GLOBAL", got)
		}

		w = doRequest(inst, http.MethodGet, "/posts/action")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /posts/action status=%d body=%q", w.Code, w.Body.String())
		}
		if got := strings.TrimSpace(w.Body.String()); got != "CARD+HEAD:/posts/action" {
			t.Errorf("body = %q, want CARD+HEAD:/posts/action", got)
		}
	})

	t.Run("DotX.Template direct, piped, dynamic, RespondWith, and try", func(t *testing.T) {
		inst := buildInstance(t, map[string]string{
			"shared/.404.html": `NOTFOUND`,
			"posts/.item.html": `ITEM:{{.}}`,
			"posts/test.html": strings.Join([]string{
				`DIRECT={{.X.Template "./.item.html" "a"}}`,
				`ROOT={{$.X.Template "../shared/.404.html" .}}`,
				`PIPE={{"b" | .X.Template "./.item.html"}}`,
				`{{- $dyn := "./.item.html" -}}`,
				`DYN={{.X.Template $dyn "c"}}`,
				`DYNPIPE={{"d" | .X.Template $dyn}}`,
				`{{- $r := try .X "Template" "./.item.html" "e" -}}`,
				`TRY={{$r.OK}}:{{$r.Value}}`,
				`{{- $rn := try .X "Template" "../shared/.404.html" nil -}}`,
				`TRYNIL={{$rn.OK}}:{{$rn.Value}}`,
			}, "\n"),
			"posts/missing.html": `{{.Resp.RespondWith 404 (.X.Template "../shared/.404.html" .)}}`,
		})

		w := doRequest(inst, http.MethodGet, "/posts/test")
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
		}
		body := w.Body.String()
		for _, want := range []string{
			"DIRECT=ITEM:a",
			"ROOT=NOTFOUND",
			"PIPE=ITEM:b",
			"DYN=ITEM:c",
			"DYNPIPE=ITEM:d",
			"TRY=true:ITEM:e",
			"TRYNIL=true:NOTFOUND",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body missing %q:\n%s", want, body)
			}
		}

		w = doRequest(inst, http.MethodGet, "/posts/missing")
		if w.Code != http.StatusNotFound || w.Body.String() != "NOTFOUND" {
			t.Errorf("RespondWith: status=%d body=%q, want 404 NOTFOUND", w.Code, w.Body.String())
		}
	})

	t.Run("escapes template root rejected at build time", func(t *testing.T) {
		for name, tmpl := range map[string]string{
			"template directive": `{{template "../../secret.html" .}}`,
			"DotX.Template":      `{{.X.Template "../../secret.html" .}}`,
		} {
			t.Run(name, func(t *testing.T) {
				cfg, err := New().Options(WithTemplateFS(newMemFS(t, map[string]string{
					"posts/page.html": tmpl,
				})))
				if err != nil {
					t.Fatal(err)
				}
				_, err = cfg.Instance()
				if err == nil || !strings.Contains(err.Error(), "escapes template root") {
					t.Fatalf("err = %v, want escapes template root", err)
				}
			})
		}
	})

	t.Run("dynamic DotX.Template root escape errors at runtime", func(t *testing.T) {
		inst := buildInstance(t, map[string]string{
			"posts/page.html": `{{- $p := "../../secret.html" -}}{{.X.Template $p .}}`,
		})
		w := doRequest(inst, http.MethodGet, "/posts/page")
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", w.Code)
		}
	})
}

type sampleItem struct {
	ID   int
	Name string
}

type sampleShop struct {
	Dynamic any
}

func (*sampleShop) Items() []sampleItem                    { return []sampleItem{{1, "Widget"}} }
func (*sampleShop) Rows() (iter.Seq[map[string]any], error) { return nil, nil }
func (*sampleShop) Row() (map[string]any, error)            { return map[string]any{"k": "v"}, nil }

type sampleShopProvider struct{}

func (sampleShopProvider) FieldName() string { return "Shop" }
func (sampleShopProvider) Prototype() any    { return &sampleShop{} }
func (sampleShopProvider) Value(http.ResponseWriter, *http.Request) (any, error) {
	return &sampleShop{}, nil
}

func TestValidateTemplates(t *testing.T) {
	t.Run("valid templates with dynamic maps, interfaces, and polymorphic defines", func(t *testing.T) {
		inst := buildInstance(t, map[string]string{
			"index.html": `
{{.Req.URL.Path}}
{{.Req.PathValue "id"}}
{{.Req.Header.Get "Accept"}}
{{.Req.ReadBody}}
{{.Vars.Set "k" "v"}}
{{.Vars.anyDynamicKey}}
{{.Shop.Dynamic.Anything.Nested}}
{{range .Shop.Items}}{{.Name}} {{$.Req.Method}}{{end}}
{{range .Shop.Rows}}{{.any_column}}{{end}}
{{with .Shop.Row}}{{.any_key}}{{end}}
{{with markdown "# hi"}}{{.Body}} {{.Meta.title}}{{end}}
{{template "card" (dict "title" "Hello")}}
{{define "card"}}<h1>{{.title}}</h1>{{end}}
{{define "SSE /events"}}{{range .Flush.Repeat 1}}{{$.Flush.SendSSE "ping" "ok"}}{{end}}{{end}}
{{define "INIT setup"}}{{.Shop.Items}}{{end}}
`,
		}, WithProvider(func() Provider { return sampleShopProvider{} }))
		if inst == nil {
			t.Fatal("expected valid instance")
		}
	})

	cases := []struct {
		name      string
		files     map[string]string
		wantParts []string
	}{
		{
			name: "typo on provider method with line number",
			files: map[string]string{
				"index.html": "line1\nline2\n{{.Shop.Itemz}}\n",
			},
			wantParts: []string{"/index.html:3", "Itemz"},
		},
		{
			name: "typo on nested builtin field",
			files: map[string]string{
				"index.html": "ok\n{{.Req.URL.NotAField}}",
			},
			wantParts: []string{"/index.html:2", "NotAField"},
		},
		{
			name: "Flush used in buffered route",
			files: map[string]string{
				"index.html": "{{.Flush.SendSSE \"a\" \"b\"}}",
			},
			wantParts: []string{"/index.html:1", "Flush"},
		},
		{
			name: "Resp used in SSE route",
			files: map[string]string{
				".sse.html": "\n{{define \"SSE /s\"}}{{.Resp.SetStatus 200}}{{end}}",
			},
			wantParts: []string{"/.sse.html:2", "Resp"},
		},
		{
			name: "typo on range struct element",
			files: map[string]string{
				"index.html": "{{range .Shop.Items}}\n{{.Nmae}}\n{{end}}",
			},
			wantParts: []string{"/index.html:2", "Nmae"},
		},
		{
			name: "typo on root $ inside range",
			files: map[string]string{
				"index.html": "{{range .Shop.Items}}\n{{$.Shop.Bogus}}\n{{end}}",
			},
			wantParts: []string{"/index.html:2", "Bogus"},
		},
		{
			name: "typo in try method name",
			files: map[string]string{
				"index.html": `{{try .Shop "BogusMethod"}}`,
			},
			wantParts: []string{"/index.html:1", "BogusMethod"},
		},
		{
			name: "undefined template target",
			files: map[string]string{
				"index.html": "a\nb\n{{template \"nope\" .}}",
			},
			wantParts: []string{"/index.html:3", `undefined template "nope"`},
		},
		{
			name: "undefined relative template target",
			files: map[string]string{
				"posts/page.html": "{{template \"./.missing.html\" .}}",
			},
			wantParts: []string{"/posts/page.html:1", `undefined template "/posts/.missing.html"`},
		},
		{
			name: "undefined literal DotX.Template target",
			files: map[string]string{
				"posts/page.html": "\n{{.X.Template \"./.nope.html\" .}}",
			},
			wantParts: []string{"/posts/page.html:2", `undefined template "/posts/.nope.html"`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := New().Options(
				WithTemplateFS(newMemFS(t, tc.files)),
				WithProvider(func() Provider { return sampleShopProvider{} }),
			)
			if err != nil {
				t.Fatalf("Options: %v", err)
			}
			_, err = cfg.Instance()
			if err == nil {
				t.Fatal("Instance succeeded, want validation error")
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("error = %q, want it to contain %q", err.Error(), part)
				}
			}
		})
	}
}

type failIfInitProvider struct {
	inited *atomic.Bool
}

func (p *failIfInitProvider) FieldName() string { return "DB" }
func (p *failIfInitProvider) Prototype() any    { return &sampleShop{} }
func (p *failIfInitProvider) Value(http.ResponseWriter, *http.Request) (any, error) {
	return &sampleShop{}, nil
}
func (p *failIfInitProvider) Init(context.Context) error {
	p.inited.Store(true)
	return errors.New("should not run Init in Check")
}

func TestConfigCheck_OfflineAndAccurateLineNumbers(t *testing.T) {
	var inited atomic.Bool

	t.Run("valid templates skip Init and INIT execution", func(t *testing.T) {
		cfg, err := New().Options(
			WithTemplateFS(newMemFS(t, map[string]string{
				"index.html": `{{.DB.Items}}`,
				".init.html": `{{define "INIT fail"}}{{failf "must not run in Check"}}{{end}}`,
			})),
			WithProvider(func() Provider { return &failIfInitProvider{inited: &inited} }),
			WithMinify(true),
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.Check(); err != nil {
			t.Fatalf("Check() = %v, want nil", err)
		}
		if inited.Load() {
			t.Fatal("Check() invoked Initializer.Init; must remain offline")
		}
	})

	t.Run("reports accurate line numbers even when WithMinify(true)", func(t *testing.T) {
		cfg, err := New().Options(
			WithTemplateFS(newMemFS(t, map[string]string{
				"index.html": "<div>\n  <p>ok</p>\n  <p>{{.DB.BadMethod}}</p>\n</div>\n",
			})),
			WithProvider(func() Provider { return &failIfInitProvider{inited: &inited} }),
			WithMinify(true),
		)
		if err != nil {
			t.Fatal(err)
		}
		err = cfg.Check()
		if err == nil {
			t.Fatal("Check() = nil, want error")
		}
		if !strings.Contains(err.Error(), "/index.html:3") || !strings.Contains(err.Error(), "BadMethod") {
			t.Errorf("Check() error = %q, want /index.html:3 and BadMethod", err.Error())
		}
	})

	t.Run("catches duplicate routes", func(t *testing.T) {
		cfg, err := New().Options(
			WithTemplateFS(newMemFS(t, map[string]string{
				"a.html": `{{define "GET /dup"}}1{{end}}`,
				"b.html": `{{define "GET /dup"}}2{{end}}`,
			})),
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.Check(); err == nil {
			t.Fatal("Check() = nil, want duplicate route error")
		}
	})
}
