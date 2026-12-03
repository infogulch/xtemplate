package xtemplate

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// buildServer builds a Server from an in-memory template fs and any extra
// options, failing the test if construction fails.
func buildServer(t *testing.T, files map[string]string, opts ...Option) *Server {
	t.Helper()
	fs := newMemFS(t, files)
	cfg, err := New().Options(append([]Option{WithTemplateFS(fs)}, opts...)...)
	if err != nil {
		t.Fatalf("failed to apply options: %v", err)
	}
	server, err := cfg.Server()
	if err != nil {
		t.Fatalf("failed to build server: %v", err)
	}
	return server
}

// TestServe_ReturnsOnCtxCancel verifies that cancelling Config.Ctx shuts down
// the running server so Serve returns instead of blocking forever.
func TestServe_ReturnsOnCtxCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	srv := buildServer(t, map[string]string{"index.html": "ok"}, WithContext(ctx))

	done := make(chan error, 1)
	go func() { done <- srv.Serve("127.0.0.1:0") }()

	// Give Serve a moment to start listening, then cancel.
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve returned %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after Ctx cancel")
	}

	if srv.Instance() != nil {
		t.Error("Instance() non-nil after Serve returned on cancel, want nil")
	}
}

func TestShutdown_IdempotentAnd503(t *testing.T) {
	srv := buildServer(t, map[string]string{"index.html": "ok"})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
	srv.Stop() // also idempotent with Shutdown

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
}

func TestStop_CancelsInstanceCtxWithoutParentCancel(t *testing.T) {
	// Embedder leaves Config.Ctx live; Stop must still cancel instance work.
	parent := context.Background()
	srv := buildServer(t, map[string]string{
		"index.html": "ok",
		// Initial Flush signals the test that WaitForServerStop is about to block.
		"sse.html": `{{define "SSE /wait"}}{{.Flush.Flush}}{{.Flush.WaitForServerStop}}data: bye{{printf "\n\n"}}{{end}}`,
	}, WithContext(parent))

	// Parent Config.Ctx must still be live after Stop for this test's point.
	select {
	case <-parent.Done():
		t.Fatal("Config.Ctx should still be live before Stop")
	default:
	}

	body := runSSEUntilStop(t, srv.Instance(), "/wait", func() {
		select {
		case <-parent.Done():
			t.Error("Config.Ctx was cancelled; Stop should not require parent cancel")
		default:
		}
		srv.Stop()
	})
	if !strings.Contains(body, "data: bye") {
		t.Fatalf("body = %q, want final data: bye after WaitForServerStop", body)
	}

	select {
	case <-parent.Done():
		t.Error("Config.Ctx should remain live after Stop")
	default:
	}
}

func TestReload_RetiresOldInstanceEarlyWhenIdle(t *testing.T) {
	srv := buildServer(t, map[string]string{"index.html": "V1"})
	defer srv.Stop()

	start := time.Now()
	if err := srv.Reload(WithTemplateFS(newMemFS(t, map[string]string{"index.html": "V2"}))); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	elapsed := time.Since(start)
	// Grace is 5s; idle retire must not burn most of it.
	if elapsed > 500*time.Millisecond {
		t.Fatalf("idle Reload retire took %v, want << defaultGrace", elapsed)
	}

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(w.Body.String(), "V2") {
		t.Fatalf("body = %q, want V2", w.Body.String())
	}
}

func TestReload_AllowsInFlightSSEFinalWrite(t *testing.T) {
	fs := func(marker string) map[string]string {
		return map[string]string{
			"index.html": marker,
			"sse.html":   `{{define "SSE /wait"}}{{.Flush.Flush}}{{.Flush.WaitForServerStop}}data: done{{printf "\n\n"}}{{end}}`,
		}
	}
	srv := buildServer(t, fs("before"))
	defer srv.Stop()

	body := runSSEUntilStop(t, srv.Instance(), "/wait", func() {
		if err := srv.Reload(WithTemplateFS(newMemFS(t, fs("after")))); err != nil {
			t.Errorf("Reload: %v", err)
		}
	})
	if !strings.Contains(body, "data: done") {
		t.Fatalf("old SSE body = %q, want final event after instance cancel", body)
	}

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(w.Body.String(), "after") {
		t.Fatalf("new instance body = %q, want after", w.Body.String())
	}
}

func TestShutdown_DrainsInFlightHandler(t *testing.T) {
	srv := buildServer(t, map[string]string{
		"index.html": "ok",
		"sse.html":   `{{define "SSE /wait"}}{{.Flush.Flush}}{{.Flush.WaitForServerStop}}data: drained{{printf "\n\n"}}{{end}}`,
	})

	body := runSSEUntilStop(t, srv.Instance(), "/wait", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
	if !strings.Contains(body, "data: drained") {
		t.Fatalf("body = %q, want drained final event", body)
	}

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
}

func TestReload_AfterStopFails(t *testing.T) {
	srv := buildServer(t, map[string]string{"index.html": "ok"})
	srv.Stop()
	if err := srv.Reload(); err == nil {
		t.Fatal("Reload after Stop: want error")
	}
}

// runSSEUntilStop starts an SSE request on inst that blocks in WaitForServerStop
// (template must Flush first so we can observe start), then runs stopFn and
// returns the response body.
func runSSEUntilStop(t *testing.T, inst *Instance, path string, stopFn func()) string {
	t.Helper()
	if inst == nil {
		t.Fatal("instance is nil")
	}

	started := make(chan struct{})
	done := make(chan string, 1)
	go func() {
		w := &blockingSSERecorder{started: started}
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Accept", "text/event-stream")
		inst.ServeHTTP(w, r)
		done <- w.Body.String()
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE handler did not start")
	}

	// Let the template reach WaitForServerStop after the initial Flush.
	time.Sleep(20 * time.Millisecond)
	stopFn()

	select {
	case body := <-done:
		return body
	case <-time.After(2 * time.Second):
		t.Fatal("SSE handler did not finish after stop")
		return ""
	}
}

// blockingSSERecorder implements http.ResponseWriter and http.Flusher and
// signals when the first write or flush occurs.
type blockingSSERecorder struct {
	HeaderMap http.Header
	Body      strings.Builder
	Code      int
	started   chan struct{}
	once      sync.Once
}

func (w *blockingSSERecorder) Header() http.Header {
	if w.HeaderMap == nil {
		w.HeaderMap = make(http.Header)
	}
	return w.HeaderMap
}

func (w *blockingSSERecorder) Write(b []byte) (int, error) {
	w.signalStarted()
	if w.Code == 0 {
		w.Code = http.StatusOK
	}
	return w.Body.Write(b)
}

func (w *blockingSSERecorder) WriteHeader(statusCode int) {
	w.Code = statusCode
}

func (w *blockingSSERecorder) Flush() {
	w.signalStarted()
}

func (w *blockingSSERecorder) signalStarted() {
	w.once.Do(func() {
		if w.started != nil {
			close(w.started)
		}
	})
}

var (
	_ http.ResponseWriter = (*blockingSSERecorder)(nil)
	_ http.Flusher        = (*blockingSSERecorder)(nil)
)

func TestServer_ConcurrentServeHTTPAndReload_Zero500s(t *testing.T) {
	srv := buildServer(t, map[string]string{"index.html": "v0"})

	stop := make(chan struct{})
	var errs atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					w := httptest.NewRecorder()
					srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
					if w.Code != http.StatusOK {
						errs.Add(1)
					}
				}
			}
		}()
	}

	for i := 1; i <= 10; i++ {
		if err := srv.Reload(WithTemplateFS(newMemFS(t, map[string]string{"index.html": "ok"}))); err != nil {
			t.Fatalf("Reload %d: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()

	if n := errs.Load(); n != 0 {
		t.Fatalf("observed %d non-200 responses during concurrent Reload", n)
	}
}
