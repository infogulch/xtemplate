// xtemplate extends Go's html/template to be capable enough to define an entire
// server-side application with a directory of Go templates.
package xtemplate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"slices"

	"github.com/spf13/afero"
)

func New() (c *Config) {
	c = &Config{}
	c.SetDefaults()
	return
}

type Config struct {
	// Controller is the optional Controller (JSON key "controller").
	// Resolved from ControllerRaw automatically by Server / app.LoadConfig.
	// Instance requires TemplateFS instead and rejects Controller / ControllerRaw.
	Controller Controller `json:"-" arg:"-"`

	// ControllerRaw is the JSON "controller" object before resolution.
	ControllerRaw json.RawMessage `json:"controller,omitempty" arg:"-"`

	// TemplateFS is the private build-root FS (not JSON). Sticky after controller
	// Init or WithTemplateFS/Dir; also the per-Reload root when set via options.
	TemplateFS afero.Fs `json:"-" arg:"-"`

	// File extension to search for to find template files. Default `.html`.
	TemplateExtension string `json:"template_extension,omitempty" arg:"--template-ext" default:".html" help:"file extension for template files"`

	// Whether html templates are minified at load time. Default `false`.
	//
	// This is a *bool to distinguish unset (nil) from explicitly set.
	Minify *bool `json:"minify,omitempty" arg:"-m,--minify" default:"false" help:"minify HTML templates at load time"`

	CrossOrigin CrossOriginConfig `json:"crossorigin" arg:"-"`

	PluginsRaw []json.RawMessage `json:"plugins,omitempty" arg:"-"`
	// Plugins holds factories that produce a fresh [Plugin] per Instance
	// build / Reload (same isolation as JSON PluginsRaw → resolvePlugins).
	Plugins []PluginFactory `json:"-" arg:"-"`

	// Encodings to pre-compress static files into at load time. Supported values:
	// "gzip", "zstd", "br". Default empty (no pre-compression).
	Precompress []string `json:"precompress,omitempty" arg:"--precompress,separate" help:"static asset encodings to pre-compress (gzip, zstd, br)"`

	// Left template action delimiter. Default `{{`.
	LDelim string `json:"left,omitempty" arg:"--ldelim" default:"{{" help:"left template action delimiter"`

	// Right template action delimiter. Default `}}`.
	RDelim string `json:"right,omitempty" arg:"--rdelim" default:"}}" help:"right template action delimiter"`

	// Additional functions to add to the template execution context.
	FuncMaps []template.FuncMap `json:"-" arg:"-"`

	// Peer HTTP handlers registered on the instance ServeMux next to template
	// and static routes. Use this to embed existing handlers (APIs, webhooks,
	// health checks) under the same ServeMux as the template app. Errors if the
	// pattern conflicts with another route registered by the template root.
	//
	// Each entry is a sibling route on the mux (net/http.ServeMux pattern).
	// Re-registered when a new instance is built, so they survive reloads.
	Handlers []Route `json:"-" arg:"-"`

	// The instance context that is threaded through plugins and can
	// cancel the server. Defaults to `context.Background()`.
	Ctx context.Context `json:"-" arg:"-"`

	// The default logger. Defaults to `slog.Default()`.
	Logger *slog.Logger `json:"-" arg:"-"`

	// onClose callbacks for the next Instance built from this config.
	// See [WithOnClose]. Not JSON. Each Instance takes a reslice at build time.
	onClose []func() error
}

// Route pairs a ServeMux pattern with an http.Handler.
type Route struct {
	// Pattern uses net/http.ServeMux syntax (e.g. "POST /foo/{bar}").
	Pattern string
	Handler http.Handler
}

type CrossOriginConfig struct {
	Disabled               bool     `json:"disabled"`
	TrustedOrigins         []string `json:"trusted_origins"`
	InsecureBypassPatterns []string `json:"insecure_bypass_patterns"`
}

// SetDefaults fills unset fields. Does not choose a Controller or clone slices.
func (config *Config) SetDefaults() *Config {
	if config.TemplateExtension == "" {
		config.TemplateExtension = ".html"
	}

	if config.LDelim == "" {
		config.LDelim = "{{"
	}

	if config.RDelim == "" {
		config.RDelim = "}}"
	}

	if config.Logger == nil {
		config.Logger = slog.Default()
	}

	if config.Ctx == nil {
		config.Ctx = context.Background()
	}

	if config.Minify == nil {
		defaultMinify := false
		config.Minify = &defaultMinify
	}

	return config
}

// cloneSlices replaces every append-owned slice with a copy so later Options
// or builds cannot mutate the caller's (or sticky Server's) backing arrays.
// Maps inside FuncMaps are cloned; PluginFactory funcs and Handler refs are
// not deep-copied (factories are invoked per build to produce fresh Plugins).
func (c *Config) cloneSlices() {
	c.ControllerRaw = slices.Clone(c.ControllerRaw)
	if c.PluginsRaw != nil {
		out := make([]json.RawMessage, len(c.PluginsRaw))
		for i, raw := range c.PluginsRaw {
			out[i] = slices.Clone(raw)
		}
		c.PluginsRaw = out
	}
	c.Plugins = slices.Clone(c.Plugins)
	c.Precompress = slices.Clone(c.Precompress)
	if c.FuncMaps != nil {
		out := make([]template.FuncMap, len(c.FuncMaps))
		for i, fm := range c.FuncMaps {
			out[i] = maps.Clone(fm)
		}
		c.FuncMaps = out
	}
	c.Handlers = slices.Clone(c.Handlers)
	c.onClose = slices.Clone(c.onClose)
	c.CrossOrigin.TrustedOrigins = slices.Clone(c.CrossOrigin.TrustedOrigins)
	c.CrossOrigin.InsecureBypassPatterns = slices.Clone(c.CrossOrigin.InsecureBypassPatterns)
}

type Option func(*Config) error

// Options applies the given options to the Config, returning the updated Config
// and all joined errors. Nil options are ignored.
func (c *Config) Options(options ...Option) (*Config, error) {
	var errs error
	for _, o := range options {
		if o == nil {
			continue
		}
		if err := o(c); err != nil {
			errs = errors.Join(errs, fmt.Errorf("failed to apply xtemplate config option: %w", err))
		}
	}
	return c, errs
}

// WithController sets the Controller. Rejected when building an Instance / Reload.
func WithController(s Controller) Option {
	return func(c *Config) error {
		if s == nil {
			return fmt.Errorf("nil controller")
		}
		c.Controller = s
		return nil
	}
}

// WithTemplateFS sets the private build-root FS for the next Instance.
func WithTemplateFS(afs afero.Fs) Option {
	return func(c *Config) error {
		if afs == nil {
			return fmt.Errorf("nil fs")
		}
		c.TemplateFS = afs
		return nil
	}
}

// WithFS sets the private build-root FS from a standard library [io/fs.FS]
// (such as an [embed.FS] sub-tree) without requiring callers to import afero.
func WithFS(fsys fs.FS) Option {
	return func(c *Config) error {
		if fsys == nil {
			return fmt.Errorf("nil fs")
		}
		c.TemplateFS = afero.FromIOFS{FS: fsys}
		return nil
	}
}

// WithTemplateDir sets the private build-root FS to an OS directory.
func WithTemplateDir(dir string) Option {
	return func(c *Config) error {
		if dir == "" {
			return fmt.Errorf("empty template dir")
		}
		c.TemplateFS = afero.NewBasePathFs(afero.NewOsFs(), dir)
		return nil
	}
}

func WithLogger(logger *slog.Logger) Option {
	return func(c *Config) error {
		if logger == nil {
			return fmt.Errorf("nil logger")
		}
		c.Logger = logger
		return nil
	}
}

func WithFuncMaps(fm ...template.FuncMap) Option {
	return func(c *Config) error {
		c.FuncMaps = append(c.FuncMaps, fm...)
		return nil
	}
}

// WithHandler mounts h at pattern on the instance ServeMux (net/http.ServeMux
// syntax, e.g. "POST /api/{id}" or "GET /healthz"). Appends to Config.Handlers.
//
// Intended for embedding foreign handlers (API, webhooks, probes) as peer
// routes beside templates and static files.
func WithHandler(pattern string, h http.Handler) Option {
	return func(c *Config) error {
		if h == nil {
			return fmt.Errorf("nil handler for pattern %q", pattern)
		}
		c.Handlers = append(c.Handlers, Route{pattern, h})
		return nil
	}
}

// WithPlugin appends a factory that produces a plugin on each Instance
// build. The factory must not return nil. Rejects a nil factory.
func WithPlugin(f PluginFactory) Option {
	return func(c *Config) error {
		if f == nil {
			return fmt.Errorf("nil plugin factory")
		}
		c.Plugins = append(c.Plugins, f)
		return nil
	}
}

// WithOnClose registers fn to run when the [Instance] built with this option
// is [Instance.Close]d (reload retire or stop). Multiple callbacks append; they
// run after plugin [Closer]s, reverse registration order. Nil fns ignored.
//
// Per instance, not once per Server: on the sticky base, fn runs for every
// retired instance. Use sync.Once for process-wide cleanup, or pass WithOnClose
// only on the Reload that owns a per-build resource (e.g. a temp clone dir).
func WithOnClose(fn func() error) Option {
	return func(c *Config) error {
		if fn == nil {
			return nil
		}
		c.onClose = append(c.onClose, fn)
		return nil
	}
}

func WithContext(ctx context.Context) Option {
	return func(c *Config) error {
		if ctx == nil {
			return fmt.Errorf("nil context")
		}
		c.Ctx = ctx
		return nil
	}
}

func WithMinify(minify bool) Option {
	return func(c *Config) error {
		c.Minify = &minify
		return nil
	}
}
