package scan

import (
	"os"
	"path/filepath"
	"sort"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/graph/prompts"
	"github.com/alexdx2/chronicle-core/headless"
)

// LayerNames are the extraction layers in the order a build runs them (the
// stage names are "extract:" + name).
var LayerNames = [...]string{"contracts", "structure", "integrations", "tests"}

// LayerName is the extraction layer a repository path belongs to.
func LayerName(path string) string {
	i := graph.LayerOf(path) - 1
	if i < 0 || i >= len(LayerNames) {
		i = 1 // structure: what is not recognised as anything else
	}
	return LayerNames[i]
}

// layerCounts counts files per extraction layer.
func layerCounts(files []string) map[string]int {
	if len(files) == 0 {
		return nil
	}
	out := map[string]int{}
	for _, f := range files {
		out[LayerName(f)]++
	}
	return out
}

// FactGroup is the group a model fact kind belongs to when the progress of a
// build counts what was found: endpoints, models, services (a declared or
// provided service), calls and topics. Kinds that are none of these (imports,
// injections, field usage, dependencies) are not counted.
func FactGroup(kind string) string {
	switch kind {
	case "endpoint":
		return "endpoints"
	case "model", "enum":
		return "models"
	case "declares_service", "provides":
		return "services"
	case "http_call", "calls_endpoint", "calls_service":
		return "calls"
	case "produces", "consumes":
		return "topics"
	}
	return ""
}

// FactGroups folds counts by fact kind into counts by FactGroup.
func FactGroups(kinds map[string]int) map[string]int {
	out := map[string]int{}
	for k, n := range kinds {
		if g := FactGroup(k); g != "" && n > 0 {
			out[g] += n
		}
	}
	return out
}

// PackFileCount says how many in-scope files an instruction pack applies to.
type PackFileCount struct {
	ID    string `json:"id"`
	Files int    `json:"files"`
}

// maxPackCountFileBytes is the largest file read to decide which packs apply
// (the extraction sends no larger file to the model either).
const maxPackCountFileBytes = 262144

// CountPackFiles counts, over files (repository-relative, read under root), the
// files each pack of the catalog applies to (the packs the prompt of that file
// carries, tech being the pack ids of the build) and the files that get no pack
// and so only the core guide. A file that cannot be read counts toward neither.
func CountPackFiles(root string, files []string, cat *prompts.Catalog, tech []string) ([]PackFileCount, int) {
	guide := headless.NewGuide(cat, tech)
	per := map[string]int{}
	core := 0
	for _, f := range files {
		content, ok := readBounded(filepath.Join(root, filepath.FromSlash(f)))
		if !ok {
			continue
		}
		_, refs := guide.ForContent(f, content)
		if len(refs) == 0 {
			core++
			continue
		}
		for _, r := range refs {
			per[r.ID]++
		}
	}
	out := make([]PackFileCount, 0, len(per))
	for id, n := range per {
		out = append(out, PackFileCount{ID: id, Files: n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, core
}

func readBounded(path string) ([]byte, bool) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxPackCountFileBytes {
		return nil, false
	}
	b, err := os.ReadFile(path)
	return b, err == nil
}
