package graph

import (
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/addrname"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// A default is a binding without a call (W13b part 5, E). A default the code writes where it reads a name is a
// binding of origin "default" whether or not a call goes through it: a settings object that reads
// `BW_BILLING_URL` with the default `http://bw-billing-core:5001` and hands it to code no call fact goes through
// has the row all the same. The rows come from the statements of the repository's source files, in two steps that
// are told apart in the ledger:
//
//	E1   an assignment or initialiser whose text holds an address literal is given to the value resolver, as it
//	     resolves today. A value that is one environment read or one key read with a default is the row the call
//	     pass would have written (noteDefaultBinding): the name read, environment base, the line of the literal.
//	E1b  where E1 gives nothing, a statement (the lines of one assignment, or one line where the lexer gives no
//	     assignment) that holds exactly ONE read of a variable, as the reader pass collected it (ConfigHosts.EnvReads),
//	     and exactly ONE string literal that is an address for that name, is that literal the default of the read.
//	     Two reads or two such literals: the statement is asked again line by line (one setting a line), and where
//	     no line gives a pair either: nothing, and a ledger row (W13-BIND-DEFAULT-AMBIGUOUS). A name the code only
//	     spells counts as a read here when it is written the way environment variables are (no lower-case letter).
//
// The resolver is not extended for this, and no expression is read from source text: the statements are the lexer's,
// the reads the reader pass's. A value no step reaches is no row.

// stmtMiss is a statement that holds a read and an address literal and gives no row.
type stmtMiss struct {
	file   string
	line   int
	detail string
}

// stmtResult is what the statements of the repository's source files give; it is the same for every resolve of a
// config table, so it is worked out once.
type stmtResult struct {
	rows   []EnvBinding
	misses []stmtMiss
}

// stmtLit is a string literal of a statement that could be an address: one written with a scheme (url), or a word
// that is an address only by the name of the variable it stands beside.
type stmtLit struct {
	value string
	line  int
	off   int
	url   bool
}

// stmtSpan is the lines of one statement of a file: an assignment's, or the one line of text that is none.
type stmtSpan struct {
	from, to int
	assign   *lexis.Assign
}

// statementDefaults lists the defaults of the statements of every source file of the repository.
func (g *Graph) statementDefaults() *stmtResult {
	c := g.domainConfig
	if c == nil {
		return &stmtResult{}
	}
	if g.stmtFor == c && g.stmt != nil {
		return g.stmt
	}
	res := &stmtResult{}
	lx := lexicon.Default()
	reads := map[string][]EnvRead{}
	files := map[string]bool{}
	for _, r := range c.EnvReads {
		reads[r.File] = append(reads[r.File], r)
		files[r.File] = true
	}
	if c.Code != nil {
		for _, f := range c.Code.Files {
			files[f] = true
		}
	}
	sorted := make([]string, 0, len(files))
	for f := range files {
		if lx.ConfigDocument(f) || lx.InSkippedDir(f) || lx.IsTestPath(f) {
			continue // a test spells the addresses of its doubles: none of them is a default of the service
		}
		sorted = append(sorted, f)
	}
	sort.Strings(sorted)
	seen := map[string]bool{}
	for _, p := range sorted {
		g.fileStatements(p, reads[p], seen, res)
	}
	g.stmtFor, g.stmt = c, res
	return res
}

func (g *Graph) fileStatements(p string, reads []EnvRead, seen map[string]bool, res *stmtResult) {
	src, ok := g.readSourceForConfig(p)
	if !ok {
		return
	}
	// a file with no scheme in it and no read holds no default the statements can tell
	if !strings.Contains(src, "://") && len(reads) == 0 {
		return
	}
	f := g.codeFile(p)
	if f == nil || !f.Known() {
		if len(reads) == 0 {
			return
		}
		// a language no family lists: the fallback syntax still tells its literals and its lines
		if code, _ := lexicon.Default().SourceSkip([]byte(src)); code != "" {
			return
		}
		if f = lexis.ScanFallback(p, []byte(src), nil); f == nil || !f.Known() {
			return
		}
	}
	var lits []stmtLit
	for _, s := range f.Strs {
		if s.HasInterp() {
			continue
		}
		v := strings.TrimSpace(s.Value())
		if url := strings.Contains(v, "://"); v != "" && (url || couldBeAddress(v)) {
			lits = append(lits, stmtLit{value: v, line: s.Line, off: s.Off, url: url})
		}
	}
	if len(lits) == 0 {
		return
	}
	// statements: the assignments (one ends where the next begins), then every other line holding such a literal
	assigns := make([]*lexis.Assign, 0, len(f.Assigns))
	for i := range f.Assigns {
		assigns = append(assigns, &f.Assigns[i])
	}
	sort.SliceStable(assigns, func(i, j int) bool { return assigns[i].Line < assigns[j].Line })
	var spans []stmtSpan
	covered := map[int]bool{}
	for i, a := range assigns {
		if a.Kind == "member" && strings.TrimSpace(a.Expr) == "" {
			continue // a declared field: no value
		}
		end := a.EndLine
		if end < a.Line {
			end = a.Line
		}
		for j := i + 1; j < len(assigns); j++ {
			if assigns[j].Line > a.Line {
				if assigns[j].Line <= end {
					end = assigns[j].Line - 1
				}
				break
			}
		}
		spans = append(spans, stmtSpan{from: a.Line, to: end, assign: a})
		for l := a.Line; l <= end; l++ {
			covered[l] = true
		}
	}
	for _, l := range lits {
		if !covered[l.line] {
			spans = append(spans, stmtSpan{from: l.line, to: l.line})
			covered[l.line] = true
		}
	}
	sort.SliceStable(spans, func(i, j int) bool {
		if spans[i].from != spans[j].from {
			return spans[i].from < spans[j].from
		}
		return spans[i].to < spans[j].to
	})
	for _, sp := range spans {
		var in []stmtLit
		for _, l := range lits {
			if l.line >= sp.from && l.line <= sp.to {
				in = append(in, l)
			}
		}
		if len(in) == 0 {
			continue
		}
		if g.stmtResolve(p, f, sp, in, seen, res) {
			continue
		}
		g.stmtBeside(p, f, sp, in, reads, seen, res)
	}
}

// couldBeAddress says a literal may be an address for some name: a URL of a scheme the lexicon calls an address, or a
// word of a host. Whether it is one for the name that is read is decided with that name (addrname.BindingTarget).
func couldBeAddress(v string) bool {
	if _, ok := addrname.BindingTarget("address_url", v); ok {
		return true
	}
	return false
}

// stmtResolve is E1: the right side of an assignment, resolved. It reports whether it gave a row.
func (g *Graph) stmtResolve(p string, f *lexis.File, sp stmtSpan, lits []stmtLit, seen map[string]bool, res *stmtResult) bool {
	a := sp.assign
	if a == nil || a.Str >= 0 || strings.TrimSpace(a.Expr) == "" {
		return false
	}
	expr := a.Expr
	if sp.to < a.EndLine {
		// the assignment's text runs into the next statement: its own lines only
		end := a.ExprOff
		for l := a.Line; l <= sp.to && end < len(f.Src); {
			nl := strings.IndexByte(string(f.Src[end:]), '\n')
			if nl < 0 {
				end = len(f.Src)
				break
			}
			end += nl + 1
			l++
			if f.LineOf(end) > sp.to {
				break
			}
		}
		if a.ExprOff >= 0 && end > a.ExprOff && end <= len(f.Src) {
			expr = string(f.Src[a.ExprOff:end])
		}
	}
	expr = strings.TrimRight(expr, " \t\r\n,;")
	val := g.resolver().Resolve(p, expr, a.Line)
	if len(val.Parts) != 1 {
		return false
	}
	part := val.Parts[0]
	if (part.Kind != PartEnv && part.Kind != PartKey) || strings.TrimSpace(part.Text) == "" {
		return false
	}
	def := strings.TrimSpace(part.Default)
	if def == "" {
		// A helper the resolver followed to the name (`envOr("NAME", "http://..")`) hands the read back with no
		// default of its own: the one literal that is an address for that name, among the arguments the helper was
		// given, is the default it was passed.
		pick, ok, _ := defaultAfter(f, part.Text, sp.from, sp.to, lits)
		if !ok {
			return false
		}
		def = pick.value
	}
	if _, ok := addrname.BindingTarget(part.Text, def); !ok {
		return false
	}
	for _, l := range lits {
		if l.value != def {
			continue
		}
		return g.addStmtRow(p, f, part.Text, def, l.line, false, "value resolver", seen, res)
	}
	return false
}

// stmtBeside is E1b: the one read and the one address literal of a statement. A statement that reads several
// variables or holds several addresses (a table of settings written as one literal, one setting a line) is asked
// again line by line: a line with one read and one address is that read's default.
func (g *Graph) stmtBeside(p string, f *lexis.File, sp stmtSpan, lits []stmtLit, reads []EnvRead, seen map[string]bool, res *stmtResult) {
	var in []EnvRead
	for _, r := range reads {
		if r.Line < sp.from || r.Line > sp.to {
			continue
		}
		// A name the code only spells is taken for a read here when it is written the way environment variables
		// are. No document confirms it, and a lower-case word beside an address is as often the key of an option
		// (`base_uri`) as a variable.
		if r.Spelled && !envShaped(r.Name) {
			continue
		}
		in = append(in, r)
	}
	name, addr, miss := besidePair(f, in, lits, sp.from, sp.to)
	if name != "" {
		g.addStmtRow(p, f, name, addr.value, addr.line, true, "read and address of one statement", seen, res)
		return
	}
	if miss == "" {
		return
	}
	got := false
	for l := sp.from; l <= sp.to && sp.to > sp.from; l++ {
		var rl []EnvRead
		for _, r := range in {
			if r.Line == l {
				rl = append(rl, r)
			}
		}
		if n, a, _ := besidePair(f, rl, lits, l, l); n != "" {
			g.addStmtRow(p, f, n, a.value, a.line, true, "read and address of one line", seen, res)
			got = true
		}
	}
	if !got {
		res.misses = append(res.misses, stmtMiss{file: p, line: sp.from, detail: miss})
	}
}

// besidePair pairs the reads and the literals of the lines from..to (one statement, or one line of it): the name and
// the literal when exactly one variable is read there and exactly one literal is its default (defaultAfter). miss
// says why there is no pair although an address stands beside a read (several variables, several addresses); ""
// when there is simply nothing to pair.
func besidePair(f *lexis.File, in []EnvRead, lits []stmtLit, from, to int) (name string, addr stmtLit, miss string) {
	if len(in) == 0 {
		return "", stmtLit{}, ""
	}
	names := map[string]bool{}
	for _, r := range in {
		names[r.Name] = true
	}
	if len(names) > 1 {
		for _, l := range lits {
			if l.line < from || l.line > to || names[l.value] {
				continue
			}
			for _, r := range in {
				if _, ok := addrname.BindingTarget(r.Name, l.value); ok {
					return "", stmtLit{}, "the statement reads several variables: a default beside them cannot be told from the names alone"
				}
			}
		}
		return "", stmtLit{}, ""
	}
	pick, ok, several := defaultAfter(f, in[0].Name, from, to, lits)
	switch {
	case ok:
		return in[0].Name, pick, ""
	case several:
		return "", stmtLit{}, "the statement holds several addresses beside the read of " + in[0].Name
	}
	return "", stmtLit{}, ""
}

// defaultAfter picks the literal that is the default of the read of name in the lines from..to of f. It stands
// after the first mention of the name: the key or label a setting is kept under is written before its read, the
// value the read falls back to after it. A literal written with a scheme is an address by itself, a bare word only
// by the name of the variable: where a literal with a scheme follows the read, the words beside it are not asked
// (so a loopback or a database address is never replaced by the word next to it). ok: exactly one literal is left
// and it is an address for the name. several: more than one is left and some of them are addresses.
func defaultAfter(f *lexis.File, name string, from, to int, lits []stmtLit) (pick stmtLit, ok, several bool) {
	at := -1
	for l := from; l <= to && at < 0; l++ {
		a, b := f.LineStartOffset(l), f.LineEnd(l)
		if a < 0 || b > len(f.Src) || a > b {
			break
		}
		if i := strings.Index(string(f.Src[a:b]), name); i >= 0 {
			at = a + i
		}
	}
	var urls, words []stmtLit
	for _, l := range lits {
		if l.line < from || l.line > to || l.value == name || l.off < at {
			continue
		}
		if l.url {
			urls = append(urls, l)
		} else {
			words = append(words, l)
		}
	}
	left := urls
	if len(left) == 0 {
		left = words
	}
	n := 0
	for _, l := range left {
		if _, isAddr := addrname.BindingTarget(name, l.value); isAddr {
			if n == 0 {
				pick = l
			}
			n++
		}
	}
	return pick, len(left) == 1 && n == 1, len(left) > 1 && n > 0
}

// envShaped says a name is written the way environment variables are: no lower-case letter.
func envShaped(name string) bool { return name == strings.ToUpper(name) }

// addStmtRow records a default once per (name, file, line).
func (g *Graph) addStmtRow(p string, f *lexis.File, name, value string, line int, beside bool, how string, seen map[string]bool, res *stmtResult) bool {
	k := name + "\x00" + p + "\x00" + itoa(line)
	if seen[k] {
		return true
	}
	seen[k] = true
	text := strings.TrimSpace(f.LineText(line))
	if len(text) > 300 {
		text = strings.TrimSpace(text[:300])
	}
	res.rows = append(res.rows, EnvBinding{Var: name, Value: value, Site: PrefixSite{File: p, Line: line, Text: text}, Env: "base",
		Origin: BindOriginDefault, Beside: beside, Reader: how + " at " + p + ":" + itoa(line)})
	return true
}
