package e2e

import (
	"os"
	"path/filepath"
	"testing"
)

// A second full scan at the same head, after the coverage rows are gone (or the
// scan configuration changed), reads every file again; the answers are the ones
// already stored, so nothing is written and nothing may be retired.
func TestFullScan_RescanSameHeadKeepsTheGraph(t *testing.T) {
	variants := map[string]func(s *updateStand){
		"coverage rows dropped": func(s *updateStand) {
			files := []string{}
			rows, err := s.st.ListCoverage(tjDomain)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.ExtractorID == "chronicle-scan" {
					files = append(files, r.FilePath)
				}
			}
			if len(files) == 0 {
				t.Fatal("no chronicle-scan coverage rows to drop")
			}
			if err := s.st.DeleteCoverageOf(tjDomain, "chronicle-scan", files); err != nil {
				t.Fatal(err)
			}
		},
		"scan.yaml with noise": func(s *updateStand) {
			dir := filepath.Join(s.root, ".depbot")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "scan.yaml"), []byte("version: 1\nnoise:\n  - {name: \"tmp-*\"}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, change := range variants {
		t.Run(name, func(t *testing.T) {
			s := newUpdateStand(t)
			s.fullScan()
			before := s.active()
			if len(before.nodes) < 100 || len(before.edges) < 150 {
				t.Fatalf("base scan too small: %d nodes, %d edges", len(before.nodes), len(before.edges))
			}
			change(s)
			s.reopen()
			s.fullScan()
			after := s.active()
			mustChange(t, before, after, nil, nil, nil, nil)
			verifyJournal(t, s.g)
		})
	}
}
