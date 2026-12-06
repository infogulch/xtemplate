// Package caddyfile registers the fs plugin for Caddyfile use.
// Blank-import this package to enable `plugin fs <field> { }` blocks.
package caddyfile

import (
	"encoding/json"

	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/infogulch/xtemplate/internal/caddyutil"
	_ "github.com/infogulch/xtemplate/plugins/dotfs"
)

func init() { caddyutil.RegisterBlockParser("xtemplate.plugins.fs", parse) }

func parse(h httpcaddyfile.Helper) (json.RawMessage, error) {
	var path string
	var writable bool
	for h.NextBlock(1) {
		switch h.Val() {
		case "path":
			if !h.AllArgs(&path) {
				return nil, h.ArgErr()
			}
		case "writable":
			b, err := caddyutil.ParseBoolArg(h)
			if err != nil {
				return nil, err
			}
			writable = b
		default:
			return nil, h.Errf("unknown fs plugin option '%s'", h.Val())
		}
	}
	return json.Marshal(struct {
		Path     string `json:"path"`
		Writable bool   `json:"writable,omitempty"`
	}{path, writable})
}
