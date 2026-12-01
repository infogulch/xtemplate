package xtemplate

import (
	"net/http"
	"strings"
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
