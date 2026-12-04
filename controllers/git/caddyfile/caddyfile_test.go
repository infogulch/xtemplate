package caddyfile_test

import (
	"encoding/json"
	"testing"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"

	xtc "github.com/infogulch/xtemplate/caddy"
	_ "github.com/infogulch/xtemplate/controllers/git/caddyfile"
)

func parse(t *testing.T, body string) (json.RawMessage, error) {
	t.Helper()
	input := "outer {\n\tcontroller git {\n" + body + "\n\t}\n}"
	h := httpcaddyfile.Helper{}.WithDispenser(caddyfile.NewTestDispenser(input))
	h.Next()       // "outer"
	h.NextBlock(0) // -> "controller"
	h.NextArg()    // "git"
	mi, err := caddy.GetModule("xtemplate.controllers.git")
	if err != nil {
		t.Fatalf("GetModule: %v", err)
	}
	return mi.New().(xtc.CaddyfileBlockParser).ParseCaddyfile(h)
}

func TestGitCaddyfile_HappyPath(t *testing.T) {
	raw, err := parse(t, "\t\trepo https://example.com/site.git\n\t\tref main\n\t\tinterval 30s\n\t\tpath templates")
	if err != nil {
		t.Fatalf("ParseCaddyfile: %v", err)
	}
	var got struct {
		Repo     string `json:"repo"`
		Ref      string `json:"ref"`
		Interval string `json:"interval"`
		Path     string `json:"path"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Repo != "https://example.com/site.git" || got.Ref != "main" || got.Interval != "30s" || got.Path != "templates" {
		t.Fatalf("got = %+v", got)
	}
}

func TestGitCaddyfile_Errors(t *testing.T) {
	cases := map[string]string{
		"unknown key":      "\t\tbogus val",
		"missing repo arg": "\t\trepo",
		"missing ref arg":  "\t\tref",
		"missing int arg":   "\t\tinterval",
		"negative interval": "\t\tinterval -5s",
		"bad interval":      "\t\tinterval nope",
		"missing path arg":  "\t\tpath",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parse(t, body); err == nil {
				t.Errorf("expected error for %q", name)
			}
		})
	}
}
