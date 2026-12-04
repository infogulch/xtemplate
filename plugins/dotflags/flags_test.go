package dotflags_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/spf13/afero"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/plugins/dotflags"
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
	return inst
}

func doRequest(inst *xtemplate.Instance, method, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, target, nil)
	inst.ServeHTTP(w, r)
	return w
}

func TestFlagsProvider(t *testing.T) {
	callerMap := map[string]string{"greeting": "hi"}
	inst := buildInstance(t,
		map[string]string{
			"greet.html": `{{.Flags.Value "greeting"}}:{{.Empty.Value "missing"}}`,
		},
		dotflags.WithFlags(dotflags.DotFlagsConfig{Name: "Flags", Values: callerMap}),
		dotflags.WithFlags(dotflags.DotFlagsConfig{Name: "Empty", Values: nil}),
	)
	callerMap["greeting"] = "mutated"

	w := doRequest(inst, http.MethodGet, "/greet")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if body := w.Body.String(); body != "hi:" {
		t.Errorf("body = %q, want %q", body, "hi:")
	}
}
