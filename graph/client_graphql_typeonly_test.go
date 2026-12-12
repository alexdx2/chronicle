package graph

import (
	"sort"
	"strings"
	"testing"
)

// Which names an import binds as values is read from the tokens of the statement: whitespace of any kind and
// comments between `type` and the name do not make a type import a value.
func TestImportedNames_TypeOnlyFromTokens(t *testing.T) {
	cases := []struct {
		name, src, want string
	}{
		{"tab", "import { type\tX, Y } from './x';\n", "Y"},
		{"newline", "import {\n  type\n  X,\n  Y,\n} from './x';\n", "Y"},
		{"comment", "import { type /* only a type */ X, Y } from './x';\n", "Y"},
		{"line comment", "import {\n  type // x\n  X,\n  Y } from './x';\n", "Y"},
		{"alias", "import { type X as Z, Y as W } from './x';\n", "W"},
		{"type as alias of value type", "import { type as T } from './x';\n", "T"},
		{"import type tab", "import type\t{ X } from './x';\nimport { Y } from './y';\n", "Y"},
		{"import type comment", "import /* c */ type X from './x';\nimport { Y } from './y';\n", "Y"},
		{"default and braces", "import D, { type X, Y } from './x';\n", "D,Y"},
		{"plain", "import { A, B as C } from './x';\n", "A,C"},
	}
	for _, c := range cases {
		writeTree(t, map[string]string{"src/a.ts": c.src})
		g, _ := newTwinGraph(t)
		var got []string
		for n := range importedNames(g.codeFile("src/a.ts")) {
			got = append(got, n)
		}
		sort.Strings(got)
		if strings.Join(got, ",") != c.want {
			t.Errorf("%s: names = %v, want %s", c.name, got, c.want)
		}
	}
}
