package xtemplate

import (
	"errors"
	"fmt"
	"html/template"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"text/template/parse"
)

type templateDotKind uint8

const (
	dotKindDynamic templateDotKind = iota
	dotKindBuffer
	dotKindFlusher
)

var errorType = reflect.TypeFor[error]()

// isRelativeTemplatePath reports whether name uses an explicit relative path
// prefix ("./" or "../"). Bare template names (e.g. "head", "email/welcome.html")
// remain global namespace lookups.
func isRelativeTemplatePath(name string) bool {
	return strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../")
}

// resolveRelTemplatePath resolves name relative to baseFile's directory when
// name starts with "./" or "../". Returns an error if "../" escapes above the
// template root ("/"). Non-relative names are returned unchanged.
func resolveRelTemplatePath(baseFile, name string) (string, error) {
	if !isRelativeTemplatePath(name) {
		return name, nil
	}
	relDir := strings.TrimPrefix(path.Dir(path.Clean("/"+baseFile)), "/")
	joined := path.Join(relDir, name)
	if joined == ".." || strings.HasPrefix(joined, "../") {
		return "", fmt.Errorf("relative template path %q from %q escapes template root", name, baseFile)
	}
	if joined == "." {
		return "/", nil
	}
	return "/" + joined, nil
}

// rewriteRelativeTemplates rewrites AST nodes parsed from baseFile:
//   - Relative {{template "./..."}} and {{template "../..."}} invocations are
//     resolved to root-relative paths against baseFile.
//   - .X.Template, $.X.Template, and try .X "Template" / try $.X "Template"
//     calls have baseFile prepended as the first argument so DotX.Template can
//     resolve relative paths at runtime (including in pipelines).
func rewriteRelativeTemplates(baseFile string, tree *parse.Tree) error {
	if tree == nil || tree.Root == nil {
		return nil
	}
	return rewriteNode(baseFile, tree, tree.Root)
}

func rewriteNode(baseFile string, tree *parse.Tree, node parse.Node) error {
	if node == nil {
		return nil
	}
	switch n := node.(type) {
	case *parse.ListNode:
		if n == nil {
			return nil
		}
		for _, child := range n.Nodes {
			if err := rewriteNode(baseFile, tree, child); err != nil {
				return err
			}
		}
	case *parse.ActionNode:
		return rewriteNode(baseFile, tree, n.Pipe)
	case *parse.PipeNode:
		if n == nil {
			return nil
		}
		for _, cmd := range n.Cmds {
			if err := rewriteNode(baseFile, tree, cmd); err != nil {
				return err
			}
		}
	case *parse.CommandNode:
		for _, arg := range n.Args {
			if err := rewriteNode(baseFile, tree, arg); err != nil {
				return err
			}
		}
		if len(n.Args) >= 2 && isDotXTemplateCall(n.Args[0]) {
			if err := checkLiteralRelPathEscape(baseFile, tree, n.Args[1]); err != nil {
				return err
			}
			n.Args = slices.Insert(n.Args, 1, newBaseFileNode(n.Pos, baseFile))
		} else if len(n.Args) >= 4 && isTryDotXTemplateCall(n.Args) {
			if err := checkLiteralRelPathEscape(baseFile, tree, n.Args[3]); err != nil {
				return err
			}
			n.Args = slices.Insert(n.Args, 3, newBaseFileNode(n.Pos, baseFile))
		}
	case *parse.ChainNode:
		return rewriteNode(baseFile, tree, n.Node)
	case *parse.TemplateNode:
		if isRelativeTemplatePath(n.Name) {
			resolved, err := resolveRelTemplatePath(baseFile, n.Name)
			if err != nil {
				loc, _ := tree.ErrorContext(n)
				return fmt.Errorf("%s: %w", loc, err)
			}
			n.Name = resolved
		}
		return rewriteNode(baseFile, tree, n.Pipe)
	case *parse.IfNode:
		return rewriteBranch(baseFile, tree, &n.BranchNode)
	case *parse.RangeNode:
		return rewriteBranch(baseFile, tree, &n.BranchNode)
	case *parse.WithNode:
		return rewriteBranch(baseFile, tree, &n.BranchNode)
	}
	return nil
}

func checkLiteralRelPathEscape(baseFile string, tree *parse.Tree, arg parse.Node) error {
	lit, ok := arg.(*parse.StringNode)
	if !ok || !isRelativeTemplatePath(lit.Text) {
		return nil
	}
	if _, err := resolveRelTemplatePath(baseFile, lit.Text); err != nil {
		loc, _ := tree.ErrorContext(lit)
		return fmt.Errorf("%s: %w", loc, err)
	}
	return nil
}

func rewriteBranch(baseFile string, tree *parse.Tree, b *parse.BranchNode) error {
	if err := rewriteNode(baseFile, tree, b.Pipe); err != nil {
		return err
	}
	if err := rewriteNode(baseFile, tree, b.List); err != nil {
		return err
	}
	return rewriteNode(baseFile, tree, b.ElseList)
}

func newBaseFileNode(pos parse.Pos, baseFile string) parse.Node {
	return &parse.StringNode{
		NodeType: parse.NodeString,
		Pos:      pos,
		Quoted:   strconv.Quote(baseFile),
		Text:     baseFile,
	}
}

func isDotXTemplateCall(n parse.Node) bool {
	switch v := n.(type) {
	case *parse.FieldNode:
		return slices.Equal(v.Ident, []string{"X", "Template"})
	case *parse.VariableNode:
		return slices.Equal(v.Ident, []string{"$", "X", "Template"})
	default:
		return false
	}
}

func isDotXNode(n parse.Node) bool {
	switch v := n.(type) {
	case *parse.FieldNode:
		return slices.Equal(v.Ident, []string{"X"})
	case *parse.VariableNode:
		return slices.Equal(v.Ident, []string{"$", "X"})
	default:
		return false
	}
}

func isTryDotXTemplateCall(args []parse.Node) bool {
	if len(args) < 3 {
		return false
	}
	id, ok := args[0].(*parse.IdentifierNode)
	if !ok || id.Ident != "try" {
		return false
	}
	if !isDotXNode(args[1]) {
		return false
	}
	s, ok := args[2].(*parse.StringNode)
	return ok && s.Text == "Template"
}

// extractMeta extracts and validates {{meta "<name>" args...}} declarations from
// a parsed template tree. When allowMeta is true (route templates and hidden
// file roots), meta is permitted only as a top-level action with string literal
// arguments (no variable assignments, pipelines, or nesting). When allowMeta is
// false (partials and INIT templates), any meta call is rejected.
func extractMeta(tree *parse.Tree, allowMeta bool) ([]Meta, error) {
	if tree == nil || tree.Root == nil {
		return nil, nil
	}
	var metas []Meta
	for _, node := range tree.Root.Nodes {
		act, ok := node.(*parse.ActionNode)
		if !ok || act.Pipe == nil || !isMetaCommand(act.Pipe) {
			if err := forbidMeta(tree, node, allowMeta); err != nil {
				return nil, err
			}
			continue
		}
		if !allowMeta {
			loc, _ := tree.ErrorContext(act)
			return nil, fmt.Errorf("%s: meta is only allowed at the top level of route templates and hidden files", loc)
		}
		if len(act.Pipe.Decl) > 0 {
			loc, _ := tree.ErrorContext(act)
			return nil, fmt.Errorf("%s: meta cannot be assigned to a variable", loc)
		}
		if len(act.Pipe.Cmds) != 1 {
			loc, _ := tree.ErrorContext(act)
			return nil, fmt.Errorf("%s: meta cannot be used in a pipeline", loc)
		}
		cmd := act.Pipe.Cmds[0]
		if len(cmd.Args) < 2 {
			loc, _ := tree.ErrorContext(cmd)
			return nil, fmt.Errorf("%s: meta requires a string literal name", loc)
		}
		nameNode, ok := cmd.Args[1].(*parse.StringNode)
		if !ok {
			loc, _ := tree.ErrorContext(cmd.Args[1])
			return nil, fmt.Errorf("%s: meta name must be a string literal", loc)
		}
		if nameNode.Text == "" {
			loc, _ := tree.ErrorContext(nameNode)
			return nil, fmt.Errorf("%s: meta name must not be empty", loc)
		}
		var args []string
		if len(cmd.Args) > 2 {
			args = make([]string, 0, len(cmd.Args)-2)
			for _, arg := range cmd.Args[2:] {
				lit, ok := arg.(*parse.StringNode)
				if !ok {
					loc, _ := tree.ErrorContext(arg)
					return nil, fmt.Errorf("%s: meta arguments must be string literals", loc)
				}
				args = append(args, lit.Text)
			}
		}
		metas = append(metas, Meta{Name: nameNode.Text, Args: args})
	}
	return metas, nil
}

func isMetaCommand(pipe *parse.PipeNode) bool {
	if pipe == nil || len(pipe.Cmds) == 0 || len(pipe.Cmds[0].Args) == 0 {
		return false
	}
	id, ok := pipe.Cmds[0].Args[0].(*parse.IdentifierNode)
	return ok && id.Ident == "meta"
}

func forbidMeta(tree *parse.Tree, node parse.Node, allowMeta bool) error {
	if node == nil {
		return nil
	}
	switch n := node.(type) {
	case *parse.ListNode:
		if n == nil {
			return nil
		}
		for _, child := range n.Nodes {
			if err := forbidMeta(tree, child, allowMeta); err != nil {
				return err
			}
		}
	case *parse.ActionNode:
		return forbidMeta(tree, n.Pipe, allowMeta)
	case *parse.PipeNode:
		if n == nil {
			return nil
		}
		for _, cmd := range n.Cmds {
			if err := forbidMeta(tree, cmd, allowMeta); err != nil {
				return err
			}
		}
	case *parse.CommandNode:
		if len(n.Args) > 0 {
			if id, ok := n.Args[0].(*parse.IdentifierNode); ok && id.Ident == "meta" {
				loc, _ := tree.ErrorContext(n)
				if !allowMeta {
					return fmt.Errorf("%s: meta is only allowed at the top level of route templates and hidden files", loc)
				}
				return fmt.Errorf("%s: meta must be a top-level action", loc)
			}
		}
		for _, arg := range n.Args {
			if err := forbidMeta(tree, arg, allowMeta); err != nil {
				return err
			}
		}
	case *parse.ChainNode:
		return forbidMeta(tree, n.Node, allowMeta)
	case *parse.TemplateNode:
		return forbidMeta(tree, n.Pipe, allowMeta)
	case *parse.IfNode:
		return forbidMetaBranch(tree, &n.BranchNode, allowMeta)
	case *parse.RangeNode:
		return forbidMetaBranch(tree, &n.BranchNode, allowMeta)
	case *parse.WithNode:
		return forbidMetaBranch(tree, &n.BranchNode, allowMeta)
	}
	return nil
}

func forbidMetaBranch(tree *parse.Tree, b *parse.BranchNode, allowMeta bool) error {
	if err := forbidMeta(tree, b.Pipe, allowMeta); err != nil {
		return err
	}
	if err := forbidMeta(tree, b.List, allowMeta); err != nil {
		return err
	}
	return forbidMeta(tree, b.ElseList, allowMeta)
}

// validateTemplates statically walks every parsed template tree in b to catch:
//   - Undefined {{template "name"}} and literal .X.Template "name" targets.
//   - Relative .X.Template paths that escape the template root.
//   - Invalid field/method chains on . and $ against registered DotProvider
//     Prototype() types (with graceful fallback for dynamic maps/interfaces and
//     polymorphic reusable {{define}} templates).
func validateTemplates(b *builder) error {
	tmpls := b.templates.Templates()
	slices.SortFunc(tmpls, func(a, c *template.Template) int {
		return strings.Compare(a.Name(), c.Name())
	})

	v := &astValidator{
		templates: b.templates,
		funcs:     b.funcs,
	}

	for _, tmpl := range tmpls {
		if tmpl.Tree == nil || tmpl.Tree.Root == nil {
			continue
		}
		var rootType reflect.Type
		switch b.templateKinds[tmpl.Name()] {
		case dotKindBuffer:
			rootType = b.bufferDot.typ
		case dotKindFlusher:
			rootType = b.flusherDot.typ
		}
		v.tree = tmpl.Tree
		v.validateNode(tmpl.Tree.Root, rootType, rootType)
	}
	return errors.Join(v.errs...)
}

type astValidator struct {
	templates *template.Template
	funcs     template.FuncMap
	tree      *parse.Tree
	errs      []error
}

func (v *astValidator) errorf(node parse.Node, format string, args ...any) {
	loc, _ := v.tree.ErrorContext(node)
	v.errs = append(v.errs, fmt.Errorf("%s: %s", loc, fmt.Sprintf(format, args...)))
}

func (v *astValidator) validateNode(node parse.Node, rootType, dotType reflect.Type) {
	if node == nil {
		return
	}
	switch n := node.(type) {
	case *parse.ListNode:
		if n == nil {
			return
		}
		for _, child := range n.Nodes {
			v.validateNode(child, rootType, dotType)
		}
	case *parse.ActionNode:
		v.validateNode(n.Pipe, rootType, dotType)
	case *parse.PipeNode:
		if n == nil {
			return
		}
		for _, cmd := range n.Cmds {
			v.validateNode(cmd, rootType, dotType)
		}
	case *parse.CommandNode:
		v.validateCommand(n, rootType, dotType)
	case *parse.FieldNode:
		if _, err := resolveChain(dotType, n.Ident); err != nil {
			v.errorf(n, "%v", err)
		}
	case *parse.VariableNode:
		if len(n.Ident) >= 2 && n.Ident[0] == "$" {
			if _, err := resolveChain(rootType, n.Ident[1:]); err != nil {
				v.errorf(n, "%v", err)
			}
		}
	case *parse.ChainNode:
		v.validateNode(n.Node, rootType, dotType)
		base := v.inferNodeType(n.Node, rootType, dotType)
		if _, err := resolveChain(base, n.Field); err != nil {
			v.errorf(n, "%v", err)
		}
	case *parse.TemplateNode:
		if v.templates.Lookup(n.Name) == nil {
			v.errorf(n, "undefined template %q", n.Name)
		}
		v.validateNode(n.Pipe, rootType, dotType)
	case *parse.IfNode:
		v.validateNode(n.Pipe, rootType, dotType)
		v.validateNode(n.List, rootType, dotType)
		v.validateNode(n.ElseList, rootType, dotType)
	case *parse.WithNode:
		v.validateNode(n.Pipe, rootType, dotType)
		inner := v.inferPipeType(n.Pipe, rootType, dotType)
		v.validateNode(n.List, rootType, inner)
		v.validateNode(n.ElseList, rootType, dotType)
	case *parse.RangeNode:
		v.validateNode(n.Pipe, rootType, dotType)
		inner := rangeElemType(v.inferPipeType(n.Pipe, rootType, dotType))
		v.validateNode(n.List, rootType, inner)
		v.validateNode(n.ElseList, rootType, dotType)
	}
}

func (v *astValidator) validateCommand(n *parse.CommandNode, rootType, dotType reflect.Type) {
	if len(n.Args) == 0 {
		return
	}
	for _, arg := range n.Args {
		v.validateNode(arg, rootType, dotType)
	}

	// Rewritten .X.Template <base> <name> [<dot>]
	if isDotXTemplateCall(n.Args[0]) && len(n.Args) >= 3 {
		v.checkLiteralTemplateRef(n.Args[2], n.Args[1], n.Args[2])
		return
	}

	// Rewritten try .X "Template" <base> <name> [<dot>]
	if isTryDotXTemplateCall(n.Args) && len(n.Args) >= 5 {
		v.checkLiteralTemplateRef(n.Args[4], n.Args[3], n.Args[4])
		return
	}

	// Validate method name in `try <recv> "Method" ...` when receiver type is known.
	if id, ok := n.Args[0].(*parse.IdentifierNode); ok && id.Ident == "try" && len(n.Args) >= 3 {
		if methodLit, ok := n.Args[2].(*parse.StringNode); ok {
			recvType := v.inferNodeType(n.Args[1], rootType, dotType)
			if recvType != nil && recvType.Kind() != reflect.Func && recvType.Kind() != reflect.Interface {
				if _, found := lookupMethod(recvType, methodLit.Text); !found {
					v.errorf(methodLit, "type %s has no method %q", recvType, methodLit.Text)
				}
			}
		}
	}
}

func (v *astValidator) checkLiteralTemplateRef(errNode, baseArg, nameArg parse.Node) {
	baseLit, ok1 := baseArg.(*parse.StringNode)
	nameLit, ok2 := nameArg.(*parse.StringNode)
	if !ok1 || !ok2 {
		return
	}
	resolved, err := resolveRelTemplatePath(baseLit.Text, nameLit.Text)
	if err != nil {
		v.errorf(errNode, "%v", err)
		return
	}
	if v.templates.Lookup(resolved) == nil {
		if resolved != nameLit.Text {
			v.errorf(errNode, "undefined template %q (resolved from %q)", resolved, nameLit.Text)
		} else {
			v.errorf(errNode, "undefined template %q", resolved)
		}
	}
}

func (v *astValidator) inferPipeType(p *parse.PipeNode, rootType, dotType reflect.Type) reflect.Type {
	if p == nil || len(p.Cmds) == 0 {
		return nil
	}
	return v.inferCommandType(p.Cmds[len(p.Cmds)-1], rootType, dotType)
}

func (v *astValidator) inferCommandType(cmd *parse.CommandNode, rootType, dotType reflect.Type) reflect.Type {
	if cmd == nil || len(cmd.Args) == 0 {
		return nil
	}
	return v.inferNodeType(cmd.Args[0], rootType, dotType)
}

func (v *astValidator) inferNodeType(node parse.Node, rootType, dotType reflect.Type) reflect.Type {
	switch n := node.(type) {
	case *parse.DotNode:
		return dotType
	case *parse.FieldNode:
		t, err := resolveChain(dotType, n.Ident)
		if err != nil {
			return nil
		}
		return t
	case *parse.VariableNode:
		if len(n.Ident) == 1 && n.Ident[0] == "$" {
			return rootType
		}
		if len(n.Ident) >= 2 && n.Ident[0] == "$" {
			t, err := resolveChain(rootType, n.Ident[1:])
			if err != nil {
				return nil
			}
			return t
		}
		return nil
	case *parse.ChainNode:
		base := v.inferNodeType(n.Node, rootType, dotType)
		t, err := resolveChain(base, n.Field)
		if err != nil {
			return nil
		}
		return t
	case *parse.PipeNode:
		return v.inferPipeType(n, rootType, dotType)
	case *parse.IdentifierNode:
		fn, ok := v.funcs[n.Ident]
		if !ok || fn == nil {
			return nil
		}
		ft := reflect.TypeOf(fn)
		if ft.Kind() != reflect.Func {
			return nil
		}
		t, _ := funcReturnType(ft)
		return t
	default:
		return nil
	}
}

// resolveChain validates a sequence of field/method identifiers starting from t.
// A nil type means dynamic/unknown and stops checking without error.
func resolveChain(t reflect.Type, idents []string) (reflect.Type, error) {
	cur := t
	for _, name := range idents {
		if cur == nil {
			return nil, nil
		}
		next, err := resolveMember(cur, name)
		if err != nil {
			return nil, err
		}
		cur = next
	}
	return cur, nil
}

// voidSentinel represents a method with no template return value (e.g. error-only
// like ParseForm() error or SendSSE(...) error) so further chaining errors.
var voidSentinel = reflect.TypeFor[struct{ _noTemplateReturn struct{} }]()

func resolveMember(t reflect.Type, name string) (reflect.Type, error) {
	if t == nil {
		return nil, nil
	}
	if t == voidSentinel {
		return nil, fmt.Errorf("cannot access %q on method with no return value", name)
	}

	// Check methods first (matching text/template's evalField priority).
	if m, ok := lookupMethod(t, name); ok {
		ret, valid := funcReturnType(m.Type)
		if !valid {
			return nil, fmt.Errorf("method %q on %s has incompatible return signature for templates", name, t)
		}
		return ret, nil
	}

	// Dereference pointer types for field/map/interface inspection.
	base := t
	for base.Kind() == reflect.Pointer {
		base = base.Elem()
	}

	switch base.Kind() {
	case reflect.Interface:
		// Dynamic interface value (e.g. any, fs.FileInfo): graceful fallback.
		return nil, nil
	case reflect.Map:
		if base.Key().Kind() == reflect.String {
			return base.Elem(), nil
		}
		return nil, fmt.Errorf("type %s has no field or method %q (map key is %s, not string)", t, name, base.Key())
	case reflect.Struct:
		if f, ok := base.FieldByName(name); ok && f.IsExported() {
			return f.Type, nil
		}
		return nil, fmt.Errorf("type %s has no field or method %q", t, name)
	default:
		return nil, fmt.Errorf("type %s has no field or method %q", t, name)
	}
}

func lookupMethod(t reflect.Type, name string) (reflect.Method, bool) {
	if m, ok := t.MethodByName(name); ok {
		return m, true
	}
	// text/template invokes pointer-receiver methods on addressable values
	// (e.g. DotReq.ReadBody when Prototype returns DotReq{}).
	if t.Kind() != reflect.Pointer && t.Kind() != reflect.Interface {
		if m, ok := reflect.PointerTo(t).MethodByName(name); ok {
			return m, true
		}
	}
	return reflect.Method{}, false
}

// funcReturnType returns the value type exposed to templates for a func/method.
// In text/template, a callable may return (T), (error), or (T, error).
func funcReturnType(ft reflect.Type) (reflect.Type, bool) {
	switch ft.NumOut() {
	case 0:
		return voidSentinel, true
	case 1:
		if ft.Out(0).Implements(errorType) {
			return voidSentinel, true
		}
		return ft.Out(0), true
	case 2:
		if ft.Out(1).Implements(errorType) {
			return ft.Out(0), true
		}
		return nil, false
	default:
		return nil, false
	}
}

// rangeElemType returns the element type bound to `.` inside `{{range x}}`.
func rangeElemType(t reflect.Type) reflect.Type {
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Chan, reflect.Map:
		return t.Elem()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return t
	case reflect.Func:
		// Go 1.23+ iter.Seq[V] / iter.Seq2[K, V]
		if t.NumIn() == 1 && t.NumOut() == 0 {
			yield := t.In(0)
			if yield.Kind() == reflect.Func && yield.NumOut() == 1 && yield.Out(0).Kind() == reflect.Bool {
				switch yield.NumIn() {
				case 1:
					return yield.In(0)
				case 2:
					return yield.In(1)
				}
			}
		}
		return nil
	default:
		return nil
	}
}
