package addrname

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// The test of an address value, one for every origin a binding has (a deployment document, the
// repository's own configuration, a default in code): is the value an address of a service, and
// whom does it name.

var (
	templatePieceRe = regexp.MustCompile(`\{\{[^}]*\}\}|\$\{[^}]*\}`)
	hostPortRe      = regexp.MustCompile(`:(?:\d+|\$\{[^}]*\}|\{\{[^}]*\}\})$`)
	bareHostRe      = regexp.MustCompile(`^[A-Za-z0-9._-]+(?::\d+)?$`)
)

// BindingTarget reads a value bound to a variable. ok is false when the value is no address of a
// service: a plain word, a path, a number, a database or file URL, a loopback or wildcard host. target is
// the name of the unit or host it names ("" when the host is a template nothing fills in).
func BindingTarget(varName, value string) (target string, ok bool) {
	lx := lexicon.Default()
	v := strings.TrimSpace(strings.Trim(strings.TrimSpace(value), `"'`))
	if v == "" || strings.ContainsAny(templatePieceRe.ReplaceAllString(v, "X"), " \t\n") {
		return "", false
	}
	rest := v
	if i := strings.Index(v, "://"); i > 0 {
		if !lx.DeployWord("address_schemes", strings.ToLower(v[:i])) {
			return "", false
		}
		rest = v[i+3:]
	} else {
		if !lx.AddressVar(varName) || !bareHostRe.MatchString(templatePieceRe.ReplaceAllString(v, "x")) || strings.HasPrefix(v, "/") {
			return "", false
		}
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	rest = hostPortRe.ReplaceAllString(rest, "")
	host := strings.ToLower(strings.TrimSpace(rest))
	if host == "" || lx.DeployWord("loopback_hosts", host) || strings.Contains(host, "*") {
		return "", false // a wildcard is where a server listens, the address of nothing
	}
	return HostUnitName(host), true
}

// HostUnitName is the name of what a host stands for: the first label of a host inside the
// cluster (service.namespace.svc.cluster.local, service.namespace, name.zone.internal), the whole
// host otherwise. A name that still holds a template piece names nothing. The cluster-internal
// reading is InternalHostName's.
func HostUnitName(host string) string {
	if name, ok := InternalHostName(host); ok {
		return name
	}
	if InternalSuffix(host) != "" {
		return "" // nothing of the name is left, or a template piece is
	}
	if host == "" || strings.ContainsAny(host, "{$}") {
		return ""
	}
	return host
}

// EnvOfPath is the environment a deployment or environment file states by its path: the directory
// under one of env_dirs; the file's stem when the file stands in an env_dirs directory; a directory
// that is itself an environment name; else the one word of a file named for a kind of document
// (values-prod.yaml, compose.override.yml); else "base".
func EnvOfPath(p string) string {
	lx := lexicon.Default()
	segs := strings.Split(path.Dir(p), "/")
	for i, s := range segs {
		if lx.DeployWord("env_dirs", s) {
			if i+1 < len(segs) {
				return strings.ToLower(segs[i+1])
			}
			if w := fileStem(path.Base(p)); w != "" && len(strings.FieldsFunc(w, sepWord)) == 1 && !lx.DeployWord("env_ignore_words", w) {
				return envWord(lx, w)
			}
		}
	}
	for _, s := range segs {
		if lx.DeployWord("env_names", strings.ToLower(s)) {
			return envWord(lx, strings.ToLower(s))
		}
	}
	return envWordOfFile(path.Base(p))
}

func sepWord(r rune) bool { return r == '-' || r == '_' || r == '.' }

func envWord(lx *lexicon.Lexicon, w string) string {
	if r, ok := lx.DeployEnvForms.EnvWords[w]; ok {
		return r
	}
	return w
}

// fileStem is the file name without its extensions, lower case.
func fileStem(base string) string {
	stem := strings.ToLower(base)
	for _, ext := range []string{".yaml", ".yml", ".json", ".tfvars", ".tf", ".env"} {
		stem = strings.TrimSuffix(stem, ext)
	}
	return strings.TrimPrefix(stem, ".env.")
}

// envWordOfFile: the file name without its extensions, split at - _ . ; when it holds a word that
// names a kind of document (values, compose, kustomization) and exactly one other word, that word
// is the environment.
func envWordOfFile(base string) string {
	lx := lexicon.Default()
	words := strings.FieldsFunc(fileStem(base), sepWord)
	kind, other := 0, []string{}
	for _, w := range words {
		if lx.DeployWord("env_ignore_words", w) {
			kind++
		} else {
			other = append(other, w)
		}
	}
	if kind == 0 || len(other) != 1 {
		return "base"
	}
	return envWord(lx, other[0])
}

// EnvOfNamespace is the environment a namespace states about the object that lives in it: its last word (split at
// - _ .) when that word is an environment name of the lexicon (`marram-prod`: prod), spelled as EnvOfPath spells
// it. "" when the namespace states none (`kestrel`, `prod-eu`, a template that is not filled in). A caller asks it
// only when the path of the document states no environment: the path wins.
func EnvOfNamespace(ns string) string {
	lx := lexicon.Default()
	words := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(ns)), sepWord)
	if len(words) == 0 || strings.ContainsAny(ns, "{$}") {
		return ""
	}
	if last := words[len(words)-1]; lx.DeployWord("env_names", last) {
		return envWord(lx, last)
	}
	return ""
}

// NameWords splits a name at - _ . and lowers it: the words a unit, a table or a namespace is made of.
func NameWords(name string) []string {
	return strings.FieldsFunc(strings.ToLower(strings.TrimSpace(name)), sepWord)
}
