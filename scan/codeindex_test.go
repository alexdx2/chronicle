package scan

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// The code index feeds the constants the route and channel passes follow, in
// every declaration form of the language families.
func TestCodeIndex_ConstantsPerFamily(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"A.java":              "class Paths {\n  public static final String BASE = \"/api\";\n}\n",
		"P.kt":                "const val TRIPS = \"/telemetry/api/trips\"\nobject Topics { const val A: String = \"a.b\" }\n",
		"C.cs":                "class K { const string P = \"/cs/p\"; }\n",
		"t.ts":                "export const Topics = { ORDER_CREATED: 'orders.created' };\nexport enum Q { A = 'q.a', B = 'q.b' }\nexport const API = '/api/v1';\n",
		"c.py":                "BASE = \"/py\"\nclass K:\n    PATH = \"/py/k\"\n",
		"g.go":                "package g\nconst (\n\tA = \"/go/a\"\n\tB string = \"go.b\"\n)\nconst C = \"/go/c\"\n",
		"node_modules/x/i.ts": "export const SKIP = '/skip';\n",
	}
	var list []string
	for p, s := range files {
		fp := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(fp), 0o755)
		os.WriteFile(fp, []byte(s), 0o644)
		list = append(list, p)
	}
	idx := buildCodeIndex(newSourceStore(root, &graph.ConfigHosts{}), list)
	got := map[string]string{}
	for _, k := range constsFromIndex(idx) {
		got[k.Class+"."+k.Name] = k.Value
	}
	want := map[string]string{
		"Paths.BASE": "/api", ".TRIPS": "/telemetry/api/trips", "Topics.A": "a.b", "K.P": "/cs/p",
		"Topics.ORDER_CREATED": "orders.created", "Q.A": "q.a", "Q.B": "q.b", ".API": "/api/v1",
		".BASE": "/py", "K.PATH": "/py/k", ".A": "/go/a", ".B": "go.b", ".C": "/go/c",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("const %s = %q, want %q", k, got[k], v)
		}
	}
	if _, ok := got[".SKIP"]; ok {
		t.Error("a vendored file is indexed")
	}
}
