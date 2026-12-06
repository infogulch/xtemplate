// Package caddyfile registers the smtp plugin for Caddyfile use.
// Blank-import this package to enable `plugin smtp <field> { }` blocks.
//
// Covered: host, port, username, password, auth, tls, from, helo,
// max_recipients, max_message_bytes, send_timeout.
package caddyfile

import (
	"encoding/json"
	"fmt"

	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/infogulch/xtemplate/internal/caddyutil"
	_ "github.com/infogulch/xtemplate/plugins/dotsmtp"
)

func init() { caddyutil.RegisterBlockParser("xtemplate.plugins.smtp", parse) }

func parse(h httpcaddyfile.Helper) (json.RawMessage, error) {
	// Local struct mirrors only the curated JSON subset of DotSMTPConfig.
	// SendTimeout is emitted as a duration string (e.g. "45s"); the target
	// field is xtemplate.Duration.
	type result struct {
		Host            string `json:"host,omitempty"`
		Port            int    `json:"port,omitempty"`
		Username        string `json:"username,omitempty"`
		Password        string `json:"password,omitempty"`
		Auth            string `json:"auth,omitempty"`
		TLS             string `json:"tls,omitempty"`
		Helo            string `json:"helo,omitempty"`
		From            string `json:"from,omitempty"`
		MaxRecipients   int    `json:"max_recipients,omitempty"`
		MaxMessageBytes int64  `json:"max_message_bytes,omitempty"`
		SendTimeout     string `json:"send_timeout,omitempty"`
	}

	cfg := &result{}
	stringFields := map[string]*string{
		"host":     &cfg.Host,
		"username": &cfg.Username,
		"password": &cfg.Password,
		"auth":     &cfg.Auth,
		"tls":      &cfg.TLS,
		"helo":     &cfg.Helo,
		"from":     &cfg.From,
	}
	for h.NextBlock(1) {
		key := h.Val()
		if dst, ok := stringFields[key]; ok {
			if !h.AllArgs(dst) {
				return nil, h.ArgErr()
			}
			continue
		}
		switch key {
		case "port":
			n, err := caddyutil.ParseNonNegInt(h, "port")
			if err != nil {
				return nil, err
			}
			if n > 65535 {
				return nil, h.Errf("port must be between 0 and 65535, got %d", n)
			}
			cfg.Port = n
		case "max_recipients":
			n, err := caddyutil.ParseNonNegInt(h, "max_recipients")
			if err != nil {
				return nil, err
			}
			cfg.MaxRecipients = n
		case "max_message_bytes":
			n, err := caddyutil.ParseNonNegInt64(h, "max_message_bytes")
			if err != nil {
				return nil, err
			}
			cfg.MaxMessageBytes = n
		case "send_timeout":
			s, err := caddyutil.ParseNonNegDuration(h, "send_timeout")
			if err != nil {
				return nil, err
			}
			cfg.SendTimeout = s
		default:
			return nil, h.Errf("unknown smtp plugin option '%s'", key)
		}
	}

	if cfg.Host == "" {
		return nil, h.Errf("smtp plugin requires a 'host' key")
	}
	if cfg.From == "" {
		return nil, h.Errf("smtp plugin requires a 'from' key")
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("smtp: marshal config: %w", err)
	}
	return out, nil
}
