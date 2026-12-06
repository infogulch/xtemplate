package xtemplate

//go:generate go run ./internal/docgen

import (
	"errors"
	"fmt"
	"maps"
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
	for _, err := range validatePrecompress(config.Precompress) {
		configDiags = append(configDiags, analyze.Diagnostic{Message: err.Error()})
	}
	config.Precompress = nil
	if _, errs := buildCrossOrigin(config.CrossOrigin); len(errs) > 0 {
		for _, err := range errs {
			configDiags = append(configDiags, analyze.Diagnostic{Message: err.Error()})
		}
	}

	origOnCloseLen := len(config.onClose)
	defer func() {
		added := config.onClose[origOnCloseLen:]
		err = errors.Join(err, onCloseFunc(&added)())
	}()

	if err := config.resolveOfflineTemplateFS("analyze"); err != nil {
		return nil, err
	}

	funcs := config.buildFuncMap()
	deprecatedFuncs := maps.Clone(sproutDeprecatedFuncs())
	for name := range xtemplateFuncs {
		delete(deprecatedFuncs, name)
	}
	for _, extra := range config.FuncMaps {
		for name := range extra {
			delete(deprecatedFuncs, name)
		}
	}

	// Resolve plugins and collect documentation before walking templates so
	// even broken workspaces still expose plugin completions and hover docs.
	rp, err := resolveInstancePlugins(&Instance{config: config, funcs: funcs})
	if err != nil {
		return nil, err
	}
	bufferDot, flusherDot, err := rp.makeDots()
	if err != nil {
		return nil, err
	}

	fieldDocs := make(map[string]analyze.PluginDocs)
	metaDocs := make(map[string]analyze.MemberDoc)
	for _, p := range slices.Concat(rp.builtins, rp.user) {
		doc, ok := p.(Documenter)
		if !ok {
			continue
		}
		pd := doc.Docs()
		if dp, ok := p.(DotProvider); ok {
			fieldDocs[dp.FieldName()] = toAnalyzePluginDocs(pd)
		}
		for k, v := range pd.Meta {
			metaDocs[k] = analyze.MemberDoc{Signature: v.Signature, Doc: v.Doc}
		}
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
			for _, mh := range rp.metaHandlers {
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
