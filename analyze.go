package xtemplate

//go:generate go run ./internal/docgen

import (
	"errors"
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

	"github.com/go-sprout/sprout/sprigin"
	"github.com/spf13/afero"
)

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

// xtemplateFuncDocs is populated by docs_gen.go with doc comments and named
// parameter signatures for built-in xtemplateFuncs.
var xtemplateFuncDocs map[string]MemberDoc

// Analyze parses and validates all templates, routes, and configured providers
// offline (without running provider Initializers or INIT templates). Unlike
// [Config.Check], Analyze continues past per-file parse and validation errors
// to return structured diagnostics alongside the symbol and scope index.
func (config Config) Analyze() (_ *Analysis, err error) {
	config.SetDefaults()
	config.cloneSlices()
	noMinify := false
	config.Minify = &noMinify
	config.Precompress = nil

	origOnCloseLen := len(config.onClose)
	defer func() {
		added := config.onClose[origOnCloseLen:]
		err = errors.Join(err, onCloseFunc(&added)())
	}()

	if config.TemplateFS == nil {
		if _, err := config.MaterializeController(""); err != nil {
			return nil, err
		}
		ctrl := config.Controller
		config.Controller = nil
		config.ControllerRaw = nil
		opts, err := ctrl.Init(config.Ctx, config.Logger)
		if err != nil {
			return nil, fmt.Errorf("xtemplate: controller init: %w", err)
		}
		if _, err := config.Options(opts...); err != nil {
			return nil, err
		}
		if config.TemplateFS == nil {
			return nil, fmt.Errorf("xtemplate: Analyze requires a local template FS (pass --template-dir / WithTemplateDir, or use an os/watchfs controller)")
		}
	} else {
		config.Controller = nil
		config.ControllerRaw = nil
	}

	funcs := template.FuncMap{}
	maps.Copy(funcs, xtemplateFuncs)
	maps.Copy(funcs, sprigin.HtmlFuncMapWith(sprigin.WithLogger(config.Logger)))
	for _, extra := range config.FuncMaps {
		maps.Copy(funcs, extra)
	}

	// Resolve providers and collect documentation before walking templates so
	// even broken workspaces still expose provider completions and hover docs.
	instStub := &Instance{config: config, funcs: funcs}
	dcInstance := dotXProvider{instStub}
	dcReq := dotReqProvider{}
	dcVars := dotVarsProvider{}
	dcResp := dotRespProvider{}
	dcFlush := &dotFlushProvider{}

	rawProviders, err := resolveProviders(config.ProvidersRaw)
	if err != nil {
		return nil, err
	}
	goProviders, err := materializeFactories(config.Providers)
	if err != nil {
		return nil, err
	}
	userProviders := append(rawProviders, goProviders...)

	var dotProviders []DotProvider
	var metaHandlers []MetaHandler
	fieldDocs := make(map[string]ProviderDocs)
	metaDocs := make(map[string]MemberDoc)

	recordDocs := func(p Provider) {
		doc, ok := p.(Documenter)
		if !ok {
			return
		}
		pd := doc.Docs()
		if dp, ok := p.(DotProvider); ok {
			fieldDocs[dp.FieldName()] = pd
		}
		for k, v := range pd.Meta {
			metaDocs[k] = v
		}
	}

	for _, bp := range []Provider{dcInstance, dcReq, dcVars, dcResp, dcFlush} {
		recordDocs(bp)
	}

	seen := map[string]bool{
		dcInstance.FieldName(): true,
		dcReq.FieldName():      true,
		dcVars.FieldName():     true,
		dcResp.FieldName():     true,
		dcFlush.FieldName():    true,
	}
	for _, p := range userProviders {
		dp, isDot := p.(DotProvider)
		_, isMW := p.(Middleware)
		mh, isMeta := p.(MetaHandler)
		_, isInit := p.(Initializer)
		_, isClose := p.(Closer)
		if !isDot && !isMW && !isMeta && !isInit && !isClose {
			return nil, fmt.Errorf("xtemplate: provider %T implements no capability interfaces (DotProvider, Middleware, MetaHandler, Initializer, Closer)", p)
		}
		if isDot {
			name := dp.FieldName()
			if err := validateProviderFieldName(name); err != nil {
				return nil, fmt.Errorf("dot provider %T: %w", p, err)
			}
			if seen[name] {
				return nil, fmt.Errorf("dot field name '%s' is used more than once", name)
			}
			seen[name] = true
			dotProviders = append(dotProviders, dp)
		}
		if isMeta {
			metaHandlers = append(metaHandlers, mh)
		}
		recordDocs(p)
	}

	bufferDot, err := makeDot(append([]DotProvider{dcInstance, dcReq, dcVars, dcResp}, dotProviders...))
	if err != nil {
		return nil, err
	}
	flusherDot, err := makeDot(append([]DotProvider{dcInstance, dcReq, dcVars, dcFlush}, dotProviders...))
	if err != nil {
		return nil, err
	}

	funcDocs := make(map[string]MemberDoc, len(xtemplateFuncDocs))
	maps.Copy(funcDocs, xtemplateFuncDocs)

	res := &Analysis{
		TemplateExtension: config.TemplateExtension,
		LDelim:            config.LDelim,
		RDelim:            config.RDelim,
		BufferDotType:     bufferDot.typ,
		FlusherDotType:    flusherDot.typ,
		Funcs:             funcs,
		FieldDocs:         fieldDocs,
		MetaDocs:          metaDocs,
		FuncDocs:          funcDocs,
		Files:             make(map[string]*FileAnalysis),
		Defs:              make(map[string][]TemplateDef),
	}

	tmplSet := template.New(".").Delims(config.LDelim, config.RDelim).Funcs(funcs)
	router := http.NewServeMux()
	templateKinds := make(map[string]templateDotKind)
	var routeInfos []RouteInfo

	type metaOrigin struct {
		file  string
		start int
		end   int
		meta  Meta
		route string
	}
	var allMetas []metaOrigin

	if err := fs.WalkDir(afero.NewIOFS(config.TemplateFS), ".", func(path_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if name := d.Name(); name != "." && strings.HasPrefix(name, ".") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path_, config.TemplateExtension) {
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
		contentBytes, err := afero.ReadFile(config.TemplateFS, path_)
		if err != nil {
			res.Diagnostics = append(res.Diagnostics, Diagnostic{
				File:    cleanPath,
				Message: fmt.Sprintf("could not read template file: %v", err),
			})
			return nil
		}
		content := string(contentBytes)
		fa := &FileAnalysis{
			Path:    cleanPath,
			Content: content,
		}
		res.Files[cleanPath] = fa

		newtemplates, parseErr := parse.Parse(cleanPath, content, config.LDelim, config.RDelim, funcs, builtinsSkeleton)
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
			if rwErr := rewriteRelativeTemplates(cleanPath, tree); rwErr != nil {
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
					templateKinds[name] = dotKindDynamic
				} else {
					allowMeta = true
					templateKinds[name] = dotKindBuffer
					routePath := strings.TrimSuffix(cleanPath, config.TemplateExtension)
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
			} else if matches := routeMatcher.FindStringSubmatch(name); len(matches) == 3 {
				allowMeta = true
				method, routePath := matches[1], matches[2]
				if method == "SSE" {
					templateKinds[name] = dotKindFlusher
					pattern = "GET " + routePath
					def.IsFlusher = true
				} else {
					templateKinds[name] = dotKindBuffer
					pattern = method + " " + routePath
				}
				def.RoutePattern = pattern
				def.IsRoute = true
			} else {
				if strings.HasPrefix(name, "INIT ") {
					templateKinds[name] = dotKindBuffer
				} else {
					templateKinds[name] = dotKindDynamic
				}
			}

			fa.Defs = append(fa.Defs, def)
			res.Defs[name] = append(res.Defs[name], def)

			metas, metaPos, metaErr := extractMetaPositioned(tree, allowMeta)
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

	for _, route := range config.Handlers {
		pattern := route.Pattern
		_ = catch("", func() { router.Handle(pattern, route.Handler) })
		routeInfos = append(routeInfos, RouteInfo{Pattern: pattern})
	}

	// Run MetaHandlers offline.
	claimedMeta := make(map[string]bool)
	for _, mh := range metaHandlers {
		handled, mhErr := mh.HandleMeta(cloneRouteInfos(routeInfos))
		for _, name := range handled {
			claimedMeta[name] = true
		}
		if mhErr != nil {
			// If a MetaHandler also documents its meta names via Documenter,
			// treat them as claimed so a rule syntax error does not also emit
			// a spurious "unhandled meta" diagnostic.
			if doc, ok := mh.(Documenter); ok {
				for name := range doc.Docs().Meta {
					claimedMeta[name] = true
				}
			}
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
		funcs:       funcs,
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
			case dotKindBuffer:
				rootType = bufferDot.typ
			case dotKindFlusher:
				rootType = flusherDot.typ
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

func extractMetaPositioned(tree *parse.Tree, allowMeta bool) ([]Meta, [][2]int, error) {
	metas, err := extractMeta(tree, allowMeta)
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
