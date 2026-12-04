package caddyfile_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"

	xtc "github.com/infogulch/xtemplate/caddy"
	_ "github.com/infogulch/xtemplate/controllers/watchfs/caddyfile"
)

func parse(t *testing.T, body string) (json.RawMessage, error) {
	t.Helper()
	input := "outer {\n\tcontroller watchfs {\n" + body + "\n\t}\n}"
	h := httpcaddyfile.Helper{}.WithDispenser(caddyfile.NewTestDispenser(input))
	h.Next()       // "outer"
	h.NextBlock(0) // -> "controller"
	h.NextArg()    // "watchfs"
	mi, err := caddy.GetModule("xtemplate.controllers.watchfs")
	if err != nil {
		t.Fatalf("GetModule: %v", err)
	}
	return mi.New().(xtc.CaddyfileBlockParser).ParseCaddyfile(h)
}

func TestWatchfsCaddyfile_HappyPath(t *testing.T) {
	raw, err := parse(t, "\t\tpath web\n\t\tdebounce 250ms\n\t\twatch_dirs posts data\n\t\twatch extra")
	if err != nil {
		t.Fatalf("ParseCaddyfile: %v", err)
	}
	var got struct {
		Path      string   `json:"path"`
		Debounce  string   `json:"debounce"`
		WatchDirs []string `json:"watch_dirs"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Path != "web" || got.Debounce != "250ms" || !slices.Equal(got.WatchDirs, []string{"posts", "data", "extra"}) {
		t.Fatalf("got = %+v", got)
	}
}

func TestWatchfsCaddyfile_Errors(t *testing.T) {
	cases := map[string]string{
		"unknown key":          "\t\tbogus val",
		"missing path arg":     "\t\tpath",
		"missing debounce arg": "\t\tdebounce",
		"negative debounce":    "\t\tdebounce -10ms",
		"bad debounce":         "\t\tdebounce bad",
		"missing watch args":   "\t\twatch_dirs",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parse(t, body); err == nil {
				t.Errorf("expected error for %q", name)
			}
		})
	}
}
