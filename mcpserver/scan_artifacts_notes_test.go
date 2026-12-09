package mcpserver

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph/prompts"
	"github.com/alexdx2/chronicle-core/store"
)

// The compact schema the model scan reads no longer explains the statuses or the output form; the file an
// orchestrating agent is handed does, outside the schema's size budget.
func TestAgentFactSchemaNotes(t *testing.T) {
	for _, w := range []string{"valid JSON array", "config_only", "generated", "type_only", "no_runtime_architecture"} {
		if !strings.Contains(agentFactSchemaNotes, w) {
			t.Errorf("the agent's notes lack %q", w)
		}
		if strings.Contains(prompts.FactSchema, "config_only") || strings.Contains(prompts.FactSchema, "valid JSON array") {
			t.Fatalf("the model schema grew back the agent's guidance")
		}
	}
}

// Files read under the previous schema are read again under the compact one with mount facts.
func TestFactSchemaVersionMovedWithTheSchema(t *testing.T) {
	if store.FactSchemaVersion < 2 {
		t.Fatalf("FactSchemaVersion = %d: unchanged files would never yield mount facts", store.FactSchemaVersion)
	}
}
