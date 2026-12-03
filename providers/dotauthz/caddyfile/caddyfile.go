// Package caddyfile registers the authz provider for Caddyfile use.
// Blank-import this package to enable `provider authz <field> { }` blocks.
package caddyfile

import (
	"encoding/json"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	xtc "github.com/infogulch/xtemplate/caddy"
	_ "github.com/infogulch/xtemplate/providers/dotauthz"
)

type authzCaddyfile struct{}

func init() { caddy.RegisterModule(authzCaddyfile{}) }

func (authzCaddyfile) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "xtemplate.providers.authz",
		New: func() caddy.Module { return new(authzCaddyfile) },
	}
}

var _ xtc.CaddyfileBlockParser = (*authzCaddyfile)(nil)

func (authzCaddyfile) ParseCaddyfile(h httpcaddyfile.Helper) (json.RawMessage, error) {
	type result struct {
		UserHeader     string              `json:"user_header,omitempty"`
		RolesHeader    string              `json:"roles_header,omitempty"`
		TrustedProxies []string            `json:"trusted_proxies,omitempty"`
		UserRoles      map[string][]string `json:"user_roles,omitempty"`
		Driver         string              `json:"driver,omitempty"`
		Connstr        string              `json:"connstr,omitempty"`
	}
	cfg := &result{}
	for h.NextBlock(1) {
		switch h.Val() {
		case "user_header":
			if !h.AllArgs(&cfg.UserHeader) {
				return nil, h.ArgErr()
			}
		case "roles_header":
			if !h.AllArgs(&cfg.RolesHeader) {
				return nil, h.ArgErr()
			}
		case "trusted_proxies":
			args := h.RemainingArgs()
			if len(args) == 0 {
				return nil, h.ArgErr()
			}
			cfg.TrustedProxies = append(cfg.TrustedProxies, args...)
		case "user_roles":
			if !h.NextArg() {
				return nil, h.ArgErr()
			}
			user := h.Val()
			roles := h.RemainingArgs()
			if len(roles) == 0 {
				return nil, h.ArgErr()
			}
			if cfg.UserRoles == nil {
				cfg.UserRoles = map[string][]string{}
			}
			cfg.UserRoles[user] = append(cfg.UserRoles[user], roles...)
		case "driver":
			if !h.AllArgs(&cfg.Driver) {
				return nil, h.ArgErr()
			}
		case "connstr":
			if !h.AllArgs(&cfg.Connstr) {
				return nil, h.ArgErr()
			}
		default:
			return nil, h.Errf("unknown authz provider option %q", h.Val())
		}
	}
	return json.Marshal(cfg)
}
