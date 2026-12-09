package scan

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// W12e (BRIEF-W12e E1..E4). Invented names, invented extensions; every case runs under the shipped lexicon,
// lexicon.Stripped and lexicon.Poisoned, and asserts the endpoint set.

var w12eWords = append([]string{"NewGroup", "zeb_router", "zebRoutes", "attach", "Settings", "settings",
	"cfg", "scope", "register", "attach_all", "basePath", "api_prefix", "apiRoot", "apiVersion", "lookup", "mount_all", "tray"}, w12Words...)

// E1: a mount fact on the child's own declaration is applied once (the engine composes the own prefix itself)
func TestW12eE1OwnPrefixIsNotAppliedTwice(t *testing.T) {
	zebs := "from quay import Quay\n\nzeb_router = Quay(prefix=\"/hub/v1/zebs\")\n\n\n@zeb_router.get(\"/\")\ndef list_zebs():\n    return 1\n"
	want := []string{"GET /hub/v1/zebs"}
	for name, app := range map[string]string{
		"unnamed": "app = Quay()\n",                                                        // nothing of the code mounts the child
		"attach":  "from zebs import zeb_router\n\napp = Quay()\napp.attach(zeb_router)\n", // another statement mounts it
	} {
		files := map[string]string{"src/zebs.py": zebs, "src/main.py": app}
		for _, line := range []int{3, 0} {
			t.Run(name, func(t *testing.T) {
				w11(t, w12eWords, files, map[string][]graph.Fact{"src/zebs.py": {mount("/hub/v1/zebs", "zeb_router", line), claim("GET", "/", 6)}}, want,
					map[string]int{"W11-MOUNT-CONFIRMED": 1, "W11-MOUNT-VERIFIED": 0, "W11-MOUNT-PREFIX-FILLED": 0, "W11-MOUNT-CONFLICT": 0})
			})
		}
	}
	files := map[string]string{"src/zebs.py": zebs, "src/main.py": "app = Quay()\n"}
	// the own-prefix option written on its own line of the declaration
	multi := "from quay import Quay\n\nzeb_router = Quay(\n    prefix=\"/hub/v1/zebs\",\n)\n\n@zeb_router.get(\"/\")\ndef list_zebs():\n    return 1\n"
	w11(t, w12eWords, map[string]string{"src/zebs.py": multi, "src/main.py": "app = Quay()\n"},
		map[string][]graph.Fact{"src/zebs.py": {mount("/hub/v1/zebs", "zeb_router", 4), claim("GET", "/", 7)}}, want,
		map[string]int{"W11-MOUNT-CONFIRMED": 1, "W11-MOUNT-VERIFIED": 0})
	// negative twin: the model states another path than the declaration composes; nothing is applied
	w11(t, w12eWords, files, map[string][]graph.Fact{"src/zebs.py": {mount("/hub/v2/zebs", "zeb_router", 3), claim("GET", "/", 6)}}, want,
		map[string]int{"W11-MOUNT-VERIFIED": 0, "W11-MOUNT-CONFIRMED": 0, "W11-MOUNT-UNVERIFIED|path": 1})
	// negative twin: the segments of the fact are no part of what the engine composes for the child (a mount of
	// another statement states them): the verified mount still applies them
	elsewhere := "from quay import Quay\n\nzeb_router = Quay(prefix=\"/zebs\")\n\n\n@zeb_router.get(\"/\")\ndef list_zebs():\n    return 1\n"
	app := "from zebs import zeb_router\n\napp = Quay()\nattach_all(\"/hub/v1\", zeb_router)\n"
	w11(t, w12eWords, map[string]string{"src/zebs.py": elsewhere, "src/main.py": app},
		map[string][]graph.Fact{"src/main.py": {mount("/hub/v1", "zeb_router", 4)}, "src/zebs.py": {claim("GET", "/", 6)}}, []string{"GET /hub/v1/zebs"},
		map[string]int{"W11-MOUNT-CONFIRMED|declaration of": 0, "W11-MOUNT-CONFIRMED|the engine composes the same prefix": 1})
}

// E2: a group constructor that takes its parent router as the first argument
const w12eGoConst = "package hub\n\nconst HubV1 = \"/hub/v1\"\n"
const w12eGoRoutes = "package hub\n\nfunc Routes(api *quay.Api) {\n\tv1 := quay.NewGroup(api, HubV1)\n\tzebs := quay.NewGroup(v1, \"/zebs\")\n\titem := quay.NewGroup(zebs, \"/{zebId}\")\n\tquay.Get(zebs, \"\", listZebs)\n\tquay.Get(item, \"\", getZeb)\n}\n"

func TestW12eE2GroupConstructorTakesTheParent(t *testing.T) {
	// the handlers are functions the repository declares, and the model claims /health: nothing else shows that `api`
	// is a router (W12f F1: an argument-style registration needs a function and evidence of its router)
	files := map[string]string{"hub/const.go": w12eGoConst, "hub/routes.go": w12eGoRoutes, "hub/handlers.go": "package hub\n\nfunc listZebs() {}\n\nfunc getZeb() {}\n",
		"main.go": "package main\n\nfunc main() {\n\tapi := quay.New()\n\tquay.Get(api, \"/health\", serveLive)\n\thub.Routes(api)\n}\n\nfunc serveLive() {}\n"}
	want := []string{"GET /health", "GET /hub/v1/zebs", "GET /hub/v1/zebs/:zebid"}
	w11(t, w12eWords, files, map[string][]graph.Fact{"main.go": {claim("GET", "/health", 5)}, "hub/routes.go": {claim("GET", "/hub/v1/zebs", 7), claim("GET", "/hub/v1/zebs/{zebId}", 8)}}, want, nil)
	w11(t, w12eWords, files, map[string][]graph.Fact{"main.go": {claim("GET", "/health", 5)}, "hub/routes.go": {
		mount("/zebs", "zebs", 5), mount("/{zebId}", "item", 6), mount("HubV1", "v1", 4),
		claim("GET", "/", 7), claim("GET", "/", 8)}}, want, nil)
}

// E3: config reads with a default become known values
const w12eRsSettings = "pub struct Settings { pub root_path: String, pub api_version: String }\n\nimpl Settings {\n    pub fn load() -> Settings {\n        Settings {\n            root_path: env::var(\"HUB_ROOT\").unwrap_or_else(|_| \"/hub\".into()),\n            api_version: env::var(\"HUB_VER\").unwrap_or_else(|_| \"v1\".into()),\n        }\n    }\n\n    pub fn api_prefix(&self) -> String {\n        format!(\"{}/{}\", self.root_path, self.api_version)\n    }\n}\n"
const w12eRsMain = "fn main() {\n    let settings = Settings::load();\n    let base = settings.api_prefix();\n    let app = Quay::new();\n    app.get(base + \"/zebs\", list_zebs);\n}\n"

func TestW12eE3RustStructLiteral(t *testing.T) {
	files := map[string]string{"src/settings.rs": w12eRsSettings, "src/main.rs": w12eRsMain}
	keys := []graph.Fact{mountKey("/hub", "HUB_ROOT", 6), mountKey("/v1", "HUB_VER", 7)}
	w11(t, w12eWords, files, map[string][]graph.Fact{"src/settings.rs": keys, "src/main.rs": {claim("GET", "/hub/v1/zebs", 3)}},
		[]string{"GET /hub/v1/zebs"}, map[string]int{"W12-KEY-READ-VERIFIED": 2})
	// the lines of the facts are off: the statement of the key is searched for (E4)
	w11(t, w12eWords, files, map[string][]graph.Fact{"src/settings.rs": {mountKey("/hub", "HUB_ROOT", 2), mountKey("/v1", "HUB_VER", 0)}, "src/main.rs": {claim("GET", "/hub/v1/zebs", 3)}},
		[]string{"GET /hub/v1/zebs"}, map[string]int{"W12-KEY-READ-VERIFIED": 2, "W12-MOUNT-LINE-FOUND": 2})
	// without the key facts the code states nothing: no endpoint
	w11(t, w12eWords, files, map[string][]graph.Fact{"src/main.rs": {claim("GET", "/hub/v1/zebs", 3)}}, nil, nil)
	// negative: the fact states another default than the statement
	w11(t, w12eWords, files, map[string][]graph.Fact{"src/settings.rs": {mountKey("/other", "HUB_ROOT", 6), mountKey("/v1", "HUB_VER", 7)}, "src/main.rs": {claim("GET", "/other/v1/zebs", 5)}},
		nil, map[string]int{"W12-KEY-READ-VERIFIED": 1, "W11-PREFIX-UNVERIFIED|code says /hub": 1})
	// negative: a host address is no path
	url := strings.Replace(w12eRsSettings, `"/hub"`, `"http://hub.local"`, 1)
	w11(t, w12eWords, map[string]string{"src/settings.rs": url, "src/main.rs": w12eRsMain},
		map[string][]graph.Fact{"src/settings.rs": {mountKey("http://hub.local", "HUB_ROOT", 6), mountKey("/v1", "HUB_VER", 7)}, "src/main.rs": {claim("GET", "/zebs", 3)}},
		nil, map[string]int{"W12-KEY-READ-VERIFIED": 1, "W11-PREFIX-UNVERIFIED|no path": 1})
	// negative: a field no site uses
	unused := strings.Replace(w12eRsMain, "base + \"/zebs\"", "\"/zebs\"", 1)
	w11(t, w12eWords, map[string]string{"src/settings.rs": w12eRsSettings, "src/main.rs": unused},
		map[string][]graph.Fact{"src/settings.rs": keys, "src/main.rs": {claim("GET", "/zebs", 3)}},
		[]string{"GET /zebs"}, map[string]int{"W12-KEY-READ-VERIFIED": 2})
	// negative: more placeholders than arguments
	few := strings.Replace(w12eRsSettings, `format!("{}/{}", self.root_path, self.api_version)`, `format!("{}/{}/{}", self.root_path, self.api_version)`, 1)
	w11(t, w12eWords, map[string]string{"src/settings.rs": few, "src/main.rs": w12eRsMain},
		map[string][]graph.Fact{"src/settings.rs": keys, "src/main.rs": {claim("GET", "/hub/v1/zebs", 3)}},
		nil, map[string]int{"W12-KEY-READ-VERIFIED": 2})
}

// the same in a file no family lists: the read is verified there, the site of another file uses the name
func TestW12eE3FallbackFile(t *testing.T) {
	settings := "-- settings of the zeb service\nboot()\napiRoot = sys.getenv(\"HUB_ROOT\") or \"/hub\"\n"
	// the consuming file links to the settings file: it imports the name (W12f F2: a bare name alone links nothing)
	api := "import { apiRoot } from '../cfg/settings.qz'\nconst app = new Crate()\napp.get(apiRoot + \"/zebs\", h)\napp.boot(80)\n"
	files := map[string]string{"cfg/settings.qz": settings, "src/api.ts": api,
		"package.json": "{\"name\":\"zeb\",\"scripts\":{\"start\":\"zebrun cfg/settings.qz\"}}\n"}
	w11(t, append([]string{"Crate"}, w12eWords...), files, map[string][]graph.Fact{"cfg/settings.qz": {mountKey("/hub", "HUB_ROOT", 3)}, "src/api.ts": {claim("GET", "/hub/zebs", 3)}},
		[]string{"GET /hub/zebs"}, map[string]int{"W12-KEY-READ-VERIFIED": 1})
	// negative: another default
	w11(t, append([]string{"Crate"}, w12eWords...), files, map[string][]graph.Fact{"cfg/settings.qz": {mountKey("/else", "HUB_ROOT", 3)}, "src/api.ts": {claim("GET", "/else/zebs", 3)}},
		nil, map[string]int{"W12-KEY-READ-VERIFIED": 0, "W11-PREFIX-UNVERIFIED|code says /hub": 1})
	// negative twin: the file links to nothing: the bare name `apiRoot` takes no value from the settings file
	unlinked := map[string]string{"cfg/settings.qz": settings, "src/api.ts": "const app = new Crate()\napp.get(apiRoot + \"/zebs\", h)\napp.boot(80)\n",
		"package.json": files["package.json"]}
	w11(t, append([]string{"Crate"}, w12eWords...), unlinked, map[string][]graph.Fact{"cfg/settings.qz": {mountKey("/hub", "HUB_ROOT", 3)}, "src/api.ts": {claim("GET", "/hub/zebs", 2)}},
		nil, map[string]int{"W12-KEY-READ-VERIFIED": 1})
}

const w12eCcSettings = "// settings of the zeb service\nSettings loadSettings(const Cfg& cfg) {\n    Settings s;\n    s.apiRoot = cfg.get(\"api_root\", \"/hub\").asString();\n    s.apiVersion = cfg.get(\"api_version\", \"v1\").asString();\n    return s;\n}\n\nstd::string Settings::basePath() const { return apiRoot + \"/\" + apiVersion; }\n"

// the gateway of the repository is written in a language the route engine reads; the settings are native code
const w12eCcMain = "import { settings } from './conf'\nconst app = new Crate()\napp.get(settings.basePath() + \"/zebs\", h)\napp.boot(80)\n"

func TestW12eE3CppOutOfClassAccessor(t *testing.T) {
	words := append([]string{"Crate", "boot"}, w12eWords...)
	files := map[string]string{"src/settings.cc": w12eCcSettings, "src/main.ts": w12eCcMain}
	keys := []graph.Fact{mountKey("/hub", "api_root", 4), mountKey("/v1", "api_version", 5)}
	w11(t, words, files, map[string][]graph.Fact{"src/settings.cc": keys, "src/main.ts": {claim("GET", "/hub/v1/zebs", 3)}},
		[]string{"GET /hub/v1/zebs"}, map[string]int{"W12-KEY-READ-VERIFIED": 2})
	// the accessor written on several lines
	multi := strings.Replace(w12eCcSettings, "const { return apiRoot + \"/\" + apiVersion; }", "const {\n    return apiRoot + \"/\" + apiVersion;\n}", 1)
	w11(t, words, map[string]string{"src/settings.cc": multi, "src/main.ts": w12eCcMain}, map[string][]graph.Fact{"src/settings.cc": keys, "src/main.ts": {claim("GET", "/hub/v1/zebs", 3)}},
		[]string{"GET /hub/v1/zebs"}, nil)
	// negative: the accessor returns something else than the fields the keys fill
	other := strings.Replace(w12eCcSettings, "apiRoot + \"/\" + apiVersion", "apiRoot + \"/\" + suffix()", 1)
	w11(t, words, map[string]string{"src/settings.cc": other, "src/main.ts": w12eCcMain}, map[string][]graph.Fact{"src/settings.cc": keys, "src/main.ts": {claim("GET", "/hub/v1/zebs", 3)}},
		nil, nil)
	// negative: a host address is no path
	url := strings.Replace(w12eCcSettings, `"/hub"`, `"https://hub.local"`, 1)
	w11(t, words, map[string]string{"src/settings.cc": url, "src/main.ts": w12eCcMain}, map[string][]graph.Fact{"src/settings.cc": {mountKey("https://hub.local", "api_root", 4), mountKey("/v1", "api_version", 5)}, "src/main.ts": {claim("GET", "/zebs", 3)}},
		nil, map[string]int{"W12-KEY-READ-VERIFIED": 1, "W11-PREFIX-UNVERIFIED|no path": 1})
	// negative: the field is never used by a site
	w11(t, words, map[string]string{"src/settings.cc": w12eCcSettings, "src/main.ts": strings.Replace(w12eCcMain, "settings.basePath() + \"/zebs\"", "\"/zebs\"", 1)},
		map[string][]graph.Fact{"src/settings.cc": keys, "src/main.ts": {claim("GET", "/zebs", 3)}}, []string{"GET /zebs"}, nil)
}

// E4: a fact is not lost when its line is right; a line that shows no read of the key is searched for
const w12eTwoReads = "const zebConf = {}\nzebConf.apiRoot = readKey(\"api_root\", \"/hub\")\nzebConf.zebRoot = readKey(\"api_root\", \"/hub\")\nconst app = new Crate()\napp.get(zebConf.zebRoot + \"/zebs\", h)\napp.boot(80)\n"

func TestW12eE4StatedLineThatVerifiesStays(t *testing.T) {
	words := append([]string{"Crate", "boot"}, w12eWords...)
	files := map[string]string{"src/a.ts": w12eTwoReads}
	// two statements read the key; the stated line is the second and verifies: it stays, nothing is searched
	w11(t, words, files, map[string][]graph.Fact{"src/a.ts": {mountKey("/hub", "api_root", 3), claim("GET", "/hub/zebs", 5)}},
		[]string{"GET /hub/zebs"}, map[string]int{"W12-KEY-READ-VERIFIED": 1, "W12-MOUNT-LINE-FOUND": 0, "W12-MOUNT-LINE-AMBIGUOUS": 0})
	// negative twin: the stated line shows nothing of the key and two statements fit: nothing is guessed
	w11(t, words, files, map[string][]graph.Fact{"src/a.ts": {mountKey("/hub", "api_root", 4), claim("GET", "/hub/zebs", 5)}},
		nil, map[string]int{"W12-KEY-READ-VERIFIED": 0, "W12-MOUNT-LINE-AMBIGUOUS": 1})
	// the key is read once, the stated line is off: the statement is found and the value is known
	once := strings.Replace(w12eTwoReads, "zebConf.apiRoot = readKey(\"api_root\", \"/hub\")\n", "", 1)
	w11(t, words, map[string]string{"src/a.ts": once}, map[string][]graph.Fact{"src/a.ts": {mountKey("/hub", "api_root", 5), claim("GET", "/hub/zebs", 4)}},
		[]string{"GET /hub/zebs"}, map[string]int{"W12-KEY-READ-VERIFIED": 1, "W12-MOUNT-LINE-FOUND": 1})
	// negative twin: no statement of the file reads the key: dropped for the reason the line gave
	w11(t, words, map[string]string{"src/a.ts": once}, map[string][]graph.Fact{"src/a.ts": {mountKey("/hub", "other_key", 2), claim("GET", "/hub/zebs", 4)}},
		nil, map[string]int{"W12-KEY-READ-VERIFIED": 0, "W12-MOUNT-LINE-FOUND": 0, "W11-PREFIX-UNVERIFIED|other_key is read nowhere on line 2": 1})
}
