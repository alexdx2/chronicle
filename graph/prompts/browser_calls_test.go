package prompts

import (
	"strings"
	"testing"
)

// The TypeScript pack tells the model what a relative URL means in browser
// code; without it the pack's generic rule sends every such call to
// calls_endpoint, which the resolver can link only to an endpoint somebody
// already owns.
func TestTypeScriptPackSaysBrowserRelativeURLsAreHTTPCalls(t *testing.T) {
	for _, want := range []string{
		"Browser code is the exception",
		`request('api/vet/vets')`,
		`"kind":"http_call"`,
		"The scan links it to the service that serves the page",
		"per call site",
	} {
		if !strings.Contains(TechTypeScript, want) {
			t.Errorf("typescript pack lacks %q", want)
		}
	}
	// the generic rule stays for everything that is not browser code
	if !strings.Contains(TechTypeScript, "Relative URLs => `calls_endpoint`") {
		t.Error("the generic relative-URL rule was dropped")
	}
}
