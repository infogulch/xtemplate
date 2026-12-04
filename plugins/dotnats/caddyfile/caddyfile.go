// Package caddyfile registers the nats dot-provider for Caddyfile use.
// Blank-import this package to enable `provider nats <field> { }` blocks.
//
// Covered: conn_options { url }.
// JetStream options are Go-API-only (no JSON representation) and are not covered.
package caddyfile

import (
	"encoding/json"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	xtc "github.com/infogulch/xtemplate/caddy"
	_ "github.com/infogulch/xtemplate/plugins/dotnats"
)

type natsCaddyfile struct{}

func init() { caddy.RegisterModule(natsCaddyfile{}) }

func (natsCaddyfile) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "xtemplate.plugins.nats",
		New: func() caddy.Module { return new(natsCaddyfile) },
	}
}

var _ xtc.CaddyfileBlockParser = (*natsCaddyfile)(nil)

func (natsCaddyfile) ParseCaddyfile(h httpcaddyfile.Helper) (json.RawMessage, error) {
	type connOptions struct {
		// nats.Options.Url has no json tag, so the key is the field name "Url".
		Url string `json:"Url,omitempty"`
	}
	type result struct {
		ConnOptions *connOptions `json:"conn_options,omitempty"`
	}

	cfg := &result{}
	for h.NextBlock(1) {
		switch h.Val() {
		case "conn_options":
			if h.NextArg() {
				return nil, h.ArgErr()
			}
			if cfg.ConnOptions != nil {
				return nil, h.Err("duplicate conn_options block")
			}
			cfg.ConnOptions = &connOptions{}
			for h.NextBlock(2) {
				switch h.Val() {
				case "url":
					if !h.AllArgs(&cfg.ConnOptions.Url) {
						return nil, h.ArgErr()
					}
				default:
					return nil, h.Errf("unknown conn_options option '%s'", h.Val())
				}
			}
			if cfg.ConnOptions.Url == "" {
				return nil, h.Err("conn_options requires a 'url' option")
			}
		default:
			return nil, h.Errf("unknown nats provider option '%s'", h.Val())
		}
	}
	return json.Marshal(cfg)
}
