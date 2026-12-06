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

func TestBuildCoverageAcrossIncrementalSnapshots(t *testing.T) {
	files := sixFiles()
	root, head := newCodeRepoT(t, files)
	first, err := BuildSnapshot(t.Context(), buildIn(root, head, t.TempDir(), allAnswers(files, ctrlAnswer("/base"))))
	if err != nil {
		t.Fatal(err)
	}
	writeT(t, root, "src/f1.ts", "export const changed = 1;\n")
	next := commitAllT(t, root, "one changed file")
	in := buildIn(root, next, t.TempDir(), allAnswers(files, emptyAnswer))
	in.Base = &Base{CodeSha: head, Files: first.Files}
	second, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	pf, err := ParseProfileFile(second.Files.Profile)
	if err != nil {
		t.Fatal(err)
	}
	if second.ModelCoverage.Sent != 1 || pf.ModelCoverage == nil || pf.ModelCoverage.Sent != len(files) || pf.ModelCoverage.Empty != 1 {
		t.Fatalf("run=%+v signed snapshot=%+v", second.ModelCoverage, pf.ModelCoverage)
	}
	writeT(t, root, "src/f2.ts", "export const next = 2;\n")
	last := commitAllT(t, root, "one failed file")
	in = buildIn(root, last, t.TempDir(), &countingBackend{failPaths: map[string]bool{"src/f2.ts": true}})
	in.Base = &Base{CodeSha: next, Files: second.Files}
	third, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	pf, err = ParseProfileFile(third.Files.Profile)
	if err != nil {
		t.Fatal(err)
	}
	if !third.Partial || pf.CoverageScope != "snapshot" || pf.ModelCoverage.Sent != len(files) ||
		pf.ModelCoverage.Failed != 1 || pf.ModelCoverage.Empty != 1 || len(pf.FailedFiles) != 1 ||
		pf.FailedFiles[0].Path != "src/f2.ts" || pf.FailedFiles[0].Error == "" {
		t.Fatalf("snapshot with failed extraction: coverage=%+v failures=%+v", pf.ModelCoverage, pf.FailedFiles)
	}

}

func TestBuildNarrowedProfileRetiresRealOutOfScopeFacts(t *testing.T) {
	files := map[string]string{
		"src/removed.ts":  "export const removed = 1;\n",
		"src/retained.ts": "export const retained = 1;\n",
	}
	root, head := newCodeRepoT(t, files)
	base, err := BuildSnapshot(t.Context(), buildIn(root, head, t.TempDir(), &factsBackend{}))
	if err != nil {
		t.Fatal(err)
	}
	nodes, _ := graphIDs(t, base)
	if !strings.Contains(strings.Join(nodes, " "), "m-src-removed-ts") {
		t.Fatalf("base has no real out-of-scope fixture fact: %v", nodes)
	}
	in := buildIn(root, head, t.TempDir(), &factsBackend{})
	in.Base = &Base{CodeSha: head, Files: base.Files}
	fixed := *base.Profile
	fixed.Profile.Scope.Include = []ScopeRule{{Glob: "src/retained.ts"}}
	in.Profile.Fixed = &fixed
	narrowed, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	nodes, _ = graphIDs(t, narrowed)
	keys := strings.Join(nodes, " ")
	if strings.Contains(keys, "m-src-removed-ts") || !strings.Contains(keys, "m-src-retained-ts") {
		t.Fatalf("narrowed snapshot facts: %s", keys)
	}
}

// The signed denominator is the files of the current tree inside the current
// scope: a deleted or renamed path, a path outside a narrowed scope and a
// changed file whose new content has no recorded outcome must not be counted
// with the old outcome of the previous blob.
func TestBuildCoverageDenominatorFollowsCurrentTreeScopeAndBlob(t *testing.T) {
	files := sixFiles()
	root, head := newCodeRepoT(t, files)
	first, err := BuildSnapshot(t.Context(), buildIn(root, head, t.TempDir(), &factsBackend{}))
	if err != nil {
		t.Fatal(err)
	}
	gitT(t, root, "rm", "-q", "src/f6.ts")
	gitT(t, root, "mv", "src/f5.ts", "src/g5.ts")
	next := commitAllT(t, root, "delete one file, rename another")
	in := buildIn(root, next, t.TempDir(), &factsBackend{})
	in.Base = &Base{CodeSha: head, Files: first.Files}
	second, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	pf, err := ParseProfileFile(second.Files.Profile)
	if err != nil {
		t.Fatal(err)
	}
	if pf.CoverageScope != "snapshot" || pf.ModelCoverage == nil || pf.ModelCoverage.Sent != len(files)-1 ||
		pf.ModelCoverage.WithFacts != len(files)-1 || pf.ModelCoverageUnknown != 0 {
		t.Fatalf("after delete and rename: %+v unknown=%d", pf.ModelCoverage, pf.ModelCoverageUnknown)
	}

	in = buildIn(root, next, t.TempDir(), &factsBackend{})
	in.Base = &Base{CodeSha: next, Files: second.Files}
	fixed := *second.Profile
	fixed.Profile.Scope.Include = []ScopeRule{{Glob: "src/f1.ts"}, {Glob: "src/f2.ts"}, {Glob: "src/g5.ts"}}
	in.Profile.Fixed = &fixed
	third, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if pf, err = ParseProfileFile(third.Files.Profile); err != nil {
		t.Fatal(err)
	}
	if pf.CoverageScope != "snapshot" || pf.ModelCoverage == nil || pf.ModelCoverage.Sent != 3 ||
		pf.ModelCoverage.WithFacts != 3 || pf.ModelCoverageUnknown != 0 {
		t.Fatalf("after scope narrowing: %+v unknown=%d", pf.ModelCoverage, pf.ModelCoverageUnknown)
	}
}

// A changed file that the worker deliberately skipped keeps no outcome of
// its previous blob and does not leave snapshot coverage incomplete.
func TestBuildCoverageUnreadChangedFileIsSkipped(t *testing.T) {
	files := sixFiles()
	root, head := newCodeRepoT(t, files)
	first, err := BuildSnapshot(t.Context(), buildIn(root, head, t.TempDir(), &factsBackend{}))
	if err != nil {
		t.Fatal(err)
	}
	writeT(t, root, "src/f1.ts", strings.Repeat("export const big = 1;\n", 20000))
	next := commitAllT(t, root, "big")
	in := buildIn(root, next, t.TempDir(), &factsBackend{})
	in.Base = &Base{CodeSha: head, Files: first.Files}
	second, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	pf, err := ParseProfileFile(second.Files.Profile)
	if err != nil {
		t.Fatal(err)
	}
	if pf.ModelCoverage == nil || pf.ModelCoverage.Sent != len(files)-1 || pf.ModelCoverage.WithFacts != len(files)-1 || pf.ModelCoverageUnknown != 0 || pf.ModelCoverage.Skipped != 1 {
		t.Fatalf("unread changed file: %+v unknown=%d", pf.ModelCoverage, pf.ModelCoverageUnknown)
	}
}

// A current tracked blob with no model observation remains unknown.
func TestSnapshotCoverageDistinguishesSkippedFromUnattempted(t *testing.T) {
	root, _ := newCodeRepoT(t, map[string]string{
		"src/read.ts":    "const read = true",
		"src/skip.ts":    "const skip = true",
		"src/unknown.ts": "const unknown = true",
	})
	files, err := trackedIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	snap := &snapshot.Snapshot{Coverage: []snapshot.Coverage{
		{Path: "src/read.ts", Extractors: []snapshot.ExtractorRun{
			{ID: snapshot.ModelExtractorID, Blob: files["src/read.ts"].blob, Status: "model_facts"},
		}},
		{Path: "src/skip.ts", Extractors: []snapshot.ExtractorRun{
			{ID: snapshot.ModelExtractorID, Blob: files["src/skip.ts"].blob, Status: "skipped"},
		}},
	}}
	m := &manifest.Manifest{Domains: []manifest.DomainEntry{
		{Key: "d", Name: "d", Scan: manifest.ScanConfig{Include: []string{"src/**"}}},
	}}
	var pf ProfileFile
	recordSnapshotModelCoverage(&pf, snap, m, root, nil, nil)
	if want := (ModelCoverage{Sent: 1, WithFacts: 1, Skipped: 1}); pf.ModelCoverage == nil ||
		*pf.ModelCoverage != want || pf.ModelCoverageUnknown != 1 {
		t.Fatalf("coverage: %+v, unknown: %d", pf.ModelCoverage, pf.ModelCoverageUnknown)
	}
}

// A file that failed in one build and is read successfully by the next one
// leaves the failed set and counts as measured.
func TestBuildCoverageFailedFileLaterSucceeds(t *testing.T) {
	files := sixFiles()
	root, head := newCodeRepoT(t, files)
	first, err := BuildSnapshot(t.Context(), buildIn(root, head, t.TempDir(), &factsBackend{}))
	if err != nil {
		t.Fatal(err)
	}
	writeT(t, root, "src/f2.ts", "export const next = 2;\n")
	next := commitAllT(t, root, "changed")
	in := buildIn(root, next, t.TempDir(), &countingBackend{failPaths: map[string]bool{"src/f2.ts": true}})
	in.Base = &Base{CodeSha: head, Files: first.Files}
	failed, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	pf, _ := ParseProfileFile(failed.Files.Profile)
	if pf.ModelCoverage == nil || pf.ModelCoverage.Failed != 1 {
		t.Fatalf("setup: %+v", pf.ModelCoverage)
	}
	in = buildIn(root, next, t.TempDir(), &factsBackend{})
	in.Base = &Base{CodeSha: next, Files: failed.Files}
	again, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	pf, err = ParseProfileFile(again.Files.Profile)
	if err != nil {
		t.Fatal(err)
	}
	if again.Partial || pf.ModelCoverage == nil || pf.ModelCoverage.Failed != 0 || pf.ModelCoverage.Sent != len(files) ||
		pf.ModelCoverage.WithFacts != len(files) || pf.ModelCoverageUnknown != 0 || len(pf.FailedFiles) != 0 {
		t.Fatalf("after the retry: %+v unknown=%d failed=%v partial=%v", pf.ModelCoverage, pf.ModelCoverageUnknown, pf.FailedFiles, again.Partial)
	}
}
