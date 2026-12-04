package xtemplate

//go:generate go run ./internal/docgen

import (
	"errors"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"slices"
	"sync"

	"github.com/go-sprout/sprout"
	"github.com/go-sprout/sprout/sprigin"
	"github.com/infogulch/xtemplate/internal/analyze"
)

var sproutDeprecatedFuncs = sync.OnceValue(func() map[string]string {
	sh := sprigin.NewSprigHandler()
	_ = sh.Build()
	out := make(map[string]string)
	for _, n := range sh.Notices() {
		if n.Kind != sprout.NoticeKindDeprecated {
			continue
		}
		for _, name := range n.FunctionNames {
			out[name] = n.Message
		}
	}
	return out
})

// xtemplateFuncDocs is populated by docs_gen.go with doc comments and named
// parameter signatures for built-in xtemplateFuncs.
var xtemplateFuncDocs map[string]MemberDoc

func init() {
	analyze.RegisterConfigAnalyzer(analyzeConfig)
}

func analyzeConfig(raw any) (_ *analyze.Analysis, err error) {
	var config Config
	switch v := raw.(type) {
	case Config:
		config = v
	case *Config:
		if v == nil {
			return nil, fmt.Errorf("xtemplate: nil Config")
		}
		config = *v
	default:
		return nil, fmt.Errorf("xtemplate: analyze.Config expects xtemplate.Config or *xtemplate.Config, got %T", raw)
	}

	config.SetDefaults()
	config.cloneSlices()
	noMinify := false
	config.Minify = &noMinify
	var configDiags []analyze.Diagnostic
	for _, encoding := range config.Precompress {
		if _, ok := encodingExts[encoding]; !ok {
			configDiags = append(configDiags, analyze.Diagnostic{
				Message: fmt.Sprintf("unsupported encoding: %s", encoding),
			})
		}
	}
	config.Precompress = nil
	if !config.CrossOrigin.Disabled {
		cop := http.NewCrossOriginProtection()
		for _, origin := range config.CrossOrigin.TrustedOrigins {
			if copErr := cop.AddTrustedOrigin(origin); copErr != nil {
				configDiags = append(configDiags, analyze.Diagnostic{
					Message: fmt.Sprintf("xtemplate: invalid trusted origin %q: %v", origin, copErr),
				})
			}
		}
		for _, pattern := range config.CrossOrigin.InsecureBypassPatterns {
			if copErr := catch("invalid insecure bypass pattern", func() { cop.AddInsecureBypassPattern(pattern) }); copErr != nil {
				configDiags = append(configDiags, analyze.Diagnostic{
					Message: fmt.Sprintf("xtemplate: invalid insecure bypass pattern %q: %v", pattern, copErr),
				})
			}
		}
	}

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
			return nil, fmt.Errorf("xtemplate: analyze requires a local template FS (pass --template-dir / WithTemplateDir, or use an os/watchfs controller)")
		}
	} else {
		config.Controller = nil
		config.ControllerRaw = nil
	}

	funcs := template.FuncMap{}
	maps.Copy(funcs, xtemplateFuncs)
	maps.Copy(funcs, sprigin.HtmlFuncMapWith(sprigin.WithLogger(config.Logger)))
	deprecatedFuncs := maps.Clone(sproutDeprecatedFuncs())
	for name := range xtemplateFuncs {
		delete(deprecatedFuncs, name)
	}
	for _, extra := range config.FuncMaps {
		maps.Copy(funcs, extra)
		for name := range extra {
			delete(deprecatedFuncs, name)
		}
	}

	// Resolve plugins and collect documentation before walking templates so
	// even broken workspaces still expose plugin completions and hover docs.
	instStub := &Instance{config: config, funcs: funcs}
	dcInstance := dotXProvider{instStub}
	dcReq := dotReqProvider{}
	dcVars := dotVarsProvider{}
	dcResp := dotRespProvider{}
	dcFlush := &dotFlushProvider{}

	rawPlugins, err := resolvePlugins(config.PluginsRaw)
	if err != nil {
		return nil, err
	}
	goPlugins, err := materializeFactories(config.Plugins)
	if err != nil {
		return nil, err
	}
	userPlugins := append(rawPlugins, goPlugins...)

	var dotProviders []DotProvider
	var metaHandlers []MetaHandler
	fieldDocs := make(map[string]analyze.PluginDocs)
	metaDocs := make(map[string]analyze.MemberDoc)

	recordDocs := func(p Plugin) {
		doc, ok := p.(Documenter)
		if !ok {
			return
		}
		pd := doc.Docs()
		if dp, ok := p.(DotProvider); ok {
			fieldDocs[dp.FieldName()] = toAnalyzePluginDocs(pd)
		}
		for k, v := range pd.Meta {
			metaDocs[k] = analyze.MemberDoc{Signature: v.Signature, Doc: v.Doc}
		}
	}

	for _, bp := range []Plugin{dcInstance, dcReq, dcVars, dcResp, dcFlush} {
		recordDocs(bp)
	}

	seen := map[string]bool{
		dcInstance.FieldName(): true,
		dcReq.FieldName():      true,
		dcVars.FieldName():     true,
		dcResp.FieldName():     true,
		dcFlush.FieldName():    true,
	}
	for _, p := range userPlugins {
		dp, isDot := p.(DotProvider)
		_, isMW := p.(Middleware)
		mh, isMeta := p.(MetaHandler)
		_, isInit := p.(Initializer)
		_, isClose := p.(Closer)
		if !isDot && !isMW && !isMeta && !isInit && !isClose {
			return nil, fmt.Errorf("xtemplate: plugin %T implements no capability interfaces (DotProvider, Middleware, MetaHandler, Initializer, Closer)", p)
		}
		if isDot {
			name := dp.FieldName()
			if err := validatePluginFieldName(name); err != nil {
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

	bufferDot, err := makeDot(slices.Concat([]DotProvider{dcInstance, dcReq, dcVars}, dotProviders, []DotProvider{dcResp}))
	if err != nil {
		return nil, err
	}
	flusherDot, err := makeDot(slices.Concat([]DotProvider{dcInstance, dcReq, dcVars}, dotProviders, []DotProvider{dcFlush}))
	if err != nil {
		return nil, err
	}

	funcDocs := make(map[string]analyze.MemberDoc, len(xtemplateFuncDocs))
	for k, v := range xtemplateFuncDocs {
		funcDocs[k] = analyze.MemberDoc{Signature: v.Signature, Doc: v.Doc}
	}

	extraPatterns := make([]string, len(config.Handlers))
	for i, r := range config.Handlers {
		extraPatterns[i] = r.Pattern
	}

	res, err := analyze.Workspace(analyze.WorkspaceInput{
		TemplateFS:        config.TemplateFS,
		TemplateExtension: config.TemplateExtension,
		LDelim:            config.LDelim,
		RDelim:            config.RDelim,
		BufferDotType:     bufferDot.typ,
		FlusherDotType:    flusherDot.typ,
		Funcs:             funcs,
		ExtraPatterns:     extraPatterns,
		FieldDocs:         fieldDocs,
		MetaDocs:          metaDocs,
		FuncDocs:          funcDocs,
		DeprecatedFuncs:   deprecatedFuncs,
		HandleMeta: func(routes []analyze.RouteInfo) (map[string]bool, []error) {
			xtRoutes := fromAnalyzeRoutes(routes)
			claimed := make(map[string]bool)
			var errs []error
			for _, mh := range metaHandlers {
				handled, mhErr := mh.HandleMeta(cloneRouteInfos(xtRoutes))
				for _, name := range handled {
					claimed[name] = true
				}
				if mhErr != nil {
					if doc, ok := mh.(Documenter); ok {
						for name := range doc.Docs().Meta {
							claimed[name] = true
						}
					}
					errs = append(errs, mhErr)
				}
			}
			return claimed, errs
		},
	})
	if err != nil {
		return nil, err
	}
	if len(configDiags) > 0 {
		res.Diagnostics = append(configDiags, res.Diagnostics...)
	}
	return res, nil
}

func toAnalyzePluginDocs(pd PluginDocs) analyze.PluginDocs {
	out := analyze.PluginDocs{Doc: pd.Doc}
	if len(pd.Members) > 0 {
		out.Members = make(map[string]analyze.MemberDoc, len(pd.Members))
		for k, v := range pd.Members {
			out.Members[k] = analyze.MemberDoc{Signature: v.Signature, Doc: v.Doc}
		}
	}
	if len(pd.Meta) > 0 {
		out.Meta = make(map[string]analyze.MemberDoc, len(pd.Meta))
		for k, v := range pd.Meta {
			out.Meta[k] = analyze.MemberDoc{Signature: v.Signature, Doc: v.Doc}
		}
	}
	return out
}

func fromAnalyzeMetas(in []analyze.Meta) []Meta {
	if len(in) == 0 {
		return nil
	}
	out := make([]Meta, len(in))
	for i, m := range in {
		out[i] = Meta{Name: m.Name, Args: m.Args}
	}
	return out
}

func fromAnalyzeRoutes(in []analyze.RouteInfo) []RouteInfo {
	out := make([]RouteInfo, len(in))
	for i, r := range in {
		out[i] = RouteInfo{
			Pattern: r.Pattern,
			Path:    r.Path,
			Meta:    fromAnalyzeMetas(r.Meta),
		}
	}
	return out
}
