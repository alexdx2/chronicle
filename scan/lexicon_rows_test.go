package scan

import (
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/alexdx2/chronicle-core/scan/builtin"
)

// countEntries counts the scalar entries under a node: the number of words and rows a section holds.
func countEntries(n *yaml.Node) int {
	switch n.Kind {
	case yaml.ScalarNode:
		return 1
	case yaml.MappingNode:
		c := 0
		for i := 1; i < len(n.Content); i += 2 {
			c += countEntries(n.Content[i])
		}
		return c
	}
	c := 0
	for _, x := range n.Content {
		c += countEntries(x)
	}
	return c
}

// The size of the vocabulary the route and call passes read (spec W8 F5): logged so each step reports it.
// At c21777c: routes 474 entries, calls 286.
func TestLexiconRowsAreCounted(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal(builtin.LexiconYAML, &doc); err != nil {
		t.Fatal(err)
	}
	root := doc.Content[0]
	counts := map[string]int{}
	for i := 0; i+1 < len(root.Content); i += 2 {
		counts[root.Content[i].Value] = countEntries(root.Content[i+1])
	}
	t.Logf("lexicon entries: routes %d, calls %d, concepts %d", counts["routes"], counts["calls"], counts["concepts"])
	if counts["routes"] == 0 || counts["calls"] == 0 {
		t.Fatal("a section is missing")
	}
}
