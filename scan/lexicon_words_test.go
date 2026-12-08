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

// The words of a language's syntax are data too: the words families_syntax lists (the construction word, the
// block word, the implicit receiver, the lambda word) and the multi-character separators of references and
// member access must not be spelled by a string of the code that reads them.
func TestNoLanguageSyntaxWordsInTheCode(t *testing.T) {
	lx := lexicon.Default()
	words := map[string]string{}
	for fam, syn := range lx.FamiliesSyntax {
		for _, group := range []struct {
			row string
			ws  []string
		}{{"new_prefix", syn.NewPrefix}, {"new_member", syn.NewMember}, {"block_words", syn.BlockWords}, {"self_words", syn.SelfWords}, {"lambda_words", syn.LambdaWords}} {
			for _, w := range group.ws {
				words[w] = fam + "." + group.row
			}
		}
	}
	if len(words) < 6 {
		t.Fatalf("families_syntax yields %d words", len(words))
	}
	var files []string
	// the files of the W8 readers; the older lexical layer (structure.go) predates the rule and is not held to it
	files = []string{"../internal/lexis/chain.go", "../graph/calls_w8.go", "../graph/calls_dead.go", "../graph/calls_forward.go", "../graph/values_localbase.go",
		"../graph/values_table.go", "../graph/channels_w8.go", "../graph/routes_claims.go", "codeindex_routes_flow.go", "codeindex_routes_reach.go"}
	fset := token.NewFileSet()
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
			if row, bad := words[strings.TrimSpace(s)]; bad {
				t.Errorf("%s: the string %q is a word of families_syntax (%s): read it from the lexicon", fset.Position(lit.Pos()), s, row)
			}
			return true
		})
	}
}
