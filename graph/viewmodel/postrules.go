package viewmodel

import (
	"fmt"
	"sort"

	"github.com/alexdx2/chronicle-core/graph/salience"
	"github.com/alexdx2/chronicle-core/manifestkind"
)

// Post-rules run once the view's cards, frames and arrows exist: they hide
// what does not answer the preset's question and keep the picture within a
// readability budget. Every hiding goes through hideNode so the node stays
// in View.Nodes (revealable, accounted for in Hidden) and its arrows leave
// View.Edges — an arrow into a hidden card is not data either.

const (
	reasonNoFrame    = "no frame"
	reasonUnowned    = "unowned"
	reasonBudget     = "budget"
	reasonDependency = "dependency"
	reasonDeclared   = "declared"
	reasonLocalEvent = "local event"
	reasonNoise      = "noise:identifier"
)

// PresetBudget is the number of cards (free nodes, framed members and
// collapsed frames together) a preset may draw before the budget demotes
// the least salient ones. A container view (c1/c2/services) answers "who
// talks to whom" and is unreadable past a few dozen boxes; component and
// lens views may go a little wider.
func PresetBudget(preset string) int {
	switch preset {
	case "c1", "c2", "services":
		return 40
	case "c3", "api", "data":
		return 60
	}
	return 60
}

func hideNode(n *VNode, reason string) {
	n.Tier = string(salience.TierDetail)
	n.RenderMode = string(salience.RenderHidden)
	n.SalienceReason = reason
}

// stripEdgesTouching removes arrows that touch any key in hidden.
func stripEdgesTouching(view *View, hidden map[string]bool) {
	if len(hidden) == 0 {
		return
	}
	kept := view.Edges[:0]
	for _, e := range view.Edges {
		if hidden[e.From] || hidden[e.To] {
			continue
		}
		kept = append(kept, e)
	}
	view.Edges = kept
}

// applyFramelessRule hides a node whose policy says collapsed_group but
// which has no frame to collapse into: a package, a repository, a module
// outside any service. Drawn, it would be a card pretending to be a
// container (the fixture's C2 drew 27 package cards in a row).
func applyFramelessRule(view *View, keep map[string]bool) {
	hidden := map[string]bool{}
	for i := range view.Nodes {
		n := &view.Nodes[i]
		if n.RenderMode == string(salience.RenderCollapsedGroup) && n.Group == "" && !n.Boundary && !keep[n.Key] {
			reason := reasonNoFrame
			if n.Type == "package" || n.Type == "repository" {
				reason = reasonDependency
			}
			hideNode(n, reason)
			hidden[n.Key] = true
		}
	}
	stripEdgesTouching(view, hidden)
}

// applyUnownedCodeRule hides, on container views (c2/services), code that
// no service owns: a container view draws containers and their
// conversations, and a component with no container is not a container.
// External systems, boundary and foreign cards and pinned nodes stay.
func applyUnownedCodeRule(view *View, pinned map[string]bool) {
	hidden := map[string]bool{}
	for i := range view.Nodes {
		n := &view.Nodes[i]
		if n.Layer != "code" || n.Group != "" || n.Boundary || n.Domain != "" || pinned[n.Key] {
			continue
		}
		if n.Type == "package" || n.Type == "repository" {
			continue // structure, named by the frame-less rule ("dependency")
		}
		if n.RenderMode == string(salience.RenderHidden) {
			continue
		}
		hideNode(n, reasonUnowned)
		hidden[n.Key] = true
	}
	stripEdgesTouching(view, hidden)
}

// applyLocalChannelRule hides, on container views (c1/c2/services), a topic
// the scan proved to be an in-process or socket event: it is not a
// conversation between containers. Only a recorded "local" class hides; an
// unknown channel is drawn (and says so), and a topic with no recorded class
// is left as it was.
func applyLocalChannelRule(view *View, keep map[string]bool) {
	hidden := map[string]bool{}
	for i := range view.Nodes {
		n := &view.Nodes[i]
		if n.Type != "topic" || n.ChannelClass != "local" || keep[n.Key] || n.RenderMode == string(salience.RenderHidden) {
			continue
		}
		hideNode(n, reasonLocalEvent)
		hidden[n.Key] = true
	}
	stripEdgesTouching(view, hidden)
}

// applyNoiseExternalRule hides, on container views (c2/services), an external
// system the manifest rules classify as noise (a bare identifier, not a
// system): C1 already folds it away, and the views must not disagree.
func applyNoiseExternalRule(view *View, keep map[string]bool, ext manifestkind.ExternalOpts) {
	hidden := map[string]bool{}
	for i := range view.Nodes {
		n := &view.Nodes[i]
		if n.Type != "external_system" || keep[n.Key] || n.RenderMode == string(salience.RenderHidden) {
			continue
		}
		if manifestkind.ClassifyExternal(n.Name, ext) != manifestkind.ExternalNoise {
			continue
		}
		hideNode(n, reasonNoise)
		hidden[n.Key] = true
	}
	stripEdgesTouching(view, hidden)
}

// applyBudget keeps the number of drawn cards within PresetBudget(preset).
// Frames — expanded or collapsed — are containers, not cards: they are
// never demoted and do not count (a graph with ninety services is ninety
// boxes however it is drawn; the budget is about what fills them). Among
// cards the doubtful go first: (1) cards that carry a doubt signal (nodeDoubt; "declared" is not doubt),
// (2) detail before secondary before primary, (3) external systems by
// class, noise < unresolved < outside the fleet < vendor, (4) the fewest
// arrows, (5) the key (reverse, so the order is deterministic). The fact
// quality count is measured before this runs and is not touched by it.
// keep names keys that must stay whatever the budget says (pinned, path
// and focus nodes). Demoted cards are hidden with reason "budget", in
// demotion order (budgetRank), their arrows stripped, and one Note says how
// many and what to do instead. ext classifies the external systems.
func applyBudget(view *View, preset string, keep map[string]bool, ext manifestkind.ExternalOpts, override int) {
	budget := PresetBudget(preset)
	if override > 0 {
		budget = override
	}
	if budget <= 0 {
		return
	}
	var visible []int
	for i := range view.Nodes {
		n := &view.Nodes[i]
		if n.RenderMode == string(salience.RenderHidden) {
			continue
		}
		visible = append(visible, i)
	}
	total := len(visible)
	if total <= budget {
		return
	}
	degree := map[string]int{}
	for _, e := range view.Edges {
		degree[e.From]++
		degree[e.To]++
	}
	tierRank := func(t string) int {
		switch t {
		case string(salience.TierPrimary):
			return 2
		case string(salience.TierSecondary):
			return 1
		}
		return 0
	}
	// classRank orders cards: noise < unresolved < a card that is not an
	// external (no class) < outside the fleet < vendor.
	classRank := func(n *VNode) int {
		if n.Type != "external_system" {
			return 2
		}
		switch manifestkind.ClassifyExternal(n.Name, ext) {
		case manifestkind.ExternalNoise:
			return 0
		case manifestkind.ExternalUnresolved:
			return 1
		case manifestkind.ExternalOutside:
			return 3
		}
		return 4
	}
	signalled := map[string]bool{}
	for _, i := range visible {
		if nodeDoubt(&view.Nodes[i]) {
			signalled[view.Nodes[i].Key] = true
		}
	}
	var candidates []int
	for _, i := range visible {
		if keep[view.Nodes[i].Key] {
			continue
		}
		candidates = append(candidates, i)
	}
	sort.Slice(candidates, func(a, b int) bool {
		na, nb := &view.Nodes[candidates[a]], &view.Nodes[candidates[b]]
		if sa, sb := signalled[na.Key], signalled[nb.Key]; sa != sb {
			return sa
		}
		if ra, rb := tierRank(na.Tier), tierRank(nb.Tier); ra != rb {
			return ra < rb
		}
		if ca, cb := classRank(na), classRank(nb); ca != cb {
			return ca < cb
		}
		if da, db := degree[na.Key], degree[nb.Key]; da != db {
			return da < db
		}
		return na.Key > nb.Key
	})
	excess := total - budget
	hidden := map[string]bool{}
	for _, i := range candidates {
		if excess <= 0 {
			break
		}
		hideNode(&view.Nodes[i], reasonBudget)
		view.Nodes[i].budgetRank = len(hidden) + 1
		hidden[view.Nodes[i].Key] = true
		excess--
	}
	if len(hidden) == 0 {
		return
	}
	stripEdgesTouching(view, hidden)
	view.Notes = append(view.Notes, fmt.Sprintf(
		"readability budget: %d of %d cards hidden (budget %d); narrow the question (c3 of one service, deps/impact of a node)",
		len(hidden), total, budget))
}

// applyDeclaredProductRule hides, on every preset but c1, the product and
// actor nodes the manifest declared: they exist for the C1 (the box name and
// the actor cards) and answer nothing at any other altitude. declared holds
// their keys. keep names what the reader asked for (pinned, focus, path and
// impact subjects), which stays drawn.
func applyDeclaredProductRule(view *View, declared, keep map[string]bool) {
	hidden := map[string]bool{}
	for i := range view.Nodes {
		n := &view.Nodes[i]
		if !declared[n.Key] || keep[n.Key] || n.RenderMode == string(salience.RenderHidden) && n.SalienceReason == reasonDeclared {
			continue
		}
		hideNode(n, reasonDeclared)
		hidden[n.Key] = true
	}
	stripEdgesTouching(view, hidden)
}
