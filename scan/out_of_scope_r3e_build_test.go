package scan

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/snapshot"
)

func r3eActiveNodes(s *snapshot.Snapshot) []string {
	var out []string
	for _, n := range s.Nodes {
		if n.Status == "active" {
			out = append(out, n.ID)
		}
	}
	return out
}

func r3eHas(keys []string, frag string) bool {
	for _, k := range keys {
		if strings.Contains(k, frag) {
			return true
		}
	}
	return false
}

// Item 59, case one (the item-48 repro through the incremental snapshot build): the file that holds the global
// route prefix leaves the include; the in-scope controller's endpoints stay, as in a full build.
func TestIncrementalBuild_PrefixFileLeavingScopeKeepsInScopeEndpoints(t *testing.T) {
	root, head1 := newCodeRepoT(t, map[string]string{"main.ts": r3dMain, "src/orders.controller.ts": r3dCtrl,
		".depbot/chronicle.domain.yaml": r3dManifest(`"**/*.ts"`)})
	b := &answerBackend{answers: map[string]string{"src/orders.controller.ts": r3dEndpointAnswer()}}
	first, err := BuildSnapshot(t.Context(), buildIn(root, head1, t.TempDir(), b))
	if err != nil {
		t.Fatal(err)
	}
	if got := r3eActiveNodes(decodeT(t, first.Files)); !r3eHas(got, "/api/orders") {
		t.Fatalf("setup: the prefix was not applied: %v", got)
	}

	writeT(t, root, ".depbot/chronicle.domain.yaml", r3dManifest(`"src/**/*.ts"`))
	head2 := commitAllT(t, root, "narrow")
	in := buildIn(root, head2, t.TempDir(), b)
	in.Base = &Base{CodeSha: head1, Files: first.Files}
	second, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Incremental {
		t.Fatal("the build was not incremental")
	}
	if got := r3eActiveNodes(decodeT(t, second.Files)); !r3eHas(got, "/api/orders") {
		t.Errorf("the incremental build retired the in-scope endpoints; active: %v", got)
	}
}

// Item 59, case two: two domains; a stops including a/old/**. The incremental build retires a's facts on
// a/old/o.ts as a full build does, though no domain maps the file under the new manifest.
func TestIncrementalBuild_DomainDroppingAPathRetiresItsFacts(t *testing.T) {
	manifest := func(aInclude string) string {
		return "domains:\n  a:\n    scan:\n      include: [" + aInclude + "]\n  b:\n    scan:\n      include: [\"b/**\"]\ntech: [typescript]\n"
	}
	root, head1 := newCodeRepoT(t, map[string]string{
		"a/keep/k.ts": "route('GET', '/keep', k)\n", "a/old/o.ts": "route('GET', '/old', o)\n", "b/b.ts": "route('GET', '/bee', b)\n",
		".depbot/chronicle.domain.yaml": manifest(`"a/**"`)})
	b := &answerBackend{answers: map[string]string{
		"a/keep/k.ts": ctrlAnswer("/keep"), "a/old/o.ts": ctrlAnswer("/old"), "b/b.ts": ctrlAnswer("/bee"),
	}}
	first, err := BuildSnapshot(t.Context(), buildIn(root, head1, t.TempDir(), b))
	if err != nil {
		t.Fatal(err)
	}
	if got := r3eActiveNodes(decodeT(t, first.Files)); !r3eHas(got, "/old") || !r3eHas(got, "/keep") {
		t.Fatalf("setup: %v", got)
	}

	writeT(t, root, ".depbot/chronicle.domain.yaml", manifest(`"a/keep/**"`))
	head2 := commitAllT(t, root, "narrow a")
	in := buildIn(root, head2, t.TempDir(), b)
	in.Base = &Base{CodeSha: head1, Files: first.Files}
	second, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	got := r3eActiveNodes(decodeT(t, second.Files))
	if r3eHas(got, "/old") || r3eHas(got, "a/old") {
		t.Errorf("a still holds facts of the dropped file: %v", got)
	}
	if !r3eHas(got, "/keep") || !r3eHas(got, "/bee") {
		t.Errorf("the build lost in-scope facts: %v", got)
	}
}

// Round 3f, item 69: domain a stops including a/old/**, and domain b now does. The incremental build retires
// a's facts on the file, but the snapshot keeps the coverage record of the path (it carries no domain): b's
// read of it stands, so the NEXT build does not send the file to the model again.
func TestIncrementalBuild_AFileAnotherDomainNowIncludesKeepsItsCoverage(t *testing.T) {
	manifest := func(a, b string) string {
		return "domains:\n  a:\n    scan:\n      include: [" + a + "]\n  b:\n    scan:\n      include: [" + b + "]\ntech: [typescript]\n"
	}
	root, head1 := newCodeRepoT(t, map[string]string{
		"a/keep/k.ts": "route('GET', '/keep', k)\n", "a/old/o.ts": "route('GET', '/old', o)\n", "b/b.ts": "route('GET', '/bee', b)\n",
		".depbot/chronicle.domain.yaml": manifest(`"a/**"`, `"b/**"`)})
	b := &answerBackend{answers: map[string]string{
		"a/keep/k.ts": ctrlAnswer("/keep"), "a/old/o.ts": ctrlAnswer("/old"), "b/b.ts": ctrlAnswer("/bee"),
	}}
	first, err := BuildSnapshot(t.Context(), buildIn(root, head1, t.TempDir(), b))
	if err != nil {
		t.Fatal(err)
	}

	writeT(t, root, ".depbot/chronicle.domain.yaml", manifest(`"a/keep/**"`, `"b/**", "a/old/**"`))
	head2 := commitAllT(t, root, "move a/old to b")
	in := buildIn(root, head2, t.TempDir(), b)
	in.Base = &Base{CodeSha: head1, Files: first.Files}
	second, err := BuildSnapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Incremental {
		t.Fatal("the second build was not incremental")
	}
	// a third build over the second, with nothing changed, reads nothing more
	before := b.calls["a/old/o.ts"]
	covered := false
	for _, c := range decodeT(t, second.Files).Coverage {
		covered = covered || c.Path == "a/old/o.ts"
	}
	if !covered {
		t.Error("the second snapshot lost the coverage record of a file domain b now includes")
	}
	writeT(t, root, "README.md", "notes\n")
	head3 := commitAllT(t, root, "docs")
	in3 := buildIn(root, head3, t.TempDir(), b)
	in3.Base = &Base{CodeSha: head2, Files: second.Files}
	if _, err := BuildSnapshot(t.Context(), in3); err != nil {
		t.Fatal(err)
	}
	if after := b.calls["a/old/o.ts"]; after != before {
		t.Errorf("a/old/o.ts was sent to the model %d more time(s) though b's coverage of it stood", after-before)
	}
}

// Round 3f, item 70: in a snapshot build of a repository with no committed manifest the profile's scope is
// written as the manifest. A file the PROFILE dropped is still reached by the route engine (the composed route
// is added, W9-ADD-OUT-OF-SCOPE); only an exclude the repository states itself (a committed manifest) withholds
// the route of a file.
func TestBuildSnapshot_ARouteOfAProfileDroppedFileIsAddedButNotOfAManifestExcludedOne(t *testing.T) {
	files := map[string]string{
		"src/app.ts":       "import express from 'express'\nimport { legacy } from '../legacy/router'\nconst app = express()\napp.use('/legacy', legacy)\napp.listen(80)\n",
		"legacy/router.ts": "import express from 'express'\nexport const legacy = express.Router()\nlegacy.get('/ping', h)\n",
	}
	answers := map[string]string{"src/app.ts": `{"status":"extracted","from_type":"controller","facts":[]}`}
	run := func(t *testing.T, committed string) []string {
		f := map[string]string{}
		for k, v := range files {
			f[k] = v
		}
		if committed != "" {
			f[".depbot/chronicle.domain.yaml"] = committed
		}
		root, sha := newCodeRepoT(t, f)
		in := buildIn(root, sha, t.TempDir(), &answerBackend{answers: answers})
		in.Profile = ProfileOptions{Fixed: &ProfileFile{ScopeSource: "approved", Profile: Profile{
			Technologies: []Technology{{ID: "typescript", Pack: "none"}},
			Scope:        Scope{Include: []ScopeRule{{Glob: "src/**", Reason: "approved scope"}}},
		}}}
		res, err := BuildSnapshot(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		return r3eActiveNodes(decodeT(t, res.Files))
	}
	t.Run("profile-dropped file: the route is added", func(t *testing.T) {
		if got := run(t, ""); !r3eHas(got, "/legacy/ping") {
			t.Errorf("GET /legacy/ping is missing; active: %v", got)
		}
	})
	t.Run("manifest-excluded file: the route is not added", func(t *testing.T) {
		got := run(t, "domains:\n  proj:\n    name: proj\n    scan:\n      include: [\"src/**\"]\ntech: [typescript]\n")
		if r3eHas(got, "/legacy/ping") {
			t.Errorf("a route of a file the committed manifest excludes was added: %v", got)
		}
	})
}
