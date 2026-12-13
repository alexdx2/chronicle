package headless

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Every file asked for has a line in the report. An answer that reached the outbox from elsewhere
// (a run of another database at the same revision number) satisfies a file's obligation before a
// wave of this run claims it: the file was not read by this run, and the report says so instead of
// leaving it out.
func TestRun_ReportsAFileNoWaveRead(t *testing.T) {
	e := newRunEnv(t)
	var files []string
	for i := 0; i < 45; i++ {
		p := fmt.Sprintf("src/f%02d.ts", i)
		write(t, e.root, p, fmt.Sprintf("export const f%02d = 1\n", i))
		files = append(files, p)
	}
	commitAll(t, e.root, "files")
	e.newHead(t)
	last := files[len(files)-1]
	in := e.input(&answerBackend{answers: map[string]string{}}, files...)
	var once sync.Once
	in.OnFileDone = func(path, status string) {
		once.Do(func() {
			outs, _ := filepath.Glob(filepath.Join(e.root, ".depbot", "scan-outbox", "*", strings.ReplaceAll(path, "/", "__")+".json"))
			if len(outs) != 1 {
				t.Errorf("artifact of %s: %v", path, outs)
				return
			}
			data, err := os.ReadFile(outs[0])
			if err != nil {
				t.Error(err)
				return
			}
			foreign := strings.ReplaceAll(string(data), path, last)
			if err := os.WriteFile(filepath.Join(filepath.Dir(outs[0]), strings.ReplaceAll(last, "/", "__")+".json"), []byte(foreign), 0o644); err != nil {
				t.Error(err)
			}
		})
	}
	res, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	var got *FileUsage
	for i := range res.Files {
		if res.Files[i].Path == last {
			got = &res.Files[i]
		}
	}
	if got == nil {
		t.Fatalf("%s is missing from the report (%d files reported, %d asked)", last, len(res.Files), len(files))
	}
	if got.Status != "skipped" || !strings.Contains(got.Error, "not read by this run") {
		t.Errorf("%s: status %q error %q, want skipped and not read by this run", last, got.Status, got.Error)
	}
	if len(res.Files) != len(files) {
		t.Errorf("%d files reported, want %d", len(res.Files), len(files))
	}
}
