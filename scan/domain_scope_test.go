package scan

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/manifest"
)

// `sales` is displayed as "billing" and listed before the domain whose key is billing: a lookup by "billing"
// is the billing domain's, never the first entry whose display name matches.
func TestDomainScope_KeyBeatsAnEarlierDisplayName(t *testing.T) {
	dir := t.TempDir()
	mp := filepath.Join(dir, "chronicle.domain.yaml")
	body := "domains:\n  - key: sales\n    name: billing\n    scan:\n      include: [\"sales/**\"]\n  - key: billing\n    name: Billing Core\n    scan:\n      include: [\"billing/**\"]\n"
	if err := os.WriteFile(mp, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	e := Env{ManifestPath: mp}
	if cfg := e.domainScanConfig("billing"); cfg == nil || len(cfg.Include) != 1 || cfg.Include[0] != "billing/**" {
		t.Errorf("domainScanConfig(billing) = %+v", cfg)
	}
	in := e.domainScopeFilter("billing")
	if !in("billing/a.go") || in("sales/a.go") {
		t.Errorf("scope filter of billing takes the sales domain's files")
	}
	m, _ := manifest.LoadFile(mp)
	got, err := selectDomains(m, BootstrapResult{}, "billing")
	if err != nil || len(got) != 1 || got[0].DomainKey() != "billing" {
		t.Errorf("selectDomains(billing) = %+v %v", got, err)
	}
	if cfg, ok := m.ScanConfigFor("billing"); !ok || cfg.Include[0] != "billing/**" {
		t.Errorf("ScanConfigFor(billing) = %+v", cfg)
	}
}
