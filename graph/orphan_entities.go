package graph

import (
	"fmt"
	"strconv"
)

// retireOrphanReferencedEntities retires the endpoints and topics (the
// contract-layer entities that exist because something references them) that
// nothing stands behind any more. A fact retired with its last edge leaves the
// node active when a creation row that names no file, and edges without
// evidence (the flow an endpoint triggered), still read as support: an endpoint
// no controller declares stays on the views with its use case, a topic nobody
// publishes to stays as a channel. The rule (store.OrphanReferencedEntities):
// none of its active edges carries live evidence, and its own live evidence is
// only creation rows without a file. A node declared in a spec or a config (a
// row of its own with a file), or with an edge that is still evidenced, stays.
// Each node that goes is a ledger row with W7-ORPHAN-REFERENCED, and its derived
// flow goes with it as it does when the endpoint's file is read again.
//
// It runs where retirements run (a refresh, a resolve), after reconcileFactNodes:
// a node that reconcile revives has an edge with current evidence
// (store.EdgeHasLiveEvidence), which is also evidence the orphan test counts as
// backing (it counts unrefuted stale rows too, the cascade the same), so a second
// run does not retire what the first revived. Only a node actually retired gets a drop row.
func (g *Graph) retireOrphanReferencedEntities(domainKey string, revisionID int64) error {
	keys, edges, nodes, err := g.store.RetireOrphanReferencedEntities(domainKey, revisionID)
	if err != nil {
		return fmt.Errorf("%s: %w", CodeOrphanReferenced, err)
	}
	for _, key := range keys {
		g.note(Disposition{
			Kind: "node", Stage: StageResolve, Outcome: OutcomeDropped, Code: CodeOrphanReferenced, Result: key,
			Detail: "no live evidence stands behind the entity or its edges (" + strconv.FormatInt(edges, 10) + " edges, " + strconv.FormatInt(nodes, 10) + " nodes retired in this pass)",
		})
	}
	return nil
}
