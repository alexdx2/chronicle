package prompts

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

func TestBuiltinPackV2Specs_ValidAndPreserveMarkdownVersions(t *testing.T) {
	specs := BuiltinPackV2Specs()
	if len(specs) < 10 {
		t.Fatalf("expected at least 10 built-in v2 specs, got %d", len(specs))
	}
	ids := map[string]bool{}
	for _, s := range specs {
		if s.SchemaVersion != 2 {
			t.Errorf("spec %s schema_version=%d, want 2", s.ID, s.SchemaVersion)
		}
		ids[s.ID] = true
	}
	for _, want := range []string{"typescript", "nestjs", "prisma", "graphql", "dotnet", "kafka", "golang", "python", "java", "rust"} {
		if !ids[want] {
			t.Errorf("missing built-in v2 spec %q", want)
		}
	}
	if ids["django"] {
		t.Error("django must not exist as a built-in pack")
	}

	cat := BuiltinCatalog()
	for id, tp := range builtinTechPacks {
		cp, ok := cat.Get(id)
		if !ok {
			t.Fatalf("missing builtin pack %s in catalog", id)
		}
		if cp.Version != HashContent(tp.Content) {
			t.Errorf("%s version drifted: got %q, want %q", id, cp.Version, HashContent(tp.Content))
		}
		if cp.SpecV2 == nil {
			t.Errorf("%s missing attached SpecV2", id)
		}
	}

	goRules := cat.SanitizeRulesFor("pkg/api/orders.go")
	if goRules.RejectLowercaseInjects {
		t.Error("Go must allow lowercase DI/helpers")
	}
	if !goRules.StripHandlerLoopback {
		t.Error("Go must enable strip_handler_loopback_calls")
	}
	tsRules := cat.SanitizeRulesFor("src/orders.ts")
	if !tsRules.RejectLowercaseInjects || !tsRules.InlineTypeImports || len(tsRules.TypeDeclPatterns) == 0 {
		t.Errorf("unexpected TS sanitize rules: %+v", tsRules)
	}

	idents := cat.PackageIdentities()
	eco := map[string]bool{}
	for _, id := range idents {
		eco[id.Ecosystem] = true
	}
	for _, want := range []string{"npm", "go", "maven", "pypi", "cargo", "nuget"} {
		if !eco[want] {
			t.Errorf("missing PackageIdentity for ecosystem %q", want)
		}
	}
}

func TestPackV2_ExtractFencedBlockAndProjectYAML(t *testing.T) {
	md := "# CUSTOM\n\n## Match\nmatch: ext=.rb\n\n```yaml pack-v2\nschema_version: 2\nid: custom-ruby\nlanguage: ruby\nmatch:\n  exts: [.rb]\nsanitize:\n  strip_handler_loopback_calls: true\n```\n"
	spec, found, err := ExtractPackV2Block(md)
	if err != nil || !found || spec == nil || !spec.Sanitize.StripHandlerLoopback {
		t.Fatalf("ExtractPackV2Block failed: spec=%+v found=%v err=%v", spec, found, err)
	}

	dir := t.TempDir()
	packYAML := "schema_version: 2\nid: elixir-phoenix\nlanguage: elixir\nprompt: |\n  # ELIXIR\n  Extract Phoenix controllers.\nmatch:\n  exts: [.ex, .exs]\n  manifests: [mix.exs]\nsanitize:\n  manifest_basenames: [mix.exs]\n  strip_handler_loopback_calls: true\n"
	if err := os.WriteFile(filepath.Join(dir, "elixir-phoenix.pack.yaml"), []byte(packYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := BuiltinCatalog()
	if err := cat.AddProjectPacks(dir); err != nil {
		t.Fatal(err)
	}
	if p, ok := cat.Get("elixir-phoenix"); !ok || !strings.Contains(p.Content, "ELIXIR") || p.SpecV2 == nil {
		t.Fatalf("expected project .pack.yaml pack in catalog, got %+v ok=%v", p, ok)
	}
	rules := cat.SanitizeRulesFor("mix.exs")
	if !rules.StripHandlerLoopback || len(rules.ManifestBasenames) == 0 {
		t.Errorf("unexpected rules for mix.exs: %+v", rules)
	}
}

func TestMustParseEmbeddedPacks_BadEmbeddedPackPanics(t *testing.T) {
	good := fstest.MapFS{"technologies/ok.pack.yaml": {Data: []byte("schema_version: 2\nid: ok\nmatch:\n  exts: [.x]\n")}}
	if got := mustParseEmbeddedPacks(good); got["ok"] == nil {
		t.Fatalf("good pack not parsed: %v", got)
	}
	for name, body := range map[string]string{
		"bad yaml":      "schema_version: 2\nid: [unclosed\n",
		"wrong version": "schema_version: 1\nid: x\n",
		"bad regex":     "schema_version: 2\nid: x\nsanitize:\n  type_decl_patterns: ['(']\n",
		"no id":         "schema_version: 2\n",
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: embedded pack that fails to parse must panic, not be skipped", name)
				}
			}()
			mustParseEmbeddedPacks(fstest.MapFS{"technologies/bad.pack.yaml": {Data: []byte(body)}})
		}()
	}
}

func TestAddProjectPacks_MalformedSpecsAbort(t *testing.T) {
	mdBad := "# X\n\n## Match\nmatch: ext=.rb\n\n```yaml pack-v2\nschema_version: 2\nid: [unclosed\n```\n"
	yamlBad := "schema_version: 2\nid: [unclosed\n"
	for name, c := range map[string]struct{ file, body string }{
		"md block":  {"x.md", mdBad},
		"pack.yaml": {"x.pack.yaml", yamlBad},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, c.file), []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		err := NewCatalog().AddProjectPacks(dir)
		if err == nil || !strings.Contains(err.Error(), c.file) {
			t.Errorf("%s: want an error naming %s, got %v", name, c.file, err)
		}
	}
}

// A built-in .md pack is selected by its match: line alone, as before; the
// attached YAML spec must not change which files it applies to.
func TestBuiltinMdPacks_SelectionComesFromMatchLine(t *testing.T) {
	cat := BuiltinCatalog()
	n := 0
	for id := range builtinTechPacks {
		p, _ := cat.Get(id)
		exts, _, _, ok := ParseMatchLine(ExtractMatchSection(builtinTechPacks[id].Content))
		if !ok {
			continue
		}
		n++
		if p.SpecSelects {
			t.Errorf("%s has a match: line but its selection comes from the spec", id)
		}
		if !reflect.DeepEqual(p.Exts, exts) {
			t.Errorf("%s: Exts = %v, match line says %v", id, p.Exts, exts)
		}
	}
	if n < 5 {
		t.Fatalf("only %d built-in packs with a match line", n)
	}
}
