package snapshot

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
)

// LoadOptions configures Load.
type LoadOptions struct {
	// DBPath is where the SQLite file backing the loaded store is created.
	// "" builds it in a fresh temporary directory that the returned closer
	// removes entirely (db file plus its -wal/-shm siblings); a non-empty
	// DBPath is used as-is and is the caller's to delete — the closer still
	// closes the connection, it just leaves the file in place.
	//
	// store.Open(":memory:") is deliberately not used for "": store.Open
	// (store/store.go) opens its *sql.DB with unlimited pooled connections
	// (db.SetMaxOpenConns(0)), and modernc.org/sqlite gives each new
	// physical connection to ":memory:" its own private, schema-less
	// database — a second connection from the pool (any concurrent access
	// at all) sees "no such table: graph_nodes" instead of the data a prior
	// connection just wrote (confirmed empirically against this exact
	// store.Open before writing Load: a goroutine racing a freshly-inserted
	// row via ListNodes hit exactly that error). A throwaway on-disk file in
	// os.MkdirTemp has no such split-brain risk and is just as disposable.
	DBPath string

	// SkipJournalSync opens the store without the sync-on-open replay of the
	// .depbot/events journal next to DBPath. Set it when restoring into a
	// project directory whose journal predates the snapshot: replaying it
	// under the loaded graph would add facts the snapshot does not contain.
	// The caller should then call Store.MarkJournalConsumed.
	SkipJournalSync bool
}

// Load builds a fresh SQLite-backed store from s and returns the *graph.Graph
// over it: nodes, edges (From/To resolved from the snapshot's keys to the
// new store's ids), evidence (node- and edge-attached, BlobSHA included),
// aliases, glossary terms and file coverage are inserted via the store's
// ordinary write methods (UpsertNode, UpsertEdge, AddAlias, UpsertTerm,
// UpsertCoverage, and — for evidence specifically — InsertEvidenceBatch, not
// AddEvidence; see below) — never raw SQL — in the order the store's own
// references require: nodes before the edges that resolve From/To against
// them, both before the evidence that attaches to whichever node or edge id
// they resolved to.
//
// Evidence goes through store.InsertEvidenceBatch rather than a loop of
// AddEvidence. AddEvidence's dedup lookup is a full table scan regardless of
// table size (its WHERE clause wraps every comparison column in COALESCE(...),
// which defeats every index on graph_evidence — confirmed with EXPLAIN QUERY
// PLAN), so N sequential AddEvidence calls cost O(N^2) — the dominant cost at
// snapshot scale, independent of anything else in Load (measured: 16,000
// evidence rows alone took ~47s against an unmodified AddEvidence). Skipping
// the dedup check is safe here specifically: FromStore reads already-
// deduplicated evidence out of a live store, so two entries in one exported
// snapshot can never collide on AddEvidence's own dedup tuple, and Load
// always builds a brand-new, empty store, so there is nothing pre-existing to
// dedupe against either. See InsertEvidenceBatch's own doc comment
// (store/evidence.go) for the fuller version of this, including why the
// general fix belongs in AddEvidence itself, for every caller, not here.
//
// The store never journals: SetJournaling(false) runs before the first
// write and is never turned back on. A snapshot-loaded store is an
// ephemeral, disposable graph built fresh for one review/CI run — not
// something anyone will `chronicle journal flush` out of — and it starts
// with no lamport/actor history of its own to append to coherently.
//
// FromStore (snapshot/export.go) deliberately excludes two kinds of derived
// state so the snapshot doesn't carry recomputable bytes (see
// snapshot/derived.go): trust/confidence/freshness on every node and edge,
// and the evidence backing flow:use_case nodes and their
// TRIGGERS_FLOW/REQUIRES edges. Load restores both, in this order:
//
//  1. DeriveFlows, once per domain named in the header, re-walks the
//     endpoint → controller → INJECTS topology just inserted and regenerates
//     the flow layer's edges and — because it always re-adds an edge's
//     derive-flows evidence, whether or not the edge already existed — their
//     evidence too.
//
//  2. RecalculateAllTrust then recomputes confidence/freshness/trust_score
//     for every node and edge from whatever evidence is now present,
//     matching the original graph's values for anything with surviving
//     (non-derived, or just-regenerated) evidence.
//
//  3. restoreInactiveEdges then re-applies every "active": false the
//     snapshot recorded — both passes above can flip a stale-marked removal
//     back on (see restoreInactiveEdges for exactly how).
//
// The order matters: recomputing trust before DeriveFlows would derive it
// from evidence that doesn't exist yet, and restoring inactive edges before
// either pass would let that pass undo it.
//
// One gap survives this: DeriveFlows only ever backfills evidence for
// EDGES it revisits — ensureFlowNode (graph/derive_flows.go) skips a
// flow:use_case NODE that already exists, by design, for the live-graph
// incremental case. Such a node's own evidence was exactly what the
// snapshot excluded, so after Load it has none, and RecalculateAllTrust
// leaves a node with no evidence exactly as inserted (1.0/1.0/1.0) rather
// than deriving a number from nothing. That node's trust therefore does not
// reproduce whatever the original graph had last derived for it. This is
// inherent to the snapshot format (trust is never stored) combined with
// existing, unmodified DeriveFlows behavior, not something Load can fix
// without either duplicating DeriveFlows' node-creation logic or forcibly
// deleting and recreating every flow node — which would also discard a
// traced (non-derived) flow's real evidence. See the task report for the
// fixture-verified scope of this (flow:use_case nodes, and in principle any
// other node whose entire evidence set was derived).
func Load(s *Snapshot, reg *registry.Registry, opt LoadOptions) (*graph.Graph, func() error, error) {
	if s == nil {
		return nil, nil, fmt.Errorf("snapshot: Load: snapshot is nil")
	}

	dbPath := opt.DBPath
	tempDir := ""
	if dbPath == "" {
		dir, err := os.MkdirTemp("", "chronicle-snapshot-*")
		if err != nil {
			return nil, nil, fmt.Errorf("snapshot: Load: create temp dir: %w", err)
		}
		tempDir = dir
		dbPath = filepath.Join(dir, "chronicle.db")
	}

	openStore := store.Open
	if opt.SkipJournalSync {
		openStore = store.OpenWithoutJournalSync
	}
	st, err := openStore(dbPath)
	if err != nil {
		if tempDir != "" {
			os.RemoveAll(tempDir)
		}
		return nil, nil, fmt.Errorf("snapshot: Load: open store: %w", err)
	}

	closer := func() error {
		closeErr := st.Close()
		if tempDir == "" {
			return closeErr
		}
		if rmErr := os.RemoveAll(tempDir); rmErr != nil {
			if closeErr != nil {
				return fmt.Errorf("snapshot: Load closer: close: %v; remove temp dir: %w", closeErr, rmErr)
			}
			return fmt.Errorf("snapshot: Load closer: remove temp dir: %w", rmErr)
		}
		return closeErr
	}

	// Off before the very first write — see LoadOptions and the package
	// doc comment above for why a snapshot-loaded store never journals.
	st.SetJournaling(false)

	// Nodes and edges, batched into one transaction: at snapshot scale
	// (thousands of rows) the dominant cost is round trips, not row count —
	// every store write method commits its own statement immediately outside
	// a transaction, each one its own fsync under WAL. Batching is a
	// performance necessity here, not a correctness one (SetJournaling above
	// already makes every write a journal no-op, in or out of a transaction).
	// Both maps are filled in by loadNodesAndEdges and read afterward, by
	// collectEvidenceRows and loadAliasesTermsCoverage, to resolve the
	// snapshot's node/edge keys to this store's ids.
	nodeIDs := make(map[string]int64, len(s.Nodes))
	edgeIDs := make(map[string]int64, len(s.Edges))
	if err := st.WithTx(func(tx *store.Store) error {
		return loadNodesAndEdges(tx, s, nodeIDs, edgeIDs)
	}); err != nil {
		closer()
		return nil, nil, fmt.Errorf("snapshot: Load: %w", err)
	}

	// Evidence goes through InsertEvidenceBatch, not a WithTx-wrapped loop of
	// AddEvidence: AddEvidence's dedup lookup is a full table scan (see
	// InsertEvidenceBatch's doc comment in store/evidence.go), making N
	// sequential calls O(N^2) — the dominant cost at snapshot scale.
	// InsertEvidenceBatch manages its own transaction (mirroring
	// CopyLocalState, store/journal_rebuild.go) and therefore needs the
	// top-level store, not a WithTx handle — it cannot be folded into the
	// transaction above.
	if err := st.InsertEvidenceBatch(collectEvidenceRows(s, nodeIDs, edgeIDs)); err != nil {
		closer()
		return nil, nil, fmt.Errorf("snapshot: Load: insert evidence: %w", err)
	}

	// Aliases, glossary terms and file coverage: none of them are on the hot
	// path (aliases and terms are typically a small fraction of node/edge
	// count; coverage is one row per (file, extractor)), so a second,
	// ordinary WithTx batch is enough.
	if err := st.WithTx(func(tx *store.Store) error {
		return loadAliasesTermsCoverage(tx, s, nodeIDs)
	}); err != nil {
		closer()
		return nil, nil, fmt.Errorf("snapshot: Load: %w", err)
	}

	g := graph.New(st, reg)

	// Run DeriveFlows, RecalculateAllTrust, and restoreInactiveEdges inside one
	// transaction: DeriveFlows alone performs thousands of node/edge/evidence
	// writes on large snapshots, which would otherwise pay one fsync per write.
	if err := st.WithTx(func(tx *store.Store) error {
		tg := graph.New(tx, reg)
		for _, domain := range s.Header.Domains {
			if err := tg.DeriveFlows(domain, 0); err != nil {
				return fmt.Errorf("snapshot: Load: derive flows for domain %q: %w", domain, err)
			}
		}
		if err := tg.RecalculateAllTrust(); err != nil {
			return fmt.Errorf("snapshot: Load: recalculate trust: %w", err)
		}
		if err := restoreInactiveEdges(tx, s, edgeIDs); err != nil {
			return fmt.Errorf("snapshot: Load: %w", err)
		}
		return nil
	}); err != nil {
		closer()
		return nil, nil, err
	}

	return g, closer, nil
}

// restoreInactiveEdges re-applies every snapshot edge's recorded
// "active": false, after DeriveFlows and RecalculateAllTrust have both had
// their turn.
//
// Both of those passes can flip an inactive edge back on. The scan pipeline
// never deletes a removed edge: chronicle_stale_mark (store.MarkStaleEdges)
// sets active=0 and stales the edge's evidence, and the snapshot keeps the
// edge with "active": false (spec §4.3). RecalculateEdgeTrust then derives
// status "stale" from that evidence, and store.UpdateEdgeTrust maps every
// status except "removed"/"contradicted" to active=1 — so without this pass
// a stale-marked removal comes back to life in every loaded graph, the
// impact BFS and topic-subscriber queries walk a dependency the code no
// longer has, and a FromStore → Load → FromStore round trip rewrites the
// recorded fact (TestLoad_StaleMarkedEdgeStaysInactive). DeriveFlows does
// the same to a flow edge it re-derives. The live graph those passes would
// be reproducing never ran them after stale-marking, so the snapshot's own
// flag is the faithful answer.
//
// This only ever makes an edge less live, never more: an edge the snapshot
// calls active still goes through the trust model, which deactivates it when
// its evidence says "removed" or "contradicted". So the file is not trusted
// to grant anything (spec §7) — only to record a removal, which it could
// equally express by omitting the edge. UpdateEdgeTrust is used, rather
// than DeactivateEdge, because it is the one store write that sets active
// without touching the edge's evidence: DeactivateEdge also invalidates the
// evidence, which would rewrite "stale" to "invalidated" on re-export. The
// just-recomputed confidence/freshness/trust values are written back
// unchanged; "removed" is passed only because it is the status
// UpdateEdgeTrust maps to active=0.
//
// Fixing UpdateEdgeTrust's own mapping instead would also close the same
// gap in journal replay, but that mapping drives the live incremental-scan
// pipeline too (finalize's needs_review detection reads active edges whose
// evidence went stale), so it is left alone here — see task-18-report.md.
func restoreInactiveEdges(st *store.Store, s *Snapshot, edgeIDs map[string]int64) error {
	for _, e := range s.Edges {
		if e.Active {
			continue
		}
		id, ok := edgeIDs[e.ID]
		if !ok {
			continue
		}
		row, err := st.GetEdgeByKey(e.ID)
		if err != nil {
			return fmt.Errorf("restore inactive edge %q: %w", e.ID, err)
		}
		if !row.Active {
			continue
		}
		if err := st.UpdateEdgeTrust(id, row.Confidence, row.Freshness, row.TrustScore, "removed"); err != nil {
			return fmt.Errorf("restore inactive edge %q: %w", e.ID, err)
		}
	}
	return nil
}

// loadNodesAndEdges writes every node and edge in s into st, via UpsertNode
// and UpsertEdge, filling in nodeIDs/edgeIDs (snapshot key -> this store's
// id) as it goes. Nodes first: UpsertEdge only back-fills a key from an id it
// is given, never the reverse (confirmed by reading its full body), so edges
// must resolve From/To against nodeIDs themselves before calling it.
func loadNodesAndEdges(st *store.Store, s *Snapshot, nodeIDs, edgeIDs map[string]int64) error {
	for _, n := range s.Nodes {
		id, err := st.UpsertNode(store.NodeRow{
			NodeKey:       n.ID,
			Layer:         n.Layer,
			NodeType:      n.Type,
			DomainKey:     n.Domain,
			Name:          n.Name,
			QualifiedName: n.QualifiedName,
			FilePath:      n.File,
			Lang:          n.Lang,
			OwnerKey:      n.Attrs["owner_key"],
			Environment:   n.Attrs["environment"],
			Visibility:    n.Attrs["visibility"],
			SymbolName:    n.Attrs["symbol_name"],
			SupportKind:   n.Attrs["support_kind"],
			RepoName:      n.Attrs["repo_name"],
			Status:        n.Status,
			// Confidence/Freshness/TrustScore are not part of the snapshot
			// format (FromStore never writes them — see Load's doc comment):
			// 1.0 is a neutral placeholder, corrected below for every node
			// RecalculateAllTrust can derive a real value for.
			Confidence: 1.0,
			Freshness:  1.0,
			TrustScore: 1.0,
			Metadata:   metadataOrEmpty(n.Metadata),
		})
		if err != nil {
			return fmt.Errorf("node %q: %w", n.ID, err)
		}
		nodeIDs[n.ID] = id
	}

	for _, e := range s.Edges {
		fromID, ok := nodeIDs[e.From]
		if !ok {
			return fmt.Errorf("edge %q: from-node %q not found in this snapshot", e.ID, e.From)
		}
		toID, ok := nodeIDs[e.To]
		if !ok {
			return fmt.Errorf("edge %q: to-node %q not found in this snapshot", e.ID, e.To)
		}
		id, err := st.UpsertEdge(store.EdgeRow{
			EdgeKey:          e.ID,
			FromNodeID:       fromID,
			ToNodeID:         toID,
			FromNodeKey:      e.From,
			ToNodeKey:        e.To,
			EdgeType:         e.Type,
			DerivationKind:   e.Derivation,
			DependencySource: e.DependencySource,
			ContextKey:       e.Context,
			Active:           e.Active,
			Confidence:       1.0, // see the matching node-side comment above
			Freshness:        1.0,
			TrustScore:       1.0,
			Metadata:         metadataOrEmpty(e.Metadata),
		})
		if err != nil {
			return fmt.Errorf("edge %q: %w", e.ID, err)
		}
		edgeIDs[e.ID] = id
	}

	return nil
}

// collectEvidenceRows builds the full list of store.EvidenceRow values to
// insert (every node's evidence, then every edge's), resolving each owner's
// snapshot key to the id loadNodesAndEdges assigned it in nodeIDs/edgeIDs.
// Older snapshots can contain recomputable signal or flow evidence; skip it
// under the same rules as export.
// Fed to InsertEvidenceBatch — see Load's doc comment for why that, rather
// than a loop of AddEvidence, is what actually inserts them.
func collectEvidenceRows(s *Snapshot, nodeIDs, edgeIDs map[string]int64) []store.EvidenceRow {
	rows := make([]store.EvidenceRow, 0, len(s.Nodes)+len(s.Edges))
	for _, n := range s.Nodes {
		nodeID := nodeIDs[n.ID]
		for _, ev := range n.Evidence {
			if !IsDerivedEvidence(ev.Source, ev.Extractor) {
				rows = append(rows, evidenceRowFrom("node", nodeID, 0, ev))
			}
		}
	}
	for _, e := range s.Edges {
		edgeID := edgeIDs[e.ID]
		for _, ev := range e.Evidence {
			if !IsDerivedEvidence(ev.Source, ev.Extractor) {
				rows = append(rows, evidenceRowFrom("edge", 0, edgeID, ev))
			}
		}
	}
	return rows
}

// loadAliasesTermsCoverage writes every alias (resolved via nodeIDs), every
// glossary term and every file coverage record in s into st.
func loadAliasesTermsCoverage(st *store.Store, s *Snapshot, nodeIDs map[string]int64) error {
	for _, n := range s.Nodes {
		nodeID := nodeIDs[n.ID]
		for _, a := range n.Aliases {
			if _, err := st.AddAlias(store.AliasRow{
				NodeID:     nodeID,
				Alias:      a.Alias,
				AliasKind:  a.Kind,
				Confidence: a.Confidence,
			}); err != nil {
				return fmt.Errorf("alias %q on node %q: %w", a.Alias, n.ID, err)
			}
		}
	}

	for _, t := range s.Terms {
		if _, err := st.UpsertTerm(store.DomainTerm{
			DomainKey:    t.Domain,
			Term:         t.Term,
			Aliases:      t.Aliases,
			AntiPatterns: t.AntiPatterns,
			Description:  t.Description,
			Context:      t.Context,
			Examples:     t.Examples,
		}); err != nil {
			return fmt.Errorf("term %q: %w", t.ID, err)
		}
	}

	// Coverage carries no domain in the canonical format — groupCoverage
	// (snapshot/export.go) folds every domain's file_coverage rows for one
	// path into a single record, so which domain originally produced any
	// one (file, extractor) row is not recoverable from the snapshot. Every
	// row is written under the snapshot's own first header domain (or ""
	// for a domain-less snapshot); ListCoverage("") — what the next
	// FromStore reads back — spans every domain regardless, so this choice
	// does not affect what a later export sees.
	//
	// With several domains, the row goes under the domain of a node that lives
	// in that file, so the restored database matches what scans and refreshes
	// write later (they upsert under the file's real domain); a file no node
	// claims falls back to the first header domain.
	coverageDomain := ""
	if len(s.Header.Domains) > 0 {
		coverageDomain = s.Header.Domains[0]
	}
	var fileDomain map[string]string
	if len(s.Header.Domains) > 1 {
		fileDomain = make(map[string]string, len(s.Nodes))
		// A node that is still active outranks a retired one: the domain that dropped a file keeps its retired
		// nodes in the snapshot, and the domain that includes the file now owns its coverage.
		activeDomain := make(map[string]bool, len(s.Nodes))
		for _, n := range s.Nodes {
			if n.File == "" || n.Domain == "" {
				continue
			}
			active := n.Status == "active"
			prev, ok := fileDomain[n.File]
			if !ok || active && !activeDomain[n.File] || active == activeDomain[n.File] && n.Domain < prev {
				fileDomain[n.File] = n.Domain // deterministic when a file spans domains
				activeDomain[n.File] = active
			}
		}
	}
	for _, c := range s.Coverage {
		domain := coverageDomain
		if d, ok := fileDomain[c.Path]; ok {
			domain = d
		}
		for _, ext := range c.Extractors {
			if err := st.UpsertCoverage(store.CoverageRow{
				DomainKey:        domain,
				FilePath:         c.Path,
				ExtractorID:      ext.ID,
				ExtractorVersion: ext.Version,
				Status:           ext.Status,
				// The extractor's own blob, as recorded: none in a snapshot that
				// predates per-extractor blobs, which must stay unknown rather
				// than become the file's blob. The file's blob is kept apart so
				// an export reproduces the record.
				BlobSHA:     ext.Blob,
				HasFileBlob: true,
				FileBlobSHA: c.Blob,
			}); err != nil {
				return fmt.Errorf("coverage %q/%q: %w", c.Path, ext.ID, err)
			}
		}
	}

	return nil
}

// evidenceRowFrom builds the store.EvidenceRow for one snapshot Evidence
// record attached to a node or edge, for collectEvidenceRows to feed to
// InsertEvidenceBatch. Exactly one of nodeID/edgeID is read on the store
// side, selected by targetKind; the other is ignored, so passing 0 for it is
// harmless.
func evidenceRowFrom(targetKind string, nodeID, edgeID int64, ev Evidence) store.EvidenceRow {
	lineStart, lineEnd, colStart, colEnd := ParseRange(ev.Range)
	polarity := ev.Polarity
	if polarity == "" {
		polarity = "positive"
	}
	return store.EvidenceRow{
		TargetKind:         targetKind,
		NodeID:             nodeID,
		EdgeID:             edgeID,
		SourceKind:         ev.Source,
		FilePath:           ev.File,
		LineStart:          lineStart,
		LineEnd:            lineEnd,
		ColumnStart:        colStart,
		ColumnEnd:          colEnd,
		Locator:            ev.Locator,
		ExtractorID:        ev.Extractor,
		ExtractorVersion:   ev.ExtractorVersion,
		ASTRule:            ev.Rule,
		Confidence:         ev.Confidence,
		EvidenceStatus:     ev.Status,
		EvidencePolarity:   polarity,
		EvidenceUID:        ev.ID,
		Metadata:           "{}",
		BlobSHA:            ev.Blob,
		Assertion:          string(ev.Assertion),
		AssertionKind:      ev.AssertionKind,
		AssertionVersion:   ev.AssertionVersion,
		VerificationStatus: ev.Verification,
	}
}

// metadataOrEmpty turns a snapshot record's possibly-nil Metadata into the
// string store.NodeRow/EdgeRow.Metadata expects — "{}" for nil/empty,
// exactly like the graph_nodes/graph_edges columns' own NOT NULL DEFAULT
// '{}'. The inverse of export.go's rawOrNil.
func metadataOrEmpty(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	return string(raw)
}

// ParseRange reverses export.go's formatRange: "" -> all zero, "L-L" ->
// LineStart/LineEnd only, "L:C-L:C" -> Column{Start,End} too. It is exactly
// the inverse of what formatRange renders, so re-exporting a Load'ed
// evidence row through formatRange reproduces the same Range string again —
// idempotent, though not necessarily identical to whatever LineEnd/ColumnEnd
// the ORIGINAL row had before formatRange's own defaulting collapsed them
// into that string. That distinction is unrecoverable: the snapshot format
// keeps only the rendered Range string, never the four separate ints.
//
// Exported (capitalized only — same body, same file, same logic as the
// unexported parseRange this replaces) so package review's Touched-detection
// (Task 9) can parse an Evidence.Range without a second, independently
// drifting implementation of the same "lineStart-lineEnd" /
// "lineStart:colStart-lineEnd:colEnd" grammar.
func ParseRange(r string) (lineStart, lineEnd, colStart, colEnd int) {
	if r == "" {
		return 0, 0, 0, 0
	}
	left, right, ok := strings.Cut(r, "-")
	if !ok {
		return 0, 0, 0, 0
	}
	if lStr, cStr, hasCol := strings.Cut(left, ":"); hasCol {
		lineStart, _ = strconv.Atoi(lStr)
		colStart, _ = strconv.Atoi(cStr)
		if lStr2, cStr2, hasCol2 := strings.Cut(right, ":"); hasCol2 {
			lineEnd, _ = strconv.Atoi(lStr2)
			colEnd, _ = strconv.Atoi(cStr2)
		}
		return
	}
	lineStart, _ = strconv.Atoi(left)
	lineEnd, _ = strconv.Atoi(right)
	return
}
