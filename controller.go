package xtemplate

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/infogulch/xtemplate/internal/ctrlhook"
)

func init() {
	ctrlhook.Register(func(raw any, preferType string) (string, error) {
		return raw.(*Config).materializeController(preferType)
	})
}

// Controller is attached once per Server by [Config.Server]:
//
//   - Init returns sticky [Option]s for the base config (no Server methods).
//   - Start may drive reloads via server.Reload (safe to call synchronously).
//
// Built-in: os. Optional: controllers/watchfs, controllers/git.
type Controller interface {
	Init(ctx context.Context, log *slog.Logger) (sticky []Option, err error)
	Start(server *Server) error
}

// DefaultControllerType names the controller type instantiated when a [Config]
// sets neither Controller, ControllerRaw, nor TemplateFS.
//
// Core defaults to "os" so embedding libraries have no background watchers by
// default. Product composition roots (such as cmd/xtemplate, caddy/standard, or
// custom binaries built with app.Main) reassign this during startup (in init or
// main, before constructing a Server or calling app.LoadConfig) to select a
// different product default such as "watchfs" or a custom controller. Controller
// packages themselves must only call [RegisterController] and never mutate
// DefaultControllerType.
var DefaultControllerType = "os"

// controllerRegistry maps type-string → constructor.
// Written only in init(), read-only afterward.
var controllerRegistry = map[string]func() Controller{}

// RegisterController makes a controller type available for JSON ("controller")
// and CLI (--controller-type) resolution.
// Call from init(). Panics on empty name, nil constructor, or duplicate registration.
func RegisterController(name string, ctor func() Controller) {
	if name == "" {
		panic("xtemplate: controller type name must not be empty")
	}
	if ctor == nil {
		panic(fmt.Sprintf("xtemplate: controller type %q registered with nil constructor", name))
	}
	if _, exists := controllerRegistry[name]; exists {
		panic(fmt.Sprintf("xtemplate: controller type %q already registered", name))
	}
	controllerRegistry[name] = ctor
}

// RegisteredControllerTypes returns sorted registered controller type names.
func RegisteredControllerTypes() []string {
	return slices.Sorted(maps.Keys(controllerRegistry))
}

// unknownControllerType returns a registry-miss error with import hints for known names.
func unknownControllerType(name string) error {
	switch name {
	case "os":
		return fmt.Errorf("xtemplate: unknown controller type %q; built-in controllers should be registered by the core package", name)
	case "watchfs", "git":
		return fmt.Errorf("xtemplate: unknown controller type %q; add it by importing github.com/infogulch/xtemplate/controllers/%s", name, name)
	default:
		return fmt.Errorf("xtemplate: unknown controller type %q; ensure the controller package that registers type %q is imported", name, name)
	}
}

// newController returns a new zero-value Controller for a registered type name.
func newController(name string) (Controller, error) {
	ctor, ok := controllerRegistry[name]
	if !ok {
		return nil, unknownControllerType(name)
	}
	return ctor(), nil
}

// controllerTypeFromRaw peeks the "type" field of a controller JSON object.
// Empty raw returns ("", nil).
func controllerTypeFromRaw(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var probe struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return "", fmt.Errorf("xtemplate: failed to read controller type: %w", err)
	}
	return probe.Type, nil
}

// resolveController decodes raw JSON by peeking its "type" field, looking up the
// constructor, and re-decoding into the concrete type with unknown fields
// rejected so misspelled config keys fail closed.
func resolveController(raw json.RawMessage) (Controller, error) {
	typ, cleaned, err := splitJSONType(raw, "controller")
	if err != nil {
		return nil, err
	}
	if typ == "" {
		return nil, fmt.Errorf("xtemplate: controller JSON missing \"type\" field")
	}
	s, err := newController(typ)
	if err != nil {
		return nil, err
	}
	if err := decodeStrictJSON(cleaned, s); err != nil {
		return nil, fmt.Errorf("xtemplate: failed to decode controller %q config: %w", typ, err)
	}
	return s, nil
}

// materializeController ensures c.Controller is set and c.ControllerRaw is nil.
// The returned string is the selected type name when known (from Raw, preferType,
// or DefaultControllerType). Empty when Controller was already set (name unknown).
//
// If Controller is already non-nil, only clears ControllerRaw.
// If ControllerRaw is set:
//   - When preferType is empty (library/Server), always decode Raw.
//   - When preferType is non-empty (CLI effective type), decode Raw only if its
//     type is empty or equals preferType; otherwise discard Raw (CLI type wins).
//     An empty raw type still attempts decode so resolveController reports
//     "missing type".
// If still no Controller, creates newController(preferType), or
// DefaultControllerType when preferType is empty.
func (c *Config) materializeController(preferType string) (string, error) {
	if c.Controller != nil {
		c.ControllerRaw = nil
		return "", nil
	}

	if len(c.ControllerRaw) > 0 {
		rawType, err := controllerTypeFromRaw(c.ControllerRaw)
		if err != nil {
			return "", err
		}
		useRaw := preferType == "" || rawType == "" || rawType == preferType
		if useRaw {
			ctrl, err := resolveController(c.ControllerRaw)
			if err != nil {
				return "", err
			}
			c.Controller = ctrl
			c.ControllerRaw = nil
			return rawType, nil
		}
		c.ControllerRaw = nil
	}

	name := preferType
	if name == "" {
		name = DefaultControllerType
	}
	ctrl, err := newController(name)
	if err != nil {
		return "", err
	}
	c.Controller = ctrl
	return name, nil
}
