// Package analyze implements offline static analysis of xtemplate workspaces
// (template AST validation, symbol/reference indexing, scope type inference,
// and structured diagnostics) for tooling such as internal/lsp.
package analyze

import (
	"fmt"
	"html/template"
	"io/fs"
	"maps"
	"net/http"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template/parse"

	"github.com/spf13/afero"
)

// MemberDoc describes a single method, field, template function, or {{meta}}
// directive for editor hover and completion documentation.
type MemberDoc struct {
	Signature string
	Doc       string
}

// ProviderDocs holds documentation for a provider's dot value, members, and
// {{meta}} directives.
type ProviderDocs struct {
	Doc     string
	Members map[string]MemberDoc
	Meta    map[string]MemberDoc
}

// RouteInfo describes a discovered route and its {{meta}} directives.
type RouteInfo struct {
	Pattern string
	Path    string
	Meta    []Meta
}

// Diagnostic is a structured static analysis error located by UTF-8 byte
// offsets within File (a clean root-relative template path such as
// "/index.html", or "" for config/workspace-level errors).
type Diagnostic struct {
	File        string
	StartOffset int
	EndOffset   int
	Message     string
}

// TemplateDef describes a file-level or {{define "..."}} template definition.
type TemplateDef struct {
	Name         string
	File         string
	StartOffset  int
	EndOffset    int
	RoutePattern string
	IsRoute      bool
	IsFlusher    bool
}

// TemplateRef describes a {{template "..."}} or .X.Template "..." call site.
type TemplateRef struct {
	File        string
	StartOffset int
	EndOffset   int
	Target      string
	Kind        string // "template" or "xtemplate"
}

// Scope describes the inferred dot and variable types across a byte range
// within a parsed template file.
type Scope struct {
	File         string
	TemplateName string
	StartOffset  int
	EndOffset    int
	RootType     reflect.Type
	DotType      reflect.Type
	Vars         map[string]reflect.Type
}

// FileAnalysis holds parsed trees, symbols, and scopes for one template file.
type FileAnalysis struct {
	Path     string
	Content  string
	Trees    map[string]*parse.Tree
	Defs     []TemplateDef
	Refs     []TemplateRef
	Scopes   []Scope
	ParseErr error
}

// Analysis holds the full offline static analysis of an xtemplate workspace,
// used by tooling such as `xtemplate lsp`.
type Analysis struct {
	TemplateExtension string
	LDelim, RDelim    string
	BufferDotType     reflect.Type
	FlusherDotType    reflect.Type
	Funcs             template.FuncMap
	MetaNames         []string
	FieldDocs         map[string]ProviderDocs
	MetaDocs          map[string]MemberDoc
	FuncDocs          map[string]MemberDoc
	Files             map[string]*FileAnalysis
	Defs              map[string][]TemplateDef
	Refs              []TemplateRef
	Diagnostics       []Diagnostic
}

// WorkspaceInput holds the resolved configuration and callbacks required to
// analyze an xtemplate workspace offline.
type WorkspaceInput struct {
	TemplateFS        afero.Fs
	TemplateExtension string
	LDelim, RDelim    string
	BufferDotType     reflect.Type
	FlusherDotType    reflect.Type
	Funcs             template.FuncMap
	ExtraPatterns     []string
	FieldDocs         map[string]ProviderDocs
	MetaDocs          map[string]MemberDoc
	FuncDocs          map[string]MemberDoc
	HandleMeta        func(routes []RouteInfo) (claimed map[string]bool, errs []error)
}

var configAnalyzer func(cfg any) (*Analysis, error)

// RegisterConfigAnalyzer installs the root xtemplate Config adapter.
// Called once by package xtemplate's init().
func RegisterConfigAnalyzer(fn func(cfg any) (*Analysis, error)) {
	configAnalyzer = fn
}

// Config parses and validates all templates, routes, and configured providers
// offline for an xtemplate.Config (or *xtemplate.Config) without running
// provider Initializers or INIT templates.
func Config(cfg any) (*Analysis, error) {
	if configAnalyzer == nil {
		return nil, fmt.Errorf("analyze: xtemplate config analyzer not registered")
	}
	return configAnalyzer(cfg)
}

// Workspace analyzes all templates, static routes, {{meta}} declarations, and
// dot/template references in the resolved WorkspaceInput.
func Workspace(in WorkspaceInput) (*Analysis, error) {
	res := &Analysis{
		TemplateExtension: in.TemplateExtension,
		LDelim:            in.LDelim,
		RDelim:            in.RDelim,
		BufferDotType:     in.BufferDotType,
		FlusherDotType:    in.FlusherDotType,
		Funcs:             in.Funcs,
		FieldDocs:         in.FieldDocs,
		MetaDocs:          in.MetaDocs,
		FuncDocs:          in.FuncDocs,
		Files:             make(map[string]*FileAnalysis),
		Defs:              make(map[string][]TemplateDef),
	}

	tmplSet := template.New(".").Delims(in.LDelim, in.RDelim).Funcs(in.Funcs)
	router := http.NewServeMux()
	templateKinds := make(map[string]DotKind)
	var routeInfos []RouteInfo

	type metaOrigin struct {
		file  string
		start int
		end   int
		meta  Meta
		route string
	}
	var allMetas []metaOrigin

	if err := fs.WalkDir(afero.NewIOFS(in.TemplateFS), ".", func(path_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if name := d.Name(); name != "." && strings.HasPrefix(name, ".") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path_, in.TemplateExtension) {
			if base := path.Base(path_); len(base) > 0 && base[0] == '.' {
				return nil
			}
			identityPath := path.Clean("/" + path_)
			pattern := "GET " + identityPath
			_ = catch("", func() { router.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {}) })
			routeInfos = append(routeInfos, RouteInfo{Pattern: pattern, Path: identityPath})
			return nil
		}

		cleanPath := path.Clean("/" + path_)
		contentBytes, err := afero.ReadFile(in.TemplateFS, path_)
		if err != nil {
			res.Diagnostics = append(res.Diagnostics, Diagnostic{
				File:    cleanPath,
				Message: fmt.Sprintf("could not read template file %q: %v", cleanPath, err),
			})
			return nil
		}
		content := string(contentBytes)
		fa := &FileAnalysis{
			Path:    cleanPath,
			Content: content,
		}
		res.Files[cleanPath] = fa

		newtemplates, parseErr := parse.Parse(cleanPath, content, in.LDelim, in.RDelim, in.Funcs, BuiltinsSkeleton)
		if parseErr != nil {
			fa.ParseErr = parseErr
			start, end := parseErrorOffset(content, parseErr)
			res.Diagnostics = append(res.Diagnostics, Diagnostic{
				File:        cleanPath,
				StartOffset: start,
				EndOffset:   end,
				Message:     cleanParseErrorMessage(parseErr),
			})
			return nil
		}
		fa.Trees = newtemplates

		for _, name := range slices.Sorted(maps.Keys(newtemplates)) {
			tree := newtemplates[name]
			if rwErr := RewriteRelativeTemplates(cleanPath, tree); rwErr != nil {
				start, end := errorContextOffset(content, rwErr)
				res.Diagnostics = append(res.Diagnostics, Diagnostic{
					File:        cleanPath,
					StartOffset: start,
					EndOffset:   end,
					Message:     rwErr.Error(),
				})
				continue
			}
			if _, addErr := tmplSet.AddParseTree(name, tree); addErr != nil {
				start, end := parseErrorOffset(content, addErr)
				res.Diagnostics = append(res.Diagnostics, Diagnostic{
					File:        cleanPath,
					StartOffset: start,
					EndOffset:   end,
					Message:     addErr.Error(),
				})
				continue
			}

			defStart, defEnd := findDefineSpan(content, cleanPath, name, tree)
			def := TemplateDef{
				Name:        name,
				File:        cleanPath,
				StartOffset: defStart,
				EndOffset:   defEnd,
			}

			var pattern string
			allowMeta := false
			if name == cleanPath {
				_, file := path.Split(cleanPath)
				if len(file) > 0 && file[0] == '.' {
					allowMeta = true
					templateKinds[name] = DotKindDynamic
				} else {
					allowMeta = true
					templateKinds[name] = DotKindBuffer
					routePath := strings.TrimSuffix(cleanPath, in.TemplateExtension)
					base := path.Base(routePath)
					switch base {
					case "index", "index{$}":
						dir := path.Clean(path.Dir(routePath))
						if dir == "/" {
							routePath = "/{$}"
						} else {
							routePath = dir + "/{$}"
						}
					default:
						routePath = path.Clean(routePath)
					}
					pattern = "GET " + routePath
					def.RoutePattern = pattern
					def.IsRoute = true
				}
			} else if matches := RouteMatcher.FindStringSubmatch(name); len(matches) == 3 {
				allowMeta = true
				method, routePath := matches[1], matches[2]
				if method == "SSE" {
					templateKinds[name] = DotKindFlusher
					pattern = "GET " + routePath
					def.IsFlusher = true
				} else {
					templateKinds[name] = DotKindBuffer
					pattern = method + " " + routePath
				}
				def.RoutePattern = pattern
				def.IsRoute = true
			} else {
				if strings.HasPrefix(name, "INIT ") {
					templateKinds[name] = DotKindBuffer
				} else {
					templateKinds[name] = DotKindDynamic
				}
			}

			fa.Defs = append(fa.Defs, def)
			res.Defs[name] = append(res.Defs[name], def)

			metas, metaPos, metaErr := ExtractMetaPositioned(tree, allowMeta)
			if metaErr != nil {
				start, end := errorContextOffset(content, metaErr)
				res.Diagnostics = append(res.Diagnostics, Diagnostic{
					File:        cleanPath,
					StartOffset: start,
					EndOffset:   end,
					Message:     metaErr.Error(),
				})
				continue
			}
			for i, m := range metas {
				allMetas = append(allMetas, metaOrigin{
					file:  cleanPath,
					start: metaPos[i][0],
					end:   metaPos[i][1],
					meta:  m,
					route: pattern,
				})
			}

			if pattern != "" {
				if routeErr := catch(fmt.Sprintf("add handler to servemux '%s'", pattern), func() {
					router.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {})
				}); routeErr != nil {
					res.Diagnostics = append(res.Diagnostics, Diagnostic{
						File:        cleanPath,
						StartOffset: defStart,
						EndOffset:   defStart + len(name),
						Message:     routeErr.Error(),
					})
					continue
				}
				routeInfos = append(routeInfos, RouteInfo{Pattern: pattern, Path: cleanPath, Meta: metas})
			} else if len(metas) > 0 {
				routeInfos = append(routeInfos, RouteInfo{Path: cleanPath, Meta: metas})
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("error scanning files: %w", err)
	}

	for _, pattern := range in.ExtraPatterns {
		_ = catch("", func() { router.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {}) })
		routeInfos = append(routeInfos, RouteInfo{Pattern: pattern})
	}

	// Run MetaHandlers offline.
	claimedMeta := make(map[string]bool)
	if in.HandleMeta != nil {
		claimed, mhErrs := in.HandleMeta(routeInfos)
		maps.Copy(claimedMeta, claimed)
		for _, mhErr := range mhErrs {
			diagFile, diagStart, diagEnd := locateErrorInFiles(res.Files, mhErr)
			res.Diagnostics = append(res.Diagnostics, Diagnostic{
				File:        diagFile,
				StartOffset: diagStart,
				EndOffset:   diagEnd,
				Message:     mhErr.Error(),
			})
		}
	}
	res.MetaNames = slices.Sorted(maps.Keys(claimedMeta))

	for _, mo := range allMetas {
		if !claimedMeta[mo.meta.Name] {
			msg := fmt.Sprintf("unhandled meta %q in %s: no configured provider claims it", mo.meta.Name, mo.file)
			if mo.route != "" {
				msg = fmt.Sprintf("unhandled meta %q on route %q (%s): no configured provider claims it", mo.meta.Name, mo.route, mo.file)
			}
			res.Diagnostics = append(res.Diagnostics, Diagnostic{
				File:        mo.file,
				StartOffset: mo.start,
				EndOffset:   mo.end,
				Message:     msg,
			})
		}
	}

	// Run static AST validation and collect scopes & references across all parsed files.
	v := &astValidator{
		templates:   tmplSet,
		funcs:       in.Funcs,
		collectInfo: true,
	}
	for _, cleanPath := range slices.Sorted(maps.Keys(res.Files)) {
		fa := res.Files[cleanPath]
		if fa.Trees == nil {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(fa.Trees)) {
			tree := fa.Trees[name]
			if tree == nil || tree.Root == nil {
				continue
			}
			var rootType reflect.Type
			switch templateKinds[name] {
			case DotKindBuffer:
				rootType = in.BufferDotType
			case DotKindFlusher:
				rootType = in.FlusherDotType
			}
			endOffset := len(fa.Content)
			if name != cleanPath {
				_, defEnd := findDefineSpan(fa.Content, cleanPath, name, tree)
				if defEnd > int(tree.Root.Pos) {
					endOffset = defEnd
				}
			}
			v.tree = tree
			v.file = cleanPath
			v.tmplName = name
			prevRefs := len(v.refs)
			prevScopes := len(v.scopes)
			v.validateList(tree.Root, rootType, rootType, nil, endOffset)
			fa.Refs = append(fa.Refs, v.refs[prevRefs:]...)
			fa.Scopes = append(fa.Scopes, v.scopes[prevScopes:]...)
		}
	}
	res.Diagnostics = append(res.Diagnostics, v.diagnostics...)
	res.Refs = v.refs

	return res, nil
}

// ExtractMetaPositioned returns parsed {{meta}} directives and their UTF-8 byte spans.
func ExtractMetaPositioned(tree *parse.Tree, allowMeta bool) ([]Meta, [][2]int, error) {
	metas, err := ExtractMeta(tree, allowMeta)
	if err != nil || len(metas) == 0 {
		return metas, nil, err
	}
	positions := make([][2]int, 0, len(metas))
	for _, node := range tree.Root.Nodes {
		act, ok := node.(*parse.ActionNode)
		if !ok || act.Pipe == nil || !isMetaCommand(act.Pipe) {
			continue
		}
		start, end := nodeSpan(act)
		positions = append(positions, [2]int{start, end})
	}
	return metas, positions, nil
}

func catch(description string, fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("failed to %s: %v", description, r)
		}
	}()
	fn()
	return
}

func findDefineSpan(content, filePath, name string, tree *parse.Tree) (int, int) {
	if name == filePath {
		return 0, len(content)
	}
	if tree == nil || tree.Root == nil {
		return 0, 0
	}
	bodyStart := min(int(tree.Root.Pos), len(content))
	headerStart := bodyStart
	if idx := strings.LastIndex(content[:bodyStart], "define"); idx >= 0 {
		headerStart = idx
	}
	bodyEnd := listEndOffset(tree.Root)
	if bodyEnd < bodyStart {
		bodyEnd = bodyStart
	}
	return headerStart, bodyEnd
}

var parseErrLineRe = regexp.MustCompile(`:(\d+):`)

func parseErrorOffset(content string, err error) (int, int) {
	if err == nil {
		return 0, 0
	}
	m := parseErrLineRe.FindStringSubmatch(err.Error())
	if len(m) < 2 {
		return 0, min(1, len(content))
	}
	line, convErr := strconv.Atoi(m[1])
	if convErr != nil || line < 1 {
		return 0, min(1, len(content))
	}
	return lineBounds(content, line)
}

func errorContextOffset(content string, err error) (int, int) {
	return parseErrorOffset(content, err)
}

func cleanParseErrorMessage(err error) string {
	s := err.Error()
	// Strip leading "template: /file.html:12: " prefix for cleaner inline diagnostics.
	if strings.HasPrefix(s, "template: ") {
		if loc := parseErrLineRe.FindStringIndex(s); loc != nil {
			return strings.TrimSpace(s[loc[1]:])
		}
	}
	return s
}

func lineBounds(content string, oneBasedLine int) (int, int) {
	line := 1
	start := 0
	for i := 0; i < len(content); i++ {
		if line == oneBasedLine {
			end := strings.IndexByte(content[i:], '\n')
			if end < 0 {
				return i, len(content)
			}
			return i, i + end
		}
		if content[i] == '\n' {
			line++
			start = i + 1
		}
	}
	return start, len(content)
}

func locateErrorInFiles(files map[string]*FileAnalysis, err error) (string, int, int) {
	if err == nil {
		return "", 0, 0
	}
	msg := err.Error()
	for _, p := range slices.Sorted(maps.Keys(files)) {
		if strings.Contains(msg, p) {
			fa := files[p]
			start, end := parseErrorOffset(fa.Content, err)
			return p, start, end
		}
	}
	return "", 0, 0
}
