package graph

import (
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// The cited line must hold the cited text. In another case it counts only as
// one identifier the code writes on that line: a comment or a string literal
// that holds the word is prose, and a phrase or a part of a word is not the
// thing the row names.
func TestLineHolds_CaseCountsOnlyForAnIdentifierOfTheCode(t *testing.T) {
	src := "import { prisma } from './db'\n" + // 1
		"const rows = await prisma.stepSetting.findMany({ where: { projectId } })\n" + // 2
		"/** The ladder's words with the project's own customer word. */\n" + // 3
		"const label = 'customer'\n" + // 4
		"router.get('/orders', list)\n" + // 5
		"const n = prisma.stepGroup.count() // StepSetting is read above\n" + // 6
		"export const Customer = 1\n" // 7
	code := func() *lexis.File { return lexis.ScanLex("src/top.ts", []byte(src), nil) }
	cases := []struct {
		name, sub string
		line      int
		want      bool
	}{
		{"verbatim", "prisma.stepSetting", 2, true},
		{"identifier of the code in another case", "StepSetting", 2, true},
		{"word of a comment", "Customer", 3, false},
		{"word of a string literal", "Customer", 4, false},
		{"phrase in another case", "GET /orders", 5, false},
		{"part of an identifier", "Step", 2, false},
		{"another identifier on the line, the word only in its comment", "stepsetting", 6, false},
		{"verbatim in a comment still counts as verbatim", "StepSetting", 6, true},
		{"other line", "StepSetting", 1, false},
		{"identifier in the same case elsewhere on the line", "customer", 7, true},
	}
	for _, c := range cases {
		a := `{"substring":` + quote(c.sub) + `}`
		if got := lineHolds([]byte(src), c.line, a, code); got != c.want {
			t.Errorf("%s: lineHolds(%q, line %d) = %v, want %v", c.name, c.sub, c.line, got, c.want)
		}
	}
}

func quote(s string) string { return `"` + s + `"` }
