package graph

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestCleanModelFacts_StripsOrigin(t *testing.T) {
	out, dropped, err := CleanModelFacts(`[{"kind":"injects","to":"X","origin":"ast"}]`, false)
	if err != nil || dropped != 0 {
		t.Fatalf("err=%v dropped=%d", err, dropped)
	}
	if strings.Contains(out, "origin") || !strings.Contains(out, `"to":"X"`) {
		t.Errorf("out = %s", out)
	}
}

func TestCleanModelFacts_DropsUnknownKinds(t *testing.T) {
	in := `[{"kind":"model_field"},{"kind":"declares_channel"},{"kind":"publishes_package"},{"kind":"teleports"},{"kind":"import","to":"a"}]`
	out, dropped, err := CleanModelFacts(in, false)
	if err != nil || dropped != 4 {
		t.Fatalf("err=%v dropped=%d", err, dropped)
	}
	if !strings.Contains(out, `"import"`) || strings.Contains(out, "teleports") {
		t.Errorf("out = %s", out)
	}
}

func TestCleanModelFacts_FlowArtifactKeepsFlow(t *testing.T) {
	in := `[{"kind":"flow","name":"f"}]`
	out, dropped, _ := CleanModelFacts(in, true)
	if dropped != 0 || !strings.Contains(out, `"flow"`) {
		t.Errorf("allowFlow: out=%s dropped=%d", out, dropped)
	}
	out, dropped, _ = CleanModelFacts(in, false)
	if dropped != 1 || strings.Contains(out, "flow") {
		t.Errorf("!allowFlow: out=%s dropped=%d", out, dropped)
	}
}

func TestCleanModelFacts_TooMany(t *testing.T) {
	facts := make([]string, 401)
	for i := range facts {
		facts[i] = fmt.Sprintf(`{"kind":"import","to":"m%d"}`, i)
	}
	_, _, err := CleanModelFacts("["+strings.Join(facts, ",")+"]", false)
	if !errors.Is(err, ErrTooManyFacts) {
		t.Errorf("err = %v", err)
	}
}

func TestCleanModelFacts_StripsOriginAnyCase(t *testing.T) {
	out, dropped, err := CleanModelFacts(`[{"kind":"injects","to":"X","Origin":"ast"},{"kind":"injects","to":"Y","ORIGIN":"ast"}]`, false)
	if err != nil || dropped != 0 {
		t.Fatalf("err=%v dropped=%d", err, dropped)
	}
	if strings.Contains(strings.ToLower(out), "origin") {
		t.Errorf("out = %s", out)
	}
}

func TestCleanModelFacts_KindKeyAnyCase(t *testing.T) {
	out, dropped, _ := CleanModelFacts(`[{"Kind":"endpoint","path":"/a"}]`, false)
	if dropped != 0 || !strings.Contains(out, `"kind":"endpoint"`) || strings.Contains(out, `"Kind"`) {
		t.Errorf("out=%s dropped=%d", out, dropped)
	}
}

func TestCleanModelFacts_KeepsResolverAliasKinds(t *testing.T) {
	for alias := range factKindAliases {
		in := `[{"kind":"` + alias + `","to":"X"}]`
		out, dropped, _ := CleanModelFacts(in, false)
		if dropped != 0 || !strings.Contains(out, alias) {
			t.Errorf("alias %q: out=%s dropped=%d", alias, out, dropped)
		}
	}
}

func TestCleanModelFacts_NestedWrapperIsFlat(t *testing.T) {
	in := `[{"candidate_id":"c1","decision":"accept","fact":{"kind":"injects","from":"A","to":"Ghost","fact":{"kind":"injects","from":"A","to":"Ghost","origin":"ast"}}}]`
	out, dropped, err := CleanModelFacts(in, false)
	if err != nil || dropped != 0 {
		t.Fatalf("err=%v dropped=%d", err, dropped)
	}
	low := strings.ToLower(out)
	if strings.Contains(low, "origin") || strings.Contains(low, `"fact"`) || strings.Contains(low, "decision") {
		t.Errorf("out not flat: %s", out)
	}
	if !strings.Contains(out, `"to":"Ghost"`) {
		t.Errorf("out = %s", out)
	}
}

func TestCleanModelFacts_WrapperBeyondBoundIsDropped(t *testing.T) {
	in := `{"kind":"injects","to":"X","origin":"ast"}`
	for i := 0; i < maxFactWrapperDepth+2; i++ {
		in = `{"candidate_id":"c","fact":` + in + `}`
	}
	out, dropped, err := CleanModelFacts("["+in+"]", false)
	if err != nil || dropped != 1 || strings.Contains(out, "origin") {
		t.Errorf("out=%s dropped=%d err=%v", out, dropped, err)
	}
}

func TestCleanModelFacts_ObjectFormIsExpandedAndFlat(t *testing.T) {
	in := `{"candidate_decisions":[{"candidate_id":"c1","decision":"accept","fact":{"kind":"injects","to":"A","origin":"ast"}}],"additional_facts":[{"kind":"injects","to":"B","origin":"ast"}]}`
	out, dropped, err := CleanModelFacts(in, false)
	if err != nil || dropped != 0 {
		t.Fatalf("err=%v dropped=%d", err, dropped)
	}
	if !strings.HasPrefix(out, "[") || strings.Contains(out, "origin") || strings.Contains(out, "additional_facts") {
		t.Errorf("out = %s", out)
	}
	if strings.Count(out, `"kind":"injects"`) != 2 {
		t.Errorf("out = %s", out)
	}
}

func TestCleanModelFacts_ObjectFormCapped(t *testing.T) {
	facts := make([]string, 401)
	for i := range facts {
		facts[i] = fmt.Sprintf(`{"kind":"import","to":"m%d"}`, i)
	}
	_, _, err := CleanModelFacts(`{"candidate_decisions":[],"additional_facts":[`+strings.Join(facts, ",")+`]}`, false)
	if !errors.Is(err, ErrTooManyFacts) {
		t.Errorf("err = %v", err)
	}
}

func TestCleanModelFacts_NotFactsIsAnError(t *testing.T) {
	for _, in := range []string{`42`, `"x"`, `{"foo":1}`, `true`} {
		if _, _, err := CleanModelFacts(in, false); !errors.Is(err, ErrNotFacts) {
			t.Errorf("%s: err = %v", in, err)
		}
	}
	if out, _, err := CleanModelFacts(`{"candidate_decisions":[],"additional_facts":[]}`, false); err != nil || out != "[]" && out != "null" {
		t.Errorf("empty structured: out=%q err=%v", out, err)
	}
}
