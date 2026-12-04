package xtemplate

import (
	"context"
	"fmt"
	"iter"
	"math"
	"net/http"
	"strings"
	"time"
)

// dotFlushProvider contributes .Flush. It stores the instance context in Init
// so Sleep/Repeat/WaitForServerStop can observe reload/stop without receiving
// that context on every Value call.
type dotFlushProvider struct {
	serverCtx context.Context
}

func (dotFlushProvider) FieldName() string { return "Flush" }
func (dotFlushProvider) Prototype() any    { return &DotFlush{} }

func (p *dotFlushProvider) Init(ctx context.Context) error {
	p.serverCtx = ctx
	return nil
}

func (p *dotFlushProvider) Value(w http.ResponseWriter, r *http.Request) (any, error) {
	f, ok := flushingWriter(w)
	if !ok {
		return &DotFlush{}, fmt.Errorf("response writer could not cast to http.Flusher")
	}
	return &DotFlush{flusher: f, serverCtx: p.serverCtx, requestCtx: r.Context()}, nil
}

// flushingWriter returns a writer that can push buffered bytes to the client.
// A direct http.Flusher is used as-is. Caddy v2.11.7's middleware recorder
// implements FlushError and Unwrap instead of http.Flusher, so a type assertion
// fails; http.ResponseController walks that chain.
func flushingWriter(w http.ResponseWriter) (flusher, bool) {
	if f, ok := w.(flusher); ok {
		return f, true
	}
	if !canFlush(w) {
		return nil, false
	}
	return responseControllerFlusher{ResponseWriter: w}, true
}

// canFlush reports whether http.ResponseController can flush w, without flushing.
// The walk matches ResponseController.Flush: FlushError, then http.Flusher, then
// Unwrap.
func canFlush(w http.ResponseWriter) bool {
	for i := 0; i < 16 && w != nil; i++ {
		switch t := w.(type) {
		case interface{ FlushError() error }:
			return true
		case http.Flusher:
			return true
		case interface{ Unwrap() http.ResponseWriter }:
			w = t.Unwrap()
		default:
			return false
		}
	}
	return false
}

// responseControllerFlusher flushes through http.ResponseController so writers
// that only expose FlushError or Unwrap still stream. Flush's signature has no
// error; a failure here is the same as a no-op Flush on a writer that cannot
// push bytes.
type responseControllerFlusher struct {
	http.ResponseWriter
}

func (f responseControllerFlusher) Flush() {
	_ = http.NewResponseController(f.ResponseWriter).Flush()
}

func (dotFlushProvider) Finalize(v any, err error) error {
	if err == nil {
		v.(*DotFlush).flusher.Flush()
	}
	return err
}

var (
	_ DotProvider = (*dotFlushProvider)(nil)
	_ Initializer = (*dotFlushProvider)(nil)
	_ Finalizer   = (*dotFlushProvider)(nil)
)

type flusher interface {
	http.ResponseWriter
	http.Flusher
}

// DotFlush is used as the .Flush field for flushing template handlers (SSE).
type DotFlush struct {
	flusher               flusher
	serverCtx, requestCtx context.Context
}

// SendSSE formats and flushes a Server-Sent Events message using 1-4 args:
// event, data, id, retry. When event is non-empty and data is empty, an empty
// "data:" line is still emitted so browser EventSource listeners fire.
func (f *DotFlush) SendSSE(args ...string) (string, error) {
	var event, data, id, retry string
	switch len(args) {
	case 4:
		retry = args[3]
		fallthrough
	case 3:
		id = args[2]
		fallthrough
	case 2:
		data = args[1]
		fallthrough
	case 1:
		event = args[0]
	default:
		return "", fmt.Errorf("wrong number of args provided. got %d, need 1-4", len(args))
	}
	written := false
	if event != "" {
		if _, err := fmt.Fprintf(f.flusher, "event: %s\n", sseFirstLine(event)); err != nil {
			return "", err
		}
		written = true
	}
	if data != "" {
		normalized := sseLineNormalizer.Replace(data)
		for _, line := range strings.Split(normalized, "\n") {
			if _, err := fmt.Fprintf(f.flusher, "data: %s\n", line); err != nil {
				return "", err
			}
			written = true
		}
	} else if event != "" {
		// WHATWG SSE §9.2.6 discards events when no data field is present;
		// emit an empty data line so named events dispatch with e.data == "".
		if _, err := fmt.Fprintf(f.flusher, "data:\n"); err != nil {
			return "", err
		}
		written = true
	}
	if id != "" {
		if _, err := fmt.Fprintf(f.flusher, "id: %s\n", sseFirstLine(id)); err != nil {
			return "", err
		}
		written = true
	}
	if retry != "" {
		if _, err := fmt.Fprintf(f.flusher, "retry: %s\n", sseFirstLine(retry)); err != nil {
			return "", err
		}
		written = true
	}
	if written {
		if _, err := fmt.Fprintf(f.flusher, "\n"); err != nil {
			return "", err
		}
		f.flusher.Flush()
	}
	return "", nil
}

var sseLineNormalizer = strings.NewReplacer("\r\n", "\n", "\r", "\n")

func sseFirstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// Flush flushes any content waiting to be written to the client.
func (f *DotFlush) Flush() string {
	f.flusher.Flush()
	return ""
}

// Repeat generates numbers from 0 through max (inclusive), using math.MaxInt
// if no max is provided. Stops early if the request or server context is
// cancelled, or if max < 0.
func (f *DotFlush) Repeat(max ...int) iter.Seq[int] {
	limit := math.MaxInt
	if len(max) > 0 {
		limit = max[0]
	}
	return func(yield func(int) bool) {
		if limit < 0 {
			return
		}
		for i := 0; ; i++ {
			if f.requestCtx.Err() != nil || f.serverCtx.Err() != nil {
				return
			}
			if !yield(i) {
				return
			}
			if i == limit {
				return
			}
		}
	}
}

// Sleep sleeps for ms milliseconds. Template execution is aborted if the
// request is canceled or the server receives a stop signal.
func (f *DotFlush) Sleep(ms int) (string, error) {
	select {
	case <-time.After(time.Duration(ms) * time.Millisecond):
		return "", nil
	case <-f.requestCtx.Done():
		return "", ReturnError{}
	case <-f.serverCtx.Done():
		return "", ReturnError{}
	}
}

// WaitForServerStop blocks template execution until the server receives a stop
// signal, then continues to allow sending a final response before the request
// is closed. Template execution is aborted if the client cancels the request.
func (f *DotFlush) WaitForServerStop() (string, error) {
	select {
	case <-f.requestCtx.Done():
		return "", ReturnError{}
	case <-f.serverCtx.Done():
		return "", nil
	}
}
