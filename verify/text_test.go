package verify

import (
	"encoding/json"
	"testing"
)

func verifyText(t *testing.T, content, substring string) *Result {
	t.Helper()
	raw, _ := json.Marshal(TextAssertion{Substring: substring})
	r, err := (&TextVerifier{}).Verify([]byte(content), raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestTextContains_TokenBounded(t *testing.T) {
	cases := []struct {
		name, content, sub, want string
	}{
		{"exact quoted", "const T = 'battle-results';\n", "battle-results", "valid"},
		{"longer topic must not match", "const T = 'battle-results-v2';\n", "battle-results", "missing"},
		{"longer prefix must not match", "const T = 'old-battle-results';\n", "battle-results", "missing"},
		{"underscore suffix", "x = battle_results_x\n", "battle_results", "missing"},
		{"dotted identifier ok", "bus.publish('battle-result.event')\n", "battle-result.event", "valid"},
		{"route piecewise still matches", "@Controller('arena')\n@Post('attack')\n", "/arena/attack", "valid"},
		{"route literal", "app.post('/arena/attack', h)\n", "/arena/attack", "valid"},
		{"dotted not prefix of longer dotted", "publish('arena.scores.v2')\n", "arena.scores", "missing"},
		{"dotted not suffix of longer dotted", "publish('x.arena.scores')\n", "arena.scores", "missing"},
		{"dotted quoted", "publish(\"arena.scores\")\n", "arena.scores", "valid"},
		{"dotted before comma", "topics: arena.scores, other\n", "arena.scores", "valid"},
		{"dotted at sentence end", "see arena.scores.\n", "arena.scores", "valid"},
		{"undotted inside accessor path", "await prisma.user.findMany()\n", "user", "valid"},
		{"two lines, only one bounded", "a = 'battle-results-v2'\nb = 'battle-results'\n", "battle-results", "valid"},
	}
	for _, c := range cases {
		if got := verifyText(t, c.content, c.sub).Status; got != c.want {
			t.Errorf("%s: status = %q, want %q", c.name, got, c.want)
		}
	}
}

// A claim that cites a line on which its text stands is located there, whatever earlier line holds the text or
// a segment of it (two calls of a file write one path; a route above them declares it).
func TestTextVerifier_CitedLineThatHoldsTheTextIsTheLocator(t *testing.T) {
	src := "route('/readyz')\nprobe(RESERVATIONS, '/readyz')\nprobe(BILLING, '/readyz')\n"
	v := &TextVerifier{}
	// context "fetch" stands on no line: the text is found piecewise, at the first line that holds its segment
	r, err := v.Verify([]byte(src), []byte(`{"substring":"/readyz","context":"fetch","line":3}`), nil)
	if err != nil || r.Status != "valid" || r.NewLocator == nil || r.NewLocator.LineStart != 3 {
		t.Fatalf("cited line 3 holds the text: %+v %v", r, err)
	}
	// a cited line that does not hold the text is no locator
	r, _ = v.Verify([]byte(src), []byte(`{"substring":"/readyz","context":"fetch","line":4}`), nil)
	if r.NewLocator == nil || r.NewLocator.LineStart != 1 {
		t.Fatalf("line 4 holds nothing, the verifier's own line stands: %+v", r)
	}
	// no cited line: as before
	r, _ = v.Verify([]byte(src), []byte(`{"substring":"/readyz","context":"fetch"}`), nil)
	if r.NewLocator == nil || r.NewLocator.LineStart != 1 {
		t.Fatalf("no cited line: %+v", r)
	}
	// several exact matches stay ambiguous, cited or not
	r, _ = v.Verify([]byte(src), []byte(`{"substring":"/readyz","line":3}`), nil)
	if r.Status != "ambiguous" {
		t.Fatalf("status must not change: %+v", r)
	}
}
