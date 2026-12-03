package xtemplate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"path"
	"strings"
	"time"
)

// Default media types for rendered and RespondWith responses.
const (
	htmlUTF8ContentType   = "text/html; charset=utf-8"
	plainUTF8ContentType  = "text/plain; charset=utf-8"
	octetStreamContentType = "application/octet-stream"
)

// errResponseServed is returned from [dotRespProvider.Finalize] when the
// response was fully decided outside the main template buffer — either by
// [DotResp.ServeContent] (eager write) or [DotResp.RespondWith] (deferred
// write in Finalize). Buffered handlers treat it as success and must not
// write the template buffer or call http.Error.
var errResponseServed = errors.New("response already served")

type dotRespProvider struct{}

func (dotRespProvider) FieldName() string { return "Resp" }
func (dotRespProvider) Prototype() any {
	return &DotResp{Header: make(http.Header)}
}
func (dotRespProvider) Value(w http.ResponseWriter, r *http.Request) (any, error) {
	return &DotResp{
		Header: make(http.Header),
		status: http.StatusOK,
		w:      w, r: r,
		log: Logger(r.Context()),
	}, nil
}

func (dotRespProvider) Finalize(v any, err error) error {
	d := v.(*DotResp)
	if d.served {
		// ServeContent already wrote the full response (including WriteHeader).
		// Do not write headers or status again, but log any downstream finalize error.
		if err != nil && d.log != nil {
			d.log.Error("finalize error after ServeContent", slog.Any("error", err))
		}
		return errResponseServed
	}
	if d.replace {
		if err != nil {
			return err
		}
		maps.Copy(d.w.Header(), d.Header)
		if len(d.replaceBody) > 0 && statusAllowsBody(d.status) {
			if d.w.Header().Get("Content-Type") == "" && d.replaceType != "" {
				d.w.Header().Set("Content-Type", d.replaceType)
			}
			// Prevent browser MIME-sniffing of non-HTML replacement bodies (e.g. plain error strings).
			if !d.replaceHTML && d.w.Header().Get("X-Content-Type-Options") == "" {
				d.w.Header().Set("X-Content-Type-Options", "nosniff")
			}
		}
		d.w.WriteHeader(d.status)
		if len(d.replaceBody) > 0 && statusAllowsBody(d.status) {
			_, _ = d.w.Write(d.replaceBody)
		}
		return errResponseServed
	}
	var errSt StatusError
	if errors.As(err, &errSt) {
		// Apply intended client status; handler must not overwrite with 500.
		// The template buffer is discarded, so do not invent a Content-Type.
		status := int(errSt)
		if !validHTTPStatus(status) {
			status = http.StatusInternalServerError
		}
		maps.Copy(d.w.Header(), d.Header)
		d.w.WriteHeader(status)
	} else if err == nil {
		// WriteHeader commits the header map before the handler writes the
		// buffer. A Content-Type set afterwards is invisible to httptest's
		// snapshot, and browsers render a missing type as plain text when
		// X-Content-Type-Options: nosniff is set. Choose the default now.
		maps.Copy(d.w.Header(), d.Header)
		setDefaultHTMLContentType(d.w.Header(), d.status, renderBufLen(d.r))
		d.w.WriteHeader(d.status)
	}
	return err
}

func validHTTPStatus(status int) bool {
	return status >= 100 && status <= 999
}

// renderBufKey carries the handler's render buffer on the request DotResp
// already stores. Finalize has to read that buffer before WriteHeader, and the
// dot value is a reflect struct copied by value, so the buffer is not a field
// the handler can set without reflecting into .Resp.
type renderBufKey struct{}

func requestWithRenderBuf(r *http.Request, buf *bytes.Buffer) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), renderBufKey{}, buf))
}

// renderBufLen is the trimmed size of the buffered page. Whitespace-only
// output counts as empty: action-only templates emit newlines between actions
// but have no representation. Missing buffer (direct Finalize, INIT) is empty.
func renderBufLen(r *http.Request) int {
	if r == nil {
		return 0
	}
	buf, ok := r.Context().Value(renderBufKey{}).(*bytes.Buffer)
	if !ok || buf == nil {
		return 0
	}
	return len(bytes.TrimSpace(buf.Bytes()))
}

// statusAllowsBody reports whether status may include a message body.
// 1xx, 204, and 304 must not, matching net/http's bodyAllowedForStatus.
func statusAllowsBody(status int) bool {
	switch {
	case status >= 100 && status <= 199:
		return false
	case status == http.StatusNoContent, status == http.StatusNotModified:
		return false
	default:
		return true
	}
}

// setDefaultHTMLContentType sets text/html; charset=utf-8 when a non-empty
// body will be written, the status allows a body, and Content-Type is unset
// on h (template headers already copied, or a value present from middleware).
func setDefaultHTMLContentType(h http.Header, status, bodyLen int) {
	if bodyLen == 0 || !statusAllowsBody(status) || h.Get("Content-Type") != "" {
		return
	}
	h.Set("Content-Type", htmlUTF8ContentType)
}

var (
	_ DotProvider = dotRespProvider{}
	_ Finalizer   = dotRespProvider{}
)

// DotResp is used as the .Resp field in buffered template invocations.
//
// A successful render defaults Content-Type to text/html; charset=utf-8 when
// the body has non-whitespace content and neither the template nor the
// response writer already set it. Empty and whitespace-only bodies, and
// statuses that must not include a body (1xx, 204, 304), do not get that
// default.
type DotResp struct {
	http.Header
	status int
	// served is true when ServeContent already wrote the full response to w.
	served bool
	// replace is true when RespondWith should commit status+body in Finalize
	// and skip the main template buffer.
	replace     bool
	replaceBody []byte
	replaceHTML bool
	replaceType string
	w           http.ResponseWriter
	r           *http.Request
	log         *slog.Logger
}

// ServeContent aborts execution of the template and instead responds to the
// request with content with any headers set by AddHeader and SetHeader so far
// but ignoring SetStatus. content must be a string, []byte, or io.ReadSeeker.
func (d *DotResp) ServeContent(filePath string, modtime time.Time, content any) (string, error) {
	var reader io.ReadSeeker
	switch c := content.(type) {
	case nil:
		return "", fmt.Errorf("ServeContent: content is nil")
	case string:
		reader = strings.NewReader(c)
	case []byte:
		reader = bytes.NewReader(c)
	case io.ReadSeeker:
		reader = c
	default:
		return "", fmt.Errorf("ServeContent: unsupported content type %T (want string, []byte, or io.ReadSeeker)", content)
	}
	filePath = path.Clean(filePath)
	d.log.Debug("serving content response", slog.String("path", filePath))
	maps.Copy(d.w.Header(), d.Header)
	http.ServeContent(d.w, d.r, filePath, modtime, reader)
	d.served = true
	return "", ReturnError{}
}

// RespondWith discards any template output buffered so far and finishes the
// request with the given HTTP status and body. Unlike [DotResp.ReturnStatus],
// the template buffer is not sent. body is required (pass "" for an empty
// body). Supported types: string, template.HTML, []byte.
//
// Headers set on .Resp before RespondWith (Location, Content-Type, etc.) are
// kept. If body is template.HTML, non-empty, and Content-Type is unset, it
// defaults to text/html; charset=utf-8. Empty bodies do not force a
// Content-Type.
func (d *DotResp) RespondWith(status int, body any) (string, error) {
	if !validHTTPStatus(status) {
		return "", fmt.Errorf("RespondWith: invalid HTTP status code %d", status)
	}
	var b []byte
	var isHTML bool
	var mediaType string
	switch c := body.(type) {
	case nil:
		return "", fmt.Errorf("RespondWith: body is nil")
	case string:
		b = []byte(c)
		mediaType = plainUTF8ContentType
	case template.HTML:
		b = []byte(c)
		isHTML = true
		mediaType = htmlUTF8ContentType
	case []byte:
		// Copy so later mutation of the caller's slice cannot affect the response.
		b = bytes.Clone(c)
		mediaType = octetStreamContentType
	default:
		return "", fmt.Errorf("RespondWith: unsupported body type %T (want string, template.HTML, or []byte)", body)
	}
	d.status = status
	d.replace = true
	d.replaceBody = b
	d.replaceHTML = isHTML
	d.replaceType = mediaType
	d.log.Debug("respond-with replacement response", slog.Int("status", status), slog.Int("body_len", len(b)))
	return "", ReturnError{}
}

// AddHeader adds a header field value, appending val to
// existing values for that field. It returns an
// empty string.
func (h *DotResp) AddHeader(field, val string) string {
	h.Add(field, val)
	return ""
}

// SetHeader sets a header field value, overwriting any
// other values for that field. It returns an
// empty string.
func (h *DotResp) SetHeader(field, val string) string {
	h.Set(field, val)
	return ""
}

// DelHeader deletes a header field. It returns an empty string.
func (h *DotResp) DelHeader(field string) string {
	h.Del(field)
	return ""
}

// SetStatus sets the HTTP response status. It returns an empty string.
func (h *DotResp) SetStatus(status int) (string, error) {
	if !validHTTPStatus(status) {
		return "", fmt.Errorf("SetStatus: invalid HTTP status code %d", status)
	}
	h.status = status
	return "", nil
}

// ReturnStatus sets the HTTP response status and exits template rendering
// immediately. Unlike [DotResp.RespondWith], the template buffer is kept and
// written as the response body.
func (h *DotResp) ReturnStatus(status int) (string, error) {
	if !validHTTPStatus(status) {
		return "", fmt.Errorf("ReturnStatus: invalid HTTP status code %d", status)
	}
	h.status = status
	return "", ReturnError{}
}

// StatusError carries an HTTP status code when wrapped in an error returned
// from a template method or provider, telling buffered handlers to respond
// with that status instead of 500.
type StatusError int

func (e StatusError) Error() string {
	return http.StatusText(int(e))
}
