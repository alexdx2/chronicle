package prompts

import (
	"regexp"
	"testing"

	"github.com/alexdx2/chronicle-core/verify"
)

// The .NET pack asks for a WS endpoint from MapHub. The path rule must grade
// that very example as supported, or the scan would downgrade a fact the pack
// itself requested.
func TestDotNetPackMapHubExampleGradesSupported(t *testing.T) {
	m := regexp.MustCompile("(?m)^`(app\\.MapHub<[^`]+>\\(\"([^\"]+)\"\\))` =>\\n`\\{[^`]*\"method\":\"WS\",\"target\":\"([^\"]+)\"").FindStringSubmatch(TechDotNet)
	if m == nil || m[2] != m[3] {
		t.Fatalf("the .NET pack has no MapHub => WS endpoint example with a matching target: %q", m)
	}
	got := verify.CheckEndpointPathForMethod([]byte(m[1]+";\n"), "Program.cs", m[3], "WS", 1)
	if got.Status != "valid" {
		t.Fatalf("the pack's own MapHub example is graded %+v", got)
	}
	// and the grade is not a free pass: a hub path the file does not register
	if got := verify.CheckEndpointPathForMethod([]byte(m[1]+";\n"), "Program.cs", "/other", "WS", 1); got.Status == "valid" {
		t.Fatalf("an unregistered hub path was graded %+v", got)
	}
}
