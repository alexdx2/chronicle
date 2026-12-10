package scan

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/llm"
)

// W13a: a failed profile answer must not narrow the scan.

type scriptStep struct {
	text string
	err  error
}

// scriptedBackend answers from a list and remembers every request.
type scriptedBackend struct {
	steps []scriptStep
	seen  []llm.Request
}

func (s *scriptedBackend) Name() string  { return "scripted" }
func (s *scriptedBackend) Model() string { return "t" }
func (s *scriptedBackend) Complete(_ context.Context, r llm.Request) (llm.Response, error) {
	s.seen = append(s.seen, r)
	if len(s.seen) > len(s.steps) {
		return llm.Response{}, errors.New("script exhausted")
	}
	st := s.steps[len(s.seen)-1]
	return llm.Response{Text: st.text}, st.err
}

type windowedScripted struct {
	scriptedBackend
	window int
}

func (w *windowedScripted) ContextWindow() int { return w.window }

var errTrunc = fmt.Errorf("llm: gemini: %w (MAX_TOKENS)", llm.ErrTruncated)

func profileReq() llm.Request {
	return llm.Request{System: "sys", User: "File: profile\nbody", MaxTokens: profileMaxTokens}
}

func TestW13a_TruncatedThenValidAnswerAsksAgainWithMoreRoom(t *testing.T) {
	b := &scriptedBackend{steps: []scriptStep{{err: errTrunc}, {text: goodProfile}}}
	p, err := RequestProfileWith(context.Background(), b, profileReq(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Technologies) != 1 {
		t.Fatalf("profile = %+v", p)
	}
	if len(b.seen) != 2 {
		t.Fatalf("requests = %d", len(b.seen))
	}
	if b.seen[1].MaxTokens != 2*b.seen[0].MaxTokens {
		t.Fatalf("budgets %d then %d, want the second to be double", b.seen[0].MaxTokens, b.seen[1].MaxTokens)
	}
	if !strings.HasPrefix(b.seen[1].User, b.seen[0].User) || b.seen[1].User == b.seen[0].User {
		t.Fatalf("the retry must append one line to the first message: %q", b.seen[1].User)
	}
	if b.seen[1].System != b.seen[0].System {
		t.Fatal("the system prompt must stay as it was")
	}
}

func TestW13a_ThreeTruncatedAnswersGiveTruncatedErrorWithAttempts(t *testing.T) {
	b := &scriptedBackend{steps: []scriptStep{{err: errTrunc}, {err: errTrunc}, {err: errTrunc}, {text: goodProfile}}}
	_, err := RequestProfileWith(context.Background(), b, profileReq(), nil)
	if !errors.Is(err, llm.ErrTruncated) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "3 attempts") {
		t.Fatalf("the error must say how many attempts were made: %v", err)
	}
	if len(b.seen) != 3 {
		t.Fatalf("requests = %d, want 3", len(b.seen))
	}
	got := []int{b.seen[0].MaxTokens, b.seen[1].MaxTokens, b.seen[2].MaxTokens}
	if got[1] != 2*got[0] || got[2] != 2*got[1] {
		t.Fatalf("budgets %v, want each double the last", got)
	}
}

func TestW13a_OtherBackendErrorIsNotRetried(t *testing.T) {
	boom := errors.New("connection reset")
	b := &scriptedBackend{steps: []scriptStep{{err: boom}, {text: goodProfile}}}
	_, err := RequestProfileWith(context.Background(), b, profileReq(), nil)
	if !errors.Is(err, boom) || errors.Is(err, llm.ErrTruncated) {
		t.Fatalf("err = %v", err)
	}
	if len(b.seen) != 1 {
		t.Fatalf("requests = %d, want 1", len(b.seen))
	}
}

func TestW13a_ErrorAfterTruncationKeepsTheTruncationAsTheCause(t *testing.T) {
	boom := errors.New("http 400: max_tokens too large")
	b := &scriptedBackend{steps: []scriptStep{{err: errTrunc}, {err: boom}}}
	_, err := RequestProfileWith(context.Background(), b, profileReq(), nil)
	if !errors.Is(err, llm.ErrTruncated) || !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if len(b.seen) != 2 {
		t.Fatalf("requests = %d", len(b.seen))
	}
}

func TestW13a_TruncationThenRejectionThenValid(t *testing.T) {
	b := &scriptedBackend{steps: []scriptStep{{err: errTrunc}, {text: "garbage"}, {text: goodProfile}}}
	if _, err := RequestProfileWith(context.Background(), b, profileReq(), nil); err != nil {
		t.Fatal(err)
	}
	if len(b.seen) != 3 || !strings.Contains(b.seen[2].User, "was rejected") || b.seen[2].MaxTokens < b.seen[1].MaxTokens {
		t.Fatalf("requests = %+v", b.seen)
	}
}

func TestW13a_WindowedBackendNeverGetsMoreThanItsWindowAllows(t *testing.T) {
	req := profileReq()
	promptTokens := (len(req.System) + len(req.User) + profileCharsPerToken - 1) / profileCharsPerToken
	// room for 6000 answer tokens: the second attempt is clamped to it, a third has no larger budget
	b := &windowedScripted{window: promptTokens + profileOutputReserve + 6000}
	b.steps = []scriptStep{{err: errTrunc}, {err: errTrunc}, {err: errTrunc}, {text: goodProfile}}
	_, err := RequestProfileWith(context.Background(), b, req, nil)
	if !errors.Is(err, llm.ErrTruncated) {
		t.Fatalf("err = %v", err)
	}
	if len(b.seen) != 2 || b.seen[1].MaxTokens != 6000 {
		t.Fatalf("requests = %d, second budget %d, want 2 and 6000", len(b.seen), b.seen[len(b.seen)-1].MaxTokens)
	}
	// a window with no room above the first budget: no second attempt
	b2 := &windowedScripted{window: promptTokens + profileOutputReserve + profileMaxTokens}
	b2.steps = []scriptStep{{err: errTrunc}, {text: goodProfile}}
	if _, err := RequestProfileWith(context.Background(), b2, req, nil); !errors.Is(err, llm.ErrTruncated) || len(b2.seen) != 1 {
		t.Fatalf("err = %v, requests = %d", err, len(b2.seen))
	}
}

func TestW13a_ReplayWithoutAnAnswerForTheRetryEndsAsAFailureWithTheFirstCause(t *testing.T) {
	dir := t.TempDir()
	rec, err := llm.NewRecorder(dir, &scriptedBackend{steps: []scriptStep{{err: errTrunc}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RequestProfileWith(context.Background(), rec, profileReq(), nil); err == nil {
		t.Fatal("recording run: expected a failure, the script has one step")
	}
	// replay: the first request has its recorded (truncated) answer, the retry has none
	_, err = RequestProfileWith(context.Background(), llm.NewFake(dir), profileReq(), nil)
	if !errors.Is(err, llm.ErrTruncated) {
		t.Fatalf("err = %v", err)
	}
}

func TestW13a_SeedCoversEveryFileTheEngineReadsAsSource(t *testing.T) {
	files := map[string]string{
		"src/core.clj":               "(ns core)",
		"app/Main.hs":                "module Main where",
		"lib/thing.zzq":              "thing { x = 1 }\n",
		"Dockerfile":                 "FROM scratch\n",
		"README.md":                  "# hi\n",
		"data.json":                  "{}\n",
		"blob.zzb":                   "ab\x00cd",
		"node_modules/dep/index.zzq": "dep { }\n",
		"vendor/lib/x.zzv":           "x { }\n",
		"docs/empty.zze":             "",
		".gitignore":                 "build\n",
		"src/handler.go":             "package main\n",
	}
	root := writeTree(t, files)
	var tracked []string
	for p := range files {
		tracked = append(tracked, p)
	}
	seed := Seed(root, tracked)
	has := func(g string) bool {
		for _, i := range seed.Include {
			if i == g {
				return true
			}
		}
		return false
	}
	for _, want := range []string{"**/*.clj", "**/*.hs", "**/*.zzq", "**/*.go", "**/Dockerfile"} {
		if !has(want) {
			t.Errorf("include lacks %s: %v", want, seed.Include)
		}
	}
	for _, not := range []string{"**/*.md", "**/*.json", "**/*.zzb", "**/*.zzv", "**/*.zze", "**/*.gitignore"} {
		if has(not) {
			t.Errorf("include has %s: %v", not, seed.Include)
		}
	}
	// sorted: the extension globs of the families and the fallback files stand together in byte order of the extension
	var exts []string
	for _, g := range seed.Include {
		if strings.HasPrefix(g, "**/*.") && g != "**/*.csproj" {
			exts = append(exts, g)
		}
	}
	for i := 1; i < len(exts); i++ {
		if exts[i-1] > exts[i] {
			t.Errorf("extension globs are not sorted: %v", exts)
		}
	}
	for _, e := range []string{".clj", ".hs", ".zzq", ".go"} {
		found := false
		for _, x := range seed.Exts {
			found = found || x == e
		}
		if !found {
			t.Errorf("SeedResult.Exts lacks %s: %v", e, seed.Exts)
		}
	}
}

func TestW13a_SeedIsTheSameForARepositoryWhoseLanguagesAreAllListed(t *testing.T) {
	root := writeTree(t, map[string]string{"src/a.ts": "export const a = 1", "Dockerfile": "FROM scratch\n", "main.go": "package main\n", "README.md": "x", "data.json": "{}"})
	seed := Seed(root, []string{"src/a.ts", "Dockerfile", "main.go", "README.md", "data.json"})
	want := []string{"**/*.go", "**/*.ts", "**/Dockerfile"}
	if strings.Join(seed.Include, ",") != strings.Join(want, ",") {
		t.Fatalf("include = %v, want %v", seed.Include, want)
	}
}

func TestW13a_DroppedDirectoryIsBroughtBackWithTheExtensionsOfItsFallbackFiles(t *testing.T) {
	base := []string{"svc/src/a.zzq", "svc/src/b.zzq", "svc/notes.md"}
	seed := SeedResult{Include: []string{"**/*.zzq", "**/Dockerfile"}, Exts: []string{".zzq"}}
	got := droppedDirGlobs("svc", Scope{}, seed, base)
	want := []string{"svc/**/*.zzq", "svc/**/Dockerfile"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("globs = %v, want %v", got, want)
	}
}

func TestW13a_ProfileModelAlwaysTruncatingSeedsTheScopeWithTheSourceItReads(t *testing.T) {
	root, head := newCodeRepoT(t, map[string]string{
		"src/core.clj": "(ns core)\n(defn f [] 1)\n",
		"src/util.clj": "(ns util)\n",
		"Dockerfile":   "FROM scratch\n",
		"README.md":    "# x\n",
		"deps.edn":     "{}\n",
	})
	b := &scriptedBackend{steps: []scriptStep{{err: errTrunc}, {err: errTrunc}, {err: errTrunc}}}
	in := buildIn(root, head, t.TempDir(), llm.NewFake("testdata/fake"))
	in.Profile.Backend = b
	var plan Plan
	in.OnPlan = func(p Plan) { plan = p }
	res, err := BuildSnapshot(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.seen) != 3 {
		t.Fatalf("profile requests = %d, want 3", len(b.seen))
	}
	pf, perr := ParseProfileFile(res.Files.Profile)
	if perr != nil || !pf.Seeded || pf.ScopeSource != "seed" || !strings.Contains(pf.SeedReason, "truncated") {
		t.Fatalf("%+v %v", pf, perr)
	}
	var globs []string
	for _, r := range pf.Profile.Scope.Include {
		globs = append(globs, r.Glob)
	}
	if !strings.Contains(strings.Join(globs, ","), "**/*.clj") {
		t.Fatalf("scope include = %v", globs)
	}
	if plan.InScope < 3 { // two .clj files and the Dockerfile
		t.Fatalf("plan = %+v", plan)
	}
	if !hasLimitation(res.QualityWarnings, "profiling model failed") || !hasLimitation(res.QualityWarnings, "truncated") || !hasLimitation(res.QualityWarnings, "seed") {
		t.Fatalf("quality warnings = %v", res.QualityWarnings)
	}
	if res.Partial {
		t.Error("Partial must not change")
	}
}

func TestW13a_NoModelConfiguredIsNotAQualityWarning(t *testing.T) {
	root, head := newCodeRepoT(t, map[string]string{"src/a.ts": "export const a = 1"})
	res, err := BuildSnapshot(context.Background(), buildIn(root, head, t.TempDir(), llm.NewFake("testdata/fake")))
	if err != nil {
		t.Fatal(err)
	}
	if hasLimitation(res.QualityWarnings, "profiling model failed") {
		t.Fatalf("quality warnings = %v", res.QualityWarnings)
	}
}

func TestW13a_FailedScopeCheckIsAQualityWarning(t *testing.T) {
	checks := []LayerCheck{
		{Layer: "scope", Status: CheckFailed, Detail: "1 of 1 controller or handler files are outside the scan scope (src)"},
		{Layer: "structure", Status: CheckFailed, Detail: "other"},
		{Layer: "contracts", Status: CheckOK, Detail: "fine"},
	}
	got := checkQualityWarnings(checks)
	if len(got) != 1 || !strings.Contains(got[0], "scope") || !strings.Contains(got[0], "outside the scan scope") {
		t.Fatalf("warnings = %v", got)
	}
	if got := checkQualityWarnings([]LayerCheck{{Layer: "scope", Status: CheckOK}}); len(got) != 0 {
		t.Fatalf("warnings = %v", got)
	}
}

func TestW13a_ChroniclesOwnStateDirectoryIsNoSource(t *testing.T) {
	files := map[string]string{".depbot/chronicle.db": "this is not a sqlite database", "src/a.ts": "export const a = 1"}
	root := writeTree(t, files)
	seed := Seed(root, []string{".depbot/chronicle.db", "src/a.ts"})
	if strings.Join(seed.Include, ",") != "**/*.ts" {
		t.Fatalf("include = %v", seed.Include)
	}
}

// noTechAnswer is what the model says of a repository in a language no manifest parser and no pack knows: a scope
// and a description, and no technology, because the prompt tells it to leave out what the report does not show.
const noTechAnswer = `{"description":"Field service in Clojure.","technologies":[],"scope":{"include":[{"glob":"src/**/*.clj","reason":"application code"}],"exclude":[],"tests":[]},"notes":[]}`

func TestW13a_NoTechnologiesIsAnAnswerWhenThereWasNothingToCite(t *testing.T) {
	p, err := ParseProfile(noTechAnswer)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateProfileRules(&p, ProfileRules{NothingToCite: true}); err != nil {
		t.Fatalf("nothing to cite: %v", err)
	}
	if err := ValidateProfileRules(&p, ProfileRules{}); !errors.Is(err, ErrNoTechnologies) {
		t.Fatalf("with evidence shown an empty list is refused, got %v", err)
	}
	if err := ValidateProfile(&p, nil); !errors.Is(err, ErrNoTechnologies) {
		t.Fatalf("ValidateProfile stays strict, got %v", err)
	}
	// the other rules still hold without technologies
	q := p
	q.Scope.Include = nil
	if err := ValidateProfileRules(&q, ProfileRules{NothingToCite: true}); err == nil {
		t.Fatal("an empty scope is refused whatever the technologies")
	}

	once := &scriptedBackend{steps: []scriptStep{{text: noTechAnswer}}}
	if _, err := RequestProfileRules(context.Background(), once, profileReq(), ProfileRules{NothingToCite: true}); err != nil || len(once.seen) != 1 {
		t.Fatalf("accepted at once: err %v, requests %d", err, len(once.seen))
	}
	again := &scriptedBackend{steps: []scriptStep{{text: noTechAnswer}, {text: noTechAnswer}}}
	if _, err := RequestProfileRules(context.Background(), again, profileReq(), ProfileRules{}); !errors.Is(err, ErrNoTechnologies) || len(again.seen) != 2 {
		t.Fatalf("with evidence: asked again and refused, got err %v, requests %d", err, len(again.seen))
	}
}

// The build of a repository with no parsed dependency and no seed technology keeps the model's scope when the model
// lists no technology; one whose manifest shows dependencies asks again.
func TestW13a_BuildKeepsTheScopeOfAProfileWithoutTechnologies(t *testing.T) {
	root, head := newCodeRepoT(t, map[string]string{
		"src/core.clj":  "(ns core)\n(defn f [] 1)\n",
		"src/util.clj":  "(ns util)\n",
		"test/core.clj": "(ns core-test)\n",
		"Dockerfile":    "FROM scratch\n",
		"deps.edn":      "{}\n",
	})
	b := &scriptedBackend{steps: []scriptStep{{text: noTechAnswer}}}
	in := buildIn(root, head, t.TempDir(), llm.NewFake("testdata/fake"))
	in.Profile.Backend = b
	res, err := BuildSnapshot(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.seen) != 1 {
		t.Fatalf("profile requests = %d, want 1 (the first answer stands)", len(b.seen))
	}
	pf, perr := ParseProfileFile(res.Files.Profile)
	if perr != nil || pf.Seeded || pf.ScopeSource != "model" {
		t.Fatalf("seeded %v, scope source %q, reason %q, err %v", pf.Seeded, pf.ScopeSource, pf.SeedReason, perr)
	}
	if len(pf.Profile.Technologies) != 0 || len(pf.Profile.Scope.Include) == 0 || pf.Profile.Scope.Include[0].Glob != "src/**/*.clj" {
		t.Fatalf("profile = %+v", pf.Profile)
	}
	if hasLimitation(res.QualityWarnings, "profiling model failed") {
		t.Fatalf("no failure to warn of: %v", res.QualityWarnings)
	}

	// a manifest with dependencies is evidence: the same answer is asked again
	root2, head2 := newCodeRepoT(t, map[string]string{
		"main.go": "package main\nfunc main() {}\n",
		"go.mod":  "module example.com/x\n\ngo 1.22\n\nrequire github.com/segmentio/kafka-go v0.4.47\n",
	})
	b2 := &scriptedBackend{steps: []scriptStep{{text: noTechAnswer}, {text: noTechAnswer}}}
	in2 := buildIn(root2, head2, t.TempDir(), llm.NewFake("testdata/fake"))
	in2.Profile.Backend = b2
	res2, err := BuildSnapshot(context.Background(), in2)
	if err != nil {
		t.Fatal(err)
	}
	pf2, _ := ParseProfileFile(res2.Files.Profile)
	if len(b2.seen) != 2 || !pf2.Seeded {
		t.Fatalf("with dependencies shown: requests %d, seeded %v", len(b2.seen), pf2.Seeded)
	}
}

// A syntax family lists .cc, .h, .sql and .sh, the seed's own list does not: the seed still covers them, since the
// engine reads them as source. A file that has its family by name (Dockerfile.dev) gives its extension nothing, and a
// build file the seed already names keeps one glob.
func TestW13a_SeedCoversTheExtensionsASyntaxFamilyReads(t *testing.T) {
	files := map[string]string{
		"src/Handlers.cc":         "#include \"Handlers.h\"\nint main() { return 0; }\n",
		"src/Handlers.h":          "#pragma once\n",
		"migrations/001_init.sql": "CREATE TABLE reports (id INT);\n",
		"scripts/run.sh":          "#!/bin/sh\necho hi\n",
		"svc/App.csproj":          "<Project></Project>\n",
		"svc/Program.cs":          "class P {}\n",
		"Dockerfile.dev":          "FROM scratch\n",
		"config/app.yaml":         "a: 1\n",
		"notes.xml":               "<a/>\n",
	}
	root := writeTree(t, files)
	var tracked []string
	for p := range files {
		tracked = append(tracked, p)
	}
	seed := Seed(root, tracked)
	count := map[string]int{}
	for _, g := range seed.Include {
		count[g]++
	}
	for _, want := range []string{"**/*.cc", "**/*.h", "**/*.sql", "**/*.sh", "**/*.cs", "**/*.csproj"} {
		if count[want] != 1 {
			t.Errorf("include has %s %d times, want once: %v", want, count[want], seed.Include)
		}
	}
	for _, not := range []string{"**/*.dev", "**/*.yaml", "**/*.xml"} {
		if count[not] != 0 {
			t.Errorf("include has %s: %v", not, seed.Include)
		}
	}
}

// The repository of the first answer: no dependency manifest, no technology the seed could name, sources in a
// language only a syntax family knows. The model says so (no technologies) and scopes the sources; the scope guard
// measures that scope against a seed that sees the same sources, so the model's scope stands.
func TestW13a_ModelScopeOfAFamilyLanguageStandsAgainstTheSeed(t *testing.T) {
	root, head := newCodeRepoT(t, map[string]string{
		"src/Handlers.cc":         "#include \"Handlers.h\"\nint handle() { return 0; }\n",
		"src/Handlers.h":          "#pragma once\nint handle();\n",
		"src/Routes.cc":           "#include \"Handlers.h\"\nint routes() { return handle(); }\n",
		"migrations/001_init.sql": "CREATE TABLE reports (id INT);\n",
		"Dockerfile":              "FROM scratch\n",
		"README.md":               "# x\n",
	})
	answer := `{"description":"A reporting service.","technologies":[],"scope":{"include":[{"glob":"src/**/*.cc","reason":"application code"},{"glob":"src/**/*.h","reason":"headers"},{"glob":"migrations/*.sql","reason":"schema"}],"exclude":[{"glob":"Dockerfile","reason":"infrastructure"}],"tests":[]},"notes":[]}`
	b := &scriptedBackend{steps: []scriptStep{{text: answer}}}
	in := buildIn(root, head, t.TempDir(), llm.NewFake("testdata/fake"))
	in.Profile.Backend = b
	res, err := BuildSnapshot(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.seen) != 1 {
		t.Fatalf("profile requests = %d, want 1", len(b.seen))
	}
	pf, perr := ParseProfileFile(res.Files.Profile)
	if perr != nil || pf.Seeded || pf.ScopeSource != "model" {
		t.Fatalf("seeded %v, scope source %q, reason %q, err %v", pf.Seeded, pf.ScopeSource, pf.SeedReason, perr)
	}
	if len(pf.Profile.Scope.Include) == 0 || pf.Profile.Scope.Include[0].Glob != "src/**/*.cc" {
		t.Fatalf("scope = %+v", pf.Profile.Scope)
	}
	if hasLimitation(res.QualityWarnings, "layer scope") {
		t.Fatalf("the sources are in scope: %v", res.QualityWarnings)
	}
}
