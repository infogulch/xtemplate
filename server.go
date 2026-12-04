package xtemplate

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// defaultGrace is the bound for draining in-flight work on Serve cancel and
// on instance retire after Reload. Not a fixed sleep: wait returns early when idle.
const defaultGrace = 5 * time.Second

// Server is a reloadable http.Handler that always routes to the current
// [Instance], or responds 503 when none is loaded or the server has stopped.
//
// Optional [Controller]: Init supplies sticky base options, then Start
// may drive reloads. The sticky base is fixed at construction.
//
// [Server.Reload] rebuilds from sticky plus ephemeral options. [Server.Shutdown]
// / [Server.Stop] tear down; with [Server.Serve], cancelling the server context
// also drains the local http.Server (not stored on Server).
//
// Create only via [Config.Server].
type Server struct {
	instance atomic.Pointer[Instance]
	cancel   context.CancelFunc // cancels current instance ctx

	mutex       sync.Mutex
	adoptedOnce bool
	retireWG    sync.WaitGroup
	config      Config

	serverCtx    context.Context
	serverCancel context.CancelFunc
}

var _ http.Handler = (*Server)(nil)

// Context is cancelled on Stop/Shutdown. Controllers use it to halt background work.
func (server *Server) Context() context.Context {
	return server.serverCtx
}

// Logger returns the server logger (xtemplate group applied at construction).
func (server *Server) Logger() *slog.Logger {
	return server.config.Logger
}

// Server creates a Server from Config. Apply Options on the Config first; this
// method does not take Option args. Owned slices are cloned so the caller's
// Config is not mutated by sticky Options or later Reloads.
func (config Config) Server() (*Server, error) {
	config.SetDefaults()
	config.cloneSlices()
	config.Logger = config.Logger.WithGroup("xtemplate")

	serverCtx, serverCancel := context.WithCancel(config.Ctx)
	server := &Server{
		config:       config,
		serverCtx:    serverCtx,
		serverCancel: serverCancel,
	}

	if err := server.construct(); err != nil {
		serverCancel()
		return nil, err
	}

	if server.config.Controller != nil {
		if err := server.config.Controller.Start(server); err != nil {
			server.Stop()
			return nil, err
		}
	}

	return server, nil
}

// construct resolves the controller, applies Init sticky options, and loads the
// first Instance when TemplateFS is set. No mutex: Server is not published yet.
// Caller owns serverCancel on error.
func (server *Server) construct() error {
	// When TemplateFS is already set explicitly (e.g. WithTemplateFS / WithTemplateDir
	// override on app.Main), it takes precedence over any default or configured
	// controller (matching Check and Analyze).
	if server.config.TemplateFS != nil {
		server.config.Controller = nil
		server.config.ControllerRaw = nil
	} else {
		if _, err := server.config.MaterializeController(""); err != nil {
			return errors.Join(err, onCloseFunc(&server.config.onClose)())
		}
		if server.config.Controller != nil {
			log := server.config.Logger.WithGroup("controller")
			sticky, err := server.config.Controller.Init(server.serverCtx, log)
			if err != nil {
				return errors.Join(err, onCloseFunc(&server.config.onClose)())
			}
			if _, err = server.config.Options(sticky...); err != nil {
				return errors.Join(err, onCloseFunc(&server.config.onClose)())
			}
		}
	}

	if server.config.TemplateFS != nil {
		if err := server.Reload(); err != nil {
			return errors.Join(err, onCloseFunc(&server.config.onClose)())
		}
		return nil
	}
	server.config.Logger.Info("TemplateFS not set, server will respond with 503 until the first successful reload")
	return nil
}

// Reload builds a new Instance from the sticky base plus options and swaps it
// in on success. Previous instance is cancelled, drained up to [defaultGrace],
// then closed (outside the mutex so concurrent Reload/Shutdown are not blocked).
// Ephemeral WithTemplateFS/Dir apply only to this build; empty Reload rebuilds
// from sticky. Fails if the final template root is nil. WithController is rejected.
func (server *Server) Reload(options ...Option) error {
	start := time.Now()

	server.mutex.Lock()

	if server.serverCtx.Err() != nil {
		server.mutex.Unlock()
		config, optErr := New().Options(options...)
		return errors.Join(errors.New("server stopped"), optErr, onCloseFunc(&config.onClose)())
	}

	log := server.config.Logger.WithGroup("reload")
	prev := server.instance.Load()
	if prev != nil {
		log = log.With(slog.Int64("old_id", prev.id))
	}

	config := server.config
	config.cloneSlices()
	config.Controller = nil
	config.ControllerRaw = nil
	stickyLen := len(config.onClose)
	if _, err := config.Options(options...); err != nil {
		server.mutex.Unlock()
		ephemeral := config.onClose[stickyLen:]
		return errors.Join(err, onCloseFunc(&ephemeral)())
	}
	if config.TemplateFS == nil {
		server.mutex.Unlock()
		ephemeral := config.onClose[stickyLen:]
		return errors.Join(
			errors.New("xtemplate: no template root (sticky unset and Reload options did not set WithTemplateFS/WithTemplateDir)"),
			onCloseFunc(&ephemeral)(),
		)
	}
	// Never fire server sticky onClose on a failed Reload build (even when
	// prev == nil under a deferred controller); prepend sticky callbacks only
	// once the build succeeds.
	var stickyOnClose []func() error
	if stickyLen > 0 {
		stickyOnClose = slices.Clone(config.onClose[:stickyLen])
		config.onClose = slices.Clone(config.onClose[stickyLen:])
	}
	var newcancel context.CancelFunc
	config.Ctx, newcancel = context.WithCancel(server.serverCtx)
	new_, err := config.buildInstance()
	if err != nil {
		newcancel()
		server.mutex.Unlock()
		log.Info("failed to load", slog.Any("error", err), slog.Duration("rebuild_time", time.Since(start)))
		return err
	}
	if len(stickyOnClose) > 0 {
		new_.config.onClose = append(stickyOnClose, new_.config.onClose...)
	}

	old := server.instance.Swap(new_)
	oldCancel := server.cancel
	server.cancel = newcancel
	server.adoptedOnce = true
	if old != nil {
		server.retireWG.Add(1)
	}
	server.mutex.Unlock()

	log.Info("rebuild succeeded", slog.Int64("new_id", new_.id), slog.Duration("rebuild_time", time.Since(start)))

	if old != nil {
		defer server.retireWG.Done()
		graceCtx, graceCancel := context.WithTimeout(context.Background(), defaultGrace)
		server.retire(old, oldCancel, graceCtx)
		graceCancel()
	}
	return nil
}

// Instance returns the current [Instance]. After calling Reload, previous calls
// to Instance may be stale. When not ready yet or after Stop/Shutdown, returns nil.
func (server *Server) Instance() *Instance {
	return server.instance.Load()
}

// Serve opens a net listener on addr and serves requests from it.
// It returns when the listener fails or when the server context is cancelled
// (parent [Config.Ctx] or [Server.Shutdown]/[Server.Stop]), in which case the
// local [http.Server] is drained (default grace [defaultGrace]), the instance
// is retired, and Serve returns nil.
func (server *Server) Serve(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	// Log the actual bound address (resolved from addr) so the port is
	// visible in the logs, including when addr requests an ephemeral
	// port like ":0".
	server.config.Logger.Info("starting server", slog.String("address", ln.Addr().String()))

	srv := &http.Server{
		Handler:           server,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	serveDone := make(chan struct{})
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		select {
		case <-server.serverCtx.Done():
			// serverCtx is already cancelled (cascading into instance.config.Ctx
			// so SSE handlers unblock). Shut down srv first to close ln immediately
			// (avoiding spurious 503s on new connections) and flush in-flight HTTP
			// responses before closing instance providers.
			httpCtx, httpCancel := context.WithTimeout(context.Background(), defaultGrace)
			_ = srv.Shutdown(httpCtx)
			httpCancel()
			instCtx, instCancel := context.WithTimeout(context.Background(), defaultGrace)
			_ = server.Shutdown(instCtx)
			instCancel()
		case <-serveDone:
		}
	}()

	err = srv.Serve(ln)
	close(serveDone)
	<-shutdownDone
	if err != http.ErrServerClosed {
		return err
	}
	return nil
}

// ServeHTTP routes the request to the current [Instance], or responds 503 if
// no instance is loaded yet or the server has been stopped.
func (server *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	for range 2 {
		instance := server.Instance()
		if instance == nil {
			http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			return
		}
		if instance.tryServeHTTP(w, r) {
			return
		}
	}
	http.Error(w, "service unavailable", http.StatusServiceUnavailable)
}

// Shutdown stops the server gracefully.
//
//  1. Cancels serverCtx immediately (aborts any in-progress Reload build and
//     cascades into the instance context so SSE/Flush observe stop), then nils
//     the current instance (new requests get 503).
//  2. Waits for in-flight instance requests up to ctx, Closes providers, and
//     waits for any concurrent Reload retirement to finish.
//
// When [Server.Serve] is running, cancelling serverCtx also causes Serve to
// drain its local [http.Server]; Shutdown itself does not own or call into it.
//
// ctx bounds only the in-flight wait; teardown always runs. Safe if Serve never
// ran (handler-only / Caddy). Idempotent.
func (server *Server) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	// Cancel before locking so a slow/hung Reload build unblocks promptly.
	if server.serverCancel != nil {
		server.serverCancel()
	}

	server.mutex.Lock()
	old := server.instance.Swap(nil)
	oldCancel := server.cancel
	server.cancel = nil
	var unownedSticky []func() error
	if !server.adoptedOnce && len(server.config.onClose) > 0 {
		unownedSticky = slices.Clone(server.config.onClose)
		server.adoptedOnce = true
	}
	server.mutex.Unlock()

	// Cancel instance explicitly as well (no-op if already cancelled via serverCtx).
	if oldCancel != nil {
		oldCancel()
	}

	var closeErr error
	if old != nil {
		old.waitInFlight(ctx)
		if err := old.Close(); err != nil {
			server.config.Logger.Warn("error closing instance providers on shutdown", slog.Any("error", err))
			closeErr = err
		}
	} else if len(unownedSticky) > 0 {
		if err := onCloseFunc(&unownedSticky)(); err != nil {
			server.config.Logger.Warn("error running server onClose on shutdown", slog.Any("error", err))
			closeErr = err
		}
	}

	server.retireWG.Wait()
	return closeErr
}

// Stop is immediate teardown: no drain wait, then the same path as [Shutdown].
func (server *Server) Stop() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = server.Shutdown(ctx)
}

// retire cancels an instance, waits for in-flight requests (or grace), then Closes.
// Caller must not hold server.mutex.
func (server *Server) retire(old *Instance, oldCancel context.CancelFunc, graceCtx context.Context) {
	if old == nil {
		return
	}
	if oldCancel != nil {
		oldCancel()
	}
	old.waitInFlight(graceCtx)
	if err := old.Close(); err != nil {
		server.config.Logger.Warn("error closing previous instance providers", slog.Any("error", err))
	}
}
