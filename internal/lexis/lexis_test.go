package lexis

import (
	"reflect"
	"strings"
	"testing"
)

func scan(path, src string) *File { return Scan(path, []byte(src), nil) }

func commentTexts(f *File) []string {
	var out []string
	i := 0
	for i < len(f.Src) {
		if !f.Mask[i] {
			i++
			continue
		}
		j := i
		for j < len(f.Src) && f.Mask[j] {
			j++
		}
		out = append(out, string(f.Src[i:j]))
		i = j
	}
	return out
}

func strVals(f *File) []string {
	var out []string
	for _, s := range f.Strs {
		out = append(out, s.Value())
	}
	return out
}

func TestCommentsPerFamily(t *testing.T) {
	cases := []struct {
		path, src string
		want      []string
	}{
		{"a.ts", "const a = 'x // no'; // yes\n/* blk */ f(`//no`)", []string{"// yes", "/* blk */"}},
		{"a.go", "x := \"a\" // c\ny := `raw // no`", []string{"// c"}},
		{"a.py", "x = '#no' # yes\n'''doc # no'''\ny = 1", []string{"# yes"}},
		{"a.rb", "x = \"#{a} # in str\" # real\n=begin\nblock\n=end\ny = 1", []string{"# real", "=begin\nblock\n=end"}},
		{"a.php", "<?php\n#[Route('/x')]\n$a = \"#no\"; # yes\n// also\n", []string{"# yes", "// also"}},
		{"a.cs", "var s = @\"c:\\dir // no\"; // yes\nvar t = $\"{a}//no\";", []string{"// yes"}},
		{"a.rs", "let c = 'a'; let s: &'static str = r#\"// no\"#; // yes\n/* a /* nested */ still */ x", []string{"// yes", "/* a /* nested */ still */"}},
		{"a.yaml", "url: http://x/y#frag # comment\nk: 'a # no'\n# top\n", []string{"# comment", "# top"}},
		{"a.sql", "select 'a--b' -- yes\n/* c */ from t", []string{"-- yes", "/* c */"}},
		{"a.xml", "<a b=\"1\"><!-- yes --></a>", []string{"<!-- yes -->"}},
		{"a.kt", "val s = \"${a} // no\" // yes", []string{"// yes"}},
		{"a.ex", "x = \"#{a}\" # yes\n", []string{"# yes"}},
	}
	for _, c := range cases {
		f := scan(c.path, c.src)
		if got := commentTexts(f); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: comments %q, want %q", c.path, got, c.want)
		}
	}
}

func TestStringsWithInterpolation(t *testing.T) {
	type want struct {
		path, src string
		lits      []string // Value() of each string
		exprs     []string // every interpolated expression, in order
	}
	for _, c := range []want{
		{"a.ts", "const u = `${base}/v1/${encodeURIComponent(id)}/x`;", []string{"/v1//x"}, []string{"base", "encodeURIComponent(id)"}},
		{"a.ts", "fetch('/plain/${notinterp}')", []string{"/plain/${notinterp}"}, nil},
		{"a.kt", "val p = \"/items/$id/${a.b}\"", []string{"/items//"}, []string{"id", "a.b"}},
		{"a.java", "@Value(\"${server.port}\") int p; var t = \"\"\"\n  text ${x}\n  \"\"\";", []string{"${server.port}", "\n  text ${x}\n  "}, nil},
		{"a.py", "u = f\"/v1/{item_id}/x{{lit}}\"; v = '/v1/{no}'; w = rb'\\d'", []string{"/v1//x{lit}", "/v1/{no}", "\\d"}, []string{"item_id"}},
		{"a.rb", "u = \"/repairs/#{id}\"; v = '/x/#{no}'", []string{"/repairs/", "/x/#{no}"}, []string{"id"}},
		{"a.cs", "var u = $\"/v1/{id}/{{x}}\"; var v = @\"a\"\"b\"; var r = \"\"\"raw \"q\" \"\"\";", []string{"/v1//{x}", "a\"b", "raw \"q\" "}, []string{"id"}},
		{"a.rs", "let a = r#\"x \"y\" z\"#; let b = \"s\\\"q\"; let c = 'x'; fn f<'a>(x: &'a str) {}", []string{"x \"y\" z", "s\"q", "x"}, nil},
		{"a.php", "$u = \"/v1/{$id}/$name\"; $v = '/x/$no';", []string{"/v1//", "/x/$no"}, []string{"$id", "$name"}},
		{"a.go", "u := \"/a\" + `/b`; r := 'x'", []string{"/a", "/b", "x"}, nil},
		{"a.ex", "u = \"/v1/#{id}\"", []string{"/v1/"}, []string{"id"}},
		{"a.sql", "select 'it''s', \"col\"", []string{"it's", "col"}, nil},
	} {
		f := scan(c.path, c.src)
		if got := strVals(f); !reflect.DeepEqual(got, c.lits) {
			t.Errorf("%s: strings %q, want %q", c.path, got, c.lits)
		}
		var exprs []string
		for _, s := range f.Strs {
			for _, p := range s.Parts {
				if p.IsExpr {
					exprs = append(exprs, p.Expr)
					if string(f.Src[p.ExprOff:p.ExprOff+len(p.Expr)]) != p.Expr {
						t.Errorf("%s: ExprOff of %q does not point at it", c.path, p.Expr)
					}
				}
			}
		}
		if !reflect.DeepEqual(exprs, c.exprs) {
			t.Errorf("%s: exprs %q, want %q", c.path, exprs, c.exprs)
		}
	}
}

func TestTokensInCommentsAndStringsMakeNothing(t *testing.T) {
	f := scan("a.ts", "// client.get('/x')\n/* @Get('/y') */\nconst s = \"client.post('/z')\";\nclient.put('/w');\n")
	if len(f.Calls) != 1 || f.Calls[0].Name() != "put" {
		t.Fatalf("calls = %+v", f.Calls)
	}
	if len(f.Annots) != 0 {
		t.Errorf("annots = %+v", f.Annots)
	}
}

func TestCalls(t *testing.T) {
	f := scan("a.ts", "this.client.get(`/v1/${id}`, { params: p });\nfoo(a, bar(b, 'c'), name = 2);\nx.y(1).z('s');\nif (a) { }\nfunction decl(a) {}\n")
	var got []string
	for _, c := range f.Calls {
		got = append(got, strings.Join(c.Callee, ".")+map[bool]string{true: "!decl", false: ""}[c.Decl]+map[bool]string{true: "~chained", false: ""}[c.Chained])
	}
	want := []string{"this.client.get", "foo", "bar", "x.y", "z~chained", "decl!decl"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("calls %q, want %q", got, want)
	}
	c := f.Calls[0]
	if len(c.Args) != 2 || c.Args[0].Str < 0 || !f.Strs[c.Args[0].Str].HasInterp() || c.Args[1].Str != -1 {
		t.Errorf("args = %+v", c.Args)
	}
	foo := f.Calls[1]
	if len(foo.Args) != 3 || foo.Args[2].Name != "name" || foo.Args[1].Text != "bar(b, 'c')" {
		t.Errorf("foo args = %+v", foo.Args)
	}
	if c.Line != 1 || f.Calls[1].Line != 2 {
		t.Errorf("lines %d %d", c.Line, f.Calls[1].Line)
	}
}

func TestAnnotationsAndScopes(t *testing.T) {
	f := scan("A.java", "@RestController\n@RequestMapping(\"/api\")\npublic class Foo {\n  @GetMapping(\"/x\")\n  public String get(int id) { return call(id); }\n  private int n = 3;\n}\ninterface Api {\n  @GET(\"/y\")\n  Resp y(String q);\n  void z();\n}\n")
	names := map[string]int{}
	for _, a := range f.Annots {
		names[a.Name] = a.Target
	}
	if len(f.Annots) != 3+1 {
		t.Fatalf("annots = %+v", f.Annots)
	}
	tgt := func(a string) string {
		id := names[a]
		if id <= 0 {
			return ""
		}
		return f.Scopes[id].Name
	}
	for a, w := range map[string]string{"RestController": "Foo", "RequestMapping": "Foo", "GetMapping": "get", "GET": "y"} {
		if tgt(a) != w {
			t.Errorf("target of %s = %q, want %q", a, tgt(a), w)
		}
	}
	var sc []string
	for _, s := range f.Scopes[1:] {
		sc = append(sc, s.Name+":"+map[ScopeKind]string{ScopeType: "type", ScopeFunc: "func", ScopeBlock: "block", ScopeObject: "obj"}[s.Kind]+map[bool]string{true: ":bodyless"}[s.BodyLess])
	}
	want := []string{"Foo:type", "get:func", "Api:type", "y:func:bodyless", "z:func:bodyless"}
	if !reflect.DeepEqual(sc, want) {
		t.Errorf("scopes %q, want %q", sc, want)
	}
	// the call inside get is in its scope
	for _, c := range f.Calls {
		if c.Name() == "call" && f.Scopes[c.Scope].Name != "get" {
			t.Errorf("call scope = %q", f.Scopes[c.Scope].Name)
		}
	}
	if p := f.Scopes[2].Params; !reflect.DeepEqual(p, []string{"id"}) {
		t.Errorf("params = %q", p)
	}
}

func TestKotlinInterfaceBodyless(t *testing.T) {
	f := scan("B.kt", "interface BookingApi {\n    @GET(\"booking/{id}\")\n    suspend fun get(@Path(\"id\") id: Long): Booking\n\n    fun ok(): Int = 1\n}\n")
	var bl []string
	for _, s := range f.Scopes {
		if s.BodyLess {
			bl = append(bl, s.Name)
		}
	}
	if !reflect.DeepEqual(bl, []string{"get"}) {
		t.Errorf("bodyless = %q", bl)
	}
}

func TestPythonScopesAndDecorators(t *testing.T) {
	f := scan("a.py", "@app.get(\"/x/{id}\")\nasync def read(id: int, q=1):\n    return client.get(f\"/y/{id}\")\n\nclass K:\n    BASE = \"http://svc\"\n    def m(self, a): ...\nz = 1\n")
	if len(f.Annots) != 1 || f.Annots[0].Name != "app.get" || f.Scopes[f.Annots[0].Target].Name != "read" {
		t.Errorf("annots = %+v", f.Annots)
	}
	var sc []string
	for _, s := range f.Scopes[1:] {
		sc = append(sc, s.Name+map[bool]string{true: ":bodyless"}[s.BodyLess])
	}
	if !reflect.DeepEqual(sc, []string{"read", "K", "m:bodyless"}) {
		t.Errorf("scopes %q", sc)
	}
	if !reflect.DeepEqual(f.Scopes[1].Params, []string{"id", "q"}) || f.Scopes[1].EndLine != 3 {
		t.Errorf("read scope = %+v", f.Scopes[1])
	}
	found := false
	for _, a := range f.Assigns {
		if a.Name == "BASE" && f.Scopes[a.Scope].Name == "K" && a.Str >= 0 {
			found = true
		}
	}
	if !found {
		t.Errorf("assigns = %+v", f.Assigns)
	}
}

func TestRubyScopes(t *testing.T) {
	f := scan("a.rb", "class Client\n  def get(id)\n    @conn.get(\"/api/v1/repairs/#{id}\")\n  end\n  items.each do |i|\n    puts i if i\n  end\nend\nx = 1\n")
	var sc []string
	for _, s := range f.Scopes[1:] {
		if s.Kind != ScopeBlock {
			sc = append(sc, s.Name)
		}
	}
	if !reflect.DeepEqual(sc, []string{"Client", "get"}) || f.Scopes[2].EndLine != 4 || f.Scopes[1].EndLine != 8 {
		t.Errorf("scopes %+v", f.Scopes)
	}
	if len(f.Calls) == 0 {
		t.Fatal("no calls")
	}
}

func TestCSharpAttributes(t *testing.T) {
	f := scan("A.cs", "[ApiController]\n[Route(\"api/[controller]\")]\npublic class C : Base {\n  [HttpGet(\"{id}\"), Authorize]\n  public Task<R> Get(int id) { return Task.FromResult(a[0]); }\n}\n")
	var n []string
	for _, a := range f.Annots {
		n = append(n, a.Name)
	}
	if !reflect.DeepEqual(n, []string{"ApiController", "Route", "HttpGet", "Authorize"}) {
		t.Errorf("annots %q", n)
	}
	if f.Scopes[f.Annots[2].Target].Name != "Get" {
		t.Errorf("HttpGet target = %d", f.Annots[2].Target)
	}
}

func TestRustAttributes(t *testing.T) {
	f := scan("a.rs", "#[derive(Debug)]\nstruct S { a: u8 }\n#[get(\"/x\")]\nfn handler(a: u8) -> u8 { 1 }\nuse axum::{Router, routing::get};\n")
	if len(f.Annots) != 2 || f.Annots[1].Name != "get" || f.Scopes[f.Annots[1].Target].Name != "handler" {
		t.Errorf("annots %+v", f.Annots)
	}
	if len(f.Imports) != 1 || f.Imports[0].Path != "axum" || !reflect.DeepEqual(f.Imports[0].Names, []string{"Router", "routing", "get"}) {
		t.Errorf("imports %+v", f.Imports)
	}
}

func TestAssignsAndImports(t *testing.T) {
	f := scan("a.ts", "import { A, B as C } from './x';\nimport D from \"d\";\nimport './side';\nconst m = require('./m');\nexport * from './re';\nconst BASE = 'http://svc';\nlet n: number = 4;\nself.url = `${BASE}/x`;\nconst o = { host: 'h', 'k-q': \"v\" };\n")
	var imp []string
	for _, i := range f.Imports {
		imp = append(imp, i.Path)
	}
	if !reflect.DeepEqual(imp, []string{"./x", "d", "./side", "./m", "./re"}) {
		t.Errorf("imports %q", imp)
	}
	if !reflect.DeepEqual(f.Imports[0].Names, []string{"A", "B"}) {
		t.Errorf("names %q", f.Imports[0].Names)
	}
	got := map[string]string{}
	for _, a := range f.Assigns {
		got[a.Recv+"."+a.Name+"/"+a.Kind] = a.Expr
	}
	for k, w := range map[string]string{
		".BASE/decl":      "'http://svc'",
		".n/decl":         "4",
		"self.url/assign": "`${BASE}/x`",
		".host/member":    "'h'",
		".k-q/member":     "\"v\"",
	} {
		if got[k] != w {
			t.Errorf("assign %s = %q, want %q (all %v)", k, got[k], w, got)
		}
	}
}

func TestPythonAndJVMImports(t *testing.T) {
	f := scan("a.py", "import os, sys.path\nfrom a.b import C, D as E\nfrom . import x\n")
	var p []string
	for _, i := range f.Imports {
		p = append(p, i.Path)
	}
	if !reflect.DeepEqual(p, []string{"os", "sys.path", "a.b", "."}) || !reflect.DeepEqual(f.Imports[2].Names, []string{"C", "D"}) {
		t.Errorf("py imports %+v", f.Imports)
	}
	j := scan("A.kt", "import com.acme.Foo\nimport static x.Y.*\n")
	if len(j.Imports) != 2 || j.Imports[0].Path != "com.acme.Foo" || j.Imports[1].Path != "x.Y.*" {
		t.Errorf("kt imports %+v", j.Imports)
	}
	g := scan("a.go", "import (\n\t\"fmt\"\n\tx \"net/http\"\n)\n")
	if len(g.Imports) != 2 || g.Imports[1].Path != "net/http" {
		t.Errorf("go imports %+v", g.Imports)
	}
	c := scan("a.cs", "using System.Linq;\nusing static A.B;\nusing K = X.Y;\nusing (var s = f()) { }\n")
	if len(c.Imports) != 3 || c.Imports[2].Path != "X.Y" {
		t.Errorf("cs imports %+v", c.Imports)
	}
	ph := scan("a.php", "<?php\nuse App\\Http\\Foo;\n")
	if len(ph.Imports) != 1 || ph.Imports[0].Path != "App\\Http\\Foo" {
		t.Errorf("php imports %+v", ph.Imports)
	}
}

func TestUnknownFamilyAndMasked(t *testing.T) {
	f := scan("data.json", "{\"a\": 1}")
	if f.Known() || len(f.Toks) != 0 {
		t.Errorf("json should be unknown: %+v", f)
	}
	g := scan("a.ts", "a(); // x\nb();\n")
	if string(g.Masked()) != "a();     \nb();\n" {
		t.Errorf("masked = %q", g.Masked())
	}
	h := scan("a.ts", "// only\ncode();\n")
	if !h.CommentLine(1) || h.CommentLine(2) {
		t.Error("CommentLine wrong")
	}
}

func TestCommandCallsOfRubyAndElixir(t *testing.T) {
	rb := Scan("config/routes.rb", []byte("Rails.application.routes.draw do\n  get \"up\" => \"h#show\", as: :h\n  resources :repairs, only: [:index] do\n    member do\n      post :close\n    end\n  end\nend\n"), nil)
	names := map[string]int{}
	for _, c := range rb.Calls {
		names[c.Name()] = len(c.Args)
	}
	if names["draw"] != 0 || names["get"] != 2 || names["resources"] != 2 || names["member"] != 0 || names["post"] != 1 {
		t.Errorf("ruby command calls: %v", names)
	}
	ex := Scan("lib/router.ex", []byte("defmodule R do\n  scope \"/api\", Web do\n    get \"/x\", C, :index\n  end\nend\n"), nil)
	names = map[string]int{}
	for _, c := range ex.Calls {
		names[c.Name()] = len(c.Args)
	}
	if names["scope"] != 2 || names["get"] != 3 {
		t.Errorf("elixir command calls: %v", names)
	}
}

func TestGoParameterNamesComeBeforeTheirTypes(t *testing.T) {
	f := Scan("a.go", []byte("package a\nfunc Register(g *gin.RouterGroup, r chi.Router) {}\n"), nil)
	for _, s := range f.Scopes {
		if s.Name == "Register" && (len(s.Params) != 2 || s.Params[0] != "g" || s.Params[1] != "r") {
			t.Errorf("params %v", s.Params)
		}
	}
}
