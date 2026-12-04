package caddyfile_test

import (
	"encoding/json"
	"testing"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"

	xtc "github.com/infogulch/xtemplate/caddy"
	_ "github.com/infogulch/xtemplate/plugins/dotnats/caddyfile"
)

func parse(t *testing.T, body string) (json.RawMessage, error) {
	t.Helper()
	input := "outer {\n\tprovider nats Nats {\n" + body + "\n\t}\n}"
	h := httpcaddyfile.Helper{}.WithDispenser(caddyfile.NewTestDispenser(input))
	h.Next()       // "outer"
	h.NextBlock(0) // → "provider"
	h.NextArg()    // "nats"
	h.NextArg()    // "Nats"
	mi, err := caddy.GetModule("xtemplate.plugins.nats")
	if err != nil {
		t.Fatalf("GetModule: %v", err)
	}
	return mi.New().(xtc.CaddyfileBlockParser).ParseCaddyfile(h)
}

func TestNatsCaddyfile_ConnOptions(t *testing.T) {
	raw, err := parse(t, "\t\tconn_options {\n\t\t\turl nats://localhost:4222\n\t\t}")
	if err != nil {
		t.Fatalf("ParseCaddyfile: %v", err)
	}
	var got struct {
		ConnOptions *struct {
			Url string `json:"Url"`
		} `json:"conn_options"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.ConnOptions == nil {
		t.Fatal("conn_options = nil, want non-nil")
	}
	if got.ConnOptions.Url != "nats://localhost:4222" {
		t.Errorf("url = %q, want nats://localhost:4222", got.ConnOptions.Url)
	}
}

func TestNatsCaddyfile_EmptyBlock(t *testing.T) {
	raw, err := parse(t, "")
	if err != nil {
		t.Fatalf("ParseCaddyfile: %v", err)
	}
	var got struct {
		ConnOptions any `json:"conn_options"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.ConnOptions != nil {
		t.Errorf("conn_options = %v, want nil", got.ConnOptions)
	}
}

func TestNatsCaddyfile_Errors(t *testing.T) {
	cases := map[string]string{
		"unknown top-level key":     "\t\tbogus val",
		"removed in_process_server": "\t\tin_process_server {\n\t\t\tdont_listen true\n\t\t}",
		"unknown conn_options key":  "\t\tconn_options {\n\t\t\tbogus val\n\t\t}",
		"empty conn_options":        "\t\tconn_options {\n\t\t}",
		"conn_options trailing arg": "\t\tconn_options extra {\n\t\t\turl nats://localhost:4222\n\t\t}",
		"duplicate conn_options":    "\t\tconn_options {\n\t\t\turl nats://a:4222\n\t\t}\n\t\tconn_options {\n\t\t\turl nats://b:4222\n\t\t}",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parse(t, body); err == nil {
				t.Errorf("expected error for %q", name)
			}
		})
	}
}
