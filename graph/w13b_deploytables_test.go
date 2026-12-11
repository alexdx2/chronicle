package graph

import (
	"encoding/json"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// W13b part 5, Part D (graph side): a config map named for a unit is that unit's table. The scan decides it
// (scan/w13b_deploytables_test.go); the graph writes the rows from the unit's node, a ledger row says why, and a
// resolve that no longer finds the table named moves the rows back to the document, the journal replaying each step.

const w13dCM = "k8s/cm.yaml"

func w13dConfig(named bool) *ConfigHosts {
	c := &ConfigHosts{}
	c.AddUnit(DeployUnit{Name: "wr-scheduling", Site: PrefixSite{File: "docker-compose.yml", Line: 2, Text: "wr-scheduling:"}, Names: []UnitName{{"wr-scheduling", "unit"}}})
	b := EnvBinding{Var: "PATIENTS_BASE_URL", Value: "http://wr-patients:8081", Env: "base", Origin: BindOriginDeploy, Target: "wr-patients",
		Site: PrefixSite{File: w13dCM, Line: 13, Text: `PATIENTS_BASE_URL: "http://wr-patients:8081"`}}
	if named {
		b.Unit = "wr-scheduling"
		b.UnitSite = PrefixSite{File: w13dCM, Line: 11, Text: "name: wr-scheduling-config"}
		c.NamedTables = append(c.NamedTables, NamedTable{File: w13dCM, Line: 11, Table: "wr-scheduling-config", Unit: "wr-scheduling"})
	} else {
		b.NoUnit = true
	}
	c.AddBinding(b)
	return c
}

// 4 (D4, both ways, with journal verify): named -> on the file -> named again.
func TestW13d_TableNamedForAUnitIsIncrementalBothWays(t *testing.T) {
	g, s := newTwinGraph(t)
	n := 0
	step := func(named bool) {
		t.Helper()
		n++
		if n > 1 {
			if _, _, _, err := s.MarkEvidenceStaleByFiles([]string{w13dCM}); err != nil {
				t.Fatal(err)
			}
		}
		rev, _ := s.CreateRevision("demo", "s", "", "manual", "full", "{}")
		g.SetConfigHosts("demo", w13dConfig(named))
		if _, err := g.ResolveExtractions("demo", rev); err != nil {
			t.Fatal(err)
		}
		if n > 1 {
			if _, _, err := s.RetireUnbackedByFiles("demo", []string{w13dCM}, rev); err != nil {
				t.Fatal(err)
			}
		}
		res, err := g.VerifyJournal()
		if err != nil {
			t.Fatal(err)
		}
		if res.NoJournal {
			t.Fatalf("step %d: no journal was written", n)
		}
		if !res.Diff.Clean() {
			t.Errorf("step %d: journal replay diverges:\n%s", n, res.Diff.String())
		}
	}
	from := func() string {
		es := w13uBindEdges(t, s)
		if len(es) != 1 {
			t.Fatalf("active binding edges = %+v, want one", es)
		}
		return es[0].from
	}
	step(true)
	if got := from(); got != "service:service:demo:wr-scheduling" {
		t.Errorf("named: source = %s, want the unit's node", got)
	}
	rows := ledgerRowsOf(g, CodeBindTableNamed)
	if len(rows) != 1 || rows[0].File != w13dCM || rows[0].Line != 11 || rows[0].Result != "wr-scheduling" || rows[0].Outcome != OutcomeRewritten {
		t.Errorf("ledger rows of %s = %+v", CodeBindTableNamed, rows)
	}
	step(false)
	if got := from(); got != "code:file:demo:k8s/cm" {
		t.Errorf("not named: source = %s, want the document's node", got)
	}
	step(true)
	if got := from(); got != "service:service:demo:wr-scheduling" {
		t.Errorf("named again: source = %s, want the unit's node", got)
	}
	var md struct {
		Bindings []w13uRow `json:"bindings"`
	}
	edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "BINDS_ADDRESS"})
	for _, e := range edges {
		if e.Active {
			_ = json.Unmarshal([]byte(e.Metadata), &md)
		}
	}
	if len(md.Bindings) != 1 || md.Bindings[0].Var != "PATIENTS_BASE_URL" {
		t.Errorf("rows = %+v", md.Bindings)
	}
}
