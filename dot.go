package xtemplate

import (
	"context"
	"fmt"
	"go/token"
	"net/http"
	"reflect"
	"sync"
)

// Plugin is a pluggable component participating in an Instance's lifecycle
// and request pipeline. Every configured Plugin must implement at least one
// runtime capability interface: [DotProvider], [Middleware], [MetaHandler],
// [Initializer], or [Closer]. Plugins may also implement [Documenter] to
// supply hover and completion documentation for tooling such as `xtemplate lsp`.
//
// Capabilities are asserted dynamically at instance build time (similar to
// Caddy modules), so a plugin may contribute a dot field, wrap the HTTP
// router as middleware, inspect routes and {{meta}} declarations, or manage
// lifecycle resources in any combination.
//
// Lifecycle order:
//   - Config decode (JSON via [RegisterPlugin]) or Go factory ([WithPlugin]).
//   - Capability validation (at least one of DotProvider, Middleware, MetaHandler, Initializer, Closer).
//   - Optional [MetaHandler.HandleMeta] runs once per instance load (and during
//     [Config.Check]) before [Initializer.Init].
//   - Optional [Initializer.Init] runs once per instance load in config order.
//   - Optional [Closer.Close] runs in reverse order when the instance is retired.
//   - [DotProvider.FieldName] and [DotProvider.Prototype] assemble the dot struct.
//   - [Middleware.Wrap] wraps the router in config order (first = outermost),
//     inside [CrossOriginConfig] protection.
//   - Per request: Middleware → router → [DotProvider.Value] → template →
//     optional [Finalizer.Finalize].
type Plugin any

// Meta is a single build-time {{meta "<name>" args...}} declaration extracted
// from the top level of a route template or hidden template file.
type Meta struct {
	Name string
	Args []string
}

// RouteInfo describes a registered route (or a hidden template file carrying
// top-level meta declarations) passed to [MetaHandler.HandleMeta] at build time.
type RouteInfo struct {
	// Pattern is the Go http.ServeMux route pattern (e.g. "GET /{$}",
	// "POST /notes", "GET /assets/app.css"), or "" for top-level meta declared
	// in a hidden template file (e.g. "/.authz.html").
	Pattern string
	// Path is the source template or static file path (e.g. "/index.html",
	// "/.authz.html", "/assets/app.css"), or "" for custom handlers registered
	// via [WithHandler].
	Path string
	// Meta holds top-level {{meta}} declarations in source order.
	Meta []Meta
}

// MetaHandler is an optional capability for plugins that inspect registered
// routes and/or consume {{meta "<name>" args...}} template declarations at
// build time. HandleMeta runs once per instance load (and during [Config.Check])
// before [Initializer.Init], receiving every registered route plus any hidden
// template file containing top-level meta declarations.
//
// Plugins return the meta names they handle (e.g. []string{"authz"}). If any
// {{meta "<name>" ...}} declaration in templates is not claimed by at least one
// MetaHandler, instance build fails closed.
type MetaHandler interface {
	HandleMeta([]RouteInfo) (handled []string, err error)
}

// DotProvider is an optional capability for plugins that contribute one named
// field on the per-request dot context (e.g. "Shop" → {{.Shop}}).
type DotProvider interface {
	// FieldName is the exported struct field on the dot (e.g. "Shop" → {{.Shop}}).
	FieldName() string
	// Prototype returns a non-nil value of the field type. It is called once
	// when building the instance solely to infer the type via reflection; the
	// returned value is discarded. It must not depend on request data.
	Prototype() any
	// Value returns the value to assign to this dot provider's field for a request.
	// w and r are the HTTP response writer and request (same as http.Handler).
	// Request-scoped context is r.Context(); instance lifetime context should
	// have been saved during [Initializer.Init] if needed.
	Value(w http.ResponseWriter, r *http.Request) (any, error)
}

// Middleware is an optional capability for plugins that wrap the instance
// HTTP handler. Configured Middleware plugins are applied in slice order so
// the first configured middleware is the outermost wrapper (runs first on the
// request and last on the response), inside [CrossOriginConfig] protection.
type Middleware interface {
	Wrap(next http.Handler) http.Handler
}

// Initializer is an optional capability for instance-scoped setup (open DB,
// connect, validate config, etc.). Init runs once per instance load with the
// instance context (cancelled on reload/stop). Plugins that need that context
// at request time should retain it on the plugin value.
type Initializer interface {
	Init(context.Context) error
}

// Finalizer is an optional capability for [DotProvider] work after template
// execution (commit/rollback, close request-scoped handles, write buffered
// response headers/status). value is what [DotProvider.Value] returned for the
// request; err is the template/construction error so far. The returned error
// replaces err for subsequent finalizers and the handler.
type Finalizer interface {
	Finalize(value any, err error) error
}

// Closer is an optional capability for releasing instance-scoped resources when
// the instance is retired (reload or stop). Prefer Close over relying solely on
// context cancellation when the plugin owns connections or similar handles.
type Closer interface {
	Close() error
}

// MemberDoc describes one exported field or method on a plugin's template
// value, a {{meta}} directive, or a template function for editor tooling.
type MemberDoc struct {
	// Signature is the Go signature with parameter names when available,
	// e.g. "QueryRows(query string, params ...any) (iter.Seq[map[string]any], error)".
	Signature string
	// Doc is the plain-text or Markdown documentation comment.
	Doc string
}

// PluginDocs describes a plugin's template-facing documentation for
// tooling such as `xtemplate lsp`.
type PluginDocs struct {
	// Doc summarizes the plugin's dot field or overall role.
	Doc string
	// Members maps exported field/method names on the plugin's Prototype
	// value to their signatures and doc comments.
	Members map[string]MemberDoc
	// Meta maps {{meta "<name>" ...}} directive names handled by the plugin
	// to their documentation.
	Meta map[string]MemberDoc
}

// Documenter is an optional capability for plugins that supply hover and
// completion documentation for their template value and/or {{meta}} directives.
type Documenter interface {
	Docs() PluginDocs
}

// validatePluginFieldName checks that name is a non-empty exported Go
// identifier suitable for reflect.StructOf. Invalid names panic inside
// StructOf; callers should return a config error instead.
func validatePluginFieldName(name string) error {
	if name == "" {
		return fmt.Errorf("plugin field name is empty")
	}
	if !token.IsIdentifier(name) {
		return fmt.Errorf("plugin field name %q is not a valid Go identifier", name)
	}
	if !token.IsExported(name) {
		return fmt.Errorf("plugin field name %q must be exported (start with an uppercase letter)", name)
	}
	return nil
}

func makeDot(dps []DotProvider) (dot, error) {
	fields := make([]reflect.StructField, 0, len(dps))
	finalizers := []finalizer{}
	for i, dp := range dps {
		name := dp.FieldName()
		if err := validatePluginFieldName(name); err != nil {
			return dot{}, fmt.Errorf("dot provider %T: %w", dp, err)
		}
		a := dp.Prototype()
		t := reflect.TypeOf(a)
		if t == nil {
			return dot{}, fmt.Errorf("dot provider %q (%T) Prototype returned nil; Prototype must return a non-nil typed value", name, dp)
		}
		f := reflect.StructField{
			Name:      name,
			Type:      t,
			Anonymous: false, // alas
		}
		fields = append(fields, f)
		if fdp, ok := dp.(Finalizer); ok {
			finalizers = append(finalizers, finalizer{i, fdp})
		}
	}
	typ := reflect.StructOf(fields)
	return dot{dps, finalizers, typ, &sync.Pool{New: func() any {
		v := reflect.New(typ).Elem()
		return &pooledDot{Value: v, boxed: v}
	}}}, nil
}

type pooledDot struct {
	reflect.Value
	// boxed holds Value pre-boxed as any so tmpl.Execute(w, pd.boxed) avoids
	// heap-allocating a reflect.Value copy on every request.
	boxed any
}

type dot struct {
	dps        []DotProvider
	finalizers []finalizer
	typ        reflect.Type
	pool       *sync.Pool
}

type finalizer struct {
	idx int
	Finalizer
}

func (d *dot) value(w http.ResponseWriter, r *http.Request) (pd *pooledDot, err error) {
	pd = d.pool.Get().(*pooledDot)
	pd.SetZero()
	for i, dp := range d.dps {
		var a any
		a, err = dp.Value(w, r)
		if err != nil {
			err = fmt.Errorf("failed to construct dot value for %s (%v): %w", dp.FieldName(), dp, err)
			// Unwind the dot providers that were already constructed for this request
			// (only fields before index i have been set) so they don't leak
			// resources, e.g. an open DB transaction whose Finalize rolls back.
			err = finalizeUpTo(d.finalizers, i, &pd.Value, err)
			pd.SetZero()
			d.pool.Put(pd)
			pd = nil
			return
		}
		rv := reflect.ValueOf(a)
		field := pd.Field(i)
		fieldType := field.Type()
		if !rv.IsValid() || (rv.Type() != fieldType && !rv.Type().AssignableTo(fieldType)) {
			err = fmt.Errorf("dot provider %s returned %T, want assignable to %s", dp.FieldName(), a, fieldType)
			err = finalizeUpTo(d.finalizers, i, &pd.Value, err)
			pd.SetZero()
			d.pool.Put(pd)
			pd = nil
			return
		}
		field.Set(rv)
	}
	return
}

// finalizeUpTo runs Finalize for every Finalizer whose field index is < limit,
// folding any finalize errors into err. d.finalizers is ordered by ascending
// field index, so it stops early on partial unwind.
func finalizeUpTo(finalizers []finalizer, limit int, v *reflect.Value, err error) error {
	for _, f := range finalizers {
		if f.idx >= limit {
			break
		}
		err = f.Finalize(v.Field(f.idx).Interface(), err)
	}
	return err
}

func (d *dot) cleanup(pd *pooledDot, err error) error {
	err = finalizeUpTo(d.finalizers, len(d.dps), &pd.Value, err)
	pd.SetZero()
	d.pool.Put(pd)
	return err
}
