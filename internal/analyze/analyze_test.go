package analyze_test

import (
	"context"
	"html/template"
	"iter"
	"net/http"
	"strings"
	"testing"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/internal/analyze"
	"github.com/infogulch/xtemplate/plugins/dotauthz"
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

type customKey string

type sampleItem struct {
	Title string
}

type sampleDocVal struct {
	AnyMap  map[any]string
	TypedK  map[customKey]string
	Ch      chan string
}

func (*sampleDocVal) Greet(name string) string         { return "hi " + name }
func (*sampleDocVal) Items() iter.Seq[sampleItem]      { return nil }
func (*sampleDocVal) NoOut()                           {}
func (*sampleDocVal) ErrOnly() error                   { return nil }

type sampleDocPlugin struct {
	initCalled bool
}

func (*sampleDocPlugin) FieldName() string { return "Sample" }
func (*sampleDocPlugin) Prototype() any    { return &sampleDocVal{} }
func (p *sampleDocPlugin) Init(context.Context) error {
	p.initCalled = true
	return nil
}
func (*sampleDocPlugin) Value(http.ResponseWriter, *http.Request) (any, error) {
	return &sampleDocVal{}, nil
}
func (*sampleDocPlugin) HandleMeta([]xtemplate.RouteInfo) ([]string, error) {
	return []string{"sample"}, nil
}
func (*sampleDocPlugin) Docs() xtemplate.PluginDocs {
	return xtemplate.PluginDocs{
		Doc: "Sample plugin docs.",
		Members: map[string]xtemplate.MemberDoc{
			"Greet": {Signature: "Greet(name string) string", Doc: "Returns a greeting."},
		},
		Meta: map[string]xtemplate.MemberDoc{
			"sample": {Signature: `meta "sample" <arg>`, Doc: "Sample meta directive."},
		},
	}
}

func TestAnalyze_DefsRefsScopesAndDocs(t *testing.T) {
	plug := &sampleDocPlugin{}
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
		xtemplate.WithPlugin(func() xtemplate.Plugin { return plug }),
	)
	if err != nil {
		t.Fatal(err)
	}

	a, err := analyze.Config(cfg)
	if err != nil {
		t.Fatalf("analyze.Config() error = %v", err)
	}
	if plug.initCalled {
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
	plug := &sampleDocPlugin{}
	fs := memFS(t, map[string]string{
		"broken.html": `<h1>{{.Sample.</h1>`,
		"good.html": `{{define "helper"}}ok{{end}}
{{$s := .Sample}}{{$s.NoSuchMethod}}
{{template "missing" .}}
{{meta "unclaimed" "x"}}`,
	})

	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateFS(fs),
		xtemplate.WithPlugin(func() xtemplate.Plugin { return plug }),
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

func TestAnalyze_ScopingCallablesStaticSiblingsAndRouteLocation(t *testing.T) {
	plug := &sampleDocPlugin{}
	fs := memFS(t, map[string]string{
		"app.js":      "console.log(1);",
		"app.js.gz":   "fake-gzip-bytes",
		"app.js.br":   "fake-br-bytes",
		".authz.html": `{{meta "authz" "public GET /app.js"}}`,
		"index.html": `{{meta "authz" "public"}}
{{define "part"}}ok{{end}}
{{template "part" .}}
{{(.Sample.ErrOnly).Error}}
{{.Sample.AnyMap.Foo}}
{{range $idx, $item := .Sample.Ch}}{{$idx}}{{end}}
{{$v := .Sample}}{{if .Req}}{{$v = .Req}}{{end}}{{$v}}
{{if $scoped := .Sample}}{{$scoped.Greet "in"}}{{else}}{{$scoped.Greet "else"}}{{end}}`,
		"secret.html": `<p>missing authz meta</p>`,
		"void.html": `{{meta "authz" "public"}}
{{.Sample.NoOut}}
{{.Sample.TypedK.Foo}}`,
	})

	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateFS(fs),
		xtemplate.WithPlugin(func() xtemplate.Plugin { return plug }),
		dotauthz.WithAuthz(dotauthz.DotAuthzConfig{Name: "Authz"}),
	)
	if err != nil {
		t.Fatal(err)
	}
	a, err := analyze.Config(cfg)
	if err != nil {
		t.Fatalf("analyze.Config() error = %v", err)
	}

	foundPartRef := false
	for _, ref := range a.Refs {
		if ref.File == "/index.html" && ref.Target == "part" {
			got := a.Files["/index.html"].Content[ref.StartOffset:ref.EndOffset]
			if got != `"part"` {
				t.Errorf("TemplateRef span text = %q, want %q", got, `"part"`)
			}
			foundPartRef = true
		}
	}
	if !foundPartRef {
		t.Fatal("missing TemplateRef for part")
	}

	var sawSecretUncovered, sawVoidMethod, sawTypedMapKey, sawAppGzUncovered, sawIndexErr bool
	for _, d := range a.Diagnostics {
		if strings.Contains(d.Message, "app.js.gz") || strings.Contains(d.Message, "app.js.br") {
			sawAppGzUncovered = true
		}
		if d.File == "/secret.html" && strings.Contains(d.Message, "GET /secret") {
			sawSecretUncovered = true
		}
		if d.File == "/void.html" && strings.Contains(d.Message, `incompatible return signature`) {
			sawVoidMethod = true
		}
		if d.File == "/void.html" && strings.Contains(d.Message, `map key is analyze_test.customKey`) {
			sawTypedMapKey = true
		}
		if d.File == "/index.html" {
			sawIndexErr = true
		}
	}
	if sawAppGzUncovered {
		t.Fatalf("compressed static siblings should not register duplicate routes: %+v", a.Diagnostics)
	}
	if sawIndexErr {
		t.Fatalf("expected zero diagnostics in index.html, got: %+v", a.Diagnostics)
	}
	if !sawSecretUncovered || !sawVoidMethod || !sawTypedMapKey {
		t.Fatalf("expected secret uncovered (%v), void NoOut (%v), and typed map key (%v) diagnostics; got %+v",
			sawSecretUncovered, sawVoidMethod, sawTypedMapKey, a.Diagnostics)
	}
}

func TestAnalyze_CollectInfersSliceElementType(t *testing.T) {
	plug := &sampleDocPlugin{}
	fs := memFS(t, map[string]string{
		"ok.html": `{{$items := .Sample.Items | collect}}{{range $items}}{{.Title}}{{end}}
{{$direct := collect .Sample.Items}}{{range $direct}}{{.Title}}{{end}}`,
		"bad.html": `{{$items := .Sample.Items | collect}}{{range $items}}{{.NoSuchField}}{{end}}`,
	})
	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateFS(fs),
		xtemplate.WithPlugin(func() xtemplate.Plugin { return plug }),
	)
	if err != nil {
		t.Fatal(err)
	}
	a, err := analyze.Config(cfg)
	if err != nil {
		t.Fatalf("analyze.Config() error = %v", err)
	}
	if len(a.Diagnostics) != 1 || a.Diagnostics[0].File != "/bad.html" || !strings.Contains(a.Diagnostics[0].Message, `no field or method "NoSuchField"`) {
		t.Fatalf("expected single NoSuchField diagnostic on /bad.html, got %+v", a.Diagnostics)
	}
}

func TestAnalyze_DeprecatedSproutWarningsAndArgOrder(t *testing.T) {
	fs := memFS(t, map[string]string{
		"clean.html": `{{dict "a" 1 | toJSON}}
{{"{}" | fromJSON}}
{{"hi" | toUpper}}
{{"42" | toInt}}
{{$l := list "a"}}{{$l = $l | append "b"}}
{{$d := dict "k" "v"}}{{$d | get "k"}}`,
		"warn.html": `{{dict "a" 1 | toJson}}
{{"{}" | fromJson}}
{{$l := list "a"}}{{$l = $l | mustAppend "b"}}`,
	})
	cfg, err := xtemplate.New().Options(xtemplate.WithTemplateFS(fs))
	if err != nil {
		t.Fatal(err)
	}

	// Warnings must not fail Config.Check().
	if err := cfg.Check(); err != nil {
		t.Fatalf("cfg.Check() failed on warning-only templates: %v", err)
	}

	a, err := analyze.Config(cfg)
	if err != nil {
		t.Fatalf("analyze.Config() error = %v", err)
	}

	var gotMsgs []string
	for _, d := range a.Diagnostics {
		if d.File == "/clean.html" {
			t.Errorf("unexpected diagnostic on /clean.html: %+v", d)
		}
		if d.Severity != analyze.SeverityWarning {
			t.Errorf("expected SeverityWarning, got %v for %+v", d.Severity, d)
		}
		gotMsgs = append(gotMsgs, d.Message)
	}

	for _, want := range []string{`"toJson"`, `"fromJson"`, `"mustAppend"`} {
		found := false
		for _, m := range gotMsgs {
			if strings.Contains(m, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing warning containing %q; got: %v", want, gotMsgs)
		}
	}

	// Container-first argument order fails at runtime under native Sprout and
	// must be reported as SeverityError (and fail Config.Check()).
	cfgArgOrder, err := xtemplate.New().Options(xtemplate.WithTemplateFS(memFS(t, map[string]string{
		"bad.html": `{{$l := list "a"}}{{$l = append $l "b"}}
{{$d := dict "k" "v"}}{{get $d "k"}}`,
	})))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfgArgOrder.Check(); err == nil {
		t.Fatal("cfgArgOrder.Check() = nil, want error for container-first argument order")
	}
	aArgOrder, err := analyze.Config(cfgArgOrder)
	if err != nil {
		t.Fatalf("analyze.Config(argOrder) error = %v", err)
	}
	var errMsgs []string
	for _, d := range aArgOrder.Diagnostics {
		if d.Severity != analyze.SeverityError {
			t.Errorf("expected SeverityError for container-first order, got %v for %+v", d.Severity, d)
		}
		errMsgs = append(errMsgs, d.Message)
	}
	for _, want := range []string{`wrong argument order for "append"`, `wrong argument order for "get"`} {
		found := false
		for _, m := range errMsgs {
			if strings.Contains(m, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing error containing %q; got: %v", want, errMsgs)
		}
	}

	// Custom FuncMap overriding a deprecated Sprout alias suppresses its warning.
	cfgOverride, err := xtemplate.New().Options(
		xtemplate.WithTemplateFS(memFS(t, map[string]string{"index.html": `{{toJson "hi"}}`})),
		xtemplate.WithFuncMaps(template.FuncMap{"toJson": func(v any) string { return "" }}),
	)
	if err != nil {
		t.Fatal(err)
	}
	aOverride, err := analyze.Config(cfgOverride)
	if err != nil {
		t.Fatalf("analyze.Config(override) error = %v", err)
	}
	if len(aOverride.Diagnostics) != 0 {
		t.Errorf("expected zero diagnostics when custom FuncMap overrides alias, got %+v", aOverride.Diagnostics)
	}
}

func TestAnalyze_TryStringFirstArgRejected(t *testing.T) {
	cfg, err := xtemplate.New().Options(xtemplate.WithTemplateFS(memFS(t, map[string]string{
		"bad.html":  `{{try "humanize" "time" "2026-12-06T00:00:00Z"}}`,
		"good.html": `{{try (.X.Func "humanize") "time" "2026-12-06T00:00:00Z"}}`,
	})))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Check(); err == nil {
		t.Fatal("cfg.Check() = nil, want error for string literal first arg to try")
	}
	a, err := analyze.Config(cfg)
	if err != nil {
		t.Fatalf("analyze.Config() error = %v", err)
	}
	if len(a.Diagnostics) != 1 || a.Diagnostics[0].File != "/bad.html" || a.Diagnostics[0].Severity != analyze.SeverityError {
		t.Fatalf("expected single error diagnostic on /bad.html, got %+v", a.Diagnostics)
	}
	if !strings.Contains(a.Diagnostics[0].Message, `try (.X.Func "humanize")`) {
		t.Errorf("diagnostic = %q, want .X.Func hint", a.Diagnostics[0].Message)
	}
}
