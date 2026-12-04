package analyze

import (
	"errors"
	"fmt"
	"html/template"
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template/parse"
)

// DotKind classifies which dot struct type a parsed template receives.
type DotKind uint8

const (
	DotKindDynamic DotKind = iota
	DotKindBuffer
	DotKindFlusher
)

// Meta represents a parsed {{meta "<name>" args...}} template directive.
type Meta struct {
	Name string
	Args []string
}

// RouteMatcher recognizes define names that register HTTP routes.
// SSE is a pseudo-method (flushing handler, registered as GET).
var RouteMatcher = regexp.MustCompile("^(GET|POST|PUT|PATCH|DELETE|SSE) (.*)$")

// BuiltinsSkeleton provides skeleton versions of Go's built-in template
// functions so text/template/parse.Parse validates argument counts at parse
// time without executing them.
var BuiltinsSkeleton = template.FuncMap{
	"and":      func(any, ...any) any { return nil },
	"call":     func(any, ...any) (any, error) { return nil, nil },
	"html":     template.HTMLEscaper,
	"index":    func(any, ...any) (any, error) { return nil, nil },
	"slice":    func(any, ...any) (any, error) { return nil, nil },
	"js":       template.JSEscaper,
	"len":      func(any) (int, error) { return 0, nil },
	"not":      func(any) bool { return false },
	"or":       func(any, ...any) any { return nil },
	"print":    fmt.Sprint,
	"printf":   fmt.Sprintf,
	"println":  fmt.Sprintln,
	"urlquery": template.URLQueryEscaper,

	// Comparisons
	"eq": func(any, ...any) (bool, error) { return false, nil },
	"ge": func(any, ...any) (bool, error) { return false, nil },
	"gt": func(any, ...any) (bool, error) { return false, nil },
	"le": func(any, ...any) (bool, error) { return false, nil },
	"lt": func(any, ...any) (bool, error) { return false, nil },
	"ne": func(any, ...any) (bool, error) { return false, nil },
}

var errorType = reflect.TypeFor[error]()

// isRelativeTemplatePath reports whether name uses an explicit relative path
// prefix ("./" or "../"). Bare template names (e.g. "head", "email/welcome.html")
// remain global namespace lookups.
func isRelativeTemplatePath(name string) bool {
	return strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../")
}

// ResolveRelTemplatePath resolves name relative to baseFile's directory when
// name starts with "./" or "../". Returns an error if "../" escapes above the
// template root ("/"). Non-relative names are returned unchanged.
func ResolveRelTemplatePath(baseFile, name string) (string, error) {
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

// RewriteRelativeTemplates rewrites AST nodes parsed from baseFile:
//   - Relative {{template "./..."}} and {{template "../..."}} invocations are
//     resolved to root-relative paths against baseFile.
//   - .X.Template, $.X.Template, and try .X "Template" / try $.X "Template"
//     calls have baseFile prepended as the first argument so DotX.Template can
//     resolve relative paths at runtime (including in pipelines).
func RewriteRelativeTemplates(baseFile string, tree *parse.Tree) error {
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
			resolved, err := ResolveRelTemplatePath(baseFile, n.Name)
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
	if _, err := ResolveRelTemplatePath(baseFile, lit.Text); err != nil {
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

// ExtractMeta extracts and validates {{meta "<name>" args...}} declarations from
// a parsed template tree. When allowMeta is true (route templates and hidden
// file roots), meta is permitted only as a top-level action with string literal
// arguments (no variable assignments, pipelines, or nesting). When allowMeta is
// false (partials and INIT templates), any meta call is rejected.
func ExtractMeta(tree *parse.Tree, allowMeta bool) ([]Meta, error) {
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

// ValidateTemplates statically walks every parsed template tree to catch:
//   - Undefined {{template "name"}} and literal .X.Template "name" targets.
//   - Relative .X.Template paths that escape the template root.
//   - Invalid field/method chains on ., $, and typed local variables against
//     registered DotProvider Prototype() types (with graceful fallback for
//     dynamic maps/interfaces and polymorphic reusable {{define}} templates).
func ValidateTemplates(tmplSet *template.Template, funcs template.FuncMap, kinds map[string]DotKind, bufferDot, flusherDot reflect.Type) error {
	tmpls := tmplSet.Templates()
	slices.SortFunc(tmpls, func(a, c *template.Template) int {
		return strings.Compare(a.Name(), c.Name())
	})

	v := &astValidator{
		templates: tmplSet,
		funcs:     funcs,
	}

	for _, tmpl := range tmpls {
		if tmpl.Tree == nil || tmpl.Tree.Root == nil {
			continue
		}
		var rootType reflect.Type
		switch kinds[tmpl.Name()] {
		case DotKindBuffer:
			rootType = bufferDot
		case DotKindFlusher:
			rootType = flusherDot
		}
		v.tree = tmpl.Tree
		v.file = tmpl.Tree.ParseName
		v.tmplName = tmpl.Name()
		v.content = ""
		v.validateList(tmpl.Tree.Root, rootType, rootType, nil, -1)
	}
	return errors.Join(v.errs...)
}

type astValidator struct {
	templates       *template.Template
	funcs           template.FuncMap
	deprecatedFuncs map[string]string
	tree            *parse.Tree
	file            string
	tmplName        string
	content         string
	errs            []error
	diagnostics     []Diagnostic
	refs            []TemplateRef
	scopes          []Scope
	collectInfo     bool
}

func (v *astValidator) errorf(node parse.Node, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	loc, _ := v.tree.ErrorContext(node)
	v.errs = append(v.errs, fmt.Errorf("%s: %s", loc, msg))
	if v.collectInfo {
		start, end := v.spanOf(node)
		v.diagnostics = append(v.diagnostics, Diagnostic{
			File:        v.file,
			StartOffset: start,
			EndOffset:   end,
			Severity:    SeverityError,
			Message:     msg,
		})
	}
}

func (v *astValidator) warnf(node parse.Node, format string, args ...any) {
	if !v.collectInfo {
		return
	}
	msg := fmt.Sprintf(format, args...)
	start, end := v.spanOf(node)
	v.diagnostics = append(v.diagnostics, Diagnostic{
		File:        v.file,
		StartOffset: start,
		EndOffset:   end,
		Severity:    SeverityWarning,
		Message:     msg,
	})
}

func (v *astValidator) spanOf(node parse.Node) (int, int) {
	if tn, ok := node.(*parse.TemplateNode); ok && v.content != "" {
		start := int(tn.Pos)
		if end, ok := quotedLiteralEnd(v.content, start); ok {
			return start, end
		}
		return start, start + len(strconv.Quote(tn.Name))
	}
	return nodeSpan(node)
}

func quotedLiteralEnd(content string, start int) (int, bool) {
	if start < 0 || start >= len(content) {
		return 0, false
	}
	q := content[start]
	if q == '`' {
		if idx := strings.IndexByte(content[start+1:], '`'); idx >= 0 {
			return start + 1 + idx + 1, true
		}
		return 0, false
	}
	if q == '"' {
		for i := start + 1; i < len(content); i++ {
			if content[i] == '\\' {
				i++
				continue
			}
			if content[i] == '"' {
				return i + 1, true
			}
		}
	}
	return 0, false
}

func nodeSpan(node parse.Node) (int, int) {
	if node == nil {
		return 0, 0
	}
	start := int(node.Position())
	switch n := node.(type) {
	case *parse.StringNode:
		return start, start + len(n.Quoted)
	case *parse.IdentifierNode:
		return start, start + len(n.Ident)
	case *parse.FieldNode:
		return start, start + len(n.String())
	case *parse.VariableNode:
		return start, start + len(n.String())
	case *parse.TemplateNode:
		return start, start + len(strconv.Quote(n.Name))
	default:
		s := node.String()
		if len(s) > 0 {
			return start, start + len(s)
		}
		return start, start + 1
	}
}

func (v *astValidator) recordScope(start, end int, rootType, dotType reflect.Type, vars map[string]reflect.Type) {
	if !v.collectInfo || start < 0 {
		return
	}
	var cloned map[string]reflect.Type
	if len(vars) > 0 {
		cloned = maps.Clone(vars)
	}
	v.scopes = append(v.scopes, Scope{
		File:         v.file,
		TemplateName: v.tmplName,
		StartOffset:  start,
		EndOffset:    end,
		RootType:     rootType,
		DotType:      dotType,
		Vars:         cloned,
	})
}

func (v *astValidator) validateList(list *parse.ListNode, rootType, dotType reflect.Type, parentVars map[string]reflect.Type, endOffset int) (map[string]reflect.Type, map[string]bool) {
	vars := maps.Clone(parentVars)
	if vars == nil {
		vars = make(map[string]reflect.Type)
	}
	shadowed := make(map[string]bool)
	if list == nil {
		return vars, shadowed
	}
	start := int(list.Pos)
	if endOffset < start {
		endOffset = listEndOffset(list)
	}
	v.recordScope(start, endOffset, rootType, dotType, vars)

	for i, child := range list.Nodes {
		nextPos := endOffset
		if i+1 < len(list.Nodes) {
			nextPos = int(list.Nodes[i+1].Position())
		}
		if act, ok := child.(*parse.ActionNode); ok && act.Pipe != nil && !act.Pipe.IsAssign {
			for _, d := range act.Pipe.Decl {
				if len(d.Ident) == 1 && d.Ident[0] != "$" && d.Ident[0] != "$_" {
					shadowed[d.Ident[0]] = true
				}
			}
		}
		changed := v.validateNode(child, rootType, dotType, vars, nextPos)
		if changed {
			v.recordScope(nextPos, endOffset, rootType, dotType, vars)
		}
	}
	return vars, shadowed
}

func mergeBranchReassignments(outer map[string]reflect.Type, branches []branchOut, exhaustive bool) bool {
	if len(outer) == 0 || len(branches) == 0 {
		return false
	}
	changed := false
	for k, orig := range outer {
		// Collect effective type of k after each branch (ignoring shadowed :=).
		types := make([]reflect.Type, 0, len(branches)+1)
		if !exhaustive {
			types = append(types, orig)
		}
		for _, b := range branches {
			if b.shadowed[k] {
				types = append(types, orig)
			} else {
				types = append(types, b.vars[k])
			}
		}
		merged := types[0]
		for _, t := range types[1:] {
			if t != merged {
				merged = nil
				break
			}
		}
		if merged != orig {
			outer[k] = merged
			changed = true
		}
	}
	return changed
}

type branchOut struct {
	vars     map[string]reflect.Type
	shadowed map[string]bool
}

func listEndOffset(list *parse.ListNode) int {
	if list == nil || len(list.Nodes) == 0 {
		if list == nil {
			return 0
		}
		return int(list.Pos)
	}
	last := list.Nodes[len(list.Nodes)-1]
	_, end := nodeSpan(last)
	return end
}

func (v *astValidator) validateNode(node parse.Node, rootType, dotType reflect.Type, vars map[string]reflect.Type, nextPos int) bool {
	if node == nil {
		return false
	}
	switch n := node.(type) {
	case *parse.ListNode:
		v.validateList(n, rootType, dotType, vars, nextPos)
	case *parse.ActionNode:
		return v.validatePipe(n.Pipe, rootType, dotType, vars, true)
	case *parse.PipeNode:
		return v.validatePipe(n, rootType, dotType, vars, true)
	case *parse.CommandNode:
		v.validateCommand(n, false, rootType, dotType, vars)
	case *parse.FieldNode:
		if _, err := resolveChain(dotType, n.Ident); err != nil {
			v.errorf(n, "%v", err)
		}
	case *parse.VariableNode:
		if len(n.Ident) >= 2 {
			if n.Ident[0] == "$" {
				if _, err := resolveChain(rootType, n.Ident[1:]); err != nil {
					v.errorf(n, "%v", err)
				}
			} else if vt, ok := vars[n.Ident[0]]; ok && vt != nil {
				if _, err := resolveChain(vt, n.Ident[1:]); err != nil {
					v.errorf(n, "%v", err)
				}
			}
		}
	case *parse.ChainNode:
		v.validateNode(n.Node, rootType, dotType, vars, nextPos)
		base := v.inferNodeType(n.Node, rootType, dotType, vars)
		if _, err := resolveChain(base, n.Field); err != nil {
			v.errorf(n, "%v", err)
		}
	case *parse.TemplateNode:
		if v.collectInfo {
			start, end := v.spanOf(n)
			v.refs = append(v.refs, TemplateRef{
				File:        v.file,
				StartOffset: start,
				EndOffset:   end,
				Target:      n.Name,
				Kind:        "template",
			})
		}
		if v.templates.Lookup(n.Name) == nil {
			v.errorf(n, "undefined template %q", n.Name)
		}
		v.validatePipe(n.Pipe, rootType, dotType, vars, false)
	case *parse.IfNode:
		changed := v.validatePipe(n.Pipe, rootType, dotType, vars, n.Pipe != nil && n.Pipe.IsAssign)
		condVars := bindControlDecl(vars, n.Pipe, v.inferPipeType(n.Pipe, rootType, dotType, vars))
		listEnd := nextPos
		if n.ElseList != nil {
			listEnd = int(n.ElseList.Pos)
		}
		lv, ls := v.validateList(n.List, rootType, dotType, condVars, listEnd)
		branches := []branchOut{{vars: lv, shadowed: ls}}
		if n.ElseList != nil {
			ev, es := v.validateList(n.ElseList, rootType, dotType, condVars, nextPos)
			branches = append(branches, branchOut{vars: ev, shadowed: es})
		}
		if mergeBranchReassignments(vars, branches, n.ElseList != nil) {
			changed = true
		}
		return changed
	case *parse.WithNode:
		changed := v.validatePipe(n.Pipe, rootType, dotType, vars, n.Pipe != nil && n.Pipe.IsAssign)
		inner := v.inferPipeType(n.Pipe, rootType, dotType, vars)
		condVars := bindControlDecl(vars, n.Pipe, inner)
		listEnd := nextPos
		if n.ElseList != nil {
			listEnd = int(n.ElseList.Pos)
		}
		lv, ls := v.validateList(n.List, rootType, inner, condVars, listEnd)
		branches := []branchOut{{vars: lv, shadowed: ls}}
		if n.ElseList != nil {
			ev, es := v.validateList(n.ElseList, rootType, dotType, condVars, nextPos)
			branches = append(branches, branchOut{vars: ev, shadowed: es})
		}
		if mergeBranchReassignments(vars, branches, n.ElseList != nil) {
			changed = true
		}
		return changed
	case *parse.RangeNode:
		v.validatePipe(n.Pipe, rootType, dotType, vars, false)
		pipeType := v.inferPipeType(n.Pipe, rootType, dotType, vars)
		inner := rangeElemType(pipeType)
		branchVars := maps.Clone(vars)
		if branchVars == nil {
			branchVars = make(map[string]reflect.Type)
		}
		var headerReassign bool
		if n.Pipe != nil {
			switch len(n.Pipe.Decl) {
			case 1:
				if len(n.Pipe.Decl[0].Ident) == 1 {
					name := n.Pipe.Decl[0].Ident[0]
					branchVars[name] = inner
					if n.Pipe.IsAssign && name != "$" && name != "$_" {
						if prev, ok := vars[name]; ok && prev != inner {
							vars[name] = nil
							headerReassign = true
						}
					}
				}
			case 2:
				if len(n.Pipe.Decl[0].Ident) == 1 {
					name := n.Pipe.Decl[0].Ident[0]
					kt := rangeKeyType(pipeType)
					branchVars[name] = kt
					if n.Pipe.IsAssign && name != "$" && name != "$_" {
						if prev, ok := vars[name]; ok && prev != kt {
							vars[name] = nil
							headerReassign = true
						}
					}
				}
				if len(n.Pipe.Decl[1].Ident) == 1 {
					name := n.Pipe.Decl[1].Ident[0]
					branchVars[name] = inner
					if n.Pipe.IsAssign && name != "$" && name != "$_" {
						if prev, ok := vars[name]; ok && prev != inner {
							vars[name] = nil
							headerReassign = true
						}
					}
				}
			}
		}
		listEnd := nextPos
		if n.ElseList != nil {
			listEnd = int(n.ElseList.Pos)
		}
		lv, ls := v.validateList(n.List, rootType, inner, branchVars, listEnd)
		branches := []branchOut{{vars: lv, shadowed: ls}}
		if n.Pipe != nil && !n.Pipe.IsAssign {
			for _, d := range n.Pipe.Decl {
				if len(d.Ident) == 1 {
					branches[0].shadowed[d.Ident[0]] = true
				}
			}
		}
		if n.ElseList != nil {
			ev, es := v.validateList(n.ElseList, rootType, dotType, vars, nextPos)
			branches = append(branches, branchOut{vars: ev, shadowed: es})
		}
		if mergeBranchReassignments(vars, branches, n.ElseList != nil) {
			headerReassign = true
		}
		return headerReassign
	}
	return false
}

func bindControlDecl(vars map[string]reflect.Type, p *parse.PipeNode, pipeType reflect.Type) map[string]reflect.Type {
	condVars := maps.Clone(vars)
	if condVars == nil {
		condVars = make(map[string]reflect.Type)
	}
	if p != nil && len(p.Decl) == 1 && len(p.Decl[0].Ident) == 1 {
		name := p.Decl[0].Ident[0]
		if name != "$" && name != "$_" {
			condVars[name] = pipeType
		}
	}
	return condVars
}

func (v *astValidator) validatePipe(p *parse.PipeNode, rootType, dotType reflect.Type, vars map[string]reflect.Type, bindInOuter bool) bool {
	if p == nil {
		return false
	}
	for i, cmd := range p.Cmds {
		v.validateCommand(cmd, i > 0, rootType, dotType, vars)
	}
	if bindInOuter && len(p.Decl) == 1 && len(p.Decl[0].Ident) == 1 && vars != nil {
		name := p.Decl[0].Ident[0]
		if name != "$" && name != "$_" {
			vars[name] = v.inferPipeType(p, rootType, dotType, vars)
			return true
		}
	}
	return false
}

func (v *astValidator) validateCommand(n *parse.CommandNode, piped bool, rootType, dotType reflect.Type, vars map[string]reflect.Type) {
	if len(n.Args) == 0 {
		return
	}
	for _, arg := range n.Args {
		v.validateNode(arg, rootType, dotType, vars, -1)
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

	if id, ok := n.Args[0].(*parse.IdentifierNode); ok {
		if msg, deprecated := v.deprecatedFuncs[id.Ident]; deprecated {
			v.warnf(id, "deprecated template function %q: %s", id.Ident, msg)
		}
		if !piped && len(v.deprecatedFuncs) > 0 && len(n.Args) >= 3 {
			v.checkSprigArgOrder(id, n.Args[1:], rootType, dotType, vars)
		}
	}

	// Validate method name in `try <recv> "Method" ...` when receiver type is known.
	if id, ok := n.Args[0].(*parse.IdentifierNode); ok && id.Ident == "try" && len(n.Args) >= 3 {
		if methodLit, ok := n.Args[2].(*parse.StringNode); ok {
			recvType := v.inferNodeType(n.Args[1], rootType, dotType, vars)
			if recvType != nil && recvType.Kind() != reflect.Func && recvType.Kind() != reflect.Interface {
				if _, found := lookupMethod(recvType, methodLit.Text); !found {
					v.errorf(methodLit, "type %s has no method %q", recvType, methodLit.Text)
				}
			}
		}
	}
}

var (
	sprigSliceOrderFuncs = map[string]bool{
		"append": true, "prepend": true, "without": true, "slice": true,
	}
	sprigMapOrderFuncs = map[string]bool{
		"get": true, "set": true, "unset": true, "hasKey": true, "pick": true, "omit": true,
	}
)

func (v *astValidator) checkSprigArgOrder(id *parse.IdentifierNode, args []parse.Node, rootType, dotType reflect.Type, vars map[string]reflect.Type) {
	var wantKind reflect.Kind
	var noun string
	switch {
	case sprigSliceOrderFuncs[id.Ident]:
		wantKind = reflect.Slice
		noun = "slice"
	case sprigMapOrderFuncs[id.Ident]:
		wantKind = reflect.Map
		noun = "map"
	default:
		return
	}
	firstType := v.inferNodeType(args[0], rootType, dotType, vars)
	if !isContainerKind(firstType, wantKind) {
		return
	}
	last := args[len(args)-1]
	lastType := v.inferNodeType(last, rootType, dotType, vars)
	if !isDefinitelyNotKind(last, lastType, wantKind) {
		return
	}
	v.warnf(id, "Sprig argument order for %q is deprecated: pass the %s last (e.g. $%s | %s ...)", id.Ident, noun, noun, id.Ident)
}

func isContainerKind(t reflect.Type, want reflect.Kind) bool {
	if t == nil {
		return false
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if want == reflect.Slice {
		return t.Kind() == reflect.Slice || t.Kind() == reflect.Array
	}
	return t.Kind() == want
}

func isDefinitelyNotKind(node parse.Node, t reflect.Type, want reflect.Kind) bool {
	switch node.(type) {
	case *parse.StringNode, *parse.NumberNode, *parse.BoolNode:
		return true
	}
	if t == nil {
		return false
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Interface {
		return false
	}
	return !isContainerKind(t, want)
}

func (v *astValidator) checkLiteralTemplateRef(errNode, baseArg, nameArg parse.Node) {
	baseLit, ok1 := baseArg.(*parse.StringNode)
	nameLit, ok2 := nameArg.(*parse.StringNode)
	if !ok1 || !ok2 {
		return
	}
	resolved, err := ResolveRelTemplatePath(baseLit.Text, nameLit.Text)
	if err != nil {
		v.errorf(errNode, "%v", err)
		return
	}
	if v.collectInfo {
		start, end := nodeSpan(errNode)
		v.refs = append(v.refs, TemplateRef{
			File:        v.file,
			StartOffset: start,
			EndOffset:   end,
			Target:      resolved,
			Kind:        "xtemplate",
		})
	}
	if v.templates.Lookup(resolved) == nil {
		if resolved != nameLit.Text {
			v.errorf(errNode, "undefined template %q (resolved from %q)", resolved, nameLit.Text)
		} else {
			v.errorf(errNode, "undefined template %q", resolved)
		}
	}
}

func (v *astValidator) inferPipeType(p *parse.PipeNode, rootType, dotType reflect.Type, vars map[string]reflect.Type) reflect.Type {
	if p == nil || len(p.Cmds) == 0 {
		return nil
	}
	var piped reflect.Type
	for _, cmd := range p.Cmds {
		piped = v.inferCommandType(cmd, piped, rootType, dotType, vars)
	}
	return piped
}

func (v *astValidator) inferCommandType(cmd *parse.CommandNode, piped, rootType, dotType reflect.Type, vars map[string]reflect.Type) reflect.Type {
	if cmd == nil || len(cmd.Args) == 0 {
		return nil
	}
	if id, ok := cmd.Args[0].(*parse.IdentifierNode); ok {
		switch id.Ident {
		case "collect":
			seqType := piped
			if len(cmd.Args) == 2 {
				seqType = v.inferNodeType(cmd.Args[1], rootType, dotType, vars)
			}
			if elem := iterSeqElemType(seqType); elem != nil {
				return reflect.SliceOf(elem)
			}
			return nil
		case "dict":
			if t := v.inferNodeType(id, rootType, dotType, vars); t != nil && t.Kind() == reflect.Interface {
				return reflect.TypeFor[map[string]any]()
			}
		case "list":
			if t := v.inferNodeType(id, rootType, dotType, vars); t != nil && t.Kind() == reflect.Interface {
				return reflect.TypeFor[[]any]()
			}
		}
	}
	return v.inferNodeType(cmd.Args[0], rootType, dotType, vars)
}

func (v *astValidator) inferNodeType(node parse.Node, rootType, dotType reflect.Type, vars map[string]reflect.Type) reflect.Type {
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
		if len(n.Ident) == 0 {
			return nil
		}
		var base reflect.Type
		if n.Ident[0] == "$" {
			base = rootType
		} else if vars != nil {
			base = vars[n.Ident[0]]
		}
		if len(n.Ident) == 1 || base == nil {
			return base
		}
		t, err := resolveChain(base, n.Ident[1:])
		if err != nil {
			return nil
		}
		return t
	case *parse.ChainNode:
		base := v.inferNodeType(n.Node, rootType, dotType, vars)
		t, err := resolveChain(base, n.Field)
		if err != nil {
			return nil
		}
		return t
	case *parse.PipeNode:
		return v.inferPipeType(n, rootType, dotType, vars)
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

var stringType = reflect.TypeFor[string]()

func resolveMember(t reflect.Type, name string) (reflect.Type, error) {
	if t == nil {
		return nil, nil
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
		if stringType.AssignableTo(base.Key()) {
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
// Matching text/template's goodFunc, a callable must return (T) or (T, error).
func funcReturnType(ft reflect.Type) (reflect.Type, bool) {
	switch ft.NumOut() {
	case 1:
		return ft.Out(0), true
	case 2:
		if ft.Out(1) == errorType {
			return ft.Out(0), true
		}
		return nil, false
	default:
		return nil, false
	}
}

// iterSeqElemType returns V when t is iter.Seq[V] (func(func(V) bool)).
func iterSeqElemType(t reflect.Type) reflect.Type {
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Func || t.NumIn() != 1 || t.NumOut() != 0 {
		return nil
	}
	yield := t.In(0)
	if yield.Kind() == reflect.Func && yield.NumIn() == 1 && yield.NumOut() == 1 && yield.Out(0).Kind() == reflect.Bool {
		return yield.In(0)
	}
	return nil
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

// rangeKeyType returns the key/index type bound to `$k` in `{{range $k, $v := x}}`.
func rangeKeyType(t reflect.Type) reflect.Type {
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Chan:
		return reflect.TypeFor[int]()
	case reflect.Map:
		return t.Key()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return t
	case reflect.Func:
		if t.NumIn() == 1 && t.NumOut() == 0 {
			yield := t.In(0)
			if yield.Kind() == reflect.Func && yield.NumIn() == 2 && yield.NumOut() == 1 && yield.Out(0).Kind() == reflect.Bool {
				return yield.In(0)
			}
		}
		return nil
	default:
		return nil
	}
}
