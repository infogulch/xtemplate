package lsp

import (
	"io/fs"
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

	// Invalid UTF-8 byte sequence advances UTF-16 column by 1 consistently in both directions.
	bad := "a\xffb"
	bli := newLineIndex(bad)
	bPos := bli.offsetToPos(2)
	if bPos.Character != 2 {
		t.Fatalf("offsetToPos invalid UTF-8 = %+v, want col 2", bPos)
	}
	if back := bli.posToOffset(bPos); back != 2 {
		t.Fatalf("posToOffset invalid UTF-8 = %d, want 2", back)
	}
}

func TestURIConversion(t *testing.T) {
	if got := uriToPath("file:///C:/Users/dev/index.html"); filepath.ToSlash(got) != "C:/Users/dev/index.html" {
		t.Fatalf("uriToPath Windows URI = %q", got)
	}
	if got := uriToPath("file://fileserver/share/tpl/index.html"); filepath.ToSlash(got) != "//fileserver/share/tpl/index.html" {
		t.Fatalf("uriToPath UNC URI = %q", got)
	}
	dir := t.TempDir()
	// Verify paths containing '#' and '?' round-trip cleanly via URL escaping.
	full := filepath.Join(dir, "route#1?x.html")
	u := pathToURI(full)
	if back := uriToPath(u); back != full {
		t.Fatalf("round-trip pathToURI/uriToPath: %q -> %q -> %q", full, u, back)
	}
}

func TestOverlayFS_NewUnsavedFileAndDir(t *testing.T) {
	base := afero.NewMemMapFs()
	_ = afero.WriteFile(base, "index.html", []byte("old"), 0o644)

	ov := newOverlayFS(base, map[string][]byte{
		"index.html":       []byte("new"),
		"sub/unsaved.html": []byte("hello"),
	})

	got, err := afero.ReadFile(ov, "index.html")
	if err != nil || string(got) != "new" {
		t.Fatalf("ReadFile(index.html) = %q, %v", got, err)
	}
	// Verify OpenFile(O_RDONLY) also reads from overlay rather than base.
	f, err := ov.OpenFile("index.html", os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	buf := make([]byte, 3)
	_, _ = f.Read(buf)
	_ = f.Close()
	if string(buf) != "new" {
		t.Fatalf("OpenFile read = %q, want %q", buf, "new")
	}

	got2, err := afero.ReadFile(ov, "sub/unsaved.html")
	if err != nil || string(got2) != "hello" {
		t.Fatalf("ReadFile(sub/unsaved.html) = %q, %v", got2, err)
	}

	var walked []string
	if err := fs.WalkDir(afero.NewIOFS(ov), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			walked = append(walked, p)
		}
		return nil
	}); err != nil {
		t.Fatalf("WalkDir(ov): %v", err)
	}
	if len(walked) != 2 {
		t.Fatalf("walked = %v, want 2 files", walked)
	}
}
