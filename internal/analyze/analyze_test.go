package analyze_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/internal/analyze"
	"github.com/spf13/afero"
)

func memFS(t *testing.T, files map[string]string) afero.Fs {
	t.Helper()
	fs := afero.NewMemMapFs()
	for name, content := range files {
		if err := afero.WriteFile(fs, name, []byte(content), 0644); err != nil {
			t.Fatalf("write %q: %v", name, err)
		}
	}
	return fs
}

type sampleDocVal struct{}

func (*sampleDocVal) Greet(name string) string { return "hi " + name }

type sampleDocProvider struct {
	initCalled bool
}

func (*sampleDocProvider) FieldName() string { return "Sample" }
func (*sampleDocProvider) Prototype() any    { return &sampleDocVal{} }
func (p *sampleDocProvider) Init(context.Context) error {
	p.initCalled = true
	return nil
}
func (*sampleDocProvider) Value(http.ResponseWriter, *http.Request) (any, error) {
	return &sampleDocVal{}, nil
}
func (*sampleDocProvider) HandleMeta([]xtemplate.RouteInfo) ([]string, error) {
	return []string{"sample"}, nil
}
func (*sampleDocProvider) Docs() xtemplate.ProviderDocs {
	return xtemplate.ProviderDocs{
		Doc: "Sample provider docs.",
		Members: map[string]xtemplate.MemberDoc{
			"Greet": {Signature: "Greet(name string) string", Doc: "Returns a greeting."},
		},
		Meta: map[string]xtemplate.MemberDoc{
			"sample": {Signature: `meta "sample" <arg>`, Doc: "Sample meta directive."},
		},
	}
}

func TestAnalyze_DefsRefsScopesAndDocs(t *testing.T) {
	prov := &sampleDocProvider{}
	fs := memFS(t, map[string]string{
		"index.html": `{{meta "sample" "ok"}}
{{template "greeting" .}}
{{.Sample.Greet "world"}}
{{.X.Template "./.part.html" .}}
{{$s := .Sample}}{{$s.Greet "local"}}
{{define "greeting"}}<p>hi</p>{{end}}
{{define "SSE /events"}}{{.Flush.SendSSE "" "ok"}}{{end}}`,
		".part.html": `<span>partial</span>`,
	})

	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateFS(fs),
		xtemplate.WithProvider(func() xtemplate.Provider { return prov }),
	)
	if err != nil {
		t.Fatal(err)
	}

	a, err := analyze.Config(cfg)
	if err != nil {
		t.Fatalf("analyze.Config() error = %v", err)
	}
	if prov.initCalled {
		t.Fatal("analyze.Config() called Initializer.Init; must remain offline")
	}
	if len(a.Diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", a.Diagnostics)
	}
	if _, ok := a.Defs["greeting"]; !ok {
		t.Errorf("missing definition for 'greeting'; defs=%v", a.Defs)
	}
	if defs := a.Defs["SSE /events"]; len(defs) != 1 || !defs[0].IsFlusher {
		t.Errorf("expected flusher def for 'SSE /events', got %+v", defs)
	}
	if len(a.Refs) != 2 {
		t.Errorf("got %d refs (%+v), want 2", len(a.Refs), a.Refs)
	}
	pd, ok := a.FieldDocs["Sample"]
	if !ok || pd.Members["Greet"].Signature != "Greet(name string) string" {
		t.Errorf("missing Sample docs: %+v", pd)
	}
	if md, ok := a.MetaDocs["sample"]; !ok || md.Doc == "" {
		t.Errorf("missing sample meta doc: %+v", md)
	}
}

func TestAnalyze_ContinuesPastParseErrorAndValidatesLocalVars(t *testing.T) {
	prov := &sampleDocProvider{}
	fs := memFS(t, map[string]string{
		"broken.html": `<h1>{{.Sample.</h1>`,
		"good.html": `{{define "helper"}}ok{{end}}
{{$s := .Sample}}{{$s.NoSuchMethod}}
{{template "missing" .}}
{{meta "unclaimed" "x"}}`,
	})

	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateFS(fs),
		xtemplate.WithProvider(func() xtemplate.Provider { return prov }),
	)
	if err != nil {
		t.Fatal(err)
	}

	a, err := analyze.Config(cfg)
	if err != nil {
		t.Fatalf("analyze.Config() error = %v", err)
	}
	// Despite broken.html failing to parse, good.html must still be parsed and indexed.
	if _, ok := a.Defs["helper"]; !ok {
		t.Fatalf("expected 'helper' from good.html even when broken.html failed to parse")
	}

	var sawBroken, sawLocalVar, sawMissing, sawMeta bool
	for _, d := range a.Diagnostics {
		switch {
		case d.File == "/broken.html":
			sawBroken = true
		case d.File == "/good.html" && strings.Contains(d.Message, "NoSuchMethod"):
			sawLocalVar = true
		case d.File == "/good.html" && strings.Contains(d.Message, `undefined template "missing"`):
			sawMissing = true
		case d.File == "/good.html" && strings.Contains(d.Message, `unhandled meta "unclaimed"`):
			sawMeta = true
		}
	}
	if !sawBroken || !sawLocalVar || !sawMissing || !sawMeta {
		t.Fatalf("missing expected diagnostics (broken=%v localVar=%v missing=%v meta=%v): %+v",
			sawBroken, sawLocalVar, sawMissing, sawMeta, a.Diagnostics)
	}
}
