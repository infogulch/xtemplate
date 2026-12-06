package xtemplate

import (
	"fmt"
	"iter"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
)

func TestFuncMarkdown(t *testing.T) {
	t.Run("yaml front matter splits meta and body", func(t *testing.T) {
		doc, err := funcMarkdown("---\ntitle: Hello\n---\nbody **content**")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if doc.Meta["title"] != "Hello" {
			t.Errorf("Meta[title] = %v, want %q", doc.Meta["title"], "Hello")
		}
		if !strings.Contains(string(doc.Body), "<strong>content</strong>") {
			t.Errorf("Body = %q, want rendered markdown", doc.Body)
		}
	})

	t.Run("toml front matter", func(t *testing.T) {
		doc, err := funcMarkdown("+++\ntitle = \"Hi\"\n+++\nbody")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if doc.Meta["title"] != "Hi" {
			t.Errorf("Meta[title] = %v, want %q", doc.Meta["title"], "Hi")
		}
	})

	t.Run("no front matter leaves Meta nil", func(t *testing.T) {
		doc, err := funcMarkdown("just body")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if doc.Meta != nil {
			t.Errorf("Meta = %v, want nil", doc.Meta)
		}
	})

	t.Run("accepts io.Reader", func(t *testing.T) {
		doc, err := funcMarkdown(strings.NewReader("---\ntitle: R\n---\nbody"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if doc.Meta["title"] != "R" {
			t.Errorf("Meta[title] = %v, want %q", doc.Meta["title"], "R")
		}
	})

	t.Run("unsupported input type errors", func(t *testing.T) {
		if _, err := funcMarkdown(42); err == nil {
			t.Error("expected an error for unsupported input type")
		}
	})
}

func TestFuncHumanize(t *testing.T) {
	t.Run("size", func(t *testing.T) {
		got, err := funcHumanize("size", "2048000")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if want := humanize.Bytes(2048000); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("time", func(t *testing.T) {
		stamp := time.Now().Add(-2 * time.Hour).Format(time.RFC1123Z)
		got, err := funcHumanize("time", stamp)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(got, "ago") {
			t.Errorf("got %q, expected a relative time containing \"ago\"", got)
		}
	})

	t.Run("bad size input returns error", func(t *testing.T) {
		_, err := funcHumanize("size", "not-a-number")
		if err == nil {
			t.Error("expected an error for non-numeric size input")
		}
	})

	t.Run("unknown format type returns error", func(t *testing.T) {
		_, err := funcHumanize("bogus", "x")
		if err == nil {
			t.Error("expected an error for unknown format type")
		}
	})
}

type tryGreeter struct {
	name string
}

func (g tryGreeter) Greet() (string, error) {
	return "hello " + g.name, nil
}

func TestFuncTry(t *testing.T) {
	t.Run("two-return func succeeds", func(t *testing.T) {
		fn := func(s string) (string, error) { return "hi" + s, nil }
		res, err := funcTry(fn, "!")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.OK() {
			t.Errorf("OK() = false, want true (Error=%v)", res.Error)
		}
		if res.Value != "hi!" {
			t.Errorf("Value = %v, want %q", res.Value, "hi!")
		}
	})

	t.Run("func returns error", func(t *testing.T) {
		fn := func() (string, error) { return "", fmt.Errorf("boom") }
		res, err := funcTry(fn)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.OK() {
			t.Error("OK() = true, want false")
		}
		if res.Error == nil {
			t.Error("expected res.Error to be set")
		}
	})

	t.Run("one-return error func", func(t *testing.T) {
		fn := func() error { return nil }
		res, err := funcTry(fn)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.OK() {
			t.Errorf("OK() = false, want true (Error=%v)", res.Error)
		}
		if res.Value != nil {
			t.Errorf("Value = %v, want nil", res.Value)
		}
	})

	t.Run("method dispatch by name", func(t *testing.T) {
		res, err := funcTry(tryGreeter{name: "world"}, "Greet")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.OK() {
			t.Errorf("OK() = false, want true (Error=%v)", res.Error)
		}
		if res.Value != "hello world" {
			t.Errorf("Value = %v, want %q", res.Value, "hello world")
		}
	})

	t.Run("nil func errors", func(t *testing.T) {
		_, err := funcTry(nil)
		if err == nil {
			t.Error("expected an error for nil func")
		}
		var typedNil func() error
		if _, err := funcTry(typedNil); err == nil {
			t.Error("expected an error for typed-nil func")
		}
	})

	t.Run("non-callable without method name errors", func(t *testing.T) {
		_, err := funcTry(42)
		if err == nil {
			t.Error("expected an error for non-callable value with no method name")
		}
	})

	t.Run("variadic func with nil arguments", func(t *testing.T) {
		fn := func(prefix string, args ...any) (int, error) {
			if prefix != "q" {
				return 0, fmt.Errorf("unexpected prefix %q", prefix)
			}
			for i, a := range args {
				if i == 0 && a != nil {
					return 0, fmt.Errorf("args[0] = %#v, want nil", a)
				}
				if i == 2 && a != nil {
					return 0, fmt.Errorf("args[2] = %#v, want nil", a)
				}
			}
			return len(args), nil
		}
		res, err := funcTry(fn, "q", nil, "x", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.OK() || res.Value != 3 {
			t.Fatalf("got OK=%v Value=%v Error=%v, want OK=true Value=3", res.OK(), res.Value, res.Error)
		}
	})

	t.Run("invalid args return error instead of panicking", func(t *testing.T) {
		fn := func(s string) (string, error) { return s, nil }
		if _, err := funcTry(fn); err == nil {
			t.Error("too few args: expected error, got nil")
		}
		if _, err := funcTry(fn, "a", "b"); err == nil {
			t.Error("too many args: expected error, got nil")
		}
		if _, err := funcTry(fn, 123); err == nil {
			t.Error("wrong type: expected error, got nil")
		}
		if _, err := funcTry(fn, nil); err == nil {
			t.Error("nil for string: expected error, got nil")
		}
		if _, err := funcTry(fn, "a", nil); err == nil {
			t.Error("excess nil arg: expected error, got nil")
		}
	})
}

func TestFuncIdx(t *testing.T) {
	arr := []string{"a", "b", "c", "d"}
	got, err := funcIdx(2, arr)
	if err != nil {
		t.Errorf("funcIdx(2, %v) returned unexpected error: %v", arr, err)
	}
	if got != "c" {
		t.Errorf("funcIdx(2, %v) = %v, want %q", arr, got, "c")
	}

	if _, err := funcIdx(99, arr); err == nil {
		t.Errorf("funcIdx(99, %v) expected an out-of-range error, got nil", arr)
	}

	if _, err := funcIdx(-1, arr); err == nil {
		t.Errorf("funcIdx(-1, %v) expected an out-of-range error, got nil", arr)
	}

	if _, err := funcIdx(0, 42); err == nil {
		t.Errorf("funcIdx(0, 42) expected a non-indexable error, got nil")
	}
}

func TestFuncCollect(t *testing.T) {
	t.Run("typed int sequence", func(t *testing.T) {
		seq := iter.Seq[int](func(yield func(int) bool) {
			for _, n := range []int{10, 20, 30} {
				if !yield(n) {
					return
				}
			}
		})
		got, err := funcCollect(seq)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		ints, ok := got.([]int)
		if !ok {
			t.Fatalf("got type %T, want []int", got)
		}
		if !slices.Equal(ints, []int{10, 20, 30}) {
			t.Errorf("got %v, want [10 20 30]", ints)
		}
	})

	t.Run("empty and typed-nil sequences return empty typed slice", func(t *testing.T) {
		empty := iter.Seq[string](func(func(string) bool) {})
		got, err := funcCollect(empty)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ss, ok := got.([]string); !ok || len(ss) != 0 {
			t.Errorf("empty seq: got %#v, want empty []string", got)
		}

		var nilSeq iter.Seq[string]
		got, err = funcCollect(nilSeq)
		if err != nil {
			t.Fatalf("unexpected error for typed nil seq: %v", err)
		}
		if ss, ok := got.([]string); !ok || len(ss) != 0 {
			t.Errorf("typed nil seq: got %#v, want empty []string", got)
		}
	})

	t.Run("rejects nil and non-iter.Seq values", func(t *testing.T) {
		for _, bad := range []any{
			nil,
			42,
			[]string{"a"},
			func() {},
			iter.Seq2[int, string](func(func(int, string) bool) {}),
		} {
			if _, err := funcCollect(bad); err == nil {
				t.Errorf("funcCollect(%T): expected error, got nil", bad)
			}
		}
	})
}

func TestAddPolicyAndMarkdown_Guards(t *testing.T) {
	assertPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s: expected panic, got none", name)
			}
		}()
		fn()
	}
	assertPanic("empty bluemonday name", func() {
		AddBlueMondayPolicy("", bluemonday.StrictPolicy())
	})
	assertPanic("nil bluemonday policy", func() {
		AddBlueMondayPolicy("_test_nil_bm", nil)
	})
	assertPanic("empty markdown name", func() {
		AddMarkdownConfig("", goldmark.New())
	})
	assertPanic("nil markdown config", func() {
		AddMarkdownConfig("_test_nil_md", nil)
	})
}
