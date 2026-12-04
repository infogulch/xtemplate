package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocgenMatchesCommittedFilesAndTemplateSig(t *testing.T) {
	generated := make(map[string][]byte)
	repoRoot := filepath.Join("..", "..")
	if err := runWith(repoRoot, func(path string, src []byte) error {
		generated[path] = src
		return nil
	}); err != nil {
		t.Fatalf("runWith: %v", err)
	}
	if len(generated) == 0 {
		t.Fatal("expected generated files")
	}
	for path, want := range generated {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", path, err)
		}
		got = bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n"))
		want = bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n"))
		if !bytes.Equal(got, want) {
			t.Errorf("%s is out of date with go generate ./...", path)
		}
	}
	rootGen := string(generated[filepath.Join(repoRoot, "docs_gen.go")])
	if !strings.Contains(rootGen, `Signature: "Template(name string, dot any) (template.HTML, error)"`) {
		t.Errorf("DotX.Template signature in docs_gen.go did not strip internal base param:\n%s", rootGen)
	}
}

func TestScanFuncMapRejectsInlineClosure(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "bad.go", `package p
var xtemplateFuncs = map[string]any{"inline": func() string { return "" }}
`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scanFuncMap([]*ast.File{f}, "xtemplateFuncs"); err == nil {
		t.Fatal("expected error for inline closure in xtemplateFuncs")
	}
}
