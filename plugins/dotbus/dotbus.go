// Package dotbus implements the bus core dot provider: a process-local
// multi-producer multi-consumer topic fan-out for templates.
//
// Use it for single-process SSE and live UI messaging. Prefer the nats
// provider when you need multi-process delivery, request/reply, persistence,
// or JetStream.
package dotbus

import (
	"context"
	"fmt"
	"net/http"

	"github.com/infogulch/xtemplate"
)

func init() {
	xtemplate.RegisterPlugin("bus", func() xtemplate.Plugin { return &DotBusConfig{} })
}

// WithBus creates an [xtemplate.Option] that adds a bus dot provider.
// cfg is copied by value when WithBus is called; each Instance / Reload build
// gets a fresh [DotBusConfig] and bus. Buffer 0 means [DefaultBuffer].
func WithBus(cfg DotBusConfig) xtemplate.Option {
	return xtemplate.WithPlugin(func() xtemplate.Plugin {
		cp := cfg
		cp.bus = nil
		cp.stopKick = nil
		return &cp
	})
}

// DotBusConfig configures an xtemplate dot field for in-process topic fan-out.
type DotBusConfig struct {
	// Name is the dot field name (required), e.g. "Bus" → {{.Bus}}.
	Name string `json:"name"`
	// Buffer is the per-subscriber channel capacity. 0 means DefaultBuffer.
	Buffer int `json:"buffer"`

	bus      *Bus
	stopKick func() bool
}

var (
	_ xtemplate.DotProvider = &DotBusConfig{}
	_ xtemplate.Initializer = &DotBusConfig{}
	_ xtemplate.Finalizer   = &DotBusConfig{}
	_ xtemplate.Closer      = &DotBusConfig{}
)

// FieldName returns the dot field name contributed by this provider.
func (d *DotBusConfig) FieldName() string { return d.Name }

// Prototype returns the per-request field type.
func (d *DotBusConfig) Prototype() any { return &DotBus{} }

// Init validates config and creates the bus. Instance context cancel [Kick]s
// subscribers (so SSE ranges end); [Close] fully shuts the bus down after drain.
func (d *DotBusConfig) Init(ctx context.Context) error {
	if d.Name == "" {
		return fmt.Errorf("bus: name is required")
	}
	if d.Buffer < 0 {
		return fmt.Errorf("bus: buffer must be >= 0")
	}
	d.bus = New(d.Buffer)
	if ctx != nil {
		d.stopKick = context.AfterFunc(ctx, d.bus.kick)
	}
	return nil
}

// Close shuts down the bus. Safe to call more than once.
func (d *DotBusConfig) Close() error {
	if d.stopKick != nil {
		d.stopKick()
	}
	if d.bus != nil {
		d.bus.Shutdown()
	}
	return nil
}

// Value returns the per-request [DotBus] bound to the request context.
func (d *DotBusConfig) Value(_ http.ResponseWriter, r *http.Request) (any, error) {
	return &DotBus{bus: d.bus, ctx: r.Context()}, nil
}

// Finalize unsubscribes any channels opened during the request (e.g. after early break).
func (d *DotBusConfig) Finalize(v any, err error) error {
	if db, ok := v.(*DotBus); ok {
		for _, fn := range db.cleanups {
			fn()
		}
		db.cleanups = nil
	}
	return err
}

// DotBus is the per-request template value for the bus provider.
type DotBus struct {
	bus      *Bus
	ctx      context.Context
	cleanups []func()
}

// Publish sends message to all current subscribers of topic. Slow subscribers
// may drop the message; Publish never blocks on them.
func (d *DotBus) Publish(topic, message string) (string, error) {
	return "", d.bus.Publish(topic, message)
}

// Subscribe returns a channel of messages on topic. The channel is closed when
// the request context is cancelled, the template finishes, or the bus shuts
// down, so {{range .Bus.Subscribe "topic"}} ends cleanly for SSE handlers.
func (d *DotBus) Subscribe(topic string) (<-chan string, error) {
	ch, err := d.bus.Subscribe(topic)
	if err != nil {
		return nil, err
	}
	var stop func() bool
	if d.ctx != nil {
		stop = context.AfterFunc(d.ctx, func() {
			d.bus.Unsubscribe(ch)
		})
	}
	d.cleanups = append(d.cleanups, func() {
		if stop != nil {
			stop()
		}
		d.bus.Unsubscribe(ch)
	})
	return ch, nil
}
