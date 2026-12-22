package graph

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/store"
)

// One node per source file, and one rule for the type that node has.
//
// A code node's key embeds its type (code:<type>:<domain>:<path stem>), so
// "what type is the node of this file" is asked by everything that names the
// file: the file's own facts, an import specifier, an injects / calls_service
// target found in a file, a provides or parent target. They answer it here.
//
// The type, in order:
//
//  1. what the model's reading of the file's CURRENT content states: the
//     file-level from_type, else a type one of its facts carries
//     (fileStatedType). A reading that has facts and names no type states
//     nothing. The reading is the one this resolve holds, else the newest
//     scan-owned reading stored for the file at the blob it has now, in any
//     revision — so an importer's rescan, and the structural phase, see the
//     type the file's own scan saw, for as long as the file does not change;
//  2. else the type the structural reading of the file derives — the from_type
//     the structural phase computes from decorators and the like: the row this
//     resolve holds when it is the phase's own, else the phase's standing row.
//     The structural pass is a reading of the file, not a default: a file
//     whose decorator changed moves with it, until a model reads the new
//     content. Where the phase derives nothing (a plain class) it states
//     nothing, like a model's reading without a type;
//  3. else the type the file's active node already has;
//  4. else what the caller suggests: "provider" for a file whose reading has
//     facts, or what a class name suggests.
//
// A resolve with neither reading of a file in hand (a restored snapshot, a
// file nothing ever read) therefore never changes the type of an existing
// node, and a second node is never minted for a file that has an active one.

// moduleExts are the extensions an import specifier may stand for.
var moduleExts = []string{".ts", ".tsx", ".js", ".jsx"}

// fileTypes is the state of the rule for one resolve.
type fileTypes struct {
	// model: the resolve holds model readings (a scan's own resolve, not a
	// role-scoped or deterministic one); the scan file index is of them.
	model bool
	// structural: the resolve is the structural phase's; the scan file index
	// is of its standing rows.
	structural bool
	// own: file -> the type the model reading this resolve holds states (""
	// = the reading states no type for the file).
	own map[string]string
	// ownKeys: file -> the key its own facts go by in this resolve.
	ownKeys map[string]string
	// stems: stem -> the indexed files that have it (built on
	// first use; see typedFileKey).
	stems map[string][]string
	// stored memoizes storedReading by the path asked for.
	stored map[string]storedReading
	// standing: file -> the type the structural phase's standing row states;
	// loaded once, by a resolve that is not the phase's own.
	standing       map[string]string
	standingLoaded bool
	paths          map[string]filePathMatch
	folded         map[string][]int64
}

type storedReading struct{ file, typ string }

func (g *Graph) fileTypesBegin(model, structural bool) func() {
	g.fileTypes = &fileTypes{
		model:      model,
		structural: structural,
		own:        map[string]string{},
		ownKeys:    map[string]string{},
		stored:     map[string]storedReading{},
		paths:      map[string]filePathMatch{},
	}
	return func() { g.fileTypes = nil }
}

// noteOwnReading records what this resolve's model reading of a file states.
// The first reading of a file that states a type decides (the phase-1 row
// comes before a flow row of the same file).
func (g *Graph) noteOwnReading(filePath, typ string) {
	if g.fileTypes == nil || !g.fileTypes.model {
		return
	}
	if cur, ok := g.fileTypes.own[filePath]; !ok || cur == "" {
		g.fileTypes.own[filePath] = typ
	}
}

// fileStatedType is the type a reading (a model's, or the structural phase's)
// STATES for its file: the
// file-level from_type, else the first type one of its facts carries, through
// the registry. "" when the reading names no type — with or without facts.
func (g *Graph) fileStatedType(fromType string, facts []Fact) string {
	t := fromType
	if t == "" {
		for _, f := range facts {
			if f.FromType != "" {
				t = f.FromType
				break
			}
		}
	}
	if t == "" {
		return ""
	}
	t, _ = NormalizeNodeType(g.reg, "code", t)
	return t
}

// pathCandidates are the files a path that may lack its extension can name.
func pathCandidates(path string) []string {
	out := []string{path}
	if !hasModuleExt(path) {
		for _, ext := range moduleExts {
			out = append(out, path+ext)
		}
	}
	return out
}

// structuralTypeOf is step 2: the type the structural reading of the file a
// path names derives; "" when the phase has no reading of it.
func (g *Graph) structuralTypeOf(domainKey, path string) string {
	ft := g.fileTypes
	if ft == nil || path == "" {
		return ""
	}
	if ft.structural {
		if file := g.importTargetFile(path); file != "" {
			return g.scanFileIndex.stated[file]
		}
		return ""
	}
	if !ft.standingLoaded {
		ft.standingLoaded = true
		ft.standing = map[string]string{}
		rows, _ := g.store.ListStandingExtractionsByRole(domainKey, store.StructuralExtractionRole)
		for _, row := range rows {
			if row.FilePath == "" || row.Status == "failed" {
				continue
			}
			var facts []Fact
			if row.FromType == "" && row.FactsJSON != "" {
				_ = json.Unmarshal([]byte(normalizeFacts(row.FactsJSON)), &facts)
			}
			if t := g.fileStatedType(row.FromType, facts); t != "" {
				ft.standing[row.FilePath] = t
			}
		}
	}
	for _, file := range pathCandidates(path) {
		if t := ft.standing[file]; t != "" {
			return t
		}
	}
	return ""
}

// codeTypeCandidates are the types a file's node may be keyed under.
func (g *Graph) codeTypeCandidates() []string {
	seen := map[string]bool{"package": true}
	var out []string
	add := func(t string) {
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	for _, t := range []string{"provider", "controller", "module", "schema", "model"} {
		add(t)
	}
	if g.reg != nil {
		types := g.reg.ValidNodeTypes("code")
		sort.Strings(types)
		for _, t := range types {
			add(t)
		}
	}
	return out
}

// codeNodeOfFile is the active code node of a source file, whatever type it is
// keyed as. The path may or may not carry its extension: the key drops it
// (src/orders.controller and src/orders.controller.ts are one stem), so the
// match is on the stem the keys use. A node that has a file path is preferred
// to a placeholder an import left behind; then the first by key.
func (g *Graph) codeNodeOfFile(domainKey, path string) *store.NodeRow {
	if path == "" {
		return nil
	}
	types := g.codeTypeCandidates()
	keys := make([]string, 0, 2*len(types))
	for _, t := range types {
		k := typedNodeKeyFromFile(domainKey, path, t)
		if qualifiedNameOf(k) == "" {
			return nil
		}
		keys = append(keys, k)
		if pathHasStemExt(path) {
			keys = append(keys, extKeptNodeKey(domainKey, path, t))
		}
	}
	nodes, _, err := g.store.GetNodesByKeys(keys)
	if err != nil {
		return nil
	}
	rank := func(n *store.NodeRow) int {
		switch {
		case n.FilePath == path:
			return 2
		case n.FilePath != "":
			return 1
		}
		return 0
	}
	var best *store.NodeRow
	for i := range nodes {
		n := &nodes[i]
		if n.Layer != "code" || !nodeBelongsToFile(n, path) {
			continue
		}
		if best == nil || rank(n) > rank(best) {
			best = n
		}
	}
	return best
}

// pathHasStemExt reports whether the path ends in an extension the node key
// drops (inferPathKey).
func pathHasStemExt(path string) bool {
	norm := strings.TrimPrefix(strings.TrimPrefix(strings.ReplaceAll(path, "\\", "/"), "./"), "/")
	return inferPathKey(path) != norm
}

// nodeBelongsToFile: a node found by the extension-less stem is the node of the
// requested file only when its file_path is that file, or the request names no
// extension (a specifier), or the node has no file path yet (a placeholder an
// import left). A node of src/handler.js is not the node of src/handler.ts.
func nodeBelongsToFile(n *store.NodeRow, path string) bool {
	return n.FilePath == "" || n.FilePath == path || !pathHasStemExt(path) || n.FilePath == inferPathKey(path)
}

// extKeptNodeKey is the key of a file whose stem another file already holds:
// the same key with the extension kept in the name.
func extKeptNodeKey(domain, path, nodeType string) string {
	norm := strings.TrimPrefix(strings.TrimPrefix(strings.ReplaceAll(path, "\\", "/"), "./"), "/")
	return typedNodeKey(domain, norm, nodeType)
}

// stemExts are the extensions inferPathKey takes off a path: the spellings a
// file of a stem may have.
var stemExts = []string{".ts", ".tsx", ".js", ".jsx", ".go", ".py", ".json", ".yaml", ".yml", ".prisma", ".graphql", ".proto", ".csproj", ".cs", ".java", ".rb"}

// plainKeyPrecedes is the one rule for which of two files that differ only in
// their extension holds the plain key (src/handler) while the other keeps its
// extension in the key (src/handler-js): the file whose extension an
// extension-less import specifier tries first (moduleExts: .ts, .tsx, .js,
// .jsx); of the rest, the lexically first extension. A file in that list
// precedes one that is not. It does not depend on which file was scanned first,
// so a fresh clone and a long-lived database hold the same keys.
func plainKeyPrecedes(a, b string) bool {
	rank := func(p string) (int, string) {
		ext := filepath.Ext(p)
		for i, e := range moduleExts {
			if ext == e {
				return i, ext
			}
		}
		return len(moduleExts), ext
	}
	ra, ea := rank(a)
	rb, eb := rank(b)
	if ra != rb {
		return ra < rb
	}
	if ea != eb {
		return ea < eb
	}
	return a < b
}

// typedFileKey is typedNodeKeyFromFile for a real file, plus the one case the
// stem cannot tell apart: two files that differ only in their extension. The
// file that precedes the others by plainKeyPrecedes takes the plain key; every
// other keeps its extension in the key. A file with no such clash is keyed
// exactly as before.
func (g *Graph) typedFileKey(domain, path, nodeType string) string {
	plain := typedNodeKeyFromFile(domain, path, nodeType)
	if path == "" || !pathHasStemExt(path) {
		return plain
	}
	if g.plainKeyOwner(domain, path) == path {
		return plain
	}
	return extKeptNodeKey(domain, path, nodeType)
}

// stemNodes are the active code nodes of the files that share the stem of path
// (path's own included), whatever type they are keyed as and whether the key
// carries the extension.
func (g *Graph) stemNodes(domain, path string) []store.NodeRow {
	return g.stemNodesOf(domain, []string{path})[inferPathKey(path)]
}

// stemNodesOf is stemNodes for many paths at once, grouped by stem: the keys
// of every stem go to the database in a few batched lookups, not one lookup
// per file.
func (g *Graph) stemNodesOf(domain string, paths []string) map[string][]store.NodeRow {
	types := g.codeTypeCandidates()
	wanted := map[string]bool{}
	var keys []string
	for _, path := range paths {
		stem := inferPathKey(path)
		if wanted[stem] {
			continue
		}
		wanted[stem] = true
		for _, t := range types {
			keys = append(keys, typedNodeKeyFromFile(domain, path, t))
			for _, e := range stemExts {
				keys = append(keys, extKeptNodeKey(domain, stem+e, t))
			}
		}
	}
	out := map[string][]store.NodeRow{}
	const batch = 400
	for i := 0; i < len(keys); i += batch {
		end := i + batch
		if end > len(keys) {
			end = len(keys)
		}
		nodes, _, err := g.store.GetNodesByKeys(keys[i:end])
		if err != nil {
			continue
		}
		for _, n := range nodes {
			if n.Layer != "code" || n.FilePath == "" || !pathHasStemExt(n.FilePath) {
				continue
			}
			if stem := inferPathKey(n.FilePath); wanted[stem] {
				out[stem] = append(out[stem], n)
			}
		}
	}
	return out
}

// stemFiles are the files of path's stem this resolve knows to exist: those
// with an active node and those the resolve holds a reading of.
func (g *Graph) stemFiles(domain, path string) []string {
	stem := inferPathKey(path)
	seen := map[string]bool{}
	var out []string
	add := func(f string) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	for _, n := range g.stemNodes(domain, path) {
		add(n.FilePath)
	}
	if ft := g.fileTypes; ft != nil {
		if ft.stems == nil {
			ft.stems = map[string][]string{}
			for f := range g.scanFileIndex.byPath {
				if pathHasStemExt(f) {
					st := inferPathKey(f)
					ft.stems[st] = append(ft.stems[st], f)
				}
			}
		}
		for _, f := range ft.stems[stem] {
			add(f)
		}
	} else {
		for f := range g.scanFileIndex.byPath {
			if pathHasStemExt(f) && inferPathKey(f) == stem {
				add(f)
			}
		}
	}
	sort.Strings(out)
	return out
}

// plainKeyOwner is the file of path's stem that holds the plain key: path
// itself unless a known file of the stem precedes it.
func (g *Graph) plainKeyOwner(domain, path string) string {
	best := path
	for _, f := range g.stemFiles(domain, path) {
		if f != path && plainKeyPrecedes(f, best) {
			best = f
		}
	}
	return best
}

// displacedNode is a node that left the plain key of its stem.
type displacedNode struct {
	id   int64
	file string
}

// SettleStemKeys gives the plain key of every stem the files name to the file
// that holds it by plainKeyPrecedes, and the extension key to the others, moving
// the nodes that stand under the other spelling (each move is one node_rekey).
// files are files known to exist (a resolve's readings); the active nodes
// stand for the rest. It runs before a resolve names any node, so the file that
// turns up later takes the plain key from the node that held it, and its new
// node is born under that key. It returns the number of nodes moved.
func (g *Graph) SettleStemKeys(domainKey string, files []string, revisionID int64) (int, error) {
	moved, err := g.settleStemKeys(domainKey, files, true, revisionID)
	return len(moved), err
}

// SettleStemKeysOfDeleted is SettleStemKeys after files were deleted from the
// tree: their stems are settled among the files that remain (the deleted files
// are not among the files known to exist, and their nodes are no longer active).
func (g *Graph) SettleStemKeysOfDeleted(domainKey string, deleted []string, revisionID int64) (int, error) {
	moved, err := g.settleStemKeys(domainKey, deleted, false, revisionID)
	return len(moved), err
}

func (g *Graph) settleStemKeys(domainKey string, files []string, live bool, revisionID int64) ([]displacedNode, error) {
	byStem := map[string][]string{}
	for _, f := range files {
		if pathHasStemExt(f) {
			byStem[inferPathKey(f)] = append(byStem[inferPathKey(f)], f)
		}
	}
	stems := make([]string, 0, len(byStem))
	for st := range byStem {
		stems = append(stems, st)
	}
	sort.Strings(stems)
	var displaced []displacedNode
	firsts := make([]string, 0, len(stems))
	for _, st := range stems {
		firsts = append(firsts, byStem[st][0])
	}
	stemNodes := g.stemNodesOf(domainKey, firsts)
	for _, st := range stems {
		known := byStem[st]
		nodes := stemNodes[st]
		if len(nodes) == 0 {
			continue
		}
		owner := ""
		consider := func(f string) {
			if owner == "" || plainKeyPrecedes(f, owner) {
				owner = f
			}
		}
		if live {
			for _, f := range known {
				consider(f)
			}
		}
		for _, n := range nodes {
			consider(n.FilePath)
		}
		sort.Slice(nodes, func(i, j int) bool { return nodes[i].NodeKey < nodes[j].NodeKey })
		var toPlain []store.NodeRow
		for _, n := range nodes {
			if n.FilePath == owner {
				toPlain = append(toPlain, n)
				continue
			}
			want := extKeptNodeKey(domainKey, n.FilePath, n.NodeType)
			if n.NodeKey == want {
				continue
			}
			if _, err := g.store.GetNodeIDByKey(want); err == nil {
				continue
			}
			if err := g.store.RekeyNode(n.NodeID, n.NodeKey, want, n.FilePath, revisionID); err != nil {
				return displaced, err
			}
			displaced = append(displaced, displacedNode{id: n.NodeID, file: n.FilePath})
		}
		for _, n := range toPlain {
			want := typedNodeKeyFromFile(domainKey, n.FilePath, n.NodeType)
			if n.NodeKey == want {
				continue
			}
			if _, err := g.store.GetNodeIDByKey(want); err == nil {
				// A retired node (of a deleted file) still goes by the plain key:
				// it gives the key up in the same move.
				held, err := g.store.GetNodeByKey(want)
				if err != nil || held.Status == "active" || held.FilePath == "" || !pathHasStemExt(held.FilePath) {
					continue
				}
				away := extKeptNodeKey(domainKey, held.FilePath, held.NodeType)
				if _, err := g.store.GetNodeIDByKey(away); err == nil {
					continue
				}
				if err := g.store.RekeyNodeDisplacing(n.NodeID, n.NodeKey, want, n.FilePath, revisionID, away); err != nil {
					return displaced, err
				}
				continue
			}
			if err := g.store.RekeyNode(n.NodeID, n.NodeKey, want, n.FilePath, revisionID); err != nil {
				return displaced, err
			}
		}
	}
	if len(displaced) > 0 {
		g.detResetNameIndex()
	}
	return displaced, nil
}

// importerReadings are the readings of the files whose nodes have an active
// edge into a node that just left the plain key: an extension-less import of
// the stem now means the file that holds the plain key, and only the importer's
// own reading says which of its edges came from such a specifier. The readings
// are the ones the resolve would use for the file (the scan's newest at the
// file's blob; the structural phase's standing row), minus the files the
// resolve already holds.
func (g *Graph) importerReadings(domainKey string, displaced []displacedNode, have map[string]bool, role string) []store.ExtractionRow {
	return g.edgeSourceReadings(domainKey, displaced, true, have, role)
}

// restoredFileReaders are the readings of the files that state an edge into the
// node of a file that is back: the file's node was retired when the file went,
// with every edge that touched it, and the files that state those edges are
// unchanged, so nothing reads them again. held are the files the resolve holds
// a reading of; the ones with a node that is not active are the files that
// came back. Same readings as importerReadings, taken from the inactive edges.
func (g *Graph) restoredFileReaders(domainKey string, held []string, have map[string]bool, role string) []store.ExtractionRow {
	if len(held) == 0 {
		return nil
	}
	heldSet := make(map[string]bool, len(held))
	for _, f := range held {
		heldSet[f] = true
	}
	nodes, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, Layer: "code"})
	if err != nil {
		return nil
	}
	var back []displacedNode
	for _, n := range nodes {
		if n.Status != "active" && n.FilePath != "" && heldSet[n.FilePath] {
			back = append(back, displacedNode{id: n.NodeID, file: n.FilePath})
		}
	}
	if len(back) == 0 {
		return nil
	}
	return g.edgeSourceReadings(domainKey, back, false, have, role)
}

func (g *Graph) edgeSourceReadings(domainKey string, displaced []displacedNode, active bool, have map[string]bool, role string) []store.ExtractionRow {
	var standing map[string]store.ExtractionRow
	if role != "" {
		rows, err := g.store.ListStandingExtractionsByRole(domainKey, role)
		if err != nil {
			return nil
		}
		standing = map[string]store.ExtractionRow{}
		for _, r := range rows {
			standing[r.FilePath] = r // oldest first: the newest wins
		}
	}
	on := active
	var out []store.ExtractionRow
	for _, d := range displaced {
		edges, err := g.store.ListEdges(store.EdgeFilter{ToNodeID: d.id, Active: &on})
		if err != nil {
			continue
		}
		for _, e := range edges {
			from, err := g.store.GetNodeByID(e.FromNodeID)
			if err != nil || from.FilePath == "" || from.FilePath == d.file || have[from.FilePath] {
				continue
			}
			have[from.FilePath] = true
			if role != "" {
				if r, ok := standing[from.FilePath]; ok && (r.Status == "extracted" || r.Status == "resolved") {
					r.Status = "extracted"
					out = append(out, r)
				}
				continue
			}
			blob, err := g.treeBlob(from.FilePath)
			if err != nil || blob == "" {
				continue
			}
			if r, err := g.store.NewestScanExtractionAtBlob(domainKey, from.FilePath, blob); err == nil && r != nil && (r.Status == "extracted" || r.Status == "resolved") {
				r.Status = "extracted"
				out = append(out, *r)
			}
		}
	}
	return out
}

// hasModuleExt reports whether the path already names a file an import can
// stand for.
func hasModuleExt(path string) bool {
	for _, ext := range moduleExts {
		if strings.HasSuffix(path, ext) {
			return true
		}
	}
	return false
}

// storedReadingOf finds the newest scan-owned reading stored for the file a
// path names, made from the content the file has now, in any revision. It
// returns the real file and the type that reading states (which may be "");
// ("", "") when there is none. The path may lack its extension.
func (g *Graph) storedReadingOf(domainKey, path string) (string, string) {
	if g.fileTypes == nil || path == "" {
		return "", ""
	}
	if r, ok := g.fileTypes.stored[path]; ok {
		return r.file, r.typ
	}
	var out storedReading
	for _, file := range pathCandidates(path) {
		blob, err := g.treeBlob(file)
		if err != nil || blob == "" {
			continue
		}
		row, err := g.store.NewestScanExtractionAtBlob(domainKey, file, blob)
		if err != nil {
			continue
		}
		if row == nil {
			// Only votes: the type most of them state.
			votes, err := g.store.ScanVoteRowsAtBlob(domainKey, file, blob)
			if err != nil || len(votes) == 0 {
				continue
			}
			out = storedReading{file: file, typ: g.voteMajorityType(domainKey, file, votes)}
			break
		}
		var facts []Fact
		if row.FromType == "" && row.FactsJSON != "" {
			_ = json.Unmarshal([]byte(normalizeFacts(row.FactsJSON)), &facts)
		}
		out = storedReading{file: file, typ: g.fileStatedType(row.FromType, facts)}
		break
	}
	g.fileTypes.stored[path] = out
	return out.file, out.typ
}

// voteMajorityType is the type most vote rows state for a file; "" when none
// states one. On a tie the type the file's node has wins if it is among the
// tied; otherwise the smallest name, so the answer does not depend on order.
func (g *Graph) voteMajorityType(domainKey, file string, votes []store.ExtractionRow) string {
	counts := map[string]int{}
	for _, v := range votes {
		var facts []Fact
		if v.FromType == "" && v.FactsJSON != "" {
			_ = json.Unmarshal([]byte(normalizeFacts(v.FactsJSON)), &facts)
		}
		if t := g.fileStatedType(v.FromType, facts); t != "" {
			counts[t]++
		}
	}
	top := 0
	for _, c := range counts {
		if c > top {
			top = c
		}
	}
	var tied []string
	for t, c := range counts {
		if c == top && c > 0 {
			tied = append(tied, t)
		}
	}
	if len(tied) == 0 {
		return ""
	}
	sort.Strings(tied)
	if len(tied) > 1 {
		if n := g.codeNodeOfFile(domainKey, file); n != nil && n.FilePath == file {
			for _, t := range tied {
				if t == n.NodeType {
					return t
				}
			}
		}
	}
	return tied[0]
}

// readingOfFile is step 1: the real file a path names and the type the model's
// reading of its current content states. Both are "" when no reading is in
// hand; the type alone is "" when the reading states none.
func (g *Graph) readingOfFile(domainKey, path string) (string, string) {
	if g.fileTypes == nil {
		return "", ""
	}
	if g.fileTypes.model {
		for _, file := range pathCandidates(path) {
			if t, ok := g.fileTypes.own[file]; ok {
				return file, t
			}
		}
		if file := g.importTargetFile(path); file != "" {
			return file, g.scanFileIndex.stated[file]
		}
	}
	return g.storedReadingOf(domainKey, path)
}

// knownFile maps a path that may lack its extension to the real file the graph
// knows for it: one this resolve indexed or read, one a stored reading names,
// or the file of the node that already stands for it. "" when nothing knows.
//
// The checkout is deliberately not asked: the stored paths of nodes are
// repaired against it (matchSourcePath), but an import binds only to what the
// scan index, the scope and the importer's language group let it see.
func (g *Graph) knownFile(domainKey, path string) string {
	if file := g.importTargetFile(path); file != "" {
		return file
	}
	if file, _ := g.readingOfFile(domainKey, path); file != "" {
		return file
	}
	// The node's own path, unless it is itself the extension-less spelling an
	// earlier resolve wrote.
	if n := g.codeNodeOfFile(domainKey, path); n != nil && n.FilePath != inferPathKey(n.FilePath) &&
		inferPathKey(n.FilePath) == inferPathKey(path) {
		return n.FilePath
	}
	return ""
}

// importReferencePath keeps an explicit filename when it exists. Otherwise
// the legacy JS/TS spelling can name the source behind a transpiled import.
func (g *Graph) importReferencePath(domain, spec string) (keyPath, file string) {
	if file := g.knownFile(domain, spec); file != "" {
		return file, file
	}
	for _, ext := range moduleExts {
		if strings.HasSuffix(spec, ext) {
			spec = strings.TrimSuffix(spec, ext)
			if file := g.knownFile(domain, spec); file != "" {
				return file, file
			}
			break
		}
	}
	return spec, ""
}

// fileKey is the key of the node of the source file a path names, by the rule
// above. suggested is step 4 ("" = provider).
func (g *Graph) fileKey(domainKey, path, suggested string) string {
	if t := g.statedFileNodeType(domainKey, path); t != "" {
		return g.typedFileKey(domainKey, path, t)
	}
	if n := g.codeNodeOfFile(domainKey, path); n != nil {
		return n.NodeKey
	}
	return g.typedFileKey(domainKey, path, suggested)
}

func (g *Graph) statedFileNodeType(domain, path string) string {
	if _, t := g.readingOfFile(domain, path); t != "" {
		return t
	}
	return g.structuralTypeOf(domain, path)
}

// ownFileKey is the key the facts of the file being resolved go by: decided
// once per file and resolve (decideOwnFileKey), whatever type a single fact
// carries. Outside the per-file loop it is the key the type names.
func (g *Graph) ownFileKey(domainKey, filePath, factType string) string {
	if g.fileTypes != nil {
		if k := g.fileTypes.ownKeys[filePath]; k != "" {
			return k
		}
	}
	return g.typedFileKey(domainKey, filePath, factType)
}

// decideOwnFileKey fixes the key of a file's own facts for this resolve and
// returns the node type it carries.
func (g *Graph) decideOwnFileKey(domainKey, filePath, suggested string) string {
	if g.fileTypes == nil {
		return suggested
	}
	if k := g.fileTypes.ownKeys[filePath]; k != "" {
		return extractNodeType(k)
	}
	if suggested == "" {
		return ""
	}
	k := canonicalNodeKey(g.fileKey(domainKey, filePath, suggested))
	g.fileTypes.ownKeys[filePath] = k
	return extractNodeType(k)
}
