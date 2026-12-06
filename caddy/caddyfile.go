package caddy

import (
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/internal/caddyutil"
)

func init() {
	httpcaddyfile.RegisterHandlerDirective("xtemplate", parseCaddyfile)
	httpcaddyfile.RegisterDirectiveOrder("xtemplate", httpcaddyfile.Before, "file_server")
}

// parseCaddyfile sets up the handler from Caddyfile tokens.
// Omitted controller uses DefaultControllerType.
func parseCaddyfile(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
	t := &Module{
		Config: *xtemplate.New(),
	}

	for h.Next() {
		if h.NextArg() {
			return nil, h.ArgErr()
		}
		for h.NextBlock(0) {
			switch h.Val() {
			case "template_extension":
				if !h.AllArgs(&t.TemplateExtension) {
					return nil, h.ArgErr()
				}
			case "delimiters":
				if !h.AllArgs(&t.LDelim, &t.RDelim) {
					return nil, h.ArgErr()
				}
			case "minify":
				b, err := caddyutil.ParseBoolArg(h)
				if err != nil {
					return nil, err
				}
				t.Minify = &b
			case "precompress":
				args := h.RemainingArgs()
				if len(args) == 0 {
					return nil, h.ArgErr()
				}
				for _, enc := range args {
					switch enc {
					case "gzip", "zstd", "br":
						t.Precompress = append(t.Precompress, enc)
					default:
						return nil, h.Errf("unknown precompress encoding %q; want gzip, zstd, or br", enc)
					}
				}
			case "crossorigin":
				if err := parseCrossOrigin(h, &t.CrossOrigin); err != nil {
					return nil, err
				}
			case "plugin":
				if err := parsePluginBlock(h, t); err != nil {
					return nil, err
				}
			case "controller":
				if err := parseControllerBlock(h, t); err != nil {
					return nil, err
				}
			default:
				return nil, h.Errf("unknown config option")
			}
		}
	}
	return t, nil
}

// parseCrossOrigin parses the `crossorigin` block into a CrossOriginConfig.
func parseCrossOrigin(h httpcaddyfile.Helper, cors *xtemplate.CrossOriginConfig) error {
	if h.NextArg() {
		return h.ArgErr()
	}
	for h.NextBlock(1) {
		switch h.Val() {
		case "disabled":
			b, err := caddyutil.ParseBoolArg(h)
			if err != nil {
				return err
			}
			cors.Disabled = b
		case "trusted_origins":
			args := h.RemainingArgs()
			if len(args) == 0 {
				return h.ArgErr()
			}
			cors.TrustedOrigins = append(cors.TrustedOrigins, args...)
		case "insecure_bypass_patterns":
			args := h.RemainingArgs()
			if len(args) == 0 {
				return h.ArgErr()
			}
			cors.InsecureBypassPatterns = append(cors.InsecureBypassPatterns, args...)
		default:
			return h.Errf("unknown crossorigin option '%s'", h.Val())
		}
	}
	return nil
}
