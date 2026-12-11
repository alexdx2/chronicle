package addrname

import (
	"path"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// EnvOfOwnFile is the environment a file of the repository's own states (W13b Amendment 4): the
// environment of a configuration document, never of source code and never of the type of a file.
//
//   - A source file states none: "base". An extension is not an environment.
//   - A document: the words of its file name, split at . - _ without the last piece when that piece is
//     the type of the file (prod.toml: prod; appsettings.Production.json: appsettings, production). The
//     environment-file form the lexicon knows by prefix (.env.production) has the piece after the prefix
//     as a word; .env alone has none. Exactly one word that is an environment name of the lexicon
//     (env_names, spelled through env_words and env_aliases: production is prod) is the environment.
//   - No such word: the nearest directory of the path that is an environment name; then what EnvOfPath
//     gives (a directory under env_dirs, a kind word and one other word); else "base".
//   - Two different environment names in one file name: "base", and note says so (the caller writes the
//     ledger row), never a guess.
func EnvOfOwnFile(p string) (env, note string) {
	lx := lexicon.Default()
	p = strings.ReplaceAll(p, "\\", "/")
	if !lx.ConfigDocument(p) {
		return "base", ""
	}
	found := map[string]bool{}
	for _, w := range ownFileWords(lx, path.Base(p)) {
		if lx.DeployWord("env_names", w) {
			found[ownEnvSpelling(lx, w)] = true
		}
	}
	switch len(found) {
	case 1:
		for e := range found {
			return e, ""
		}
	case 0:
	default:
		names := make([]string, 0, len(found))
		for e := range found {
			names = append(names, e)
		}
		sort.Strings(names)
		return "base", "the file name holds two environment names (" + strings.Join(names, ", ") + ")"
	}
	segs := strings.Split(path.Dir(p), "/")
	for i := len(segs) - 1; i >= 0; i-- {
		if s := strings.ToLower(segs[i]); lx.DeployWord("env_names", s) {
			return ownEnvSpelling(lx, s), ""
		}
	}
	return EnvOfPath(p), ""
}

// ownFileWords are the words of a document's file name that can state an environment.
func ownFileWords(lx *lexicon.Lexicon, base string) []string {
	low := strings.ToLower(base)
	stem := ""
	prefixed := false
	for _, pre := range lx.DeployEnvForms.EnvFilePrefixes {
		if strings.HasPrefix(low, pre) {
			stem, prefixed = low[len(pre):], true
			break
		}
	}
	if !prefixed {
		stem = strings.TrimSuffix(low, path.Ext(low))
	}
	return strings.FieldsFunc(stem, sepWord)
}

// ownEnvSpelling is the one spelling an own file's environment word has.
func ownEnvSpelling(lx *lexicon.Lexicon, w string) string {
	if r, ok := lx.DeployEnvForms.EnvWords[w]; ok {
		w = r
	}
	if r, ok := lx.DeployEnvForms.EnvAliases[w]; ok {
		return r
	}
	return w
}

// ExampleFile says a file name says the file is an example or a template (a lexicon row): such a file
// is never read as configuration.
func ExampleFile(p string) bool {
	lx := lexicon.Default()
	base := strings.ToLower(path.Base(strings.ReplaceAll(p, "\\", "/")))
	for _, w := range strings.FieldsFunc(base, sepWord) {
		if lx.DeployWord("example_words", w) {
			return true
		}
	}
	return false
}
