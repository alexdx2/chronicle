package prompts

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed technologies/*.pack.yaml
var builtinPackV2FS embed.FS

// PackSpecV2 is the declarative schema for Technology Pack v2 specs.
// Standalone *.pack.yaml files or fenced `yaml pack-v2` blocks in *.md packs
// express file matchers, language-specific sanitizer rules, ecosystem package
// identities, and executable conformance test cases outside Go code.
type PackSpecV2 struct {
	SchemaVersion   int                    `yaml:"schema_version" json:"schema_version"`
	ID              string                 `yaml:"id" json:"id"`
	Language        string                 `yaml:"language,omitempty" json:"language,omitempty"`
	Frameworks      []string               `yaml:"frameworks,omitempty" json:"frameworks,omitempty"`
	Prompt          string                 `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	Match           PackMatchV2            `yaml:"match" json:"match"`
	Sanitize        PackSanitizeV2         `yaml:"sanitize,omitempty" json:"sanitize,omitempty"`
	PackageIdentity *PackPackageIdentityV2 `yaml:"package_identity,omitempty" json:"package_identity,omitempty"`
	Conformance     []PackConformanceCase  `yaml:"conformance,omitempty" json:"conformance,omitempty"`
}

// PackMatchV2 selects source files and manifests a pack applies to.
type PackMatchV2 struct {
	Exts      []string `yaml:"exts,omitempty" json:"exts,omitempty"`
	Always    []string `yaml:"always,omitempty" json:"always,omitempty"`
	Globs     []string `yaml:"globs,omitempty" json:"globs,omitempty"`
	Basenames []string `yaml:"basenames,omitempty" json:"basenames,omitempty"`
	Contains  []string `yaml:"contains,omitempty" json:"contains,omitempty"`
	Imports   []string `yaml:"imports,omitempty" json:"imports,omitempty"`
	Manifests []string `yaml:"manifests,omitempty" json:"manifests,omitempty"`
}

// PackSanitizeV2 declares pack-owned post-extraction sanitization rules.
type PackSanitizeV2 struct {
	TypeDeclPatterns       []string `yaml:"type_decl_patterns,omitempty" json:"type_decl_patterns,omitempty"`
	InlineTypeImports      bool     `yaml:"inline_type_imports,omitempty" json:"inline_type_imports,omitempty"`
	RejectLowercaseInjects bool     `yaml:"reject_lowercase_injects,omitempty" json:"reject_lowercase_injects,omitempty"`
	StripHandlerLoopback   bool     `yaml:"strip_handler_loopback_calls,omitempty" json:"strip_handler_loopback_calls,omitempty"`
	ManifestBasenames      []string `yaml:"manifest_basenames,omitempty" json:"manifest_basenames,omitempty"`
}

// PackPackageIdentityV2 describes how published and imported packages look in
// one ecosystem for cross-repository package federation.
type PackPackageIdentityV2 struct {
	Ecosystem        string `yaml:"ecosystem" json:"ecosystem"`
	PublisherPattern string `yaml:"publisher_pattern" json:"publisher_pattern"`
	ModuleRootMode   string `yaml:"module_root_mode" json:"module_root_mode"`
}

// PackFactExpectation checks whether a sanitized fact matching non-empty fields
// survived or was removed during pack conformance evaluation.
type PackFactExpectation struct {
	Kind   string `yaml:"kind,omitempty" json:"kind,omitempty"`
	Method string `yaml:"method,omitempty" json:"method,omitempty"`
	Target string `yaml:"target,omitempty" json:"target,omitempty"`
	To     string `yaml:"to,omitempty" json:"to,omitempty"`
	From   string `yaml:"from,omitempty" json:"from,omitempty"`
}

// PackConformanceCase defines an inline positive/negative sanitizer fixture.
type PackConformanceCase struct {
	Name     string                `yaml:"name" json:"name"`
	Path     string                `yaml:"path" json:"path"`
	FromType string                `yaml:"from_type,omitempty" json:"from_type,omitempty"`
	Content  string                `yaml:"content" json:"content"`
	RawFacts []map[string]any      `yaml:"raw_facts" json:"raw_facts"`
	MustKeep []PackFactExpectation `yaml:"must_keep,omitempty" json:"must_keep,omitempty"`
	MustDrop []PackFactExpectation `yaml:"must_drop,omitempty" json:"must_drop,omitempty"`
}

var builtinPackV2ByID map[string]*PackSpecV2

// init parses the embedded specs. They are shipped data: one that does not
// read or parse is a build defect and must stop the program, not be skipped.
func init() {
	builtinPackV2ByID = mustParseEmbeddedPacks(builtinPackV2FS)
}

// mustParseEmbeddedPacks reads every technologies/*.pack.yaml of fsys and
// panics when one cannot be read or parsed.
func mustParseEmbeddedPacks(fsys fs.FS) map[string]*PackSpecV2 {
	out := make(map[string]*PackSpecV2)
	entries, err := fs.ReadDir(fsys, "technologies")
	if err != nil {
		panic(fmt.Sprintf("prompts: embedded pack v2 directory: %v", err))
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".pack.yaml") {
			continue
		}
		data, err := fs.ReadFile(fsys, path.Join("technologies", e.Name()))
		if err != nil {
			panic(fmt.Sprintf("prompts: embedded pack %s: %v", e.Name(), err))
		}
		spec, err := ParsePackV2YAML(data)
		if err != nil {
			panic(fmt.Sprintf("prompts: embedded pack %s: %v", e.Name(), err))
		}
		out[strings.ToLower(spec.ID)] = spec
	}
	return out
}

// BuiltinPackV2Specs returns all embedded Technology Pack v2 specifications sorted by ID.
func BuiltinPackV2Specs() []*PackSpecV2 {
	out := make([]*PackSpecV2, 0, len(builtinPackV2ByID))
	for _, spec := range builtinPackV2ByID {
		out = append(out, spec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ParsePackV2YAML parses and validates a Technology Pack v2 YAML document.
func ParsePackV2YAML(data []byte) (*PackSpecV2, error) {
	var spec PackSpecV2
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return nil, fmt.Errorf("parse pack v2 yaml: %w", err)
	}
	spec.ID = strings.ToLower(strings.TrimSpace(spec.ID))
	if spec.SchemaVersion != 2 {
		return nil, fmt.Errorf("pack v2 %q: schema_version=%d, want 2", spec.ID, spec.SchemaVersion)
	}
	if spec.ID == "" {
		return nil, fmt.Errorf("pack v2: missing id")
	}
	for i, ext := range spec.Match.Exts {
		spec.Match.Exts[i] = normalizeMatchExt(ext)
	}
	for i, ext := range spec.Match.Always {
		spec.Match.Always[i] = normalizeMatchExt(ext)
	}
	for _, pat := range spec.Sanitize.TypeDeclPatterns {
		if _, err := regexp.Compile(pat); err != nil {
			return nil, fmt.Errorf("pack v2 %q: invalid type_decl_pattern %q: %w", spec.ID, pat, err)
		}
	}
	if spec.PackageIdentity != nil && spec.PackageIdentity.PublisherPattern != "" {
		if _, err := regexp.Compile(spec.PackageIdentity.PublisherPattern); err != nil {
			return nil, fmt.Errorf("pack v2 %q: invalid publisher_pattern: %w", spec.ID, err)
		}
	}
	return &spec, nil
}

func normalizeMatchExt(ext string) string {
	ext = strings.ToLower(strings.TrimSpace(ext))
	if ext != "" && !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	return ext
}

// ExtractPackV2Block extracts an optional fenced ```yaml pack-v2 block from Markdown.
func ExtractPackV2Block(markdown string) (*PackSpecV2, bool, error) {
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	start := -1
	for i, l := range lines {
		trim := strings.TrimSpace(strings.ToLower(l))
		if start < 0 {
			if trim == "```yaml pack-v2" || trim == "```yml pack-v2" || trim == "```pack-v2" {
				start = i + 1
			}
			continue
		}
		if strings.HasPrefix(trim, "```") {
			block := strings.Join(lines[start:i], "\n")
			spec, err := ParsePackV2YAML([]byte(block))
			return spec, true, err
		}
	}
	return nil, false, nil
}

// MatchPath checks whether path alone satisfies one of spec.Match's file path selectors
// (Exts, Always, Globs, Basenames, Manifests). If spec has no path selectors, returns true.
func (s *PackSpecV2) MatchPath(filePath string) bool {
	if s == nil {
		return false
	}
	m := s.Match
	hasPathRule := len(m.Exts) > 0 || len(m.Always) > 0 || len(m.Globs) > 0 || len(m.Basenames) > 0 || len(m.Manifests) > 0
	if !hasPathRule {
		return true
	}
	slashPath := strings.ReplaceAll(filePath, "\\", "/")
	ext := strings.ToLower(filepath.Ext(slashPath))
	base := strings.ToLower(filepath.Base(slashPath))

	for _, e := range m.Exts {
		if ext == e {
			return true
		}
	}
	for _, e := range m.Always {
		if ext == e {
			return true
		}
	}
	for _, b := range m.Basenames {
		if strings.EqualFold(base, b) {
			return true
		}
	}
	for _, man := range m.Manifests {
		if strings.EqualFold(base, man) {
			return true
		}
	}
	for _, g := range m.Globs {
		if ok, _ := path.Match(strings.ToLower(g), strings.ToLower(slashPath)); ok {
			return true
		}
		if ok, _ := path.Match(strings.ToLower(g), base); ok {
			return true
		}
	}
	return false
}

// MatchContent checks whether path and content satisfy spec.Match.
func (s *PackSpecV2) MatchContent(filePath string, content []byte) bool {
	if !s.MatchPath(filePath) {
		return false
	}
	ext := strings.ToLower(filepath.Ext(filePath))
	for _, a := range s.Match.Always {
		if ext == a {
			return true
		}
	}
	if len(s.Match.Contains) == 0 && len(s.Match.Imports) == 0 {
		return true
	}
	for _, tok := range s.Match.Contains {
		if bytes.Contains(content, []byte(tok)) {
			return true
		}
	}
	for _, imp := range s.Match.Imports {
		if bytes.Contains(content, []byte(imp)) {
			return true
		}
	}
	return false
}
