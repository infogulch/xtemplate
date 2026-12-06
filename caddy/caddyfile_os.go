package caddy

import (
	"encoding/json"

	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/infogulch/xtemplate/internal/caddyutil"
)

func init() {
	caddyutil.RegisterBlockParser("xtemplate.controllers.os", parseOSCaddyfile)
}

func parseOSCaddyfile(h httpcaddyfile.Helper) (json.RawMessage, error) {
	var path string
	for h.NextBlock(1) {
		switch h.Val() {
		case "path":
			if !h.AllArgs(&path) {
				return nil, h.ArgErr()
			}
		default:
			return nil, h.Errf("unknown os controller option '%s'", h.Val())
		}
	}
	return json.Marshal(struct {
		Path string `json:"path,omitempty"`
	}{path})
}
