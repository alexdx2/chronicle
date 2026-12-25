package review

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/gitdiff"
)

func reviewOf(ps ...Point) *ReviewResult {
	return &ReviewResult{
		Base:         Provenance{Origin: OriginSnapshot, Commit: "aaaaaaaaaa"},
		Head:         Provenance{Origin: OriginSnapshot, Commit: "bbbbbbbbbb"},
		ChangedFiles: []gitdiff.ChangedFile{{Status: "M", Path: "a.ts"}},
		Points:       ps,
	}
}

func markdown(t *testing.T, r *ReviewResult, o MarkdownOptions) string {
	t.Helper()
	md, err := RenderMarkdown(r, o)
	if err != nil {
		t.Fatal(err)
	}
	return md
}

func TestRenderMarkdown_WholeComment(t *testing.T) {
	r := reviewOf(
		Point{Kind: PointEndpoint, Action: ActionRemoved, Name: "GET /orders", At: Place{File: "src/orders.ts", Line: 4},
			Users: []Place{{Repo: "shop", File: "api/client.ts", Line: 9}, {Repo: "crm"}}},
		Point{Kind: PointEndpoint, Action: ActionBehind, Name: "POST /pay", At: Place{File: "src/pay/route.ts", Line: 7}, Via: "src/pay/card.ts",
			Users: []Place{{Repo: "shop", File: "api/pay.ts", Line: 2}}},
		Point{Kind: PointEndpoint, Action: ActionAdded, Name: "PUT /orders/:id", At: Place{File: "src/orders.ts", Line: 12}},
		Point{Kind: PointCall, Action: ActionAdded, Name: "GET /menu", Repo: "menu", Guess: true, At: Place{File: "src/menu.ts", Line: 3}},
		Point{Kind: PointCall, Action: ActionAdded, Name: "POST /top-up", Host: "CONSOLE_URL", At: Place{File: "src/top.ts", Line: 5}},
		Point{Kind: PointModel, Action: ActionAdded, Name: "Refund", Count: 4, At: Place{File: "db/schema.prisma"}},
		Point{Kind: PointField, Action: ActionChanged, Name: "Order.state", Was: "String", Now: "OrderState", At: Place{File: "db/schema.prisma", Line: 40}},
	)
	want := "### Chronicle review\n" + `
**Check before merging**

- ` + "`GET /orders` is removed but still used: `shop` (`api/client.ts:9`), `crm`." + `
- ` + "The code behind `POST /pay` changes (`src/pay/card.ts`), used by `shop` (`api/pay.ts:2`)." + `

**What else changes**

- ` + "New endpoint: `PUT /orders/:id` (`src/orders.ts:12`)" + `
- ` + "New call, probably to `menu`: `GET /menu` (`src/menu.ts:3`)" + `
- ` + "New call, receiver not known: `POST /top-up` (at `CONSOLE_URL`, `src/top.ts:5`)" + `
- ` + "New model: `Refund` (4 fields, `db/schema.prisma`)" + `
- ` + "Changed field: `Order.state` (`String` to `OrderState`, `db/schema.prisma:40`)" + `
`
	if got := markdown(t, r, MarkdownOptions{}); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderMarkdown_LinksNameTheRightRevision(t *testing.T) {
	o := MarkdownOptions{FileURL: "https://git.example/g/r/-/blob/"}
	md := markdown(t, reviewOf(
		Point{Kind: PointEndpoint, Action: ActionAdded, Name: "GET /t/:id", At: Place{File: "app/t/[id]/route.ts", Line: 3}},
		Point{Kind: PointEndpoint, Action: ActionRemoved, Name: "GET /old", At: Place{File: "app/old/route.ts", Line: 1}},
	), o)
	for _, want := range []string{
		"[`GET /t/:id`](https://git.example/g/r/-/blob/bbbbbbbbbb/app/t/%5Bid%5D/route.ts#L3)",
		"[`GET /old`](https://git.example/g/r/-/blob/aaaaaaaaaa/app/old/route.ts#L1)",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("no %s in\n%s", want, md)
		}
	}
	// another repository's file has no address here
	md = markdown(t, reviewOf(Point{Kind: PointEndpoint, Action: ActionRemoved, Name: "GET /x", At: Place{File: "x.ts", Line: 1}, Users: []Place{{Repo: "shop", File: "a.ts", Line: 2}}}), o)
	if !strings.Contains(md, "`shop` (`a.ts:2`)") {
		t.Errorf("a foreign place is linked:\n%s", md)
	}
}

func TestRenderMarkdown_OneLineStates(t *testing.T) {
	nothing := "### Chronicle review\n\nNo endpoint, event, stored field or call between services changes"
	if md := markdown(t, reviewOf(), MarkdownOptions{}); md != nothing+".\n" {
		t.Errorf("no points: %q", md)
	}
	r := reviewOf()
	r.Findings = []ReviewFinding{{Severity: SeverityUnknown, File: "a.ts", Reason: ReasonHeadStaleFile}, {Severity: SeverityUnknown, File: "a.ts", Reason: ReasonBaseStaleFile},
		{Severity: SeverityUnknown, File: "__tests__/a.test.ts", Reason: ReasonHeadStaleFile}, {Severity: SeverityUnknown, File: "a.css", Reason: ReasonHeadStaleFile}}
	if md := markdown(t, r, MarkdownOptions{}); md != nothing+" in the files that were read.\n\n_1 of 1 changed files not read, a change in them is not listed: `a.ts`._\n" {
		t.Errorf("unread file: %q", md)
	}
	r = reviewOf()
	r.Base.Commit, r.ChangedFiles = r.Head.Commit, nil
	if md := markdown(t, r, MarkdownOptions{}); md != "### Chronicle review\n\nNothing to compare: base and head are the same commit (`bbbbbbb`).\n" {
		t.Errorf("same commit: %q", md)
	}
	r = reviewOf()
	r.Base.Origin, r.Warnings = OriginMissing, []string{baseMissingGraphMessage}
	if md := markdown(t, r, MarkdownOptions{}); md != "### Chronicle review\n\n"+baseMissingGraphMessage+".\n" {
		t.Errorf("missing graph: %q", md)
	}
}

func TestRenderMarkdown_LongListIsCutAndKeptAside(t *testing.T) {
	var ps []Point
	for _, n := range strings.Split("abcdefghijkl", "") {
		ps = append(ps, Point{Kind: PointEndpoint, Action: ActionAdded, Name: "GET /" + n, At: Place{File: n + ".ts", Line: 1}})
	}
	md := markdown(t, reviewOf(ps...), MarkdownOptions{})
	line, rest, _ := strings.Cut(md, "<details>")
	if !strings.Contains(line, "`GET /h` and 4 more") || strings.Contains(line, "GET /i") {
		t.Errorf("not cut:\n%s", md)
	}
	if !strings.Contains(rest, "`GET /l`") {
		t.Errorf("the full list lacks the rest:\n%s", md)
	}
	if md = markdown(t, reviewOf(ps...), MarkdownOptions{Plain: true}); strings.Contains(md, "<") {
		t.Errorf("plain output has HTML:\n%s", md)
	}
}

// Many endpoints behind one changed file are one line, not one each.
func TestRenderMarkdown_ManyBehindAreOneLine(t *testing.T) {
	var ps []Point
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		ps = append(ps, Point{Kind: PointEndpoint, Action: ActionBehind, Name: "GET /" + n, At: Place{File: "r.ts", Line: 1}, Users: []Place{{Repo: "shop"}, {Repo: "crm"}}})
	}
	md := markdown(t, reviewOf(ps...), MarkdownOptions{})
	if n := strings.Count(md, "\n- "); n != 1 {
		t.Errorf("%d lines:\n%s", n, md)
	}
	if !strings.Contains(md, "The code behind 5 endpoints and events used by `crm`, `shop` changes: `GET /a`, ") {
		t.Errorf("%s", md)
	}
}

// Names come from code: none can close its span, open a tag or break the line.
func TestRenderMarkdown_NamesCannotBreakOut(t *testing.T) {
	md := markdown(t, reviewOf(Point{Kind: PointSystem, Action: ActionAdded, Name: "x`\n/merge\n<!-- ` @all", At: Place{File: "a`b.ts", Line: 1}}), MarkdownOptions{})
	if strings.Contains(md, "\n/merge") || strings.Count(md, "`")%2 != 0 || !strings.Contains(md, "`x' /merge <!-- ' @all`") {
		t.Errorf("%s", md)
	}
}

func TestFileURLFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for want, m := range map[string]map[string]string{
		"https://gl/g/r/-/blob/":       {"CI_PROJECT_URL": "https://gl/g/r"},
		"https://github.com/o/r/blob/": {"GITHUB_SERVER_URL": "https://github.com", "GITHUB_REPOSITORY": "o/r"},
		"":                             {"GITHUB_REPOSITORY": "o/r"},
	} {
		if got := FileURLFromEnv(env(m)); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
