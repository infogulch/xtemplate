package xtemplate_caddy

import (
	"context"
	"encoding/json"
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
	caddy.RegisterModule(XTemplateModule{})
}

// CaddyModule returns the Caddy module information.
func (XTemplateModule) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.xtemplate",
		New: func() caddy.Module { return new(XTemplateModule) },
	}
}

type XTemplateModule struct {
	xtemplate.Config

	FuncsModules []string `json:"funcs_modules,omitempty"`

	handler        *xtemplate.Server
	cancel         func()
	funcsProviders []FuncsProvider
}

// UnmarshalJSON applies the ban-list then unmarshals. Uses a method-less Config
// alias so embedded UnmarshalJSON does not swallow module-only fields (funcs_modules).
func (m *XTemplateModule) UnmarshalJSON(data []byte) error {
	if err := xtemplate.CheckLegacyTemplateKeys(data); err != nil {
		return err
	}
	type plainConfig xtemplate.Config
	type moduleAlias struct {
		plainConfig
		FuncsModules []string `json:"funcs_modules,omitempty"`
	}
	var a moduleAlias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	m.Config = xtemplate.Config(a.plainConfig)
	m.FuncsModules = a.FuncsModules
	return nil
}

// Validate ensures t has a valid configuration. Implements caddy.Validator.
func (m *XTemplateModule) Validate() error {
	_, err := resolveFuncsModules(m.FuncsModules)
	return err
}

// Provision implements caddy.Provisioner.
func (m *XTemplateModule) Provision(ctx caddy.Context) error {
	log := slog.New(zapslog.NewHandler(ctx.Logger().Core())).WithGroup("xtemplate-caddy")

	m.Logger = log
	m.SetDefaults()
	m.Ctx, m.cancel = context.WithCancel(ctx.Context)

	fps, err := resolveFuncsModules(m.FuncsModules)
	if err != nil {
		m.cancel()
		return err
	}
	funcMaps, err := provisionFuncsModules(ctx, fps)
	if err != nil {
		m.cancel()
		return err
	}
	var opts []xtemplate.Option
	if len(funcMaps) > 0 {
		opts = append(opts, xtemplate.WithFuncMaps(funcMaps...))
	}

	_, err = m.Options(opts...)
	if err != nil {
		_ = cleanupFuncsModules(fps)
		m.cancel()
		return err
	}
	server, err := m.Server()
	if err != nil {
		_ = cleanupFuncsModules(fps)
		m.cancel()
		return err
	}
	m.funcsProviders = fps
	m.handler = server
	return nil
}

func (m *XTemplateModule) ServeHTTP(w http.ResponseWriter, r *http.Request, _ caddyhttp.Handler) error {
	m.handler.ServeHTTP(w, r)
	return nil
}

// Cleanup discards resources held by t. Implements caddy.CleanerUpper.
// Drains and shuts down the xtemplate Server so in-flight requests and
// instance providers tear down cleanly even though Caddy never calls Serve.
func (m *XTemplateModule) Cleanup() error {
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
	_ caddy.Validator             = (*XTemplateModule)(nil)
	_ caddy.Provisioner           = (*XTemplateModule)(nil)
	_ caddyhttp.MiddlewareHandler = (*XTemplateModule)(nil)
	_ caddy.CleanerUpper          = (*XTemplateModule)(nil)
	_ json.Unmarshaler            = (*XTemplateModule)(nil)
)
