package extract

import (
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/alexdx2/chronicle-core/truth"
)

func httpFactsOf(t *testing.T, files map[string]string) []string {
	t.Helper()
	m := fstest.MapFS{}
	for p, c := range files {
		m[p] = &fstest.MapFile{Data: []byte(c)}
	}
	rep, err := Extract(m)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range rep.Facts {
		if f.Class == truth.ClassHTTP {
			out = append(out, f.Key+" "+f.Primary.File+":"+strconv.Itoa(f.Primary.Line)+" ["+strings.Join(f.Sources, ",")+"]")
		}
	}
	sort.Strings(out)
	return out
}

const htmlPage = `<!doctype html>
<html>
<head>
<script src="https://cdn.example.com/lib.js"></script>
<script type="application/json">{"api": "fetch('https://json.example.com/x')"}</script>
</head>
<body>
<p>fetch('https://text.example.com/in-markup')</p>
<script>
  // fetch('https://commented.example.com/x')
  document.querySelector('form').addEventListener('submit', function () {
    fetch('https://auto.okeep.io/api/contact', { method: 'POST' });
  });
</script>
<script type="module">const r = await fetch("https://mod.example.com/ping");</script>
<script>
  const apiBaseUrl = window.CONFIG.url;
  fetch(` + "`${apiBaseUrl}/orders`" + `);
</script>
</body>
</html>
`

// The JavaScript HTTP-call rules read the inline <script> blocks of an HTML
// page, with the page's own line numbers, and nothing else of the page.
func TestHTMLInlineScriptHTTPCalls(t *testing.T) {
	got := httpFactsOf(t, map[string]string{"site/pl/index.html": htmlPage})
	want := []string{
		"auto.okeep.io site/pl/index.html:12 [fetch.literal]",
		"mod.example.com site/pl/index.html:15 [fetch.literal]",
		"var:apiBaseUrl site/pl/index.html:18 [fetch.template]",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// absence is part of the claim: markup text, comments, JSON and src
	// scripts gave nothing (the three hosts above are the only facts), and the
	// same page without the inline scripts gives none.
	bare := strings.ReplaceAll(htmlPage, "<script", "<scrip")
	if got := httpFactsOf(t, map[string]string{"site/pl/index.html": bare}); len(got) != 0 {
		t.Errorf("without script tags: %v", got)
	}
}

// A JavaScript file is still read the way it was.
func TestHTMLInlineScriptsLeaveJSFilesAlone(t *testing.T) {
	got := httpFactsOf(t, map[string]string{"site/app.js": "const x = 1;\nfetch('https://auto.okeep.io/api/contact');\n"})
	if len(got) != 1 || got[0] != "auto.okeep.io site/app.js:2 [fetch.literal]" {
		t.Errorf("got %v", got)
	}
}

// A test page is not read, like any other test file.
func TestHTMLInlineScriptsSkipTestPaths(t *testing.T) {
	got := httpFactsOf(t, map[string]string{"site/__tests__/index.html": htmlPage})
	if len(got) != 0 {
		t.Errorf("test page gave %v", got)
	}
}

// Round 4d: forms the first reading dropped or invented.
func TestHTMLInlineScriptForms(t *testing.T) {
	cases := []struct {
		name, html string
		want       []string
	}{
		{"data-src is not src", `<script data-src="foo">fetch('https://data-src.example.com/x')</script>`,
			[]string{"data-src.example.com site/p.html:1 [fetch.literal]"}},
		{"src stays external", `<script src="foo.js">fetch('https://never.example.com/x')</script>`, nil},
		{"two scripts on one line", `<script>fetch('https://first.example.com/a')</script><script>fetch('https://second.example.com/b')</script>`,
			[]string{"first.example.com site/p.html:1 [fetch.literal]", "second.example.com site/p.html:1 [fetch.literal]"}},
		{"html comment", "<!-- <script>fetch('https://commented.example.com/x')</script> -->\n<script>fetch('https://live.example.com/x')</script>",
			[]string{"live.example.com site/p.html:2 [fetch.literal]"}},
		{"legacy comment inside a script", "<script><!--\nfetch('https://hidden.example.com/x')\n//--></script>",
			[]string{"hidden.example.com site/p.html:2 [fetch.literal]"}},
		{"type with parameters", `<script type="text/javascript; charset=utf-8">fetch('https://charset.example.com/x')</script>`,
			[]string{"charset.example.com site/p.html:1 [fetch.literal]"}},
		{"json type with parameters is not code", `<script type="application/json; charset=utf-8">fetch('https://json.example.com/x')</script>`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := httpFactsOf(t, map[string]string{"site/p.html": c.html})
			if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}
