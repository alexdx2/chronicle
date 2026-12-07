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
