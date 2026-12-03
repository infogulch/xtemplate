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

	js      jetstream.JetStream
	instCtx context.Context

	// closeOnce drains Conn when Init created it. Injected Conn values leave it nil.
	closeOnce func() error
}

var (
	_ xtemplate.DotProvider = &DotNatsConfig{}
	_ xtemplate.Initializer = &DotNatsConfig{}
	_ xtemplate.Finalizer   = &DotNatsConfig{}
	_ xtemplate.Closer      = &DotNatsConfig{}
)

func (d *DotNatsConfig) FieldName() string { return d.Name }
func (d *DotNatsConfig) Prototype() any    { return &DotNats{} }

// Init opens an owned NATS client connection (or wraps an injected Conn) and
// creates a JetStream handle. Instance context cancel closes active Subscribe
// channels so SSE handlers drain promptly on Reload/Shutdown; [Close] drains
// owned connections after in-flight requests finish.
func (d *DotNatsConfig) Init(ctx context.Context) error {
	d.instCtx = ctx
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
	defaults := nats.GetDefaultOptions()
	connOpt := defaults
	if d.ConnOptions != nil {
		connOpt = *d.ConnOptions
		if connOpt.Timeout == 0 {
			connOpt.Timeout = defaults.Timeout
		}
		if connOpt.PingInterval == 0 {
			connOpt.PingInterval = defaults.PingInterval
		}
		if connOpt.MaxPingsOut == 0 {
			connOpt.MaxPingsOut = defaults.MaxPingsOut
		}
		if connOpt.ReconnectBufSize == 0 {
			connOpt.ReconnectBufSize = defaults.ReconnectBufSize
		}
		if connOpt.SubChanLen == 0 {
			connOpt.SubChanLen = defaults.SubChanLen
		}
	}
	d.Conn, err = connOpt.Connect()
	if err != nil {
		return fmt.Errorf("failed to connect to nats server: %w", err)
	}
	d.js, err = jetstream.New(d.Conn, d.JetStreamOptions...)
	if err != nil {
		d.Conn.Close()
		d.Conn = nil
		return err
	}
	d.closeOnce = sync.OnceValue(d.Conn.Drain)
	return nil
}

// Close drains a connection opened by Init. Injected connections are left open.
func (d *DotNatsConfig) Close() error {
	if d.closeOnce != nil {
		return d.closeOnce()
	}
	return nil
}

func (d *DotNatsConfig) Value(_ http.ResponseWriter, r *http.Request) (any, error) {
	return &DotNats{Conn: d.Conn, JetStream: d.js, ctx: r.Context(), instCtx: d.instCtx}, nil
}

// Finalize unsubscribes any NATS subscriptions opened during the request.
func (d *DotNatsConfig) Finalize(v any, err error) error {
	if dn, ok := v.(*DotNats); ok {
		for _, fn := range dn.cleanups {
			fn()
		}
		dn.cleanups = nil
	}
	return err
}

// DotNats provides template access to a NATS connection.
type DotNats struct {
	ctx      context.Context
	instCtx  context.Context
	cleanups []func()

	*nats.Conn
	jetstream.JetStream
}

// Subscribe returns a channel of messages on subject. The channel is closed
// when the request context is cancelled, the instance reloads/shuts down, or
// template execution finishes. Delivery uses a buffered callback so teardown
// cannot race with send-on-closed-channel.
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
	var once sync.Once
	teardown := func() {
		once.Do(func() {
			_ = sub.Unsubscribe()
			mu.Lock()
			if open {
				open = false
				close(ch)
			}
			mu.Unlock()
		})
	}
	var stopReq, stopInst func() bool
	if d.ctx != nil {
		stopReq = context.AfterFunc(d.ctx, teardown)
	}
	if d.instCtx != nil {
		stopInst = context.AfterFunc(d.instCtx, teardown)
	}
	d.cleanups = append(d.cleanups, func() {
		if stopReq != nil {
			stopReq()
		}
		if stopInst != nil {
			stopInst()
		}
		teardown()
	})
	return ch, nil
}

// Publish sends a message to subject on the NATS connection.
func (d *DotNats) Publish(subject, message string) (string, error) {
	return "", d.Conn.Publish(subject, []byte(message))
}

// Request sends a request on subject and waits for a reply up to timeout (default 5s).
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
	if timeout <= 0 {
		return nil, fmt.Errorf("dotnats: request timeout must be positive, got %s", timeout)
	}
	parent := d.ctx
	if parent == nil {
		parent = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	return d.RequestWithContext(reqCtx, subject, []byte(data))
}
