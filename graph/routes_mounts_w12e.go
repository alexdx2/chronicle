package graph

import (
	"strings"
)

// Mount facts, round W12e (spec W12e E1..E4).
//
// E1: a fact that states the child's own prefix, written on the child's own declaration (or its own-prefix option),
// is what the engine already composes for the child: it is confirmed and nothing is applied, whether or not another
// statement of the code mounts the child.

// statesOwnPrefix says the fact's statement is the declaration of the child it names (or holds the child's own
// prefix option) and the segments the fact states are on the child's own way as the engine composed it.
func (mv *mountVerifier) statesOwnPrefix(v verifiedMount) bool {
	if v.child == nil || v.child.file != v.file {
		return false
	}
	cf := mv.g.mountFile(v.file)
	if cf == nil {
		return false
	}
	so, eo := mv.declStatementSpan(cf, v.f.Line)
	lo, hi := cf.LineOf(so), cf.LineOf(maxI(eo-1, so))
	declared := v.child.lo >= lo && v.child.lo <= hi
	if !declared {
		node, _ := mv.childMounts(v)
		if node >= 0 && node < len(mv.m.Nodes) {
			n := mv.m.Nodes[node]
			declared = n.Own != nil && n.OwnSite.File == v.file && n.OwnSite.Line >= lo && n.OwnSite.Line <= hi
		}
	}
	return declared && mv.engineComposesChild(v)
}

// ownPrefixWhy is the ledger text of E1.
func ownPrefixWhy(v verifiedMount) string {
	return "the statement is the declaration of " + v.child.name + ", whose own prefix /" + strings.Join(v.segs, "/") + " the engine composes"
}

// attachLocal finds the scope the reader made of a local the statement declares (a group call that took its parent
// router as an argument, spec W12e E2): the one value or variable of that name in the file that the reader made from such a call.
func (mv *mountVerifier) attachLocal(d childDecl) childDecl {
	found := -1
	made := map[int]bool{}
	for _, mt := range mv.m.Mounts {
		if mt.Gen {
			made[mt.To] = true
		}
	}
	for i, n := range mv.m.Nodes {
		if made[i] && n.File == d.file && n.Name == d.name && (n.Kind == "var" || n.Kind == "value") {
			if found >= 0 {
				return d // two scopes of that name in the file: none is the child
			}
			found = i
		}
	}
	d.node = found
	return d
}
