package xtemplate

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"text/template/parse"
)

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
