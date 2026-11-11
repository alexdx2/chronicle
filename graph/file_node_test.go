package graph

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

// fileNodeStand is a graph over a directory of real files, so a reading is
// tied to the blob its file has (a stored reading is only another revision's
// answer for the content the file has now).
type fileNodeStand struct {
	t    *testing.T
	g    *Graph
	s    *store.Store
	root string
	revs int
}

const fnDomain = "testapp"

func newFileNodeStand(t *testing.T, files map[string]string) *fileNodeStand {
	t.Helper()
	g, s, _ := setupTestGraph(t)
	root := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	paths.SetProjectRoot(root)
	t.Cleanup(func() { paths.SetProjectRoot("") })
	return &fileNodeStand{t: t, g: g, s: s, root: root}
}

func (st *fileNodeStand) revision() int64 {
	st.t.Helper()
	st.revs++
	rev, err := st.s.CreateRevision(fnDomain, "", strings.Repeat("a", 6)+string(rune('a'+st.revs)), "manual", "full", "{}")
	if err != nil {
		st.t.Fatal(err)
	}
	return rev
}

// scan is one model resolve of the given readings (file -> {from_type, facts}).
func (st *fileNodeStand) scan(readings map[string][2]string) {
	st.t.Helper()
	rev := st.revision()
	for file, r := range readings {
		if _, err := st.g.SaveFileExtraction(rev, fnDomain, file, "extracted", r[0], r[1], ""); err != nil {
			st.t.Fatal(err)
		}
	}
	if _, err := st.g.ResolveExtractions(fnDomain, rev); err != nil {
		st.t.Fatalf("resolve: %v", err)
	}
}

// structural is one resolve of the structural phase's standing rows.
func (st *fileNodeStand) structural(readings map[string][2]string) {
	st.t.Helper()
	rev := st.revision()
	for file, r := range readings {
		if _, err := st.s.SaveStructuralExtraction(rev, fnDomain, file, "extracted", r[0], r[1], "", ""); err != nil {
			st.t.Fatal(err)
		}
	}
	if _, err := st.g.ResolveExtractionsWithOptions(fnDomain, rev, ResolveOptions{
		Deterministic: true, ExtractorVersion: "1", ExtractionRole: store.StructuralExtractionRole,
	}); err != nil {
		st.t.Fatalf("structural resolve: %v", err)
	}
}

func (st *fileNodeStand) rekeys() int {
	st.t.Helper()
	var n int
	if err := st.s.QueryRowScan(`SELECT COUNT(*) FROM journal_outbox WHERE kind = 'node_rekey'`, &n); err != nil {
		st.t.Fatal(err)
	}
	return n
}

// nodesOf lists the active code nodes whose key names the stem.
func (st *fileNodeStand) nodesOf(stem string) []store.NodeRow {
	st.t.Helper()
	nodes, err := st.s.ListNodes(store.NodeFilter{Domain: fnDomain, Layer: "code", Status: "active"})
	if err != nil {
		st.t.Fatal(err)
	}
	var out []store.NodeRow
	for _, n := range nodes {
		if strings.HasSuffix(n.NodeKey, ":"+stem) {
			out = append(out, n)
		}
	}
	return out
}

func (st *fileNodeStand) activeEdges() map[string]bool {
	st.t.Helper()
	on := true
	edges, err := st.s.ListEdges(store.EdgeFilter{Active: &on})
	if err != nil {
		st.t.Fatal(err)
	}
	out := map[string]bool{}
	for _, e := range edges {
		out[e.EdgeKey] = true
	}
	return out
}

func (st *fileNodeStand) verify() {
	st.t.Helper()
	res, err := st.g.VerifyJournal()
	if err != nil {
		st.t.Fatalf("journal verify: %v", err)
	}
	if res.NoJournal || !res.Diff.Clean() {
		st.t.Errorf("replay differs from live (no journal: %v):\n%s", res.NoJournal, res.Diff)
	}
}

func describe(nodes []store.NodeRow) []string {
	var out []string
	for _, n := range nodes {
		out = append(out, n.NodeKey+" (file "+n.FilePath+")")
	}
	return out
}

const fnImporter = "src/billing.service.ts"

var fnImporterReading = [2]string{"provider", `[
	{"kind":"import","to":"./orders.controller","symbols":["OrdersController"]},
	{"kind":"injects","to":"OrdersController"}]`}

// An import names a module, not a file: "./orders.controller" is the node of
// orders.controller.ts (or .tsx, .js), whatever type that node has, also when
// the resolve holds no reading of that file. The class name is "Controller"
// and the node is a provider, so a guess from the name asked for a key the
// file's node does not have, and a twin was minted for src/orders.controller.
func TestOneNodePerFile_ExtensionlessImportMatchesTheFileNode(t *testing.T) {
	for _, ext := range []string{".ts", ".tsx", ".js"} {
		t.Run(ext, func(t *testing.T) {
			target := "src/orders.controller" + ext
			st := newFileNodeStand(t, map[string]string{
				target:     "export class OrdersController {}\n",
				fnImporter: "import { OrdersController } from './orders.controller';\n",
			})
			st.scan(map[string][2]string{
				target:     {"provider", `[{"kind":"http_call","method":"GET","target":"https://stock.example.com/items"}]`},
				fnImporter: fnImporterReading,
			})
			first := st.nodesOf("src/orders-controller")
			if len(first) != 1 || first[0].FilePath != target {
				t.Fatalf("first scan: nodes of %s = %v, want one with that file", target, describe(first))
			}
			edges := st.activeEdges()
			base := st.rekeys()

			// Only the importer is read again.
			st.scan(map[string][2]string{fnImporter: fnImporterReading})
			got := st.nodesOf("src/orders-controller")
			if len(got) != 1 || got[0].NodeID != first[0].NodeID || got[0].NodeKey != first[0].NodeKey || got[0].FilePath != target {
				t.Errorf("after the importer's rescan: nodes of %s = %v, want only %s", target, describe(got), first[0].NodeKey)
			}
			after := st.activeEdges()
			for k := range after {
				if !edges[k] {
					t.Errorf("the importer's rescan added the edge %s", k)
				}
			}
			for k := range edges {
				if !after[k] {
					t.Errorf("the importer's rescan lost the edge %s", k)
				}
			}
			if n := st.rekeys() - base; n != 0 {
				t.Errorf("the importer's rescan wrote %d node_rekey events, want 0", n)
			}
			st.verify()
		})
	}
}

// A database from before the rule: the node sits under the structural default
// (provider) while a stored reading of the file says controller. The next scan
// that reads the file moves the node, once; nothing moves it again, whether a
// later scan reads the importer alone (the stored reading of the file at its
// blob is the type), the structural phase runs, or both files are read.
func TestFileNodeType_ExistingDatabaseConvergesOnce(t *testing.T) {
	const client = "src/pricing.client.ts"
	const importer = "src/quotes.controller.ts"
	const want = "code:controller:" + fnDomain + ":src/pricing-client"
	st := newFileNodeStand(t, map[string]string{
		client:   "export class PricingClient {}\n",
		importer: "import { PricingClient } from './pricing.client';\n",
	})
	clientReading := [2]string{"", `[{"kind":"endpoint","method":"GET","target":"/prices","from_type":"controller"}]`}
	importerReading := [2]string{"controller", `[
		{"kind":"import","to":"./pricing.client","symbols":["PricingClient"]},
		{"kind":"injects","to":"PricingClient"}]`}
	structural := map[string][2]string{
		client:   {"provider", `[{"kind":"export","to":"PricingClient"}]`},
		importer: {"provider", `[{"kind":"import","to":"./pricing.client","symbols":["PricingClient"]}]`},
	}

	// The old state: the structural phase made the node, and a reading that
	// says otherwise is stored and already marked resolved.
	st.structural(structural)
	old := st.revision()
	if _, err := st.g.SaveFileExtraction(old, fnDomain, client, "extracted", clientReading[0], clientReading[1], ""); err != nil {
		t.Fatal(err)
	}
	if err := st.s.MarkExtractionsResolved(old, fnDomain); err != nil {
		t.Fatal(err)
	}
	if got := st.nodesOf("src/pricing-client"); len(got) != 1 || got[0].NodeType != "provider" {
		t.Fatalf("fixture: nodes of %s = %v, want one provider", client, describe(got))
	}
	if n := st.rekeys(); n != 0 {
		t.Fatalf("fixture: %d node_rekey events", n)
	}

	check := func(when string, wantRekeys int) {
		t.Helper()
		got := st.nodesOf("src/pricing-client")
		if len(got) != 1 || got[0].NodeKey != want || got[0].NodeType != "controller" {
			t.Errorf("%s: nodes of %s = %v, want only %s", when, client, describe(got), want)
		}
		if n := st.rekeys(); n != wantRekeys {
			t.Errorf("%s: %d node_rekey events in all, want %d", when, n, wantRekeys)
		}
		st.verify()
	}
	st.scan(map[string][2]string{client: clientReading, importer: importerReading})
	check("the scan that reads the file", 2) // the file's node, and the importer's own (controller by its reading)
	st.scan(map[string][2]string{importer: importerReading})
	check("a scan of the importer alone", 2)
	st.structural(structural)
	check("a structural pass", 2)
	st.scan(map[string][2]string{client: clientReading, importer: importerReading})
	check("a scan of both", 2)
}

// The precedence itself: a reading in hand, else the node, else the suggestion.
func TestFileKey_Precedence(t *testing.T) {
	const file = "src/pricing.client.ts"
	st := newFileNodeStand(t, map[string]string{file: "export class PricingClient {}\n"})
	g := st.g
	key := func(typ string) string { return "code:" + typ + ":" + fnDomain + ":src/pricing-client" }

	// Nothing known: the suggestion.
	if got := g.fileKey(fnDomain, "src/pricing.client", "controller"); got != key("controller") {
		t.Errorf("no node, no reading: %s, want %s", got, key("controller"))
	}
	// A node: its type, with or without the extension, whatever is suggested.
	st.scan(map[string][2]string{file: {"module", `[{"kind":"injects","to":"Clock"}]`}})
	for _, path := range []string{file, "src/pricing.client"} {
		if got := g.fileKey(fnDomain, path, "controller"); got != key("module") {
			t.Errorf("%s with a module node: %s, want %s", path, got, key("module"))
		}
		if n := g.codeNodeOfFile(fnDomain, path); n == nil || n.NodeKey != key("module") {
			t.Errorf("codeNodeOfFile(%s) = %v, want the module node", path, n)
		}
	}
	// A reading stored for the file at its blob, seen from a resolve that
	// holds readings but not this one.
	defer g.fileTypesBegin(true, false)()
	if file2, typ := g.readingOfFile(fnDomain, "src/pricing.client"); file2 != file || typ != "module" {
		t.Errorf("stored reading of src/pricing.client = (%q, %q), want (%q, module)", file2, typ, file)
	}
	// The file changes: that reading is of other content and states nothing.
	if err := os.WriteFile(filepath.Join(st.root, file), []byte("export class PricingClient { x = 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.fileTypes.stored = map[string]storedReading{}
	if file2, typ := g.readingOfFile(fnDomain, "src/pricing.client"); file2 != "" || typ != "" {
		t.Errorf("after the file changed: stored reading = (%q, %q), want none", file2, typ)
	}
	st.verify()
}

// The structural reading says controller; the model's reading has facts and
// names no type, on the file or on a fact. It states nothing about what the
// file is, so the node stays the controller the structural pass made it:
// when the scan reads the file, when it reads only an importer, and when the
// structural phase runs again.
func TestFileNodeType_ReadingWithoutTypeDoesNotOverrideAST(t *testing.T) {
	const file = "src/orders.controller.ts"
	const want = "code:controller:" + fnDomain + ":src/orders-controller"
	st := newFileNodeStand(t, map[string]string{
		file:       "@Controller('orders')\nexport class OrdersController {}\n",
		fnImporter: "import { OrdersController } from './orders.controller';\n",
	})
	structural := map[string][2]string{
		file:       {"controller", `[{"kind":"endpoint","method":"GET","target":"/orders"}]`},
		fnImporter: {"provider", `[{"kind":"import","to":"./orders.controller","symbols":["OrdersController"]}]`},
	}
	untyped := [2]string{"", `[{"kind":"http_call","method":"GET","target":"https://stock.example.com/items"}]`}
	check := func(when string) {
		t.Helper()
		got := st.nodesOf("src/orders-controller")
		if len(got) != 1 || got[0].NodeKey != want || got[0].NodeType != "controller" {
			t.Errorf("%s: nodes of %s = %v, want only %s", when, file, describe(got), want)
		}
		if n := st.rekeys(); n != 0 {
			t.Errorf("%s: %d node_rekey events, want 0", when, n)
		}
		st.verify()
	}
	st.structural(structural)
	check("the structural pass")
	st.scan(map[string][2]string{file: untyped, fnImporter: fnImporterReading})
	check("a scan whose reading of the file names no type")
	st.scan(map[string][2]string{fnImporter: fnImporterReading})
	check("a scan of the importer alone")
	st.structural(structural)
	check("a structural pass after the scans")
}

// The structural reading says provider (@Injectable), the model states
// controller: the model's reading of the current content wins, and keeps
// winning for as long as the file does not change — a structural pass over the
// file or over its importer moves nothing. Once the content changes and only
// the structural pass has read it, the structural type applies, until a model
// reads the new blob.
func TestFileNodeType_ModelStatedTypeBeatsAST(t *testing.T) {
	const file = "src/inventory.service.ts"
	const stem = "src/inventory-service"
	const importer = "src/shelf.service.ts"
	st := newFileNodeStand(t, map[string]string{
		file:     "@Injectable()\nexport class InventoryService {}\n",
		importer: "import { InventoryService } from './inventory.service';\n",
	})
	astFile := [2]string{"provider", `[{"kind":"export","to":"InventoryService"}]`}
	astImporter := [2]string{"provider", `[{"kind":"import","to":"./inventory.service","symbols":["InventoryService"]}]`}
	model := [2]string{"controller", `[{"kind":"endpoint","method":"GET","target":"/inventory/items"}]`}
	modelImporter := [2]string{"provider", `[
		{"kind":"import","to":"./inventory.service","symbols":["InventoryService"]},
		{"kind":"injects","to":"InventoryService"}]`}
	check := func(when, typ string, rekeys int) {
		t.Helper()
		want := "code:" + typ + ":" + fnDomain + ":" + stem
		got := st.nodesOf(stem)
		if len(got) != 1 || got[0].NodeKey != want || got[0].NodeType != typ {
			t.Errorf("%s: nodes of %s = %v, want only %s", when, file, describe(got), want)
		}
		if n := st.rekeys(); n != rekeys {
			t.Errorf("%s: %d node_rekey events in all, want %d", when, n, rekeys)
		}
		st.verify()
	}
	st.structural(map[string][2]string{file: astFile, importer: astImporter})
	check("the structural pass", "provider", 0)
	st.scan(map[string][2]string{file: model, importer: modelImporter})
	check("the model states controller", "controller", 1)
	st.structural(map[string][2]string{importer: astImporter})
	check("a structural pass over the importer, file unchanged", "controller", 1)
	st.structural(map[string][2]string{file: astFile, importer: astImporter})
	check("a structural pass over the unchanged file", "controller", 1)
	st.scan(map[string][2]string{importer: modelImporter})
	check("a scan of the importer alone", "controller", 1)

	if err := os.WriteFile(filepath.Join(st.root, file), []byte("@Injectable()\nexport class InventoryService { x = 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st.structural(map[string][2]string{file: astFile})
	check("the content changed and only the structural pass read it", "provider", 2)
	st.scan(map[string][2]string{importer: modelImporter})
	check("a scan that did not read the changed file", "provider", 2)
	st.scan(map[string][2]string{file: model})
	check("the model read the new blob", "controller", 3)
}
