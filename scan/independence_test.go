package scan

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const truthPrefix = "github.com/alexdx2/chronicle-core/truth"

// scan/ and graph/ are what the oracle (truth/) measures: they must not call
// into it, or a bug in the scan would be shared with its yardstick. The only
// imports of truth/ left in scan/ are named here, each with its reason:
//   - truth/scancfg: the scan-config engine and file format (data driven rules),
//     the pipeline's own input, not the oracle's output.
//   - scancfg_tool.go: the authoring tool (dry run, explain) compares a candidate
//     scan.yaml with the reference; the oracle is its subject.
var allowedTruthImports = map[string]map[string]bool{
	"scancfg.go":        {truthPrefix + "/scancfg": true},
	"scancfg_author.go": {truthPrefix + "/scancfg": true},
	"config.go":         {truthPrefix + "/scancfg": true},
	"scancfg_tool.go":   {truthPrefix + "/scancfg": true, truthPrefix: true, truthPrefix + "/extract": true},
}

func TestScanAndGraphDoNotImportTheOracle(t *testing.T) {
	for _, root := range []string{".", "../graph"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || (root == "." && p != "." && d.Name() == "builtin") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			src, rerr := os.ReadFile(p)
			if rerr != nil {
				return rerr
			}
			f, perr := parser.ParseFile(token.NewFileSet(), p, src, parser.ImportsOnly)
			if perr != nil {
				return perr
			}
			for _, im := range f.Imports {
				path := strings.Trim(im.Path.Value, `"`)
				if path != truthPrefix && !strings.HasPrefix(path, truthPrefix+"/") {
					continue
				}
				if root == "." && filepath.Dir(p) == "." && allowedTruthImports[filepath.Base(p)][path] {
					continue
				}
				t.Errorf("%s imports %s: scan/ and graph/ must not depend on the oracle", p, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
