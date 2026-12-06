// Package caddyfile registers the sql plugin for Caddyfile use.
// Blank-import this package to enable `plugin sql <field> { }` blocks.
package caddyfile

import (
	"encoding/json"

	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/infogulch/xtemplate/internal/caddyutil"
	_ "github.com/infogulch/xtemplate/plugins/dotsql"
)

func init() { caddyutil.RegisterBlockParser("xtemplate.plugins.sql", parse) }

func parse(h httpcaddyfile.Helper) (json.RawMessage, error) {
	var driver, connstr string
	var maxOpen int
	for h.NextBlock(1) {
		switch h.Val() {
		case "driver":
			if !h.AllArgs(&driver) {
				return nil, h.ArgErr()
			}
		case "connstr":
			if !h.AllArgs(&connstr) {
				return nil, h.ArgErr()
			}
		case "max_open_conns":
			n, err := caddyutil.ParseNonNegInt(h, "max_open_conns")
			if err != nil {
				return nil, err
			}
			maxOpen = n
		default:
			return nil, h.Errf("unknown sql plugin option '%s'", h.Val())
		}
	}
	if driver == "" {
		return nil, h.Err("sql plugin: missing required option 'driver'")
	}
	if connstr == "" {
		return nil, h.Err("sql plugin: missing required option 'connstr'")
	}
	return json.Marshal(struct {
		Driver       string `json:"driver"`
		Connstr      string `json:"connstr"`
		MaxOpenConns int    `json:"max_open_conns,omitempty"`
	}{driver, connstr, maxOpen})
}
