package llm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// scripted answers each request from a function and counts the calls.
type scripted struct {
	calls  atomic.Int32
	window int
	fn     func(Request) (Response, error)
}

func (s *scripted) Name() string       { return "scripted" }
func (s *scripted) Model() string      { return "m-1" }
func (s *scripted) ContextWindow() int { return s.window }
func (s *scripted) Complete(_ context.Context, r Request) (Response, error) {
	s.calls.Add(1)
	return s.fn(r)
}

func TestRecordReplay_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	inner := &scripted{window: 5000, fn: func(r Request) (Response, error) {
		u := r.User
		switch {
		case strings.Contains(u, "File: big.ts") && strings.Contains(u, "(part 2 of 2 of a long file"):
			return Response{Text: `[{"kind":"p2"}]`, Usage: Usage{InputTokens: 7, OutputTokens: 3}}, nil
		case strings.Contains(u, "File: big.ts") && strings.Contains(u, "(part 1 of 2 of a long file"):
			return Response{Text: `[{"kind":"p1"}]`}, nil
		case strings.Contains(u, "File: cut.ts"):
			return Response{}, ErrTruncated
		case strings.Contains(u, "File: boom.ts"):
			return Response{}, errors.New("provider 500")
		case strings.HasPrefix(u, "Review: abc"):
			return Response{Text: "narration"}, nil
		case strings.HasPrefix(u, "Profile"):
			return Response{Text: `{"profile":1}`}, nil
		}
		return Response{Text: `[{"kind":"` + strings.SplitN(u, "\n", 2)[0] + `"}]`, Usage: Usage{InputTokens: 11, OutputTokens: 5}, Model: "m-1"}, nil
	}}
	rec, err := NewRecorder(dir, inner)
	if err != nil {
		t.Fatal(err)
	}
	reqs := []Request{
		{System: "S", User: "File: a/b.ts\n\nbody"},
		{System: "S", User: "File: a/b.ts\n\nbody\n\nYour previous answer was not the required JSON object (x)."}, // a retry: another prompt, same file
		{System: "S", User: "File: big.ts\n(part 1 of 2 of a long file: extract only what appears in this part)\nx"},
		{System: "S", User: "File: big.ts\n(file header, for context only)\nh\n(part 2 of 2 of a long file: extract only what appears in this part)\ny"},
		{System: "S", User: "File: cut.ts\nz"},
		{System: "S", User: "File: boom.ts\nz"},
		{System: "S", User: "Review: abc\nz", Text: true},
		{System: "P", User: "Profile of the repository"},
	}
	want := make([]Response, len(reqs))
	wantErr := make([]error, len(reqs))
	for i, r := range reqs {
		want[i], wantErr[i] = rec.Complete(context.Background(), r)
	}
	if rec.Name() != "scripted" || rec.Model() != "m-1" {
		t.Fatalf("recorder identity: %s %s", rec.Name(), rec.Model())
	}
	if _, err := os.Stat(filepath.Join(dir, "a__b.ts.json")); err != nil {
		t.Fatalf("per-file fixture missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "big.ts__part2.json")); err != nil {
		t.Fatalf("part fixture missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Review__abc.json")); err != nil {
		t.Fatalf("review fixture missing: %v", err)
	}

	// replay through the spec, with a backend that must never be reached
	b, err := Open("fake:"+dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.Model() != "m-1" {
		t.Fatalf("replay model = %q", b.Model())
	}
	if wb, ok := b.(WindowedBackend); !ok || wb.ContextWindow() != 5000 {
		t.Fatalf("replay window not restored")
	}
	for i, r := range reqs {
		got, gerr := b.Complete(context.Background(), r)
		if (gerr == nil) != (wantErr[i] == nil) {
			t.Fatalf("req %d: error %v, recorded %v", i, gerr, wantErr[i])
		}
		if gerr != nil {
			if errors.Is(wantErr[i], ErrTruncated) != errors.Is(gerr, ErrTruncated) {
				t.Fatalf("req %d: truncation lost: %v", i, gerr)
			}
			continue
		}
		if got.Text != want[i].Text || got.Usage != want[i].Usage {
			t.Fatalf("req %d: replay %+v, recorded %+v", i, got, want[i])
		}
	}
	// a prompt that changed since the recording falls back to the per-file answer
	got, err := b.Complete(context.Background(), Request{System: "S2", User: "File: big.ts\n(part 2 of 3 of a long file: extract only what appears in this part)\nq"})
	if err != nil || got.Text != `[{"kind":"p2"}]` {
		t.Fatalf("fallback by part: %q %v", got.Text, err)
	}
	got, err = b.Complete(context.Background(), Request{System: "S2", User: "File: a/b.ts\n\nchanged"})
	if err != nil || !strings.Contains(got.Text, "File: a/b.ts") {
		t.Fatalf("fallback by file: %q %v", got.Text, err)
	}
	if _, err := b.Complete(context.Background(), Request{System: "S2", User: "File: never.ts\nq"}); err == nil {
		t.Fatal("an unrecorded file must have no answer")
	}
}

func TestOpen_Record(t *testing.T) {
	dir := t.TempDir()
	noEnv := func(string) string { return "" }
	if _, err := Open("record:"+dir+":openrouter:x/y", noEnv); !errors.Is(err, ErrNoKey) {
		t.Fatalf("inner spec error not passed on: %v", err)
	}
	for _, spec := range []string{"record:" + dir, "record::fake:" + dir, "record:" + dir + ":record:" + dir + ":fake:" + dir, "record:" + dir + ":nope"} {
		if _, err := Open(spec, noEnv); !errors.Is(err, ErrBadSpec) {
			t.Fatalf("%q: %v", spec, err)
		}
	}
	fixtures := t.TempDir()
	if err := os.WriteFile(filepath.Join(fixtures, "x.go.json"), []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := Open("record:"+dir+":fake:"+fixtures, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := b.Complete(context.Background(), Request{User: "File: x.go\n"}); err != nil || r.Text != "[]" {
		t.Fatalf("%v %v", r, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "x.go.json")); err != nil {
		t.Fatal(err)
	}
}

func recordTwo(t *testing.T, system string) string {
	t.Helper()
	dir := t.TempDir()
	inner := &scripted{fn: func(r Request) (Response, error) { return Response{Text: `[]`}, nil }}
	rec, err := NewRecorder(dir, inner)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"a.ts", "b.ts"} {
		if _, err := rec.Complete(context.Background(), Request{System: system, User: "File: " + f + "\n\nbody"}); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func replayAll(t *testing.T, dir, system string) Backend {
	t.Helper()
	b := NewFake(dir)
	for _, f := range []string{"a.ts", "b.ts"} {
		if _, err := b.Complete(context.Background(), Request{System: system, User: "File: " + f + "\n\nbody"}); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

func TestReplayGuard_SamePromptHasNoMisses(t *testing.T) {
	dir := recordTwo(t, "SYS")
	st, ok := ReplayStatsOf(replayAll(t, dir, "SYS"))
	if !ok || st.HashMisses != 0 || st.PromptSHAMismatch != "" || st.Limitation() != "" {
		t.Fatalf("stats = %+v ok=%v", st, ok)
	}
	b, err := os.ReadFile(filepath.Join(dir, "_meta.json"))
	if err != nil || !strings.Contains(string(b), `"prompt_sha":"`+PromptSHA()+`"`) {
		t.Fatalf("_meta.json lacks the prompt sha: %s (%v)", b, err)
	}
}

func TestReplayGuard_ChangedPromptCountsMissesAndMismatch(t *testing.T) {
	dir := recordTwo(t, "SYS")
	st, ok := ReplayStatsOf(replayAll(t, dir, "SYS CHANGED"))
	if !ok || st.HashMisses != 2 {
		t.Fatalf("changed system prompt: stats = %+v ok=%v, want 2 misses", st, ok)
	}
	// the recorded schema hash differs from this binary's
	meta := filepath.Join(dir, "_meta.json")
	if err := os.WriteFile(meta, []byte(`{"name":"scripted","model":"m-1","prompt_sha":"0123456789abcdef0123456789abcdef"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	st, _ = ReplayStatsOf(replayAll(t, dir, "SYS"))
	if !strings.Contains(st.PromptSHAMismatch, "recorded 0123456789ab") || !strings.Contains(st.Limitation(), "prompt_sha mismatch") {
		t.Fatalf("stats = %+v", st)
	}
	if st.HashMisses != 0 {
		t.Fatalf("hash misses = %d, want 0", st.HashMisses)
	}
}

func TestReplayGuard_AbsentForOtherBackends(t *testing.T) {
	if _, ok := ReplayStatsOf(&scripted{}); ok {
		t.Error("a live backend reports replay stats")
	}
	hand := t.TempDir()
	if err := os.WriteFile(filepath.Join(hand, "default.json"), []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	b := NewFake(hand)
	_, _ = b.Complete(context.Background(), Request{System: "S", User: "File: x.ts\n"})
	if _, ok := ReplayStatsOf(b); ok {
		t.Error("hand-made fixtures report replay stats")
	}
}

// A keyless request (the profile request) whose prompt changed gets the recording's keyless answers in the order
// they were recorded, each counted as a miss; an answer replayed by its hash moves that order on.
func TestReplay_ChangedKeylessPromptGetsTheKeylessAnswersInOrder(t *testing.T) {
	record := func(users ...string) string {
		dir := t.TempDir()
		inner := &scripted{fn: func(r Request) (Response, error) {
			if strings.Contains(r.User, "cut") {
				return Response{}, ErrTruncated
			}
			return Response{Text: `{"answer":"` + strings.ReplaceAll(r.User, "\n", " / ") + `"}`}, nil
		}}
		rec, err := NewRecorder(dir, inner)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range users {
			_, _ = rec.Complete(context.Background(), Request{System: "P", User: u})
		}
		return dir
	}
	ask := func(b Backend, user string) (string, error) {
		resp, err := b.Complete(context.Background(), Request{System: "P", User: user})
		return resp.Text, err
	}

	one := NewFake(record("## Inventory\nseed: a", "File: x.ts\nbody"))
	if got, err := ask(one, "## Inventory\nseed: a b"); err != nil || got != `{"answer":"## Inventory / seed: a"}` {
		t.Fatalf("changed keyless prompt: got %q, %v; want the recorded keyless answer", got, err)
	}
	if st, ok := ReplayStatsOf(one); !ok || st.HashMisses != 1 {
		t.Fatalf("misses = %+v, want 1", st)
	}

	cut := NewFake(record("## Inventory\ncut"))
	if _, err := ask(cut, "## Inventory\ncut, asked again"); !errors.Is(err, ErrTruncated) {
		t.Fatalf("a truncated keyless answer must replay as truncated, got %v", err)
	}

	// two recorded answers (a rejected one, then the answer to the question asked again): two changed prompts get
	// them in that order, a third gets the last again
	two := NewFake(record("## Inventory\nfirst", "## Inventory\nfirst\nrejected, second"))
	for i, want := range []string{`{"answer":"## Inventory / first"}`, `{"answer":"## Inventory / first / rejected, second"}`, `{"answer":"## Inventory / first / rejected, second"}`} {
		if got, err := ask(two, "## Inventory\nchanged "+string(rune('a'+i))); err != nil || got != want {
			t.Fatalf("changed prompt %d: got %q, %v; want %q", i+1, got, err, want)
		}
	}

	// the first answer replayed by its hash: the changed prompt after it gets the second
	mixed := NewFake(record("## Inventory\nfirst", "## Inventory\nfirst\nrejected, second"))
	if got, err := ask(mixed, "## Inventory\nfirst"); err != nil || got != `{"answer":"## Inventory / first"}` {
		t.Fatalf("by hash: got %q, %v", got, err)
	}
	if got, err := ask(mixed, "## Inventory\nfirst\nrejected for another reason"); err != nil || got != `{"answer":"## Inventory / first / rejected, second"}` {
		t.Fatalf("after a hash hit the changed prompt must get the next answer, got %q, %v", got, err)
	}

	hand := t.TempDir() // a hand-made fixture directory has no by-hash: nothing to fall back to
	if _, err := NewFake(hand).Complete(context.Background(), Request{User: "## Inventory"}); err == nil {
		t.Fatal("a hand-made directory has no keyless answer")
	}
}
