// Package caddyfile registers the flags plugin for Caddyfile use.
// Blank-import this package to enable `plugin flags <field> { }` blocks.
// Each line in the block is a key-value pair: `key value`.
package caddyfile

import (
	"encoding/json"

	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/infogulch/xtemplate/internal/caddyutil"
	_ "github.com/infogulch/xtemplate/plugins/dotflags"
)

func init() { caddyutil.RegisterBlockParser("xtemplate.plugins.flags", parse) }

func parse(h httpcaddyfile.Helper) (json.RawMessage, error) {
	values := map[string]string{}
	for h.NextBlock(1) {
		key := h.Val()
		var val string
		if !h.AllArgs(&val) {
			return nil, h.Errf("flag %q requires exactly one value", key)
		}
		values[key] = val
	}
	return json.Marshal(struct {
		Values map[string]string `json:"values"`
	}{values})
}
