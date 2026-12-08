package lexicon

import (
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Word sets and patterns built from the lexicon's language rows (families_syntax, decl_keywords, values,
// lambda_modifiers). Code that needs "the words that start a function literal" or "the words that build a value"
// asks here; it never spells them.

var patternCache sync.Map // *Lexicon -> map[string]*regexp.Regexp, guarded by patternMu
var patternMu sync.Mutex

// Pattern compiles (once per lexicon) the regular expression build returns for key. The builder gets the lexicon so a
// pattern can name its words through Alt.
func (lx *Lexicon) Pattern(key string, build func() string) *regexp.Regexp {
	patternMu.Lock()
	defer patternMu.Unlock()
	m, _ := patternCache.Load(lx)
	byKey, _ := m.(map[string]*regexp.Regexp)
	if byKey == nil {
		byKey = map[string]*regexp.Regexp{}
		patternCache.Store(lx, byKey)
	}
	if re, ok := byKey[key]; ok {
		return re
	}
	re := regexp.MustCompile(build())
	byKey[key] = re
	return re
}

// Alt is the alternation of the quoted words, longest first, for use inside a pattern.
func Alt(words []string) string {
	ws := append([]string{}, words...)
	sort.Slice(ws, func(i, j int) bool {
		if len(ws[i]) != len(ws[j]) {
			return len(ws[i]) > len(ws[j])
		}
		return ws[i] < ws[j]
	})
	var q []string
	for _, w := range ws {
		if w != "" {
			q = append(q, regexp.QuoteMeta(w))
		}
	}
	if len(q) == 0 {
		return `[^\s\S]` // matches nothing
	}
	return "(?:" + strings.Join(q, "|") + ")"
}

func (lx *Lexicon) syntaxWords(pick func(Syntax) []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, syn := range lx.FamiliesSyntax {
		for _, w := range pick(syn) {
			if !seen[w] {
				seen[w] = true
				out = append(out, w)
			}
		}
	}
	sort.Strings(out)
	return out
}

// NewPrefixWords are the words that build a value before its type, of any family (`new`).
func (lx *Lexicon) NewPrefixWords() []string {
	return lx.syntaxWords(func(s Syntax) []string { return s.NewPrefix })
}

// SelfWordsAll are the implicit receiver names of any family.
func (lx *Lexicon) SelfWordsAll() []string {
	return lx.syntaxWords(func(s Syntax) []string { return s.SelfWords })
}

// FuncLiteralWords are the words that open a function literal or a declaration: the function keywords and the lambda
// words of every family.
func (lx *Lexicon) FuncLiteralWords() []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range append(append([]string{}, lx.DeclKeywords.Func...), lx.syntaxWords(func(s Syntax) []string { return s.LambdaWords })...) {
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

// DefaultExportPatterns are the statements, of any family, that export one name as the file's default.
func (lx *Lexicon) DefaultExportPatterns() []string {
	return lx.syntaxWords(func(s Syntax) []string { return s.DefaultExport })
}

// LiteralWord says the word is a value of the language: a boolean or a null.
func (lx *Lexicon) LiteralWord(w string) bool {
	return HasWord(lx.Values.TrueWords, w) || HasWord(lx.Values.FalseWords, w) || HasWord(lx.Values.NullWords, w)
}

// TrueWord and FalseWord say the word is the boolean of that value.
func (lx *Lexicon) TrueWord(w string) bool  { return HasWord(lx.Values.TrueWords, w) }
func (lx *Lexicon) FalseWord(w string) bool { return HasWord(lx.Values.FalseWords, w) }

// LambdaArrowsAll are the separators between the parameters and the body of a function literal, of any family.
func (lx *Lexicon) LambdaArrowsAll() []string {
	return lx.syntaxWords(func(s Syntax) []string { return s.LambdaArrows })
}

// IsSelfWord says the name is the implicit receiver of some family (`this`, `self`, `$this`).
func (lx *Lexicon) IsSelfWord(name string) bool {
	return lx.selfSet[name]
}

// BareName cuts the variable sigil of a family off a name (`$ctx` is `ctx`). An unknown family cuts the sigils of any.
func (lx *Lexicon) BareName(fam, name string) string {
	var sigils []string
	if syn, ok := lx.Syntax(fam); ok {
		sigils = syn.VarSigils
	} else {
		sigils = lx.syntaxWords(func(s Syntax) []string { return s.VarSigils })
	}
	for cut := true; cut; {
		cut = false
		for _, g := range sigils {
			if g != "" && strings.HasPrefix(name, g) && len(name) > len(g) {
				name, cut = name[len(g):], true
			}
		}
	}
	return name
}

// SelfLeaderField reads `@root`: a field named with a leader that stands for the implicit receiver of the family.
func (lx *Lexicon) SelfLeaderField(fam, expr string) (string, bool) {
	syn, _ := lx.Syntax(fam)
	for _, l := range syn.SelfLeaders {
		if strings.HasPrefix(expr, l) && len(expr) > len(l) {
			return expr[len(l):], true
		}
	}
	return "", false
}
