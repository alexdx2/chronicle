package scan

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// pinnedReader reads files of one commit. The commit's tree is listed once (`git ls-tree -r -z -l`), which
// says which paths exist and what their blob ids are; each file that is actually read is one short-lived
// `git cat-file blob <oid>`. Presence is never taken from parsing git's answer, and no process outlives a
// read. A file read without an error is never nil (an empty file is empty, not unreadable).
type pinnedReader struct {
	gitDir, rev string
	tree        func() (map[string]treeEntry, error)
}

func newPinnedReader(gitDir, rev string) *pinnedReader {
	return &pinnedReader{gitDir: gitDir, rev: rev, tree: sync.OnceValues(func() (map[string]treeEntry, error) { return treeAtCommit(gitDir, rev) })}
}

func (r *pinnedReader) Read(rel string) ([]byte, error) {
	tree, err := r.tree()
	if err != nil {
		return nil, err
	}
	ent, ok := tree[rel]
	if !ok {
		return nil, fmt.Errorf("git show %s:%s: not in the commit", r.rev, rel)
	}
	args := []string{"cat-file", "blob", ent.blob}
	if r.gitDir != "" {
		args = append([]string{"-C", r.gitDir}, args...)
	}
	cmd := exec.Command("git", args...)
	cmd.Env = cleanGitEnv(os.Environ())
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git cat-file %s:%s: %w", r.rev, rel, err)
	}
	if b == nil {
		b = []byte{}
	}
	return b, nil
}

// Close is kept for the callers' defer; nothing is held open.
func (r *pinnedReader) Close() {}

// cleanGitEnv drops the tracing switches: a trace written to stdout would be taken for file content.
func cleanGitEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_TRACE") {
			continue
		}
		out = append(out, kv)
	}
	return out
}
