package viewmodel

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/manifestkind"
	"github.com/alexdx2/chronicle-core/store"
)

// maxC1Actors is how many actor cards a C1 draws before "+N actors".
const maxC1Actors = 12

// ExternalClassGroupKey is the group key of an external-class card:
// "external:" + the class with spaces folded to dashes.
func ExternalClassGroupKey(c manifestkind.ExternalClass) string {
	return "external:" + strings.ReplaceAll(string(c), " ", "-")
}

// ExternalClassGroup builds the collapsed class card for the external
// systems of one class: the class title as name, the distinct system count
// in Stats, and the first three names (sorted, then ", +N") as the note.
func ExternalClassGroup(c manifestkind.ExternalClass, names []string) VGroup {
	title := string(c)
	switch c {
	case manifestkind.ExternalVendor:
		title = "Vendors"
	case manifestkind.ExternalOutside:
		title = "Outside the fleet"
	case manifestkind.ExternalUnresolved:
		title = "Unresolved"
	}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	note := strings.Join(sorted[:min(3, len(sorted))], ", ")
	if len(sorted) > 3 {
		note += fmt.Sprintf(", +%d", len(sorted)-3)
	}
	return VGroup{
		Key:   ExternalClassGroupKey(c),
		Name:  title,
		Kind:  GroupKindExternalClass,
		Stats: map[string]int{"systems": len(names)},
		Note:  note,
	}
}

// c1Input is what applyC1Product needs from buildView: the domain's own
// (non-foreign) in-view nodes and edges, and how to weigh an edge.
type c1Input struct {
	Domain     string
	Nodes      []*store.NodeRow // this domain's nodes, in view
	Edges      []store.EdgeRow
	NodeByID   map[int64]*store.NodeRow
	InView     map[int64]bool
	EdgePasses func(*store.EdgeRow) bool
	EdgeSum    map[int64]store.EvidenceSummary
}

func isProductNode(n *store.NodeRow) bool { return n.Layer == "ui" && n.NodeType == "product" }
func isActorNode(n *store.NodeRow) bool   { return n.Layer == "ui" && n.NodeType == "actor" }

func metaString(meta, key string) string {
	var m map[string]any
	if meta == "" || json.Unmarshal([]byte(meta), &m) != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// productExternals reads the manifest's externals: block, which the scanner
// stores on the product node as a JSON string inside the metadata JSON.
func productExternals(product *store.NodeRow) (vendors, suffixes []string) {
	if product == nil {
		return nil, nil
	}
	raw := metaString(product.Metadata, "externals_json")
	if raw == "" {
		return nil, nil
	}
	var ex struct {
		Vendors          []string `json:"vendors"`
		InternalSuffixes []string `json:"internal_suffixes"`
	}
	if json.Unmarshal([]byte(raw), &ex) != nil {
		return nil, nil
	}
	return ex.Vendors, ex.InternalSuffixes
}

// applyC1Product draws the C1 of the product model: the system box named
// after the product, one card per actor, and external systems folded into
// class cards. Product and actor nodes themselves are never cards.
//
// An actor's card is a group keyed by the actor node's own key, so its node
// cannot stay in View.Nodes as a hidden entry: renderers drop every arrow
// that touches a hidden node key, and that would drop the actor's arrow.
// Such actors leave View.Nodes and come back as the returned summary
// entries (reason "declared"), which the caller adds to View.Hidden.
func applyC1Product(view *View, in c1Input) []HiddenEntry {
	var box *VGroup
	for i := range view.Groups {
		if view.Groups[i].Key == in.Domain {
			box = &view.Groups[i]
		}
	}
	if box == nil {
		return nil
	}
	vnode := map[string]*VNode{}
	for i := range view.Nodes {
		vnode[view.Nodes[i].Key] = &view.Nodes[i]
	}
	hidden := map[string]bool{}
	hide := func(key, reason string) {
		if vn := vnode[key]; vn != nil {
			hideNode(vn, reason)
			hidden[key] = true
		}
	}

	var product *store.NodeRow
	var actors []*store.NodeRow
	for _, n := range in.Nodes {
		switch {
		case isProductNode(n):
			if product == nil || n.NodeKey < product.NodeKey {
				product = n
			}
		case isActorNode(n):
			actors = append(actors, n)
		}
	}
	sort.Slice(actors, func(i, j int) bool { return actors[i].NodeKey < actors[j].NodeKey })

	// ---- product box and actors ----
	for _, n := range in.Nodes {
		if isProductNode(n) {
			hide(n.NodeKey, "declared")
		}
	}
	if product != nil {
		box.Name, box.Kind = product.Name, GroupKindProduct
	}
	var shownActors []string // names of actors drawn as cards
	cardKeys := map[string]bool{}
	var actorEdges []VEdge // added after stripEdgesTouching: the hidden node is not the card
	for i, a := range actors {
		if i >= maxC1Actors {
			hide(a.NodeKey, reasonBudget)
			continue
		}
		shownActors = append(shownActors, a.Name)
		cardKeys[a.NodeKey] = true
		screens := 0
		for _, n := range in.Nodes {
			if n.Layer != "ui" || n.NodeType != "screen" {
				continue
			}
			for _, k := range []string{"actor", "role"} {
				if v := metaString(n.Metadata, k); v != "" && actorMatches(a, v) {
					screens++
					break
				}
			}
		}
		g := VGroup{Key: a.NodeKey, Name: a.Name, Kind: GroupKindActor, Stats: map[string]int{}}
		if screens > 0 {
			g.Stats["screens"] = screens
		}
		view.Groups = append(view.Groups, g)
		actorEdges = append(actorEdges, VEdge{From: a.NodeKey, To: in.Domain, Kind: "uses", Label: "uses", Weight: 1, Derivation: "synthesized"})
	}
	if extra := len(actors) - maxC1Actors; extra > 0 {
		view.Notes = append(view.Notes, fmt.Sprintf("+%d actors", extra))
	}

	if len(cardKeys) > 0 {
		kept := view.Nodes[:0]
		for _, n := range view.Nodes {
			if !cardKeys[n.Key] {
				kept = append(kept, n)
			}
		}
		view.Nodes = kept
		vnode = map[string]*VNode{} // pointers into the old slice are stale
		for i := range view.Nodes {
			vnode[view.Nodes[i].Key] = &view.Nodes[i]
		}
	}

	// ---- external classes ----
	vendors, suffixes := productExternals(product)
	local := map[string]bool{}
	for _, n := range in.Nodes {
		if n.Layer == "code" {
			local[strings.ToLower(n.Name)] = true
		}
	}
	opts := manifestkind.ExternalOpts{Vendors: vendors, InternalSuffixes: suffixes, LocalNames: local}

	type classAgg struct {
		names map[string]bool
		arrow map[string]*VEdge         // edge kind -> arrow
		kinds map[string]map[int64]bool // edge kind -> distinct systems
	}
	classes := map[manifestkind.ExternalClass]*classAgg{}
	classOf := map[int64]manifestkind.ExternalClass{}
	for i := range in.Edges {
		e := &in.Edges[i]
		from, to := in.NodeByID[e.FromNodeID], in.NodeByID[e.ToNodeID]
		if from == nil || to == nil || to.NodeType != "external_system" || from.DomainKey != in.Domain || !in.InView[from.NodeID] || !in.InView[to.NodeID] {
			continue
		}
		if !in.EdgePasses(e) {
			continue
		}
		cl, ok := classOf[to.NodeID]
		if !ok {
			cl = manifestkind.ClassifyExternal(to.Name, opts)
			classOf[to.NodeID] = cl
			if cl == manifestkind.ExternalNoise {
				hide(to.NodeKey, "noise:identifier")
			} else {
				hide(to.NodeKey, "classified")
			}
		}
		if cl == manifestkind.ExternalNoise {
			continue
		}
		ca := classes[cl]
		if ca == nil {
			ca = &classAgg{names: map[string]bool{}, arrow: map[string]*VEdge{}, kinds: map[string]map[int64]bool{}}
			classes[cl] = ca
		}
		ca.names[to.Name] = true
		kind := "CALLS_SERVICE"
		if e.EdgeType == "PUBLISHES_TOPIC" || e.EdgeType == "CONSUMES_TOPIC" {
			kind = e.EdgeType
		}
		ve := ca.arrow[kind]
		if ve == nil {
			ve = &VEdge{From: in.Domain, To: ExternalClassGroupKey(cl), Kind: kind, Transport: "http"}
			if kind == "CONSUMES_TOPIC" {
				ve.From, ve.To = ve.To, ve.From
			}
			if kind != "CALLS_SERVICE" {
				ve.Transport = edgeTransport(e, in.NodeByID)
			}
			ca.arrow[kind] = ve
			ca.kinds[kind] = map[int64]bool{}
		}
		ve.Weight++
		addEdgeProvenance(ve, e, in.EdgeSum[e.EdgeID])
		ve.CollapsedFrom = append(ve.CollapsedFrom, e.EdgeKey)
		ca.kinds[kind][to.NodeID] = true
	}
	stripEdgesTouching(view, hidden)
	view.Edges = append(view.Edges, actorEdges...)

	order := make([]string, 0, len(classes))
	byKey := map[string]manifestkind.ExternalClass{}
	for cl := range classes {
		k := ExternalClassGroupKey(cl)
		order = append(order, k)
		byKey[k] = cl
	}
	sort.Strings(order)
	for _, k := range order {
		cl, ca := byKey[k], classes[byKey[k]]
		names := make([]string, 0, len(ca.names))
		for n := range ca.names {
			names = append(names, n)
		}
		view.Groups = append(view.Groups, ExternalClassGroup(cl, names))
		kinds := make([]string, 0, len(ca.arrow))
		for kind := range ca.arrow {
			kinds = append(kinds, kind)
		}
		sort.Strings(kinds)
		for _, kind := range kinds {
			ve := ca.arrow[kind]
			ve.Weight = len(ca.kinds[kind])
			if kind == "CALLS_SERVICE" {
				ve.Label = fmt.Sprintf("HTTP ×%d", ve.Weight)
			} else {
				ve.Label = fmt.Sprintf("events ×%d", ve.Weight)
			}
			if cl == manifestkind.ExternalUnresolved && derivationRank(ve.Derivation) < derivationRank("inferred") {
				ve.Derivation = "inferred"
			}
			view.Edges = append(view.Edges, *ve)
		}
	}
	sort.Slice(view.Groups, func(i, j int) bool { return view.Groups[i].Key < view.Groups[j].Key })

	if len(shownActors) == 0 {
		return nil
	}
	sort.Strings(shownActors)
	return []HiddenEntry{{Layer: "ui", Type: "actor", Reason: "declared", Count: len(shownActors), Names: hiddenEntryNames(len(shownActors), shownActors)}}
}

// actorMatches reports whether a screen's actor/role value names the actor:
// by node key, qualified name (the manifest key) or the key's last segment.
func actorMatches(a *store.NodeRow, v string) bool {
	if v == a.NodeKey || v == a.QualifiedName {
		return true
	}
	return v == a.NodeKey[strings.LastIndex(a.NodeKey, ":")+1:]
}
