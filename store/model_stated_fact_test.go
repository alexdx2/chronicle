package store

import "testing"

func TestModelStatedFact(t *testing.T) {
	s, rev := testStoreWithRevision(t)
	dom, ext := "test", "chronicle-scan"
	cover := func(path, status string) {
		t.Helper()
		if err := s.UpsertCoverage(CoverageRow{DomainKey: dom, FilePath: path, ExtractorID: ext, ExtractorVersion: "v", Status: status, BlobSHA: "b"}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path, blob, facts, role string) {
		t.Helper()
		if _, _, err := s.SaveExtractionAt(rev, dom, path, blob, "extracted", "", facts, "", role, "", 0); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string, wantStated bool, wantUnstored int) {
		t.Helper()
		stated, unstored, err := s.ModelStatedFact(dom, ext)
		if err != nil {
			t.Fatal(err)
		}
		if stated != wantStated || unstored != wantUnstored {
			t.Fatalf("%s: stated=%v unstored=%d, want %v %d", step, stated, unstored, wantStated, wantUnstored)
		}
	}

	check("empty database", false, 0)

	cover("a.ts", "extracted")
	check("covered, no reading stored", false, 1)

	read("a.ts", "b1", `[{"kind":"endpoint","target":"/a","origin":"ast"}]`, "llm_single")
	check("parser-only fact", false, 0)

	// A reading of a file without coverage, a skipped and a failed file do not count.
	read("gone.ts", "b1", `[{"kind":"endpoint","target":"/g"}]`, "llm_single")
	cover("skip.ts", "skipped")
	read("skip.ts", "b1", `[{"kind":"endpoint","target":"/s"}]`, "llm_single")
	cover("fail.ts", "failed")
	read("fail.ts", "b1", `[{"kind":"endpoint","target":"/f"}]`, "llm_single")
	check("uncovered, skipped, failed", false, 0)

	// The structural and the deps role are not the model's.
	if _, err := s.SaveStructuralExtraction(rev, dom, "a.ts", "extracted", "", `[{"kind":"import","to":"./x"}]`, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveStandingExtraction(rev, dom, "a.ts", DepsExtractionRole, "extracted", "", `[{"kind":"depends_on","to":"x"}]`, ""); err != nil {
		t.Fatal(err)
	}
	check("structural and deps rows", false, 0)

	cover("b.ts", "no_runtime_architecture")
	read("b.ts", "b1", `[{"kind":"endpoint","target":"/b","origin":"ast+llm"}]`, "llm_single")
	check("corroborated fact", true, 0)

	// The newest reading of a file decides: b.ts read again, now empty.
	read("b.ts", "b2", `[]`, "llm_single")
	check("newest reading empty", false, 0)

	read("a.ts", "b2", `[{"kind":"endpoint","target":"/a","origin":"ast"},{"kind":"http_call","target":"x"}]`, "llm_single")
	check("model-only fact", true, 0)
}
