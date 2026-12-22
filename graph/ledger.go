package graph

import (
	"bufio"
	"encoding/json"
	"io"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// The fact ledger records what the scan did with every fact it handled: kept
// it, rewrote it, merged it into another, dropped it, or added it itself. Each
// row carries a reason code (ledger_codes.go) so "where did fact X go" is
// answered from ledger.jsonl alone. Recording changes nothing: no code path
// reads the ledger back.

// Outcomes of a Disposition.
const (
	OutcomeKept      = "kept"      // the fact was resolved into the graph as it stood
	OutcomeRewritten = "rewritten" // the fact stands, with another spelling, kind or target
	OutcomeMerged    = "merged"    // the fact stands as part of another fact or edge
	OutcomeDropped   = "dropped"   // the fact is not in the graph
	OutcomeAdded     = "added"     // a deterministic pass created the fact
)

// Stages of the pipeline a Disposition was taken in, in order.
const (
	StageSanitize  = "sanitize"  // headless: schema rules on the model's answer
	StageClean     = "clean"     // the commit's cleaner (graph.CleanModelFacts)
	StageMerge     = "merge"     // the merge of parser facts into the model's
	StagePrecision = "precision" // the precision pass of the resolve
	StageInject    = "inject"    // facts the config and route passes add
	StageResolve   = "resolve"   // resolveOneFact
	StageLink      = "link"      // linkPendingCalls and later passes
)

var stageRank = map[string]int{
	StageSanitize: 0, StageClean: 1, StageMerge: 2, StagePrecision: 3, StageInject: 4, StageResolve: 5, StageLink: 6,
}

// Origins of a fact.
const (
	OriginModel  = "model"
	OriginAST    = "ast"
	OriginConfig = "config"
	OriginDeps   = "deps"
	// OriginModelAnchored: a model claim the engine checked in the code and kept as a site of its own (spec W10 D1)
	OriginModelAnchored = "model-anchored"
)

// Disposition is one decision about one fact.
type Disposition struct {
	File    string          `json:"file"`
	Line    int             `json:"line,omitempty"`
	Kind    string          `json:"kind"` // endpoint, http_call, calls_endpoint, ...
	Origin  string          `json:"origin,omitempty"`
	Stage   string          `json:"stage"`
	Raw     json.RawMessage `json:"raw,omitempty"` // the fact as the stage saw it
	Outcome string          `json:"outcome"`
	Code    string          `json:"code"`
	Detail  string          `json:"detail,omitempty"`
	Result  string          `json:"result,omitempty"` // node or edge key written, when known
}

// maxLedgerRows bounds the memory of one scan; rows past it are counted in
// Overflow and not kept.
const maxLedgerRows = 2_000_000

// Ledger collects Dispositions; safe for concurrent use.
type Ledger struct {
	mu       sync.Mutex
	rows     []Disposition
	overflow int
	once     map[string]bool
	// persisted: the caller writes this ledger to a file when the run ends (--ledger-out, the snapshot
	// build, extract --usage-out). A row that is stated once across runs (W7-FILE-PATH-MISSING) consumes its
	// once-only marker only then; a ledger nobody keeps would lose the row and its one chance.
	persisted bool
}

// NewLedger returns an empty ledger.
func NewLedger() *Ledger { return &Ledger{} }

// SetPersisted says the run's ledger is written to a file by its caller. A nil ledger ignores it.
func (l *Ledger) SetPersisted() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.persisted = true
	l.mu.Unlock()
}

// Persisted reports whether the caller writes this ledger to a file.
func (l *Ledger) Persisted() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.persisted
}

// Add appends d. A nil ledger ignores it.
func (l *Ledger) Add(d Disposition) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.rows) >= maxLedgerRows {
		l.overflow++
		return
	}
	l.rows = append(l.rows, d)
}

// AddOnce appends d unless a row with the same code, file, line and detail is already held: a decision
// that several resolves of one repository make again (a route model is read once per repository) is one row.
func (l *Ledger) AddOnce(d Disposition) {
	if l == nil {
		return
	}
	key := d.Code + "|" + d.File + "|" + itoa(d.Line) + "|" + d.Detail
	l.mu.Lock()
	if l.once == nil {
		l.once = map[string]bool{}
	}
	if l.once[key] {
		l.mu.Unlock()
		return
	}
	l.once[key] = true
	l.mu.Unlock()
	l.Add(d)
}

// Overflow is how many rows were not kept for want of room.
func (l *Ledger) Overflow() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.overflow
}

// Len is the number of rows held.
func (l *Ledger) Len() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.rows)
}

// Rows returns a copy ordered by file, then pipeline stage, then the order the
// rows were taken in: the sanitize stage runs one goroutine per file, so the
// arrival order across files is not stable but within a file it is.
func (l *Ledger) Rows() []Disposition {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	out := append([]Disposition(nil), l.rows...)
	l.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return stageRank[out[i].Stage] < stageRank[out[j].Stage]
	})
	return out
}

// WriteJSONL writes rows, one JSON object per line.
func WriteLedgerJSONL(w io.Writer, rows []Disposition) error {
	bw := bufio.NewWriter(w)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return bw.Flush()
}

// LedgerCounts counts rows by "outcome code".
func LedgerCounts(rows []Disposition) map[string]int {
	out := map[string]int{}
	for _, r := range rows {
		out[r.Outcome+" "+r.Code]++
	}
	return out
}

// rawFact is the ledger form of a fact.
func rawFact(f Fact) json.RawMessage {
	b, err := json.Marshal(f)
	if err != nil {
		return nil
	}
	return b
}

func originOf(f Fact) string {
	switch {
	case f.Origin == configUseOrigin:
		return OriginConfig
	case f.Origin == depsOrigin:
		return OriginDeps
	case strings.Contains(f.Origin, "ast"):
		return OriginAST
	}
	return OriginModel
}

// Ledger returns the graph's ledger (nil only for a nil or hand-built Graph; a nil ledger ignores rows).
func (g *Graph) Ledger() *Ledger {
	if g == nil {
		return nil
	}
	return g.ledger
}

// note records d on the graph's ledger.
func (g *Graph) note(d Disposition) {
	if g == nil || g.ledger == nil {
		return
	}
	g.ledger.Add(d)
}

// noteFact records a decision about f in file.
func (g *Graph) noteFact(stage, file string, f Fact, outcome, code, detail string) {
	g.note(Disposition{
		File: file, Line: f.Line, Kind: f.Kind, Origin: originOf(f), Stage: stage,
		Raw: rawFact(f), Outcome: outcome, Code: code, Detail: detail,
	})
}

// resolveCtx is what the resolve of one fact has said about it so far.
type resolveCtx struct {
	file     string
	fact     Fact
	noted    bool // a specific Disposition was written for the fact
	deferred bool // detDefer held the fact for the second pass
	queued   bool // the call waits for linkPendingCalls
}

// skip is the return of a resolver branch that writes nothing for the fact
// and says nothing: it records W7-SKIP-UNCODED with the branch's source line,
// unless the branch already gave its own code (skipCode) or wrote something.
func (g *Graph) skip(c createdCounts, _ string) (createdCounts, *UnresolvedRef, error) {
	if g.rc != nil && !g.rc.noted && !g.rc.deferred && !g.rc.queued && c.nodes == 0 && c.edges == 0 && c.evidence == 0 {
		_, file, line, _ := runtime.Caller(1)
		if i := strings.LastIndexByte(file, '/'); i >= 0 {
			file = file[i+1:]
		}
		g.noteResolve(OutcomeDropped, CodeSkipUncoded, file+":"+strconv.Itoa(line))
	}
	return c, nil, nil
}

// skipCode is skip with a reason of its own.
func (g *Graph) skipCode(c createdCounts, code, detail string) (createdCounts, *UnresolvedRef, error) {
	if g.rc != nil && !g.rc.noted && c.nodes == 0 && c.edges == 0 && c.evidence == 0 {
		g.noteResolve(OutcomeDropped, code, detail)
	}
	return c, nil, nil
}

// noteResolve records a decision about the fact being resolved.
func (g *Graph) noteResolve(outcome, code, detail string) {
	if g.rc == nil || g.rc.noted {
		return
	}
	g.rc.noted = true
	g.noteFact(StageResolve, g.rc.file, g.rc.fact, outcome, code, detail)
}

// resolvedKinds are the fact kinds resolveOneFact has a case for.
var resolvedKinds = map[string]bool{
	"import": true, "dependency": true, "publishes_package": true, "http_call": true, "call": true,
	"member_call": true, "calls_service": true, "uses_model": true, "calls_endpoint": true, "provides": true,
	"injects": true, "decorator": true, "produces": true, "consumes": true, "endpoint": true,
	"declares_channel": true, "model": true, "enum": true, "model_relation": true, "model_field": true,
	"field_usage": true, "flow": true, "delegates": true, "parent": true, "declares_service": true,
}

// noteResolved records what the resolve made of one fact, unless a branch
// already said (a drop with a code of its own) or the fact waits (deferred to
// the second pass, queued as a pending call).
func (g *Graph) noteResolved(rc *resolveCtx, counts createdCounts, unresolved *UnresolvedRef) {
	if rc.noted || rc.deferred || rc.queued {
		return
	}
	f := rc.fact
	d := Disposition{File: rc.file, Line: f.Line, Kind: f.Kind, Origin: originOf(f), Stage: StageResolve}
	if !g.detOn() || unresolved != nil {
		d.Raw = rawFact(f)
	}
	switch {
	case unresolved != nil:
		d.Outcome, d.Code, d.Detail = OutcomeDropped, unresolvedCode(unresolved), unresolved.Reason
	case !resolvedKinds[f.Kind]:
		d.Outcome, d.Code, d.Detail = OutcomeDropped, CodeKindUnknown, f.Kind
	case counts.nodes == 0 && counts.edges == 0 && counts.evidence == 0:
		d.Outcome, d.Code = OutcomeMerged, CodeNoNewRows
	default:
		d.Outcome, d.Code = OutcomeKept, CodeKept
		d.Result = "nodes=" + strconv.Itoa(counts.nodes) + " edges=" + strconv.Itoa(counts.edges) + " evidence=" + strconv.Itoa(counts.evidence)
	}
	g.note(d)
}

// unresolvedCode names the reason of an UnresolvedRef.
func unresolvedCode(u *UnresolvedRef) string {
	if u.Code != "" {
		return u.Code
	}
	if strings.Contains(u.Reason, "deterministic resolve writes no edge without exactly one") {
		return CodeDetUnresolved
	}
	return CodeUnresolved
}

// precisionResolve is precisionNote for a decision taken while a fact is being
// resolved (the fact is g.rc's). A drop is the fact's disposition: the branch
// that follows returns without writing and must not add a second row.
func (g *Graph) precisionResolve(file, outcome, code, what, why string) {
	g.precisionNote(file, what, why)
	if g.rc == nil {
		return
	}
	g.noteFact(StageResolve, g.rc.file, g.rc.fact, outcome, code, why)
	if outcome == OutcomeDropped {
		g.rc.noted = true
	}
}

// configFactSet is the set of config-origin facts the files hold, by file and form.
func configFactSet(files []fileFacts) map[string]bool {
	set := map[string]bool{}
	for _, ff := range files {
		for _, f := range ff.facts {
			if f.Origin == configUseOrigin {
				set[ff.filePath+"\x00"+string(rawFact(f))] = true
			}
		}
	}
	return set
}

// noteAdded records the config-origin facts the injection passes put into
// files that were not there before.
func (g *Graph) noteAdded(files []fileFacts, before map[string]bool) {
	for _, ff := range files {
		for _, f := range ff.facts {
			if f.Origin != configUseOrigin && f.Origin != callSiteOrigin {
				continue
			}
			raw := rawFact(f)
			if before[ff.filePath+"\x00"+string(raw)] {
				continue
			}
			code := CodeAddOther
			switch f.Kind {
			case "endpoint":
				code = CodeAddRoute
			case "http_call", "calls_endpoint":
				code = CodeAddCall
			case "produces", "consumes", "declares_channel":
				code = CodeAddChannel
			}
			g.note(Disposition{File: ff.filePath, Line: f.Line, Kind: f.Kind, Origin: OriginConfig, Stage: StageInject,
				Raw: raw, Outcome: OutcomeAdded, Code: code, Detail: f.Note})
		}
	}
}

// noteSkippedSources writes one row for every source file the config pass did
// not read (oversize, bundled): a fact of such a file is not missing silently.
func (g *Graph) noteSkippedSources() {
	if g.skippedNoted || g.domainConfig == nil {
		return
	}
	g.skippedNoted = true
	for _, s := range g.domainConfig.Skipped {
		g.note(Disposition{File: s.File, Kind: "source", Origin: OriginConfig, Stage: StageInject, Outcome: OutcomeDropped, Code: s.Code, Detail: s.Detail})
	}
}
