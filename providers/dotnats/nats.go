// Package dotnats implements the nats core dot provider: a NATS client
// connection (and JetStream context) exposed to templates via a dot field.
//
// For single-process in-memory pub/sub with no external server, use
// providers/dotbus instead. Go callers who want to run an embedded NATS
// server/leafnode can manage it in their own main and inject the *nats.Conn
// via [WithNatsConn].
package dotnats

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/infogulch/xtemplate"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func init() {
	xtemplate.RegisterProvider("nats", func() xtemplate.Provider { return &DotNatsConfig{} })
}

// WithNats creates an [xtemplate.Option] that adds a nats dot provider
// connecting to an external NATS server. Each Instance / Reload build gets a
// fresh [DotNatsConfig] and owned connection.
func WithNats(name string, connOpts *nats.Options, jsOpts []jetstream.JetStreamOpt) xtemplate.Option {
	return xtemplate.WithProvider(func() xtemplate.Provider {
		return &DotNatsConfig{Name: name, NatsConfig: &NatsConfig{ConnOptions: connOpts, JetStreamOptions: jsOpts}}
	})
}

// WithNatsConn creates an [xtemplate.Option] that adds a nats dot provider
// backed by an existing *nats.Conn (not closed on instance retire). Useful for
// sharing a connection across reloads or wiring a caller-managed embedded NATS
// server/leafnode.
func WithNatsConn(name string, conn *nats.Conn, jsOpts []jetstream.JetStreamOpt) xtemplate.Option {
	return func(c *xtemplate.Config) error {
		if conn == nil {
			return fmt.Errorf("dotnats: cannot create provider %q with nil *nats.Conn", name)
		}
		return xtemplate.WithProvider(func() xtemplate.Provider {
			return &DotNatsConfig{Name: name, Conn: conn, NatsConfig: &NatsConfig{JetStreamOptions: jsOpts}}
		})(c)
	}
}

// NatsConfig holds the configuration needed to connect to a NATS server.
type NatsConfig struct {
	ConnOptions      *nats.Options            `json:"conn_options"`
	JetStreamOptions []jetstream.JetStreamOpt `json:"-"`
}

// DotNatsConfig configures an xtemplate dot field to provide NATS messaging
// access to templates.
type DotNatsConfig struct {
	Name string `json:"name"`

	*NatsConfig `json:"nats_config"`
	Conn        *nats.Conn `json:"-"`

	js jetstream.JetStream

	// owned is true when Init created Conn (so Close drains it).
	// Injected Conn values are left open.
	owned bool
}

var (
	_ xtemplate.DotProvider = &DotNatsConfig{}
	_ xtemplate.Initializer = &DotNatsConfig{}
	_ xtemplate.Closer      = &DotNatsConfig{}
)

func (d *DotNatsConfig) FieldName() string { return d.Name }
func (d *DotNatsConfig) Prototype() any    { return &DotNats{} }

// Init opens an owned NATS client connection (or wraps an injected Conn) and
// creates a JetStream handle. Instance context cancel does not close Conn;
// [Close] drains owned connections after in-flight requests finish.
func (d *DotNatsConfig) Init(_ context.Context) error {
	var err error
	if d.Conn != nil {
		if d.js == nil {
			var jsOpts []jetstream.JetStreamOpt
			if d.NatsConfig != nil {
				jsOpts = d.JetStreamOptions
			}
			d.js, err = jetstream.New(d.Conn, jsOpts...)
			return err
		}
		return nil
	}
	if d.NatsConfig == nil {
		return fmt.Errorf("no nats client and no config provided to initialize nats client")
	}
	connOpt := nats.GetDefaultOptions()
	if d.ConnOptions != nil {
		connOpt = *d.ConnOptions
		if connOpt.Timeout == 0 {
			connOpt.Timeout = nats.DefaultTimeout
		}
	}
	d.Conn, err = connOpt.Connect()
	if err != nil {
		return fmt.Errorf("failed to connect to nats server: %w", err)
	}
	d.owned = true
	d.js, err = jetstream.New(d.Conn, d.JetStreamOptions...)
	if err != nil {
		d.Conn.Close()
		d.Conn = nil
		d.owned = false
		return err
	}
	return nil
}

// Close drains a connection opened by Init. Injected connections are left open.
func (d *DotNatsConfig) Close() error {
	if d.owned && d.Conn != nil {
		err := d.Conn.Drain()
		d.Conn = nil
		d.owned = false
		return err
	}
	return nil
}

func (d *DotNatsConfig) Value(_ http.ResponseWriter, r *http.Request) (any, error) {
	return &DotNats{Conn: d.Conn, JetStream: d.js, ctx: r.Context()}, nil
}

// DotNats provides template access to a NATS connection.
type DotNats struct {
	ctx context.Context

	*nats.Conn
	jetstream.JetStream
}

// Subscribe returns a channel of messages on subject. The channel is closed
// when the request context is cancelled. Delivery uses a buffered callback so
// teardown cannot race with send-on-closed-channel.
func (d *DotNats) Subscribe(subject string) (<-chan *nats.Msg, error) {
	ch := make(chan *nats.Msg, 16)
	var mu sync.Mutex
	open := true
	sub, err := d.Conn.Subscribe(subject, func(m *nats.Msg) {
		mu.Lock()
		defer mu.Unlock()
		if !open {
			return
		}
		select {
		case ch <- m:
		default:
			// drop when consumer is slow (best-effort, like bus fan-out)
		}
	})
	if err != nil {
		return nil, err
	}
	done := d.ctx.Done()
	go func() {
		<-done
		_ = sub.Unsubscribe()
		mu.Lock()
		if open {
			open = false
			close(ch)
		}
		mu.Unlock()
	}()
	return ch, nil
}

// Publish sends a message to subject on the NATS connection.
func (d *DotNats) Publish(subject, message string) (string, error) {
	return "", d.Conn.Publish(subject, []byte(message))
}

func (d *DotNats) Request(subject, data string, timeout_ ...time.Duration) (*nats.Msg, error) {
	var timeout time.Duration
	switch len(timeout_) {
	case 0:
		timeout = 5 * time.Second
	case 1:
		timeout = timeout_[0]
	default:
		return nil, fmt.Errorf("too many timeout args")
	}

	return d.Conn.Request(subject, []byte(data), timeout)
}
