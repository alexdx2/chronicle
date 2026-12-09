package graph

import (
	"encoding/json"
	"testing"
)

func TestCleanModelFacts_MountKeepsBothTargetsAndStringLine(t *testing.T) {
	in := `[{"kind":"mount","target":"/a","to":"b","line":"7","key":"K","bogus":1}]`
	out, dropped, err := CleanModelFacts(in, false)
	if err != nil || dropped != 0 {
		t.Fatalf("dropped=%d err=%v", dropped, err)
	}
	var facts []Fact
	if err := json.Unmarshal([]byte(out), &facts); err != nil || len(facts) != 1 {
		t.Fatalf("%s (%v)", out, err)
	}
	f := facts[0]
	if f.Kind != "mount" || f.Target != "/a" || f.To != "b" || f.Line != 7 || f.Key != "K" {
		t.Fatalf("fact = %+v", f)
	}
	// a line that is no number leaves the fact, without a line
	out, _, _ = CleanModelFacts(`[{"kind":"mount","target":"/a","line":"x"}]`, false)
	facts = nil
	_ = json.Unmarshal([]byte(out), &facts)
	if len(facts) != 1 || facts[0].Line != 0 {
		t.Fatalf("out = %s", out)
	}
}
