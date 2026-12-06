package caddy

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/infogulch/xtemplate"
	"go.uber.org/zap/exp/zapslog"
)

func init() {
	caddy.RegisterModule(Module{})
}

// CaddyModule returns the Caddy module information.
func (Module) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.xtemplate",
		New: func() caddy.Module { return new(Module) },
	}
}

type Module struct {
	xtemplate.Config

	FuncsModules []string `json:"funcs_modules,omitempty"`

	handler        *xtemplate.Server
	cancel         func()
	funcsProviders []FuncsProvider
}

// Validate ensures t has a valid configuration. Implements caddy.Validator.
func (m *Module) Validate() error {
	_, err := resolveFuncsModules(m.FuncsModules)
	return err
}

// Provision implements caddy.Provisioner.
func (m *Module) Provision(ctx caddy.Context) error {
	log := slog.New(zapslog.NewHandler(ctx.Logger().Core())).WithGroup("xtemplate-caddy")

	m.Logger = log
	m.SetDefaults()
	m.Ctx, m.cancel = context.WithCancel(ctx.Context)

	var fps []FuncsProvider
	provisioned := false
	ok := false
	defer func() {
		if ok {
			return
		}
		if provisioned {
			_ = cleanupFuncsModules(fps)
		}
		m.cancel()
	}()

	var err error
	if fps, err = resolveFuncsModules(m.FuncsModules); err != nil {
		return err
	}
	funcMaps, err := provisionFuncsModules(ctx, fps)
	if err != nil {
		return err
	}
	provisioned = true
	if len(funcMaps) > 0 {
		if _, err = m.Options(xtemplate.WithFuncMaps(funcMaps...)); err != nil {
			return err
		}
	}
	server, err := m.Server()
	if err != nil {
		return err
	}
	m.funcsProviders = fps
	m.handler = server
	ok = true
	return nil
}

func (m *Module) ServeHTTP(w http.ResponseWriter, r *http.Request, _ caddyhttp.Handler) error {
	m.handler.ServeHTTP(w, r)
	return nil
}

// Cleanup discards resources held by t. Implements caddy.CleanerUpper.
// Drains and shuts down the xtemplate Server so in-flight requests and
// instance plugins tear down cleanly even though Caddy never calls Serve.
func (m *Module) Cleanup() error {
	var err error
	if m.handler != nil {
		drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = errors.Join(err, m.handler.Shutdown(drainCtx))
		cancel()
	}
	if m.cancel != nil {
		m.cancel()
	}
	if len(m.funcsProviders) > 0 {
		err = errors.Join(err, cleanupFuncsModules(m.funcsProviders))
		m.funcsProviders = nil
	}
	return err
}

// Interface guards
var (
	_ caddy.Validator             = (*Module)(nil)
	_ caddy.Provisioner           = (*Module)(nil)
	_ caddyhttp.MiddlewareHandler = (*Module)(nil)
	_ caddy.CleanerUpper          = (*Module)(nil)
)
