package lexis

import (
	"reflect"
	"strings"
	"testing"
)

func callNamed(t *testing.T, f *File, name string) (int, Call) {
	t.Helper()
	for i, c := range f.Calls {
		if c.Name() == name && !c.Decl {
			return i, c
		}
	}
	t.Fatalf("%s: no call %q in %v", f.Path, name, func() []string {
		var o []string
		for _, c := range f.Calls {
			o = append(o, c.Name())
		}
		return o
	}())
	return -1, Call{}
}

// TestChainLinks: a chained call knows the call it hangs on.
func TestChainLinks(t *testing.T) {
	for _, c := range []struct{ path, src string }{
		{"a.ts", `const a = hd("/x").mid(h).tail(g);`},
		{"a.go", "x := hd(\"/x\").mid(h).tail(g)\n"},
		{"a.rs", "let a = hd(\"/x\").mid(h).tail(g);\n"},
		{"a.php", "<?php\n$a = hd('/x')->mid($h)->tail($g);\n"},
		{"a.kt", "val a = hd(\"/x\").mid(h).tail(g)\n"},
		{"a.py", "a = hd('/x').mid(h).tail(g)\n"},
		{"a.rb", "a = hd('/x').mid(h).tail(g)\n"},
		{"a.java", "var a = hd(\"/x\").mid(h).tail(g);\n"},
	} {
		f := scan(c.path, c.src)
		hi, h := callNamed(t, f, "hd")
		mi, m := callNamed(t, f, "mid")
		_, ta := callNamed(t, f, "tail")
		if h.Recv != -1 || m.Recv != hi || f.Calls[ta.Recv].Name() != "mid" || ta.Recv != mi {
			t.Errorf("%s: recv hd=%d mid=%d tail=%d (hd=%d mid=%d)", c.path, h.Recv, m.Recv, ta.Recv, hi, mi)
		}
	}
}

// TestTrailingBlocks: a trailing block or `do` block is the scope of the call.
func TestTrailingBlocks(t *testing.T) {
	for _, c := range []struct {
		path, src, call string
		params          []string
	}{
		{"a.kt", "fun m() {\n  lane(\"/v1\") { g ->\n    post(\"/a\", h)\n  }\n}\n", "lane", []string{"g"}},
		{"a.kt", "fun m() {\n  lane { post(\"/a\", h) }\n}\n", "lane", nil},
		{"a.rb", "lane '/v1' do |g|\n  post '/a'\nend\n", "lane", []string{"g"}},
		{"a.rb", "lane('/v1') do\n  post '/a'\nend\n", "lane", nil},
	} {
		f := scan(c.path, c.src)
		_, cl := callNamed(t, f, c.call)
		if cl.Block <= 0 || cl.Block >= len(f.Scopes) {
			t.Errorf("%s: %s block = %d", c.path, c.call, cl.Block)
			continue
		}
		if got := f.Scopes[cl.Block].Params; !reflect.DeepEqual(got, c.params) {
			t.Errorf("%s: block params %v, want %v", c.path, got, c.params)
		}
	}
	f := scan("a.ts", "foo(x);\nbar(y)\n")
	if _, c := callNamed(t, f, "foo"); c.Block != -1 {
		t.Errorf("block of a plain call = %d", c.Block)
	}
}

// TestLambdaArgs: a function literal argument says its parameters and where its body is.
func TestLambdaArgs(t *testing.T) {
	for _, c := range []struct {
		path, src string
		params    []string
		scope     bool
	}{
		{"a.ts", "bay('/v1', (g) => { g.get('/z', h) });", []string{"g"}, true},
		{"a.ts", "bay('/v1', g => g.adopt(shelf));", []string{"g"}, false},
		{"a.ts", "bay('/v1', function (g) { g.get('/z', h) });", []string{"g"}, true},
		{"a.java", "class A { void m() { bay(\"/v1\", g -> { g.go(); }); } }", []string{"g"}, true},
		{"a.php", "<?php\n$app->bay('/v1', function ($g) use ($h) { $g->get('/z', $h); });\n", []string{"$g"}, true},
		{"a.php", "<?php\n$app->bay('/v1', fn($g) => $g->go());\n", []string{"$g"}, false},
		{"a.go", "func main() {\n  bay(\"/v1\", func(g *G) { g.Get(\"/z\", h) })\n}\n", []string{"g"}, true},
		{"a.rs", "fn main() { bay(\"/v1\", |g| { g.go(); }); }\n", []string{"g"}, true},
		{"a.rs", "fn main() { bay(\"/v1\", move |g| g.go()); }\n", []string{"g"}, false},
		{"a.py", "bay('/v1', lambda g: g.go())\n", []string{"g"}, false},
		{"a.rb", "bay('/v1', ->(g) { g.go })\n", []string{"g"}, false},
		{"a.kt", "fun m() { bay(\"/v1\", { g -> g.go() }) }\n", []string{"g"}, true},
	} {
		f := scan(c.path, c.src)
		_, cl := callNamed(t, f, "bay")
		if len(cl.Args) < 2 {
			t.Errorf("%s: args %d", c.path, len(cl.Args))
			continue
		}
		a := cl.Args[1]
		if !a.Fn || !reflect.DeepEqual(a.FnParams, c.params) || (a.Lambda > 0) != c.scope || a.BodyEnd <= a.BodyOff {
			t.Errorf("%s: fn=%v params=%v lambda=%d body=%d..%d, want params %v scope %v", c.path, a.Fn, a.FnParams, a.Lambda, a.BodyOff, a.BodyEnd, c.params, c.scope)
		}
		if c.scope && a.Lambda > 0 && a.Lambda < len(f.Scopes) {
			if p := f.Scopes[a.Lambda].Params; len(p) > 0 && !reflect.DeepEqual(p, c.params) {
				t.Errorf("%s: scope params %v", c.path, p)
			}
		}
	}
	f := scan("a.ts", "bay('/v1', h, { a: 1 });")
	_, cl := callNamed(t, f, "bay")
	if cl.Args[1].Fn || cl.Args[2].Fn {
		t.Errorf("a name or an object literal is no lambda")
	}
}

func argTexts(as []Arg) []string {
	var o []string
	for _, a := range as {
		o = append(o, a.Text)
	}
	return o
}

// TestListItemsAndPairs: list items and map pairs per family.
func TestListItemsAndPairs(t *testing.T) {
	for _, c := range []struct {
		path, src string
		items     []string
		pairs     [][2]string
	}{
		{"a.ts", "wire([A, B, C]);", []string{"A", "B", "C"}, nil},
		{"a.ts", `wire({ "/a": AView, '/b': BView });`, nil, [][2]string{{`"/a"`, "AView"}, {`'/b'`, "BView"}}},
		{"a.ts", `wire({ routing: { prefix: "/k" } });`, nil, [][2]string{{"routing", `{ prefix: "/k" }`}}},
		{"a.py", `wire({"/a": AView, "/b": BView})`, nil, [][2]string{{`"/a"`, "AView"}, {`"/b"`, "BView"}}},
		{"a.py", `wire(("a", A), members=[X, Y])`, []string{`"a"`, "A"}, nil},
		{"a.rb", `wire("/a" => AView.new)`, nil, [][2]string{{`"/a"`, "AView.new"}}},
		{"a.rb", `wire({"/a" => AView, "/b" => BView})`, nil, [][2]string{{`"/a"`, "AView"}, {`"/b"`, "BView"}}},
		{"a.php", "<?php\nwire(['/a' => AView::class, '/b' => BView::class]);\n", nil, nil},
		{"a.rs", "fn m() { wire(vec![a::f, b::g]); }\n", nil, nil},
		{"a.go", "func m() {\n wire(map[string]H{\"/a\": A, \"/b\": B})\n}\n", nil, nil},
		{"a.kt", "fun m() { wire(listOf(A(), B())) }\n", nil, nil},
	} {
		f := scan(c.path, c.src)
		_, cl := callNamed(t, f, "wire")
		var a Arg
		if len(cl.Args) > 0 {
			a = cl.Args[0]
		}
		if c.items != nil && !reflect.DeepEqual(argTexts(a.Items), c.items) {
			t.Errorf("%s: items %v, want %v", c.path, argTexts(a.Items), c.items)
		}
		if c.pairs != nil {
			var got [][2]string
			for _, p := range a.Pairs {
				got = append(got, [2]string{p.Key.Text, p.Val.Text})
			}
			if !reflect.DeepEqual(got, c.pairs) {
				t.Errorf("%s: pairs %v, want %v", c.path, got, c.pairs)
			}
		}
	}
	// PHP: the pairs of an array literal
	f := scan("a.php", "<?php\nwire(['/a' => AView::class, '/b' => BView::class]);\n")
	_, cl := callNamed(t, f, "wire")
	if got := argTexts(cl.Args[0].Items); len(got) != 2 {
		t.Errorf("php array items %v", got)
	} else if p := cl.Args[0].Items[0].Pairs; len(p) != 1 || p[0].Key.Text != "'/a'" || p[0].Val.Text != "AView::class" {
		t.Errorf("php array pair %v", p)
	}
	f = scan("a.rs", "fn m() { wire(vec![a::f, b::g]); }\n")
	_, cl = callNamed(t, f, "wire")
	_ = cl
}

func TestParseRef(t *testing.T) {
	for _, c := range []struct {
		fam   string
		in    string
		want  Ref
		valid bool
	}{
		{"clike", "users.router", Ref{Parts: []string{"users", "router"}}, true},
		{"rust", "mods::items::hook", Ref{Parts: []string{"mods", "items", "hook"}}, true},
		{"php", "$this->items", Ref{Parts: []string{"this", "items"}}, true},
		{"php", `\App\Items::class`, Ref{Parts: []string{"App", "Items", "class"}}, true},
		{"php", "new Items()", Ref{Parts: []string{"Items"}, New: true, Call: true}, true},
		{"clike", "new Items()", Ref{Parts: []string{"Items"}, New: true, Call: true}, true},
		{"ruby", "Items.new", Ref{Parts: []string{"Items"}, New: true}, true},
		{"rust", "AView::new()", Ref{Parts: []string{"AView"}, New: true, Call: true}, true},
		{"clike", "geo.Routes()", Ref{Parts: []string{"geo", "Routes"}, Call: true}, true},
		{"python", "pkg.Func", Ref{Parts: []string{"pkg", "Func"}}, true},
		// the separators are the family's: `::` joins nothing in Python, `->` nothing in Rust
		{"python", "a::b", Ref{}, false},
		{"rust", "a->b", Ref{}, false},
		{"clike", `"/x"`, Ref{}, false},
		{"clike", "a + b", Ref{}, false},
		{"clike", "f(x).g", Ref{}, false},
	} {
		got, ok := ParseRef(c.in, c.fam)
		if ok != c.valid || (ok && !reflect.DeepEqual(got, c.want)) {
			t.Errorf("ParseRef(%q) = %+v %v, want %+v %v", c.in, got, ok, c.want, c.valid)
		}
	}
	_ = strings.TrimSpace
}
