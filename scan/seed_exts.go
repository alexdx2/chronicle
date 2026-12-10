package scan

import (
	"bytes"
	"io"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// sniffBytes is how much of a file is looked at to tell text from binary: the same window admit.go and the fallback
// syntax use.
const sniffBytes = 8192

// looksLikeTextBytes is the NUL test of the engine: no zero byte in the first sniffBytes bytes.
func looksLikeTextBytes(raw []byte) bool {
	return bytes.IndexByte(raw[:min(len(raw), sniffBytes)], 0) < 0
}

// sniffFile returns the first sniffBytes bytes of a regular file, nil when it cannot be read.
func sniffFile(p string) []byte {
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, sniffBytes))
	return b
}

// chronicleStateDir is the directory Chronicle keeps its own state in (see BootstrapManifest).
const chronicleStateDir = ".depbot"

// seedExtRe is an extension that can stand in a scope glob (see validGlob): letters, digits, "_" and "-".
var seedExtRe = regexp.MustCompile(`^\.[a-z0-9_-]+$`)

// readSourceExts names the extensions, beyond the lexicon's seed_source_exts, whose files the engine reads as source
// (lexicon SourceExtFile): an extension a syntax family lists, or one the fallback syntax reads (spec W12 B2). An
// extension earns a glob when the repository tracks at least one file of it that is text, lies in no skipped
// directory and is not under bootstrapExclude. No language is named: an extension nobody has heard of qualifies the
// same way, and one of data or documents never does. A file with no extension stays with admitByContent.
// The result is sorted.
func readSourceExts(lx *lexicon.Lexicon, files []string, sniff func(string) []byte) []string {
	listed := map[string]bool{}
	for _, e := range bootstrapSourceExts {
		listed[e] = true
	}
	earned := map[string]bool{}
	sorted := append([]string(nil), files...)
	sort.Strings(sorted)
	for _, f := range sorted {
		base := path.Base(f)
		// a dot file (".gitignore") has a name, not an extension
		if strings.LastIndexByte(base, '.') <= 0 {
			continue
		}
		ext := strings.ToLower(path.Ext(base))
		if listed[ext] || earned[ext] || !seedExtRe.MatchString(ext) {
			continue
		}
		// Chronicle's own state directory holds its database, journal and snapshot, never the repository's source
		if strings.HasPrefix(f, chronicleStateDir+"/") || !lx.SourceExtFile(f) || lx.InSkippedDir(f) || matchesAny(f, bootstrapExclude) {
			continue
		}
		raw := sniff(f)
		if len(raw) == 0 || !looksLikeTextBytes(raw) {
			continue
		}
		earned[ext] = true
	}
	out := make([]string, 0, len(earned))
	for e := range earned {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}
