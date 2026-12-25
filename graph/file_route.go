package graph

import (
	"path"
	"regexp"
	"strings"
	"sync"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// FileRoute is the path a file serves by where it lies (lexicon
// filesystem_routes): app/orders/[id]/route.ts serves /orders/{id}.
func FileRoute(file string) (string, bool) {
	lx := lexicon.Default()
	for _, row := range lx.Routes.FilesystemRoutes {
		if !routeGlobRe(row.Glob).MatchString(file) {
			continue
		}
		if p, ok := fsPath(file, row.Strip, lx.Routes.PathParamSyntax); ok {
			return p, true
		}
	}
	return "", false
}

var routeGlobs sync.Map // glob -> *regexp.Regexp

func routeGlobRe(glob string) *regexp.Regexp {
	if re, ok := routeGlobs.Load(glob); ok {
		return re.(*regexp.Regexp)
	}
	re := globRe(glob)
	routeGlobs.Store(glob, re)
	return re
}

func globRe(glob string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		switch c := glob[i]; {
		case c == '*' && i+1 < len(glob) && glob[i+1] == '*':
			if i+2 < len(glob) && glob[i+2] == '/' {
				b.WriteString("(?:.*/)?")
				i += 2
			} else {
				b.WriteString(".*")
				i++
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '{':
			j := strings.IndexByte(glob[i:], '}')
			if j < 0 {
				b.WriteString(`\{`)
				continue
			}
			alts := strings.Split(glob[i+1:i+j], ",")
			for k := range alts {
				alts[k] = regexp.QuoteMeta(alts[k])
			}
			b.WriteString("(?:" + strings.Join(alts, "|") + ")")
			i += j
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// fsPath turns the place of a file into a route path.
func fsPath(file, strip string, ps lexicon.ParamSyntax) (string, bool) {
	dir := path.Dir(file)
	segs := strings.Split(dir, "/")
	st := strings.Split(strip, "/")
	at := -1
	for i := 0; i+len(st) <= len(segs); i++ {
		if strings.Join(segs[i:i+len(st)], "/") == strip {
			at = i + len(st)
		}
	}
	if at < 0 {
		return "", false
	}
	var out []string
	for _, s := range segs[at:] {
		switch {
		case ps.GroupOpen != "" && strings.HasPrefix(s, ps.GroupOpen) && strings.HasSuffix(s, ps.GroupClose):
			continue
		case ps.Open != "" && strings.HasPrefix(s, ps.Open) && strings.HasSuffix(s, ps.Close):
			name := strings.TrimSuffix(strings.TrimPrefix(s, ps.Open), ps.Close)
			name = strings.TrimPrefix(name, ps.Rest)
			out = append(out, "{"+name+"}")
		default:
			out = append(out, s)
		}
	}
	return "/" + strings.Join(out, "/"), true
}
