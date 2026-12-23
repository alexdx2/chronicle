package lexis

import "testing"

// `object`, `record` and `module` declare types in some languages and are
// ordinary type names or parameter names in others: a function that takes or
// returns one is still a function.
func TestScopes_TypeWordInASignatureIsNoDeclaration(t *testing.T) {
	for path, src := range map[string]string{
		"a.ts": "export async function send(to: Partner, body: object): Promise<unknown> {\n  return go(to)\n}\n",
		"b.ts": "export function send(to: Partner): object {\n  return go(to)\n}\n",
		"c.ts": "export async function send(to: Partner): Promise<object> {\n  return go(to)\n}\n",
		"d.go": "package a\n\nfunc send(module string, record *R) error {\n\treturn nil\n}\n",
		"e.cs": "class A {\n  public Task send(object body) {\n    return go(body);\n  }\n}\n",
	} {
		f := Scan(path, []byte(src), nil)
		hit := false
		for _, s := range f.Scopes {
			hit = hit || s.Kind == ScopeFunc && s.Name == "send" && len(s.Params) > 0
		}
		if !hit {
			t.Errorf("%s: no function send with parameters: %+v", path, f.Scopes)
		}
	}
	for path, src := range map[string]string{
		"a.kt":    "object Clock : Source() {\n  fun now() = 1\n}\n",
		"b.kt":    "class Clock(val base: Any) : Source(base) {\n  fun now() = 1\n}\n",
		"c.scala": "case class Clock(base: String) {\n  def now = 1\n}\n",
	} {
		f := Scan(path, []byte(src), nil)
		hit := false
		for _, s := range f.Scopes {
			hit = hit || s.Kind == ScopeType && s.Name == "Clock"
		}
		if !hit {
			t.Errorf("%s: type Clock is lost: %+v", path, f.Scopes)
		}
	}
}
