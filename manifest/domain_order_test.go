package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A manifest whose domains are a mapping keeps the order the file writes them in, so the first domain that
// includes a file (DomainForFile) is the same on every load.
func TestMapDomainsKeepFileOrder(t *testing.T) {
	const doc = `version: 1
domains:
  zeta:
    name: zeta
    scan:
      include: ["shared/**"]
  alpha:
    name: alpha
    scan:
      include: ["shared/**"]
  mid:
    name: mid
    scan:
      include: ["shared/**"]
`
	path := filepath.Join(t.TempDir(), "chronicle.domain.yaml")
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	var first string
	for i := 0; i < 200; i++ {
		m, err := LoadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, d := range m.Domains {
			keys = append(keys, d.DomainKey())
		}
		got := strings.Join(keys, ",")
		if i == 0 {
			first = got
			if got != "zeta,alpha,mid" {
				t.Fatalf("domain order = %s, want the order of the file", got)
			}
		}
		if got != first {
			t.Fatalf("load %d: order %s, load 0: %s", i, got, first)
		}
		if d := m.DomainForFile("shared/x.ts"); d != "zeta" {
			t.Fatalf("load %d: DomainForFile = %s, want the first domain that includes it", i, d)
		}
	}
}
