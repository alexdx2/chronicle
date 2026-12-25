package review

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/gitdiff"
	"github.com/alexdx2/chronicle-core/snapshot"
)

// --- a small graph builder ---------------------------------------------------

type side struct{ snapshot.Snapshot }

func (s *side) node(id, typ, name, file string) string {
	for _, n := range s.Nodes {
		if n.ID == id {
			return id
		}
	}
	s.Nodes = append(s.Nodes, snapshot.Node{ID: id, Type: typ, Name: name, File: file, Status: "active"})
	return id
}

func cite(file string, line int, status string) snapshot.Evidence {
	e := snapshot.Evidence{File: file, Status: status, Polarity: "positive"}
	if line > 0 {
		e.Range = fmt.Sprintf("%d-%d", line, line)
	}
	return e
}

func (s *side) edge(from, to, typ string, ev ...snapshot.Evidence) {
	s.Edges = append(s.Edges, snapshot.Edge{ID: from + "->" + to + ":" + typ, Type: typ, From: from, To: to, Active: true, Evidence: ev})
}

func (s *side) serves(name, file string, line int) string {
	method, p, _ := strings.Cut(name, " ")
	ep := s.node("contract:endpoint:d:"+strings.ToLower(method)+":"+p, "endpoint", name, "")
	s.edge(s.node("code:controller:d:"+file, "controller", file, file), ep, "EXPOSES_ENDPOINT", cite(file, line, "valid"))
	return ep
}

func (s *side) calls(name, file string, line int) {
	method, p, _ := strings.Cut(name, " ")
	ep := s.node("contract:endpoint:d:"+strings.ToLower(method)+":"+p, "endpoint", name, "")
	s.edge(s.node("code:provider:d:"+file, "provider", file, file), ep, "CALLS_ENDPOINT", cite(file, line, "valid"))
}

func (s *side) field(model, name, typ, status string, line int) {
	m := s.node("data:model:d:"+model, "model", model, "schema.prisma")
	f := s.node("data:field:d:"+model+"."+name, "field", name, "schema.prisma")
	s.Nodes[len(s.Nodes)-1].Metadata = json.RawMessage(`{"field_type":"` + typ + `"}`)
	s.edge(m, f, "HAS_FIELD", cite("schema.prisma", line, status))
}

func (s *side) topic(edge, name, file string, line int) {
	s.edge(s.node("code:provider:d:"+file, "provider", file, file), s.node("contract:topic:d:"+name, "topic", name, ""), edge, cite(file, line, "valid"))
}

// change is a modified file with one hunk per line written or taken away.
type change struct {
	path, status, old string
	added, removed    map[int]string
}

func diffOf(cs ...change) (files []gitdiff.ChangedFile, hunks []gitdiff.FileHunks) {
	for _, c := range cs {
		if c.status == "" {
			c.status = "M"
		}
		files = append(files, gitdiff.ChangedFile{Path: c.path, Status: c.status, OldPath: c.old})
		h := gitdiff.FileHunks{Path: c.path, OldPath: c.old}
		for n, text := range c.added {
			hunk := gitdiff.Hunk{NewStart: n, NewLines: 1}
			if _, edited := c.removed[n]; edited {
				hunk.OldStart, hunk.OldLines = n, 1
			}
			h.Hunks = append(h.Hunks, hunk)
			h.Added = append(h.Added, gitdiff.Line{N: n, Text: text})
		}
		for n, text := range c.removed {
			if _, edited := c.added[n]; !edited {
				h.Hunks = append(h.Hunks, gitdiff.Hunk{OldStart: n, OldLines: 1, NewStart: n - 1})
			}
			h.Removed = append(h.Removed, gitdiff.Line{N: n, Text: text})
		}
		hunks = append(hunks, h)
	}
	return files, hunks
}

// texts is a file on both sides, by its lines.
func texts(path string, base, head map[int]string) func(bool, string) string {
	return func(atHead bool, file string) string {
		side, last := base, 0
		if atHead {
			side = head
		}
		if file != path {
			return ""
		}
		for n := range side {
			last = max(last, n)
		}
		lines := make([]string, last)
		for n, l := range side {
			lines[n-1] = l
		}
		return strings.Join(lines, "\n")
	}
}

func says(ps []Point) string {
	var out []string
	for _, p := range ps {
		s := fmt.Sprintf("%s %s %s", p.Kind, p.Action, p.Name)
		if p.Repo != "" {
			s += " " + p.Repo
		}
		if p.At.File != "" {
			s += fmt.Sprintf(" @%s:%d", p.At.File, p.At.Line)
		}
		if p.Via != "" {
			s += " via " + p.Via
		}
		for _, u := range p.Users {
			s += fmt.Sprintf(" <-%s %s:%d", u.owner(), u.File, u.Line)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func pointsOf(b, h *side, in PointInput, cs ...change) string {
	in.Base, in.Head = &b.Snapshot, &h.Snapshot
	in.Changed, in.Hunks = diffOf(cs...)
	return says(PointsOf(in))
}

func check(t *testing.T, got string, want ...string) {
	t.Helper()
	if w := strings.Join(want, "\n"); got != w {
		t.Errorf("got:\n%s\nwant:\n%s", got, w)
	}
}

// --- tests -------------------------------------------------------------------

func TestPoints_EndpointCountsOnlyWhenTheDiffStatesIt(t *testing.T) {
	b, h := &side{}, &side{}
	b.serves("GET /old", "r.ts", 5)
	h.serves("GET /new", "r.ts", 9)     // a written line
	h.serves("GET /learned", "r.ts", 2) // the file changed, this line did not
	h.serves("GET /other", "x.ts", 1)   // read for the first time, not in the diff
	check(t, pointsOf(b, h, PointInput{}, change{path: "r.ts", added: map[int]string{9: "get('/new')"}, removed: map[int]string{5: "get('/old')"}}),
		"endpoint added GET /new @r.ts:9", "endpoint removed GET /old @r.ts:5")
}

// A route a file name states cites no line; the file or its words decide.
func TestPoints_FactWithoutALine(t *testing.T) {
	b, h := &side{}, &side{}
	h.serves("PUT /member", "app/member/route.ts", 0)
	h.serves("GET /list", "app/list/route.ts", 0)
	h.serves("POST /list", "app/list/route.ts", 0)
	check(t, pointsOf(b, h, PointInput{},
		change{path: "app/member/route.ts", status: "A", added: map[int]string{1: "import x"}},
		change{path: "app/list/route.ts", added: map[int]string{30: "export async function POST() {"}}),
		"endpoint added POST /list @app/list/route.ts:30", "endpoint added PUT /member @app/member/route.ts:0")
}

// A graph that was not read again still lists what a deleted file served.
func TestPoints_DeletedFileServesNothing(t *testing.T) {
	b, h := &side{}, &side{}
	b.serves("POST /flags/:key", "flags.ts", 9)
	h.serves("POST /flags/:key", "flags.ts", 9)
	check(t, pointsOf(b, h, PointInput{}, change{path: "flags.ts", status: "D"}), "endpoint removed POST /flags/:key @flags.ts:9")
}

func TestPoints_RemovedEndpointNamesItsUsers(t *testing.T) {
	b, h := &side{}, &side{}
	key := b.serves("GET /a", "r.ts", 5)
	h.calls("GET /a", "web.ts", 3)
	x := &Crossings{In: []Crossing{
		{From: "shop", File: "s.ts", Line: 7, Key: key, Edge: "CALLS_ENDPOINT"},
		{From: "shop", File: "s.test.ts", Line: 7, Key: key, Edge: "CALLS_ENDPOINT"},
		{From: "crm", File: "c.ts", Line: 1, Key: "contract:endpoint:d:get:/b", Edge: "CALLS_ENDPOINT"},
	}}
	check(t, pointsOf(b, h, PointInput{BaseX: x, HeadX: x}, change{path: "r.ts", removed: map[int]string{5: "get('/a')"}}),
		"endpoint removed GET /a @r.ts:5 <-shop s.ts:7 <- web.ts:3")
}

func TestPoints_ChangedCodeBehindAnEndpointSomebodyElseCalls(t *testing.T) {
	b, h := &side{}, &side{}
	var keys []string
	for _, s := range []*side{b, h} {
		keys = []string{s.serves("GET /a", "r.ts", 10), s.serves("GET /b", "r.ts", 20), s.serves("GET /c", "c.ts", 1), s.serves("GET /quiet", "r.ts", 30)}
		s.edge("code:controller:d:c.ts", s.node("code:provider:d:lib.ts", "provider", "lib", "lib.ts"), "INJECTS", cite("c.ts", 1, "valid"))
	}
	x := &Crossings{In: []Crossing{{From: "shop", File: "s.ts", Line: 1, Key: keys[0]}, {From: "shop", File: "s.ts", Line: 2, Key: keys[1]}, {From: "shop", File: "s.ts", Line: 3, Key: keys[2]}}}
	check(t, pointsOf(b, h, PointInput{BaseX: x, HeadX: x},
		change{path: "r.ts", added: map[int]string{25: "return 1", 35: "return 2"}}, change{path: "lib.ts", added: map[int]string{1: "x"}}),
		"endpoint behind GET /b @r.ts:20 <-shop s.ts:2", "endpoint behind GET /c @c.ts:1 via lib.ts <-shop s.ts:3")
}

// In one repository of several services the other service is the outside.
func TestPoints_AnotherServiceOfTheSameRepository(t *testing.T) {
	b, h := &side{}, &side{}
	for _, s := range []*side{b, h} {
		s.serves("GET /a", "api/r.ts", 1)
		s.calls("GET /a", "web/c.ts", 4)
		s.calls("GET /a", "api/self.ts", 5)
		s.topic("PUBLISHES_TOPIC", "paid", "api/pub.ts", 3)
		s.topic("CONSUMES_TOPIC", "paid", "web/sub.ts", 8)
	}
	service := func(key string) string {
		_, name, _ := strings.Cut(key, ":d:")
		name, _, _ = strings.Cut(name, "/")
		return name
	}
	check(t, pointsOf(b, h, PointInput{Service: service}, change{path: "api/r.ts", added: map[int]string{2: "x"}}, change{path: "api/pub.ts", added: map[int]string{3: "publish('paid', {})"}}),
		"endpoint behind GET /a @api/r.ts:1 <-web web/c.ts:4", "publish behind paid @api/pub.ts:3 <-web web/sub.ts:8")
}

func TestPoints_Fields(t *testing.T) {
	b, h := &side{}, &side{}
	b.field("Order", "state", "String", "valid", 3)
	b.field("Order", "sms", "Boolean", "valid", 4)
	b.field("Order", "beta", "Boolean", "stale", 0)
	h.field("Order", "state", "OrderState", "valid", 3)
	h.field("Order", "note", "String", "valid", 5)
	h.field("Order", "shop", "Shop", "valid", 6) // a relation is no column
	h.field("Order", "id", "Int", "valid", 1)    // missed by the base graph, not in the diff
	h.field("Order", "beta", "Boolean", "stale", 0)
	h.field("Shop", "id", "Int", "valid", 9)
	b.field("Shop", "id", "Int", "valid", 9)
	text := texts("schema.prisma", map[int]string{1: "model Order {", 3: "  state String", 7: "  beta Boolean"}, map[int]string{1: "model Order {"})
	check(t, pointsOf(b, h, PointInput{Text: text}, change{path: "schema.prisma",
		added:   map[int]string{3: "state OrderState", 5: "note String", 6: "shop Shop @relation"},
		removed: map[int]string{3: "state String", 4: "sms Boolean", 7: "beta Boolean"}}),
		"field added Order.note @schema.prisma:5", "field changed Order.state @schema.prisma:3",
		"field removed Order.beta @schema.prisma:7", "field removed Order.sms @schema.prisma:4")
}

// One graph has the model without its fields. A line that is only in one
// revision still states a field; a line that was edited states none.
func TestPoints_FieldsOneGraphNeverHad(t *testing.T) {
	full, empty := &side{}, &side{}
	full.field("Order", "note", "String", "valid", 5)
	full.field("Order", "key", "String", "valid", 6)
	full.field("Order", "doc", "String", "valid", 7)
	full.field("Refund", "id", "Int", "valid", 9)
	order := map[int]string{1: "model Order {"}
	text := texts("schema.prisma", order, order)
	with, without := map[int]string{5: "note String?", 6: "key String @unique", 7: "doc String", 9: "id Int"}, map[int]string{6: "key String", 7: "// the doc"}
	check(t, pointsOf(empty, full, PointInput{Text: text}, change{path: "schema.prisma", added: with, removed: without}),
		"model added Refund @schema.prisma:9\nfield added Order.doc @schema.prisma:7", "field added Order.note @schema.prisma:5")
	check(t, pointsOf(full, empty, PointInput{Text: text}, change{path: "schema.prisma", added: without, removed: with}),
		"model removed Refund @schema.prisma:9", "field removed Order.doc @schema.prisma:7", "field removed Order.note @schema.prisma:5")
}

// The base graph never read the schema: its models are not new.
func TestPoints_ModelTheOtherRevisionAlreadyHad(t *testing.T) {
	b, h := &side{}, &side{}
	h.field("Order", "id", "Int", "valid", 0)
	h.field("Refund", "id", "Int", "valid", 0)
	text := texts("schema.prisma", map[int]string{1: "model Order {", 2: "// Refund comes later"}, nil)
	check(t, pointsOf(b, h, PointInput{Text: text}, change{path: "schema.prisma", added: map[int]string{4: "order Order @relation", 9: "model Refund {"}}),
		"model added Refund @schema.prisma:9")
}

func TestPoints_CallsBetweenRepositories(t *testing.T) {
	bx := &Crossings{
		Out:      []Crossing{{Edge: "CALLS_ENDPOINT", Target: "GET /gone", To: "menu", File: "a.ts", Line: 2}, {Edge: "CALLS_ENDPOINT", Target: "GET /kept", To: "menu", File: "a.ts", Line: 3}},
		Unserved: []Crossing{{Edge: "CALLS_ENDPOINT", Target: "GET /moved", File: "a.ts", Line: 4}},
	}
	hx := &Crossings{
		Out: []Crossing{{Edge: "CALLS_ENDPOINT", Target: "GET /kept", To: "menu", File: "a.ts", Line: 3}, {Edge: "CALLS_ENDPOINT", Target: "GET /new", To: "menu", File: "a.ts", Line: 9},
			{Edge: "CALLS_ENDPOINT", Target: "GET /new", To: "menu", File: "a.spec.ts", Line: 9}, {Edge: "CALLS_SERVICE", Target: "menu", To: "menu", File: "a.ts", Line: 9}},
		Unserved: []Crossing{{Edge: "CALLS_ENDPOINT", Target: "GET /moved", File: "a.ts", Line: 5}, {Edge: "CALLS_ENDPOINT", Target: "GET /maybe", File: "a.ts", Line: 9, MayBe: []string{"crm"}},
			{Edge: "CALLS_ENDPOINT", Target: "GET /learned", File: "z.ts", Line: 1}},
	}
	got := pointsOf(&side{}, &side{}, PointInput{BaseX: bx, HeadX: hx}, change{path: "a.ts", added: map[int]string{5: "", 9: ""}, removed: map[int]string{2: "", 4: ""}})
	check(t, got, "call added GET /maybe crm @a.ts:9", "call added GET /new menu @a.ts:9", "call removed GET /gone menu @a.ts:2")
}

func TestPoints_ExportSomebodyImports(t *testing.T) {
	b, h := &side{}, &side{}
	for _, s := range []*side{b, h} {
		s.edge(s.node("code:module:d:ui", "module", "ui", "packages/ui/package.json"), s.node("code:package:d:ui", "package", "@acme/ui", ""), "PUBLISHES", cite("packages/ui/package.json", 2, "valid"))
	}
	x := &Crossings{Imports: []PackageImport{{"shop", "@acme/ui", "Button", "p.tsx", 1}, {"shop", "@acme/ui", "Card", "p.tsx", 1}, {"shop", "react", "useState", "p.tsx", 2}}}
	words := func(atHead bool, path string, names []string) map[string]bool {
		if path != "packages/ui" {
			t.Errorf("looked in %q", path)
		}
		return map[string]bool{"Button": true, "Card": !atHead}
	}
	check(t, pointsOf(b, h, PointInput{BaseX: x, HeadX: x, Words: words}, change{path: "packages/ui/src/index.ts", removed: map[int]string{1: "export * from './card'"}}),
		"export removed Card @acme/ui <-shop p.tsx:1")
	if got := pointsOf(b, h, PointInput{BaseX: x, HeadX: x, Words: words}, change{path: "apps/web/a.ts", removed: map[int]string{1: ""}}); got != "" {
		t.Errorf("the package did not change: %s", got)
	}
}

// A class name is not an outside system; a host is.
func TestPoints_OutsideSystems(t *testing.T) {
	b, h := &side{}, &side{}
	for name, line := range map[string]int{"api.stripe.com": 1, "TeamService": 2} {
		h.edge("code:provider:d:a", h.node("service:external_system:d:"+name, "external_system", name, ""), "CALLS_SERVICE", cite("a.ts", line, "valid"))
	}
	check(t, pointsOf(b, h, PointInput{}, change{path: "a.ts", added: map[int]string{1: "", 2: ""}}), "system added api.stripe.com @a.ts:1")
}

// A parameter's name, its spelling and a trailing slash are nothing a caller
// sees, and a route for any method answers each of them; that it now answers
// every method is new.
func TestPoints_SameRouteWrittenDifferently(t *testing.T) {
	b, h := &side{}, &side{}
	b.serves("GET /orders/:id", "r.ts", 5)
	h.serves("GET /orders/{orderId}/", "r.ts", 5)
	b.serves("ANY /pay", "r.ts", 6)
	h.serves("POST /pay", "r.ts", 6)
	b.serves("GET /list", "r.ts", 7)
	h.serves("ANY /list", "r.ts", 7)
	b.serves("GET /b/:id", "r.ts", 8)
	h.serves("GET /b/all", "r.ts", 8)
	lines := map[int]string{5: "", 6: "", 7: "", 8: ""}
	check(t, pointsOf(b, h, PointInput{}, change{path: "r.ts", added: lines, removed: lines}),
		"endpoint added ANY /list @r.ts:7", "endpoint added GET /b/all @r.ts:8", "endpoint removed GET /b/:id @r.ts:8")
}

// Two domains may serve one path: losing one of them is a removal, and only
// its own callers are named.
func TestPoints_OnePathInTwoDomains(t *testing.T) {
	b, h := &side{}, &side{}
	for _, s := range []*side{b, h} {
		s.serves("GET /health", "a.ts", 1)
	}
	other := b.node("contract:endpoint:crm:get:/health", "endpoint", "GET /health", "")
	b.edge(b.node("code:controller:crm:c.ts", "controller", "c.ts", "c.ts"), other, "EXPOSES_ENDPOINT", cite("c.ts", 3, "valid"))
	x := &Crossings{In: []Crossing{{From: "shop", File: "s.ts", Line: 1, Key: other}, {From: "web", File: "w.ts", Line: 1, Key: "contract:endpoint:d:get:/health"}}}
	check(t, pointsOf(b, h, PointInput{BaseX: x, HeadX: x}, change{path: "c.ts", removed: map[int]string{3: "get('/health')"}}),
		"endpoint removed GET /health @c.ts:3 <-shop s.ts:1")
}

// One line under two domains of the graph is one route, and a route whose file
// only went to another domain is the same route.
func TestPoints_OneLineInTwoDomains(t *testing.T) {
	b, h := &side{}, &side{}
	in := func(s *side, domain, name string, line int) string {
		ep := s.node("contract:endpoint:"+domain+":get:/"+name, "endpoint", "GET /"+name, "")
		s.edge(s.node("code:controller:"+domain+":a.ts", "controller", "a.ts", "a.ts"), ep, "EXPOSES_ENDPOINT", cite("a.ts", line, "valid"))
		return ep
	}
	x := &Crossings{In: []Crossing{{From: "shop", File: "s.ts", Line: 1, Key: in(b, "one", "gone", 3)}, {From: "web", File: "w.ts", Line: 1, Key: in(b, "two", "gone", 3)}, {From: "shop", File: "s.ts", Line: 1, Key: "contract:endpoint:two:get:/gone"}}}
	in(b, "one", "kept", 4)
	in(h, "two", "kept", 4)
	check(t, pointsOf(b, h, PointInput{BaseX: x, HeadX: x}, change{path: "a.ts", removed: map[int]string{3: "get('/gone')", 4: "get('/kept', a)"}, added: map[int]string{4: "get('/kept', b)"}}),
		"endpoint removed GET /gone @a.ts:3 <-shop s.ts:1 <-web w.ts:1")
}

// The path of the file is the route: moving the file moves the route although
// no line of it changed. Moving a file whose path states no route moves nothing.
func TestPoints_RenamedRouteFile(t *testing.T) {
	b, h := &side{}, &side{}
	b.serves("GET /orders/items", "app/orders/items/route.ts", 1)
	h.serves("GET /orders/lines", "app/orders/lines/route.ts", 1)
	b.serves("GET /lost", "src/a.ts", 1)
	h.serves("GET /learned", "lib/a.ts", 1)
	h.serves("GET /shop/list", "app/(new)/shop/list/route.ts", 1) // a group is no part of the path
	check(t, pointsOf(b, h, PointInput{}, change{path: "app/(new)/shop/list/route.ts", old: "app/shop/list/route.ts", status: "R"},
		change{path: "app/orders/lines/route.ts", old: "app/orders/items/route.ts", status: "R"}, change{path: "lib/a.ts", old: "src/a.ts", status: "R"}),
		"endpoint added GET /orders/lines @app/orders/lines/route.ts:1", "endpoint removed GET /orders/items @app/orders/items/route.ts:1")
}

// A file git does not know yet has no hunks and is new as a whole.
func TestPoints_NewFileWithoutHunks(t *testing.T) {
	b, h := &side{}, &side{}
	h.serves("GET /a", "new.ts", 7)
	check(t, pointsOf(b, h, PointInput{}, change{path: "new.ts", status: "A"}), "endpoint added GET /a @new.ts:7")
}

// A test is nobody's user, sender or outside system, whichever row comes first.
func TestPoints_TestsAreNoUsers(t *testing.T) {
	b, h := &side{}, &side{}
	b.serves("GET /a", "r.ts", 5)
	ep := h.node("contract:endpoint:d:get:/a", "endpoint", "GET /a", "")
	h.edge(h.node("code:provider:d:w", "provider", "w", "web.ts"), ep, "CALLS_ENDPOINT", cite("a.test.ts", 1, "valid"), cite("web.ts", 3, "valid"))
	h.edge(h.node("code:provider:d:t", "provider", "t", "b.test.ts"), ep, "CALLS_ENDPOINT", cite("b.test.ts", 1, "valid"))
	h.topic("PUBLISHES_TOPIC", "fake", "b.test.ts", 2)
	h.edge("code:provider:d:t", h.node("service:external_system:d:api.stripe.com", "external_system", "api.stripe.com", ""), "CALLS_SERVICE", cite("b.test.ts", 3, "valid"))
	x := &Crossings{In: []Crossing{{From: "shop", File: "s.spec.ts", Line: 7, Target: "a", Edge: "CONSUMES_TOPIC"}}}
	check(t, pointsOf(b, h, PointInput{BaseX: x, HeadX: x}, change{path: "r.ts", removed: map[int]string{5: ""}}, change{path: "b.test.ts", status: "A"}),
		"endpoint removed GET /a @r.ts:5 <- web.ts:3")
}

// The address of a call may stand below the line the call begins on.
func TestPoints_CallOverSeveralLines(t *testing.T) {
	call := func(name string, line int) *Crossings {
		return &Crossings{Out: []Crossing{{Edge: "CALLS_ENDPOINT", Target: name, To: "menu", File: "a.ts", Line: line}}}
	}
	at := func(n int) change {
		return change{path: "a.ts", removed: map[int]string{n: "  `/v1/dishes`,"}, added: map[int]string{n: "  `/v1/meals`,"}}
	}
	bx, hx := call("GET /v1/dishes", 10), call("GET /v1/meals", 10)
	check(t, pointsOf(&side{}, &side{}, PointInput{BaseX: bx, HeadX: hx}, at(12)),
		"call added GET /v1/meals menu @a.ts:10", "call removed GET /v1/dishes menu @a.ts:10")
	check(t, pointsOf(&side{}, &side{}, PointInput{BaseX: bx, HeadX: hx}, at(40)))
	hx = call("GET /v1/dishes/{x}/", 10)
	check(t, pointsOf(&side{}, &side{}, PointInput{BaseX: call("GET /v1/dishes/:id", 10), HeadX: hx}, at(10)))
}

// The base graph missed a call and a route the base code had. Editing their
// lines makes neither new; another method on the same line is another route.
func TestPoints_EditedLineTheOtherGraphMissed(t *testing.T) {
	b, h := &side{}, &side{}
	h.serves("GET /list", "r.ts", 5)
	b.serves("GET /item", "r.ts", 6)
	h.serves("POST /item", "r.ts", 6)
	h.serves("GET /fresh", "r.ts", 7)
	hx := &Crossings{Out: []Crossing{{Edge: "CALLS_ENDPOINT", Target: "POST /v1/top-up", To: "bank", File: "a.ts", Line: 9}, {Edge: "CALLS_ENDPOINT", Target: "GET /v1/rates", To: "bank", File: "a.ts", Line: 30}}}
	check(t, pointsOf(b, h, PointInput{BaseX: &Crossings{}, HeadX: hx},
		change{path: "r.ts", removed: map[int]string{5: "get('/list', a)", 6: "get('/item')", 7: "// fresh soon"}, added: map[int]string{5: "get('/list', b)", 6: "post('/item')", 7: "get('/fresh')"}},
		change{path: "a.ts", removed: map[int]string{11: "`${u}/v1/top-up`, {}"}, added: map[int]string{11: "`${u}/v1/top-up`, { method }", 30: "get('/v1/rates')"}}),
		"endpoint added GET /fresh @r.ts:7", "endpoint added POST /item @r.ts:6", "endpoint removed GET /item @r.ts:6", "call added GET /v1/rates bank @a.ts:30")
}

// One graph missed a fact the code has on both sides. Whatever the diff writes
// or takes away near it, nothing is new and nothing is gone.
func TestPoints_WhatOnlyOneGraphMissed(t *testing.T) {
	fact := func(put func(*side)) (with, without *side) {
		with, without = &side{}, &side{}
		put(with)
		return with, without
	}
	model := map[int]string{1: "model Order {", 3: "  status String", 4: "  @@index([status])", 5: "  shop Shop @relation(fields: [status])"}
	for name, c := range map[string]struct {
		put  func(*side)
		diff change
	}{
		"a method named by another call": {func(s *side) { s.serves("POST /orders/cancel", "r.ts", 0) },
			change{path: "r.ts", added: map[int]string{12: "await fetch('/audit', { method: 'POST' })"}, removed: map[int]string{40: "await fetch('/seen', { method: 'POST' })"}}},
		"a controller that moved": {func(s *side) {
			s.serves("GET /api/users", "api/users.ts", 5)
			s.serves("GET /src/users", "src/users.ts", 5)
		},
			change{path: "src/users.ts", old: "api/users.ts", status: "R"}},
		"a message with one more field": {func(s *side) { s.topic("PUBLISHES_TOPIC", "orders.paid", "pub.ts", 9) },
			change{path: "pub.ts", removed: map[int]string{9: `bus.publish("orders.paid", { id })`}, added: map[int]string{9: `bus.publish("orders.paid", { id, currency })`}}},
		"a channel named by a constant": {func(s *side) { s.topic("PUBLISHES_TOPIC", "orders.paid", "pub.ts", 9) },
			change{path: "pub.ts", removed: map[int]string{9: "if (x) bus.publish(TOPICS.PAID, { id })"}, added: map[int]string{9: "if (x) bus.publish(TOPICS.PAID, { id, currency })"}}},
		"a system asked for more": {func(s *side) {
			s.edge("code:provider:d:a", s.node("service:external_system:d:api.stripe.com", "external_system", "api.stripe.com", ""), "CALLS_SERVICE", cite("a.ts", 3, "valid"))
		}, change{path: "a.ts", removed: map[int]string{3: "get('https://api.stripe.com/a')"}, added: map[int]string{3: "get('https://api.stripe.com/a?x=1')"}}},
		"a field an index names": {func(s *side) { s.field("Order", "status", "String", "valid", 0) },
			change{path: "schema.prisma", added: map[int]string{4: model[4], 5: model[5]}, removed: map[int]string{7: model[4]}}},
	} {
		t.Run(name, func(t *testing.T) {
			with, without := fact(c.put)
			in := PointInput{Text: texts("schema.prisma", model, model)}
			check(t, pointsOf(without, with, in, c.diff))
			check(t, pointsOf(with, without, in, c.diff))
		})
	}
}

// What really went is said, however much the line that took its place looks
// like it.
func TestPoints_RemovalsThatLookLikeEdits(t *testing.T) {
	b, h := &side{}, &side{}
	key := b.serves("GET /orders/items", "r.ts", 9)
	b.topic("PUBLISHES_TOPIC", "paid", "pub.ts", 4)
	h.topic("CONSUMES_TOPIC", "paid", "pub.ts", 4)
	moved := b.serves("GET /orders", "app/orders/route.ts", 1)
	h.serves("GET /orders/lines", "app/orders/lines/route.ts", 1)
	x := &Crossings{In: []Crossing{{From: "shop", File: "s.ts", Line: 7, Key: key}, {From: "shop", File: "s.ts", Line: 8, Key: moved}}}
	check(t, pointsOf(b, h, PointInput{BaseX: x, HeadX: x},
		change{path: "r.ts", removed: map[int]string{9: "router.get('/orders/items', listItems)"}, added: map[int]string{9: "const items = loadLocalItems()"}},
		change{path: "pub.ts", removed: map[int]string{4: "bus.publish('paid', x)"}, added: map[int]string{4: "bus.subscribe('paid', x)"}},
		change{path: "app/orders/lines/route.ts", old: "app/orders/route.ts", status: "R"}),
		"endpoint added GET /orders/lines @app/orders/lines/route.ts:1",
		"endpoint removed GET /orders @app/orders/route.ts:1 <-shop s.ts:8",
		"endpoint removed GET /orders/items @r.ts:9 <-shop s.ts:7",
		"publish removed paid @pub.ts:4 <- pub.ts:4",
		"consume added paid @pub.ts:4")
}

// The schema moved and a field moved inside it: its line went and came back.
func TestPoints_FieldThatMovedWithItsFile(t *testing.T) {
	b, h := &side{}, &side{}
	for _, s := range []*side{b, h} {
		s.edge(s.node("data:model:d:Order", "model", "Order", "db/s.prisma"), s.node("data:field:d:Order.beta", "field", "beta", "db/s.prisma"), "HAS_FIELD", cite("db/s.prisma", 4, map[bool]string{true: "stale", false: "valid"}[s == h]))
	}
	check(t, pointsOf(b, h, PointInput{}, change{path: "prisma/s.prisma", old: "db/s.prisma", status: "R", removed: map[int]string{4: "  beta Boolean"}, added: map[int]string{9: "  beta Boolean"}}))
}

// A new call is not hidden by a deletion below it.
func TestPoints_NewCallAboveADeletedLine(t *testing.T) {
	hx := &Crossings{Out: []Crossing{{Edge: "CALLS_ENDPOINT", Target: "GET /v1/orders", To: "shop", File: "a.ts", Line: 10}}}
	check(t, pointsOf(&side{}, &side{}, PointInput{BaseX: &Crossings{}, HeadX: hx},
		change{path: "a.ts", added: map[int]string{10: "get(`${u}/v1/orders`)"}, removed: map[int]string{15: "const orders = '/orders'"}}),
		"call added GET /v1/orders shop @a.ts:10")
}

func TestDeclares(t *testing.T) {
	for text, want := range map[string]bool{
		"  status String @default(\"new\")": true, "  @Column() status: string": true, "private String status;": true, "status = Column(String)": true, "public string status { get; set; }": true,
		"  @@index([status])": false, "  shop Shop @relation(fields: [status], references: [id])": false, "  total Int // no status": false, "  // status String": false, "  kind String @map(\"status\")": false,
	} {
		if declares(text, "status") != want {
			t.Errorf("declares(%q) != %v", text, want)
		}
	}
}

// A moved file is not changed code behind the endpoints that import it.
func TestPoints_RenamedImportIsNoChange(t *testing.T) {
	b, h := &side{}, &side{}
	key := ""
	for _, s := range []*side{b, h} {
		key = s.serves("GET /c", "c.ts", 1)
		s.edge("code:controller:d:c.ts", s.node("code:provider:d:lib.ts", "provider", "lib", "lib.ts"), "INJECTS", cite("c.ts", 1, "valid"))
	}
	x := &Crossings{In: []Crossing{{From: "shop", File: "s.ts", Line: 3, Key: key}}}
	check(t, pointsOf(b, h, PointInput{BaseX: x, HeadX: x}, change{path: "lib.ts", old: "old/lib.ts", status: "R"}))
}

// The schema moved: the other revision holds the model under the old path.
func TestPoints_RenamedSchema(t *testing.T) {
	b, h := &side{}, &side{}
	h.field("Order", "note", "String", "valid", 5)
	text := texts("db/schema.prisma", map[int]string{1: "model Order {"}, nil)
	check(t, pointsOf(b, h, PointInput{Text: text}, change{path: "schema.prisma", old: "db/schema.prisma", status: "R", added: map[int]string{5: "note String"}}),
		"field added Order.note @schema.prisma:5")
}

// A relation is no column: a new model does not count it among its fields.
func TestPoints_NewModelCountsItsColumns(t *testing.T) {
	b, h := &side{}, &side{}
	h.field("Order", "id", "Int", "valid", 2)
	h.field("Order", "lines", "Line[]", "valid", 3)
	h.field("Line", "id", "Int", "valid", 6)
	files, hunks := diffOf(change{path: "schema.prisma", status: "A", added: map[int]string{1: "model Order {", 5: "model Line {"}})
	ps := PointsOf(PointInput{Base: &b.Snapshot, Head: &h.Snapshot, Changed: files, Hunks: hunks})
	if len(ps) != 2 || ps[0].Count != 1 || ps[1].Count != 1 {
		t.Errorf("got %+v", ps)
	}
}

// A field without a line is looked for in the block of its own model: every
// model has an `id`, and the one this diff writes is the new model's.
func TestPoints_FieldWithoutALineBelongsToItsModel(t *testing.T) {
	b, h := &side{}, &side{}
	b.field("Order", "note", "String", "valid", 2)
	for _, m := range []string{"Order", "Refund"} {
		h.field(m, "id", "Int", "valid", 0)
	}
	h.field("Order", "note", "String", "valid", 2)
	h.field("Order", "paid", "Boolean", "valid", 0)
	head := map[int]string{1: "model Order {", 2: "  note String", 3: "  paid Boolean", 4: "}", 6: "model Refund {", 7: "  id Int", 8: "}"}
	text := texts("schema.prisma", map[int]string{1: "model Order {", 2: "  note String", 3: "}"}, head)
	check(t, pointsOf(b, h, PointInput{Text: text}, change{path: "schema.prisma", added: map[int]string{3: head[3], 6: head[6], 7: head[7], 8: head[8]}}),
		"model added Refund @schema.prisma:6", "field added Order.paid @schema.prisma:3")
}

func TestInBlock(t *testing.T) {
	for _, c := range []struct {
		text string
		n    int
		want bool
	}{
		{"model Order {\n  id Int\n}", 2, true},
		{"model Order {\n  a Int\n}\nmodel Refund {\n  id Int\n}", 5, false},
		{"public class Order\n{\n    // Refund\n\n    public int Id;", 5, true},
		{"class Order(Base):\n    a = 1\n\n    id = 2", 4, true},
		{"CREATE TABLE orders (\n  id int\n);", 2, false},
		{"class Order {\n  @Column({\n    type: 'int',\n  })\n  id: number", 5, true},
		{"class Order {\n  pay() {\n    id = 1", 3, false},
		{"id Int", 1, false},
		{"model Order {", 9, false},
	} {
		if got := inBlock(strings.Split(c.text, "\n"), c.n, "Order"); got != c.want {
			t.Errorf("line %d of %q: %v", c.n, c.text, got)
		}
	}
}

// A path's last word alone is any variable's name.
func TestPoints_RouteWithoutALineNeedsItsPath(t *testing.T) {
	b, h := &side{}, &side{}
	h.serves("GET /orders/items", "r.ts", 0)
	check(t, pointsOf(b, h, PointInput{}, change{path: "r.ts", added: map[int]string{4: "const items = []"}}))
	check(t, pointsOf(b, h, PointInput{}, change{path: "r.ts", added: map[int]string{4: "const items = []", 9: "r.get('/orders/items')"}}),
		"endpoint added GET /orders/items @r.ts:9")
}

func TestHasWord(t *testing.T) {
	for _, c := range []struct {
		text, word string
		want       bool
	}{{"model Ad {", "Ad", true}, {"model AdTag {", "Ad", false}, {"adTag Ad", "Ad", true}, {"x", "", false}, {"get('/a/:id')", "a", true}, {"emit('order.paid')", "order.paid", true}} {
		if got := hasWord(c.text, c.word); got != c.want {
			t.Errorf("hasWord(%q, %q) = %v", c.text, c.word, got)
		}
	}
}
