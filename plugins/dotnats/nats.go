// Package dotnats implements the nats core dot provider: a NATS client
// connection (and JetStream context) exposed to templates via a dot field.
//
// For single-process in-memory pub/sub with no external server, use
// plugins/dotbus instead. Go callers who want to run an embedded NATS
// server/leafnode can manage it in their own main and inject the *nats.Conn
// via [WithNATS] (`DotNATSConfig{Name: ..., Conn: conn}`).
package dotnats

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/infogulch/xtemplate"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func init() {
	xtemplate.RegisterPlugin("nats", func() xtemplate.Plugin { return &DotNATSConfig{} })
}

// WithNATS creates an [xtemplate.Option] that adds a NATS dot provider to the
// config. cfg is copied by value when WithNATS is called; each Instance /
// Reload build gets a fresh [DotNATSConfig]. When cfg.Conn is set, the injected
// connection is shared intentionally and left open on Close; otherwise
// cfg.ConnOptions connects on Init and drains on Close.
func WithNATS(cfg DotNATSConfig) xtemplate.Option {
	return func(c *xtemplate.Config) error {
		if cfg.Conn == nil && cfg.ConnOptions == nil {
			return fmt.Errorf("dotnats: plugin %q requires either Conn or ConnOptions", cfg.Name)
		}
		return xtemplate.WithPlugin(func() xtemplate.Plugin {
			cp := cfg
			cp.JetStreamOptions = slices.Clone(cfg.JetStreamOptions)
			cp.js = nil
			cp.instCtx = nil
			cp.closeOnce = nil
			return &cp
		})(c)
	}
}

// DotNATSConfig configures an xtemplate dot field to provide NATS messaging
// access to templates.
type DotNATSConfig struct {
	Name             string                   `json:"name"`
	ConnOptions      *nats.Options            `json:"conn_options,omitempty"`
	JetStreamOptions []jetstream.JetStreamOpt `json:"-"`
	Conn             *nats.Conn               `json:"-"`

	js      jetstream.JetStream
	instCtx context.Context

	// closeOnce drains Conn when Init created it. Injected Conn values leave it nil.
	closeOnce func() error
}

var (
	_ xtemplate.DotProvider = &DotNATSConfig{}
	_ xtemplate.Initializer = &DotNATSConfig{}
	_ xtemplate.Finalizer   = &DotNATSConfig{}
	_ xtemplate.Closer      = &DotNATSConfig{}
)

func (d *DotNATSConfig) FieldName() string { return d.Name }
func (d *DotNATSConfig) Prototype() any    { return &DotNATS{} }

// UnmarshalJSON seeds ConnOptions from [nats.GetDefaultOptions] when present so
// JSON/Caddyfile configs keep standard reconnection and drain defaults unless
// explicitly overridden.
func (d *DotNATSConfig) UnmarshalJSON(data []byte) error {
	type rawConfig struct {
		Name        string          `json:"name"`
		ConnOptions json.RawMessage `json:"conn_options,omitempty"`
	}
	var rc rawConfig
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rc); err != nil {
		return err
	}
	d.Name = rc.Name
	if len(rc.ConnOptions) > 0 && string(rc.ConnOptions) != "null" {
		opts := nats.GetDefaultOptions()
		optDec := json.NewDecoder(bytes.NewReader(rc.ConnOptions))
		optDec.DisallowUnknownFields()
		if err := optDec.Decode(&opts); err != nil {
			return err
		}
		d.ConnOptions = &opts
	}
	return nil
}

// Init opens an owned NATS client connection (or wraps an injected Conn) and
// creates a JetStream handle. Instance context cancel closes active Subscribe
// channels so SSE handlers drain promptly on Reload/Shutdown; [Close] drains
// owned connections after in-flight requests finish.
func (d *DotNATSConfig) Init(ctx context.Context) error {
	d.instCtx = ctx
	var err error
	if d.Conn != nil {
		if d.js == nil {
			d.js, err = jetstream.New(d.Conn, d.JetStreamOptions...)
			return err
		}
		return nil
	}
	if d.ConnOptions == nil {
		return fmt.Errorf("no nats client and no conn_options provided to initialize nats client")
	}
	defaults := nats.GetDefaultOptions()
	connOpt := *d.ConnOptions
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
	if connOpt.MaxReconnect == 0 {
		connOpt.MaxReconnect = defaults.MaxReconnect
	}
	if connOpt.ReconnectWait == 0 {
		connOpt.ReconnectWait = defaults.ReconnectWait
	}
	if connOpt.ReconnectJitter == 0 {
		connOpt.ReconnectJitter = defaults.ReconnectJitter
	}
	if connOpt.ReconnectJitterTLS == 0 {
		connOpt.ReconnectJitterTLS = defaults.ReconnectJitterTLS
	}
	if connOpt.DrainTimeout == 0 {
		connOpt.DrainTimeout = defaults.DrainTimeout
	}
	if connOpt.FlusherTimeout == 0 {
		connOpt.FlusherTimeout = defaults.FlusherTimeout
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
func (d *DotNATSConfig) Close() error {
	if d.closeOnce != nil {
		if err := d.closeOnce(); err != nil && !errors.Is(err, nats.ErrConnectionClosed) {
			return err
		}
	}
	return nil
}

func (d *DotNATSConfig) Value(_ http.ResponseWriter, r *http.Request) (any, error) {
	return &DotNATS{conn: d.Conn, js: d.js, ctx: r.Context(), instCtx: d.instCtx}, nil
}

// Finalize unsubscribes any NATS subscriptions opened during the request.
func (d *DotNATSConfig) Finalize(v any, err error) error {
	if dn, ok := v.(*DotNATS); ok {
		for _, fn := range dn.cleanups {
			fn()
		}
		dn.cleanups = nil
	}
	return err
}

// DotNATS provides safe template access to a NATS connection without exposing
// destructive connection lifecycle methods such as Close or Drain.
type DotNATS struct {
	ctx      context.Context
	instCtx  context.Context
	cleanups []func()

	conn *nats.Conn
	js   jetstream.JetStream
}

// SafeJetStream wraps [jetstream.JetStream] while blocking template access to
// the underlying *nats.Conn (preventing templates from calling Close or Drain).
type SafeJetStream struct {
	jetstream.JetStream
}

// Conn returns an error so templates cannot close or drain the shared NATS connection.
func (SafeJetStream) Conn() (any, error) {
	return nil, fmt.Errorf("dotnats: JetStream.Conn is not exposed to templates")
}

// JetStream returns the JetStream handle associated with this NATS connection.
func (d *DotNATS) JetStream() SafeJetStream {
	return SafeJetStream{JetStream: d.js}
}

// Subscribe returns a channel of messages on subject. The channel is closed
// when the request context is cancelled, the instance reloads/shuts down, or
// template execution finishes. Delivery uses a buffered callback so teardown
// cannot race with send-on-closed-channel.
func (d *DotNATS) Subscribe(subject string) (<-chan *nats.Msg, error) {
	ch := make(chan *nats.Msg, 16)
	var mu sync.Mutex
	open := true
	sub, err := d.conn.Subscribe(subject, func(m *nats.Msg) {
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
func (d *DotNATS) Publish(subject, message string) (string, error) {
	return "", d.conn.Publish(subject, []byte(message))
}

// Request sends a request on subject and waits for a reply up to timeout (default 5s).
func (d *DotNATS) Request(subject, data string, timeout ...time.Duration) (*nats.Msg, error) {
	var dur time.Duration
	switch len(timeout) {
	case 0:
		dur = 5 * time.Second
	case 1:
		dur = timeout[0]
	default:
		return nil, fmt.Errorf("too many timeout args")
	}
	if dur <= 0 {
		return nil, fmt.Errorf("dotnats: request timeout must be positive, got %s", dur)
	}
	parent := d.ctx
	if parent == nil {
		parent = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(parent, dur)
	defer cancel()
	return d.conn.RequestWithContext(reqCtx, subject, []byte(data))
}
