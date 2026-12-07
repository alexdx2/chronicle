package graph

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

var (
	targetHeadRe  = regexp.MustCompile(`^(?:this\.|self\.|@)?[A-Za-z_$][\w$]*(?:(?:\.|::|->)[A-Za-z_$][\w$]*)*$`)
	targetQuoteRe = regexp.MustCompile("[\"'`]")
)

// ResolveTarget reads the address a model wrote for a call, in the context of
// the file that makes it. The model writes either a plain address
// ("https://host/x", "NAME_URL/x/{id}"), a template in the source's own spelling
// (`${config.pricingUrl}/v1/quotes/${quoteId}`, "#{base}/x"), an expression
// (`base + "/x/" + id`) or a name followed by a path (`props.bookingUrl/x`).
// The value is what the code says the pieces are.
func (r *Resolver) ResolveTarget(file, raw string, line int) Value {
	s := strings.TrimSpace(raw)
	if line <= 0 {
		line = r.locateLine(file, s)
	}
	c := r.ctxAt(file, line)
	switch {
	case strings.Contains(s, "${"):
		return r.resolveIn(c, "`"+strings.ReplaceAll(s, "`", "")+"`", "x.ts")
	case strings.Contains(s, "#{"):
		return r.resolveIn(c, `"`+strings.ReplaceAll(s, `"`, "")+`"`, "x.rb")
	case targetQuoteRe.MatchString(s) || hasTopLevelPlus(s):
		return r.resolveIn(c, s, file)
	}
	if strings.Contains(s, "://") {
		return litValue(s)
	}
	head, rest := s, ""
	if i := strings.IndexAny(s, "/?"); i >= 0 {
		head, rest = s[:i], s[i:]
	}
	if targetHeadRe.MatchString(head) {
		names := strings.FieldsFunc(strings.NewReplacer("::", ".", "->", ".").Replace(head), func(r rune) bool { return r == '.' })
		v := r.lookupChain(c, names)
		if v.Bound() {
			out := appendValue(v, litValue(rest))
			out.Notes = append(out.Notes, r.notes...)
			r.notes = nil
			return out
		}
		r.notes = nil
	}
	return litValue(s)
}

func hasTopLevelPlus(s string) bool {
	return strings.Contains(s, " + ") || strings.Contains(s, "+\"") || strings.Contains(s, "+'")
}

// codeCacheBudget bounds the estimated bytes of lexical model codeFile keeps (codeCacheCostFactor per source byte).
const (
	codeCacheBudget     = 768 << 20
	codeCacheCostFactor = 14
)

// codeFile is the lexical model of a repository file, read once per resolve.
func (g *Graph) codeFile(filePath string) *lexis.File {
	if f, ok := g.codeCache[filePath]; ok {
		return f
	}
	var f *lexis.File
	if src, ok := g.readSourceForConfig(filePath); ok {
		// a bundle or an oversize file is not lexed here either (the config pass wrote its ledger row)
		if code, _ := lexicon.Default().SourceSkip([]byte(src)); code == "" {
			f = lexis.Scan(filePath, []byte(src), nil)
		}
	}
	if g.codeCache == nil {
		g.codeCache = map[string]*lexis.File{}
	}
	g.codeCache[filePath] = f
	if f != nil {
		// the cache is bounded by an estimate of the memory the lexical models hold: the oldest go first
		g.codeCacheOrder = append(g.codeCacheOrder, filePath)
		g.codeCacheBytes += len(f.Src) * codeCacheCostFactor
		for g.codeCacheBytes > codeCacheBudget && len(g.codeCacheOrder) > 1 {
			old := g.codeCacheOrder[0]
			g.codeCacheOrder = g.codeCacheOrder[1:]
			if of := g.codeCache[old]; of != nil {
				g.codeCacheBytes -= len(of.Src) * codeCacheCostFactor
			}
			delete(g.codeCache, old)
		}
	}
	return f
}

// resolver is the value resolver of the domain being resolved.
func (g *Graph) resolver() *Resolver {
	if g.valRes == nil {
		g.valRes = &Resolver{Load: g.codeFile, Cfg: g.domainConfig}
		if g.domainConfig != nil {
			g.valRes.Index = g.domainConfig.Code
		}
	}
	return g.valRes
}

var targetPieceRe = regexp.MustCompile(`\$\{[^}]*\}|#\{[^}]*\}|\{[^}]*\}`)

// locateLine finds the line of the call a model wrote a target for: the first
// string literal of the file that holds every literal run of the target in
// order. 0 when none does; the scope of the file then stands.
func (r *Resolver) locateLine(file, target string) int {
	if r.Load == nil {
		return 0
	}
	f := r.Load(file)
	if f == nil {
		return 0
	}
	var runs []string
	for _, run := range targetPieceRe.Split(target, -1) {
		if len(strings.Trim(run, "/ ")) >= 3 {
			runs = append(runs, run)
		}
	}
	if len(runs) == 0 {
		return 0
	}
	for _, s := range f.Strs {
		text := string(f.Src[s.Off:s.End])
		pos := 0
		ok := true
		for _, run := range runs {
			i := strings.Index(text[pos:], run)
			if i < 0 {
				ok = false
				break
			}
			pos += i + len(run)
		}
		if ok {
			return s.Line
		}
	}
	return 0
}
