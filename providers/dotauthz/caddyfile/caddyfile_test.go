package caddyfile_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"

	xtc "github.com/infogulch/xtemplate/caddy"
	"github.com/infogulch/xtemplate/providers/dotauthz"
	_ "github.com/infogulch/xtemplate/providers/dotauthz/caddyfile"
)

func parse(t *testing.T, body string) (json.RawMessage, error) {
	t.Helper()
	input := "outer {\n\tprovider authz Authz {\n" + body + "\n\t}\n}"
	h := httpcaddyfile.Helper{}.WithDispenser(caddyfile.NewTestDispenser(input))
	h.Next()       // "outer"
	h.NextBlock(0) // -> "provider"
	h.NextArg()    // "authz"
	h.NextArg()    // "Authz"
	mi, err := caddy.GetModule("xtemplate.providers.authz")
	if err != nil {
		t.Fatalf("GetModule: %v", err)
	}
	return mi.New().(xtc.CaddyfileBlockParser).ParseCaddyfile(h)
}

func TestAuthzCaddyfile_HappyPath(t *testing.T) {
	raw, err := parse(t, `
		user_header X-Token-Subject
		roles_header X-Token-Roles
		trusted_proxies 127.0.0.1 ::1 10.0.0.0/8
		driver sqlite3
		connstr file:./app.sqlite
		user_roles alice admin
	`)
	if err != nil {
		t.Fatalf("ParseCaddyfile: %v", err)
	}
	var got dotauthz.DotAuthzConfig
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.UserHeader != "X-Token-Subject" || got.RolesHeader != "X-Token-Roles" {
		t.Errorf("headers = %q / %q", got.UserHeader, got.RolesHeader)
	}
	if !slices.Equal(got.TrustedProxies, []string{"127.0.0.1", "::1", "10.0.0.0/8"}) {
		t.Errorf("trusted_proxies = %v", got.TrustedProxies)
	}
	if got.Driver != "sqlite3" || got.ConnStr != "file:./app.sqlite" {
		t.Errorf("db = %q / %q", got.Driver, got.ConnStr)
	}
	if !slices.Equal(got.UserRoles["alice"], []string{"admin"}) {
		t.Errorf("user_roles = %v", got.UserRoles)
	}
}

func TestAuthzCaddyfile_Errors(t *testing.T) {
	cases := map[string]string{
		"unknown option":          "\t\tbogus val",
		"removed public_paths":    "\t\tpublic_paths \"GET /\"",
		"removed role":            "\t\trole admin editor",
		"removed rule":            "\t\trule \"GET /a\" {\n\t\t\tallow admin\n\t\t}",
		"missing user_header":     "\t\tuser_header",
		"missing trusted_proxies": "\t\ttrusted_proxies",
		"missing user_roles":      "\t\tuser_roles alice",
		"missing driver":          "\t\tdriver",
		"missing connstr":         "\t\tconnstr",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parse(t, body); err == nil {
				t.Errorf("expected error for %q", name)
			}
		})
	}
}
