package xtemplate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Layer 1: SendSSE event framing.
//
// SendSSE is almost pure formatting logic, so it is exercised directly against
// an httptest.ResponseRecorder (which satisfies the unexported flusher
// interface) without standing up a server. These cases pin the exact wire bytes
// of the event stream, the multi-line data behavior, and the newline-injection
// guard that strips anything after the first line of event/id/retry.
// ---------------------------------------------------------------------------

func TestSendSSE(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    string
		wantErr bool
	}{
		{"event only", []string{"hello"}, "event: hello\ndata:\n\n", false},
		{"event and empty data emits empty data line", []string{"hello", ""}, "event: hello\ndata:\n\n", false},
		{"event and data", []string{"update", "payload"}, "event: update\ndata: payload\n\n", false},
		{"data only with empty event", []string{"", "line"}, "data: line\n\n", false},
		{"multiline data emits one data line each", []string{"", "a\nb\nc"}, "data: a\ndata: b\ndata: c\n\n", false},
		{"all four fields in order", []string{"ev", "d", "42", "3000"}, "event: ev\ndata: d\nid: 42\nretry: 3000\n\n", false},

		// Newline-injection guard: event/id/retry keep only their first line, so a
		// crafted value cannot smuggle in an extra SSE field (both \n and bare \r).
		{"event newline injection stripped", []string{"ev\ninjected: x"}, "event: ev\ndata:\n\n", false},
		{"event CR injection stripped", []string{"ev\rinjected: x"}, "event: ev\ndata:\n\n", false},
		{"id newline injection stripped", []string{"", "", "id1\ninjected: x"}, "id: id1\n\n", false},
		{"id CR injection stripped", []string{"", "", "id1\r\ninjected: x"}, "id: id1\n\n", false},
		{"retry newline injection stripped", []string{"", "", "", "5000\ninjected: x"}, "retry: 5000\n\n", false},
		{"retry CR injection stripped", []string{"", "", "", "5000\rinjected: x"}, "retry: 5000\n\n", false},
		{"data CR and CRLF split into data lines", []string{"", "a\rb\r\nc"}, "data: a\ndata: b\ndata: c\n\n", false},

		// All-empty args write nothing at all (the `written` guard), so no trailing
		// blank line and no flush.
		{"all empty writes nothing", []string{""}, "", false},
		{"four empty args write nothing", []string{"", "", "", ""}, "", false},

		// Arg-count validation.
		{"zero args errors", []string{}, "", true},
		{"five args errors", []string{"a", "b", "c", "d", "e"}, "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			f := &DotFlush{flusher: rec}

			_, err := f.SendSSE(tt.args...)

			if tt.wantErr {
				if err == nil {
					t.Fatalf("SendSSE(%q) error = nil, want an error", tt.args)
				}
			} else if err != nil {
				t.Fatalf("SendSSE(%q) error = %v, want nil", tt.args, err)
			}

			if got := rec.Body.String(); got != tt.want {
				t.Errorf("body = %q, want %q", got, tt.want)
			}

			// SendSSE flushes exactly when it writes something.
			wantFlushed := tt.want != ""
			if rec.Flushed != wantFlushed {
				t.Errorf("flushed = %v, want %v", rec.Flushed, wantFlushed)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Layer 2: lifecycle helpers and context cancellation.
//
// Repeat, Sleep, and WaitForServerStop all key off the request and server
// contexts. These are constructed directly with controllable contexts (the test
// lives in package xtemplate, so the unexported fields are reachable) because
// cancellation behavior can't be exercised over the wire.
// ---------------------------------------------------------------------------

// newDotFlush builds a DotFlush wired to a throwaway recorder and the given
// request/server contexts.
func newDotFlush(reqCtx, srvCtx context.Context) *DotFlush {
	return &DotFlush{
		flusher:    httptest.NewRecorder(),
		requestCtx: reqCtx,
		serverCtx:  srvCtx,
	}
}

func TestRepeat_YieldsBoundedSequence(t *testing.T) {
	f := newDotFlush(context.Background(), context.Background())

	var got []int
	for i := range f.Repeat(3) {
		got = append(got, i)
	}

	want := []int{0, 1, 2, 3}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Repeat(3) yielded %v, want %v", got, want)
	}

	var neg []int
	for i := range f.Repeat(-1) {
		neg = append(neg, i)
	}
	if len(neg) != 0 {
		t.Errorf("Repeat(-1) yielded %v, want empty", neg)
	}
}

func TestRepeat_StopsOnRequestCancel(t *testing.T) {
	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := newDotFlush(reqCtx, context.Background())

	var got []int
	for i := range f.Repeat() {
		got = append(got, i)
		if i == 1 {
			cancel()
		}
	}
	want := []int{0, 1}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Repeat() after request cancel yielded %v, want %v", got, want)
	}
}

func TestRepeat_StopsOnServerCancel(t *testing.T) {
	srvCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := newDotFlush(context.Background(), srvCtx)

	var got []int
	for i := range f.Repeat() {
		got = append(got, i)
		if i == 1 {
			cancel()
		}
	}
	want := []int{0, 1}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Repeat() after server cancel yielded %v, want %v", got, want)
	}
}

func TestSleep_ReturnsAfterDuration(t *testing.T) {
	f := newDotFlush(context.Background(), context.Background())

	s, err := f.Sleep(1)
	if err != nil {
		t.Fatalf("Sleep error = %v, want nil", err)
	}
	if s != "" {
		t.Errorf("Sleep returned %q, want empty string", s)
	}
}

func TestSleep_RequestCancelReturnsReturnError(t *testing.T) {
	reqCtx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newDotFlush(reqCtx, context.Background())

	// A long sleep would block, but the already-cancelled request context wins.
	if _, err := f.Sleep(60_000); !isReturnError(err) {
		t.Errorf("Sleep error = %v, want ReturnError", err)
	}
}

func TestSleep_ServerCancelReturnsReturnError(t *testing.T) {
	srvCtx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newDotFlush(context.Background(), srvCtx)

	if _, err := f.Sleep(60_000); !isReturnError(err) {
		t.Errorf("Sleep error = %v, want ReturnError", err)
	}
}

func TestWaitForServerStop_RequestCancelReturnsReturnError(t *testing.T) {
	reqCtx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newDotFlush(reqCtx, context.Background())

	// Client disconnect: the handler should abort, signalled by ReturnError.
	if _, err := f.WaitForServerStop(); !isReturnError(err) {
		t.Errorf("WaitForServerStop error = %v, want ReturnError", err)
	}
}

func TestWaitForServerStop_ServerStopReturnsNil(t *testing.T) {
	srvCtx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newDotFlush(context.Background(), srvCtx)

	// Server shutdown: this is a normal completion, not an abort.
	if _, err := f.WaitForServerStop(); err != nil {
		t.Errorf("WaitForServerStop error = %v, want nil", err)
	}
}

func isReturnError(err error) bool {
	_, ok := err.(ReturnError)
	return ok
}

// ---------------------------------------------------------------------------
// Layer 3: end-to-end streaming through the flushing handler.
//
// These go through Instance.ServeHTTP so they cover the real SSE handler:
// the Accept gate, incremental flushing (bytes reach the client between events
// rather than buffered to the end), and cancellation when the client
// disconnects mid-stream. hurl reads the whole body at once and cannot observe
// either property.
// ---------------------------------------------------------------------------

// flushRecorder snapshots the response body on every Flush so a test can assert
// that content is delivered incrementally. It embeds an httptest.ResponseRecorder
// and overrides Flush; the embedded recorder supplies Header/Write/WriteHeader,
// so it still satisfies the handler's flusher interface.
type flushRecorder struct {
	*httptest.ResponseRecorder
	mu        sync.Mutex
	snapshots []string
}

func newFlushRecorder() *flushRecorder {
	return &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
}

func (f *flushRecorder) Flush() {
	f.mu.Lock()
	f.snapshots = append(f.snapshots, f.Body.String())
	f.mu.Unlock()
	f.ResponseRecorder.Flush()
}

func (f *flushRecorder) snapshotCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.snapshots)
}

func (f *flushRecorder) snapshotAt(i int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.snapshots) {
		return ""
	}
	return f.snapshots[i]
}

func TestServeHTTP_SSE_RequiresEventStreamAccept(t *testing.T) {
	inst := buildInstance(t, map[string]string{
		"feed.html": `{{define "SSE /events"}}{{range .Flush.Repeat 1}}data: {{.}}{{printf "\n\n"}}{{$.Flush.Flush}}{{end}}{{end}}`,
	})

	// Without the SSE Accept header the flushing handler refuses with 406.
	w := doRequest(inst, http.MethodGet, "/events")
	if w.Code != http.StatusNotAcceptable {
		t.Errorf("status = %d, want %d", w.Code, http.StatusNotAcceptable)
	}
}

// TestServeHTTP_SSE_ErrorAfterStreamDoesNotWrite500 ensures cleanup does not
// call http.Error after the SSE stream has started (would corrupt the body).
func TestServeHTTP_SSE_ErrorAfterStreamDoesNotWrite500(t *testing.T) {
	inst := buildInstance(t, map[string]string{
		"feed.html": `{{define "SSE /events"}}data: hi{{printf "\n\n"}}{{$.Flush.Flush}}{{failf "boom"}}{{end}}`,
	})

	fr := newFlushRecorder()
	r := httptest.NewRequest(http.MethodGet, "/events", nil)
	r.Header.Set("Accept", "text/event-stream")
	inst.ServeHTTP(fr, r)

	body := fr.Body.String()
	if !strings.Contains(body, "data: hi") {
		t.Errorf("body = %q, want streamed event", body)
	}
	if strings.Contains(strings.ToLower(body), "internal server error") {
		t.Errorf("body = %q must not contain http.Error 500 text after stream start", body)
	}
}

func TestServeHTTP_SSE_FlushesIncrementally(t *testing.T) {
	inst := buildInstance(t, map[string]string{
		"feed.html": `{{define "SSE /events"}}{{range .Flush.Repeat 2}}data: {{.}}{{printf "\n\n"}}{{$.Flush.Flush}}{{$.Flush.Sleep 5}}{{end}}{{end}}`,
	})

	fr := newFlushRecorder()
	r := httptest.NewRequest(http.MethodGet, "/events", nil)
	r.Header.Set("Accept", "text/event-stream")
	inst.ServeHTTP(fr, r)

	if fr.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", fr.Code, http.StatusOK)
	}
	if ct := fr.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q, want %q", ct, "text/event-stream")
	}

	// Headers are flushed upfront before template execution (snapshot 0), then
	// each event is flushed incrementally rather than dumped at end-of-handler.
	if n := fr.snapshotCount(); n < 3 {
		t.Fatalf("recorded %d flushes, want at least 3 (initial header flush + incremental events)", n)
	}
	if hdrFlush := fr.snapshotAt(0); hdrFlush != "" {
		t.Errorf("initial header flush = %q, want empty body", hdrFlush)
	}
	if first := fr.snapshotAt(1); first != "data: 0\n\n" {
		t.Errorf("first event flush = %q, want %q", first, "data: 0\n\n")
	}
	if first := fr.snapshotAt(1); strings.Contains(first, "data: 1") {
		t.Errorf("first event flush %q already contains the second event; content was buffered, not streamed", first)
	}

	// The complete stream still contains every event in order.
	body := fr.Body.String()
	for _, want := range []string{"data: 0", "data: 1", "data: 2"} {
		if !strings.Contains(body, want) {
			t.Errorf("final body = %q, want it to contain %q", body, want)
		}
	}
}

func TestServeHTTP_SSE_StopsWhenClientDisconnects(t *testing.T) {
	inst := buildInstance(t, map[string]string{
		// Unbounded stream: it only ends when a context is cancelled.
		"feed.html": `{{define "SSE /events"}}{{range .Flush.Repeat}}data: tick{{printf "\n\n"}}{{$.Flush.Flush}}{{$.Flush.Sleep 10}}{{end}}{{end}}`,
	})

	fr := newFlushRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest(http.MethodGet, "/events", nil).WithContext(ctx)
	r.Header.Set("Accept", "text/event-stream")

	done := make(chan struct{})
	go func() {
		inst.ServeHTTP(fr, r)
		close(done)
	}()

	// Wait until the stream has actually emitted an event (beyond the initial header flush).
	waitForCondition(t, 2*time.Second, func() bool { return fr.snapshotCount() > 1 })

	cancel() // simulate the client closing the connection

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE handler did not return after client disconnect")
	}
}

// flushErrorWriter mimics Caddy v2.11.7's middleware recorder: it is an
// http.ResponseWriter with FlushError and Unwrap, and it does not implement
// http.Flusher. A direct w.(http.Flusher) assertion fails.
type flushErrorWriter struct {
	http.ResponseWriter
	flushErrCalled bool
}

func (w *flushErrorWriter) FlushError() error {
	w.flushErrCalled = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *flushErrorWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// unwrapOnlyWriter does not implement Flusher or FlushError. Flush support
// comes from the unwrapped writer.
type unwrapOnlyWriter struct {
	http.ResponseWriter
	inner http.ResponseWriter
}

func (w *unwrapOnlyWriter) Unwrap() http.ResponseWriter { return w.inner }

func TestFlushingWriter_CaddyFlushError(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &flushErrorWriter{ResponseWriter: rec}
	if _, ok := any(w).(http.Flusher); ok {
		t.Fatal("test writer implements http.Flusher; it must not, or it no longer models Caddy's recorder")
	}

	f, ok := flushingWriter(w)
	if !ok {
		t.Fatal("flushingWriter rejected a FlushError writer")
	}
	f.Flush()
	if !w.flushErrCalled {
		t.Error("Flush did not call FlushError")
	}
	if !rec.Flushed {
		t.Error("FlushError did not flush the underlying recorder")
	}
}

func TestFlushingWriter_UnwrapOnly(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &unwrapOnlyWriter{ResponseWriter: rec, inner: rec}
	if _, ok := any(w).(http.Flusher); ok {
		t.Fatal("unwrap-only writer implements http.Flusher")
	}
	f, ok := flushingWriter(w)
	if !ok {
		t.Fatal("flushingWriter rejected an Unwrap-only writer")
	}
	_, _ = f.Write([]byte("data: hi\n\n"))
	f.Flush()
	if !rec.Flushed {
		t.Error("underlying recorder was not flushed")
	}
	if rec.Body.String() != "data: hi\n\n" {
		t.Errorf("body = %q", rec.Body.String())
	}
}

func TestFlushingWriter_RejectsNonFlusher(t *testing.T) {
	// Embedding the interface does not promote the concrete Flusher method.
	w := struct{ http.ResponseWriter }{httptest.NewRecorder()}
	if _, ok := flushingWriter(w); ok {
		t.Fatal("flushingWriter accepted a writer with no flush support")
	}
}

func TestServeHTTP_SSE_FlushesThroughFlushErrorWriter(t *testing.T) {
	inst := buildInstance(t, map[string]string{
		"feed.html": `{{define "SSE /events"}}{{.Flush.SendSSE "ping" "hello"}}{{end}}`,
	})

	rec := httptest.NewRecorder()
	w := &flushErrorWriter{ResponseWriter: rec}
	r := httptest.NewRequest(http.MethodGet, "/events", nil)
	r.Header.Set("Accept", "text/event-stream")
	inst.ServeHTTP(w, r)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %q", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !w.flushErrCalled || !rec.Flushed {
		t.Fatalf("flushErrCalled=%v rec.Flushed=%v; SSE did not flush through FlushError", w.flushErrCalled, rec.Flushed)
	}
	if body := rec.Body.String(); !strings.Contains(body, "event: ping") || !strings.Contains(body, "data: hello") {
		t.Errorf("body = %q, want SSE event", body)
	}
}

func TestServeHTTP_SSE_FlushesHeadersBeforeBlocking(t *testing.T) {
	inst := buildInstance(t, map[string]string{
		".reload.html": `{{define "SSE /reload"}}{{.Flush.WaitForServerStop}}{{.Flush.SendSSE "" "reload"}}{{end}}`,
	})
	srv := httptest.NewServer(inst)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	t.Cleanup(cancel)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/reload", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("GET /reload did not flush headers before blocking: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q, want %q", ct, "text/event-stream")
	}
}

type isFlushingProbe struct{}

func (isFlushingProbe) FieldName() string { return "Flushing" }
func (isFlushingProbe) Prototype() any    { return false }
func (isFlushingProbe) Value(_ http.ResponseWriter, r *http.Request) (any, error) {
	return IsFlushing(r.Context()), nil
}

func TestIsFlushing(t *testing.T) {
	if IsFlushing(nil) { //nolint:staticcheck // intentionally testing nil context safety
		t.Error("IsFlushing(nil) = true, want false")
	}
	if IsFlushing(context.Background()) {
		t.Error("IsFlushing(Background) = true, want false")
	}

	inst := buildInstance(t, map[string]string{
		"buf.html":   `flushing={{.Flushing}}`,
		".feed.html": `{{define "SSE /stream"}}{{.Flush.SendSSE "" (printf "flushing=%v" .Flushing)}}{{end}}`,
	}, WithPlugin(func() Plugin { return isFlushingProbe{} }))

	w := doRequest(inst, http.MethodGet, "/buf")
	if w.Code != http.StatusOK || w.Body.String() != "flushing=false" {
		t.Errorf("GET /buf = %d %q, want 200 flushing=false", w.Code, w.Body.String())
	}

	fr := newFlushRecorder()
	r := httptest.NewRequest(http.MethodGet, "/stream", nil)
	r.Header.Set("Accept", "text/event-stream")
	inst.ServeHTTP(fr, r)
	if fr.Code != http.StatusOK || !strings.Contains(fr.Body.String(), "data: flushing=true") {
		t.Errorf("SSE /stream = %d %q, want 200 data: flushing=true", fr.Code, fr.Body.String())
	}
}

// waitForCondition polls cond until it is true or the timeout elapses.
func waitForCondition(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("timed out waiting for condition")
}
