package xtemplate

// This file contains different types of 'http.Handler's used by xtemplate.

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/afero"
)

var bufPool = sync.Pool{
	New: func() any {
		return new(bytes.Buffer)
	},
}

func putBuf(buf *bytes.Buffer) {
	if buf.Cap() <= 256<<10 {
		bufPool.Put(buf)
	}
}

func bufferingTemplateHandler(server *Instance, tmpl *template.Template) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		buf := bufPool.Get().(*bytes.Buffer)
		buf.Reset()
		// Finalize calls WriteHeader before buf is written. Attach render state to
		// the request first so commit and Finalizer plugins can inspect buf/status.
		r, st := attachRenderBuf(r, buf)
		defer func() {
			st.renderBuf = nil
			putBuf(buf)
		}()

		dot, err := server.bufferDot.value(w, r)
		if err != nil {
			Logger(r.Context()).Error("failed to initialize dot value", slog.Any("error", err))
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}

		cleaned := false
		defer func() {
			if !cleaned {
				if p := recover(); p != nil {
					_ = server.bufferDot.cleanup(dot, fmt.Errorf("panic executing template: %v", p))
					panic(p)
				}
			}
		}()

		err = tmpl.Execute(buf, dot.boxed)

		cleaned = true
		if err = server.bufferDot.cleanup(dot, err); err != nil {
			if errors.Is(err, errResponseServed) {
				// ServeContent or RespondWith already decided the full response;
				// do not append the main template buffer.
				return
			}
			var es StatusError
			if errors.As(err, &es) {
				// Finalize already applied the intended status; do not overwrite with 500.
				Logger(r.Context()).Warn("template returned error status", slog.Int("status", int(es)), slog.Any("error", err))
				return
			}
			Logger(r.Context()).Warn("error executing template", slog.Any("error", err))
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}

		_, _ = w.Write(buf.Bytes())
	}
}

func flushingTemplateHandler(server *Instance, tmpl *template.Template) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// SSE routes only serve text/event-stream. Negotiate Accept (RFC 7231):
		// require an explicit text/event-stream entry with q > 0. Do not treat
		// missing Accept or */* as enough — that would turn browser navigations
		// into hanging streams.
		if !acceptsEventStream(r.Header["Accept"]) {
			http.Error(w, "SSE endpoint", http.StatusNotAcceptable)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")

		dot, err := server.flusherDot.value(w, r)
		if err != nil {
			Logger(r.Context()).Error("failed to initialize dot value", slog.Any("error", err))
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}

		cleaned := false
		defer func() {
			if !cleaned {
				if p := recover(); p != nil {
					_ = server.flusherDot.cleanup(dot, fmt.Errorf("panic executing template: %v", p))
					panic(p)
				}
			}
		}()

		err = tmpl.Execute(w, dot.boxed)

		cleaned = true
		if err = server.flusherDot.cleanup(dot, err); err != nil {
			// Stream may already have headers/body; do not call http.Error (would
			// append a spurious 500 body). StatusError cannot change SSE status
			// after Content-Type is set; log only.
			var es StatusError
			if errors.As(err, &es) {
				Logger(r.Context()).Info("SSE template returned error status after stream start", slog.Int("status", int(es)), slog.Any("error", err))
			} else {
				Logger(r.Context()).Info("error executing template", slog.Any("error", err))
			}
			return
		}
	}
}

func staticFileHandler(fs afero.Fs, fileinfo *fileInfo) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		urlpath := path.Clean(r.URL.Path)
		if urlpath != fileinfo.identityPath {
			// should not happen; we only add handlers for existent files
			Logger(r.Context()).LogAttrs(r.Context(), slog.LevelWarn, "tried to serve a file that doesn't exist")
			http.NotFound(w, r)
			return
		}

		// If the request provides a hash, check that it matches. If not, we don't have that file.
		queryhash := r.URL.Query().Get("hash")
		if queryhash != "" && queryhash != fileinfo.hash {
			Logger(r.Context()).LogAttrs(r.Context(), slog.LevelDebug, "request for file with wrong hash query parameter", slog.String("expected", fileinfo.hash), slog.String("queryhash", queryhash))
			http.NotFound(w, r)
			return
		}

		// negotiate encoding between the client's q value preference and fileinfo.encodings ordering (prefer earlier listed encodings first)
		encoding, err := negotiateEncoding(r.Header["Accept-Encoding"], fileinfo.encodings)
		if encoding == nil {
			// The client refused every encoding we can serve (e.g. identity;q=0
			// with no acceptable alternative); per RFC 7231 respond 406.
			Logger(r.Context()).LogAttrs(r.Context(), slog.LevelDebug, "no acceptable encoding for request", slog.Any("error", err))
			http.Error(w, "not acceptable", http.StatusNotAcceptable)
			return
		}
		if err != nil {
			// We still selected an encoding despite an anomaly (e.g. identity missing).
			Logger(r.Context()).LogAttrs(r.Context(), slog.LevelWarn, "encoding negotiation anomaly", slog.Any("error", err))
		}

		if log := Logger(r.Context()); log.Enabled(r.Context(), slog.LevelDebug) {
			log.LogAttrs(r.Context(), slog.LevelDebug, "serving file request", slog.String("encoding", encoding.encoding), slog.String("contenttype", fileinfo.contentType))
		}
		file, err := fs.Open(encoding.path)
		if err != nil {
			Logger(r.Context()).LogAttrs(r.Context(), slog.LevelWarn, "failed to open file", slog.Any("error", err), slog.String("encoding.path", encoding.path), slog.String("requestpath", r.URL.Path))
			http.Error(w, "internal server error", 500)
			return
		}
		defer func() { _ = file.Close() }()

		// check if file was modified since loading it
		{
			stat, err := file.Stat()
			if err != nil {
				Logger(r.Context()).LogAttrs(r.Context(), slog.LevelError, "error getting stat of file", slog.Any("error", err))
			} else if modtime := stat.ModTime(); !modtime.Equal(encoding.modtime) {
				Logger(r.Context()).LogAttrs(r.Context(), slog.LevelWarn, "file maybe modified since loading", slog.Time("expected-modtime", encoding.modtime), slog.Time("actual-modtime", modtime))
			}
		}

		etag := fileinfo.hash
		if encoding.encoding != "identity" {
			etag += "-" + encoding.encoding
		}
		w.Header().Add("Etag", `"`+etag+`"`)
		w.Header().Add("Content-Type", fileinfo.contentType)
		if encoding.encoding != "identity" {
			w.Header().Add("Content-Encoding", encoding.encoding)
		}
		w.Header().Add("Vary", "Accept-Encoding")
		if queryhash != "" {
			// Cache aggressively when disambiguated by a valid content hash.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		// Pass the underlying *os.File to ServeContent when possible so net/http
		// can serve via sendfile(2). net.sendFile only engages when the reader
		// implements syscall.Conn; *os.File does, but afero.BasePathFs (xtemplate's
		// default) wraps it in *afero.BasePathFile, which does not.
		reader := file.(io.ReadSeeker)
		if osf, ok := osFile(file); ok {
			reader = osf
		}
		http.ServeContent(w, r, encoding.path, encoding.modtime, reader)
	}
}

// osFile unwraps an afero.File down to its underlying *os.File, if any, so that
// http.ServeContent can use sendfile(2): net.sendFile requires a reader that
// implements syscall.Conn, which *os.File satisfies but afero wrappers do not.
// Wrappers like *BasePathFile embed the source File, so unwrap recursively.
func osFile(f afero.File) (*os.File, bool) {
	for {
		switch v := f.(type) {
		case *os.File:
			return v, true
		case *afero.BasePathFile:
			f = v.File
		default:
			return nil, false
		}
	}
}

// acceptsEventStream reports whether Accept allows text/event-stream with q > 0.
// Media type matching is case-insensitive. Only an explicit text/event-stream
// type counts — wildcards (*/* or text/*), missing Accept, and q=0 are rejected
// so SSE-only routes do not hang ordinary browser navigations.
//
// Multiple Accept header lines are combined, same as negotiateEncoding.
func acceptsEventStream(acceptHeaders []string) bool {
	for _, header := range acceptHeaders {
		for _, tok := range strings.Split(header, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			parts := strings.Split(tok, ";")
			mediaType := strings.TrimSpace(parts[0])
			if !strings.EqualFold(mediaType, "text/event-stream") {
				continue
			}
			q := 1.0
			for _, p := range parts[1:] {
				p = strings.TrimSpace(p)
				// Parameter names are case-insensitive (RFC 7231).
				if len(p) >= 2 && strings.EqualFold(p[:2], "q=") {
					if parsed, err := strconv.ParseFloat(strings.TrimSpace(p[2:]), 64); err == nil {
						q = parsed
					}
					break
				}
			}
			return q > 0
		}
	}
	return false
}

// negotiateEncoding selects which of the available encodings to serve based on
// the request's Accept-Encoding header(s), following RFC 7231 §5.3.4. It honors
// q values (q=0 means "not acceptable") and the "*" wildcard. identity is
// acceptable by default unless specifically refused via identity;q=0 or, when no
// identity entry is present, *;q=0.
//
// Among acceptable encodings the highest q wins; q values within 0.1 of each
// other are treated as a tie and broken toward the encoding listed earlier in
// encodings (which is size-ascending, so smaller payloads are preferred). It
// returns nil when the client accepts nothing we can serve, so the caller can
// respond 406 Not Acceptable.
func negotiateEncoding(acceptHeaders []string, encodings []encodingInfo) (*encodingInfo, error) {
	if len(encodings) == 0 {
		return nil, fmt.Errorf("impossible condition, fileInfo contains no encodings")
	}

	// Parse the header(s) into explicit per-coding q values plus an optional
	// wildcard q that applies to any coding not named explicitly.
	explicit := map[string]float64{}
	starQ, hasStar := 0.0, false
	for _, header := range acceptHeaders {
		for _, tok := range strings.Split(header, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			parts := strings.Split(tok, ";")
			coding := strings.ToLower(strings.TrimSpace(parts[0]))
			if coding == "" {
				continue
			}
			q := 1.0 // default when no q parameter is given
			for _, p := range parts[1:] {
				p = strings.TrimSpace(p)
				if len(p) >= 2 && strings.EqualFold(p[:2], "q=") {
					if parsed, perr := strconv.ParseFloat(strings.TrimSpace(p[2:]), 64); perr == nil {
						q = parsed
						break
					}
				}
			}
			if coding == "*" {
				starQ, hasStar = q, true
			} else {
				explicit[coding] = q
			}
		}
	}

	// qOf returns the negotiated q for an available coding and whether it is
	// acceptable. identity gets a 0.0 baseline (so any explicitly-requested coding
	// outranks it) but remains acceptable unless specifically refused.
	qOf := func(coding string) (q float64, acceptable bool) {
		if v, ok := explicit[coding]; ok {
			return v, v > 0
		}
		if hasStar {
			return starQ, starQ > 0
		}
		if coding == "identity" {
			return 0, true
		}
		return 0, false
	}

	identityIdx := -1
	for i, e := range encodings {
		if e.encoding == "identity" {
			identityIdx = i
			break
		}
	}

	var err error
	bestIdx, bestQ := -1, 0.0
	if identityIdx >= 0 {
		if q, ok := qOf("identity"); ok {
			bestIdx, bestQ = identityIdx, q
		}
	} else {
		// identity should always be present for served files; note the anomaly
		// but still try to pick an acceptable alternative below.
		err = fmt.Errorf("identity encoding missing")
	}

	for i, e := range encodings {
		if i == identityIdx {
			continue
		}
		q, ok := qOf(e.encoding)
		if !ok {
			continue
		}
		if bestIdx == -1 {
			bestIdx, bestQ = i, q
			continue
		}
		if q-bestQ > 0.1 || (math.Abs(q-bestQ) <= 0.1 && i < bestIdx) {
			bestIdx, bestQ = i, q
		}
	}

	if bestIdx == -1 {
		if err == nil {
			err = fmt.Errorf("no acceptable encoding")
		}
		return nil, err
	}
	return &encodings[bestIdx], err
}
