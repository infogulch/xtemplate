package lsp

import (
	"fmt"
	"maps"
	"path"
	"reflect"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/infogulch/xtemplate/internal/analyze"
)

var templateKeywords = []struct {
	label  string
	detail string
}{
	{"if", "conditional block"},
	{"else", "else branch"},
	{"end", "close block"},
	{"range", "iterate slice, map, channel, or seq"},
	{"with", "rebind dot when non-empty"},
	{"define", "define named template or HTTP route"},
	{"template", "invoke named template"},
	{"block", "define and invoke default template"},
	{"break", "exit innermost range"},
	{"continue", "next iteration of innermost range"},
}

var (
	errorType  = reflect.TypeFor[error]()
	stringType = reflect.TypeFor[string]()
)

// actionAtCursor locates the enclosing template action (between LDelim and
// RDelim) containing offset, ignoring delimiter substrings inside Go string or
// raw-string literals and skipping template comments.
func actionAtCursor(content, ldelim, rdelim string, offset int) (before string, innerStart int, fullAction string, actionStart int, ok bool) {
	if offset < 0 || offset > len(content) || ldelim == "" || rdelim == "" {
		return "", 0, "", 0, false
	}
	i := 0
	for i < len(content) {
		rel := strings.Index(content[i:], ldelim)
		if rel < 0 {
			return "", 0, "", 0, false
		}
		actStart := i + rel
		if actStart > offset {
			return "", 0, "", 0, false
		}
		afterOpen := actStart + len(ldelim)
		// Check for template comment {{/* ... */}} or {{- /* ... */}}.
		commentBody := afterOpen
		if commentBody+1 < len(content) && content[commentBody] == '-' && content[commentBody+1] == ' ' {
			commentBody += 2
		}
		if strings.HasPrefix(content[commentBody:], "/*") {
			endComment := strings.Index(content[commentBody+2:], "*/")
			if endComment < 0 {
				return "", 0, "", 0, false
			}
			afterStar := commentBody + 2 + endComment + 2
			if afterStar < len(content) && content[afterStar] == ' ' && afterStar+1 < len(content) && content[afterStar+1] == '-' {
				afterStar += 2
			}
			if strings.HasPrefix(content[afterStar:], rdelim) {
				closeEnd := afterStar + len(rdelim)
				if offset <= closeEnd {
					return "", 0, "", 0, false
				}
				i = closeEnd
				continue
			}
			return "", 0, "", 0, false
		}

		// Scan inside action, respecting "..." and `...` literals.
		j := afterOpen
		inQuote := byte(0)
		closedAt := -1
		abandonedAt := -1
		for j < len(content) {
			ch := content[j]
			if inQuote != 0 {
				if inQuote == '"' && ch == '\\' {
					j += 2
					continue
				}
				if ch == inQuote || (inQuote == '"' && (ch == '\n' || ch == '\r')) {
					inQuote = 0
				}
				j++
				continue
			}
			if strings.HasPrefix(content[j:], rdelim) {
				closedAt = j
				break
			}
			if ldelim != rdelim && strings.HasPrefix(content[j:], ldelim) {
				abandonedAt = j
				break
			}
			if ch == '"' || ch == '`' {
				inQuote = ch
			}
			j++
		}

		if abandonedAt >= 0 {
			if offset <= abandonedAt {
				return sliceAction(content, actStart, ldelim, abandonedAt, false, offset)
			}
			i = abandonedAt
			continue
		}
		if closedAt >= 0 {
			if offset <= closedAt {
				return sliceAction(content, actStart, ldelim, closedAt, true, offset)
			}
			i = closedAt + len(rdelim)
			continue
		}
		// Unclosed action extending to EOF.
		return sliceAction(content, actStart, ldelim, len(content), false, offset)
	}
	return "", 0, "", 0, false
}

func sliceAction(content string, actStart int, ldelim string, end int, hasClose bool, offset int) (string, int, string, int, bool) {
	start := actStart + len(ldelim)
	if start < len(content) && content[start] == '-' {
		start++
	}
	if offset < start {
		return "", 0, "", 0, false
	}
	if hasClose && end > start && content[end-1] == '-' {
		end--
	}
	if end < offset {
		end = offset
	}
	return content[start:offset], start, content[start:end], actStart, true
}

// inferScopeAt returns the innermost scope covering offset in a file. When the
// active buffer fails to parse (e.g. mid-typing `{{.DB.`), it masks the broken
// action with same-length spaces and re-runs analysis to recover exact enclosing
// scopes (`define`, `with`, `range`, `$var`), falling back to lastGoodFiles.
func (s *Server) inferScopeAt(a *analyze.Analysis, relPath, content string, offset int) analyze.Scope {
	if fa := a.Files[relPath]; fa != nil && fa.ParseErr == nil && len(fa.Scopes) > 0 {
		if sc, ok := innermostScope(fa.Scopes, offset); ok {
			return sc
		}
	}
	if masked, ok := maskActionAt(content, a.LDelim, a.RDelim, offset); ok {
		if recovered := s.analyzeSingleOverride(relPath, masked); recovered != nil {
			if fa := recovered.Files[relPath]; fa != nil && fa.ParseErr == nil && len(fa.Scopes) > 0 {
				if sc, ok := innermostScope(fa.Scopes, offset); ok {
					return sc
				}
			}
		}
	}
	if prev := s.lastGoodFiles[relPath]; prev != nil && len(prev.Scopes) > 0 {
		if sc, ok := innermostScope(prev.Scopes, offset); ok {
			// Guard against stale last-good byte offsets crossing a define boundary.
			if isInsideSSEDefine(content, offset) && sc.RootType == a.BufferDotType {
				sc.RootType = a.FlusherDotType
				sc.DotType = a.FlusherDotType
			}
			return sc
		}
	}
	dotType := a.BufferDotType
	if isInsideSSEDefine(content, offset) {
		dotType = a.FlusherDotType
	}
	return analyze.Scope{
		File:         relPath,
		TemplateName: relPath,
		StartOffset:  0,
		EndOffset:    len(content),
		RootType:     dotType,
		DotType:      dotType,
	}
}

// maskActionAt replaces the enclosing template action around offset with spaces
// of identical byte length (preserving newlines) so text/template/parse can
// parse the surrounding file and recover enclosing scopes.
func maskActionAt(content, ldelim, rdelim string, offset int) (string, bool) {
	_, innerStart, fullAction, actionStart, ok := actionAtCursor(content, ldelim, rdelim, offset)
	if !ok {
		return "", false
	}
	end := innerStart + len(fullAction)
	// Consume optional '-' and closing delimiter if present right after fullAction.
	rem := end
	if rem < len(content) && content[rem] == '-' {
		rem++
	}
	if strings.HasPrefix(content[rem:], rdelim) {
		end = rem + len(rdelim)
	} else if end < offset {
		end = offset
	}
	b := []byte(content)
	for i := actionStart; i < end && i < len(b); i++ {
		if b[i] != '\n' && b[i] != '\r' {
			b[i] = ' '
		}
	}
	return string(b), true
}

func innermostScope(scopes []analyze.Scope, offset int) (analyze.Scope, bool) {
	var best analyze.Scope
	found := false
	for _, sc := range scopes {
		if offset < sc.StartOffset || offset > sc.EndOffset {
			continue
		}
		if !found || (sc.EndOffset-sc.StartOffset) <= (best.EndOffset-best.StartOffset) {
			best = sc
			found = true
		}
	}
	return best, found
}

func isInsideSSEDefine(content string, offset int) bool {
	if offset > len(content) {
		offset = len(content)
	}
	prefix := content[:offset]
	lastSSE := strings.LastIndex(prefix, `define "SSE `)
	if lastSSE < 0 {
		return false
	}
	if lastDef := strings.LastIndex(prefix, `define "`); lastSSE != lastDef {
		return false
	}
	// Verify the SSE define has not already closed via matching {{end}} before offset.
	depth := 0
	rest := prefix[lastSSE:]
	for len(rest) > 0 {
		closeIdx := strings.Index(rest, "}}")
		if closeIdx < 0 {
			break
		}
		act := strings.TrimSpace(strings.TrimLeft(rest[:closeIdx], "{- "))
		switch {
		case strings.HasPrefix(act, "define "), strings.HasPrefix(act, "block "),
			strings.HasPrefix(act, "if "), strings.HasPrefix(act, "if("),
			strings.HasPrefix(act, "with "), strings.HasPrefix(act, "with("),
			strings.HasPrefix(act, "range "), strings.HasPrefix(act, "range("):
			depth++
		case act == "end" || strings.HasPrefix(act, "end ") || strings.HasSuffix(act, " end"):
			depth--
			if depth <= 0 {
				return false
			}
		}
		rest = rest[closeIdx+2:]
		openIdx := strings.Index(rest, "{{")
		if openIdx < 0 {
			break
		}
		rest = rest[openIdx+2:]
	}
	return depth > 0 || !strings.Contains(prefix[lastSSE:], "}}")
}

// computeCompletions returns completion items at offset in relPath.
func (s *Server) computeCompletions(a *analyze.Analysis, relPath, content string, offset int) CompletionList {
	before, _, _, _, inAction := actionAtCursor(content, a.LDelim, a.RDelim, offset)
	if !inAction {
		return CompletionList{Items: []CompletionItem{}}
	}

	// 1. Inside a string literal for `meta "..."`
	if prefix, ok := stringLiteralArgPrefix(before, "meta"); ok {
		return CompletionList{Items: completeMetaNames(a, prefix)}
	}

	// 2. Inside a string literal for `template "..."`, `.X.Template "..."`, or `try .X "Template" "..."`
	if prefix, ok := templateTargetStringPrefix(before); ok {
		return CompletionList{Items: completeTemplateNames(a, relPath, prefix)}
	}

	scope := s.inferScopeAt(a, relPath, content, offset)

	// 3. Dot or variable chain completion (e.g. `.`, `.DB.`, `$.Req.Pa`, `$row.`)
	if root, chain, partial, ok := extractChainPrefix(before); ok {
		return CompletionList{Items: completeMemberChain(a, scope, root, chain, partial)}
	}

	// 4. General expression / command completion (keywords, funcs, local vars)
	partial := trailingIdent(before)
	return CompletionList{Items: completeCommands(a, scope, partial)}
}

func stringLiteralArgPrefix(before, cmdName string) (string, bool) {
	trimmed := strings.TrimSpace(before)
	if !strings.HasPrefix(trimmed, cmdName+" ") && !strings.HasPrefix(trimmed, cmdName+"\t") {
		return "", false
	}
	rest := strings.TrimSpace(trimmed[len(cmdName):])
	if !strings.HasPrefix(rest, `"`) {
		return "", false
	}
	inner := rest[1:]
	if strings.Contains(inner, `"`) {
		return "", false // already closed
	}
	return inner, true
}

func templateTargetStringPrefix(before string) (string, bool) {
	// `template "foo`
	if p, ok := stringLiteralArgPrefix(before, "template"); ok {
		return p, true
	}
	// `.X.Template "foo` or `$.X.Template "foo`
	for _, marker := range []string{".X.Template ", "$.X.Template ", `.X "Template" `, `$.X "Template" `} {
		idx := strings.LastIndex(before, marker)
		if idx < 0 {
			continue
		}
		rest := strings.TrimSpace(before[idx+len(marker):])
		if strings.HasPrefix(rest, `"`) && !strings.Contains(rest[1:], `"`) {
			return rest[1:], true
		}
	}
	return "", false
}

// extractChainPrefix inspects the trailing token of before for a `.` / `$` / `$var` chain.
// Examples:
//   - `.`         → root=".", chain=nil, partial="", ok=true
//   - `.DB`       → root=".", chain=nil, partial="DB", ok=true
//   - `.DB.`      → root=".", chain=["DB"], partial="", ok=true
//   - `$.DB.Que`  → root="$", chain=["DB"], partial="Que", ok=true
//   - `$row.Name` → root="$row", chain=nil, partial="Name", ok=true
func extractChainPrefix(before string) (root string, chain []string, partial string, ok bool) {
	// Walk backward to the start of the current token.
	i := len(before)
	for i > 0 {
		ch := before[i-1]
		if ch == '.' || ch == '$' || ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			i--
		} else {
			break
		}
	}
	tok := before[i:]
	if tok == "" {
		return "", nil, "", false
	}
	if strings.HasPrefix(tok, ".") {
		parts := strings.Split(tok[1:], ".")
		return ".", parts[:len(parts)-1], parts[len(parts)-1], true
	}
	if strings.HasPrefix(tok, "$") {
		dotIdx := strings.IndexByte(tok, '.')
		if dotIdx < 0 {
			return "", nil, "", false // typing `$var` name itself, not a member chain
		}
		root = tok[:dotIdx]
		parts := strings.Split(tok[dotIdx+1:], ".")
		return root, parts[:len(parts)-1], parts[len(parts)-1], true
	}
	return "", nil, "", false
}

func trailingIdent(before string) string {
	i := len(before)
	for i > 0 {
		ch := before[i-1]
		if ch == '$' || ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			i--
		} else {
			break
		}
	}
	return before[i:]
}

func completeMetaNames(a *analyze.Analysis, prefix string) []CompletionItem {
	items := make([]CompletionItem, 0, len(a.MetaNames))
	for _, name := range a.MetaNames {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		item := CompletionItem{
			Label:  name,
			Kind:   CompletionKindKeyword,
			Detail: "meta directive",
		}
		if md, ok := a.MetaDocs[name]; ok {
			if md.Signature != "" {
				item.Detail = md.Signature
			}
			if md.Doc != "" {
				item.Documentation = &MarkupContent{Kind: "markdown", Value: md.Doc}
			}
		}
		items = append(items, item)
	}
	return items
}

func completeTemplateNames(a *analyze.Analysis, currentFile, prefix string) []CompletionItem {
	var items []CompletionItem
	if strings.HasPrefix(prefix, "./") || strings.HasPrefix(prefix, "../") {
		curDir := path.Dir(currentFile)
		for _, p := range slices.Sorted(maps.Keys(a.Files)) {
			rel := relativeTemplatePath(curDir, p)
			if !strings.HasPrefix(rel, prefix) {
				continue
			}
			items = append(items, CompletionItem{
				Label:  rel,
				Kind:   CompletionKindFile,
				Detail: p,
			})
		}
		return items
	}

	for _, name := range slices.Sorted(maps.Keys(a.Defs)) {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		defs := a.Defs[name]
		detail := ""
		kind := CompletionKindFunction
		if len(defs) > 0 {
			d := defs[0]
			if d.Name == d.File {
				kind = CompletionKindFile
			}
			if d.RoutePattern != "" {
				detail = d.RoutePattern + " (" + d.File + ")"
			} else {
				detail = d.File
			}
		}
		items = append(items, CompletionItem{
			Label:  name,
			Kind:   kind,
			Detail: detail,
		})
	}
	return items
}

func relativeTemplatePath(fromDir, target string) string {
	fromParts := splitCleanPath(fromDir)
	toParts := splitCleanPath(target)
	common := 0
	for common < len(fromParts) && common < len(toParts) && fromParts[common] == toParts[common] {
		common++
	}
	var parts []string
	for i := common; i < len(fromParts); i++ {
		parts = append(parts, "..")
	}
	if len(parts) == 0 {
		parts = append(parts, ".")
	}
	parts = append(parts, toParts[common:]...)
	return strings.Join(parts, "/")
}

func splitCleanPath(p string) []string {
	p = strings.Trim(path.Clean("/"+p), "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func effectiveScopeTypes(a *analyze.Analysis, scope analyze.Scope) (rootType, dotType reflect.Type) {
	rootType, dotType = scope.RootType, scope.DotType
	if rootType == nil {
		rootType = a.BufferDotType
		if dotType == nil {
			dotType = a.BufferDotType
		}
	}
	return rootType, dotType
}

func completeMemberChain(a *analyze.Analysis, scope analyze.Scope, root string, chain []string, partial string) []CompletionItem {
	effRoot, effDot := effectiveScopeTypes(a, scope)
	var baseType reflect.Type
	var rootField string
	switch root {
	case ".":
		baseType = effDot
	case "$":
		baseType = effRoot
	default:
		if scope.Vars != nil {
			baseType = scope.Vars[root]
		}
	}
	if baseType == nil {
		return nil
	}

	// Track whether we are completing directly on the root dot struct or one
	// level inside a documented provider field (e.g. `.DB.<member>`).
	onRootDot := (root == "$" || (root == "." && effDot == effRoot)) && len(chain) == 0
	if (root == "$" || (root == "." && effDot == effRoot)) && len(chain) == 1 {
		rootField = chain[0]
	}

	curType := resolveTypeChain(baseType, chain)
	if curType == nil {
		return nil
	}

	var providerDoc analyze.PluginDocs
	hasProviderDoc := false
	if rootField != "" {
		providerDoc, hasProviderDoc = a.FieldDocs[rootField]
	}

	members := enumerateTypeMembers(curType)
	items := make([]CompletionItem, 0, len(members))
	lowerPartial := strings.ToLower(partial)
	for _, m := range members {
		if partial != "" && !strings.HasPrefix(strings.ToLower(m.name), lowerPartial) {
			continue
		}
		item := CompletionItem{
			Label:  m.name,
			Kind:   m.kind,
			Detail: m.detail,
		}
		if onRootDot {
			if pd, ok := a.FieldDocs[m.name]; ok && pd.Doc != "" {
				item.Documentation = &MarkupContent{Kind: "markdown", Value: pd.Doc}
			}
		} else if hasProviderDoc {
			if md, ok := providerDoc.Members[m.name]; ok {
				if md.Signature != "" {
					item.Detail = md.Signature
				}
				if md.Doc != "" {
					item.Documentation = &MarkupContent{Kind: "markdown", Value: md.Doc}
				}
			}
		}
		items = append(items, item)
	}
	return items
}

func completeCommands(a *analyze.Analysis, scope analyze.Scope, partial string) []CompletionItem {
	var items []CompletionItem
	lowerPartial := strings.ToLower(partial)

	// In-scope local variables.
	if strings.HasPrefix(partial, "$") || partial == "" {
		for _, v := range slices.Sorted(maps.Keys(scope.Vars)) {
			if partial != "" && !strings.HasPrefix(strings.ToLower(v), lowerPartial) {
				continue
			}
			detail := "local variable"
			if t := scope.Vars[v]; t != nil {
				detail = formatReflectType(t)
			}
			items = append(items, CompletionItem{
				Label:    v,
				Kind:     CompletionKindVariable,
				Detail:   detail,
				SortText: "0_" + v,
			})
		}
	}

	if strings.HasPrefix(partial, "$") {
		return items
	}

	// Template keywords.
	for _, kw := range templateKeywords {
		if partial != "" && !strings.HasPrefix(kw.label, lowerPartial) {
			continue
		}
		items = append(items, CompletionItem{
			Label:    kw.label,
			Kind:     CompletionKindKeyword,
			Detail:   kw.detail,
			SortText: "1_" + kw.label,
		})
	}

	// FuncMap functions (xtemplate built-ins first, then Sprout/custom).
	for _, name := range slices.Sorted(maps.Keys(a.Funcs)) {
		if partial != "" && !strings.HasPrefix(strings.ToLower(name), lowerPartial) {
			continue
		}
		item := CompletionItem{
			Label:    name,
			Kind:     CompletionKindFunction,
			SortText: "3_" + name,
		}
		if fd, ok := a.FuncDocs[name]; ok {
			item.SortText = "2_" + name
			item.Detail = fd.Signature
			if fd.Doc != "" {
				item.Documentation = &MarkupContent{Kind: "markdown", Value: fd.Doc}
			}
		} else if fn := a.Funcs[name]; fn != nil {
			if ft := reflect.TypeOf(fn); ft != nil && ft.Kind() == reflect.Func {
				item.Detail = formatFuncReflectSig(name, ft)
			}
		}
		items = append(items, item)
	}
	return items
}

// computeHover returns Markdown hover documentation at offset in relPath.
func (s *Server) computeHover(a *analyze.Analysis, relPath, content string, offset int) *Hover {
	li := newLineIndex(content)

	// 1. Hover on a template reference (`{{template "..."}}` / `.X.Template "..."`)
	if fa := a.Files[relPath]; fa != nil {
		for _, ref := range fa.Refs {
			if offset >= ref.StartOffset && offset <= ref.EndOffset {
				r := li.spanToRange(ref.StartOffset, ref.EndOffset)
				defs := a.Defs[ref.Target]
				if len(defs) == 0 {
					return &Hover{
						Contents: MarkupContent{Kind: "markdown", Value: fmt.Sprintf("Undefined template `%s`", ref.Target)},
						Range:    &r,
					}
				}
				d := defs[0]
				var sb strings.Builder
				fmt.Fprintf(&sb, "Template `%s`", d.Name)
				if d.RoutePattern != "" {
					fmt.Fprintf(&sb, " (%s)", d.RoutePattern)
				}
				if targetFA := a.Files[d.File]; targetFA != nil {
					pos := newLineIndex(targetFA.Content).offsetToPos(d.StartOffset)
					fmt.Fprintf(&sb, "\n\nDefined in `%s` (line %d)", d.File, pos.Line+1)
				}
				return &Hover{
					Contents: MarkupContent{Kind: "markdown", Value: sb.String()},
					Range:    &r,
				}
			}
		}
	}

	_, innerStart, fullAction, _, inAction := actionAtCursor(content, a.LDelim, a.RDelim, offset)
	if !inAction {
		return nil
	}
	relOff := offset - innerStart

	// 2. Hover on `{{meta "<name>" ...}}`
	trimmed := strings.TrimLeftFunc(fullAction, unicode.IsSpace)
	if strings.HasPrefix(trimmed, "meta ") || strings.HasPrefix(trimmed, "meta\t") {
		rest := strings.TrimSpace(trimmed[4:])
		if strings.HasPrefix(rest, `"`) {
			if endQ := strings.IndexByte(rest[1:], '"'); endQ >= 0 {
				metaName := rest[1 : 1+endQ]
				if md, ok := a.MetaDocs[metaName]; ok {
					return &Hover{Contents: MarkupContent{Kind: "markdown", Value: formatMemberMarkdown(md.Signature, md.Doc)}}
				}
			}
		}
	}

	// 3. Extract the full token surrounding the cursor inside the action.
	tok, tokStart, tokEnd := tokenAround(fullAction, relOff)
	if tok == "" {
		return nil
	}
	tokRange := li.spanToRange(innerStart+tokStart, innerStart+tokEnd)
	scope := s.inferScopeAt(a, relPath, content, offset)

	// 4. Hover on `.` / `$` / `$var` / `.Field.Method` chain.
	if strings.HasPrefix(tok, ".") || strings.HasPrefix(tok, "$") {
		return hoverChain(a, scope, tok, relOff-tokStart, &tokRange)
	}

	// 5. Hover on a FuncMap function identifier.
	if fd, ok := a.FuncDocs[tok]; ok {
		return &Hover{
			Contents: MarkupContent{Kind: "markdown", Value: formatMemberMarkdown(fd.Signature, fd.Doc)},
			Range:    &tokRange,
		}
	}
	if fn, ok := a.Funcs[tok]; ok && fn != nil {
		if ft := reflect.TypeOf(fn); ft != nil && ft.Kind() == reflect.Func {
			return &Hover{
				Contents: MarkupContent{Kind: "markdown", Value: formatMemberMarkdown(formatFuncReflectSig(tok, ft), "")},
				Range:    &tokRange,
			}
		}
	}
	return nil
}

func hoverChain(a *analyze.Analysis, scope analyze.Scope, tok string, cursorInTok int, r *Range) *Hover {
	if tok == "." {
		if scope.DotType == nil {
			return &Hover{Contents: MarkupContent{Kind: "markdown", Value: "```go\n. any\n```"}, Range: r}
		}
		return &Hover{Contents: MarkupContent{Kind: "markdown", Value: formatMemberMarkdown(". "+formatReflectType(scope.DotType), "")}, Range: r}
	}
	if tok == "$" {
		if scope.RootType == nil {
			return &Hover{Contents: MarkupContent{Kind: "markdown", Value: "```go\n$ any\n```"}, Range: r}
		}
		return &Hover{Contents: MarkupContent{Kind: "markdown", Value: formatMemberMarkdown("$ "+formatReflectType(scope.RootType), "")}, Range: r}
	}

	// Determine root and dot-separated segments, truncating at the segment under cursor.
	var root string
	var segStart int
	if strings.HasPrefix(tok, ".") {
		root = "."
		segStart = 1
	} else {
		dotIdx := strings.IndexByte(tok, '.')
		if dotIdx < 0 {
			// Local variable itself (e.g. `$row`).
			if t := scope.Vars[tok]; t != nil {
				return &Hover{Contents: MarkupContent{Kind: "markdown", Value: formatMemberMarkdown(tok+" "+formatReflectType(t), "")}, Range: r}
			}
			return nil
		}
		root = tok[:dotIdx]
		if cursorInTok <= dotIdx {
			if root == "$" && scope.RootType != nil {
				return &Hover{Contents: MarkupContent{Kind: "markdown", Value: formatMemberMarkdown("$ "+formatReflectType(scope.RootType), "")}, Range: r}
			}
			if t := scope.Vars[root]; t != nil {
				return &Hover{Contents: MarkupContent{Kind: "markdown", Value: formatMemberMarkdown(root+" "+formatReflectType(t), "")}, Range: r}
			}
			return nil
		}
		segStart = dotIdx + 1
	}

	var idents []string
	pos := segStart
	for _, seg := range strings.Split(tok[segStart:], ".") {
		if seg == "" {
			break
		}
		idents = append(idents, seg)
		end := pos + len(seg)
		if cursorInTok <= end {
			break
		}
		pos = end + 1
	}
	if len(idents) == 0 {
		return nil
	}

	effRoot, effDot := effectiveScopeTypes(a, scope)
	var baseType reflect.Type
	switch root {
	case ".":
		baseType = effDot
	case "$":
		baseType = effRoot
	default:
		baseType = scope.Vars[root]
	}
	if baseType == nil {
		return nil
	}

	targetName := idents[len(idents)-1]
	parentType := resolveTypeChain(baseType, idents[:len(idents)-1])
	if parentType == nil {
		return nil
	}

	onRootDot := root == "$" || (root == "." && effDot == effRoot)
	// Hovering a top-level provider field (e.g. `.DB`, `$.Authz`, `.Req`).
	if onRootDot && len(idents) == 1 {
		memberType := resolveTypeMember(parentType, targetName)
		sig := targetName
		if memberType != nil {
			sig = targetName + " " + formatReflectType(memberType)
		}
		doc := ""
		if pd, ok := a.FieldDocs[targetName]; ok {
			doc = pd.Doc
		}
		return &Hover{Contents: MarkupContent{Kind: "markdown", Value: formatMemberMarkdown(sig, doc)}, Range: r}
	}

	// Hovering a member directly on a documented provider (e.g. `.DB.QueryRows`).
	if onRootDot && len(idents) == 2 {
		if pd, ok := a.FieldDocs[idents[0]]; ok {
			if md, ok := pd.Members[targetName]; ok {
				return &Hover{Contents: MarkupContent{Kind: "markdown", Value: formatMemberMarkdown(md.Signature, md.Doc)}, Range: r}
			}
		}
	}

	// Fallback: reflect.Type method or field signature.
	if m, ok := lookupReflectMethod(parentType, targetName); ok {
		return &Hover{Contents: MarkupContent{Kind: "markdown", Value: formatMemberMarkdown(formatMethodReflectSig(targetName, m.Type), "")}, Range: r}
	}
	if fType := resolveTypeMember(parentType, targetName); fType != nil {
		return &Hover{Contents: MarkupContent{Kind: "markdown", Value: formatMemberMarkdown(targetName+" "+formatReflectType(fType), "")}, Range: r}
	}
	return nil
}

func tokenAround(s string, offset int) (string, int, int) {
	if offset < 0 {
		offset = 0
	}
	if offset > len(s) {
		offset = len(s)
	}
	isTok := func(ch byte) bool {
		return ch == '.' || ch == '$' || ch == '_' ||
			(ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
	}
	start := offset
	for start > 0 && isTok(s[start-1]) {
		start--
	}
	end := offset
	for end < len(s) && isTok(s[end]) {
		end++
	}
	return s[start:end], start, end
}

func formatMemberMarkdown(sig, doc string) string {
	var sb strings.Builder
	if sig != "" {
		sb.WriteString("```go\n")
		sb.WriteString(sig)
		sb.WriteString("\n```")
	}
	if doc != "" {
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		sb.WriteString(doc)
	}
	return sb.String()
}

type typeMember struct {
	name   string
	kind   int
	detail string
}

func enumerateTypeMembers(t reflect.Type) []typeMember {
	if t == nil {
		return nil
	}
	seen := make(map[string]typeMember)

	// Collect exported methods (including pointer-receiver methods on value structs).
	mt := t
	if mt.Kind() != reflect.Pointer && mt.Kind() != reflect.Interface {
		mt = reflect.PointerTo(mt)
	}
	for i := 0; i < mt.NumMethod(); i++ {
		m := mt.Method(i)
		if !m.IsExported() {
			continue
		}
		if !isTemplateCallable(m.Type, mt.Kind() != reflect.Interface) {
			continue
		}
		seen[m.Name] = typeMember{
			name:   m.Name,
			kind:   CompletionKindMethod,
			detail: formatMethodReflectSig(m.Name, m.Type),
		}
	}

	// Collect exported struct fields (including promoted fields from embedded structs).
	base := t
	for base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	if base.Kind() == reflect.Struct {
		collectStructFields(base, seen, make(map[reflect.Type]bool))
	}

	out := make([]typeMember, 0, len(seen))
	for _, m := range seen {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func collectStructFields(st reflect.Type, seen map[string]typeMember, visited map[reflect.Type]bool) {
	if visited[st] {
		return
	}
	visited[st] = true
	for i := 0; i < st.NumField(); i++ {
		f := st.Field(i)
		if f.Anonymous {
			if f.IsExported() {
				if _, exists := seen[f.Name]; !exists {
					seen[f.Name] = typeMember{
						name:   f.Name,
						kind:   CompletionKindField,
						detail: formatReflectType(f.Type),
					}
				}
			}
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				collectStructFields(ft, seen, visited)
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		if _, exists := seen[f.Name]; !exists {
			seen[f.Name] = typeMember{
				name:   f.Name,
				kind:   CompletionKindField,
				detail: formatReflectType(f.Type),
			}
		}
	}
}

func resolveTypeChain(t reflect.Type, idents []string) reflect.Type {
	cur := t
	for _, name := range idents {
		if cur == nil {
			return nil
		}
		cur = resolveTypeMember(cur, name)
	}
	return cur
}

func resolveTypeMember(t reflect.Type, name string) reflect.Type {
	if t == nil {
		return nil
	}
	if m, ok := lookupReflectMethod(t, name); ok {
		return methodReturnType(m.Type)
	}
	base := t
	for base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	switch base.Kind() {
	case reflect.Struct:
		if f, ok := base.FieldByName(name); ok && f.IsExported() {
			return f.Type
		}
	case reflect.Map:
		if stringType.AssignableTo(base.Key()) {
			return base.Elem()
		}
	}
	return nil
}

func lookupReflectMethod(t reflect.Type, name string) (reflect.Method, bool) {
	if m, ok := t.MethodByName(name); ok {
		return m, true
	}
	if t.Kind() != reflect.Pointer && t.Kind() != reflect.Interface {
		if m, ok := reflect.PointerTo(t).MethodByName(name); ok {
			return m, true
		}
	}
	return reflect.Method{}, false
}

func isTemplateCallable(ft reflect.Type, hasReceiver bool) bool {
	_ = hasReceiver
	switch ft.NumOut() {
	case 1:
		return true
	case 2:
		return ft.Out(1) == errorType
	default:
		return false
	}
}

func methodReturnType(ft reflect.Type) reflect.Type {
	switch ft.NumOut() {
	case 1:
		return ft.Out(0)
	case 2:
		if ft.Out(1) == errorType {
			return ft.Out(0)
		}
	}
	return nil
}

func formatMethodReflectSig(name string, ft reflect.Type) string {
	// Skip receiver param (index 0) when formatting a concrete method type.
	start := 0
	if ft.NumIn() > 0 {
		start = 1
	}
	return formatCallableSig(name, ft, start)
}

func formatFuncReflectSig(name string, ft reflect.Type) string {
	return formatCallableSig(name, ft, 0)
}

func formatCallableSig(name string, ft reflect.Type, firstParam int) string {
	var params []string
	for i := firstParam; i < ft.NumIn(); i++ {
		pt := ft.In(i)
		if ft.IsVariadic() && i == ft.NumIn()-1 && pt.Kind() == reflect.Slice {
			params = append(params, "..."+formatReflectType(pt.Elem()))
		} else {
			params = append(params, formatReflectType(pt))
		}
	}
	var outs []string
	for i := 0; i < ft.NumOut(); i++ {
		outs = append(outs, formatReflectType(ft.Out(i)))
	}
	sig := name + "(" + strings.Join(params, ", ") + ")"
	switch len(outs) {
	case 1:
		sig += " " + outs[0]
	case 2:
		sig += " (" + strings.Join(outs, ", ") + ")"
	}
	return sig
}

func formatReflectType(t reflect.Type) string {
	if t == nil {
		return "any"
	}
	s := t.String()
	s = strings.ReplaceAll(s, "interface {}", "any")
	return s
}
