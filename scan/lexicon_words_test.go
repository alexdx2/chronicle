package scan

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// The owner's rule: a fix is a mechanism of the pipeline, never a framework. Framework words are data in
// scan/builtin/lexicon.yaml. This test reads the lexicon, collects the names of its framework rows (the
// labels, the annotations, the calls, the files, the tokens they spell) and fails when a string literal
// of the code that reads them spells one of those words.

// genericWords are English or structural words a framework label may share; they prove nothing.
var genericWords = map[string]bool{"config": true, "context": true, "internal": true, "version": true, "action": true, "routes": true, "route": true, "servlet": true, "client": true}

func lexiconFrameworkWords(lx *lexicon.Lexicon) map[string]string {
	words := map[string]string{}
	add := func(row string, ws ...string) {
		for _, w := range ws {
			for _, p := range regexp.MustCompile(`[A-Za-z][A-Za-z0-9_.]*`).FindAllString(w, -1) {
				for _, q := range strings.Split(p, ".") {
					if len(q) >= 5 && !genericWords[strings.ToLower(q)] {
						words[q] = row
					}
				}
			}
		}
	}
	up := lx.Routes.UnitPrefix
	for _, r := range up.ConfigKeys {
		add("config_keys", r.Framework)
	}
	for _, a := range up.Annots {
		add("annots", a.Framework, a.Name)
	}
	for _, c := range up.Calls {
		add("calls", c.Framework, c.Name)
	}
	add("versioning", up.VersionSegment.Framework, up.VersionSegment.Call, up.VersionSegment.MethodAnnot)
	add("versioning.neutral", up.VersionSegment.Neutral...)
	add("servlet", up.DescriptorMounts.File)
	add("context_root", up.ArchiveRoot.Framework, up.ArchiveRoot.File)
	for _, f := range up.ConfigDocs.Files {
		add("config_docs", f.Framework)
	}
	for _, f := range up.Files {
		add("files", f.Framework)
	}
	add("viewsets", lx.Routes.ResourceTypes.ActionDecorator)
	for _, r := range lx.Routes.ImplicitRoutes {
		add("implicit_routes", r.Call, r.Receiver)
	}
	add("client_decl", lx.Calls.ClientDecl.Markers...)
	for _, r := range lx.Routes.RegisteredFuncs {
		add("registered_funcs", r.Annots...)
		add("registered_funcs", r.Holders...)
	}
	return words
}

func TestNoFrameworkWordsInTheCode(t *testing.T) {
	words := lexiconFrameworkWords(lexicon.Default())
	if len(words) < 10 {
		t.Fatalf("the lexicon yields %d framework words", len(words))
	}
	var files []string
	for _, pat := range []string{"codeindex*.go", "route_*.go", "sources.go", "../graph/calls*.go", "../graph/routes*.go", "../graph/values*.go", "../graph/codeindex*.go", "../graph/ledger.go", "../internal/lexis/*.go"} {
		m, _ := filepath.Glob(pat)
		files = append(files, m...)
	}
	sort.Strings(files)
	fset := token.NewFileSet()
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		ast.Inspect(af, func(n ast.Node) bool {
			if _, isImport := n.(*ast.ImportSpec); isImport {
				return false
			}
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			for _, tok := range regexp.MustCompile(`[A-Za-z][A-Za-z0-9_]*`).FindAllString(s, -1) {
				if row, bad := words[tok]; bad {
					t.Errorf("%s: the string %q spells %q, a word of the lexicon's %s row: it belongs in lexicon.yaml", fset.Position(lit.Pos()), s, tok, row)
				}
			}
			return true
		})
	}
	if checked < 20 {
		t.Errorf("only %d files checked", checked)
	}
}

// The words of a language's syntax are data too. A string of the code that reads them must not spell them: the
// words families_syntax lists (construction words, block words, implicit receivers, lambda words, supertype
// words), the literal words of values, and the lambda modifiers must not stand as a string of their own; the
// declaration keywords, the lambda words, the construction words and the receiver words must not appear in a
// pattern (a string with an alternation or an escape) either: the pattern is built from the lexicon's lists.
func TestNoLanguageSyntaxWordsInTheCode(t *testing.T) {
	lx := lexicon.Default()
	exact, inPattern := map[string]string{}, map[string]string{}
	addExact := func(row string, ws ...string) {
		for _, w := range ws {
			if w != "" {
				exact[w] = row
			}
		}
	}
	addPattern := func(row string, ws ...string) {
		for _, w := range ws {
			if len(w) > 2 {
				inPattern[w] = row
			}
		}
	}
	for fam, syn := range lx.FamiliesSyntax {
		for row, ws := range map[string][]string{"new_prefix": syn.NewPrefix, "new_member": syn.NewMember, "block_words": syn.BlockWords, "self_words": syn.SelfWords,
			"lambda_words": syn.LambdaWords, "supertype_words": syn.SupertypeWords} {
			addExact(fam+"."+row, ws...)
			addPattern(fam+"."+row, ws...)
		}
	}
	addExact("values.true_words", lx.Values.TrueWords...)
	addExact("values.false_words", lx.Values.FalseWords...)
	addExact("values.null_words", lx.Values.NullWords...)
	addExact("lambda_modifiers", lx.LambdaModifiers...)
	addPattern("lambda_modifiers", lx.LambdaModifiers...)
	addPattern("decl_keywords.func", lx.DeclKeywords.Func...)
	addPattern("decl_keywords.type", lx.DeclKeywords.Type...)
	if len(exact) < 20 || len(inPattern) < 20 {
		t.Fatalf("the lexicon yields %d and %d syntax words", len(exact), len(inPattern))
	}
	// the files of the W8 and W9 readers; the older lexical layer (structure.go) predates the rule and is not held to it
	files := []string{"../internal/lexis/chain.go", "../internal/lexis/bound.go", "../graph/calls_w8.go", "../graph/calls_dead.go", "../graph/calls_forward.go",
		"../graph/calls_match.go", "../graph/values_localbase.go", "../graph/values_table.go", "../graph/channels_w8.go", "../graph/channels_w9.go",
		"../graph/routes_claims.go", "../graph/resolve_extractions.go", "admit.go", "codeindex_routes.go", "codeindex_routes_flow.go", "codeindex_routes_reach.go",
		"codeindex_routes_sites.go", "codeindex_routes_unit.go", "codeindex_routes_refs.go", "codeindex_routes_res.go", "codeindex_routes_decl.go", "inventory.go"}
	fset := token.NewFileSet()
	wordRe := regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	isPattern := func(s string) bool { return strings.ContainsAny(s, `\|`) && strings.ContainsAny(s, "(") }
	for _, f := range files {
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			if _, isImport := n.(*ast.ImportSpec); isImport {
				return false
			}
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if row, bad := exact[strings.TrimSpace(s)]; bad && f != "../graph/resolve_extractions.go" {
				t.Errorf("%s: the string %q is a word of the lexicon's %s: read it from the lexicon", fset.Position(lit.Pos()), s, row)
				return true
			}
			if !isPattern(s) {
				return true
			}
			for _, loc := range wordRe.FindAllStringIndex(s, -1) {
				tok := s[loc[0]:loc[1]]
				row, bad := inPattern[tok]
				if !bad {
					continue
				}
				// a word of a pattern: between alternation bars or group openers, or standing as a word before `\s`, `\b`, `\.`
				before, after := "", ""
				if loc[0] > 0 {
					before = s[loc[0]-1 : loc[0]]
				}
				if loc[1] < len(s) {
					after = s[loc[1]:min(len(s), loc[1]+2)]
				}
				alt := before == "|" || before == ":" || before == "(" || strings.HasPrefix(after, "|") || strings.HasPrefix(after, ")") || strings.HasPrefix(after, "\\b") || strings.HasPrefix(after, "\\s")
				if alt {
					t.Errorf("%s: the pattern %q names %q, a word of the lexicon's %s: build it from the lexicon", fset.Position(lit.Pos()), s, tok, row)
				}
			}
			return true
		})
	}
}
