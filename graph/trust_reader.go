package graph

import "github.com/alexdx2/chronicle-core/store"

// trustReader is what trust derivation reads. The rules in trust.go are
// written once against it, so recalculating one fact and recalculating the
// whole graph cannot give different answers.
type trustReader interface {
	edgeEvidence(edgeID int64) ([]store.EvidenceRow, error)
	nodeEvidence(nodeID int64) ([]store.EvidenceRow, error)
	nodeStatus(nodeID int64) (string, error)
	// activeEdges lists the current active edges that touch the node.
	activeEdges(nodeID int64) []store.EdgeRow
	// nodeUpdated records a status that was just written.
	nodeUpdated(nodeID int64, status string)
}

// storeTrustReader reads each fact when asked. It suits a recalculation of
// one node or edge.
type storeTrustReader struct{ s *store.Store }

func (r storeTrustReader) edgeEvidence(id int64) ([]store.EvidenceRow, error) {
	return r.s.ListEvidenceByEdge(id)
}

func (r storeTrustReader) nodeEvidence(id int64) ([]store.EvidenceRow, error) {
	return r.s.ListEvidenceByNode(id)
}

func (r storeTrustReader) nodeStatus(id int64) (string, error) {
	n, err := r.s.GetNodeByID(id)
	if err != nil {
		return "", err
	}
	return n.Status, nil
}

func (r storeTrustReader) activeEdges(id int64) []store.EdgeRow {
	active := true
	var out []store.EdgeRow
	for _, f := range []store.EdgeFilter{{ToNodeID: id, Active: &active}, {FromNodeID: id, Active: &active}} {
		edges, err := r.s.ListEdges(f)
		if err != nil {
			continue
		}
		out = append(out, edges...)
	}
	return out
}

func (storeTrustReader) nodeUpdated(int64, string) {}

// memTrustReader holds everything in memory for a recalculation of the whole
// graph, which otherwise runs several queries per node and edge.
type memTrustReader struct {
	storeTrustReader
	byEdge, byNode map[int64][]store.EvidenceRow
	status         map[int64]string
	edges          map[int64][]store.EdgeRow
}

func newMemTrustReader(s *store.Store, nodes []store.NodeRow) (*memTrustReader, error) {
	rows, err := s.ListEvidenceAll()
	if err != nil {
		return nil, err
	}
	r := &memTrustReader{
		storeTrustReader: storeTrustReader{s},
		byEdge:           map[int64][]store.EvidenceRow{},
		byNode:           map[int64][]store.EvidenceRow{},
		status:           make(map[int64]string, len(nodes)),
	}
	for _, e := range rows {
		if e.EdgeID != 0 {
			r.byEdge[e.EdgeID] = append(r.byEdge[e.EdgeID], e)
		}
		if e.NodeID != 0 {
			r.byNode[e.NodeID] = append(r.byNode[e.NodeID], e)
		}
	}
	for _, n := range nodes {
		r.status[n.NodeID] = n.Status
	}
	return r, nil
}

// loadActiveEdges reads the active flags. It runs after the edge pass, which
// is what sets them.
func (r *memTrustReader) loadActiveEdges() error {
	active := true
	edges, err := r.s.ListEdges(store.EdgeFilter{Active: &active})
	if err != nil {
		return err
	}
	r.edges = map[int64][]store.EdgeRow{}
	for _, e := range edges {
		r.edges[e.ToNodeID] = append(r.edges[e.ToNodeID], e)
		if e.FromNodeID != e.ToNodeID {
			r.edges[e.FromNodeID] = append(r.edges[e.FromNodeID], e)
		}
	}
	return nil
}

func (r *memTrustReader) edgeEvidence(id int64) ([]store.EvidenceRow, error) {
	return r.byEdge[id], nil
}

func (r *memTrustReader) nodeEvidence(id int64) ([]store.EvidenceRow, error) {
	return r.byNode[id], nil
}

func (r *memTrustReader) nodeStatus(id int64) (string, error) {
	if st, ok := r.status[id]; ok {
		return st, nil
	}
	return r.storeTrustReader.nodeStatus(id) // a closed version, not in the current list
}

func (r *memTrustReader) activeEdges(id int64) []store.EdgeRow { return r.edges[id] }

func (r *memTrustReader) nodeUpdated(id int64, status string) { r.status[id] = status }
