package lsp_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/internal/lsp"
	"github.com/infogulch/xtemplate/plugins/dotauthz"
	"github.com/infogulch/xtemplate/plugins/dotfs"
	"github.com/infogulch/xtemplate/plugins/dotsql"
	"github.com/spf13/afero"
)

type testClient struct {
	t      *testing.T
	w      io.Writer
	msgs   chan []byte
	nextID int
	diags  map[string][]lsp.Diagnostic
}

func startTestServer(t *testing.T, tplFiles map[string]string, opts ...xtemplate.Option) (*testClient, string) {
	t.Helper()
	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	if err := os.MkdirAll(tplDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range tplFiles {
		full := filepath.Join(tplDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	srv := lsp.NewServer(c2sR, s2cW, "test", nil, func(string) (xtemplate.Config, string, error) {
		cfg, err := xtemplate.New().Options(append([]xtemplate.Option{
			xtemplate.WithTemplateDir(tplDir),
		}, opts...)...)
		if err != nil {
			t.Errorf("loader options error: %v", err)
			return xtemplate.Config{}, "", err
		}
		return *cfg, tplDir, nil
	})

	done := make(chan error, 1)
	go func() {
		done <- srv.Run()
		_ = s2cW.Close()
	}()
	msgs := make(chan []byte, 64)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		br := bufio.NewReader(s2cR)
		for {
			length := -1
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				line = strings.TrimRight(line, "\r\n")
				if line == "" {
					break
				}
				if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Content-Length") {
					if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
						length = n
					}
				}
			}
			if length < 0 {
				return
			}
			body := make([]byte, length)
			if _, err := io.ReadFull(br, body); err != nil {
				return
			}
			msgs <- body
		}
	}()

	t.Cleanup(func() {
		_ = c2sW.Close()
		if err := <-done; err != nil {
			t.Errorf("server.Run() = %v", err)
		}
		<-readerDone
		_ = s2cR.Close()
	})

	tc := &testClient{
		t:     t,
		w:     c2sW,
		msgs:  msgs,
		diags: make(map[string][]lsp.Diagnostic),
	}

	var initRes lsp.InitializeResult
	tc.call("initialize", lsp.InitializeParams{RootPath: dir}, &initRes)
	if !initRes.Capabilities.HoverProvider || !initRes.Capabilities.DefinitionProvider {
		t.Fatalf("unexpected capabilities: %+v", initRes.Capabilities)
	}
	tc.notify("initialized", struct{}{})
	return tc, tplDir
}

func (c *testClient) send(msg any) {
	c.t.Helper()
	body, err := json.Marshal(msg)
	if err != nil {
		c.t.Fatal(err)
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Content-Length: %d\r\n\r\n", len(body))
	buf.Write(body)
	if _, err := c.w.Write(buf.Bytes()); err != nil {
		c.t.Fatalf("write rpc: %v", err)
	}
}

func (c *testClient) readRaw() []byte {
	c.t.Helper()
	raw, ok := <-c.msgs
	if !ok {
		c.t.Fatal("rpc stream closed unexpectedly")
	}
	return raw
}

func (c *testClient) notify(method string, params any) {
	c.send(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (c *testClient) call(method string, params any, out any) {
	c.t.Helper()
	c.nextID++
	wantID := strconv.Itoa(c.nextID)
	c.send(map[string]any{
		"jsonrpc": "2.0",
		"id":      c.nextID,
		"method":  method,
		"params":  params,
	})
	for {
		raw := c.readRaw()
		var env struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			c.t.Fatalf("unmarshal rpc: %v", err)
		}
		if env.Method == "textDocument/publishDiagnostics" {
			var p lsp.PublishDiagnosticsParams
			if err := json.Unmarshal(env.Params, &p); err != nil {
				c.t.Fatal(err)
			}
			c.diags[p.URI] = p.Diagnostics
			continue
		}
		if string(env.ID) != wantID {
			continue
		}
		if env.Error != nil {
			c.t.Fatalf("rpc %s error (%d): %s", method, env.Error.Code, env.Error.Message)
		}
		if out != nil && len(env.Result) > 0 && string(env.Result) != "null" {
			if err := json.Unmarshal(env.Result, out); err != nil {
				c.t.Fatalf("unmarshal %s result: %v (%s)", method, err, string(env.Result))
			}
		}
		return
	}
}

func fileURI(p string) string {
	slashed := filepath.ToSlash(p)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return "file://" + slashed
}

func TestLSP_DiagnosticsCompletionHoverDefRefsSymbols(t *testing.T) {
	indexHTML := `{{meta "authz" "public"}}
<h1>{{.DB.QueryVal "SELECT 1"}}</h1>
{{template "card" .}}
{{.X.Template "./.part.html" .}}
{{markdown "# hi"}}
{{define "card"}}<p>card</p>{{end}}
{{define "SSE /events"}}{{meta "authz" "public"}}{{.Flush.SendSSE "" "ok"}}{{end}}`

	otherHTML := `{{meta "authz" "public"}}
{{template "card" .}}`

	partHTML := `<span>partial</span>`

	tc, tplDir := startTestServer(t,
		map[string]string{
			"index.html": indexHTML,
			"other.html": otherHTML,
			".part.html": partHTML,
		},
		xtemplate.WithPlugin(func() xtemplate.Plugin { return &dotsql.DotSQLConfig{Name: "DB"} }),
		dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", FS: afero.NewMemMapFs()}),
		dotauthz.WithAuthz(dotauthz.DotAuthzConfig{Name: "Authz"}),
	)

	indexURI := fileURI(filepath.Join(tplDir, "index.html"))
	partURI := fileURI(filepath.Join(tplDir, ".part.html"))

	// 1. Hover on `.DB.QueryVal` returns named-parameter signature + Go doc comment.
	var hov *lsp.Hover
	tc.call("textDocument/hover", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 1, Character: 12}, // inside QueryVal
	}, &hov)
	if hov == nil || !strings.Contains(hov.Contents.Value, "QueryVal(query string, params ...any)") || !strings.Contains(hov.Contents.Value, "one row with one column") {
		t.Fatalf("unexpected hover on .DB.QueryVal: %+v", hov)
	}

	// 2. Hover on `{{meta "authz" "public"}}` returns dotauthz meta docs.
	hov = nil
	tc.call("textDocument/hover", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 0, Character: 10},
	}, &hov)
	if hov == nil || !strings.Contains(hov.Contents.Value, `meta "authz"`) {
		t.Fatalf("unexpected hover on meta authz: %+v", hov)
	}

	// 3. Hover on `markdown` returns FuncMarkdown signature + doc comment.
	hov = nil
	tc.call("textDocument/hover", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 4, Character: 4},
	}, &hov)
	if hov == nil || !strings.Contains(hov.Contents.Value, "markdown(input any") || !strings.Contains(hov.Contents.Value, "Goldmark") {
		t.Fatalf("unexpected hover on markdown: %+v", hov)
	}

	// 4. Go-to-definition on `{{template "card" .}}` jumps to line 5 of index.html.
	var locs []lsp.Location
	tc.call("textDocument/definition", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 2, Character: 14},
	}, &locs)
	if len(locs) != 1 || locs[0].URI != indexURI || locs[0].Range.Start.Line != 5 {
		t.Fatalf("definition for card = %+v, want %s line 5", locs, indexURI)
	}

	// 5. Go-to-definition on `.X.Template "./.part.html"` jumps to .part.html.
	locs = nil
	tc.call("textDocument/definition", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 3, Character: 18},
	}, &locs)
	if len(locs) != 1 || locs[0].URI != partURI {
		t.Fatalf("definition for ./.part.html = %+v, want %s", locs, partURI)
	}

	// 6. DocumentSymbol lists `card` and `SSE /events`.
	var syms []lsp.DocumentSymbol
	tc.call("textDocument/documentSymbol", struct {
		TextDocument lsp.TextDocumentIdentifier `json:"textDocument"`
	}{TextDocument: lsp.TextDocumentIdentifier{URI: indexURI}}, &syms)
	if len(syms) != 2 {
		t.Fatalf("documentSymbol = %+v, want 2 symbols", syms)
	}

	// 7. References on `card` finds both index.html and other.html call sites.
	var refs []lsp.Location
	tc.call("textDocument/references", lsp.ReferenceParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 5, Character: 12},
		Context:      lsp.ReferenceContext{IncludeDeclaration: false},
	}, &refs)
	if len(refs) != 2 {
		t.Fatalf("references for card = %+v, want 2 call sites", refs)
	}

	// 8. Live dirty edit with unclosed `{{.DB.` triggers diagnostics AND completes `.DB.` via whitespace masking!
	dirty := `{{meta "authz" "public"}}
{{.DB.
{{with .Req}}{{.Read{{end}}
{{template "
{{meta "
{{.FS.
{{define "SSE /events"}}{{.{{end}}`

	tc.notify("textDocument/didOpen", lsp.DidOpenTextDocumentParams{
		TextDocument: lsp.TextDocumentItem{URI: indexURI, LanguageID: "gotmpl", Version: 1, Text: dirty},
	})

	// Completion on unclosed `{{.DB.` (line 1, col 6)
	var comp lsp.CompletionList
	tc.call("textDocument/completion", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 1, Character: 6},
	}, &comp)
	foundQueryRows := false
	for _, it := range comp.Items {
		if it.Label == "QueryRows" && strings.Contains(it.Detail, "query string") && it.Documentation != nil {
			foundQueryRows = true
		}
	}
	if !foundQueryRows {
		t.Fatalf("expected QueryRows completion with signature+doc on unclosed {{.DB., got %+v", comp.Items)
	}

	// Ensure parse diagnostic was published for dirty index.html.
	if len(tc.diags[indexURI]) == 0 {
		t.Fatalf("expected diagnostics published for broken index.html, got none")
	}

	// Completion on `.FS.` (read-only DotFs): must include ReadDir and NOT ReceiveFiles.
	comp = lsp.CompletionList{}
	tc.call("textDocument/completion", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 5, Character: 6},
	}, &comp)
	var hasReadDir, hasReceiveFiles bool
	for _, it := range comp.Items {
		if it.Label == "ReadDir" {
			hasReadDir = true
		}
		if it.Label == "ReceiveFiles" {
			hasReceiveFiles = true
		}
	}
	if !hasReadDir || hasReceiveFiles {
		t.Fatalf("read-only FS completions: hasReadDir=%v hasReceiveFiles=%v", hasReadDir, hasReceiveFiles)
	}

	// Completion inside `{{template "` returns `card` and `/.part.html`.
	comp = lsp.CompletionList{}
	tc.call("textDocument/completion", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 3, Character: 12},
	}, &comp)
	foundPart := false
	for _, it := range comp.Items {
		if it.Label == "/.part.html" {
			foundPart = true
		}
	}
	if !foundPart {
		t.Fatalf("expected /.part.html in template completion, got %+v", comp.Items)
	}

	// Completion inside `{{meta "` returns `authz` with documentation.
	comp = lsp.CompletionList{}
	tc.call("textDocument/completion", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 4, Character: 8},
	}, &comp)
	if len(comp.Items) == 0 || comp.Items[0].Label != "authz" || comp.Items[0].Documentation == nil {
		t.Fatalf("expected authz meta completion with doc, got %+v", comp.Items)
	}

	// Completion inside `{{define "SSE /events"}}{{.`: must offer Flush, NOT Resp.
	comp = lsp.CompletionList{}
	tc.call("textDocument/completion", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 6, Character: 27},
	}, &comp)
	var hasFlush, hasResp bool
	for _, it := range comp.Items {
		if it.Label == "Flush" {
			hasFlush = true
		}
		if it.Label == "Resp" {
			hasResp = true
		}
	}
	if !hasFlush || hasResp {
		t.Fatalf("SSE route completions: hasFlush=%v hasResp=%v", hasFlush, hasResp)
	}

	// 9. Fix the buffer via didChange and verify diagnostics clear to empty slice!
	tc.notify("textDocument/didChange", lsp.DidChangeTextDocumentParams{
		TextDocument:   lsp.VersionedTextDocumentIdentifier{URI: indexURI, Version: 2},
		ContentChanges: []lsp.TextDocumentContentChangeEvent{{Text: indexHTML}},
	})
	// Sync by issuing a harmless request so we drain the publishDiagnostics notification.
	tc.call("textDocument/documentSymbol", struct {
		TextDocument lsp.TextDocumentIdentifier `json:"textDocument"`
	}{TextDocument: lsp.TextDocumentIdentifier{URI: indexURI}}, &syms)
	if len(tc.diags[indexURI]) != 0 {
		t.Fatalf("expected diagnostics to clear after fix, got %+v", tc.diags[indexURI])
	}

	// 10. Clean shutdown + exit.
	tc.call("shutdown", nil, nil)
	tc.notify("exit", nil)
}

func TestLSP_WhitespaceMaskingWithScopeAndWritableFS(t *testing.T) {
	// Test recovery on a file that has NEVER parsed cleanly, with `{{with .Req}}`
	// and writable DotFS (`ReceiveFiles` MUST appear!).
	tc, tplDir := startTestServer(t,
		map[string]string{
			"index.html": "{{with .Req}}\n  {{.Read\n{{end}}\n",
		},
		dotfs.WithFS(dotfs.DotFSConfig{Name: "FS", FS: afero.NewMemMapFs(), Writable: true}),
	)
	indexURI := fileURI(filepath.Join(tplDir, "index.html"))

	// Inside `{{with .Req}}`, mid-typing `{{.Read` -> should recover DotReq scope and complete `ReadBody`!
	var comp lsp.CompletionList
	tc.call("textDocument/completion", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 1, Character: 9},
	}, &comp)
	foundReadBody := false
	for _, it := range comp.Items {
		if it.Label == "ReadBody" {
			foundReadBody = true
		}
	}
	if !foundReadBody {
		t.Fatalf("expected ReadBody inside {{with .Req}} via whitespace-masking recovery, got %+v", comp.Items)
	}

	// Writable FS must expose ReceiveFiles (even while typing unclosed `{{.FS.`).
	tc.notify("textDocument/didOpen", lsp.DidOpenTextDocumentParams{
		TextDocument: lsp.TextDocumentItem{
			URI:        indexURI,
			LanguageID: "gotmpl",
			Version:    1,
			Text:       "{{.FS.",
		},
	})
	comp = lsp.CompletionList{}
	tc.call("textDocument/completion", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 0, Character: 6},
	}, &comp)
	foundReceive := false
	for _, it := range comp.Items {
		if it.Label == "ReceiveFiles" && it.Documentation != nil {
			foundReceive = true
		}
	}
	if !foundReceive {
		t.Fatalf("expected ReceiveFiles with doc for writable DotFS, got %+v", comp.Items)
	}
}

func TestLSP_LocalVarRelativeTemplateAndFuncCompletions(t *testing.T) {
	tc, tplDir := startTestServer(t,
		map[string]string{
			"sub/page.html":  "{{$db := .DB}}\n{{$db.QueryVal \"SELECT 1\"}}\n{{.X.Template \"./.chip.html\" .}}\n{{toUpper \"hi\"}}\n",
			"sub/.chip.html": "<b>chip</b>",
		},
		xtemplate.WithPlugin(func() xtemplate.Plugin { return &dotsql.DotSQLConfig{Name: "DB"} }),
	)
	pageURI := fileURI(filepath.Join(tplDir, "sub", "page.html"))

	// Hover on `$db` local variable shows `*dotsql.DotSQL`.
	var hov *lsp.Hover
	tc.call("textDocument/hover", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: pageURI},
		Position:     lsp.Position{Line: 1, Character: 3},
	}, &hov)
	if hov == nil || !strings.Contains(hov.Contents.Value, "DotSQL") {
		t.Fatalf("hover on $db = %+v, want DotSQL", hov)
	}

	// Hover on Sprout func `toUpper` shows its reflect signature.
	hov = nil
	tc.call("textDocument/hover", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: pageURI},
		Position:     lsp.Position{Line: 3, Character: 4},
	}, &hov)
	if hov == nil || !strings.Contains(hov.Contents.Value, "toUpper(") {
		t.Fatalf("hover on toUpper = %+v, want toUpper(...)", hov)
	}

	// Relative template completion inside `.X.Template "./`
	tc.notify("textDocument/didOpen", lsp.DidOpenTextDocumentParams{
		TextDocument: lsp.TextDocumentItem{
			URI:        pageURI,
			LanguageID: "gotmpl",
			Version:    1,
			Text:       "{{$db := .DB}}\n{{$db.\n{{.X.Template \"./\n{{ mar\n",
		},
	})

	var comp lsp.CompletionList
	// 1. Local var `$db.` completes QueryRows.
	tc.call("textDocument/completion", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: pageURI},
		Position:     lsp.Position{Line: 1, Character: 6},
	}, &comp)
	found := false
	for _, it := range comp.Items {
		if it.Label == "QueryRows" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected QueryRows on $db., got %+v", comp.Items)
	}

	// 2. Relative `./` template completion suggests `./.chip.html`.
	comp = lsp.CompletionList{}
	tc.call("textDocument/completion", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: pageURI},
		Position:     lsp.Position{Line: 2, Character: 17},
	}, &comp)
	foundChip := false
	for _, it := range comp.Items {
		if it.Label == "./.chip.html" {
			foundChip = true
		}
	}
	if !foundChip {
		t.Fatalf("expected ./.chip.html in relative template completion, got %+v", comp.Items)
	}

	// 3. Command completion `{{ mar` suggests `markdown` with docs.
	comp = lsp.CompletionList{}
	tc.call("textDocument/completion", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: pageURI},
		Position:     lsp.Position{Line: 3, Character: 6},
	}, &comp)
	foundMD := false
	for _, it := range comp.Items {
		if it.Label == "markdown" && it.Documentation != nil {
			foundMD = true
		}
	}
	if !foundMD {
		t.Fatalf("expected markdown with doc in command completion, got %+v", comp.Items)
	}

	// 4. Closing dirty buffer restores clean on-disk file and clears diagnostics.
	tc.notify("textDocument/didClose", lsp.DidCloseTextDocumentParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: pageURI},
	})
	var syms []lsp.DocumentSymbol
	tc.call("textDocument/documentSymbol", struct {
		TextDocument lsp.TextDocumentIdentifier `json:"textDocument"`
	}{TextDocument: lsp.TextDocumentIdentifier{URI: pageURI}}, &syms)
	if len(tc.diags[pageURI]) != 0 {
		t.Fatalf("expected diagnostics to clear after didClose, got %+v", tc.diags[pageURI])
	}
}

func TestLSP_PostShutdownRejectsRequests(t *testing.T) {
	tc, tplDir := startTestServer(t, map[string]string{"index.html": "<p>hi</p>"})
	uri := fileURI(filepath.Join(tplDir, "index.html"))

	// Send shutdown request.
	var shutRes any
	tc.call("shutdown", nil, &shutRes)

	// Any subsequent request before exit must fail with InvalidRequest (-32600).
	id := tc.nextID
	tc.nextID++
	tc.send(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "textDocument/documentSymbol",
		"params":  map[string]any{"textDocument": map[string]string{"uri": uri}},
	})
	var resp struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(tc.readRaw(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.Error == nil || resp.Error.Code != -32600 {
		t.Fatalf("post-shutdown error = %+v, want code -32600", resp.Error)
	}
}

type recNode struct {
	Next *recNode
	Leaf string
}

type recPlugin struct{}

func (recPlugin) FieldName() string                                     { return "Rec" }
func (recPlugin) Prototype() any                                        { return &recNode{} }
func (recPlugin) Value(http.ResponseWriter, *http.Request) (any, error) { return &recNode{}, nil }

func TestLSP_RecursiveStructPartialsParseErrorAndStringDelims(t *testing.T) {
	tc, tplDir := startTestServer(t,
		map[string]string{
			"index.html": `{{define "SSE /s"}}{{end}}
{{printf "a}}b" .DB.QueryVal "SELECT 1"}}`,
			".part.html": `{{.DB.QueryVal "SELECT 1"}}`,
		},
		xtemplate.WithPlugin(func() xtemplate.Plugin { return &dotsql.DotSQLConfig{Name: "DB"} }),
		xtemplate.WithPlugin(func() xtemplate.Plugin { return recPlugin{} }),
	)
	indexURI := fileURI(filepath.Join(tplDir, "index.html"))
	partURI := fileURI(filepath.Join(tplDir, ".part.html"))

	// 1. Malformed JSON-RPC payload must reply -32700 ParseError with id:null.
	badBody := []byte("{not-json")
	var frame bytes.Buffer
	fmt.Fprintf(&frame, "Content-Length: %d\r\n\r\n", len(badBody))
	frame.Write(badBody)
	if _, err := tc.w.Write(frame.Bytes()); err != nil {
		t.Fatal(err)
	}
	for {
		raw := tc.readRaw()
		var env struct {
			Method string `json:"method"`
			Error  *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &env)
		if env.Method != "" {
			continue
		}
		if env.Error == nil || env.Error.Code != -32700 {
			t.Fatalf("expected -32700 parse error, got %s", string(raw))
		}
		break
	}

	// 2. Completion on recursive struct `.Rec.` inside an action with quoted `}}` and closed SSE define above.
	tc.notify("textDocument/didOpen", lsp.DidOpenTextDocumentParams{
		TextDocument: lsp.TextDocumentItem{
			URI:        indexURI,
			LanguageID: "gotmpl",
			Version:    1,
			Text:       "{{define \"SSE /s\"}}{{end}}\n{{printf \"a}}b\" .Rec.\n{{.",
		},
	})

	var comp lsp.CompletionList
	tc.call("textDocument/completion", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 1, Character: 21},
	}, &comp)
	foundLeaf := false
	for _, it := range comp.Items {
		if it.Label == "Leaf" {
			foundLeaf = true
		}
	}
	if !foundLeaf {
		t.Fatalf("expected Leaf completion on recursive struct inside action with quoted }}, got %+v", comp.Items)
	}

	// 3. After closed `{{define "SSE /s"}}{{end}}`, `{{.` on line 2 must suggest `Resp` (buffer dot), NOT `Flush`.
	comp = lsp.CompletionList{}
	tc.call("textDocument/completion", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: indexURI},
		Position:     lsp.Position{Line: 2, Character: 3},
	}, &comp)
	var hasResp, hasFlush bool
	for _, it := range comp.Items {
		if it.Label == "Resp" {
			hasResp = true
		}
		if it.Label == "Flush" {
			hasFlush = true
		}
	}
	if !hasResp || hasFlush {
		t.Fatalf("after closed SSE define: hasResp=%v hasFlush=%v", hasResp, hasFlush)
	}

	// 4. Hover inside reusable hidden partial `.part.html` resolves `.DB.QueryVal`.
	var hov *lsp.Hover
	tc.call("textDocument/hover", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: partURI},
		Position:     lsp.Position{Line: 0, Character: 8},
	}, &hov)
	if hov == nil || !strings.Contains(hov.Contents.Value, "QueryVal") {
		t.Fatalf("expected QueryVal hover inside .part.html, got %+v", hov)
	}

	tc.call("shutdown", nil, nil)
	tc.notify("exit", nil)
}

func TestLSP_DeprecatedSproutAliasesPublishWarnings(t *testing.T) {
	tc, tplDir := startTestServer(t, map[string]string{
		"index.html": "{{dict \"a\" 1 | toJson}}\n{{.Req.Bogus}}\n",
	})
	uri := fileURI(filepath.Join(tplDir, "index.html"))

	// Trigger a request so initial publishDiagnostics has been processed.
	var syms []lsp.DocumentSymbol
	tc.call("textDocument/documentSymbol", struct {
		TextDocument lsp.TextDocumentIdentifier `json:"textDocument"`
	}{TextDocument: lsp.TextDocumentIdentifier{URI: uri}}, &syms)

	var sawWarn, sawErr bool
	for _, d := range tc.diags[uri] {
		if d.Severity == lsp.SeverityWarning && strings.Contains(d.Message, `"toJson"`) {
			sawWarn = true
		}
		if d.Severity == lsp.SeverityError && strings.Contains(d.Message, "Bogus") {
			sawErr = true
		}
	}
	if !sawWarn || !sawErr {
		t.Fatalf("expected SeverityWarning for toJson (%v) and SeverityError for Bogus (%v); got %+v",
			sawWarn, sawErr, tc.diags[uri])
	}

	tc.call("shutdown", nil, nil)
	tc.notify("exit", nil)
}
