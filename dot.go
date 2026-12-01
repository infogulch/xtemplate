package xtemplate

import (
	"context"
	"fmt"
	"go/token"
	"net/http"
	"reflect"
	"sync"
)

// Provider is a pluggable component participating in an Instance's lifecycle
// and request pipeline. Every configured Provider must implement at least one
// capability interface: [DotProvider], [Middleware], [Initializer], or [Closer].
//
// Capabilities are asserted dynamically at instance build time (similar to
// Caddy modules), so a provider may contribute a dot field, wrap the HTTP
// router as middleware, both, or manage lifecycle resources alone.
//
// Lifecycle order:
//   - Config decode (JSON via [RegisterProvider]) or Go factory ([WithProvider]).
//   - Capability validation (at least one of DotProvider, Middleware, Initializer, Closer).
//   - Optional [Initializer.Init] runs once per instance load in config order.
//   - Optional [Closer.Close] runs in reverse order when the instance is retired.
//   - [DotProvider.FieldName] and [DotProvider.Prototype] assemble the dot struct.
//   - [Middleware.Wrap] wraps the router in config order (first = outermost),
//     inside [CrossOriginConfig] protection.
//   - Per request: Middleware → router → [DotProvider.Value] → template →
//     optional [Finalizer.Finalize].
type Provider any

// DotProvider is an optional capability for providers that contribute one named
// field on the per-request dot context (e.g. "Shop" → {{.Shop}}).
type DotProvider interface {
	// FieldName is the exported struct field on the dot (e.g. "Shop" → {{.Shop}}).
	FieldName() string
	// Prototype returns a non-nil value of the field type. It is called once
	// when building the instance solely to infer the type via reflection; the
	// returned value is discarded. It must not depend on request data.
	Prototype() any
	// Value returns the value to assign to this provider's field for a request.
	// w and r are the HTTP response writer and request (same as http.Handler).
	// Request-scoped context is r.Context(); instance lifetime context should
	// have been saved during [Initializer.Init] if needed.
	Value(w http.ResponseWriter, r *http.Request) (any, error)
}

// Middleware is an optional capability for providers that wrap the instance
// HTTP handler. Configured Middleware providers are applied in slice order so
// the first configured middleware is the outermost wrapper (runs first on the
// request and last on the response), inside [CrossOriginConfig] protection.
type Middleware interface {
	Wrap(next http.Handler) http.Handler
}

// Initializer is an optional capability for instance-scoped setup (open DB,
// connect, validate config, etc.). Init runs once per instance load with the
// instance context (cancelled on reload/stop). Providers that need that context
// at request time should retain it on the provider value.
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
// context cancellation when the provider owns connections or similar handles.
type Closer interface {
	Close() error
}

// validateProviderFieldName checks that name is a non-empty exported Go
// identifier suitable for reflect.StructOf. Invalid names panic inside
// StructOf; callers should return a config error instead.
func validateProviderFieldName(name string) error {
	if name == "" {
		return fmt.Errorf("provider field name is empty")
	}
	if !token.IsIdentifier(name) {
		return fmt.Errorf("provider field name %q is not a valid Go identifier", name)
	}
	if !token.IsExported(name) {
		return fmt.Errorf("provider field name %q must be exported (start with an uppercase letter)", name)
	}
	return nil
}

func makeDot(dps []DotProvider) (dot, error) {
	fields := make([]reflect.StructField, 0, len(dps))
	finalizers := []finalizer{}
	for i, dp := range dps {
		name := dp.FieldName()
		if err := validateProviderFieldName(name); err != nil {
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
	return dot{dps, finalizers, typ, &sync.Pool{New: func() any { v := reflect.New(typ).Elem(); return &v }}}, nil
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

func (d *dot) value(w http.ResponseWriter, r *http.Request) (val *reflect.Value, err error) {
	val = d.pool.Get().(*reflect.Value)
	val.SetZero()
	for i, dp := range d.dps {
		var a any
		a, err = dp.Value(w, r)
		if err != nil {
			err = fmt.Errorf("failed to construct dot value for %s (%v): %w", dp.FieldName(), dp, err)
			// Unwind the providers that were already constructed for this request
			// (only fields before index i have been set) so they don't leak
			// resources, e.g. an open DB transaction whose Finalize rolls back.
			err = finalizeUpTo(d.finalizers, i, val, err)
			val.SetZero()
			d.pool.Put(val)
			val = nil
			return
		}
		val.Field(i).Set(reflect.ValueOf(a))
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

func (d *dot) cleanup(v *reflect.Value, err error) error {
	err = finalizeUpTo(d.finalizers, len(d.dps), v, err)
	v.SetZero()
	d.pool.Put(v)
	return err
}
