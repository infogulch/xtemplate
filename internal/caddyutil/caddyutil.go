// Package caddyutil provides shared Caddy module registration and argument
// parsing helpers for xtemplate's Caddyfile plugin and controller adapters.
package caddyutil

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
)

type blockParser struct {
	id    caddy.ModuleID
	parse func(httpcaddyfile.Helper) (json.RawMessage, error)
}

func (p blockParser) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  p.id,
		New: func() caddy.Module { return p },
	}
}

func (p blockParser) ParseCaddyfile(h httpcaddyfile.Helper) (json.RawMessage, error) {
	return p.parse(h)
}

// RegisterBlockParser registers a Caddy module under id that delegates
// ParseCaddyfile (satisfying caddy.CaddyfileBlockParser) to parse.
func RegisterBlockParser(id caddy.ModuleID, parse func(httpcaddyfile.Helper) (json.RawMessage, error)) {
	caddy.RegisterModule(blockParser{id: id, parse: parse})
}

// ParseBoolArg reads a single boolean argument from the current directive.
func ParseBoolArg(h httpcaddyfile.Helper) (bool, error) {
	var s string
	if !h.AllArgs(&s) {
		return false, h.ArgErr()
	}
	b, err := strconv.ParseBool(s)
	if err != nil {
		return false, h.Errf("arg must be bool, got %q: %v", s, err)
	}
	return b, nil
}

// ParseNonNegInt reads a single non-negative int argument.
func ParseNonNegInt(h httpcaddyfile.Helper, name string) (int, error) {
	var s string
	if !h.AllArgs(&s) {
		return 0, h.ArgErr()
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, h.Errf("%s must be a non-negative integer, got %q", name, s)
	}
	return n, nil
}

// ParseNonNegInt64 reads a single non-negative int64 argument.
func ParseNonNegInt64(h httpcaddyfile.Helper, name string) (int64, error) {
	var s string
	if !h.AllArgs(&s) {
		return 0, h.ArgErr()
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, h.Errf("%s must be a non-negative integer, got %q", name, s)
	}
	return n, nil
}

// ParseNonNegDuration reads a single non-negative Go duration string argument.
func ParseNonNegDuration(h httpcaddyfile.Helper, name string) (string, error) {
	var s string
	if !h.AllArgs(&s) {
		return "", h.ArgErr()
	}
	dur, err := time.ParseDuration(s)
	if err != nil || dur < 0 {
		return "", h.Errf("%s must be a non-negative duration (e.g. 30s), got %q", name, s)
	}
	return s, nil
}
