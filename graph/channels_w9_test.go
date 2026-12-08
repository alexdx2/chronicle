package graph

import "testing"

// H2: a channel claim needs a call that reaches a value from outside the repository.
func TestChannelsW9_PositiveEvidence(t *testing.T) {
	judge := func(t *testing.T, files map[string]string, file, name string) string {
		t.Helper()
		g, _ := sitesOf(t, files, file)
		code, _ := g.channelPositive(file, name)
		return code
	}
	eachLexicon3(t, []string{"drop", "emit"}, func(t *testing.T) {
		// a status value in a DTO keyword argument
		if got := judge(t, map[string]string{
			"app/dto.py": "class ShipDto:\n    pass\n",
			"app/a.py":   "from app.dto import ShipDto\nx = ShipDto(status=\"shipped_ok\")\n",
		}, "app/a.py", "shipped_ok"); got != CodeChNoSite {
			t.Errorf("dto kwarg: %q", got)
		}
		// a function-name fragment
		if got := judge(t, map[string]string{"app/b.py": "def on_order_created(x):\n    pass\n"}, "app/b.py", "order_created"); got != CodeChannelExpr {
			t.Errorf("fragment: %q", got)
		}
		// a runtime builtin emitter handed to no imported call
		if got := judge(t, map[string]string{"a.ts": "const bus = new Emitter();\nbus.emit(\"alpha\");\n"}, "a.ts", "alpha"); got != CodeChRepoReceiver {
			t.Errorf("builtin receiver: %q", got)
		}
		// a channel from an imported factory
		if got := judge(t, map[string]string{"app/c.py": "import pika\nch = pika.connect().channel()\nKEY = \"orders.created\"\nch.drop(EX, KEY, msg)\n"}, "app/c.py", "orders.created"); got != "" {
			t.Errorf("imported factory: %q", got)
		}
		// a consumer in a method nothing calls
		if got := judge(t, map[string]string{"app/d.py": "import pika\nclass W:\n    def run(self):\n        ch = pika.connect()\n        ch.subscribe(\"orders.q\")\n"}, "app/d.py", "orders.q"); got != CodeChUnreached {
			t.Errorf("uncalled method: %q", got)
		}
		// the same method called
		if got := judge(t, map[string]string{"app/e.py": "import pika\nclass W:\n    def run(self):\n        ch = pika.connect()\n        ch.subscribe(\"orders.q\")\n\nW().run()\n"}, "app/e.py", "orders.q"); got != "" {
			t.Errorf("called method: %q", got)
		}
	})
}

// W10 D5: a channel call inside a type the entry points never reach is dropped (W9-CH-UNREACHED); the same call
// in a referenced one stays.
func TestChannelsW10_CallInAnUnreferencedFunction(t *testing.T) {
	eachLexicon3(t, []string{"drop"}, func(t *testing.T) {
		files := map[string]string{"app/c.py": "import pika\nch = pika.connect().channel()\n\nclass Old(Base):\n    def go(self):\n        ch.drop(EX, \"orders.created\", msg)\n"}
		g, _ := sitesOf(t, files, "app/c.py")
		if code, _ := g.channelPositive("app/c.py", "orders.created"); code != "" {
			t.Fatalf("a call at the top level of a module stays: %q", code)
		}
		g.domainConfig.RouteReach = &RouteReach{Files: map[string]bool{"app/c.py": true},
			Spans: map[string][]ReachSpan{"app/c.py": {{Lo: 4, Hi: 6, Name: "Old", Kind: "type"}}}}
		if code, _ := g.channelPositive("app/c.py", "orders.created"); code != CodeChUnreached {
			t.Errorf("a call in an unreferenced type: %q", code)
		}
	})
}
