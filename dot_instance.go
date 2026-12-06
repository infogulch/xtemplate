package xtemplate

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"path"

	"github.com/infogulch/xtemplate/internal/analyze"
)

type dotXProvider struct {
	instance *Instance
}

func (dotXProvider) FieldName() string { return "X" }
func (p dotXProvider) Prototype() any  { return DotX{} }
func (p dotXProvider) Value(http.ResponseWriter, *http.Request) (any, error) {
	return DotX(p), nil
}

func (dotXProvider) Finalize(_ any, err error) error {
	if errors.As(err, &ReturnError{}) {
		return nil
	}
	return err
}

var (
	_ DotProvider = dotXProvider{}
	_ Finalizer   = dotXProvider{}
)

// DotX is used as the field at .X in all template invocations.
type DotX struct {
	instance *Instance
}

// StaticFileHash returns the sha-384 hash of the named asset file to be used
// for integrity or caching behavior.
func (d DotX) StaticFileHash(urlpath string) (string, error) {
	urlpath = path.Clean("/" + urlpath)
	fileinfo, ok := d.instance.files[urlpath]
	if !ok {
		return "", fmt.Errorf("file does not exist: '%s'", urlpath)
	}
	return fileinfo.hash, nil
}

// Template invokes the named template with the given dot value, returning the
// result as an HTML string.
//
// Relative paths prefixed with "./" or "../" resolve against base (the caller's
// template file path). Template calls to .X.Template, $.X.Template, and
// try .X "Template" automatically prepend the current file path as base at
// parse time, so templates write {{.X.Template "name" .}}.
func (c DotX) Template(base, name string, dot any) (template.HTML, error) {
	name, err := analyze.ResolveRelTemplatePath(base, name)
	if err != nil {
		return "", err
	}

	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer putBuf(buf)

	t := c.instance.templates.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("failed to lookup template name: '%s'", name)
	}
	if err := t.Execute(buf, dot); err != nil {
		return "", fmt.Errorf("failed to execute template '%s': %w", name, err)
	}
	return template.HTML(buf.String()), nil
}

// Func returns a function by name to call manually. Can be used in combination
// with the call and try funcs.
func (c DotX) Func(name string) any {
	return c.instance.funcs[name]
}

// ReturnError is a sentinel error that halts template execution immediately as
// a successful early return rather than an HTTP 500 error.
//
// Built-in helpers (return, .Resp.ReturnStatus, .Resp.RespondWith,
// .Resp.ServeContent, and cancelled .Flush waits) return ReturnError{}. It is
// exported so custom [DotProvider] methods and [WithFuncMaps] functions can
// also stop rendering cleanly (for example, an auth helper that sets a redirect
// response and exits the template). xtemplate recognizes it via [errors.As] in
// template finalization.
type ReturnError struct{}

func (ReturnError) Error() string { return "returned" }

var _ error = ReturnError{}
