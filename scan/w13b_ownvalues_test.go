package scan

import (
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// W13b part 4, Part C (scan side): one read, one default.

func w13mEntry(tab *graph.ConfigHosts, key, file string) (graph.ConfigEntry, bool) {
	for _, e := range tab.Entries {
		if e.Key == key && e.File == file {
			return e, true
		}
	}
	return graph.ConfigEntry{}, false
}

// 11: the default of a read ends where the next read begins: the first name gets no address, the second its own.
func TestW13m_ADefaultBelongsToTheReadItFollows(t *testing.T) {
	for _, c := range []struct{ file, body, first, second, host string }{
		{"src/config.ts", "export const c = {\n  port: Number(process.env.PORT ?? \"3000\"),\n  gatewayUrl: (process.env.BW_GATEWAY_URL ?? \"http://bw-edge-gateway:8080\"),\n};\n", "PORT", "BW_GATEWAY_URL", "bw-edge-gateway"},
		{"src/config.py", "PORT = os.getenv(\"GRPC_PORT\", \"50051\")\nCREW = os.getenv(\"TW_CREW_URL\", \"http://tw-crew:8089\")\n", "GRPC_PORT", "TW_CREW_URL", "tw-crew"},
		{"src/config.rs", "let port = env::var(\"GRPC_PORT\")\n    .unwrap_or_else(|_| \"50051\".to_string());\nlet addr = env::var(\"TW_CREW_URL\").unwrap_or_else(|_| \"http://tw-crew:8089\".to_string());\n", "GRPC_PORT", "TW_CREW_URL", "tw-crew"},
		{"src/config.go", "var port = getenv(\"GRPC_PORT\", \"50051\")\nvar crew = getenv(\"TW_CREW_URL\", \"http://tw-crew:8089\")\n", "GRPC_PORT", "TW_CREW_URL", "tw-crew"},
	} {
		tab := w13uTab(t, map[string]string{c.file: c.body})
		if e, ok := w13mEntry(tab, c.first, c.file); ok {
			t.Errorf("%s: %s has an entry: %+v", c.file, c.first, e)
		}
		if e, ok := w13mEntry(tab, c.second, c.file); !ok || e.Host != c.host {
			t.Errorf("%s: %s = %+v (%v), want host %s", c.file, c.second, e, ok, c.host)
		}
	}
}

// 11: a default that really wraps onto the next line is still found, with and without a read after it.
func TestW13m_AWrappedDefaultIsStillFound(t *testing.T) {
	for _, body := range []string{
		"const u = process.env.CATALOG_URL ??\n  \"http://catalog-api:3000\";\n",
		"const u = process.env.CATALOG_URL ??\n  \"http://catalog-api:3000\";\nconst v = process.env.OTHER ?? \"1\";\n",
	} {
		tab := w13uTab(t, map[string]string{"src/c.ts": body})
		if e, ok := w13mEntry(tab, "CATALOG_URL", "src/c.ts"); !ok || e.Host != "catalog-api" {
			t.Errorf("%q: %+v %v", body, e, ok)
		}
	}
}

// 12: the name an address is assigned to is an entry that says it is another name of the read.
func TestW13m_AssignedNameIsAnAliasEntryOfTheRead(t *testing.T) {
	tab := w13uTab(t, map[string]string{"src/config.ts": "export const config = {\n  gatewayUrl: (process.env.BW_GATEWAY_URL ?? \"http://bw-edge-gateway:8080\"),\n};\n"})
	read, ok := w13mEntry(tab, "BW_GATEWAY_URL", "src/config.ts")
	if !ok || read.AliasOf != "" {
		t.Fatalf("read entry = %+v %v", read, ok)
	}
	as, ok := w13mEntry(tab, "gatewayUrl", "src/config.ts")
	if !ok || as.AliasOf != "BW_GATEWAY_URL" || as.Host != "bw-edge-gateway" {
		t.Fatalf("assigned entry = %+v %v", as, ok)
	}
	// the table still answers to both names
	if _, ok := tab.Lookup("src/x.ts", "gatewayUrl"); !ok {
		t.Errorf("the resolver cannot find the address through the assigned name")
	}
}
