// Package caddyfile registers the git controller Caddyfile parser.
package caddyfile

import (
	"encoding/json"

	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/infogulch/xtemplate/internal/caddyutil"

	_ "github.com/infogulch/xtemplate/controllers/git"
)

func init() { caddyutil.RegisterBlockParser("xtemplate.controllers.git", parse) }

func parse(h httpcaddyfile.Helper) (json.RawMessage, error) {
	var repo, ref, interval, path string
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
			s, err := caddyutil.ParseNonNegDuration(h, "interval")
			if err != nil {
				return nil, err
			}
			interval = s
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
