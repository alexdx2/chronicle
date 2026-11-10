package scan

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/snapshot"
)

// A file the model could not read (too large) is recorded at its current blob,
// but the freshness report must not call the model layer current.
func TestFullScan_SkippedOversizeFileIsNotModelCovered(t *testing.T) {
	e := newScanRepoT(t, fiveFiles(), true)
	big := "export const big = '" + strings.Repeat("x", 300000) + "';\n"
	writeT(t, e.root, "src/f1.ts", big)
	commitAllT(t, e.root, "oversize f1")
	b := &countingBackend{}
	if _, err := FullScan(context.Background(), e.g, fullOpts(e, b)); err != nil {
		t.Logf("FullScan: %v (a skipped file may be reported)", err)
	}
	if b.calls["src/f1.ts"] != 0 {
		t.Fatalf("the oversize file was sent to the model: %v", b.calls)
	}
	snap, err := snapshot.FromStore(e.s, snapshot.ExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	snap.Header.Domains = []string{"d"}
	man, err := manifest.LoadFile(e.root + "/.depbot/chronicle.domain.yaml")
	if err != nil {
		t.Fatal(err)
	}
	fr, err := snapshot.ComputeFreshness(e.root, snap, snapshot.GraphVersion{}, man, "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]snapshot.FileFreshness{}
	for _, f := range fr.Files {
		got[f.Path] = f
	}
	if f := got["src/f1.ts"]; f.Model != snapshot.ModelUnread || f.ModelStatus != "skipped" {
		t.Errorf("src/f1.ts = %+v, want model unread (skipped)", f)
	}
	if f := got["src/f2.ts"]; f.Model != snapshot.ModelCurrent {
		t.Errorf("src/f2.ts = %+v, want model current", f)
	}
}

// Dropping the extractor blobs from a snapshot gives the format that predates
// them. Restoring that must neither mark the model as covering the files nor
// send the whole repository to the model again.
func TestRestoreOldSnapshot_DoesNotResendEverything(t *testing.T) {
	root, head := newCodeRepoT(t, sixFiles())
	first, err := BuildSnapshot(context.Background(), buildIn(root, head, t.TempDir(), &factsBackend{}))
	if err != nil {
		t.Fatal(err)
	}
	old := decodeT(t, first.Files)
	if len(old.Coverage) == 0 {
		t.Fatal("first build has no coverage")
	}
	for i := range old.Coverage {
		for j := range old.Coverage[i].Extractors {
			old.Coverage[i].Extractors[j].Blob = ""
		}
	}
	var buf bytes.Buffer
	if err := snapshot.Encode(&buf, old); err != nil {
		t.Fatal(err)
	}
	oldFiles := first.Files
	oldFiles.Graph = buf.Bytes()

	b := &factsBackend{}
	in := buildIn(root, head, t.TempDir(), b)
	in.Base = &Base{CodeSha: head, Files: oldFiles}
	var plans []Plan
	in.OnPlan = func(p Plan) { plans = append(plans, p) }
	second, err := BuildSnapshot(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if b.total() != 0 {
		t.Fatalf("model calls = %d after restoring an old snapshot with nothing changed, want 0 (plans %+v)", b.total(), plans)
	}
	got := decodeT(t, second.Files)
	scanEntries := 0
	for _, c := range got.Coverage {
		if blobOf(old, c.Path) != c.Blob {
			t.Errorf("%s: file blob %q -> %q", c.Path, blobOf(old, c.Path), c.Blob)
		}
		for _, e := range c.Extractors {
			if e.ID == snapshot.ModelExtractorID {
				scanEntries++
				if e.Blob != "" {
					t.Errorf("%s: chronicle-scan entry gained blob %q without a reading", c.Path, e.Blob)
				}
			}
		}
	}
	if scanEntries == 0 {
		t.Fatal("no chronicle-scan entries in the rebuilt snapshot")
	}
}
