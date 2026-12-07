// Package srccomment says which bytes of a source file are inside a comment.
// It is a thin wrapper over internal/lexis, the one lexical layer: Mask and
// Strip keep their API for the callers that only need comment awareness.
package srccomment

import (
	"path/filepath"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// knownExt are the file types whose comment syntax callers rely on being
// masked. Other types (json, xml, toml, sql ...) report ok=false and nothing is
// masked, as before; lexis itself knows more families.
var knownExt = map[string]bool{
	".ts": true, ".tsx": true, ".mts": true, ".cts": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true,
	".cs": true, ".java": true, ".kt": true, ".kts": true, ".go": true, ".rs": true, ".swift": true, ".c": true,
	".h": true, ".cc": true, ".cpp": true, ".hpp": true, ".scala": true, ".dart": true, ".proto": true,
	".groovy": true, ".php": true, ".py": true, ".rb": true, ".sh": true, ".bash": true, ".zsh": true,
	".yaml": true, ".yml": true,
}

// Mask returns, per byte of content, whether it lies inside a comment. ok is
// false for a file type whose comment syntax is not known (nothing is masked).
func Mask(path string, content []byte) (mask []bool, ok bool) {
	if !knownExt[strings.ToLower(filepath.Ext(path))] {
		return nil, false
	}
	f := lexis.ScanLex(path, content, nil)
	if !f.Known() {
		return nil, false
	}
	return f.Mask, true
}

// Strip returns content with every comment byte replaced by a space (newlines
// kept), so a regexp over the result sees live code only.
func Strip(path string, content []byte) []byte {
	mask, ok := Mask(path, content)
	if !ok {
		return content
	}
	out := make([]byte, len(content))
	for i, c := range content {
		if mask[i] && c != '\n' {
			out[i] = ' '
		} else {
			out[i] = c
		}
	}
	return out
}
