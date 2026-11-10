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
