package xtemplate

import (
	"bytes"
	"fmt"
	"html/template"
	"io"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/dustin/go-humanize"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	highlighting "github.com/yuin/goldmark-highlighting/v2"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"go.abhg.dev/goldmark/frontmatter"
)

var xtemplateFuncs template.FuncMap = template.FuncMap{
	"sanitizeHtml": funcSanitizeHTML,
	"markdown":     funcMarkdown,
	"return":       funcReturn,
	"failf":        funcFailf,
	"humanize":     funcHumanize,
	"trustHtml":    funcTrustHTML,
	"trustAttr":    funcTrustAttr,
	"trustJS":      funcTrustJS,
	"trustJSStr":   funcTrustJSStr,
	"trustSrcSet":  funcTrustSrcSet,
	"idx":          funcIdx,
	"collect":      funcCollect,
	"try":          funcTry,
	"meta":         funcMeta,
}

var (
	blueMondayMu       sync.RWMutex
	blueMondayPolicies = map[string]*bluemonday.Policy{
		"strict": bluemonday.StrictPolicy(),
		"ugc":    bluemonday.UGCPolicy(),
		"externalugc": bluemonday.UGCPolicy().
			AddTargetBlankToFullyQualifiedLinks(true).
			AllowRelativeURLs(false),
	}
)

// AddBlueMondayPolicy adds a bluemonday policy to the global policy list available to all
// xtemplate instances. Panics on empty name, nil policy, or duplicate name.
func AddBlueMondayPolicy(name string, policy *bluemonday.Policy) {
	if name == "" {
		panic("xtemplate: bluemonday policy name must not be empty")
	}
	if policy == nil {
		panic(fmt.Sprintf("xtemplate: bluemonday policy %q must not be nil", name))
	}
	blueMondayMu.Lock()
	defer blueMondayMu.Unlock()
	if old, ok := blueMondayPolicies[name]; ok {
		panic(fmt.Sprintf("bluemonday policy with name %s already exists: %v", name, old))
	}
	blueMondayPolicies[name] = policy
}

// sanitizeHtml uses the BlueMonday library to sanitize HTML content with a
// named policy. Built-in policies are "strict", "ugc", and "externalugc"
// (extra policies can be registered with [AddBlueMondayPolicy]).
// html may be a string, template.HTML (such as the .Body returned by markdown),
// or []byte.
func funcSanitizeHTML(policyName string, html any) (template.HTML, error) {
	blueMondayMu.RLock()
	policy, ok := blueMondayPolicies[policyName]
	blueMondayMu.RUnlock()
	if !ok {
		return "", fmt.Errorf("failed to find policy name '%s'", policyName)
	}
	var src string
	switch v := html.(type) {
	case string:
		src = v
	case template.HTML:
		src = string(v)
	case []byte:
		src = string(v)
	default:
		return "", fmt.Errorf("sanitizeHtml: unsupported input type %T (want string, template.HTML, or []byte)", html)
	}
	return template.HTML(policy.Sanitize(src)), nil
}

var mdOpts = []goldmark.Option{
	goldmark.WithExtensions(
		extension.GFM,
		extension.Footnote,
		&frontmatter.Extender{},
		highlighting.NewHighlighting(
			highlighting.WithFormatOptions(
				chromahtml.WithClasses(true),
			),
		),
	),
	goldmark.WithParserOptions(
		parser.WithAutoHeadingID(),
	),
}

var (
	markdownMu      sync.RWMutex
	markdownConfigs = map[string]goldmark.Markdown{
		"default": goldmark.New(mdOpts...),
		"unsafe": goldmark.New(append(mdOpts,
			goldmark.WithRendererOptions(gmhtml.WithUnsafe()),
		)...),
	}
)

// AddMarkdownConfig adds a custom markdown configuration to xtemplate's
// markdown config map, shared by all xtemplate instances. Panics on empty name,
// nil config, or duplicate name.
func AddMarkdownConfig(name string, md goldmark.Markdown) {
	if name == "" {
		panic("xtemplate: markdown config name must not be empty")
	}
	if md == nil {
		panic(fmt.Sprintf("xtemplate: markdown config %q must not be nil", name))
	}
	markdownMu.Lock()
	defer markdownMu.Unlock()
	if old, ok := markdownConfigs[name]; ok {
		panic(fmt.Sprintf("markdown policy with name %s already exists: %v", name, old))
	}
	markdownConfigs[name] = md
}

// MarkdownDoc is the result of rendering Markdown: the decoded front matter
// metadata and the rendered HTML body.
type MarkdownDoc struct {
	Meta map[string]any `json:"meta,omitempty"`
	Body template.HTML  `json:"body,omitempty"`
}

// markdown parses front matter out of the input and renders the remaining
// Markdown to HTML in a single pass, returning both .Meta and .Body. input may
// be a string, []byte, or io.Reader. This uses the Goldmark library, which is
// CommonMark compliant. If an alternative markdown policy is not named, it uses
// the default policy which has these extensions enabled: YAML/TOML front matter,
// Github Flavored Markdown, Footnote, and syntax highlighting provided by Chroma.
func funcMarkdown(input any, configName ...string) (MarkdownDoc, error) {
	config := "default"
	switch len(configName) {
	case 0:
	case 1:
		config = configName[0]
	default:
		return MarkdownDoc{}, fmt.Errorf("too many configName arguments provided: %v", configName)
	}
	markdownMu.RLock()
	md, ok := markdownConfigs[config]
	markdownMu.RUnlock()
	if !ok {
		return MarkdownDoc{}, fmt.Errorf("unknown markdown config name: %s", config)
	}

	var src []byte
	switch v := input.(type) {
	case string:
		src = []byte(v)
	case []byte:
		src = v
	case io.Reader:
		var err error
		if src, err = io.ReadAll(v); err != nil {
			return MarkdownDoc{}, err
		}
	default:
		return MarkdownDoc{}, fmt.Errorf("markdown: unsupported input type %T (want string, []byte, or io.Reader)", input)
	}

	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer putBuf(buf)

	ctx := parser.NewContext()
	if err := md.Convert(src, buf, parser.WithContext(ctx)); err != nil {
		return MarkdownDoc{}, err
	}

	doc := MarkdownDoc{Body: template.HTML(buf.String())}
	if d := frontmatter.Get(ctx); d != nil {
		if err := d.Decode(&doc.Meta); err != nil {
			return MarkdownDoc{}, err
		}
	}
	return doc, nil
}

// return causes the template to exit early with a success status.
func funcReturn() (string, error) {
	return "", ReturnError{}
}

// failf aborts template execution with a formatted error message.
func funcFailf(format string, args ...any) (string, error) {
	return "", fmt.Errorf(format, args...)
}

// trustHtml marks the string s as safe and does not escape its contents in
// html node context.
func funcTrustHTML(s string) template.HTML {
	return template.HTML(s)
}

// trustAttr marks the string s as safe and does not escape its contents in
// html attribute context.
func funcTrustAttr(s string) template.HTMLAttr {
	return template.HTMLAttr(s)
}

// trustJS marks the string s as safe and does not escape its contents in
// script tag context.
func funcTrustJS(s string) template.JS {
	return template.JS(s)
}

// trustJSStr marks the string s as safe and does not escape its contents in
// script expression context.
func funcTrustJSStr(s string) template.JSStr {
	return template.JSStr(s)
}

// trustSrcSet marks the string s as safe and does not escape its contents in
// HTML srcset attribute context.
func funcTrustSrcSet(s string) template.Srcset {
	return template.Srcset(s)
}

// idx gets an item from a list, similar to the built-in index, but with
// reversed args: index first, then array. This is useful to use index in a
// pipeline, for example:
//
//	{{generate-list | idx 5}}
//
// Returns an error if the value is not indexable or the index is out of range.
func funcIdx(idx int, arr any) (any, error) {
	v := reflect.ValueOf(arr)
	switch v.Kind() {
	case reflect.Array, reflect.Slice, reflect.String:
	default:
		return nil, fmt.Errorf("idx: cannot index value of type %T", arr)
	}
	if idx < 0 || idx >= v.Len() {
		return nil, fmt.Errorf("idx: index %d out of range (length %d)", idx, v.Len())
	}
	return v.Index(idx).Interface(), nil
}

// collect drains an iter.Seq[V] iterator (such as .DB.QueryRows) into a typed
// slice []V so templates can check len, index elements, or range over the
// results more than once. Do not pass infinite streams (such as .Bus.Subscribe
// or .Flush.Repeat 0).
func funcCollect(seq any) (any, error) {
	if seq == nil {
		return nil, fmt.Errorf("collect: expected iter.Seq, got nil")
	}
	v := reflect.ValueOf(seq)
	t := v.Type()
	if t.Kind() != reflect.Func || t.NumIn() != 1 || t.NumOut() != 0 {
		return nil, fmt.Errorf("collect: expected iter.Seq (func(func(V) bool)), got %T", seq)
	}
	yieldType := t.In(0)
	if yieldType.Kind() != reflect.Func || yieldType.NumIn() != 1 || yieldType.NumOut() != 1 || yieldType.Out(0).Kind() != reflect.Bool {
		return nil, fmt.Errorf("collect: expected iter.Seq (func(func(V) bool)), got %T", seq)
	}
	out := reflect.MakeSlice(reflect.SliceOf(yieldType.In(0)), 0, 0)
	if v.IsNil() {
		return out.Interface(), nil
	}
	yield := reflect.MakeFunc(yieldType, func(args []reflect.Value) []reflect.Value {
		out = reflect.Append(out, args[0])
		return []reflect.Value{reflect.ValueOf(true)}
	})
	v.Call([]reflect.Value{yield})
	return out.Interface(), nil
}

var humanizeTimeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02 15:04:05",
	"2006-01-02 15:04:05Z07:00",
	time.RFC1123Z,
	time.RFC1123,
}

// humanize transforms size and time inputs to a human readable format using
// the go-humanize library.
//
// Call with two parameters: format type and value to format. Supported format
// types are:
//
// "size" turns an integer or base-10 string amount of bytes into a string like
// "2.0 MB", for example:
//
//	{{humanize "size" 2048000}}
//	{{humanize "size" "2048000"}}
//
// "time" turns a time.Time or timestamp string into a relative time string like
// "2 weeks ago". Accepted string layouts are RFC3339/RFC3339Nano, SQLite
// "2006-01-02 15:04:05" (with or without timezone), RFC1123Z, and RFC1123; pass
// "time:<Go layout>" to parse a custom layout:
//
//	{{humanize "time" "2026-12-06T08:12:49Z"}}
//	{{humanize "time" "2026-12-06 08:12:49"}}
//	{{humanize "time:2006-01-02" "2026-12-06"}}
func funcHumanize(formatType string, data any) (string, error) {
	// The format type can optionally be followed by a colon to provide a custom layout.
	kind, customLayout, hasLayout := strings.Cut(formatType, ":")

	switch kind {
	case "size":
		n, err := parseHumanizeSize(data)
		if err != nil {
			return "", fmt.Errorf("humanize: size cannot be parsed: %w", err)
		}
		return humanize.Bytes(n), nil

	case "time":
		t, err := parseHumanizeTime(data, customLayout, hasLayout)
		if err != nil {
			return "", fmt.Errorf("humanize: time cannot be parsed: %w", err)
		}
		return humanize.Time(t), nil
	}

	return "", fmt.Errorf("humanize: unknown format type %q (want \"size\" or \"time\")", kind)
}

func parseHumanizeSize(data any) (uint64, error) {
	switch v := data.(type) {
	case string:
		return strconv.ParseUint(v, 10, 64)
	case int:
		if v < 0 {
			return 0, fmt.Errorf("negative size %d", v)
		}
		return uint64(v), nil
	case int8:
		if v < 0 {
			return 0, fmt.Errorf("negative size %d", v)
		}
		return uint64(v), nil
	case int16:
		if v < 0 {
			return 0, fmt.Errorf("negative size %d", v)
		}
		return uint64(v), nil
	case int32:
		if v < 0 {
			return 0, fmt.Errorf("negative size %d", v)
		}
		return uint64(v), nil
	case int64:
		if v < 0 {
			return 0, fmt.Errorf("negative size %d", v)
		}
		return uint64(v), nil
	case uint:
		return uint64(v), nil
	case uint8:
		return uint64(v), nil
	case uint16:
		return uint64(v), nil
	case uint32:
		return uint64(v), nil
	case uint64:
		return v, nil
	default:
		return 0, fmt.Errorf("unsupported type %T (want integer or numeric string)", data)
	}
}

func parseHumanizeTime(data any, customLayout string, hasLayout bool) (time.Time, error) {
	switch v := data.(type) {
	case time.Time:
		return v, nil
	case *time.Time:
		if v == nil {
			return time.Time{}, fmt.Errorf("nil *time.Time")
		}
		return *v, nil
	case string:
		if hasLayout {
			return time.Parse(customLayout, v)
		}
		for _, layout := range humanizeTimeLayouts {
			if t, err := time.Parse(layout, v); err == nil {
				return t, nil
			}
		}
		return time.Time{}, fmt.Errorf("unsupported timestamp %q (want RFC3339, \"2006-01-02 15:04:05\", RFC1123Z, or \"time:<layout>\")", v)
	default:
		return time.Time{}, fmt.Errorf("unsupported type %T (want time.Time or string)", data)
	}
}

// try calls a fallible method or function and returns a result object with
// .OK (bool), .Value (any), and .Error (error) instead of aborting template
// execution.
//
// Pass a receiver and method name for dot methods, or look up a template
// function via .X.Func:
//
//	{{$r := try .DB "QueryRow" `SELECT name FROM items WHERE id = ?` $id}}
//	{{$r := try (.X.Func "humanize") "time" $ts}}
//
// If the receiver/function is invalid or the arguments do not match its
// signature, try returns an error that stops template execution.
func funcTry(fn any, args ...any) (*result, error) {
	if fn == nil {
		return nil, fmt.Errorf("nil func")
	}
	fnv := reflect.ValueOf(fn)
	if fnv.Kind() != reflect.Func {
		if len(args) == 0 {
			return nil, fmt.Errorf("not callable (no method name provided)")
		}
		methodName, ok := args[0].(string)
		if !ok {
			return nil, fmt.Errorf("not callable (non-string method name)")
		}
		method := fnv.MethodByName(methodName)
		if method.IsValid() {
			fnv = method
			args = args[1:]
		} else {
			return nil, fmt.Errorf("not callable (method not found)")
		}
	}
	if fnv.IsNil() {
		return nil, fmt.Errorf("nil func")
	}
	n := fnv.Type().NumOut()
	if n != 1 && n != 2 {
		return nil, fmt.Errorf("cannot call func that has %d outputs", n)
	} else if !fnv.Type().Out(n - 1).AssignableTo(reflect.TypeOf((*error)(nil)).Elem()) {
		return nil, fmt.Errorf("cannot call func whose last arg is not error")
	}
	fnType := fnv.Type()
	numIn := fnType.NumIn()
	if fnType.IsVariadic() {
		if len(args) < numIn-1 {
			return nil, fmt.Errorf("wrong number of args: want at least %d, got %d", numIn-1, len(args))
		}
	} else if len(args) != numIn {
		return nil, fmt.Errorf("wrong number of args: want %d, got %d", numIn, len(args))
	}
	reflectArgs := make([]reflect.Value, 0, len(args))
	for i, a := range args {
		var paramType reflect.Type
		if fnType.IsVariadic() && i >= numIn-1 {
			paramType = fnType.In(numIn - 1).Elem()
		} else {
			paramType = fnType.In(i)
		}
		var arg reflect.Value
		if a == nil {
			switch paramType.Kind() {
			case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
				arg = reflect.Zero(paramType)
			default:
				return nil, fmt.Errorf("arg %d: cannot pass nil for %s", i, paramType)
			}
		} else {
			arg = reflect.ValueOf(a)
			if !arg.Type().AssignableTo(paramType) {
				return nil, fmt.Errorf("arg %d: type %s is not assignable to %s", i, arg.Type(), paramType)
			}
		}
		reflectArgs = append(reflectArgs, arg)
	}
	out := fnv.Call(reflectArgs)
	var err error
	var value any
	ierr := out[n-1].Interface()
	if ierr != nil {
		err = ierr.(error)
	}
	if n > 1 {
		value = out[0].Interface()
	}
	return &result{
		Value: value,
		Error: err,
	}, nil
}

// meta is a build-time metadata declaration directive ({{meta "<name>" args...}}).
// Declarations are extracted from the template AST during instance build and
// dispatched to [MetaHandler] plugins; at render time meta is a no-op.
func funcMeta(name string, args ...string) string {
	return ""
}

type result struct {
	Value any
	Error error
}

func (r *result) OK() bool {
	return r.Error == nil
}

