package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph/viewmodel"
	"github.com/alexdx2/chronicle-core/store"
)

// c3Raw renders `chronicle view render --preset c3 --target <service>`, text
// and mermaid, lower case.
func (s *updateStand) c3Raw(service string) string {
	s.t.Helper()
	v, err := viewmodel.BuildPreset(s.st, "c3", tjDomain, service)
	if err != nil {
		s.t.Fatalf("c3 of %s: %v", service, err)
	}
	return strings.ToLower(viewmodel.RenderText(v) + "\n" + viewmodel.RenderMermaid(v))
}

// c3Of is what that view DRAWS: the rendering without its hidden summary (the
// "## hidden" block of the text, the "%% hidden" line of the mermaid), which
// names what is not drawn and why.
func (s *updateStand) c3Of(service string) string {
	s.t.Helper()
	var out []string
	inHidden := false
	for _, line := range strings.Split(s.c3Raw(service), "\n") {
		switch {
		case strings.TrimSpace(line) == "## hidden":
			inHidden = true
		case inHidden && strings.TrimSpace(line) == "":
			inHidden = false
		case inHidden, strings.HasPrefix(strings.TrimSpace(line), "%% hidden"):
		default:
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// liveRowsOf lists "extractor_id (file)" of the node's live positive rows.
func (s *updateStand) liveRowsOf(nodeKey string) []string {
	s.t.Helper()
	id, err := s.st.GetNodeIDByKey(nodeKey)
	if err != nil {
		s.t.Fatalf("node %s: %v", nodeKey, err)
	}
	rows, err := s.st.ListEvidenceByNode(id)
	if err != nil {
		s.t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		if r.EvidencePolarity == "positive" && (r.EvidenceStatus == "valid" || r.EvidenceStatus == "revalidated") && !store.VerificationRefutes(r.VerificationStatus) {
			out = append(out, r.ExtractorID+" ("+r.FilePath+")")
		}
	}
	return out
}

// A file whose re-read states nothing: the node the file used to be is retired
// with its signal rows, on both paths, and the C3 view of its service does not
// draw it. A signal (complexity, churn, test link, similarity, coupling)
// describes a node; it is no evidence that the node is there. A later run that
// states the file again brings the node back.
func TestUpdatePaths_FileThatStatesNothingIsRetiredAndNotDrawn(t *testing.T) {
	r := containsRepos()[0]
	const node = "code:controller:tom-and-jerry:controllers/orders-controller"
	const edge = "service:service:tom-and-jerry:sales-api->" + node + ":CONTAINS"
	const drawn = "orderscontroller"
	original := r.files[r.touch]
	for _, path := range []string{"U", "F"} {
		t.Run(path, func(t *testing.T) {
			s := newRepoStand(t, r.files, r.answers)
			s.fullScan()
			before := s.active()
			if !before.nodes[node] || !before.edges[edge] {
				t.Fatalf("base scan lacks %s or %s", node, edge)
			}
			if !strings.Contains(s.c3Of("sales-api"), drawn) {
				t.Fatalf("base C3 of sales-api does not draw the controller:\n%s", s.c3Of("sales-api"))
			}
			run := func() {
				if path == "U" {
					s.refreshExtract()
				} else {
					s.fullScan()
				}
			}

			s.edit(r.touch, func(string) string {
				return "namespace SalesApi.Controllers;\n\npublic static class OrdersConstants { public const int Max = 5; }\n"
			})
			s.setAnswer(r.touch, map[string]any{"status": "no_runtime_architecture", "facts": []any{}})
			s.commit("the controller is gone from the file")
			run()
			after := s.active()
			if after.nodes[node] {
				t.Errorf("node %s is still active; live rows: %v", node, s.liveRowsOf(node))
			}
			if rows := s.liveRowsOf(node); len(rows) > 0 {
				t.Errorf("the retired node still has live rows: %v", rows)
			}
			for k := range after.edges {
				if strings.Contains(k, "orders-controller") {
					t.Errorf("an active edge still names the file: %s", k)
				}
			}
			if c3 := s.c3Of("sales-api"); strings.Contains(c3, drawn) || strings.Contains(c3, "orders-controller") {
				t.Errorf("C3 of sales-api still draws the controller:\n%s", c3)
			}
			verifyJournal(t, s.g)

			// The controller is written back and the model states it again.
			s.edit(r.touch, func(string) string { return original + "// back\n" })
			s.setAnswer(r.touch, r.answers[r.touch])
			s.commit("the controller is back")
			run()
			mustChange(t, before, s.active(), nil, nil, nil, nil)
			if !strings.Contains(s.c3Of("sales-api"), drawn) {
				t.Errorf("C3 of sales-api does not draw the controller that came back:\n%s", s.c3Of("sales-api"))
			}
			verifyJournal(t, s.g)
		})
	}
}

// The same when the answer is "extracted" with no facts, and the parser finds
// nothing in the file either.
func TestUpdatePaths_FileReadWithNoFactsIsRetired(t *testing.T) {
	r := containsRepos()[0]
	const node = "code:controller:tom-and-jerry:controllers/orders-controller"
	for _, path := range []string{"U", "F"} {
		t.Run(path, func(t *testing.T) {
			s := newRepoStand(t, r.files, r.answers)
			s.fullScan()
			if !s.active().nodes[node] {
				t.Fatalf("base scan lacks %s", node)
			}
			s.edit(r.touch, func(string) string {
				return "namespace SalesApi.Controllers;\n\npublic static class OrdersConstants { public const int Max = 5; }\n"
			})
			s.setAnswer(r.touch, map[string]any{"status": "extracted", "facts": []any{}})
			s.commit("the controller is gone; the model states nothing")
			if path == "U" {
				s.refreshExtract()
			} else {
				s.fullScan()
			}
			if s.active().nodes[node] {
				t.Errorf("node %s is still active; live rows: %v", node, s.liveRowsOf(node))
			}
			if c3 := s.c3Of("sales-api"); strings.Contains(c3, "orderscontroller") {
				t.Errorf("C3 of sales-api still draws the controller:\n%s", c3)
			}
			verifyJournal(t, s.g)
		})
	}
}

// An unchanged C# controller whose re-read comes back "extracted" with no
// facts: the parser's facts are merged into the answer, so the node, its
// endpoint and its place in the service stay.
func TestUpdatePaths_ParserFactsKeepAFileTheModelSaysNothingOf(t *testing.T) {
	r := containsRepos()[0]
	const node = "code:controller:tom-and-jerry:controllers/orders-controller"
	for _, path := range []string{"U", "F"} {
		t.Run(path, func(t *testing.T) {
			s := newRepoStand(t, r.files, r.answers)
			s.fullScan()
			before := s.active()
			if !before.nodes[node] {
				t.Fatalf("base scan lacks %s", node)
			}
			s.edit(r.touch, func(src string) string { return src + "// touched\n" })
			s.setAnswer(r.touch, map[string]any{"status": "extracted", "facts": []any{}})
			s.commit("touch; the model states nothing")
			if path == "U" {
				s.refreshExtract()
			} else {
				s.fullScan()
			}
			after := s.active()
			if !after.nodes[node] {
				t.Errorf("node %s was retired although the parser states its endpoint; live rows: %v", node, s.liveRowsOf(node))
			}
			if !hasEdgeSuffix(after.edges, ":sales-api->"+node+":CONTAINS") {
				t.Errorf("the service no longer contains %s", node)
			}
			if c3 := s.c3Of("sales-api"); !strings.Contains(c3, "orderscontroller") {
				t.Errorf("C3 of sales-api no longer draws the controller:\n%s", c3)
			}
			verifyJournal(t, s.g)
		})
	}
}

// What the parser states does not depend on the model: a controller the
// structural pass reads stays active, with its edges, when the model's re-read
// of the file says nothing.
func TestUpdatePaths_ParserStatedNodeStaysWhenTheModelSaysNothing(t *testing.T) {
	const file = "arena-api/src/arena/arena.controller.ts"
	const node = "code:controller:tom-and-jerry:arena-api/src/arena/arena-controller"
	for _, path := range []string{"U", "F"} {
		t.Run(path, func(t *testing.T) {
			s := newUpdateStand(t)
			s.fullScan()
			before := s.active()
			if !before.nodes[node] {
				t.Fatalf("base scan lacks %s", node)
			}
			if !strings.Contains(s.c3Of("arena-api"), "arena.controller [controller]") {
				t.Fatalf("base C3 of arena-api does not draw the controller:\n%s", s.c3Of("arena-api"))
			}
			parser := false
			for _, row := range s.liveRowsOf(node) {
				if strings.HasPrefix(row, "chronicle-ast ") || strings.HasPrefix(row, "chronicle-structural ") {
					parser = true
				}
			}
			if !parser {
				t.Fatalf("the parser states no row for %s: %v", node, s.liveRowsOf(node))
			}
			s.edit(file, func(src string) string { return src + "// touched\n" })
			s.setAnswer(file, map[string]any{"status": "no_runtime_architecture", "facts": []any{}})
			s.commit("touch; the model states nothing")
			if path == "U" {
				s.refreshExtract()
			} else {
				s.fullScan()
			}
			if !s.active().nodes[node] {
				t.Errorf("node %s was retired although the parser states it; live rows: %v", node, s.liveRowsOf(node))
			}
			if !strings.Contains(s.c3Of("arena-api"), "arena.controller [controller]") {
				_, lost := setDiff(before.edges, s.active().edges)
				t.Errorf("C3 of arena-api no longer draws the controller; edges lost: %v\n%s", lost, s.c3Of("arena-api"))
			}
			verifyJournal(t, s.g)
		})
	}
}

// signalsStand is the .NET repository with a history the signal passes can
// read: the controller and the client changed together three times (a
// CHANGES_WITH pair), and a second controller is a near copy of the first (a
// SIMILAR_TO pair). The passes read the stand's repository, not the directory
// the test process happens to run in.
func signalsStand(t *testing.T) (*updateStand, containsRepo) {
	t.Helper()
	r := containsRepos()[0]
	files := map[string]string{}
	for k, v := range r.files {
		files[k] = v
	}
	const twin = "Controllers/RefundsController.cs"
	answers := map[string]map[string]any{}
	for k, v := range r.answers {
		answers[k] = v
	}
	answers[twin] = map[string]any{"status": "extracted", "from_type": "controller", "facts": []any{
		map[string]any{"kind": "injects", "to": "PricingClient"},
	}}
	s := newRepoStand(t, files, answers)
	for i := 0; i < 3; i++ {
		// Long enough that a copy with another class name stays a near clone.
		s.edit(r.touch, func(src string) string {
			return src + fmt.Sprintf("// rev %d: lists the orders of the current tenant page by page, newest first, and answers 200 with an empty page when the tenant has placed none yet\n", i)
		})
		s.edit("Services/PricingClient.cs", func(src string) string { return src + "// rev\n" })
		s.commit("the controller and its client change together")
	}
	now, err := os.ReadFile(filepath.Join(s.root, r.touch))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.root, twin), []byte(strings.ReplaceAll(string(now), "OrdersController", "RefundsController")), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, s.root, "add", "-A")
	s.commit("a second controller, copied from the first")
	return s, r
}

// edgesTouching lists the active edges of a type that name the key part.
func edgesTouching(a activeSets, part, edgeType string) []string {
	var out []string
	for k := range a.edges {
		if strings.Contains(k, part) && strings.HasSuffix(k, ":"+edgeType) {
			out = append(out, k)
		}
	}
	return out
}

// The signal passes of finalize run after the retire step. With the real
// repository in front of them they found the retired node's file and history
// again: re-validated its churn and test-link rows and upserted its
// CHANGES_WITH edge, and the node ended the run active and drawn. A signal
// pass describes active nodes; it writes nothing on, and no edge to, a node
// that is not active. Restating the file brings the node and its signals back.
func TestUpdatePaths_SignalPassesDoNotReviveARetiredNode(t *testing.T) {
	const node = "code:controller:tom-and-jerry:controllers/orders-controller"
	const drawn = "orderscontroller"
	hasRow := func(rows []string, extractor string) bool {
		for _, r := range rows {
			if strings.HasPrefix(r, extractor+" ") {
				return true
			}
		}
		return false
	}
	for _, path := range []string{"U", "F"} {
		t.Run(path, func(t *testing.T) {
			s, r := signalsStand(t)
			original, err := os.ReadFile(filepath.Join(s.root, r.touch))
			if err != nil {
				t.Fatal(err)
			}
			s.fullScan()
			before := s.active()
			if !before.nodes[node] {
				t.Fatalf("base scan lacks %s", node)
			}
			// The passes saw the repository: the node carries its signals.
			rows := s.liveRowsOf(node)
			for _, x := range []string{"churn-git", "test-link"} {
				if !hasRow(rows, x) {
					t.Fatalf("base scan: no live %s row on the node (the signal passes did not see the repository); rows: %v", x, rows)
				}
			}
			if len(edgesTouching(before, "orders-controller", "CHANGES_WITH")) == 0 {
				t.Fatalf("base scan: no CHANGES_WITH edge touches the controller")
			}
			if len(edgesTouching(before, "orders-controller", "SIMILAR_TO")) == 0 {
				t.Fatalf("base scan: no SIMILAR_TO edge touches the controller")
			}
			run := func() {
				if path == "U" {
					s.refreshExtract()
				} else {
					s.fullScan()
				}
			}

			s.edit(r.touch, func(string) string {
				return "namespace SalesApi.Controllers;\n\npublic static class OrdersConstants { public const int Max = 5; }\n"
			})
			s.setAnswer(r.touch, map[string]any{"status": "no_runtime_architecture", "facts": []any{}})
			s.commit("the controller is gone from the file")
			run()
			after := s.active()
			if after.nodes[node] {
				t.Errorf("node %s is still active; live rows: %v", node, s.liveRowsOf(node))
			}
			if rows := s.liveRowsOf(node); len(rows) > 0 {
				t.Errorf("the retired node still has live rows: %v", rows)
			}
			for k := range after.edges {
				if strings.Contains(k, "orders-controller") {
					t.Errorf("an active edge still touches the retired node: %s", k)
				}
			}
			if c3 := s.c3Of("sales-api"); strings.Contains(c3, drawn) || strings.Contains(c3, "orders-controller") {
				t.Errorf("C3 of sales-api still draws the controller:\n%s", c3)
			}
			if raw := s.c3Raw("sales-api"); !strings.Contains(raw, "retired: "+drawn) {
				t.Errorf("C3 of sales-api does not name the controller as hidden, retired:\n%s", raw)
			}
			verifyJournal(t, s.g)

			// The controller is written back and the model states it again.
			s.edit(r.touch, func(string) string { return string(original) + "// back\n" })
			s.setAnswer(r.touch, r.answers[r.touch])
			s.commit("the controller is back")
			run()
			back := s.active()
			mustChange(t, before, back, nil, nil, nil, nil)
			rows = s.liveRowsOf(node)
			for _, x := range []string{"churn-git", "test-link"} {
				if !hasRow(rows, x) {
					t.Errorf("after the controller came back: no live %s row; rows: %v", x, rows)
				}
			}
			if !strings.Contains(s.c3Of("sales-api"), drawn) {
				t.Errorf("C3 of sales-api does not draw the controller that came back:\n%s", s.c3Of("sales-api"))
			}
			verifyJournal(t, s.g)
		})
	}
}
