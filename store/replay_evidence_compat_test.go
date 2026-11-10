package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Journals written before creation-time verification was recorded carry no
// verification keys on evidence_add: they replay as unverified rows, and a
// journal mixing both shapes on one edge replays cleanly.
func TestReplay_EvidenceAddWithoutVerificationKeys(t *testing.T) {
	src := openJournalTestStore(t)
	revID, err := src.CreateRevision("dom", "", "abc", "manual", "full", "{}")
	if err != nil {
		t.Fatal(err)
	}
	_, _, edgeID := seedNodesAndEdge(t, src, revID)
	for line, ver := range map[int]string{1: "rejected", 2: "rejected", 3: "verified"} {
		if _, err := src.AddEvidence(EvidenceRow{
			TargetKind: "edge", EdgeID: edgeID, SourceKind: "file", FilePath: "f.ts",
			LineStart: line, ExtractorID: "x", ExtractorVersion: "1", Confidence: 0.8,
			AssertionKind: "text_contains", Metadata: "{}", ValidFromRevisionID: revID,
			VerificationStatus: ver, VerificationReason: "r",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := src.FlushJournal(); err != nil {
		t.Fatal(err)
	}
	eventsDir := filepath.Join(src.Dir(), "events")
	files, _ := filepath.Glob(filepath.Join(eventsDir, "*.jsonl"))
	if len(files) == 0 {
		t.Fatal("no journal file")
	}
	// Make the evidence of line 1 look like an old event: no verification keys.
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var ev map[string]any
			if err := json.Unmarshal([]byte(l), &ev); err != nil {
				t.Fatal(err)
			}
			if fields, _ := ev["fields"].(map[string]any); ev["kind"] == EvEvidenceAdd && fields != nil && fields["line_start"] == float64(1) {
				delete(fields, "verification_status")
				delete(fields, "verification_reason")
			}
			b, _ := json.Marshal(ev)
			out = append(out, string(b))
		}
		if err := os.WriteFile(f, []byte(strings.Join(out, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dst := openJournalTestStore(t)
	if _, err := dst.ReplayJournal(eventsDir); err != nil {
		t.Fatalf("mixed journal: %v", err)
	}
	got := map[int]string{}
	rows, err := dst.db.Query(`SELECT line_start, verification_status FROM graph_evidence`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var l int
		var v string
		if err := rows.Scan(&l, &v); err != nil {
			t.Fatal(err)
		}
		got[l] = v
	}
	if got[1] != "unverified" || got[2] != "rejected" || got[3] != "verified" {
		t.Errorf("replayed verification = %v, want 1:unverified 2:rejected 3:verified", got)
	}
}
