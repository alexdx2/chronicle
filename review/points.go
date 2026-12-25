package review

import (
	"encoding/json"
	"maps"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/gitdiff"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/manifestkind"
	"github.com/alexdx2/chronicle-core/snapshot"
)

// A Point is one thing the merge request does that is visible outside the code
// it touches: an endpoint, an event, a stored field, a call that leaves the
// repository. It is what a reviewer reads; imports between files, re-read
// facts and unchanged neighbours never become one.
type Point struct {
	Kind   PointKind
	Action PointAction
	// Name is the thing itself as code names it: "GET /orders/:id",
	// "orders.created", "Order.status".
	Name string
	// Was is the earlier value of a changed thing (a field's type), Now the new one.
	Was, Now string
	// At is where the change stands: at head for an addition or a change, at
	// base for a removal.
	At Place
	// Repo is the repository on the other side of a call, "" when none serves
	// it; for an export, the package.
	Repo string
	// Guess marks Repo as a repository that has an endpoint of this name while
	// nothing in the call says it is the one addressed.
	Guess bool
	// Host is the address the call states, or the name it is read from.
	Host string
	// Users are the places that use a removed or changed thing.
	Users []Place
	// Via is the changed file a handler reaches when its own lines did not change.
	Via string
	// Count is the number of parts of a composite (fields of a new model).
	Count int
}

type PointKind string

const (
	PointEndpoint PointKind = "endpoint" // served by this repository
	PointCall     PointKind = "call"     // sent by this repository to an endpoint
	PointSystem   PointKind = "system"   // an outside system this repository talks to
	PointPublish  PointKind = "publish"
	PointConsume  PointKind = "consume"
	PointModel    PointKind = "model"
	PointField    PointKind = "field"
	PointExport   PointKind = "export" // a symbol of a published package
)

type PointAction string

const (
	ActionAdded   PointAction = "added"
	ActionRemoved PointAction = "removed"
	// ActionChanged: a field has another type.
	ActionChanged PointAction = "changed"
	// ActionBehind: the endpoint is the same, the code behind it changed.
	ActionBehind PointAction = "behind"
)

// Place is a line of code. Repo is "" for the reviewed repository; Service is
// then the other service of it the code belongs to, "" for the same one.
type Place struct {
	Repo    string
	Service string
	File    string
	Line    int
}

// Breaks says the change leaves a known user without what it uses.
func (p Point) Breaks() bool { return p.Action == ActionRemoved && len(p.Users) > 0 }

// PointInput is everything Points are computed from.
type PointInput struct {
	Base, Head *snapshot.Snapshot
	Changed    []gitdiff.ChangedFile
	Hunks      []gitdiff.FileHunks
	// BaseX and HeadX are the uses across the repository border on both
	// sides, nil when the querier knows one repository.
	BaseX, HeadX *Crossings
	// Words says which of the given names stand as whole words in the files
	// under path at the base or the head revision; nil leaves package exports out.
	Words func(atHead bool, path string, names []string) map[string]bool
	// Text is a changed file as the base or the head revision has it, "" when
	// it has none.
	Text func(atHead bool, path string) string
	// Service names the service of the head graph a node belongs to, "" when
	// none owns it; nil when services are not told apart.
	Service func(nodeKey string) string
}

// PointsOf lists what the diff changes at the borders of the code. A fact
// counts only when the line that states it is a line of the diff: a graph also
// changes because a file was read again, and that is not this merge request.
func PointsOf(in PointInput) []Point {
	if in.Base == nil || in.Head == nil {
		return nil
	}
	d := newDiffLines(in.Changed, in.Hunks)
	b, h := indexSide(in.Base, nil), indexSide(in.Head, d.gone)
	h.service = in.Service
	var out []Point
	out = append(out, endpointPoints(b, h, d, in.BaseX, in.HeadX)...)
	out = append(out, exportPoints(b, d, in)...)
	out = append(out, callPoints(b, h, d, in.BaseX, in.HeadX)...)
	out = append(out, systemPoints(b, h, d)...)
	out = append(out, eventPoints(b, h, d, in.BaseX, in.HeadX)...)
	out = append(out, dataPoints(b, h, d, textLines(in.Text))...)
	return onePerPlace(out)
}

// onePerPlace joins points that say one thing of one place: a graph can hold
// what a line states under two domains.
func onePerPlace(ps []Point) []Point {
	type id struct {
		kind   PointKind
		action PointAction
		name   string
		repo   string
		at     Place
	}
	at := map[id]int{}
	var out []Point
	for _, p := range ps {
		k := id{p.Kind, p.Action, p.Name, p.Repo, p.At}
		i, twice := at[k]
		if !twice {
			at[k] = len(out)
			out = append(out, p)
			continue
		}
		for _, u := range p.Users {
			if !slices.Contains(out[i].Users, u) {
				out[i].Users = append(out[i].Users, u)
			}
		}
	}
	return out
}

// --- the lines of the diff ----------------------------------------------------

type diffLines struct {
	head, base map[string]string // changed paths by side, with the git status
	hunks      map[string][]gitdiff.Hunk
	oldHunks   map[string][]gitdiff.Hunk
	added      map[string][]gitdiff.Line // head-side path -> lines written
	removed    map[string][]gitdiff.Line // base-side path -> lines taken away
	renames    []gitdiff.ChangedFile
}

func newDiffLines(changed []gitdiff.ChangedFile, hunks []gitdiff.FileHunks) diffLines {
	d := diffLines{
		head: map[string]string{}, base: map[string]string{},
		hunks: map[string][]gitdiff.Hunk{}, oldHunks: map[string][]gitdiff.Hunk{},
		added: map[string][]gitdiff.Line{}, removed: map[string][]gitdiff.Line{},
	}
	for _, c := range changed {
		old := c.OldPath
		if old == "" {
			old = c.Path
		} else {
			d.renames = append(d.renames, c)
		}
		if c.Status != "D" {
			d.head[c.Path] = c.Status
		}
		if c.Status != "A" {
			d.base[old] = c.Status
		}
	}
	for _, f := range hunks {
		old := f.OldPath
		if old == "" {
			old = f.Path
		}
		d.hunks[f.Path], d.added[f.Path] = f.Hunks, f.Added
		d.oldHunks[old], d.removed[old] = f.Hunks, f.Removed
	}
	return d
}

// gone: the diff deleted the file, whatever a graph still says of it.
func (d diffLines) gone(file string) bool { return d.base[file] == "D" }

// wrote finds the fact among the lines the diff wrote: by the cited line, or,
// for a row that cites none, by one of its words on a written line. A file the
// diff created was written whole.
func (d diffLines) wrote(s site, words ...string) (Place, bool) {
	st, ok := d.head[s.File]
	if !ok {
		return Place{}, false
	}
	if s.Line > 0 {
		if st == "A" {
			return s.Place, true
		}
		for _, h := range d.hunks[s.File] {
			if h.NewLines > 0 && s.Line < h.NewStart+h.NewLines && s.end >= h.NewStart {
				return s.Place, true
			}
		}
		return Place{}, false
	}
	return named(s.File, d.added[s.File], st == "A", words)
}

// dropped is wrote for the lines the diff took away.
func (d diffLines) dropped(s site, words ...string) (Place, bool) {
	st, ok := d.base[s.File]
	if !ok {
		return Place{}, false
	}
	if s.Line > 0 {
		if st == "D" {
			return s.Place, true
		}
		for _, h := range d.oldHunks[s.File] {
			if h.OldLines > 0 && s.Line < h.OldStart+h.OldLines && s.end >= h.OldStart {
				return s.Place, true
			}
		}
		return Place{}, false
	}
	return named(s.File, d.removed[s.File], st == "D", words)
}

// named finds the lines that hold one of the words. The line is told when it is
// the only one, or the only one that far to the left: what a name declares
// stands before what uses it. whole says the file itself came or went.
func named(file string, lines []gitdiff.Line, whole bool, words []string) (Place, bool) {
	p, held, left, n := Place{File: file}, false, 0, 0
	for _, l := range lines {
		if commentLine(l.Text) || !slices.ContainsFunc(words, func(w string) bool { return hasWord(l.Text, w) }) {
			continue
		}
		indent := len(l.Text) - len(strings.TrimLeft(l.Text, " \t"))
		switch {
		case !held || indent < left:
			held, left, n, p.Line = true, indent, 1, l.N
		case indent == left:
			n++
		}
	}
	if n != 1 {
		p.Line = 0
	}
	return p, whole || held
}

// hasWord reports whether w stands in text as a whole identifier.
func hasWord(text, w string) bool {
	if w == "" {
		return false
	}
	ident := func(c byte) bool {
		return c == '_' || c == '$' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
	}
	for i := 0; ; {
		j := strings.Index(text[i:], w)
		if j < 0 {
			return false
		}
		from, to := i+j, i+j+len(w)
		if (from == 0 || !ident(text[from-1]) || !ident(w[0])) && (to == len(text) || !ident(text[to]) || !ident(w[len(w)-1])) {
			return true
		}
		i = from + 1
	}
}

// tookAway: only readings of an earlier content state the fact at head, and the
// diff took the lines that hold its word without writing one.
func (d diffLines) tookAway(sites []site, word string) bool {
	for _, s := range sites {
		if !s.stale {
			return false
		}
		if _, gone := named(s.File, d.removed[d.twin(s.File, true)], false, []string{word}); !gone {
			return false
		}
		if _, back := named(s.File, d.added[d.twin(s.File, false)], false, []string{word}); back {
			return false
		}
	}
	return len(sites) > 0
}

// statementLines is how far below its first line a call may still state its address.
const statementLines = 8

// wroteCall is wrote for a call, whose address may stand below the cited line.
func (d diffLines) wroteCall(s site, words ...string) (Place, bool) {
	if p, ok := d.wrote(s, words...); ok || s.Line == 0 {
		return p, ok
	}
	return s.Place, below(d.added[s.File], s.end, words)
}

// droppedCall is dropped for a call.
func (d diffLines) droppedCall(s site, words ...string) (Place, bool) {
	if p, ok := d.dropped(s, words...); ok || s.Line == 0 {
		return p, ok
	}
	return s.Place, below(d.removed[s.File], s.end, words)
}

func below(lines []gitdiff.Line, from int, words []string) bool {
	for _, l := range lines {
		if l.N <= from || l.N > from+statementLines || commentLine(l.Text) {
			continue
		}
		for _, w := range words {
			if hasWord(l.Text, w) {
				return true
			}
		}
	}
	return false
}

// movedRoute: the file's place states its route, and the diff moved the file
// to where it states another one. No line of it has to change for that.
func (d diffLines) movedRoute(file string, atHead bool) bool {
	twin := d.twin(file, atHead)
	if twin == file {
		return false
	}
	here, ok := graph.FileRoute(file)
	there, still := graph.FileRoute(twin)
	return ok && (!still || wireName("GET "+here) != wireName("GET "+there))
}

// changed: the content of a head-side file is not what it was.
func (d diffLines) changed(file string) bool {
	return d.head[file] == "A" || len(d.hunks[file]) > 0
}

// reworded: the hunk that holds the line of p (a line of the head when atHead)
// has the word on its other side too, outside a comment. Such a line was
// edited, so what it states is neither new nor gone. A statement may go on for
// more lines below its first.
func (d diffLines) reworded(p Place, atHead bool, more int, words ...string) bool {
	if p.Line == 0 {
		return false
	}
	hunks, other := d.oldHunks[p.File], d.added[d.twin(p.File, false)]
	if atHead {
		hunks, other = d.hunks[p.File], d.removed[d.twin(p.File, true)]
	}
	for _, h := range hunks {
		start, n, from, count := h.OldStart, h.OldLines, h.NewStart, h.NewLines
		if atHead {
			start, n, from, count = h.NewStart, h.NewLines, h.OldStart, h.OldLines
		}
		if n == 0 || count == 0 || p.Line+more < start || p.Line >= start+n {
			continue
		}
		for _, l := range other {
			if l.N >= from && l.N < from+count && !commentLine(l.Text) && slices.ContainsFunc(words, func(w string) bool { return hasWord(l.Text, w) }) {
				return true
			}
		}
	}
	return false
}

// unread: the other side's graph states nothing of this path in the file while
// the line that states name was only edited. That graph missed it: what the
// code had before is not new, and what it still has is not gone.
func (d diffLines) unread(p Place, atHead bool, name string, more int, known []string) bool {
	word := pathWords(name)[0]
	for _, k := range known {
		if pathWords(k)[0] == word {
			return false
		}
	}
	hunks := d.oldHunks[p.File]
	if atHead {
		hunks = d.hunks[p.File]
	}
	for _, h := range hunks { // the line itself is in the diff: the lines below it say nothing more
		start, n := h.OldStart, h.OldLines
		if atHead {
			start, n = h.NewStart, h.NewLines
		}
		if p.Line >= start && p.Line < start+n {
			more = 0
		}
	}
	return d.reworded(p, atHead, more, pathMarks(name)...)
}

var calleeRe = regexp.MustCompile(`([A-Za-z_$][\w$]*)\s*\(`)

// callee is the function a line calls first, "" when it calls none.
func callee(text string) string {
	for _, m := range calleeRe.FindAllStringSubmatch(text, -1) {
		switch m[1] {
		case "if", "for", "while", "switch", "return", "await", "catch", "function":
			continue
		}
		return m[1]
	}
	return ""
}

// unreadChannel is unread for an event. known are the channels the other
// side's graph states in the file. The line may name its channel by a
// constant: when that graph states no channel there at all and the edited line
// still calls the same function, the graph did not read it.
func (d diffLines) unreadChannel(p Place, atHead bool, name string, known []string) bool {
	if slices.Contains(known, name) {
		return false
	}
	words := []string{name}
	if len(known) == 0 {
		lines := d.removed[p.File]
		if atHead {
			lines = d.added[p.File]
		}
		for _, l := range lines {
			if l.N == p.Line {
				if c := callee(l.Text); c != "" {
					words = append(words, c)
				}
			}
		}
	}
	return d.reworded(p, atHead, 0, words...)
}

// twin is the path of a changed file on the other side of the diff.
func (d diffLines) twin(file string, atHead bool) string {
	for _, r := range d.renames {
		if atHead && r.Path == file {
			return r.OldPath
		}
		if !atHead && r.OldPath == file {
			return r.Path
		}
	}
	return file
}

// commentLine: the line holds nothing but a comment.
func commentLine(text string) bool {
	text = strings.TrimSpace(text)
	for _, mark := range []string{"//", "/*", "*", "#", "--"} {
		if strings.HasPrefix(text, mark) {
			return true
		}
	}
	return false
}

// touched: the diff changed something between the head-side lines from..to; a
// pure deletion between two of them counts.
func (d diffLines) touched(file string, from, to int) bool {
	for _, h := range d.hunks[file] {
		if h.NewLines == 0 {
			if h.NewStart >= from && h.NewStart < to {
				return true
			}
			continue
		}
		if from < h.NewStart+h.NewLines && to >= h.NewStart {
			return true
		}
	}
	return false
}

// --- one side of the comparison -----------------------------------------------

type sideIndex struct {
	nodes  map[string]*snapshot.Node
	edges  map[string][]*snapshot.Edge // live edges by type
	intoBy map[string]map[string][]*snapshot.Edge
	gone   func(file string) bool // files this side no longer has, nil for none
	// service names the service that owns a node, see PointInput.Service.
	service func(nodeKey string) string
}

func indexSide(s *snapshot.Snapshot, gone func(string) bool) *sideIndex {
	x := &sideIndex{nodes: make(map[string]*snapshot.Node, len(s.Nodes)), edges: map[string][]*snapshot.Edge{}, intoBy: map[string]map[string][]*snapshot.Edge{}, gone: gone}
	for i := range s.Nodes {
		x.nodes[s.Nodes[i].ID] = &s.Nodes[i]
	}
	for i := range s.Edges {
		e := &s.Edges[i]
		if !e.Active {
			continue
		}
		x.edges[e.Type] = append(x.edges[e.Type], e)
		if x.intoBy[e.Type] == nil {
			x.intoBy[e.Type] = map[string][]*snapshot.Edge{}
		}
		x.intoBy[e.Type][e.To] = append(x.intoBy[e.Type][e.To], e)
	}
	return x
}

// site is a fact's place with the last line of the citation.
type site struct {
	Place
	end   int
	stale bool // of a reading of an earlier content of the file
}

// sites lists where the evidence rows that still stand cite their fact, the
// rows of a current reading first. A stale row stands: its file was changed
// and not read again yet, and nothing said the fact is gone. stands is false
// when every file that stated the fact was deleted, whatever the graph says.
func (x *sideIndex) sites(rows ...[]snapshot.Evidence) (out []site, stands bool) {
	var live, stale []site
	seen := map[site]bool{}
	cited := 0
	for _, ev := range rows {
		for _, e := range ev {
			if e.File == "" || e.Polarity == "negative" {
				continue
			}
			from, to, _, _ := snapshot.ParseRange(e.Range)
			s := site{Place: Place{File: e.File, Line: from}, end: to}
			if seen[s] {
				continue
			}
			list := &live
			switch e.Status {
			case "", "valid", "revalidated":
				seen[s] = true
			case "stale":
				seen[s] = true
				list, s.stale = &stale, true
			default:
				continue
			}
			cited++
			if x.gone == nil || !x.gone(e.File) {
				*list = append(*list, s)
			}
		}
	}
	for _, l := range [][]site{live, stale} {
		sort.SliceStable(l, func(i, j int) bool { // a cited line says more than a file
			if (l[i].Line > 0) != (l[j].Line > 0) {
				return l[i].Line > 0
			}
			if l[i].File != l[j].File {
				return l[i].File < l[j].File
			}
			return l[i].Line < l[j].Line
		})
	}
	out = append(live, stale...)
	return out, cited == 0 || len(out) > 0
}

func firstSite(sites []site, find func(site, ...string) (Place, bool), words ...string) (Place, bool) {
	cited := map[string]bool{}
	for _, s := range sites {
		if s.Line > 0 {
			cited[s.File] = true
		}
	}
	for _, s := range sites {
		if s.Line == 0 && cited[s.File] {
			continue // another row of the same fact names the line
		}
		if p, ok := find(s, words...); ok {
			return p, true
		}
	}
	return Place{}, false
}

// stated is a thing with the places that state it.
type stated struct {
	name  string
	keys  []string // node keys, one per domain that states it
	by    []string // keys of the code that states it
	sites []site
}

// --- endpoints ----------------------------------------------------------------

func (x *sideIndex) exposed() map[string]stated {
	out := map[string]stated{}
	for _, e := range x.edges["EXPOSES_ENDPOINT"] {
		n := x.nodes[e.To]
		name := endpointName(e.To)
		if n == nil || n.Status == "external" || name == "" {
			continue
		}
		sites, stands := x.sites(e.Evidence)
		if !stands {
			continue
		}
		id := domainOf(e.To) + " " + wireName(name)
		o := out[id]
		o.add(name, e.To, e.From, sites)
		out[id] = o
	}
	return out
}

// domainOf is the domain part of a node key.
func domainOf(key string) string {
	if parts := strings.SplitN(key, ":", 4); len(parts) == 4 {
		return parts[2]
	}
	return ""
}

func (o *stated) add(name, key, by string, sites []site) {
	if o.name == "" || name < o.name {
		o.name = name
	}
	if !slices.Contains(o.keys, key) {
		o.keys = append(o.keys, key)
	}
	o.by = append(o.by, by)
	o.sites = append(o.sites, sites...)
}

// wireName is what a caller sees of "GET /orders/:id/": the name of a
// parameter, its spelling and a trailing slash are the server's own matter.
func wireName(name string) string {
	method, p, _ := strings.Cut(name, " ")
	p, _, _ = strings.Cut(p, "?")
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range segs {
		switch {
		case strings.Contains(s, "*") || strings.Contains(s, "..."):
			segs[i] = "**"
		case strings.ContainsAny(s, ":{[$<"):
			segs[i] = "{}"
		}
	}
	return method + " /" + strings.Join(segs, "/")
}

const anyMethod = "ANY"

// methodsOf lists the methods served on every path: "domain /path" -> GET, ...
func methodsOf(served map[string]stated) map[string][]string {
	out := map[string][]string{}
	for _, k := range sortedKeys(served) {
		domain, rest, _ := strings.Cut(k, " ")
		method, p, _ := strings.Cut(rest, " ")
		out[domain+" "+p] = append(out[domain+" "+p], method)
	}
	return out
}

// answers: a side whose methods by path are m still serves the endpoint k. A
// route for any method that became one for GET is a narrower route, not none.
func answers(m map[string][]string, k string, narrowed bool) bool {
	domain, rest, _ := strings.Cut(k, " ")
	method, p, _ := strings.Cut(rest, " ")
	on := m[domain+" "+p]
	return slices.Contains(on, method) || slices.Contains(on, anyMethod) || narrowed && method == anyMethod && len(on) > 0
}

// pathWords are the words a line that states "GET /orders/:id" holds: the last
// written segment of the path, and for a path without one the method.
func pathWords(name string) []string {
	method, p, _ := strings.Cut(name, " ")
	segs := strings.Split(p, "/")
	for i := len(segs) - 1; i >= 0; i-- {
		if s := segs[i]; s != "" && !strings.ContainsAny(s[:1], ":{*[$<") {
			return []string{s}
		}
	}
	return []string{method, strings.ToLower(method)}
}

// pathMarks are pathWords as a path or a string spells them: `items` alone is
// any variable's name.
func pathMarks(name string) []string {
	method, _, _ := strings.Cut(name, " ")
	word := pathWords(name)[0]
	if word == method { // the root, or nothing but parameters
		return []string{"'/", `"/`, "`/"}
	}
	return []string{"/" + word, "'" + word, `"` + word, "`" + word}
}

func endpointPoints(b, h *sideIndex, d diffLines, baseX, headX *Crossings) []Point {
	was, now := b.exposed(), h.exposed()
	wasOn, nowOn := methodsOf(was), methodsOf(now)
	usedBefore, used := usersByKey(baseX), usersByKey(headX)
	// A route a file name states has only its method in the file.
	namesIn := func(m map[string]stated, file string) (out []string) {
		for _, k := range sortedKeys(m) {
			if slices.ContainsFunc(m[k].sites, func(s site) bool { return s.File == file }) {
				out = append(out, m[k].name)
			}
		}
		return out
	}
	place := func(e stated, find func(site, ...string) (Place, bool), atHead bool) (Place, bool) {
		other := now
		if atHead {
			other = was
		}
		stated := func(s site, words ...string) (Place, bool) {
			if _, ok := graph.FileRoute(s.File); ok { // the file states the path, a line of it the method
				method, _, _ := strings.Cut(e.name, " ")
				words = append(words, method)
			}
			return find(s, words...)
		}
		if at, ok := firstSite(e.sites, stated, pathMarks(e.name)...); ok {
			there := namesIn(other, d.twin(at.File, atHead))
			if slices.ContainsFunc(there, func(n string) bool { return wireName(n) == wireName(e.name) }) {
				return at, false // the same file serves it on the other side, under another domain
			}
			return at, !d.unread(at, atHead, e.name, 0, there)
		}
		for _, s := range e.sites {
			if d.movedRoute(s.File, atHead) {
				return s.Place, true
			}
		}
		return Place{}, false
	}
	var out []Point
	for _, k := range sortedKeys(now) {
		if answers(wasOn, k, false) {
			continue
		}
		if at, ok := place(now[k], d.wrote, true); ok {
			out = append(out, Point{Kind: PointEndpoint, Action: ActionAdded, Name: now[k].name, At: at, Users: used.of(now[k].keys)})
		}
	}
	for _, k := range sortedKeys(was) {
		if answers(nowOn, k, true) {
			continue
		}
		e := was[k]
		if at, ok := place(e, d.dropped, false); ok {
			out = append(out, Point{Kind: PointEndpoint, Action: ActionRemoved, Name: e.name, At: at,
				Users: append(usedBefore.of(e.keys), h.usersIn(e.keys, e.by, "CALLS_ENDPOINT")...)})
		}
	}
	return append(out, handlerPoints(h, now, was, d, used)...)
}

// keyUsers are the places in other repositories that use a node key.
type keyUsers map[string][]Place

func usersByKey(x *Crossings) keyUsers {
	out := keyUsers{}
	if x == nil {
		return out
	}
	seen := map[string]map[Place]bool{}
	for _, c := range x.In {
		p := Place{Repo: c.From, File: c.File, Line: c.Line}
		if c.Key == "" || isTestPath(c.File) || seen[c.Key][p] {
			continue
		}
		if seen[c.Key] == nil {
			seen[c.Key] = map[Place]bool{}
		}
		seen[c.Key][p] = true
		out[c.Key] = append(out[c.Key], p)
	}
	return out
}

func (u keyUsers) of(keys []string) []Place {
	var out []Place
	for _, k := range keys {
		out = append(out, u[k]...)
	}
	return out
}

// usersIn are the places of this repository that use one of keys, with the
// service they belong to when it is none of those by belongs to. A use is
// named once, by its first place outside the tests.
func (x *sideIndex) usersIn(keys, by []string, types ...string) []Place {
	own := map[string]bool{}
	if x.service != nil {
		for _, k := range by {
			if s := x.service(k); s != "" {
				own[s] = true
			}
		}
	}
	var out []Place
	seen := map[Place]bool{}
	for _, t := range types {
		for _, key := range keys {
			for _, e := range x.intoBy[t][key] {
				sites, _ := x.sites(e.Evidence)
				for _, s := range sites {
					if isTestPath(s.File) {
						continue
					}
					p := s.Place
					if len(own) > 0 {
						if s := x.service(e.From); !own[s] {
							p.Service = s
						}
					}
					if !seen[p] {
						seen[p] = true
						out = append(out, p)
					}
					break
				}
			}
		}
	}
	return out
}

// elsewhere keeps the places outside the service that serves them.
func elsewhere(ps []Place) []Place {
	var out []Place
	for _, p := range ps {
		if p.owner() != "" {
			out = append(out, p)
		}
	}
	return out
}

// handlerPoints: the endpoint stays, the code that answers it changed, and
// another repository or service calls it. Without a known outside caller there is nothing
// to tell: the reviewer sees the code itself.
func handlerPoints(h *sideIndex, now, was map[string]stated, d diffLines, used keyUsers) []Point {
	starts := map[string][]int{} // the declaration lines of every file, sorted
	paths := map[string]map[string]bool{}
	for _, x := range now {
		_, p, _ := strings.Cut(x.name, " ")
		for _, s := range x.sites {
			if s.Line > 0 {
				starts[s.File] = append(starts[s.File], s.Line)
			}
			if paths[s.File] == nil {
				paths[s.File] = map[string]bool{}
			}
			paths[s.File][p] = true
		}
	}
	for f := range starts {
		sort.Ints(starts[f])
	}
	imports := h.changedImports(d)
	var out []Point
	for _, k := range sortedKeys(now) {
		if _, had := was[k]; !had {
			continue
		}
		e := now[k]
		users := append(used.of(e.keys), elsewhere(h.usersIn(e.keys, e.by, "CALLS_ENDPOINT"))...)
		if len(users) == 0 {
			continue
		}
		p := Point{Kind: PointEndpoint, Action: ActionBehind, Name: e.name, Users: users}
		for _, s := range e.sites {
			if !d.changed(s.File) {
				continue
			}
			if s.Line == 0 {
				if len(paths[s.File]) == 1 { // the file answers this path and nothing else
					p.At = s.Place
					break
				}
				continue
			}
			end := 1 << 30
			for _, l := range starts[s.File] {
				if l > s.Line {
					end = l - 1
					break
				}
			}
			if d.touched(s.File, s.Line, end) {
				p.At = s.Place
				break
			}
		}
		if p.At.File == "" {
			for _, s := range e.sites {
				if via := imports[s.File]; via != "" {
					p.At, p.Via = s.Place, via
					break
				}
			}
		}
		if p.At.File != "" {
			out = append(out, p)
		}
	}
	return out
}

// changedImports maps a file to a changed file it imports.
func (x *sideIndex) changedImports(d diffLines) map[string]string {
	out := map[string]string{}
	for _, t := range []string{"INJECTS", "DEPENDS_ON"} {
		for _, e := range x.edges[t] {
			from, to := x.nodes[e.From], x.nodes[e.To]
			if from == nil || to == nil || from.File == "" || to.File == from.File || !d.changed(to.File) || isTestPath(to.File) {
				continue
			}
			if best := out[from.File]; best == "" || to.File < best {
				out[from.File] = to.File
			}
		}
	}
	return out
}

// --- events -------------------------------------------------------------------

func (x *sideIndex) channels(edge string) map[string]stated {
	out := map[string]stated{}
	for _, e := range x.edges[edge] {
		n := x.nodes[e.To]
		if n == nil || n.Name == "" || metaString(e.Metadata, "channel_class") == "local" {
			continue
		}
		if sites, stands := x.production(e); stands {
			o := out[n.Name]
			o.add(n.Name, e.To, e.From, sites)
			out[n.Name] = o
		}
	}
	return out
}

// production lists the places of an edge outside the tests. An edge only
// tests state does not stand.
func (x *sideIndex) production(e *snapshot.Edge) ([]site, bool) {
	sites, stands := x.sites(e.Evidence)
	if !stands || len(sites) == 0 {
		return nil, stands
	}
	sites = slices.DeleteFunc(sites, func(s site) bool { return isTestPath(s.File) })
	return sites, len(sites) > 0
}

func eventPoints(b, h *sideIndex, d diffLines, baseX, headX *Crossings) []Point {
	var out []Point
	in := func(x *sideIndex, file string) (names []string) {
		for _, t := range []string{"PUBLISHES_TOPIC", "CONSUMES_TOPIC"} {
			for name, c := range x.channels(t) {
				if slices.ContainsFunc(c.sites, func(s site) bool { return s.File == file }) {
					names = append(names, name)
				}
			}
		}
		return names
	}
	for _, k := range []struct {
		edge, other string
		kind        PointKind
	}{{"PUBLISHES_TOPIC", "CONSUMES_TOPIC", PointPublish}, {"CONSUMES_TOPIC", "PUBLISHES_TOPIC", PointConsume}} {
		was, now := b.channels(k.edge), h.channels(k.edge)
		for _, name := range sortedKeys(now) {
			at, ok := firstSite(now[name].sites, d.wrote, name)
			if !ok {
				continue
			}
			users := append(otherEnd(headX, k.edge, name), h.usersIn(now[name].keys, now[name].by, k.other)...)
			if _, had := was[name]; !had {
				if !d.unreadChannel(at, true, name, in(b, d.twin(at.File, true))) {
					out = append(out, Point{Kind: k.kind, Action: ActionAdded, Name: name, At: at, Users: users})
				}
			} else if others := elsewhere(users); k.kind == PointPublish && at.Line > 0 && len(others) > 0 {
				// the line that publishes changed: somebody else reads the message
				out = append(out, Point{Kind: k.kind, Action: ActionBehind, Name: name, At: at, Users: others})
			}
		}
		for _, name := range sortedKeys(was) {
			if _, has := now[name]; has {
				continue
			}
			if at, ok := firstSite(was[name].sites, d.dropped, name); ok && !d.unreadChannel(at, false, name, in(h, d.twin(at.File, false))) {
				out = append(out, Point{Kind: k.kind, Action: ActionRemoved, Name: name, At: at, Users: append(otherEnd(baseX, k.edge, name), h.usersIn(was[name].keys, was[name].by, k.other)...)})
			}
		}
	}
	return out
}

// otherEnd are the repositories on the other side of a channel.
func otherEnd(x *Crossings, edge, name string) []Place {
	if x == nil {
		return nil
	}
	var out []Place
	seen := map[Place]bool{}
	add := func(p Place) {
		if p.Repo != "" && !isTestPath(p.File) && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, c := range x.Out {
		if c.Edge == edge && c.Target == name {
			add(Place{Repo: c.To})
		}
	}
	for _, c := range x.In {
		if c.Edge != edge && c.Target == name && strings.HasSuffix(c.Edge, "_TOPIC") {
			add(Place{Repo: c.From, File: c.File, Line: c.Line})
		}
	}
	return out
}

// --- stored data ----------------------------------------------------------------

type fieldFact struct {
	model, name, typ string // model is a key of the models map
	key              string
	sites            []site
}

// models lists the stored models and their fields by "domain Model" and
// "domain Model.field".
func (x *sideIndex) models() (models map[string]stated, fields map[string]fieldFact) {
	models, fields = map[string]stated{}, map[string]fieldFact{}
	for _, e := range x.edges["HAS_FIELD"] {
		m, f := x.nodes[e.From], x.nodes[e.To]
		if m == nil || f == nil || m.Name == "" || f.Name == "" {
			continue
		}
		sites, stands := x.sites(e.Evidence, f.Evidence)
		if !stands || len(sites) == 0 {
			continue
		}
		id := domainOf(m.ID) + " " + m.Name
		o := models[id]
		o.add(m.Name, m.ID, "", sites)
		models[id] = o
		name := strings.TrimPrefix(f.Name, m.Name+".")
		fields[id+"."+name] = fieldFact{model: id, name: name, typ: metaString(f.Metadata, "field_type"), key: f.ID, sites: sites}
	}
	return models, fields
}

// relation: the field holds another model, so it is no column of its own.
func relation(typ string, models map[string]stated) bool {
	typ = strings.Trim(typ, "[]?! ")
	for _, m := range models {
		if m.name == typ {
			return true
		}
	}
	return false
}

// fileLines reads the lines of a changed file on one side.
type fileLines func(atHead bool, file string) []string

func textLines(text func(bool, string) string) fileLines {
	type id struct {
		atHead bool
		file   string
	}
	read := map[id][]string{}
	return func(atHead bool, file string) []string {
		k := id{atHead, file}
		l, ok := read[k]
		if !ok && text != nil {
			l = strings.Split(text(atHead, file), "\n")
			read[k] = l
		}
		return l
	}
}

// inBlock: line n (from 1) stands directly in a block that a line with name
// opens: `model Order {`, `class Order:`, `CREATE TABLE orders (`. The block is
// read off the indentation, so no language has to be known.
func inBlock(lines []string, n int, name string) bool {
	if n < 1 || n > len(lines) {
		return false
	}
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }
	depth := indent(lines[n-1])
	for i := n - 2; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" || commentLine(t) || indent(lines[i]) >= depth {
			continue
		}
		if t == "{" || t == "(" { // the line before says what it opens
			depth = indent(lines[i]) + 1
			continue
		}
		return hasWord(lines[i], name)
	}
	return false
}

var asideRe = regexp.MustCompile("\"[^\"]*\"|'[^']*'|`[^`]*`|\\([^()]*\\)|\\[[^\\[\\]]*\\]|//.*$|--.*$")

// declares: the line can declare the field. One that has the name only in
// brackets, a string or a comment uses it: `@@index([status])`,
// `customer Customer @relation(fields: [customerId])`.
func declares(text, field string) bool {
	if commentLine(text) {
		return false
	}
	for {
		short := asideRe.ReplaceAllString(text, " ")
		if short == text {
			return hasWord(text, field)
		}
		text = short
	}
}

// fieldAt finds the line of the diff that states a field of a model: the cited
// one, or, for a fact that cites none, the written line with its name in the
// block of the model. Another model's `id` is not this one's.
func (d diffLines) fieldAt(sites []site, atHead bool, model, field string, text fileLines) (Place, bool) {
	find, status, lines := d.dropped, d.base, d.removed
	if atHead {
		find, status, lines = d.wrote, d.head, d.added
	}
	cited := map[string]bool{}
	for _, s := range sites {
		cited[s.File] = cited[s.File] || s.Line > 0
	}
	for _, s := range sites {
		if s.Line > 0 {
			if p, ok := find(s, field); ok {
				return p, true
			}
			continue
		}
		if _, changed := status[s.File]; !changed || cited[s.File] {
			continue
		}
		for _, l := range lines[s.File] {
			if declares(l.Text, field) && inBlock(text(atHead, s.File), l.N, model) {
				return Place{File: s.File, Line: l.N}, true
			}
		}
	}
	return Place{}, false
}

func dataPoints(b, h *sideIndex, d diffLines, text fileLines) []Point {
	bm, bf := b.models()
	hm, hf := h.models()
	var out []Point
	count := func(fields map[string]fieldFact, models map[string]stated, model string) int {
		n := 0
		for _, f := range fields {
			if f.model == model && !relation(f.typ, models) {
				n++
			}
		}
		return n
	}
	// A graph can miss a model the file always had, or all its fields: then the
	// other revision's file holds the name of the model.
	inOther := func(atHead bool, at Place, name string) bool {
		return slices.ContainsFunc(text(atHead, d.twin(at.File, !atHead)), func(l string) bool { return hasWord(l, name) && !commentLine(l) })
	}
	for _, id := range sortedKeys(hm) {
		if _, had := bm[id]; had {
			continue
		}
		m := hm[id]
		if at, ok := firstSite(m.sites, d.wrote, m.name); ok && !inOther(false, at, m.name) {
			out = append(out, Point{Kind: PointModel, Action: ActionAdded, Name: m.name, At: at, Count: count(hf, hm, id)})
		}
	}
	for _, id := range sortedKeys(bm) {
		if _, has := hm[id]; has {
			continue
		}
		m := bm[id]
		if at, ok := firstSite(m.sites, d.dropped, m.name); ok && !inOther(true, at, m.name) {
			out = append(out, Point{Kind: PointModel, Action: ActionRemoved, Name: m.name, At: at, Count: count(bf, bm, id), Users: h.usersIn(m.keys, nil, "USES_MODEL")})
		}
	}
	for _, id := range sortedKeys(hf) {
		f := hf[id]
		if relation(f.typ, hm) {
			continue
		}
		old, had := bf[id]
		model := hm[f.model].name
		at, ok := d.fieldAt(f.sites, true, model, f.name, text)
		if !ok {
			continue
		}
		if _, knew := bm[f.model]; !knew && !inOther(false, at, model) {
			continue // a new model says how many fields it has
		}
		switch {
		case !had && !d.reworded(at, true, 0, f.name):
			out = append(out, Point{Kind: PointField, Action: ActionAdded, Name: model + "." + f.name, Now: f.typ, At: at})
		case had && old.typ != "" && f.typ != "" && old.typ != f.typ:
			out = append(out, Point{Kind: PointField, Action: ActionChanged, Name: model + "." + f.name, Was: old.typ, Now: f.typ, At: at})
		}
	}
	for _, id := range sortedKeys(bf) {
		f := bf[id]
		if relation(f.typ, bm) {
			continue
		}
		if now, has := hf[id]; has && !d.tookAway(now.sites, f.name) {
			continue
		}
		model := bm[f.model].name
		at, ok := d.fieldAt(f.sites, false, model, f.name, text)
		if !ok || d.reworded(at, false, 0, f.name) {
			continue
		}
		if _, knows := hm[f.model]; knows || inOther(true, at, model) {
			out = append(out, Point{Kind: PointField, Action: ActionRemoved, Name: model + "." + f.name, Was: f.typ, At: at,
				Users: h.usersIn([]string{f.key}, nil, "READS_FIELD", "WRITES_FIELD")})
		}
	}
	return out
}

// --- packages other repositories import ------------------------------------------

// exportPoints: a name another repository imports from a package published
// here was in the package and is not any more. The check is by whole word over
// the package's files, so a name that only stopped being exported is missed
// and a name that moved inside the package is no false alarm.
func exportPoints(b *sideIndex, d diffLines, in PointInput) []Point {
	if in.HeadX == nil || in.Words == nil || len(in.HeadX.Imports) == 0 {
		return nil
	}
	dirs := map[string]string{} // package name -> directory of its manifest
	for _, e := range b.edges["PUBLISHES"] {
		n := b.nodes[e.To]
		if n == nil || n.Type != "package" {
			continue
		}
		if sites, _ := b.sites(e.Evidence); len(sites) > 0 {
			dirs[n.Name] = path.Dir(sites[0].File)
		}
	}
	uses := map[string]map[string][]Place{} // package -> symbol -> uses
	for _, u := range in.HeadX.Imports {
		dir, ours := dirs[u.Package]
		if !ours || u.Symbol == "" || isTestPath(u.File) || !d.under(dir) {
			continue
		}
		if uses[u.Package] == nil {
			uses[u.Package] = map[string][]Place{}
		}
		uses[u.Package][u.Symbol] = append(uses[u.Package][u.Symbol], Place{Repo: u.Repo, File: u.File, Line: u.Line})
	}
	var out []Point
	for _, pkg := range sortedKeys(uses) {
		names := sortedKeys(uses[pkg])
		was := in.Words(false, dirs[pkg], names)
		now := in.Words(true, dirs[pkg], names)
		for _, n := range names {
			if was[n] && !now[n] {
				out = append(out, Point{Kind: PointExport, Action: ActionRemoved, Name: n, Repo: pkg, Users: uses[pkg][n]})
			}
		}
	}
	return out
}

// under: the diff changes a file below dir.
func (d diffLines) under(dir string) bool {
	for f := range d.base {
		if dir == "." || strings.HasPrefix(f, dir+"/") {
			return true
		}
	}
	return false
}

// --- calls that leave the repository ----------------------------------------------

func callPoints(b, h *sideIndex, d diffLines, baseX, headX *Crossings) []Point {
	if baseX == nil || headX == nil {
		baseX, headX = b.outgoing(), h.outgoing()
	}
	type id struct{ repo, name string }
	index := func(x *Crossings, gone func(string) bool) map[id][]Crossing {
		out := map[id][]Crossing{}
		direct := map[string]bool{} // repositories a named endpoint is called in
		add := func(c Crossing, name string) {
			if !isTestPath(c.File) && (gone == nil || !gone(c.File)) {
				direct[c.To] = true
				out[id{c.To, name}] = append(out[id{c.To, name}], c)
			}
		}
		for _, l := range [][]Crossing{x.Out, x.Unserved} {
			for _, c := range l {
				if c.Edge != "CALLS_ENDPOINT" {
					continue
				}
				add(c, wireName(calledName(c)))
			}
		}
		called := maps.Clone(direct)
		for _, c := range x.Out { // a call known by the name of the service only
			if c.Edge == "CALLS_SERVICE" && !called[c.To] {
				add(c, "")
			}
		}
		return out
	}
	was, now := index(baseX, nil), index(headX, d.gone)
	repoIn := func(m map[id][]Crossing, repo string) bool {
		for k := range m {
			if k.repo == repo {
				return true
			}
		}
		return false
	}
	var out []Point
	namesIn := func(m map[id][]Crossing, file string) (out []string) {
		for k, list := range m {
			if k.name != "" && slices.ContainsFunc(list, func(c Crossing) bool { return c.File == file }) {
				out = append(out, k.name)
			}
		}
		return out
	}
	diff := func(from, against map[id][]Crossing, find func(site, ...string) (Place, bool), action PointAction) {
		for k, list := range from {
			if _, ok := against[k]; ok || k.name == "" && repoIn(against, k.repo) {
				continue
			}
			sort.SliceStable(list, func(i, j int) bool {
				if list[i].File != list[j].File {
					return list[i].File < list[j].File
				}
				return list[i].Line < list[j].Line
			})
			for _, c := range list {
				words := pathMarks(k.name)
				if k.name == "" {
					words = []string{c.Target}
				}
				at, ok := find(site{Place: Place{File: c.File, Line: c.Line}, end: c.Line}, words...)
				if !ok {
					continue
				}
				atHead := action == ActionAdded
				if k.name != "" && d.unread(at, atHead, k.name, statementLines, namesIn(against, d.twin(at.File, atHead))) {
					continue
				}
				name := k.name
				if name != "" {
					name = calledName(c)
				}
				p := Point{Kind: PointCall, Action: action, Name: name, Repo: c.To, Host: c.Host, At: at}
				if p.Repo == "" && len(c.MayBe) == 1 {
					p.Repo, p.Guess = c.MayBe[0], true
				}
				out = append(out, p)
				break
			}
		}
	}
	diff(now, was, d.wroteCall, ActionAdded)
	diff(was, now, d.droppedCall, ActionRemoved)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Action != out[j].Action {
			return out[i].Action < out[j].Action
		}
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return !out[i].Guess && out[j].Guess
	})
	return out
}

func calledName(c Crossing) string {
	if n := endpointName(c.Key); n != "" {
		return n
	}
	return c.Target
}

// outgoing reads the calls that leave a single repository off its own graph:
// the endpoints it names and does not serve.
func (x *sideIndex) outgoing() *Crossings {
	out := &Crossings{}
	for _, e := range x.edges["CALLS_ENDPOINT"] {
		n := x.nodes[e.To]
		if n == nil || n.Status != "external" {
			continue
		}
		sites, stands := x.production(e)
		if !stands {
			continue
		}
		c := Crossing{Caller: e.From, Edge: e.Type, Target: n.Name}
		if len(sites) > 0 {
			c.File, c.Line = sites[0].File, sites[0].Line
		}
		out.Unserved = append(out.Unserved, c)
	}
	return out
}

// systems are the outside systems a side talks to. A name that is only a word
// of the code (a class, a variable) is none.
func (x *sideIndex) systems() map[string]stated {
	out := map[string]stated{}
	for _, e := range x.edges["CALLS_SERVICE"] {
		n := x.nodes[e.To]
		if n == nil || n.Type != "external_system" || n.Name == "" ||
			manifestkind.ClassifyExternal(n.Name, manifestkind.ExternalOpts{}) == manifestkind.ExternalNoise {
			continue
		}
		if sites, stands := x.production(e); stands {
			o := out[n.Name]
			o.add(n.Name, e.To, e.From, sites)
			out[n.Name] = o
		}
	}
	return out
}

func systemPoints(b, h *sideIndex, d diffLines) []Point {
	was, now := b.systems(), h.systems()
	var out []Point
	for _, name := range sortedKeys(now) {
		if _, had := was[name]; had {
			continue
		}
		if at, ok := firstSite(now[name].sites, d.wrote, name); ok && !d.reworded(at, true, 0, name) {
			out = append(out, Point{Kind: PointSystem, Action: ActionAdded, Name: name, At: at})
		}
	}
	for _, name := range sortedKeys(was) {
		if _, has := now[name]; has {
			continue
		}
		if at, ok := firstSite(was[name].sites, d.dropped, name); ok && !d.reworded(at, false, 0, name) {
			out = append(out, Point{Kind: PointSystem, Action: ActionRemoved, Name: name, At: at})
		}
	}
	return out
}

// --- small helpers -----------------------------------------------------------------

func sortedKeys[T any](m map[string]T) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func metaString(raw json.RawMessage, key string) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// isTestPath: a use in a test is no use a change can break in production.
func isTestPath(p string) bool { return p != "" && graph.IsTestFile(p) }
