package xtemplate

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// PluginFactory constructs a fresh [Plugin] value. Sticky [Config.Plugins]
// hold factories so each Instance / Reload build materializes new plugins
// (matching JSON [resolvePlugins] + registry constructors).
type PluginFactory func() Plugin

// registry maps type-string → constructor.
// Written only in init(), read-only afterward.
// ponytail: init()-only writes; race-free by Go's init happens-before guarantee.
// Add a sync.RWMutex if runtime registration becomes supported.
var registry = map[string]PluginFactory{}

// RegisterPlugin makes a plugin type available to resolvePlugins. Call from init().
// Panics on duplicate registration (names the type in the message; the registering
// package is identified by the runtime's stack trace).
func RegisterPlugin(name string, ctor PluginFactory) {
	if name == "" {
		panic("xtemplate: plugin type name must not be empty")
	}
	if ctor == nil {
		panic(fmt.Sprintf("xtemplate: plugin type %q registered with nil constructor", name))
	}
	if _, exists := registry[name]; exists {
		panic(fmt.Sprintf("xtemplate: plugin type %q already registered", name))
	}
	registry[name] = ctor
}

// resolvePlugins decodes each raw JSON entry by peeking its "type" field,
// looking up the constructor, and re-decoding into the concrete type with
// unknown fields rejected so misspelled config keys fail closed.
func resolvePlugins(raw []json.RawMessage) ([]Plugin, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]Plugin, 0, len(raw))
	for _, msg := range raw {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(msg, &fields); err != nil {
			return nil, fmt.Errorf("xtemplate: failed to read plugin type: %w", err)
		}
		var probeType string
		if rawType, ok := fields["type"]; ok {
			if err := json.Unmarshal(rawType, &probeType); err != nil {
				return nil, fmt.Errorf("xtemplate: failed to read plugin type: %w", err)
			}
		}
		ctor, ok := registry[probeType]
		if !ok {
			switch probeType {
			case "sql", "fs", "flags", "nats", "smtp", "bus", "authz":
				return nil, fmt.Errorf("xtemplate: unknown plugin type %q; add it by importing github.com/infogulch/xtemplate/plugins/dot%s", probeType, probeType)
			default:
				return nil, fmt.Errorf("xtemplate: unknown plugin type %q; ensure the plugin package that registers type %q is imported", probeType, probeType)
			}
		}
		delete(fields, "type")
		cleaned, err := json.Marshal(fields)
		if err != nil {
			return nil, fmt.Errorf("xtemplate: failed to prepare plugin %q config: %w", probeType, err)
		}
		p := ctor()
		dec := json.NewDecoder(bytes.NewReader(cleaned))
		dec.DisallowUnknownFields()
		if err := dec.Decode(p); err != nil {
			return nil, fmt.Errorf("xtemplate: failed to decode plugin %q config: %w", probeType, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// materializeFactories invokes each sticky Go [PluginFactory] for one Instance
// build. Rejects a nil factory or a factory that returns nil.
func materializeFactories(fs []PluginFactory) ([]Plugin, error) {
	if len(fs) == 0 {
		return nil, nil
	}
	out := make([]Plugin, 0, len(fs))
	for i, f := range fs {
		if f == nil {
			return nil, fmt.Errorf("xtemplate: nil plugin factory at index %d", i)
		}
		p := f()
		if p == nil {
			return nil, fmt.Errorf("xtemplate: plugin factory at index %d returned nil", i)
		}
		out = append(out, p)
	}
	return out, nil
}
