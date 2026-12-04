// Package caddyfile registers the git controller Caddyfile parser.
package caddyfile

import (
	"encoding/json"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	xtc "github.com/infogulch/xtemplate/caddy"

	_ "github.com/infogulch/xtemplate/controllers/git"
)

func init() {
	caddy.RegisterModule(gitCaddyfile{})
}

type gitCaddyfile struct{}

func (gitCaddyfile) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "xtemplate.controllers.git",
		New: func() caddy.Module { return new(gitCaddyfile) },
	}
}

var _ xtc.CaddyfileBlockParser = (*gitCaddyfile)(nil)

func (gitCaddyfile) ParseCaddyfile(h httpcaddyfile.Helper) (json.RawMessage, error) {
	var (
		repo, ref, interval, path string
	)
	for h.NextBlock(1) {
		switch h.Val() {
		case "repo":
			if !h.AllArgs(&repo) {
				return nil, h.ArgErr()
			}
		case "ref":
			if !h.AllArgs(&ref) {
				return nil, h.ArgErr()
			}
		case "interval":
			if !h.AllArgs(&interval) {
				return nil, h.ArgErr()
			}
			dur, err := time.ParseDuration(interval)
			if err != nil || dur < 0 {
				return nil, h.Errf("interval must be a non-negative duration, got %q", interval)
			}
		case "path":
			if !h.AllArgs(&path) {
				return nil, h.ArgErr()
			}
		default:
			return nil, h.Errf("unknown git controller option '%s'", h.Val())
		}
	}
	return json.Marshal(struct {
		Repo     string `json:"repo,omitempty"`
		Ref      string `json:"ref,omitempty"`
		Interval string `json:"interval,omitempty"`
		Path     string `json:"path,omitempty"`
	}{repo, ref, interval, path})
}
