package lexis

import (
	"fmt"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// The braces of an object type written as a return type are no function body.
func TestScopes_ObjectReturnTypes(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"function", "function d(a: string): { url: string } | null {\n  return a\n}\n", "d(a) 1-3"},
		{"promise of an object", "async function d(a: string): Promise<{ url: string; type: string }> {\n  return a\n}\n", "d(a) 1-3"},
		{"method", "class A {\n  load(a: string): { type: string } {\n    return a\n  }\n}\n", "load(a) 2-4"},
		{"nested type arguments", "class A {\n  load(a: string): Promise<Array<{ url: string }>> {\n    return a\n  }\n}\n", "load(a) 2-4"},
		{"arrow with a type", "const f = (a: string): Promise<void> => {\n  return a\n}\n", "(a) 1-3"},
		{"arrow with a named type", "const f = (a: string): Row => {\n  return a\n}\n", "(a) 1-3"},
		{"arrow with an object type", "const f = async (a: string): Promise<{ url: string }[]> => {\n  return a\n}\n", "(a) 1-3"},
		{"type predicate", "function isRow(x: unknown): x is Row {\n  return true\n}\n", "isRow(x) 1-3"},
		{"a method of an object type", "function d(a: string): { get(id: string): { url: string } } {\n  return a\n}\n", "d(a) 1-3"},
		{"a ternary is no return type", "function d(a) {\n  const x = a ? (a) : { url: 1 }\n  if (x) {\n  }\n}\n", "d(a) 1-5"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := Scan("src/a.ts", []byte(c.src), lexicon.Default())
			var got []string
			for _, s := range f.Scopes {
				if s.Kind == ScopeFunc {
					got = append(got, fmt.Sprintf("%s(%s) %d-%d", s.Name, strings.Join(s.Params, ","), s.Line, s.EndLine))
				}
			}
			if strings.Join(got, "; ") != c.want {
				t.Errorf("functions %q, want %q", strings.Join(got, "; "), c.want)
			}
		})
	}
}
