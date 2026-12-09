package scan

import (
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// W12d regression: a verified mount never applies a segment the engine already composes for the same child. The shape:
// a child file declares its own prefix (`new Quay({ prefix: "/zebs" })`) and the app mounts it inside a callback group
// (`.group("/v1", (v1) => v1.use(zebRoutes))`) under the app's own constructor prefix. The model states both mounts:
// one in the app file (target "/hub/v1", with a line) and one in the child file (target "/zebs", no line). The graph must
// hold each route once, composed as /hub/v1/zebs/..., never /hub/v1/v1/zebs/....

var w12dWords = []string{"Quay", "group", "use", "zebRoutes", "otherRoutes", "mkOther", "app"}

const w12dZebs = "import { h, h2 } from '../h'\n\nexport const zebRoutes = new Quay({ prefix: \"/zebs\" })\n  .get(\"/:id\", h)\n  .post(\"/\", h2)\n"

const w12dOther = "import { h } from '../h'\n\nexport const otherRoutes = new Quay({ prefix: \"/others\" })\n  .get(\"/:id\", h)\n"

const w12dIndex = "import { zebRoutes } from './routes/zebs'\nimport { otherRoutes } from './routes/others'\n\n" +
	"const app = new Quay({ prefix: \"/hub\" })\n  .group(\"/v1\", (v1) => v1.use(zebRoutes).use(otherRoutes));\n\napp.listen(80)\n"

func w12dFiles() map[string]string {
	return map[string]string{"index.ts": w12dIndex, "routes/zebs.ts": w12dZebs, "routes/others.ts": w12dOther}
}

func w12dClaims(zebMountLine int) map[string][]graph.Fact {
	return map[string][]graph.Fact{
		"index.ts":         {mount("/hub/v1", "zebRoutes", 5)},
		"routes/zebs.ts":   {mount("/zebs", "zebRoutes", zebMountLine), claim("GET", "/:id", 4), claim("POST", "/", 5)},
		"routes/others.ts": {claim("GET", "/:id", 4)},
	}
}

func TestW12dMountedPrefixIsAppliedOnce(t *testing.T) {
	want := []string{"GET /hub/v1/zebs/:id", "POST /hub/v1/zebs", "GET /hub/v1/others/:id"}
	// no model mount facts at all: the engine's own composition
	w11(t, w12dWords, w12dFiles(), map[string][]graph.Fact{"routes/zebs.ts": {claim("GET", "/:id", 4), claim("POST", "/", 5)},
		"routes/others.ts": {claim("GET", "/:id", 4)}}, want, nil)
	// the model's mount facts (the child's own one with no line, then with its line): the endpoint set is the same,
	// the group's segment is not applied a second time, nothing is filled and nothing conflicts
	for _, line := range []int{0, 3} {
		w11(t, w12dWords, w12dFiles(), w12dClaims(line), want, map[string]int{
			"W11-MOUNT-PREFIX-FILLED": 0, "W11-MOUNT-CONFLICT": 0, "W11-MOUNT-CONFIRMED": 2})
	}
	// only the app's mount fact
	only := w12dClaims(0)
	only["routes/zebs.ts"] = only["routes/zebs.ts"][1:]
	w11(t, w12dWords, w12dFiles(), only, want, map[string]int{"W11-MOUNT-PREFIX-FILLED": 0, "W11-MOUNT-CONFIRMED": 1})
	// negative twin: the model states another path than the code composes; nothing is applied
	other := w12dClaims(0)
	other["index.ts"] = []graph.Fact{mount("/hub/v2", "zebRoutes", 5)}
	w11(t, w12dWords, w12dFiles(), other, want, map[string]int{"W11-MOUNT-PREFIX-FILLED": 0, "W11-MOUNT-VERIFIED": 0})
}
