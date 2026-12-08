package graph

import "testing"

// Review of W9 1.6: the dead-use rule follows the name the address is assigned to, through the locals derived
// from it and across files; an unrelated name on the line (`self`) decides nothing.
func deadUseClaim(t *testing.T, files map[string]string, file string, line int, target string) ([]Fact, *Graph) {
	t.Helper()
	g, _ := sitesOf(t, files, file)
	g.ledger = NewLedger()
	fs := g.callSites(file)
	got := g.matchClaims(file, fs, g.allSites(file), []Fact{{Kind: "http_call", Line: line, Target: target, Method: "GET", Origin: "model"}})
	return got, g
}

func TestCallsW9Review_DeadUseFollowsTheAssignedName(t *testing.T) {
	eachLexicon3(t, []string{"print", "fetchQuote"}, func(t *testing.T) {
		// the address is built at line 7, used live through a local derived from it; a dead branch only prints `self`
		live := "import requests\n\nENABLED = False\n\nclass Client:\n    def __init__(self):\n        self.base_url = \"https://pricing.acme.io\"\n\n    def quote(self, id):\n        url = f\"{self.base_url}/v1/quotes/{id}\"\n        return requests.get(url)\n\n    def debug(self):\n        if not ENABLED:\n            return\n        print(self)\n"
		if _, g := deadUseClaim(t, map[string]string{"app/c.py": live}, "app/c.py", 7, "https://pricing.acme.io"); ledgerCount(g, CodeCallDeadUse) != 0 {
			t.Errorf("a live address was judged dead: %+v", g.ledger.Rows())
		}
		// every use of the held name is dead
		dead := "import requests\n\nENABLED = False\n\nclass Client:\n    def __init__(self):\n        self.base_url = \"https://pricing.acme.io\"\n\n    def quote(self, id):\n        if not ENABLED:\n            return\n        return requests.get(self.base_url)\n"
		if got, g := deadUseClaim(t, map[string]string{"app/c.py": dead}, "app/c.py", 7, "https://pricing.acme.io"); len(got) != 0 || ledgerCount(g, CodeCallDeadUse) != 1 {
			t.Errorf("a dead address stays: %+v rows=%+v", got, g.ledger.Rows())
		}
		// the same, but another file of the repository reads the name
		other := "from app.c import Client\n\ndef go(c):\n    return Client().base_url\n"
		if _, g := deadUseClaim(t, map[string]string{"app/c.py": dead, "app/d.py": other}, "app/c.py", 7, "https://pricing.acme.io"); ledgerCount(g, CodeCallDeadUse) != 0 {
			t.Errorf("an address a file that imports this one reads was judged dead: %+v", g.ledger.Rows())
		}
		// a file that does not import this one and spells the same word reads something else
		unrelated := "def go(c):\n    return c.base_url\n"
		if got, g := deadUseClaim(t, map[string]string{"app/c.py": dead, "app/e.py": unrelated}, "app/c.py", 7, "https://pricing.acme.io"); len(got) != 0 || ledgerCount(g, CodeCallDeadUse) != 1 {
			t.Errorf("an unrelated spelling kept a dead address: %+v rows=%+v", got, g.ledger.Rows())
		}
	})
}
