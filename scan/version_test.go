package scan

import (
	"fmt"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph/prompts"
	"github.com/alexdx2/chronicle-core/store"
)

func TestExtractorVersion_DependsOnlyOnPackRefs(t *testing.T) {
	a := ExtractorVersion([]prompts.PackRef{{ID: "kafka", Version: "aaa"}, {ID: "dotnet", Version: "bbb"}})
	b := ExtractorVersion([]prompts.PackRef{{ID: "dotnet", Version: "bbb"}, {ID: "kafka", Version: "aaa"}})
	c := ExtractorVersion([]prompts.PackRef{{ID: "dotnet", Version: "bbb"}, {ID: "kafka", Version: "ccc"}})
	want := fmt.Sprintf("fact-schema@%d+packs:", store.FactSchemaVersion)
	if a != b || a == c || !strings.HasPrefix(a, want) || len(a) != len(want)+12 {
		t.Fatalf("%s %s %s", a, b, c)
	}
}
