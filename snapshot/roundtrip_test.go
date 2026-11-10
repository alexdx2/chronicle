package snapshot

import (
	"bytes"
	"strings"
	"testing"
)

func roundTripBase(domain string) *Snapshot {
	return &Snapshot{Header: Header{Kind: "header", Format: Format, Version: Version, Seq: 3, FactSchema: FactSchema, Domains: []string{domain}}}
}

func encodeRT(t *testing.T, s *Snapshot) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := Encode(&b, s); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func contentIDOf(t *testing.T, graph []byte) string {
	t.Helper()
	id, err := ContentID(graph, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Load -> FromStore of an old-format file (no extractor blobs) must not turn
// "unknown" into "current": the extractor entry stays without a blob.
func TestLoad_OldSnapshotKeepsModelCoverageUnknown(t *testing.T) {
	s := roundTripBase("d")
	s.Coverage = []Coverage{{Kind: "coverage", Path: "src/a.ts", Blob: "b2", Extractors: []ExtractorRun{
		{ID: "chronicle-scan", Version: "fact-schema@1", Status: "extracted"},
		{ID: "chronicle-structural", Version: "fact-schema@1", Status: "extracted"},
	}}}
	g, closer, err := Load(s, testRegistry(t), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer closer()
	out, err := FromStore(g.Store(), ExportOptions{PrevSeq: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Coverage) != 1 {
		t.Fatalf("coverage = %+v", out.Coverage)
	}
	c := out.Coverage[0]
	if c.Blob != "b2" {
		t.Errorf("file blob = %q, want b2", c.Blob)
	}
	for _, e := range c.Extractors {
		if e.Blob != "" {
			t.Errorf("extractor %s gained blob %q on restore", e.ID, e.Blob)
		}
	}
	if ms, _ := modelState([]Coverage{c}, "b2"); ms != ModelUnknown {
		t.Errorf("model state = %q, want unknown", ms)
	}
}

// Restore -> export is the identity on coverage records and on the content id.
func TestSnapshot_RestoreExportRoundTripIsIdentity(t *testing.T) {
	run := func(id, blob, status string) ExtractorRun {
		return ExtractorRun{ID: id, Version: "fact-schema@1", Status: status, Blob: blob}
	}
	s := roundTripBase("d")
	s.Nodes = []Node{{Kind: "node", ID: "code:module:d:a", Layer: "code", Type: "module", Domain: "d", Name: "a", Status: "active"}}
	s.Coverage = []Coverage{
		// (i) all blobs equal
		{Kind: "coverage", Path: "src/equal.ts", Blob: "b2", Extractors: []ExtractorRun{run("chronicle-scan", "b2", "extracted"), run("chronicle-structural", "b2", "extracted")}},
		// (ii) scan behind structural
		{Kind: "coverage", Path: "src/behind.ts", Blob: "b2", Extractors: []ExtractorRun{run("chronicle-scan", "b1", "extracted"), run("chronicle-structural", "b2", "extracted")}},
		// (iii) merge-disputed: nothing is trusted
		{Kind: "coverage", Path: "src/disputed.ts", Blob: "", Extractors: []ExtractorRun{run("chronicle-scan", "", "extracted"), run("chronicle-structural", "", "extracted")}},
		// (iv) old format
		{Kind: "coverage", Path: "src/old.ts", Blob: "b2", Extractors: []ExtractorRun{run("chronicle-scan", "", "extracted"), run("chronicle-structural", "", "extracted")}},
		// a skipped model entry keeps its status
		{Kind: "coverage", Path: "src/skipped.ts", Blob: "b3", Extractors: []ExtractorRun{run("chronicle-scan", "b3", "skipped"), run("chronicle-structural", "b3", "extracted")}},
	}
	want := encodeRT(t, s)
	wantID := contentIDOf(t, want)

	in, _, err := Decode(bytes.NewReader(want), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	g, closer, err := Load(in, testRegistry(t), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer closer()
	out, err := FromStore(g.Store(), ExportOptions{PrevSeq: 2})
	if err != nil {
		t.Fatal(err)
	}
	var gotCov, wantCov strings.Builder
	gotBytes := encodeRT(t, out)
	for _, l := range strings.Split(string(gotBytes), "\n") {
		if strings.Contains(l, `"kind":"coverage"`) {
			gotCov.WriteString(l + "\n")
		}
	}
	for _, l := range strings.Split(string(want), "\n") {
		if strings.Contains(l, `"kind":"coverage"`) {
			wantCov.WriteString(l + "\n")
		}
	}
	if gotCov.String() != wantCov.String() {
		t.Fatalf("coverage records differ after restore -> export:\nwant:\n%s\ngot:\n%s", wantCov.String(), gotCov.String())
	}
	if gotID := contentIDOf(t, gotBytes); gotID != wantID {
		t.Errorf("content id changed: %s -> %s", wantID, gotID)
	}
}
