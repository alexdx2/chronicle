package scan

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/alexdx2/chronicle-core/deps"
	"github.com/alexdx2/chronicle-core/graph/prompts"
	"github.com/alexdx2/chronicle-core/llm"
)

func TestSanitizeDescription(t *testing.T) {
	long := strings.Repeat("ж", MaxDescriptionRunes+50)
	for _, tc := range []struct{ name, in, want string }{
		{"plain", "Order API over Postgres.", "Order API over Postgres."},
		{"newlines become one paragraph", "line one\n\nline two\r\n\tindented", "line one line two indented"},
		{"control characters go", "a\x00b\x07c\x1b[31md", "a b c [31md"},
		{"zero width and bidi marks go", "a​b‮c d", "a b c d"},
		{"edges trimmed", "  \n hi \t ", "hi"},
		{"empty", "", ""},
		{"cap on a character boundary", long, strings.Repeat("ж", MaxDescriptionRunes)},
		{"invalid utf8", "a\xffb", "a b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeDescription(tc.in)
			if got != tc.want || !utf8.ValidString(got) {
				t.Fatalf("SanitizeDescription(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseProfile_DescriptionIsOptionalAndBounded(t *testing.T) {
	base := `"technologies":[{"id":"go","language":"go","role":"http","evidence":["go.mod:1"],"pack":"go"}],"scope":{"include":[{"glob":"**","reason":"all"}]}`
	p, err := ParseProfile(`{"description":"  Orders\nservice.\u0000 Stores orders in Postgres.  ",` + base + `}`)
	if err != nil || p.Description != "Orders service. Stores orders in Postgres." {
		t.Fatalf("description = %q, %v", p.Description, err)
	}
	p, err = ParseProfile(`{` + base + `}`)
	if err != nil || p.Description != "" {
		t.Fatalf("missing description: %q, %v", p.Description, err)
	}
	p, err = ParseProfile(`{"description":"` + strings.Repeat("x", 5000) + `",` + base + `}`)
	if err != nil || len(p.Description) != MaxDescriptionRunes {
		t.Fatalf("capped description has %d characters, %v", len(p.Description), err)
	}
}

func TestSeedProfileLeavesTheDescriptionEmpty(t *testing.T) {
	p := SeedProfile(SeedResult{Tech: []string{"go"}, Include: []string{"**/*.go"}}, deps.Report{})
	if p.Description != "" {
		t.Fatalf("seed description = %q", p.Description)
	}
}

func TestParseProfileFile_SanitizesAStoredDescription(t *testing.T) {
	pf, err := ParseProfileFile([]byte(`{"profile":{"description":"a\u0000\nb","technologies":[],"scope":{}}}`))
	if err != nil || pf.Profile.Description != "a b" {
		t.Fatalf("%q %v", pf.Profile.Description, err)
	}
}

func TestBuildSnapshot_ModelDescriptionReachesProfileFileAndIsReusedVerbatim(t *testing.T) {
	root, head := tsRepoT(t)
	answer := strings.Replace(tsProfileAnswer, `{"technologies"`, `{"description":"Kafka consumer in TypeScript.\nIt keeps counters.","technologies"`, 1)
	in := buildIn(root, head, t.TempDir(), llm.NewFake("testdata/fake"))
	in.Profile.Backend = &cannedBackend{answers: []string{answer}}
	first, err := BuildSnapshot(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	pf, _ := ParseProfileFile(first.Files.Profile)
	const want = "Kafka consumer in TypeScript. It keeps counters."
	if pf.Profile.Description != want {
		t.Fatalf("snapshot description = %q", pf.Profile.Description)
	}

	// An incremental build with no profile model inherits it.
	head2 := commitFileT(t, root, "src/b.ts", "export const b = 2")
	in = buildIn(root, head2, t.TempDir(), llm.NewFake("testdata/fake"))
	in.Base = &Base{CodeSha: head, Files: first.Files}
	second, err := BuildSnapshot(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := ParseProfileFile(second.Files.Profile); got.Profile.Description != want {
		t.Fatalf("inherited description = %q", got.Profile.Description)
	}

	// An approved (fixed) profile is used as it stands, edited description included.
	fixed := pf
	fixed.Profile.Description = "Edited by an administrator."
	in = buildIn(root, head2, t.TempDir(), llm.NewFake("testdata/fake"))
	in.Profile = ProfileOptions{Fixed: &fixed}
	third, err := BuildSnapshot(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := ParseProfileFile(third.Files.Profile)
	if got.Profile.Description != "Edited by an administrator." || !reflect.DeepEqual(got.Profile, fixed.Profile) {
		t.Fatalf("fixed profile not verbatim: %+v", got.Profile)
	}
}

func TestBuildSnapshot_NoDescriptionStaysEmptyOnTheSeed(t *testing.T) {
	root, head := tsRepoT(t)
	res, err := BuildSnapshot(context.Background(), buildIn(root, head, t.TempDir(), llm.NewFake("testdata/fake")))
	if err != nil {
		t.Fatal(err)
	}
	if pf, _ := ParseProfileFile(res.Files.Profile); pf.Profile.Description != "" || !pf.Seeded {
		t.Fatalf("seed profile: %+v", pf.Profile)
	}
}

func TestProfilePrompt_AsksForADescription(t *testing.T) {
	if !strings.Contains(profilePrompt, `"description"`) || !strings.Contains(profilePrompt, "400 characters") {
		t.Fatal("the profile prompt does not ask for a description")
	}
}

func TestBuildSnapshot_ProfileFileAndProposalCarryPackFileCounts(t *testing.T) {
	root, head := tsRepoT(t)
	in := buildIn(root, head, t.TempDir(), llm.NewFake("testdata/fake"))
	in.Profile = ProfileOptions{Backend: &cannedBackend{answers: []string{tsProfileAnswer}}, OnPrepared: func(_ context.Context, pf ProfileFile, obs ProfileObservation) error {
		if obs.CoreOnlyFiles == nil || obs.FilesInScope != 2 {
			t.Errorf("proposal observation: %+v", obs)
		}
		if n := packFiles(obs.PackFiles, "typescript"); n != 1 || *obs.CoreOnlyFiles != 1 { // src/a.ts has the pack, package.json only the core guide
			t.Errorf("proposal pack files = %+v, core only %d", obs.PackFiles, *obs.CoreOnlyFiles)
		}
		return nil
	}}
	if _, err := BuildSnapshot(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	in = buildIn(root, head, t.TempDir(), llm.NewFake("testdata/fake"))
	in.Profile.Backend = &cannedBackend{answers: []string{tsProfileAnswer}}
	res, err := BuildSnapshot(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	pf, _ := ParseProfileFile(res.Files.Profile)
	if pf.CoreOnlyFiles == nil || *pf.CoreOnlyFiles != 1 || packFiles(pf.PackFiles, "typescript") != 1 {
		t.Fatalf("snapshot pack files = %+v core only %v", pf.PackFiles, pf.CoreOnlyFiles)
	}
	// A profile file written before the counts existed reports them as unknown, not zero.
	old, err := ParseProfileFile([]byte(`{"profile":{"technologies":[],"scope":{}},"packs":[{"id":"typescript","version":"1"}]}`))
	if err != nil || old.CoreOnlyFiles != nil || old.PackFiles != nil {
		t.Fatalf("old profile: %+v %v", old, err)
	}
}

func packFiles(list []PackFileCount, id string) int {
	for _, p := range list {
		if p.ID == id {
			return p.Files
		}
	}
	return -1
}

func TestPlanCarriesFilesPerLayerAndFactsAreGrouped(t *testing.T) {
	root, head := newCodeRepoT(t, map[string]string{
		"src/a.ts":             "export const a = 1",
		"src/client/b.ts":      "export const b = 2",
		"openapi/api.yaml":     "openapi: 3.0.0",
		"test/a.spec.ts":       "it('x', () => {})",
		"src/messaging/pub.ts": "export const p = 3",
	})
	var plan Plan
	in := buildIn(root, head, t.TempDir(), llm.NewFake("testdata/fake"))
	in.OnPlan = func(p Plan) { plan = p }
	in.Backend = &factsBackend{}
	var mu sync.Mutex
	models := 0
	in.OnFacts = func(path string, g map[string]int) {
		mu.Lock()
		models += g["models"]
		mu.Unlock()
	}
	if _, err := BuildSnapshot(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if models != plan.ToSend { // one model fact per file sent
		t.Fatalf("OnFacts counted %d model facts for %d files", models, plan.ToSend)
	}
	total := 0
	for name, n := range plan.Layers {
		total += n
		known := false
		for _, l := range LayerNames {
			known = known || l == name
		}
		if !known {
			t.Fatalf("unknown layer %q", name)
		}
	}
	if total != plan.ToSend || plan.Layers["tests"] != 1 || plan.Layers["structure"] < 1 {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestFactGroups(t *testing.T) {
	got := FactGroups(map[string]int{"endpoint": 2, "model": 1, "enum": 1, "http_call": 1, "calls_endpoint": 2, "produces": 1, "consumes": 2, "declares_service": 1, "import": 9, "injects": 4})
	want := map[string]int{"endpoints": 2, "models": 2, "calls": 3, "topics": 3, "services": 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}

func TestCountPackFilesCoreOnly(t *testing.T) {
	root, _ := newCodeRepoT(t, map[string]string{"a.ts": "export const a = 1", "README.md": "hi"})
	counts, core := CountPackFiles(root, []string{"a.ts", "README.md", "missing.ts"}, prompts.BuiltinCatalog(), []string{"typescript"})
	if packFiles(counts, "typescript") != 1 || core != 1 {
		t.Fatalf("%+v core only %d", counts, core)
	}
}
