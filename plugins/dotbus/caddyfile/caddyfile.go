// Package caddyfile registers the bus plugin for Caddyfile use.
// Blank-import this package to enable `plugin bus <field> { }` blocks.
//
// Covered: buffer.
package caddyfile

import (
	"encoding/json"

	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/infogulch/xtemplate/internal/caddyutil"
	_ "github.com/infogulch/xtemplate/plugins/dotbus"
)

func init() { caddyutil.RegisterBlockParser("xtemplate.plugins.bus", parse) }

func parse(h httpcaddyfile.Helper) (json.RawMessage, error) {
	type result struct {
		Buffer int `json:"buffer,omitempty"`
	}
	cfg := &result{}
	for h.NextBlock(1) {
		switch h.Val() {
		case "buffer":
			n, err := caddyutil.ParseNonNegInt(h, "buffer")
			if err != nil {
				return nil, err
			}
			cfg.Buffer = n
		default:
			return nil, h.Errf("unknown bus plugin option '%s'", h.Val())
		}
	}
	return json.Marshal(cfg)
}
