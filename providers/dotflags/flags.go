package dotflags

import (
	"fmt"
	"net/http"

	"github.com/infogulch/xtemplate"
)

func init() {
	xtemplate.RegisterProvider("flags", func() xtemplate.Provider { return &DotFlagsConfig{} })
}

// DotFlags provides template access to a static key/value map.
type DotFlags struct {
	m map[string]string
}

// Value returns the string value configured for key, or "" if unset.
func (d DotFlags) Value(key string) string {
	return d.m[key]
}

// WithFlags creates an [xtemplate.Option] that adds a flags dot provider to
// the config. cfg is copied by value when WithFlags is called; each build
// gets a fresh [DotFlagsConfig].
func WithFlags(cfg DotFlagsConfig) xtemplate.Option {
	return func(c *xtemplate.Config) error {
		if cfg.Values == nil {
			return fmt.Errorf("dotflags: provider %q requires non-nil Values map", cfg.Name)
		}
		return xtemplate.WithProvider(func() xtemplate.Provider {
			cp := cfg
			return &cp
		})(c)
	}
}

// DotFlagsConfig configures an xtemplate dot field to expose a static
// key/value map to templates.
type DotFlagsConfig struct {
	Name   string            `json:"name"`
	Values map[string]string `json:"values"`
}

var _ xtemplate.DotProvider = &DotFlagsConfig{}

func (d *DotFlagsConfig) FieldName() string { return d.Name }
func (d *DotFlagsConfig) Prototype() any    { return DotFlags{} }
func (d *DotFlagsConfig) Value(http.ResponseWriter, *http.Request) (any, error) {
	return DotFlags{d.Values}, nil
}
