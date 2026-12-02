package lsp

import (
	"sort"
	"unicode/utf16"
	"unicode/utf8"
)

// lineIndex maps between UTF-8 byte offsets and LSP (0-based line, UTF-16 character) positions.
type lineIndex struct {
	content    string
	lineStarts []int // byte offset of the start of each line
}

func newLineIndex(content string) *lineIndex {
	starts := []int{0}
	for i := 0; i < len(content); i++ {
		if content[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return &lineIndex{content: content, lineStarts: starts}
}

func (li *lineIndex) offsetToPos(offset int) Position {
	if offset < 0 {
		offset = 0
	}
	if offset > len(li.content) {
		offset = len(li.content)
	}
	// Find largest line whose start <= offset.
	line := sort.Search(len(li.lineStarts), func(i int) bool {
		return li.lineStarts[i] > offset
	}) - 1
	if line < 0 {
		line = 0
	}
	start := li.lineStarts[line]
	utf16Col := 0
	for i := start; i < offset; {
		r, size := utf8.DecodeRuneInString(li.content[i:offset])
		utf16Col += utf16.RuneLen(r)
		if utf16.RuneLen(r) < 0 {
			utf16Col++
		}
		i += size
	}
	return Position{Line: line, Character: utf16Col}
}

func (li *lineIndex) posToOffset(pos Position) int {
	if pos.Line < 0 {
		return 0
	}
	if pos.Line >= len(li.lineStarts) {
		return len(li.content)
	}
	start := li.lineStarts[pos.Line]
	lineEnd := len(li.content)
	if pos.Line+1 < len(li.lineStarts) {
		lineEnd = li.lineStarts[pos.Line+1] - 1 // exclude '\n'
		if lineEnd > start && li.content[lineEnd-1] == '\r' {
			lineEnd--
		}
	}
	col := 0
	for i := start; i < lineEnd; {
		if col >= pos.Character {
			return i
		}
		r, size := utf8.DecodeRuneInString(li.content[i:lineEnd])
		n := utf16.RuneLen(r)
		if n < 0 {
			n = 1
		}
		col += n
		i += size
	}
	return lineEnd
}

func (li *lineIndex) spanToRange(startOffset, endOffset int) Range {
	if endOffset < startOffset {
		endOffset = startOffset
	}
	return Range{
		Start: li.offsetToPos(startOffset),
		End:   li.offsetToPos(endOffset),
	}
}
