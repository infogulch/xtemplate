// Package caddyfile registers the watchfs controller Caddyfile parser.
package caddyfile

import (
	"encoding/json"

	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/infogulch/xtemplate/internal/caddyutil"

	_ "github.com/infogulch/xtemplate/controllers/watchfs"
)

func init() { caddyutil.RegisterBlockParser("xtemplate.controllers.watchfs", parse) }

func parse(h httpcaddyfile.Helper) (json.RawMessage, error) {
	var (
		path     string
		debounce string
		watch    []string
	)
	for h.NextBlock(1) {
		switch h.Val() {
		case "path":
			if !h.AllArgs(&path) {
				return nil, h.ArgErr()
			}
		case "debounce":
			s, err := caddyutil.ParseNonNegDuration(h, "debounce")
			if err != nil {
				return nil, err
			}
			debounce = s
		case "watch_dirs", "watch":
			args := h.RemainingArgs()
			if len(args) == 0 {
				return nil, h.ArgErr()
			}
			watch = append(watch, args...)
		default:
			return nil, h.Errf("unknown watchfs controller option '%s'", h.Val())
		}
	}
	return json.Marshal(struct {
		Path      string   `json:"path,omitempty"`
		Debounce  string   `json:"debounce,omitempty"`
		WatchDirs []string `json:"watch_dirs,omitempty"`
	}{path, debounce, watch})
}
