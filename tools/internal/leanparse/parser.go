package leanparse

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxSigBytes        = 220
	MaxDocBytes        = 200
	MaxBodyRefsPerDecl = 96
)

// Decl represents a single parsed public Lean 4 declaration.
type Decl struct {
	Name           string   `json:"name"`
	Short          string   `json:"short"`
	Kind           string   `json:"kind"`
	Area           string   `json:"area"`
	Subarea        string   `json:"subarea"`
	Module         string   `json:"module"`
	File           string   `json:"file"`
	Line           int      `json:"line"`
	Sig            string   `json:"sig,omitempty"`
	Doc            string   `json:"doc,omitempty"`
	Mega           bool     `json:"mega,omitempty"`
	HasCorrection  bool     `json:"has_correction,omitempty"`
	CorrectionNote string   `json:"correction_note,omitempty"`
	Lab            string   `json:"lab,omitempty"`
	Repo           string   `json:"repo,omitempty"`
	URL            string   `json:"url,omitempty"`
	Refs           []Ref    `json:"refs,omitempty"`
	BodyRefs       []string `json:"-"`
}

// IsCarrierKind reports whether kind is a carrier/type/definition kind.
func IsCarrierKind(kind string) bool {
	switch kind {
	case "structure", "class", "inductive", "def", "abbrev":
		return true
	default:
		return false
	}
}

type scopeEntry struct {
	isNamespace bool
	parts       []string
	name        string
}

var declKinds = map[string]bool{
	"theorem":     true,
	"lemma":       true,
	"def":         true,
	"abbrev":      true,
	"structure":   true,
	"class":       true,
	"inductive":   true,
	"axiom":       true,
	"megatheorem": true,
}

var modifiers = map[string]bool{
	"private":       true,
	"protected":     true,
	"noncomputable": true,
	"unsafe":        true,
	"partial":       true,
	"scoped":        true,
	"local":         true,
	"public":        true,
	"meta":          true,
}

// ParseFile reads and parses a single Lean 4 file.
// relPath should be relative to repoRoot (e.g. "PaperLib/Algebra/Lie/Bialgebra.lean").
func ParseFile(absPath, relPath string, tax *Taxonomy, ann *AnnotationIndex) ([]Decl, error) {
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, err
	}
	return ParseSource(string(data), relPath, tax, ann), nil
}

// ParseFileSelect reads and parses a single Lean 4 file, optionally filtering
// declarations via selectFn before extracting proof-body identifier references
// only for the kept declarations while preserving original declaration line
// boundaries from the full file.
func ParseFileSelect(absPath, relPath string, tax *Taxonomy, ann *AnnotationIndex, selectFn func([]Decl) []Decl) ([]Decl, error) {
	kept, _, err := ParseFileSelectWithCount(absPath, relPath, tax, ann, selectFn)
	return kept, err
}

// ParseFileSelectWithCount reads and parses a single Lean 4 file, optionally
// filtering declarations via selectFn before extracting proof-body identifier
// references only for the kept declarations while preserving original
// declaration line boundaries from the full file, and returns (kept, totalBeforeSelect, err).
func ParseFileSelectWithCount(absPath, relPath string, tax *Taxonomy, ann *AnnotationIndex, selectFn func([]Decl) []Decl) ([]Decl, int, error) {
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, 0, err
	}
	kept, total := ParseSourceSelectWithCount(string(data), relPath, tax, ann, selectFn)
	return kept, total, nil
}

// ParseSource parses Lean 4 source text without regexes.
func ParseSource(src, relPath string, tax *Taxonomy, ann *AnnotationIndex) []Decl {
	lines, decls := parseSourceDecls(src, relPath, tax, ann)
	populateBodyRefs(lines, decls)
	return decls
}

// ParseSourceSelect parses Lean 4 source text, applies selectFn (if non-nil) to
// choose kept declarations, and populates BodyRefs only on the kept declarations
// using the original declaration line boundaries.
func ParseSourceSelect(src, relPath string, tax *Taxonomy, ann *AnnotationIndex, selectFn func([]Decl) []Decl) []Decl {
	kept, _ := ParseSourceSelectWithCount(src, relPath, tax, ann, selectFn)
	return kept
}

// ParseSourceSelectWithCount parses Lean 4 source text, applies selectFn (if
// non-nil) to choose kept declarations, populates BodyRefs only on the kept
// declarations using the original declaration line boundaries, and returns
// (kept, totalBeforeSelect).
func ParseSourceSelectWithCount(src, relPath string, tax *Taxonomy, ann *AnnotationIndex, selectFn func([]Decl) []Decl) ([]Decl, int) {
	lines, allDecls := parseSourceDecls(src, relPath, tax, ann)
	total := len(allDecls)
	if selectFn == nil {
		populateBodyRefs(lines, allDecls)
		return allDecls, total
	}
	kept := selectFn(allDecls)
	populateBodyRefsWithSpans(lines, allDecls, kept)
	return kept, total
}

func parseSourceDecls(src, relPath string, tax *Taxonomy, ann *AnnotationIndex) ([]string, []Decl) {
	relSlash := filepath.ToSlash(relPath)
	module := strings.TrimSuffix(relSlash, ".lean")
	module = strings.ReplaceAll(module, "/", ".")
	area, subarea := "", ""
	if tax != nil {
		area, subarea = tax.NormalizeAreaSubarea(relSlash)
	} else {
		area, subarea = (*Taxonomy)(nil).NormalizeAreaSubarea(relSlash)
	}

	lines := strings.Split(src, "\n")
	var (
		decls       []Decl
		scopes      []scopeEntry
		pendingDoc  string
		pendingAttr []string
		blockDepth  int
		inDocBlock  bool
		inModBlock  bool
		docBuf      strings.Builder
		attrOpen    bool
		attrBuf     strings.Builder
	)

	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], "\r")
		trimmed := strings.TrimSpace(line)

		// Handle ongoing block comment / docstring.
		if blockDepth > 0 {
			endIdx, newDepth := scanBlockComment(line, blockDepth)
			if inDocBlock {
				if newDepth == 0 {
					docBuf.WriteByte(' ')
					docBuf.WriteString(line[:endIdx])
					pendingDoc = truncateUTF8(collapseWS(docBuf.String()), MaxDocBytes)
					docBuf.Reset()
					inDocBlock = false
				} else {
					docBuf.WriteByte(' ')
					docBuf.WriteString(line)
				}
			} else if inModBlock && newDepth == 0 {
				inModBlock = false
			}
			blockDepth = newDepth
			continue
		}

		// Handle ongoing multi-line @[ ... ] attribute block.
		if attrOpen {
			closeIdx := strings.IndexByte(trimmed, ']')
			if closeIdx >= 0 {
				attrBuf.WriteByte(' ')
				attrBuf.WriteString(trimmed[:closeIdx])
				pendingAttr = append(pendingAttr, parseAttrNames(attrBuf.String())...)
				attrBuf.Reset()
				attrOpen = false
				rest := strings.TrimSpace(trimmed[closeIdx+1:])
				if rest == "" {
					continue
				}
				trimmed = rest
			} else {
				attrBuf.WriteByte(' ')
				attrBuf.WriteString(trimmed)
				continue
			}
		}

		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}

		// Start of block comment or docstring.
		if strings.HasPrefix(trimmed, "/-") {
			isDoc := strings.HasPrefix(trimmed, "/--")
			isMod := strings.HasPrefix(trimmed, "/-!")
			startOffset := 2
			if isDoc || isMod {
				startOffset = 3
			}
			rest := trimmed[startOffset:]
			endIdx, newDepth := scanBlockComment(rest, 1)
			if newDepth == 0 {
				if isDoc {
					pendingDoc = truncateUTF8(collapseWS(rest[:endIdx]), MaxDocBytes)
					pendingAttr = nil
				} else if isMod {
					pendingDoc = ""
					pendingAttr = nil
				}
			} else {
				blockDepth = newDepth
				if isDoc {
					inDocBlock = true
					docBuf.Reset()
					docBuf.WriteString(rest)
					pendingAttr = nil
				} else if isMod {
					inModBlock = true
					pendingDoc = ""
					pendingAttr = nil
				}
			}
			continue
		}

		// Only consider top-level or lightly indented declarations/directives;
		// deeply indented lines inside proof bodies won't start declarations.
		// Still allow namespaces/sections/decls at indentation 0..2.
		indent := leadingSpaces(line)
		if indent > 2 {
			continue
		}

		// Strip inline line comment outside strings for directive/header parsing.
		code := stripLineComment(trimmed)
		if code == "" {
			continue
		}

		// Handle attribute prefixes: @[...] (possibly multiple or inline before decl).
		for strings.HasPrefix(code, "@[") {
			closeIdx := strings.IndexByte(code[2:], ']')
			if closeIdx < 0 {
				attrOpen = true
				attrBuf.Reset()
				attrBuf.WriteString(code[2:])
				code = ""
				break
			}
			pendingAttr = append(pendingAttr, parseAttrNames(code[2:2+closeIdx])...)
			code = strings.TrimSpace(code[2+closeIdx+1:])
		}
		if code == "" {
			continue
		}

		// Scope tracking: namespace / section / end.
		firstTok, rest := splitFirstWord(code)
		switch firstTok {
		case "namespace":
			nsName, _ := splitFirstWord(rest)
			if nsName != "" {
				scopes = append(scopes, scopeEntry{
					isNamespace: true,
					parts:       strings.Split(nsName, "."),
					name:        nsName,
				})
			}
			pendingDoc = ""
			pendingAttr = nil
			continue
		case "section":
			secName, _ := splitFirstWord(rest)
			scopes = append(scopes, scopeEntry{
				isNamespace: false,
				name:        secName,
			})
			pendingDoc = ""
			pendingAttr = nil
			continue
		case "end":
			endName, _ := splitFirstWord(rest)
			scopes = popScope(scopes, endName)
			pendingDoc = ""
			pendingAttr = nil
			continue
		case "public", "noncomputable":
			// Handle `public section` / `noncomputable section`.
			nextTok, nextRest := splitFirstWord(rest)
			if nextTok == "section" {
				secName, _ := splitFirstWord(nextRest)
				scopes = append(scopes, scopeEntry{
					isNamespace: false,
					name:        secName,
				})
				pendingDoc = ""
				pendingAttr = nil
				continue
			}
		}

		// Check for modifier sequence followed by a declaration keyword.
		isPrivate := false
		cur := code
		tok, rem := splitFirstWord(cur)
		for modifiers[tok] {
			if tok == "private" {
				isPrivate = true
			}
			cur = rem
			tok, rem = splitFirstWord(cur)
		}

		if !declKinds[tok] {
			// Non-declaration top-level command (import, open, variable, instance, etc.)
			// resets pending docstrings/attributes.
			if indent == 0 {
				pendingDoc = ""
				pendingAttr = nil
			}
			continue
		}

		kind := tok
		declName, afterName := readLeanIdent(rem)
		if declName == "" || declName == "_" || isPrivate {
			pendingDoc = ""
			pendingAttr = nil
			continue
		}

		// Determine megatheorem status from keyword or attributes.
		mega := kind == "megatheorem"
		for _, a := range pendingAttr {
			if a == "megatheorem" {
				mega = true
				if kind == "theorem" || kind == "lemma" || kind == "axiom" {
					kind = "megatheorem"
				}
			} else if a == "megatheorem_corollary" {
				mega = true
			}
		}

		fullName := qualifyName(scopes, declName)
		shortName := fullName
		if dot := strings.LastIndexByte(fullName, '.'); dot >= 0 {
			shortName = fullName[dot+1:]
		}

		sig := extractSignature(lines, i, afterName)
		refs := ann.LookupDeclOnly(module, fullName, shortName)

		decls = append(decls, Decl{
			Name:    fullName,
			Short:   shortName,
			Kind:    kind,
			Area:    area,
			Subarea: subarea,
			Module:  module,
			File:    relSlash,
			Line:    i + 1,
			Sig:     sig,
			Doc:     pendingDoc,
			Mega:    mega,
			Refs:    refs,
		})

		pendingDoc = ""
		pendingAttr = nil
	}

	return lines, decls
}

var leanBodyStopwords = map[string]bool{
	// Lean 4 declaration & structure keywords
	"theorem": true, "lemma": true, "def": true, "abbrev": true,
	"structure": true, "class": true, "inductive": true, "axiom": true,
	"megatheorem": true, "private": true, "protected": true, "noncomputable": true,
	"unsafe": true, "partial": true, "scoped": true, "local": true,
	"public": true, "meta": true, "namespace": true, "section": true,
	"end": true, "open": true, "variable": true, "variables": true,
	"universe": true, "universes": true, "import": true, "instance": true,
	"example": true, "deriving": true, "extends": true, "where": true,
	"with": true, "match": true, "fun": true, "let": true, "have": true,
	"show": true, "from": true, "calc": true, "suffices": true,
	"forall": true, "exists": true, "then": true, "else": true,
	"return": true, "mut": true, "for": true, "while": true,
	"unless": true, "try": true, "catch": true, "finally": true,
	"sorry": true, "admit": true, "rfl": true, "trivial": true,
	// Core types & logic
	"True": true, "False": true, "Type": true, "Prop": true, "Sort": true,
	"Nat": true, "Int": true, "Real": true, "Bool": true, "String": true,
	"List": true, "Set": true, "Finset": true, "Option": true, "Unit": true,
	"And": true, "Not": true, "Iff": true, "Decidable": true,
	// Standard Lean 4 / Mathlib tactics
	"simp": true, "simp_all": true, "simpa": true, "dsimp": true,
	"exact": true, "apply": true, "intro": true, "intros": true,
	"rcases": true, "obtain": true, "refine": true, "constructor": true,
	"cases": true, "induction": true, "use": true, "ext": true,
	"ring": true, "ring_nf": true, "linarith": true, "nlinarith": true,
	"omega": true, "norm_num": true, "positivity": true, "aesop": true,
	"tauto": true, "decide": true, "congr": true, "funext": true,
	"push_neg": true, "by_contra": true, "by_cases": true,
	"contradiction": true, "assumption": true, "clear": true,
	"rename_i": true, "specialize": true, "generalize": true,
	"change": true, "gcongr": true, "field_simp": true, "abel": true,
	"group": true, "module": true, "continuity": true, "measurability": true,
	"fun_prop": true, "filter_upwards": true, "left": true, "right": true,
	"swap": true, "rotate_left": true, "all_goals": true, "any_goals": true,
	"repeat": true, "first": true, "done": true, "subst": true,
	"injection": true, "revert": true, "set": true, "classical": true,
}

func populateBodyRefs(lines []string, decls []Decl) {
	populateBodyRefsWithSpans(lines, decls, decls)
}

func populateBodyRefsWithSpans(lines []string, allDecls, kept []Decl) {
	if len(kept) == 0 {
		return
	}
	for i := range kept {
		startLine := kept[i].Line - 1
		if startLine < 0 || startLine >= len(lines) {
			continue
		}
		endLine := len(lines)
		lo, hi := 0, len(allDecls)
		for lo < hi {
			mid := lo + (hi-lo)/2
			if allDecls[mid].Line <= kept[i].Line {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		if lo < len(allDecls) {
			nextStart := allDecls[lo].Line - 1
			if nextStart < endLine {
				endLine = nextStart
			}
		}
		if endLine <= startLine {
			continue
		}
		kept[i].BodyRefs = extractBodyRefs(lines[startLine:endLine], kept[i].Name, kept[i].Short)
	}
}

func isBodyBoundary(trimmed string) bool {
	w, rem := splitFirstWord(trimmed)
	if w == "private" || w == "instance" || w == "example" || w == "end" {
		return true
	}
	if modifiers[w] {
		for modifiers[w] {
			if w == "private" {
				return true
			}
			w, rem = splitFirstWord(rem)
		}
		if w == "private" || w == "instance" || w == "example" {
			return true
		}
	}
	return false
}

func isIdentStart(r rune) bool {
	return unicode.IsLetter(r) || r == '_'
}

func isIdentPart(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '\''
}

func extractBodyRefs(span []string, selfFull, selfShort string) []string {
	var refs []string
	seen := make(map[string]struct{}, 32)
	addTok := func(tok string) bool {
		if len(refs) >= MaxBodyRefsPerDecl {
			return false
		}
		if len(tok) < 3 || tok == selfFull || tok == selfShort || leanBodyStopwords[tok] {
			return true
		}
		if _, ok := seen[tok]; ok {
			return true
		}
		seen[tok] = struct{}{}
		refs = append(refs, tok)
		return len(refs) < MaxBodyRefsPerDecl
	}

	blockDepth := 0
	inStr := false
	escaped := false

	for li, rawLine := range span {
		line := strings.TrimRight(rawLine, "\r")
		if li > 0 && blockDepth == 0 && !inStr && leadingSpaces(line) == 0 {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" && !strings.HasPrefix(trimmed, "--") && !strings.HasPrefix(trimmed, "/-") {
				if isBodyBoundary(trimmed) {
					break
				}
			}
		}

		for j := 0; j < len(line); {
			if blockDepth > 0 {
				if j+1 < len(line) && line[j] == '/' && line[j+1] == '-' {
					blockDepth++
					j += 2
					continue
				}
				if j+1 < len(line) && line[j] == '-' && line[j+1] == '/' {
					blockDepth--
					j += 2
					continue
				}
				j++
				continue
			}
			if inStr {
				if escaped {
					escaped = false
					j++
					continue
				}
				if line[j] == '\\' {
					escaped = true
					j++
					continue
				}
				if line[j] == '"' {
					inStr = false
					j++
					continue
				}
				j++
				continue
			}

			if j+1 < len(line) && line[j] == '/' && line[j+1] == '-' {
				blockDepth = 1
				j += 2
				continue
			}
			if j+1 < len(line) && line[j] == '-' && line[j+1] == '-' {
				break
			}
			if line[j] == '"' {
				inStr = true
				escaped = false
				j++
				continue
			}

			r, size := utf8.DecodeRuneInString(line[j:])
			if isIdentStart(r) {
				start := j
				j += size
				for j < len(line) {
					nr, nsize := utf8.DecodeRuneInString(line[j:])
					if isIdentPart(nr) {
						j += nsize
						continue
					}
					if nr == '.' && j+nsize < len(line) {
						afterDot, _ := utf8.DecodeRuneInString(line[j+nsize:])
						if isIdentStart(afterDot) {
							j += nsize
							continue
						}
					}
					break
				}
				tok := line[start:j]
				if dot := strings.LastIndexByte(tok, '.'); dot >= 0 {
					if !addTok(tok) {
						return refs
					}
					if !addTok(tok[dot+1:]) {
						return refs
					}
				} else {
					if !addTok(tok) {
						return refs
					}
				}
				continue
			}
			j += size
		}
	}

	return refs
}

func scanBlockComment(s string, depth int) (endIdx int, newDepth int) {
	for i := 0; i < len(s)-1; i++ {
		if s[i] == '/' && s[i+1] == '-' {
			depth++
			i++
		} else if s[i] == '-' && s[i+1] == '/' {
			depth--
			if depth == 0 {
				return i, 0
			}
			i++
		}
	}
	return len(s), depth
}

func parseAttrNames(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		// Strip optional +/- or local/scoped prefix inside @[...].
		p = strings.TrimLeft(p, "+-")
		tok, _ := splitFirstWord(p)
		if tok == "local" || tok == "scoped" {
			_, rem := splitFirstWord(p)
			tok, _ = splitFirstWord(rem)
		}
		if tok != "" {
			out = append(out, tok)
		}
	}
	return out
}

func leadingSpaces(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			n++
		} else if s[i] == '\t' {
			n += 2
		} else {
			break
		}
	}
	return n
}

func stripLineComment(s string) string {
	inStr := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			continue
		}
		if c == '-' && i+1 < len(s) && s[i+1] == '-' {
			return strings.TrimSpace(s[:i])
		}
	}
	return strings.TrimSpace(s)
}

func splitFirstWord(s string) (word, rest string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' || s[i] == '\t' {
			return s[:i], strings.TrimSpace(s[i+1:])
		}
	}
	return s, ""
}

func readLeanIdent(s string) (ident, rest string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	i := 0
	inGuillemet := false
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == '«' {
			inGuillemet = true
			i += size
			continue
		}
		if inGuillemet {
			if r == '»' {
				inGuillemet = false
			}
			i += size
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' || r == '\'' || r == '!' || r == '?' || (r >= 0x2070 && r <= 0x209F) {
			i += size
			continue
		}
		break
	}
	if i == 0 {
		return "", s
	}
	return strings.TrimRight(s[:i], "."), strings.TrimSpace(s[i:])
}

func qualifyName(scopes []scopeEntry, declName string) string {
	var nsParts []string
	for _, sc := range scopes {
		if sc.isNamespace {
			nsParts = append(nsParts, sc.parts...)
		}
	}
	if len(nsParts) == 0 {
		return declName
	}
	prefix := strings.Join(nsParts, ".")
	if strings.HasPrefix(declName, prefix+".") {
		return declName
	}
	return prefix + "." + declName
}

func popScope(scopes []scopeEntry, endName string) []scopeEntry {
	if len(scopes) == 0 {
		return scopes
	}
	if endName == "" {
		return scopes[:len(scopes)-1]
	}
	// Exact match from top of stack.
	for i := len(scopes) - 1; i >= 0; i-- {
		if scopes[i].name == endName {
			return scopes[:i]
		}
		// Handle `namespace A.B` closed by `end B`.
		if scopes[i].isNamespace && len(scopes[i].parts) > 1 {
			last := scopes[i].parts[len(scopes[i].parts)-1]
			if last == endName {
				scopes[i].parts = scopes[i].parts[:len(scopes[i].parts)-1]
				scopes[i].name = strings.Join(scopes[i].parts, ".")
				return scopes[:i+1]
			}
		}
	}
	// Fallback: pop top.
	return scopes[:len(scopes)-1]
}

func extractSignature(lines []string, startLine int, firstLineRest string) string {
	var b strings.Builder
	appendPart := func(part string) bool {
		part = stripLineComment(part)
		if part == "" {
			return false
		}
		if cut, stop := cutBeforeBody(part); stop {
			if cut != "" {
				if b.Len() > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(cut)
			}
			return true
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(part)
		return b.Len() >= MaxSigBytes+160
	}

	if appendPart(firstLineRest) {
		return truncateUTF8(collapseWS(b.String()), MaxSigBytes)
	}
	maxLine := min(len(lines), startLine+8)
	for j := startLine + 1; j < maxLine; j++ {
		raw := strings.TrimRight(lines[j], "\r")
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "/--") || strings.HasPrefix(trimmed, "/-!") || strings.HasPrefix(trimmed, "@[") {
			break
		}
		// Stop if a new top-level directive/declaration starts.
		if leadingSpaces(raw) == 0 {
			w, _ := splitFirstWord(trimmed)
			if declKinds[w] || modifiers[w] || w == "namespace" || w == "end" || w == "section" || w == "instance" || w == "example" {
				break
			}
		}
		if appendPart(trimmed) {
			break
		}
	}
	return truncateUTF8(collapseWS(b.String()), MaxSigBytes)
}

func cutBeforeBody(s string) (prefix string, found bool) {
	inStr := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			continue
		}
		if c == ':' && i+1 < len(s) && s[i+1] == '=' {
			return strings.TrimSpace(s[:i]), true
		}
		if strings.HasPrefix(s[i:], "where") {
			prevOK := i == 0 || s[i-1] == ' ' || s[i-1] == '\t'
			nextIdx := i + 5
			nextOK := nextIdx == len(s) || s[nextIdx] == ' ' || s[nextIdx] == '\t'
			if prevOK && nextOK {
				return strings.TrimSpace(s[:i]), true
			}
		}
	}
	return s, false
}

func collapseWS(s string) string {
	fields := strings.Fields(s)
	return strings.Join(fields, " ")
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	const ellipsis = "…"
	limit := maxBytes - len(ellipsis)
	if limit <= 0 {
		return ""
	}
	cut := 0
	for i := range s {
		if i > limit {
			break
		}
		cut = i
	}
	return strings.TrimRight(s[:cut], " ") + ellipsis
}
