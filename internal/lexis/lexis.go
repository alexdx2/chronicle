// Package lexis is the one lexical layer of the scan: it reads a source file
// once and says where the comments are, what the string literals hold (with
// their interpolations split out), and what the calls, annotations, scopes,
// assignments and imports of the file are. It is a lexer plus a token-level
// structure pass, not a parser: it knows the SHAPE of code per syntax family
// and nothing about any framework. Words (declaration keywords, modifiers,
// comment openers) come from the lexicon (scan/builtin/lexicon.yaml).
//
// Tokens inside comments never produce strings, calls, annotations or
// definitions: this is the single comment- and string-awareness layer.
//
// Known limits, kept on purpose: JS regex literals are lexed as division and
// strings (a quote inside a regex can open a false string, which then needs a
// closing quote on the same line to count); here-documents are not lexed;
// Python/Go parameter lists are read by a shape rule (name before `:` or `=`,
// else the last identifier).
package lexis

import (
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// TokKind classifies a token.
type TokKind int

const (
	Ident TokKind = iota
	Str           // a string literal; Tok.Str indexes File.Strs
	Num
	Punct // one punctuation byte
	Op    // a multi-byte operator: :: -> => := ?. == != <= >= && || ++
)

// Tok is one token. Off/End are byte offsets, Line is 1-based.
type Tok struct {
	Kind           TokKind
	Off, End, Line int
	Text           string
	Str            int // index into File.Strs for a Str token, else -1
}

// StrPart is a run of literal text or one interpolated expression.
type StrPart struct {
	Lit     string
	Expr    string
	ExprOff int // byte offset of Expr in the file; 0 for a literal part
	IsExpr  bool
}

// StrLit is a string literal.
type StrLit struct {
	Tok   int // index of its token in File.Toks
	Off   int // offset of the opening quote or prefix
	End   int
	Line  int
	Quote string // the delimiter: ", ', `, """, '''
	Parts []StrPart
}

// Value is the literal text with every interpolation removed.
func (s StrLit) Value() string {
	var b []byte
	for _, p := range s.Parts {
		if !p.IsExpr {
			b = append(b, p.Lit...)
		}
	}
	return string(b)
}

// HasInterp says the literal holds at least one interpolated expression.
func (s StrLit) HasInterp() bool {
	for _, p := range s.Parts {
		if p.IsExpr {
			return true
		}
	}
	return false
}

// Arg is one top-level argument of a call or annotation.
type Arg struct {
	Off, End int
	Line     int
	Text     string
	Name     string // keyword / named argument: `name=v`, `name: v`
	Str      int    // index into File.Strs when the value is exactly one literal, else -1
	// Lambda is the scope id when the argument is a lambda, closure or function literal with a
	// brace body (or a block that is the argument), else -1. Fn says the argument is a function
	// literal at all; FnParams are its parameter names and [BodyOff, BodyEnd) the byte span of
	// its body (also for an expression body, which has no scope).
	Lambda           int
	Fn               bool
	FnParams         []string
	BodyOff, BodyEnd int
	Items            []Arg  // elements of a list/array/tuple literal argument
	Pairs            []Pair // entries of a map/dict/hash/object literal; `"k" => v` makes one pair
}

// Pair is one `key: value` entry of a map literal.
type Pair struct{ Key, Val Arg }

// Call is a call expression `callee(args)`.
type Call struct {
	Callee  []string // receiver chain, last = name: ["this","client","get"]
	Args    []Arg
	Line    int  // line of the callee's first identifier
	EndLine int  // line of the closing parenthesis
	Off     int  // offset of the callee's first identifier
	End     int  // offset after the closing parenthesis
	Scope   int  // innermost scope id
	Chained bool // the receiver is itself a call or an index: `a(x).b(y)`
	Recv    int  // index in File.Calls of the call this one is chained on (`a(x).b(y)`: b.Recv = a), -1
	Block   int  // scope id of a trailing block or lambda (`f(x) { }`, `f(x) do .. end`), -1
	Decl    bool // a declaration that looks like a call: `fun get(id: Int)`, `String get(int id) {`
}

// Name is the last element of the callee chain.
func (c Call) Name() string {
	if len(c.Callee) == 0 {
		return ""
	}
	return c.Callee[len(c.Callee)-1]
}

// Annot is an annotation, decorator or attribute: `@Name(args)`, `#[Name(args)]`, `[Name(args)]`.
type Annot struct {
	Name   string
	Args   []Arg
	Line   int
	Off    int
	Target int // index in File.Scopes of the declaration it decorates, -1 when none
}

// ScopeKind classifies a scope.
type ScopeKind int

const (
	ScopeFile ScopeKind = iota
	ScopeType
	ScopeFunc
	ScopeBlock
	ScopeObject
)

// Scope is a region of the file with a name: the file, a type, a function, a block.
type Scope struct {
	ID, Parent int
	Kind       ScopeKind
	Name       string
	Params     []string
	Ctor       []string // a type scope: the parameters of its primary constructor, `class A(val x: T)` (absent when the type has none)
	Line       int      // line of the declaration's name (or opener)
	EndLine    int
	BodyLess   bool // a method declaration with no body (interface member, abstract method)
	Interface  bool // a type scope that holds only declarations (interface, protocol, trait, abstract class)

	nameTok int
}

// Assign is an assignment or a declaration with an initializer.
type Assign struct {
	Name    string
	Recv    string // `self`, `this` or another receiver of `a.b = x`
	Root    string // the first name of the target `a.b.c = x`: a
	Kind    string // decl | assign | member
	Expr    string // the right-hand side as written
	ExprOff int
	Str     int // index into File.Strs when Expr is exactly one literal, else -1
	Line    int
	EndLine int
	Scope   int
}

// Import is a module import with the names it brings in.
type Import struct {
	Path  string
	Names []string
	// As maps a local alias to the name the module exports (`from a import b as c`: c -> b).
	As   map[string]string
	Line int
	Off  int
	// Bound lists every local name the import binds (`import * as k from 'x'`: k; `import a.b.C`: C; Go `"a/b/nats.go"`:
	// nats; `from a import b as c`: c). Ambient says the import binds no name but makes the names of its module
	// available (a wildcard, or the family's `ambient_imports`: `using A.B;`, `require "x"`).
	Bound   []string
	Ambient bool
}

// File is the lexical model of one source file.
type File struct {
	Path   string
	Family string // "" when the lexicon does not know the file type; "fallback" for a file read with the fallback syntax
	// Inferred: for a file read with the fallback syntax, the line comment opener its text chose ("" when none); the
	// ledger names it (`syntax=fallback(<opener>)`).
	Inferred string
	Src      []byte
	Toks     []Tok
	Strs     []StrLit
	Calls    []Call
	Annots   []Annot
	Scopes   []Scope // Scopes[0] is the file
	Assigns  []Assign
	Imports  []Import
	Mask     []bool // per byte: inside a comment

	lineStart []int
	masked    []byte

	pairs  []BracketPair // the bracket pairs, by opening offset (Enclosing)
	parent []int         // per pair: the index of the pair that holds it, -1 at the top
}

// Known says the lexicon knows the file's family.
func (f *File) Known() bool { return f.Family != "" }

// LineOf returns the 1-based line of a byte offset.
func (f *File) LineOf(off int) int {
	lo, hi := 0, len(f.lineStart)
	for lo < hi {
		m := (lo + hi) / 2
		if f.lineStart[m] <= off {
			lo = m + 1
		} else {
			hi = m
		}
	}
	return lo
}

// MaxLineText bounds the text LineText returns for one line: a line longer than
// this is a generated or bundled one, and no fact quotes more than a clip of it.
const MaxLineText = 2000

// LineText returns the trimmed text of a 1-based line, cut at MaxLineText. It
// reads the line table the lexer built once, so it never copies the source.
func (f *File) LineText(n int) string {
	if f == nil || n < 1 || n > len(f.lineStart) {
		return ""
	}
	a, b := f.lineStart[n-1], len(f.Src)
	if n < len(f.lineStart) {
		b = f.lineStart[n]
	}
	if b-a > MaxLineText {
		b = a + MaxLineText
	}
	return strings.TrimSpace(string(f.Src[a:b]))
}

// LineStartOffset returns the byte offset where a 1-based line starts, -1 past the last line.
func (f *File) LineStartOffset(n int) int {
	if f == nil || n < 1 || n > len(f.lineStart) {
		return -1
	}
	return f.lineStart[n-1]
}

// LineEnd returns the byte offset just after line n (its newline included), clipped to the source.
func (f *File) LineEnd(n int) int {
	if f == nil || n < 1 {
		return 0
	}
	if n >= len(f.lineStart) {
		return len(f.Src)
	}
	return f.lineStart[n]
}

// LineSpan returns the source (comments masked out) of the lines from..to, both 1-based and inclusive.
func (f *File) LineSpan(from, to int) []byte {
	if f == nil || from < 1 || to < from || from > len(f.lineStart) {
		return nil
	}
	a, b := f.lineStart[from-1], len(f.Src)
	if to < len(f.lineStart) {
		b = f.lineStart[to]
	}
	return f.MaskedBytes()[a:b]
}

// MaskedBytes is Masked, computed once per file; the caller must not change it.
func (f *File) MaskedBytes() []byte {
	if f.masked == nil {
		f.masked = f.Masked()
	}
	return f.masked
}

// Masked returns the source with every comment byte replaced by a space
// (newlines kept), so a pattern over the result sees live code only.
func (f *File) Masked() []byte {
	out := make([]byte, len(f.Src))
	for i, c := range f.Src {
		if i < len(f.Mask) && f.Mask[i] && c != '\n' && c != '\r' {
			out[i] = ' '
		} else {
			out[i] = c
		}
	}
	return out
}

// CommentLine says every non-blank byte of the 1-based line is comment.
func (f *File) CommentLine(line int) bool {
	if line < 1 || line > len(f.lineStart) {
		return false
	}
	a := f.lineStart[line-1]
	b := len(f.Src)
	if line < len(f.lineStart) {
		b = f.lineStart[line]
	}
	seen := false
	for i := a; i < b; i++ {
		c := f.Src[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			continue
		}
		if i >= len(f.Mask) || !f.Mask[i] {
			return false
		}
		seen = true
	}
	return seen
}

// StrsOnLine returns the literals that start on a 1-based line.
func (f *File) StrsOnLine(line int) []StrLit {
	var out []StrLit
	for _, s := range f.Strs {
		if s.Line == line {
			out = append(out, s)
		}
	}
	return out
}

// Scan lexes one file. lx nil means the embedded lexicon. A file whose type the
// lexicon does not know gets a File with Family "" and no tokens.
func Scan(path string, src []byte, lx *lexicon.Lexicon) *File {
	return scanFile(path, src, lx, true, false)
}

// ScanFallback is Scan for a caller that reads every text file: a file no family lists and non_code_exts does not
// name is lexed with the fallback syntax (families_fallback; Family "fallback"), its comment opener inferred from
// its own text. A binary file stays unknown.
func ScanFallback(path string, src []byte, lx *lexicon.Lexicon) *File {
	return scanFile(path, src, lx, true, true)
}

// ScanLex lexes one file without the structure pass: tokens, strings and the
// comment mask only. It is what a caller that needs comment awareness pays for.
func ScanLex(path string, src []byte, lx *lexicon.Lexicon) *File {
	return scanFile(path, src, lx, false, false)
}

func scanFile(path string, src []byte, lx *lexicon.Lexicon, structure, fallback bool) *File {
	if lx == nil {
		lx = lexicon.Default()
	}
	f := &File{Path: path, Src: src, Family: lx.FamilyOf(path)}
	var fbSyn *lexicon.Syntax
	if f.Family == "" && fallback && lx.FallbackFile(path) && looksLikeText(src) {
		f.Family = lexicon.FallbackFamily
		base, _ := lx.Syntax(f.Family)
		line, blocks := InferComments(src, lx.FamiliesFallback)
		base.Line, base.Block = nil, blocks
		if line != "" {
			base.Line = []string{line}
		}
		f.Inferred = line
		fbSyn = &base
	}
	f.lineStart = []int{0}
	for i, c := range src {
		if c == '\n' {
			f.lineStart = append(f.lineStart, i+1)
		}
	}
	f.Mask = make([]bool, len(src))
	f.Scopes = []Scope{{ID: 0, Parent: -1, Kind: ScopeFile, Line: 1, EndLine: len(f.lineStart), nameTok: -1}}
	if f.Family == "" {
		return f
	}
	syn, _ := lx.Syntax(f.Family)
	if fbSyn != nil {
		syn = *fbSyn
	}
	l := &lexer{f: f, src: src, n: len(src), syn: syn, fam: f.Family}
	l.run()
	if structure && f.Family != "xml" {
		newStructure(f, lx).run()
		f.buildPairs()
	}
	return f
}
