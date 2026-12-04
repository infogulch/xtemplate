package lsp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/internal/analyze"
	"github.com/spf13/afero"
)

// ConfigLoader resolves an xtemplate.Config and the absolute OS path of its
// template root directory given the editor's workspace root directory.
type ConfigLoader func(workspaceRoot string) (cfg xtemplate.Config, templateDir string, err error)

// Server implements a minimal Language Server Protocol server for xtemplate
// templates over JSON-RPC 2.0 (stdin/stdout or any io.Reader/io.Writer pair).
type Server struct {
	conn    *rpcConn
	loader  ConfigLoader
	version string
	logger  *slog.Logger

	workspaceRoot string
	templateDir   string
	baseCfg       xtemplate.Config
	cfgLoaded     bool

	openDocs      map[string]string                  // URI -> dirty buffer content
	lastAnalysis  *analyze.Analysis                // most recent workspace analysis
	lastGoodFiles map[string]*analyze.FileAnalysis // relPath -> last clean FileAnalysis
	publishedURIs map[string]bool                    // URIs with active diagnostics
	shutdown      bool
}

// NewServer constructs an LSP Server wired to r/w using loader to build the
// workspace's xtemplate.Config.
func NewServer(r io.Reader, w io.Writer, version string, logger *slog.Logger, loader ConfigLoader) *Server {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Server{
		conn:          newRPCConn(r, w),
		loader:        loader,
		version:       version,
		logger:        logger,
		openDocs:      make(map[string]string),
		lastGoodFiles: make(map[string]*analyze.FileAnalysis),
		publishedURIs: make(map[string]bool),
	}
}

// Run serves JSON-RPC messages until EOF or the LSP `exit` notification.
func (s *Server) Run() error {
	for {
		raw, err := s.conn.readMessage()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		var req rpcRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			_ = s.conn.replyError(json.RawMessage("null"), errCodeParseError, err.Error())
			continue
		}
		if req.Method == "exit" {
			return nil
		}
		if s.shutdown {
			if hasRequestID(req.ID) {
				_ = s.conn.replyError(req.ID, errCodeInvalidRequest, "server is shutting down")
			}
			continue
		}
		if err := s.dispatchSafe(&req); err != nil {
			s.logger.Debug("lsp handler error", slog.String("method", req.Method), slog.Any("error", err))
		}
	}
}

func (s *Server) dispatchSafe(req *rpcRequest) (err error) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("lsp panic recovered",
				slog.String("method", req.Method),
				slog.Any("panic", r),
				slog.String("stack", string(debug.Stack())),
			)
			if hasRequestID(req.ID) {
				_ = s.conn.replyError(req.ID, errCodeInternalError, fmt.Sprintf("internal error: %v", r))
			}
		}
	}()
	return s.dispatch(req)
}

func hasRequestID(id json.RawMessage) bool {
	return len(id) > 0 && string(id) != "null"
}

func (s *Server) dispatch(req *rpcRequest) error {
	switch req.Method {
	case "initialize":
		var params InitializeParams
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		return s.handleInitialize(req.ID, params)
	case "initialized":
		s.analyzeAndPublish()
		return nil
	case "shutdown":
		s.shutdown = true
		return s.conn.reply(req.ID, nil)
	case "textDocument/didOpen":
		var params DidOpenTextDocumentParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return err
		}
		s.openDocs[params.TextDocument.URI] = params.TextDocument.Text
		s.analyzeAndPublish()
		return nil
	case "textDocument/didChange":
		var params DidChangeTextDocumentParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return err
		}
		if n := len(params.ContentChanges); n > 0 {
			s.openDocs[params.TextDocument.URI] = params.ContentChanges[n-1].Text
			s.analyzeAndPublish()
		}
		return nil
	case "textDocument/didClose":
		var params DidCloseTextDocumentParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return err
		}
		delete(s.openDocs, params.TextDocument.URI)
		s.analyzeAndPublish()
		return nil
	case "textDocument/didSave":
		var params DidSaveTextDocumentParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return err
		}
		if params.Text != nil {
			s.openDocs[params.TextDocument.URI] = *params.Text
		}
		// Reload config when a JSON config file in the workspace is saved.
		if strings.HasSuffix(uriToPath(params.TextDocument.URI), ".json") {
			s.reloadConfig()
		}
		s.analyzeAndPublish()
		return nil
	case "textDocument/completion":
		var params TextDocumentPositionParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return s.conn.replyError(req.ID, errCodeInvalidParams, err.Error())
		}
		return s.conn.reply(req.ID, s.handleCompletion(params))
	case "textDocument/hover":
		var params TextDocumentPositionParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return s.conn.replyError(req.ID, errCodeInvalidParams, err.Error())
		}
		return s.conn.reply(req.ID, s.handleHover(params))
	case "textDocument/definition":
		var params TextDocumentPositionParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return s.conn.replyError(req.ID, errCodeInvalidParams, err.Error())
		}
		return s.conn.reply(req.ID, s.handleDefinition(params))
	case "textDocument/references":
		var params ReferenceParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return s.conn.replyError(req.ID, errCodeInvalidParams, err.Error())
		}
		return s.conn.reply(req.ID, s.handleReferences(params))
	case "textDocument/documentSymbol":
		var params struct {
			TextDocument TextDocumentIdentifier `json:"textDocument"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return s.conn.replyError(req.ID, errCodeInvalidParams, err.Error())
		}
		return s.conn.reply(req.ID, s.handleDocumentSymbol(params.TextDocument.URI))
	default:
		if hasRequestID(req.ID) {
			return s.conn.replyError(req.ID, errCodeMethodNotFound, "method not found: "+req.Method)
		}
		return nil
	}
}

func (s *Server) handleInitialize(id json.RawMessage, params InitializeParams) error {
	switch {
	case len(params.WorkspaceFolders) > 0:
		s.workspaceRoot = uriToPath(params.WorkspaceFolders[0].URI)
	case params.RootURI != "":
		s.workspaceRoot = uriToPath(params.RootURI)
	case params.RootPath != "":
		s.workspaceRoot = params.RootPath
	}
	s.reloadConfig()

	return s.conn.reply(id, InitializeResult{
		Capabilities: ServerCapabilities{
			TextDocumentSync: 1, // Full document sync
			CompletionProvider: &CompletionOptions{
				TriggerCharacters: []string{".", `"`, "/"},
			},
			HoverProvider:          true,
			DefinitionProvider:     true,
			ReferencesProvider:     true,
			DocumentSymbolProvider: true,
		},
		ServerInfo: &ServerInfo{
			Name:    "xtemplate",
			Version: s.version,
		},
	})
}

func (s *Server) reloadConfig() {
	if s.loader == nil {
		return
	}
	cfg, tplDir, err := s.loader(s.workspaceRoot)
	if err != nil {
		s.logger.Warn("failed to load xtemplate config", slog.Any("error", err))
		s.cfgLoaded = false
		return
	}
	if tplDir != "" {
		if abs, absErr := filepath.Abs(tplDir); absErr == nil {
			tplDir = abs
		}
	}
	s.baseCfg = cfg
	s.templateDir = tplDir
	s.cfgLoaded = true
}

func (s *Server) analyzeAndPublish() {
	if !s.cfgLoaded {
		return
	}
	cfg := s.baseCfg
	baseFS := cfg.TemplateFS
	if baseFS == nil && s.templateDir != "" {
		baseFS = afero.NewBasePathFs(afero.NewOsFs(), s.templateDir)
	}
	if baseFS == nil {
		return
	}

	overlay := make(map[string][]byte)
	for uri, text := range s.openDocs {
		if rel, ok := s.uriToTemplateRelPath(uri); ok {
			overlay[strings.TrimPrefix(rel, "/")] = []byte(text)
		}
	}
	cfg.TemplateFS = newOverlayFS(baseFS, overlay)
	cfg.Controller = nil
	cfg.ControllerRaw = nil
	cfg.Logger = slog.New(slog.DiscardHandler)

	analysis, err := analyze.Config(cfg)
	if err != nil {
		s.logger.Warn("analyze failed", slog.Any("error", err))
		return
	}
	s.lastAnalysis = analysis
	for p, fa := range analysis.Files {
		if fa.ParseErr == nil {
			s.lastGoodFiles[p] = fa
		}
	}
	for p := range s.lastGoodFiles {
		if _, ok := analysis.Files[p]; !ok {
			delete(s.lastGoodFiles, p)
		}
	}

	// Group diagnostics by file URI.
	byURI := make(map[string][]Diagnostic)
	for _, d := range analysis.Diagnostics {
		if d.File == "" {
			s.logger.Warn("workspace diagnostic", slog.String("message", d.Message))
			msgType := MessageTypeError
			if d.Severity == analyze.SeverityWarning {
				msgType = MessageTypeWarning
			}
			_ = s.conn.notify("window/logMessage", LogMessageParams{
				Type:    msgType,
				Message: d.Message,
			})
			continue
		}
		uri := s.templateRelPathToURI(d.File)
		if uri == "" {
			continue
		}
		var rng Range
		if fa := analysis.Files[d.File]; fa != nil {
			rng = newLineIndex(fa.Content).spanToRange(d.StartOffset, d.EndOffset)
		}
		sev := SeverityError
		if d.Severity == analyze.SeverityWarning {
			sev = SeverityWarning
		}
		byURI[uri] = append(byURI[uri], Diagnostic{
			Range:    rng,
			Severity: sev,
			Source:   "xtemplate",
			Message:  d.Message,
		})
	}

	// Publish new diagnostics and clear any previously published URIs now clean.
	nextPublished := make(map[string]bool, len(byURI))
	for uri, diags := range byURI {
		nextPublished[uri] = true
		_ = s.conn.notify("textDocument/publishDiagnostics", PublishDiagnosticsParams{
			URI:         uri,
			Diagnostics: diags,
		})
	}
	for uri := range s.publishedURIs {
		if !nextPublished[uri] {
			_ = s.conn.notify("textDocument/publishDiagnostics", PublishDiagnosticsParams{
				URI:         uri,
				Diagnostics: []Diagnostic{},
			})
		}
	}
	s.publishedURIs = nextPublished
}

func (s *Server) analyzeSingleOverride(relPath, content string) *analyze.Analysis {
	if !s.cfgLoaded {
		return nil
	}
	cfg := s.baseCfg
	baseFS := cfg.TemplateFS
	if baseFS == nil && s.templateDir != "" {
		baseFS = afero.NewBasePathFs(afero.NewOsFs(), s.templateDir)
	}
	if baseFS == nil {
		return nil
	}
	overlay := make(map[string][]byte, len(s.openDocs)+1)
	for uri, text := range s.openDocs {
		if rel, ok := s.uriToTemplateRelPath(uri); ok {
			overlay[strings.TrimPrefix(rel, "/")] = []byte(text)
		}
	}
	overlay[strings.TrimPrefix(relPath, "/")] = []byte(content)
	cfg.TemplateFS = newOverlayFS(baseFS, overlay)
	cfg.Controller = nil
	cfg.ControllerRaw = nil
	cfg.Logger = slog.New(slog.DiscardHandler)
	a, err := analyze.Config(cfg)
	if err != nil {
		return nil
	}
	return a
}

func (s *Server) uriToTemplateRelPath(uri string) (string, bool) {
	if s.templateDir == "" || !strings.HasPrefix(uri, "file://") {
		return "", false
	}
	filePath := uriToPath(uri)
	if abs, err := filepath.Abs(filePath); err == nil {
		filePath = abs
	}
	if rel, ok := relWithinDir(s.templateDir, filePath); ok {
		return rel, true
	}
	// Fallback: resolve symlinks on templateDir and filePath (or parent dir for unsaved files).
	realTplDir, err1 := filepath.EvalSymlinks(s.templateDir)
	if err1 != nil {
		return "", false
	}
	realFile, err2 := evalPathOrParentSymlinks(filePath)
	if err2 != nil {
		return "", false
	}
	return relWithinDir(realTplDir, realFile)
}

func relWithinDir(baseDir, target string) (string, bool) {
	rel, err := filepath.Rel(baseDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return path.Clean("/" + filepath.ToSlash(rel)), true
}

func evalPathOrParentSymlinks(p string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved, nil
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(p)), nil
}

func (s *Server) templateRelPathToURI(relPath string) string {
	if s.templateDir == "" {
		return ""
	}
	trimmed := strings.TrimPrefix(path.Clean("/"+relPath), "/")
	return pathToURI(filepath.Join(s.templateDir, filepath.FromSlash(trimmed)))
}

func (s *Server) bufferContent(uri, relPath string) string {
	if text, ok := s.openDocs[uri]; ok {
		return text
	}
	if s.lastAnalysis != nil {
		if fa := s.lastAnalysis.Files[relPath]; fa != nil {
			return fa.Content
		}
	}
	return ""
}

func (s *Server) handleCompletion(params TextDocumentPositionParams) CompletionList {
	if s.lastAnalysis == nil {
		return CompletionList{Items: []CompletionItem{}}
	}
	relPath, ok := s.uriToTemplateRelPath(params.TextDocument.URI)
	if !ok {
		return CompletionList{Items: []CompletionItem{}}
	}
	content := s.bufferContent(params.TextDocument.URI, relPath)
	offset := newLineIndex(content).posToOffset(params.Position)
	return s.computeCompletions(s.lastAnalysis, relPath, content, offset)
}

func (s *Server) handleHover(params TextDocumentPositionParams) *Hover {
	if s.lastAnalysis == nil {
		return nil
	}
	relPath, ok := s.uriToTemplateRelPath(params.TextDocument.URI)
	if !ok {
		return nil
	}
	content := s.bufferContent(params.TextDocument.URI, relPath)
	offset := newLineIndex(content).posToOffset(params.Position)
	return s.computeHover(s.lastAnalysis, relPath, content, offset)
}

func (s *Server) fileForNav(relPath string) *analyze.FileAnalysis {
	if s.lastAnalysis != nil {
		if fa := s.lastAnalysis.Files[relPath]; fa != nil && fa.ParseErr == nil {
			return fa
		}
	}
	if prev := s.lastGoodFiles[relPath]; prev != nil {
		return prev
	}
	if s.lastAnalysis != nil {
		return s.lastAnalysis.Files[relPath]
	}
	return nil
}

func defineHeaderEnd(content string, d analyze.TemplateDef) int {
	if d.Name == d.File {
		return d.StartOffset
	}
	quoted := `"` + d.Name + `"`
	if idx := strings.Index(content[min(d.StartOffset, len(content)):], quoted); idx >= 0 {
		return min(d.StartOffset+idx+len(quoted), len(content))
	}
	return min(d.StartOffset+len("define ")+len(d.Name)+2, len(content))
}

func (s *Server) handleDefinition(params TextDocumentPositionParams) []Location {
	if s.lastAnalysis == nil {
		return nil
	}
	relPath, ok := s.uriToTemplateRelPath(params.TextDocument.URI)
	if !ok {
		return nil
	}
	fa := s.fileForNav(relPath)
	if fa == nil {
		return nil
	}
	offset := newLineIndex(fa.Content).posToOffset(params.Position)
	for _, ref := range fa.Refs {
		if offset < ref.StartOffset || offset > ref.EndOffset {
			continue
		}
		defs := s.lastAnalysis.Defs[ref.Target]
		locs := make([]Location, 0, len(defs))
		for _, d := range defs {
			targetFA := s.fileForNav(d.File)
			if targetFA == nil {
				continue
			}
			li := newLineIndex(targetFA.Content)
			endOff := defineHeaderEnd(targetFA.Content, d)
			locs = append(locs, Location{
				URI:   s.templateRelPathToURI(d.File),
				Range: li.spanToRange(d.StartOffset, endOff),
			})
		}
		return locs
	}
	return nil
}

func (s *Server) handleReferences(params ReferenceParams) []Location {
	if s.lastAnalysis == nil {
		return nil
	}
	relPath, ok := s.uriToTemplateRelPath(params.TextDocument.URI)
	if !ok {
		return nil
	}
	fa := s.fileForNav(relPath)
	if fa == nil {
		return nil
	}
	offset := newLineIndex(fa.Content).posToOffset(params.Position)

	// Identify the template name under cursor (either a Ref or a Def header).
	var target string
	for _, ref := range fa.Refs {
		if offset >= ref.StartOffset && offset <= ref.EndOffset {
			target = ref.Target
			break
		}
	}
	if target == "" {
		for _, def := range fa.Defs {
			if def.Name == def.File {
				continue
			}
			headerEnd := defineHeaderEnd(fa.Content, def)
			if offset >= def.StartOffset && offset <= headerEnd {
				target = def.Name
				break
			}
		}
	}
	if target == "" {
		return nil
	}

	var locs []Location
	if params.Context.IncludeDeclaration {
		for _, d := range s.lastAnalysis.Defs[target] {
			if targetFA := s.fileForNav(d.File); targetFA != nil {
				li := newLineIndex(targetFA.Content)
				locs = append(locs, Location{
					URI:   s.templateRelPathToURI(d.File),
					Range: li.spanToRange(d.StartOffset, defineHeaderEnd(targetFA.Content, d)),
				})
			}
		}
	}
	for _, ref := range s.lastAnalysis.Refs {
		if ref.Target != target {
			continue
		}
		if refFA := s.fileForNav(ref.File); refFA != nil {
			li := newLineIndex(refFA.Content)
			locs = append(locs, Location{
				URI:   s.templateRelPathToURI(ref.File),
				Range: li.spanToRange(ref.StartOffset, ref.EndOffset),
			})
		}
	}
	return locs
}

func (s *Server) handleDocumentSymbol(uri string) []DocumentSymbol {
	if s.lastAnalysis == nil {
		return []DocumentSymbol{}
	}
	relPath, ok := s.uriToTemplateRelPath(uri)
	if !ok {
		return []DocumentSymbol{}
	}
	fa := s.fileForNav(relPath)
	if fa == nil {
		return []DocumentSymbol{}
	}
	li := newLineIndex(fa.Content)
	symbols := make([]DocumentSymbol, 0, len(fa.Defs))
	for _, d := range fa.Defs {
		if d.Name == d.File {
			continue // skip implicit file-root entry in outline
		}
		kind := SymbolKindMethod
		if d.IsRoute || strings.HasPrefix(d.Name, "INIT ") {
			kind = SymbolKindFunction
		}
		selEnd := min(defineHeaderEnd(fa.Content, d), d.EndOffset)
		if selEnd < d.StartOffset {
			selEnd = d.StartOffset
		}
		symbols = append(symbols, DocumentSymbol{
			Name:           d.Name,
			Detail:         d.RoutePattern,
			Kind:           kind,
			Range:          li.spanToRange(d.StartOffset, d.EndOffset),
			SelectionRange: li.spanToRange(d.StartOffset, selEnd),
		})
	}
	return symbols
}
