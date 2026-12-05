package headless

import (
	"path/filepath"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// A full scan (fresh revision, nothing satisfied) must not hash a single file;
// on a re-run only satisfied files are examined, version first.
func TestReopenStaleReadings_HashesOnlyWhatItMust(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rev, _ := s.CreateRevision("d", "", "sha", "manual", "full", "{}")
	files := []string{"a.ts", "b.ts", "c.ts", "d.ts"}
	covered := map[string]store.CoverageRow{
		"a.ts": {FilePath: "a.ts", ExtractorVersion: "v1", BlobSHA: "blobA"},
		"b.ts": {FilePath: "b.ts", ExtractorVersion: "v-old", BlobSHA: "blobB"},
		"c.ts": {FilePath: "c.ts", ExtractorVersion: "v1", BlobSHA: "blobC"},
	}
	hashed := map[string]int{}
	blobOf := func(p string) (string, error) {
		hashed[p]++
		return map[string]string{"a.ts": "blobA", "c.ts": "CHANGED"}[p], nil
	}
	version := func(_, stored string) bool { return stored == "v1" }

	if err := reopenStaleReadings(s, rev, files, covered, version, blobOf); err != nil {
		t.Fatal(err)
	}
	if len(hashed) != 0 {
		t.Fatalf("fresh revision hashed files: %v", hashed)
	}

	for _, f := range []string{"a.ts", "b.ts", "c.ts"} { // d.ts has no obligation
		id, _ := s.CreateObligation(rev, "d", "scan_file", f, "t")
		if err := s.SatisfyObligationByID(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := reopenStaleReadings(s, rev, files, covered, version, blobOf); err != nil {
		t.Fatal(err)
	}
	if hashed["b.ts"] != 0 || hashed["d.ts"] != 0 || hashed["a.ts"] != 1 || hashed["c.ts"] != 1 {
		t.Fatalf("hash calls = %v (b is stale by version, d was never satisfied: neither needs a hash)", hashed)
	}
	still, _ := s.SatisfiedScanFileTargets(rev)
	if len(still) != 1 || still["a.ts"] != 1 {
		t.Fatalf("only the unchanged a.ts may stay satisfied, got %v", still)
	}
}

// A reading an earlier `chronicle extract` recorded without the scan-config
// suffix is still current after the upgrade; any other version is stale, and a
// full scan (own VersionFor) compares exactly.
func TestVersionCurrent_LegacyExtractVersionSurvivesUpgrade(t *testing.T) {
	const base = "fact-schema@1+packs:abcdef123456"
	const suffix = "+scan-config@deadbeef"
	cases := []struct {
		name, stored, want, suffix string
		defaultVersion, ok       bool
	}{
		{"exact", base + suffix, base + suffix, suffix, true, true},
		{"written before the suffix existed", base, base + suffix, suffix, true, true},
		{"other pack set", "fact-schema@1+packs:000000000000", base + suffix, suffix, true, false},
		{"other config hash", base + "+scan-config@old", base + suffix, suffix, true, false},
		{"no suffix configured", base, base + "x", "", true, false},
		{"full scan compares exactly", base, base + suffix, suffix, false, false},
	}
	for _, c := range cases {
		if got := versionCurrent(c.stored, c.want, c.suffix, c.defaultVersion); got != c.ok {
			t.Errorf("%s: versionCurrent(%q, %q) = %v, want %v", c.name, c.stored, c.want, got, c.ok)
		}
	}
}
