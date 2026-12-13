package graph

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestVocabularyGaps(t *testing.T) {
	l := NewLedger()
	d := Disposition{Code: CodeCallNoSink, Kind: "http_call", File: "a.TS", Outcome: OutcomeDropped, Raw: json.RawMessage(`{"secret":1}`)}
	for i := 1; i <= 35; i++ {
		d.Line = i
		l.Add(d)
		l.Add(d)
	}
	d.File = "b.ts"
	l.Add(d)
	d.Outcome = OutcomeKept
	l.Add(d)
	d.Code = CodeRouteNoSite
	l.Add(d)
	d.Outcome = OutcomeDropped
	l.Add(d)
	d.Code = CodeCleanRejected
	l.Add(d)
	got := VocabularyGaps(l.Rows(), 2)
	if got.Overflow != 2 || len(got.Groups) != 2 {
		t.Fatal(got)
	}
	g := got.Groups[0]
	if g.Code != CodeCallNoSink || g.Extension != ".ts" || g.Count != 36 || g.Files != 2 || len(g.Samples) != 30 || got.Groups[1].Count != 1 {
		t.Fatal(got)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "secret") {
		t.Fatal("raw claim leaked")
	}
}
