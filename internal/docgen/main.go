// Command docgen extracts Go doc comments and named-parameter method signatures
// from xtemplate's built-in dot types, template functions, and core provider
// packages, writing docs_gen.go files that implement xtemplate.Documenter.
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/doc"
	"go/format"
	"go/parser"
	"go/printer"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type memberInfo struct {
	Signature string
	Doc       string
}

type typeInfo struct {
	Doc     string
	Members map[string]memberInfo
}

type providerTarget struct {
	dir        string
	pkg        string
	configType string
	valueTypes []string // first is default; optional second is writable variant (dotfs)
	writable   bool     // dotfs special case: toggle on p.Writable
	metaDocs   map[string]memberInfo
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "docgen: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	if err := generateRoot(); err != nil {
		return err
	}

	targets := []providerTarget{
		{dir: "providers/dotsql", pkg: "dotsql", configType: "DotSQLConfig", valueTypes: []string{"DotSQL"}},
		{dir: "providers/dotfs", pkg: "dotfs", configType: "DotFSConfig", valueTypes: []string{"DotFS", "DotFSRW"}, writable: true},
		{dir: "providers/dotflags", pkg: "dotflags", configType: "DotFlagsConfig", valueTypes: []string{"DotFlags"}},
		{dir: "providers/dotbus", pkg: "dotbus", configType: "DotBusConfig", valueTypes: []string{"DotBus"}},
		{dir: "providers/dotnats", pkg: "dotnats", configType: "DotNATSConfig", valueTypes: []string{"DotNATS"}},
		{dir: "providers/dotsmtp", pkg: "dotsmtp", configType: "DotSMTPConfig", valueTypes: []string{"DotSMTP"}},
		{
			dir:        "providers/dotauthz",
			pkg:        "dotauthz",
			configType: "DotAuthzConfig",
			valueTypes: []string{"DotAuthz"},
			metaDocs: map[string]memberInfo{
				"authz": {
					Signature: `meta "authz" <clause>...`,
					Doc:       `Declares route or hidden-file authorization policy for dotauthz. Route clauses: "public", "authenticated", "deny", "allow <role>...", "query <SQL>", "role_query <SQL>", "params <param>...", "check". Hidden-file clauses: "role <name> <implied...>", "pattern <mux-pattern>" (followed by route clauses), or standalone "public|authenticated|deny|check <mux-pattern>".`,
				},
			},
		},
	}

	for _, t := range targets {
		if err := generateProvider(t); err != nil {
			return err
		}
	}
	return nil
}

func parsePackage(dir string) (*token.FileSet, *doc.Package, map[string]string, error) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, nil, err
	}
	var fileSlice []*ast.File
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "docs_gen.go" {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ParseComments)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("parse %s: %w", filepath.Join(dir, name), err)
		}
		fileSlice = append(fileSlice, f)
	}
	// Scan unexported xtemplateFuncs before doc.NewFromFiles prunes unexported decls.
	funcMapping := scanFuncMap(fileSlice, "xtemplateFuncs")
	dpkg, err := doc.NewFromFiles(fset, fileSlice, dir, doc.PreserveAST|doc.AllDecls)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("doc %s: %w", dir, err)
	}
	return fset, dpkg, funcMapping, nil
}

func scanFuncMap(files []*ast.File, varName string) map[string]string {
	mapping := make(map[string]string)
	for _, f := range files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || len(vs.Names) == 0 || vs.Names[0].Name != varName || len(vs.Values) == 0 {
					continue
				}
				cl, ok := vs.Values[0].(*ast.CompositeLit)
				if !ok {
					continue
				}
				for _, elt := range cl.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					kLit, ok1 := kv.Key.(*ast.BasicLit)
					vIdent, ok2 := kv.Value.(*ast.Ident)
					if !ok1 || !ok2 {
						continue
					}
					key, err := strconv.Unquote(kLit.Value)
					if err != nil {
						continue
					}
					mapping[key] = vIdent.Name
				}
			}
		}
	}
	return mapping
}

func extractType(fset *token.FileSet, dpkg *doc.Package, name string) (typeInfo, error) {
	info := typeInfo{Members: make(map[string]memberInfo)}
	for _, dt := range dpkg.Types {
		if dt.Name != name {
			continue
		}
		info.Doc = cleanDoc(dt.Doc)
		for _, m := range dt.Methods {
			if !ast.IsExported(m.Name) {
				continue
			}
			info.Members[m.Name] = memberInfo{
				Signature: formatFuncSig(fset, m.Name, m.Decl.Type),
				Doc:       cleanDoc(m.Doc),
			}
		}
		// Extract exported struct fields.
		for _, spec := range dt.Decl.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || ts.Name.Name != name {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok || st.Fields == nil {
				continue
			}
			for _, field := range st.Fields.List {
				for _, ident := range field.Names {
					if !ident.IsExported() {
						continue
					}
					comment := field.Doc.Text()
					if comment == "" {
						comment = field.Comment.Text()
					}
					info.Members[ident.Name] = memberInfo{
						Signature: ident.Name + " " + formatExpr(fset, field.Type),
						Doc:       cleanDoc(comment),
					}
				}
			}
		}
		return info, nil
	}
	return info, fmt.Errorf("type %q not found in package %s", name, dpkg.Name)
}

func extractRootFuncs(fset *token.FileSet, dpkg *doc.Package, mapping map[string]string) (map[string]memberInfo, error) {
	funcDocs := make(map[string]*doc.Func, len(dpkg.Funcs))
	for _, fn := range dpkg.Funcs {
		funcDocs[fn.Name] = fn
	}
	for _, dt := range dpkg.Types {
		for _, fn := range dt.Funcs {
			funcDocs[fn.Name] = fn
		}
	}

	out := make(map[string]memberInfo, len(mapping))
	for tmplName, goName := range mapping {
		fn, ok := funcDocs[goName]
		if !ok {
			return nil, fmt.Errorf("xtemplateFuncs target %q (for %q) not found", goName, tmplName)
		}
		out[tmplName] = memberInfo{
			Signature: formatFuncSig(fset, tmplName, fn.Decl.Type),
			Doc:       cleanDoc(fn.Doc),
		}
	}
	return out, nil
}

func generateRoot() error {
	fset, dpkg, files, err := parsePackage(".")
	if err != nil {
		return err
	}

	type builtinSpec struct {
		providerType string
		valueType    string
	}
	builtins := []builtinSpec{
		{providerType: "dotXProvider", valueType: "DotX"},
		{providerType: "dotReqProvider", valueType: "DotReq"},
		{providerType: "dotVarsProvider", valueType: "DotVars"},
		{providerType: "dotRespProvider", valueType: "DotResp"},
		{providerType: "*dotFlushProvider", valueType: "DotFlush"},
	}

	var buf bytes.Buffer
	buf.WriteString("// Code generated by internal/docgen; DO NOT EDIT.\n\npackage xtemplate\n\n")

	for _, b := range builtins {
		ti, err := extractType(fset, dpkg, b.valueType)
		if err != nil {
			return err
		}
		fmt.Fprintf(&buf, "func (%s) Docs() ProviderDocs {\n\treturn ProviderDocs{\n", b.providerType)
		fmt.Fprintf(&buf, "\t\tDoc: %s,\n", strconv.Quote(ti.Doc))
		writeMembersMap(&buf, "Members", "MemberDoc", ti.Members)
		buf.WriteString("\t}\n}\n\n")
	}

	funcDocs, err := extractRootFuncs(fset, dpkg, files)
	if err != nil {
		return err
	}
	buf.WriteString("func init() {\n\txtemplateFuncDocs = map[string]MemberDoc{\n")
	for _, name := range slices.Sorted(maps.Keys(funcDocs)) {
		m := funcDocs[name]
		fmt.Fprintf(&buf, "\t\t%s: {Signature: %s, Doc: %s},\n",
			strconv.Quote(name), strconv.Quote(m.Signature), strconv.Quote(m.Doc))
	}
	buf.WriteString("\t}\n}\n")

	return writeFormatted("docs_gen.go", buf.Bytes())
}

func generateProvider(t providerTarget) error {
	fset, dpkg, _, err := parsePackage(t.dir)
	if err != nil {
		return err
	}

	base, err := extractType(fset, dpkg, t.valueTypes[0])
	if err != nil {
		return err
	}

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "// Code generated by internal/docgen; DO NOT EDIT.\n\npackage %s\n\n", t.pkg)
	buf.WriteString("import \"github.com/infogulch/xtemplate\"\n\n")
	fmt.Fprintf(&buf, "var _ xtemplate.Documenter = (*%s)(nil)\n\n", t.configType)

	if t.writable && len(t.valueTypes) == 2 {
		rw, err := extractType(fset, dpkg, t.valueTypes[1])
		if err != nil {
			return err
		}
		merged := maps.Clone(base.Members)
		maps.Copy(merged, rw.Members)
		rwDoc := rw.Doc
		if rwDoc == "" {
			rwDoc = base.Doc
		}
		fmt.Fprintf(&buf, "// Docs returns template-facing documentation for %s.\n", t.configType)
		fmt.Fprintf(&buf, "func (p *%s) Docs() xtemplate.ProviderDocs {\n", t.configType)
		buf.WriteString("\tif p.Writable {\n\t\treturn xtemplate.ProviderDocs{\n")
		fmt.Fprintf(&buf, "\t\t\tDoc: %s,\n", strconv.Quote(rwDoc))
		writeMembersMap(&buf, "Members", "xtemplate.MemberDoc", merged)
		buf.WriteString("\t\t}\n\t}\n")
		buf.WriteString("\treturn xtemplate.ProviderDocs{\n")
		fmt.Fprintf(&buf, "\t\tDoc: %s,\n", strconv.Quote(base.Doc))
		writeMembersMap(&buf, "Members", "xtemplate.MemberDoc", base.Members)
		buf.WriteString("\t}\n}\n")
	} else {
		fmt.Fprintf(&buf, "// Docs returns template-facing documentation for %s.\n", t.configType)
		fmt.Fprintf(&buf, "func (*%s) Docs() xtemplate.ProviderDocs {\n", t.configType)
		buf.WriteString("\treturn xtemplate.ProviderDocs{\n")
		fmt.Fprintf(&buf, "\t\tDoc: %s,\n", strconv.Quote(base.Doc))
		writeMembersMap(&buf, "Members", "xtemplate.MemberDoc", base.Members)
		if len(t.metaDocs) > 0 {
			writeMembersMap(&buf, "Meta", "xtemplate.MemberDoc", t.metaDocs)
		}
		buf.WriteString("\t}\n}\n")
	}

	return writeFormatted(filepath.Join(t.dir, "docs_gen.go"), buf.Bytes())
}

func writeMembersMap(buf *bytes.Buffer, fieldName, elemType string, members map[string]memberInfo) {
	if len(members) == 0 {
		return
	}
	fmt.Fprintf(buf, "\t\t%s: map[string]%s{\n", fieldName, elemType)
	for _, name := range slices.Sorted(maps.Keys(members)) {
		m := members[name]
		fmt.Fprintf(buf, "\t\t\t%s: {Signature: %s, Doc: %s},\n",
			strconv.Quote(name), strconv.Quote(m.Signature), strconv.Quote(m.Doc))
	}
	buf.WriteString("\t\t},\n")
}

func formatFuncSig(fset *token.FileSet, name string, ft *ast.FuncType) string {
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, ft)
	sig := strings.TrimPrefix(buf.String(), "func")
	return name + sig
}

func formatExpr(fset *token.FileSet, expr ast.Expr) string {
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, expr)
	return buf.String()
}

func cleanDoc(s string) string {
	return strings.TrimSpace(s)
}

func writeFormatted(path string, src []byte) error {
	formatted, err := format.Source(src)
	if err != nil {
		return fmt.Errorf("format %s: %w\n%s", path, err, src)
	}
	return os.WriteFile(path, formatted, 0o644)
}
