package scan

import (
	"path"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// The code index: one pass of internal/lexis over every source file of the
// repository, keeping only the compact tables the value resolver follows
// across files (graph.CodeIndex): definitions outside function bodies, string
// constants, functions with their parameters, imports, and the call sites of
// every name a function or type of the repository declares. It knows no
// language and no framework; the family of a file and the words of its syntax
// are the lexicon's.

// codeIndexFamilies are the families whose files hold code.
var codeIndexFamilies = map[string]bool{"clike": true, "dollar": true, "csharp": true, "rust": true, "php": true, "python": true, "ruby": true, "elixir": true}

// isCodeIndexed says a file belongs to the index: source code, not a test, not
// a vendored, built or declaration-only file.
func isCodeIndexed(p string) bool {
	lx := lexicon.Default()
	if !codeIndexFamilies[lx.FamilyOf(p)] || lx.IsTestPath(p) {
		return false
	}
	lower := strings.ToLower(p)
	if strings.HasSuffix(lower, ".d.ts") || strings.HasSuffix(lower, ".min.js") || path.Ext(lower) == ".h" {
		return false
	}
	for _, skip := range []string{"node_modules/", "vendor/", "/target/", "/build/", "/dist/", "/.next/", "/venv/", "/.venv/", "/site-packages/", "/bin/", "/obj/"} {
		if strings.Contains("/"+lower, skip) {
			return false
		}
	}
	return true
}

// buildCodeIndex reads the files (repo-relative, sorted) under root.
func buildCodeIndex(root string, files []string) *graph.CodeIndex {
	x := &graph.CodeIndex{}
	types := graph.NewIndexTypes()
	for _, p := range files {
		if !isCodeIndexed(p) {
			continue
		}
		raw, ok := readSmall(root, p)
		if !ok {
			continue
		}
		x.AddFile(lexis.Scan(p, raw, nil), types)
	}
	x.Finish(types)
	return x
}
