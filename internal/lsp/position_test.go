package lsp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
)

func TestLineIndex_UTF16SurrogatePairs(t *testing.T) {
	// '🔥' is 4 UTF-8 bytes and 2 UTF-16 code units.
	src := "hi 🔥 {{.X}}\nsecond"
	li := newLineIndex(src)

	// Offset of "{{" is: len("hi ") [3] + len("🔥") [4] + len(" ") [1] = 8 bytes.
	// In UTF-16: 3 + 2 + 1 = 6 characters.
	pos := li.offsetToPos(8)
	if pos.Line != 0 || pos.Character != 6 {
		t.Fatalf("offsetToPos(8) = %+v, want {Line:0 Character:6}", pos)
	}
	if back := li.posToOffset(pos); back != 8 {
		t.Fatalf("posToOffset(%+v) = %d, want 8", pos, back)
	}

	// Second line start is byte 15 (3 + 4 + 1 + 6 + 1).
	p2 := li.offsetToPos(15)
	if p2.Line != 1 || p2.Character != 0 {
		t.Fatalf("offsetToPos(15) = %+v, want {Line:1 Character:0}", p2)
	}
	if back := li.posToOffset(Position{Line: 1, Character: 3}); back != 18 {
		t.Fatalf("posToOffset(1,3) = %d, want 18", back)
	}
}

func TestURIConversion(t *testing.T) {
	if got := uriToPath("file:///C:/Users/dev/index.html"); filepath.ToSlash(got) != "C:/Users/dev/index.html" {
		t.Fatalf("uriToPath Windows URI = %q", got)
	}
	dir := t.TempDir()
	full := filepath.Join(dir, "index.html")
	u := pathToURI(full)
	if back := uriToPath(u); back != full {
		t.Fatalf("round-trip pathToURI/uriToPath: %q -> %q -> %q", full, u, back)
	}
}

func TestOverlayFS_NewUnsavedFileAndDir(t *testing.T) {
	base := afero.NewMemMapFs()
	_ = afero.WriteFile(base, "index.html", []byte("old"), 0o644)

	ov := newOverlayFS(base, map[string][]byte{
		"index.html":        []byte("new"),
		"sub/unsaved.html":  []byte("hello"),
	})

	got, err := afero.ReadFile(ov, "index.html")
	if err != nil || string(got) != "new" {
		t.Fatalf("ReadFile(index.html) = %q, %v", got, err)
	}
	got2, err := afero.ReadFile(ov, "sub/unsaved.html")
	if err != nil || string(got2) != "hello" {
		t.Fatalf("ReadFile(sub/unsaved.html) = %q, %v", got2, err)
	}

	var walked []string
	if err := afero.Walk(ov, ".", func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			walked = append(walked, filepath.ToSlash(p))
		}
		return nil
	}); err != nil {
		t.Fatalf("Walk(ov): %v", err)
	}
	if len(walked) != 2 {
		t.Fatalf("walked = %v, want 2 files", walked)
	}
}
