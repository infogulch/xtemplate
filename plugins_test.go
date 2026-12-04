package xtemplate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// testProvider is a minimal Provider shared by package tests (registry, makeDot).
type testProvider struct {
	Name string `json:"name"`
	Val  string `json:"value"`
}

func (p *testProvider) FieldName() string { return p.Name }
func (p *testProvider) Prototype() any    { return "" }
func (p *testProvider) Value(http.ResponseWriter, *http.Request) (any, error) {
	return p.Val, nil
}

func init() {
	RegisterPlugin("_test", func() Plugin { return &testProvider{} })
}

func TestResolveProviders_roundtrip(t *testing.T) {
	raw := json.RawMessage(`{"type":"_test","name":"X","value":"hello"}`)
	got, err := resolvePlugins([]json.RawMessage{raw})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 provider, got %d", len(got))
	}
	p := got[0].(*testProvider)
	if p.Name != "X" || p.Val != "hello" {
		t.Fatalf("unexpected decoded value: %+v", p)
	}

	// Unknown JSON fields on plugin config must fail closed.
	bad := json.RawMessage(`{"type":"_test","name":"X","typo_field":"oops"}`)
	if _, err := resolvePlugins([]json.RawMessage{bad}); err == nil {
		t.Fatal("expected error for unknown plugin JSON field, got nil")
	}
}

func TestResolveProviders_unknownWellKnown(t *testing.T) {
	// "nats" is not imported by any file in this test binary so it is
	// guaranteed to be unregistered, exercising the well-known hint path.
	raw := json.RawMessage(`{"type":"nats"}`)
	_, err := resolvePlugins([]json.RawMessage{raw})
	if err == nil {
		t.Fatal("expected error for unregistered well-known type")
	}
	want := `add it by importing github.com/infogulch/xtemplate/plugins/dotnats`
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain %q", err.Error(), want)
	}
}

func TestResolveProviders_unknownGeneric(t *testing.T) {
	raw := json.RawMessage(`{"type":"bogus"}`)
	_, err := resolvePlugins([]json.RawMessage{raw})
	if err == nil {
		t.Fatal("expected error for completely unknown type")
	}
	want := `ensure the plugin package that registers type "bogus" is imported`
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain %q", err.Error(), want)
	}
}

func TestRegisterPlugin_duplicatePanics(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic on duplicate registration")
		}
	}()
	RegisterPlugin("_test", func() Plugin { return &testProvider{} })
}

func TestMaterializeFactories(t *testing.T) {
	got, err := materializeFactories([]PluginFactory{
		func() Plugin { return &testProvider{Name: "A", Val: "1"} },
		func() Plugin { return &testProvider{Name: "B", Val: "2"} },
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 || got[0].(DotProvider).FieldName() != "A" || got[1].(DotProvider).FieldName() != "B" {
		t.Fatalf("unexpected providers: %+v", got)
	}

	if _, err := materializeFactories([]PluginFactory{nil}); err == nil {
		t.Fatal("expected error for nil factory")
	}
	if _, err := materializeFactories([]PluginFactory{func() Plugin { return nil }}); err == nil {
		t.Fatal("expected error for factory returning nil")
	}
	if got, err := materializeFactories(nil); err != nil || got != nil {
		t.Fatalf("empty: got %v err %v", got, err)
	}
}

// emptyProvider implements none of the provider capability interfaces.
type emptyProvider struct{}

// ptrMiddleware implements Middleware only on pointer receiver, to verify
// build-time detection of value-vs-pointer receiver mistakes.
type ptrMiddleware struct{}

func (*ptrMiddleware) Wrap(next http.Handler) http.Handler { return next }

func TestBuildInstance_RejectsEmptyProvider(t *testing.T) {
	cases := map[string]PluginFactory{
		"no interfaces":          func() Plugin { return emptyProvider{} },
		"value instead of ptr":   func() Plugin { return ptrMiddleware{} },
	}
	for name, factory := range cases {
		t.Run(name, func(t *testing.T) {
			cfg, err := New().Options(
				WithTemplateFS(newMemFS(t, map[string]string{"index.html": "ok"})),
				WithPlugin(factory),
			)
			if err != nil {
				t.Fatalf("Options: %v", err)
			}
			_, err = cfg.Instance()
			if err == nil {
				t.Fatal("expected build error for provider without capabilities")
			}
			if !strings.Contains(err.Error(), "capability") {
				t.Errorf("error = %v, want mention of capability", err)
			}
		})
	}
}

type nilWrapMiddleware struct{}

func (nilWrapMiddleware) Wrap(http.Handler) http.Handler { return nil }

func TestBuildInstance_RejectsNilMiddlewareHandler(t *testing.T) {
	cfg, err := New().Options(
		WithTemplateFS(newMemFS(t, map[string]string{"index.html": "ok"})),
		WithPlugin(func() Plugin { return nilWrapMiddleware{} }),
	)
	if err != nil {
		t.Fatalf("Options: %v", err)
	}
	if _, err := cfg.Instance(); err == nil {
		t.Fatal("expected build error when Middleware.Wrap returns nil")
	}
}

func TestBuildInstance_RejectsReservedDotFieldName(t *testing.T) {
	for _, reserved := range []string{"X", "Req", "Vars", "Resp", "Flush"} {
		t.Run(reserved, func(t *testing.T) {
			cfg, err := New().Options(
				WithTemplateFS(newMemFS(t, map[string]string{"index.html": "ok"})),
				WithPlugin(func() Plugin { return &testProvider{Name: reserved, Val: "x"} }),
			)
			if err != nil {
				t.Fatalf("Options: %v", err)
			}
			if _, err := cfg.Instance(); err == nil {
				t.Fatalf("expected build error for reserved field name %q", reserved)
			}
		})
	}
}

func TestBuildInstance_InvalidTrustedOriginReturnsError(t *testing.T) {
	cfg, err := New().Options(
		WithTemplateFS(newMemFS(t, map[string]string{"index.html": "ok"})),
	)
	if err != nil {
		t.Fatalf("Options: %v", err)
	}
	cfg.CrossOrigin.TrustedOrigins = []string{"not-a-valid-origin"}
	if _, err := cfg.Instance(); err == nil {
		t.Fatal("expected build error for invalid CrossOrigin.TrustedOrigins entry")
	}
}

type lifecycleOnlyProvider struct {
	initCalled  *atomic.Int32
	closeCalled *atomic.Int32
}

func (p *lifecycleOnlyProvider) Init(context.Context) error {
	p.initCalled.Add(1)
	return nil
}

func (p *lifecycleOnlyProvider) Close() error {
	p.closeCalled.Add(1)
	return nil
}

func TestProvider_LifecycleOnlyCapabilities(t *testing.T) {
	var inits, closes atomic.Int32
	inst := buildInstance(t, map[string]string{"index.html": "ok"},
		WithPlugin(func() Plugin {
			return &lifecycleOnlyProvider{initCalled: &inits, closeCalled: &closes}
		}),
	)
	if inits.Load() != 1 {
		t.Fatalf("Init calls = %d, want 1", inits.Load())
	}
	if w := doRequest(inst, http.MethodGet, "/"); w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if closes.Load() != 1 {
		t.Fatalf("Close calls = %d, want 1", closes.Load())
	}
}

// orderMiddleware records enter/exit events in a shared trace slice.
type orderMiddleware struct {
	tag   string
	trace *[]string
}

func (m *orderMiddleware) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*m.trace = append(*m.trace, "before:"+m.tag)
		next.ServeHTTP(w, r)
		*m.trace = append(*m.trace, "after:"+m.tag)
	})
}

func TestMiddleware_OrderFirstIsOutermost(t *testing.T) {
	var trace []string
	inst := buildInstance(t, map[string]string{"index.html": "BODY"},
		WithPlugin(func() Plugin { return &orderMiddleware{tag: "first", trace: &trace} }),
		WithPlugin(func() Plugin { return &orderMiddleware{tag: "second", trace: &trace} }),
		WithPlugin(func() Plugin { return &orderMiddleware{tag: "third", trace: &trace} }),
	)

	w := doRequest(inst, http.MethodGet, "/")
	if w.Code != http.StatusOK || w.Body.String() != "BODY" {
		t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
	}
	want := []string{
		"before:first", "before:second", "before:third",
		"after:third", "after:second", "after:first",
	}
	if !slices.Equal(trace, want) {
		t.Fatalf("middleware trace = %v, want %v", trace, want)
	}
}

// blockMiddleware short-circuits requests whose path has a blocked prefix.
type blockMiddleware struct {
	Prefix string `json:"prefix"`
	Status int    `json:"status"`
}

func (m *blockMiddleware) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m.Prefix == "" || strings.HasPrefix(r.URL.Path, m.Prefix) {
			status := m.Status
			if status == 0 {
				status = http.StatusForbidden
			}
			http.Error(w, "blocked", status)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func TestMiddleware_ShortCircuitsAllHandlerKinds(t *testing.T) {
	var dotValueCalls, customHandlerCalls atomic.Int32
	countingDot := func() Plugin {
		return &countingDotProvider{calls: &dotValueCalls}
	}
	inst := buildInstance(t, map[string]string{
		"page.html":    `PAGE`,
		".events.html": `{{define "SSE /events"}}data: hi{{end}}`,
		"app.css":      `body{}`,
	},
		WithHandler("GET /custom", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			customHandlerCalls.Add(1)
			_, _ = w.Write([]byte("CUSTOM"))
		})),
		WithPlugin(func() Plugin { return &blockMiddleware{Status: http.StatusForbidden} }),
		WithPlugin(countingDot),
	)

	// Buffered template
	w := doRequest(inst, http.MethodGet, "/page")
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "PAGE") {
		t.Errorf("template: status=%d body=%q", w.Code, w.Body.String())
	}

	// SSE / flushing handler (must not set text/event-stream)
	r := httptest.NewRequest(http.MethodGet, "/events", nil)
	r.Header.Set("Accept", "text/event-stream")
	w = httptest.NewRecorder()
	inst.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("SSE: status=%d, want 403", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); strings.Contains(ct, "text/event-stream") {
		t.Errorf("SSE: Content-Type = %q, must not open event stream when blocked", ct)
	}

	// Static file
	w = doRequest(inst, http.MethodGet, "/app.css")
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "body{}") {
		t.Errorf("static: status=%d body=%q", w.Code, w.Body.String())
	}

	// Custom peer handler
	w = doRequest(inst, http.MethodGet, "/custom")
	if w.Code != http.StatusForbidden || customHandlerCalls.Load() != 0 {
		t.Errorf("custom: status=%d calls=%d", w.Code, customHandlerCalls.Load())
	}

	if dotValueCalls.Load() != 0 {
		t.Errorf("DotProvider.Value called %d times on short-circuited requests, want 0", dotValueCalls.Load())
	}
}

type countingDotProvider struct {
	calls *atomic.Int32
}

func (*countingDotProvider) FieldName() string { return "Count" }
func (*countingDotProvider) Prototype() any    { return "" }
func (p *countingDotProvider) Value(http.ResponseWriter, *http.Request) (any, error) {
	p.calls.Add(1)
	return "ok", nil
}

func TestCrossOriginProtection_StaysOutsideUserMiddleware(t *testing.T) {
	var mwRan atomic.Bool
	inst := buildInstance(t, map[string]string{
		"action.html": `{{define "POST /action"}}OK{{end}}`,
	},
		WithPlugin(func() Plugin {
			return middlewareFunc(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mwRan.Store(true)
					next.ServeHTTP(w, r)
				})
			})
		}),
	)

	// Cross-site POST rejected by http.CrossOriginProtection before user middleware runs.
	r := httptest.NewRequest(http.MethodPost, "https://app.example/action", nil)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	inst.ServeHTTP(w, r)

	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 from CrossOriginProtection", w.Code)
	}
	if mwRan.Load() {
		t.Fatal("user middleware ran on request rejected by CrossOriginProtection")
	}
}

type middlewareFunc func(http.Handler) http.Handler

func (f middlewareFunc) Wrap(next http.Handler) http.Handler { return f(next) }

type dualCtxKey struct{}

// testDualProvider implements Middleware + DotProvider + Initializer + Closer,
// simulating providers like authz or CSP nonces configured via Go or JSON.
type testDualProvider struct {
	Name   string `json:"name"`
	Header string `json:"header"`
	Secret string `json:"secret"`

	inited bool
}

func (p *testDualProvider) Init(context.Context) error {
	p.inited = true
	return nil
}

func (p *testDualProvider) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		val := p.Secret
		if !p.inited {
			val = "uninitialized"
		}
		if p.Header != "" {
			w.Header().Set(p.Header, val)
		}
		ctx := context.WithValue(r.Context(), dualCtxKey{}, val)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (p *testDualProvider) FieldName() string { return p.Name }
func (p *testDualProvider) Prototype() any    { return "" }
func (p *testDualProvider) Value(_ http.ResponseWriter, r *http.Request) (any, error) {
	v, _ := r.Context().Value(dualCtxKey{}).(string)
	return v, nil
}

func init() {
	RegisterPlugin("_test_mw", func() Plugin { return &blockMiddleware{} })
	RegisterPlugin("_test_dual", func() Plugin { return &testDualProvider{} })
}

func TestProvider_DualAndMiddlewareViaGoAndJSON(t *testing.T) {
	t.Run("Go options", func(t *testing.T) {
		inst := buildInstance(t, map[string]string{
			"index.html": `SECRET={{.Nonce}}`,
		},
			WithPlugin(func() Plugin {
				return &testDualProvider{Name: "Nonce", Header: "X-Nonce", Secret: "abc123"}
			}),
		)
		w := doRequest(inst, http.MethodGet, "/")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		if got := w.Header().Get("X-Nonce"); got != "abc123" {
			t.Errorf("X-Nonce = %q, want abc123", got)
		}
		if got := w.Body.String(); got != "SECRET=abc123" {
			t.Errorf("body = %q, want SECRET=abc123", got)
		}
	})

	t.Run("JSON config middleware-only and dual", func(t *testing.T) {
		cfgJSON := `{
			"plugins": [
				{"type": "_test_mw", "prefix": "/admin", "status": 401},
				{"type": "_test_dual", "name": "Nonce", "header": "X-Nonce", "secret": "from-json"}
			]
		}`
		cfg := New()
		if err := json.Unmarshal([]byte(cfgJSON), cfg); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if _, err := cfg.Options(WithTemplateFS(newMemFS(t, map[string]string{
			"index.html": `SECRET={{.Nonce}}`,
			"admin.html": `ADMIN`,
		}))); err != nil {
			t.Fatalf("Options: %v", err)
		}
		inst, err := cfg.Instance()
		if err != nil {
			t.Fatalf("Instance: %v", err)
		}

		// Blocked by middleware-only JSON provider before dual provider runs.
		w := doRequest(inst, http.MethodGet, "/admin")
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("/admin status = %d, want 401", w.Code)
		}
		if got := w.Header().Get("X-Nonce"); got != "" {
			t.Errorf("/admin X-Nonce = %q, want empty (short-circuited by outer middleware)", got)
		}

		// Allowed request flows through dual JSON provider into template dot.
		w = doRequest(inst, http.MethodGet, "/")
		if w.Code != http.StatusOK || w.Body.String() != "SECRET=from-json" || w.Header().Get("X-Nonce") != "from-json" {
			t.Fatalf("/ status=%d header=%q body=%q", w.Code, w.Header().Get("X-Nonce"), w.Body.String())
		}
	})
}
