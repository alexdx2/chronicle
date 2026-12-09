package lexis

import "testing"

// A member defined outside its type (`Result Type::name(..) const {`) is a function scope named name; a call written
// with the same signs in a condition or an assignment is no definition.
func TestQualifiedDefinitionIsAFunctionScope(t *testing.T) {
	src := "std::string Zeb::label(int n) const {\n  return base;\n}\n\nvoid run() {\n  if (Zeb::check(x)) {\n    go();\n  }\n  auto v = Zeb::make(y) {\n  }\n}\n"
	f := Scan("a.cc", []byte(src), nil)
	if f == nil || !f.Known() {
		t.Fatal("not read")
	}
	var funcs []string
	for _, s := range f.Scopes {
		if s.Kind == ScopeFunc {
			funcs = append(funcs, s.Name)
		}
	}
	want := map[string]bool{"label": true, "run": true}
	if len(funcs) != len(want) {
		t.Fatalf("function scopes %v, want label and run only", funcs)
	}
	for _, n := range funcs {
		if !want[n] {
			t.Errorf("unexpected function scope %q in %v", n, funcs)
		}
	}
}
