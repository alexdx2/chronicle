package scan

import (
	"bufio"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/alexdx2/chronicle-core/gitdiff"
)

// pinnedReader reads files of one commit through a single `git cat-file --batch` process, started on the
// first read: a sweep that names thousands of files would otherwise start a git process for each. A file
// read without an error is never nil (an empty file is empty, not unreadable). Anything the batch cannot
// answer (a path with a line break, a process that failed) is read the one-shot way.
type pinnedReader struct {
	gitDir, rev string

	mu     sync.Mutex
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	failed bool
}

func newPinnedReader(gitDir, rev string) *pinnedReader {
	return &pinnedReader{gitDir: gitDir, rev: rev}
}

func (r *pinnedReader) Read(rel string) ([]byte, error) {
	b, err, ok := r.batch(rel)
	if !ok {
		b, err = gitdiff.Show(r.gitDir, r.rev, rel)
	}
	if err == nil && b == nil {
		b = []byte{}
	}
	return b, err
}

// batch answers ok=false when the batch process cannot be used for this read.
func (r *pinnedReader) batch(rel string) (data []byte, err error, ok bool) {
	if strings.ContainsAny(rel, "\n\x00") {
		return nil, nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed {
		return nil, nil, false
	}
	if r.cmd == nil {
		args := []string{"cat-file", "--batch"}
		if r.gitDir != "" {
			args = append([]string{"-C", r.gitDir}, args...)
		}
		cmd := exec.Command("git", args...)
		in, ierr := cmd.StdinPipe()
		out, oerr := cmd.StdoutPipe()
		if ierr != nil || oerr != nil || cmd.Start() != nil {
			r.failed = true
			return nil, nil, false
		}
		r.cmd, r.in, r.out = cmd, in, bufio.NewReaderSize(out, 1<<20)
	}
	if _, werr := io.WriteString(r.in, r.rev+":"+rel+"\n"); werr != nil {
		r.fail()
		return nil, nil, false
	}
	header, herr := r.out.ReadString('\n')
	if herr != nil {
		r.fail()
		return nil, nil, false
	}
	fields := strings.Fields(header)
	if len(fields) == 2 && fields[1] == "missing" {
		return nil, fmt.Errorf("git show %s:%s: not in the commit", r.rev, rel), true
	}
	if len(fields) != 3 {
		r.fail()
		return nil, nil, false
	}
	size, serr := strconv.Atoi(fields[2])
	if serr != nil {
		r.fail()
		return nil, nil, false
	}
	buf := make([]byte, size+1) // the content and the line break git adds after it
	if _, rerr := io.ReadFull(r.out, buf); rerr != nil {
		r.fail()
		return nil, nil, false
	}
	if fields[1] != "blob" {
		return nil, fmt.Errorf("git show %s:%s: not a file (%s)", r.rev, rel, fields[1]), true
	}
	return buf[:size], nil, true
}

// fail abandons the batch process: what is left to read goes the one-shot way.
func (r *pinnedReader) fail() {
	r.failed = true
	r.closeLocked()
}

func (r *pinnedReader) closeLocked() {
	if r.cmd == nil {
		return
	}
	_ = r.in.Close()
	_ = r.cmd.Wait()
	r.cmd = nil
}

// Close ends the batch process.
func (r *pinnedReader) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeLocked()
}
