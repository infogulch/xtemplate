package caddy

import (
	"encoding/json"
	"fmt"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
)

// CaddyfileBlockParser is implemented by Caddy modules in the
// "xtemplate.plugins.*" and "xtemplate.controllers.*" namespaces that want to
// expose Caddyfile block syntax. ParseCaddyfile must return a JSON object
// containing only the type-specific fields. Reserved keys are injected by the
// dispatch (plugins: "type", plus "name" when a field name argument is given;
// controllers: "type").
type CaddyfileBlockParser interface {
	ParseCaddyfile(h httpcaddyfile.Helper) (json.RawMessage, error)
}

// injectReserved unmarshals parser JSON, rejects any key present in inject,
// then injects those keys and re-marshals.
func injectReserved(raw json.RawMessage, inject map[string]any) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parser returned invalid JSON: %w", err)
	}
	for k := range inject {
		if _, ok := m[k]; ok {
			return nil, fmt.Errorf("parser must not emit a %q key; it is injected by the dispatch", k)
		}
	}
	for k, v := range inject {
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		m[k] = b
	}
	return json.Marshal(m)
}

func dispatchBlock(h httpcaddyfile.Helper, kind, typeName, moduleID, missingHint string, inject map[string]any) (json.RawMessage, error) {
	mi, err := caddy.GetModule(moduleID)
	if err != nil {
		return nil, h.Errf("%s type %q is not available in this build; %s", kind, typeName, missingHint)
	}
	parser, ok := mi.New().(CaddyfileBlockParser)
	if !ok {
		return nil, h.Errf("module %s does not implement CaddyfileBlockParser", moduleID)
	}
	raw, err := parser.ParseCaddyfile(h)
	if err != nil {
		return nil, err
	}
	final, err := injectReserved(raw, inject)
	if err != nil {
		return nil, h.Errf("%s %s: %v", kind, typeName, err)
	}
	return final, nil
}

// parsePluginBlock handles a `plugin <type> [<field>] { }` block inside
// parseCaddyfile. It looks up the named Caddy module, asserts CaddyfileBlockParser,
// calls ParseCaddyfile, injects "type" (and "name" when <field> is given), and
// appends to PluginsRaw.
func parsePluginBlock(h httpcaddyfile.Helper, t *Module) error {
	if !h.NextArg() {
		return h.Errf("plugin requires a type")
	}
	typeName := h.Val()

	var fieldName string
	if h.NextArg() {
		fieldName = h.Val()
		if h.NextArg() {
			return h.ArgErr()
		}
	}

	inject := map[string]any{"type": typeName}
	if fieldName != "" {
		inject["name"] = fieldName
	}
	hint := fmt.Sprintf("add it with --with github.com/infogulch/xtemplate/plugins/dot%s/caddyfile", typeName)
	final, err := dispatchBlock(h, "plugin", typeName, "xtemplate.plugins."+typeName, hint, inject)
	if err != nil {
		return err
	}
	t.PluginsRaw = append(t.PluginsRaw, final)
	return nil
}

// parseControllerBlock handles a `controller <type> { }` block inside parseCaddyfile.
// It looks up xtemplate.controllers.<type>, asserts CaddyfileBlockParser, injects
// "type", and sets ControllerRaw (one controller per module).
func parseControllerBlock(h httpcaddyfile.Helper, t *Module) error {
	if !h.NextArg() {
		return h.Errf("controller requires a type")
	}
	typeName := h.Val()
	if h.NextArg() {
		return h.ArgErr()
	}
	if len(t.ControllerRaw) > 0 {
		return h.Errf("only one controller block is allowed")
	}

	hint := fmt.Sprintf("add it with --with github.com/infogulch/xtemplate/controllers/%s/caddyfile (built-in os is in xtemplate/caddy)", typeName)
	final, err := dispatchBlock(h, "controller", typeName, "xtemplate.controllers."+typeName, hint, map[string]any{"type": typeName})
	if err != nil {
		return err
	}
	t.ControllerRaw = final
	return nil
}
