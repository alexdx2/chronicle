package graph

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/gitutil"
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
//  1. what the model's reading of the file states (file-level from_type, else
//     derived from its facts — fileNodeType). The reading is the one this
//     resolve holds, else the newest scan-owned reading stored for the file at
//     its current blob in any revision, so an importer's rescan sees the type
//     the file's own scan saw;
//  2. else the type the file's active node already has;
//  3. else the structural default, or what the class name suggests.
//
// A resolve with no model reading in hand (the structural phase, the manifest
// pass, a restored snapshot) therefore never changes the type of an existing
// node, and a second node is never minted for a file that has an active one.

// moduleExts are the extensions an import specifier may stand for.
var moduleExts = []string{".ts", ".tsx", ".js", ".jsx"}

// fileTypes is the state of the rule for one resolve.
type fileTypes struct {
	// readings: the resolve holds model readings (a scan's own resolve, not a
	// role-scoped or deterministic one).
	readings bool
	// own: file -> the type the reading this resolve holds states ("" = the
	// reading says nothing about the file).
	own map[string]string
	// ownKeys: file -> the key its own facts go by in this resolve.
	ownKeys map[string]string
	// stored memoizes storedReading by the path asked for.
	stored map[string]storedReading
}

type storedReading struct{ file, typ string }

func (g *Graph) fileTypesBegin(readings bool) func() {
	g.fileTypes = &fileTypes{
		readings: readings,
		own:      map[string]string{},
		ownKeys:  map[string]string{},
		stored:   map[string]storedReading{},
	}
	return func() { g.fileTypes = nil }
}

// noteOwnReading records what this resolve's reading of a file states. The
// first reading of a file that states a type decides (the phase-1 row comes
// before a flow row of the same file).
func (g *Graph) noteOwnReading(filePath, typ string) {
	if g.fileTypes == nil || !g.fileTypes.readings {
		return
	}
	if cur, ok := g.fileTypes.own[filePath]; !ok || cur == "" {
		g.fileTypes.own[filePath] = typ
	}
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
	keys := make([]string, 0, len(types))
	for _, t := range types {
		k := typedNodeKeyFromFile(domainKey, path, t)
		if qualifiedNameOf(k) == "" {
			return nil
		}
		keys = append(keys, k)
	}
	nodes, _, err := g.store.GetNodesByKeys(keys)
	if err != nil {
		return nil
	}
	var best *store.NodeRow
	for i := range nodes {
		n := &nodes[i]
		if n.Layer != "code" {
			continue
		}
		if best == nil || (best.FilePath == "" && n.FilePath != "") {
			best = n
		}
	}
	return best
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
// returns the real file and the type that reading states; ("", "") when there
// is none. The path may lack its extension.
func (g *Graph) storedReadingOf(domainKey, path string) (string, string) {
	if g.fileTypes == nil || path == "" {
		return "", ""
	}
	if r, ok := g.fileTypes.stored[path]; ok {
		return r.file, r.typ
	}
	candidates := []string{path}
	if !hasModuleExt(path) {
		for _, ext := range moduleExts {
			candidates = append(candidates, path+ext)
		}
	}
	var out storedReading
	root := ProjectRoot()
	for _, file := range candidates {
		blob, err := gitutil.FileBlobSHA(root, file)
		if err != nil || blob == "" {
			continue
		}
		row, err := g.store.NewestScanExtractionAtBlob(domainKey, file, blob)
		if err != nil || row == nil {
			continue
		}
		var facts []Fact
		if row.FromType == "" && row.FactsJSON != "" {
			_ = json.Unmarshal([]byte(normalizeFacts(row.FactsJSON)), &facts)
		}
		out = storedReading{file: file, typ: g.fileNodeType(row.FromType, facts)}
		break
	}
	g.fileTypes.stored[path] = out
	return out.file, out.typ
}

// readingOfFile is step 1: the real file a path names and the type the model's
// reading of it states. Both are "" when no reading is in hand.
func (g *Graph) readingOfFile(domainKey, path string) (string, string) {
	if g.fileTypes == nil || !g.fileTypes.readings {
		return "", ""
	}
	candidates := []string{path}
	if !hasModuleExt(path) {
		for _, ext := range moduleExts {
			candidates = append(candidates, path+ext)
		}
	}
	for _, file := range candidates {
		if t, ok := g.fileTypes.own[file]; ok {
			return file, t
		}
	}
	if file := g.importTargetFile(path); file != "" {
		return file, g.scanFileIndex.byPath[file]
	}
	return g.storedReadingOf(domainKey, path)
}

// knownFile maps a path that may lack its extension to the real file the graph
// knows for it: one this resolve indexed or read, one a stored reading names,
// or the file of the node that already stands for it. "" when nothing knows.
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

// fileKey is the key of the node of the source file a path names, by the rule
// above. suggested is step 3: the structural default or the type a class name
// suggests ("" = provider).
func (g *Graph) fileKey(domainKey, path, suggested string) string {
	if g.fileTypes != nil && g.fileTypes.readings {
		if _, t := g.readingOfFile(domainKey, path); t != "" {
			return typedNodeKeyFromFile(domainKey, path, t)
		}
		if n := g.codeNodeOfFile(domainKey, path); n != nil {
			return n.NodeKey
		}
		return typedNodeKeyFromFile(domainKey, path, suggested)
	}
	// No model reading in hand. A node that stands for the file keeps its
	// type; a placeholder an import left behind (no file path yet) takes the
	// type the structural reading gives the file when it is finally read.
	n := g.codeNodeOfFile(domainKey, path)
	if n != nil && n.FilePath != "" {
		return n.NodeKey
	}
	if file := g.importTargetFile(path); file != "" {
		if t := g.scanFileIndex.byPath[file]; t != "" {
			return typedNodeKeyFromFile(domainKey, path, t)
		}
	}
	if n != nil {
		return n.NodeKey
	}
	return typedNodeKeyFromFile(domainKey, path, suggested)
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
	return typedNodeKeyFromFile(domainKey, filePath, factType)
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
