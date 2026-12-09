package graph

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// One table with a thousand mount facts verifies and applies in seconds, not minutes: the text near a fact is read
// from the bracket pair index and the lines next to the fact, never from every token and every pair of the file.
func TestMountFacts_BigTableIsCheap(t *testing.T) {
	const n = 1000
	for name, lx := range map[string]*lexicon.Lexicon{"default": lexicon.Default(), "stripped": lexicon.Stripped(), "poisoned": lexicon.Poisoned("tree")} {
		t.Run(name, func(t *testing.T) {
			defer lexicon.UseForTest(lx)()
			var b strings.Builder
			b.WriteString("import * as parts from './parts'\nboot()\ntree([\n")
			var facts []Fact
			for i := 0; i < n; i++ {
				b.WriteString("  [\"/r" + strconv.Itoa(i) + "\", parts.rows],\n")
				facts = append(facts, Fact{Kind: "mount", Target: "/r" + strconv.Itoa(i), To: "parts.rows", Line: 4 + i})
			}
			b.WriteString("])\n")
			files := map[string]string{"hub.ts": b.String(), "parts.ts": "export const rows = makeReg()\nrows.get(\"/:id\", h)\n"}
			dir := t.TempDir()
			idx := &CodeIndex{}
			types := NewIndexTypes()
			for p, body := range files {
				if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
				idx.AddFile(lexis.Scan(p, []byte(body), nil), types)
			}
			idx.Finish(types)
			m := &RouteModel{
				Nodes:   []RouteNode{{File: "hub.ts", Kind: "file"}, {File: "parts.ts", Kind: "file"}, {File: "parts.ts", Kind: "var", Name: "rows"}},
				Sites:   []RouteSite{{File: "parts.ts", Line: 2, Node: 2, Verbs: []string{"GET"}}},
				Holders: map[string][]RouteHolder{"hub.ts": {{Lo: 1, Hi: 1 << 30, Node: 0}}, "parts.ts": {{Lo: 1, Hi: 1 << 30, Node: 1}, {Lo: 1, Hi: 1, Node: 2}}},
			}
			g := &Graph{ledger: NewLedger()}
			g.domainConfig = &ConfigHosts{Root: dir, Code: idx, RouteModel: m}
			g.coveredSet = map[string]bool{"hub.ts": true, "parts.ts": true}
			start := time.Now()
			g.applyMountFacts([]fileFacts{{filePath: "hub.ts", facts: facts}}, "demo")
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("%d mount facts took %v", n, d)
			}
			if got := ledgerCount(g, CodeMountVerified); got != n {
				var rows []string
				for _, r := range g.ledger.Rows() {
					if len(rows) < 5 {
						rows = append(rows, r.Code+" "+r.Detail)
					}
				}
				t.Errorf("want %d verified mounts, got %d: %v", n, got, rows)
			}
		})
	}
}
