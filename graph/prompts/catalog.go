package prompts

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// PackSource ranks where a pack came from; a higher source replaces a lower one.
type PackSource int

const (
	SourceBuiltin PackSource = iota
	SourceFleet
	SourceProject
)

// CatalogPack is one technology pack with its derived metadata.
type CatalogPack struct {
	ID          string
	Version     string // HashContent(Content)
	Description string // first heading line, without '#'
	Match       string // the "## Match" section
	Content     string
	Source      PackSource
	Exts        []string // file extensions named by Match; empty = any file
	// Contains are content tokens from the match: line. A pack that has some
	// attaches to a file only when one occurs in it, except that a file whose
	// extension is in Always (the pack's own file types) matches without one.
	Contains []string
	Always   []string
	// Structured: the Match section carries a machine-readable match: line.
	Structured bool
	// SpecV2 holds optional Technology Pack v2 declarative metadata (sidecar
	// *.pack.yaml or fenced yaml pack-v2 block).
	SpecV2 *PackSpecV2
	// SpecSelects is true when the pack's file selection comes from SpecV2's
	// match section because its text has no match: line. A pack with a match:
	// line (every built-in .md pack) is selected by that line alone, as it
	// always was; its SpecV2 then only carries sanitize, identity and
	// conformance data.
	SpecSelects bool
}

// Catalog holds one pack per id; the highest source wins.
type Catalog struct {
	packs map[string]CatalogPack
	specs map[string]*PackSpecV2
}

func NewCatalog() *Catalog {
	return &Catalog{packs: map[string]CatalogPack{}, specs: map[string]*PackSpecV2{}}
}

// BuiltinCatalog returns a catalog of all built-in technology packs and v2 specs.
func BuiltinCatalog() *Catalog {
	c := NewCatalog()
	for id, tp := range builtinTechPacks {
		c.Add(CatalogPack{ID: id, Content: tp.Content, Source: SourceBuiltin, SpecV2: builtinPackV2ByID[strings.ToLower(id)]})
	}
	for id, spec := range builtinPackV2ByID {
		if _, exists := c.specs[id]; !exists {
			c.AddV2(spec, SourceBuiltin)
		}
	}
	return c
}

// HashContent is the pack version: sha256 hex, first 12 chars.
func HashContent(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])[:12]
}

var matchExtRe = regexp.MustCompile(`(?:^|[^a-z0-9_])\*?(\.[a-z0-9]{1,8})\b`)

// MatchExts returns the file extensions named in a Match section, unique, in
// order of appearance. Empty means the pack applies to any file.
func MatchExts(match string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range matchExtRe.FindAllStringSubmatch(strings.ToLower(match), -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// ParseMatchLine reads the optional machine-readable line of a Match section:
//
//	match: ext=.cs,.csproj; always=.csproj; contains=Confluent.Kafka, IProducer
//
// Key names are case-insensitive, every part is optional, tokens are trimmed,
// extensions (ext, always) are lower-cased and get a leading dot; no regex.
// always lists the extensions that match without a content token. ok is false
// when the section has no match: line with at least one recognised key.
func ParseMatchLine(section string) (exts, always, contains []string, ok bool) {
	for _, line := range strings.Split(section, "\n") {
		line = undecorate(line)
		key, rest, found := strings.Cut(line, ":")
		if !found || strings.ToLower(strings.TrimSpace(key)) != "match" {
			continue
		}
		recognised := false
		for _, part := range strings.Split(rest, ";") {
			k, v, found := strings.Cut(part, "=")
			if !found {
				continue
			}
			k = strings.ToLower(strings.TrimSpace(k))
			switch k {
			case "ext", "always", "contains":
				recognised = true
			default:
				continue
			}
			for _, tok := range strings.Split(v, ",") {
				tok = strings.Trim(strings.TrimSpace(tok), "[]\"'")
				if tok == "" {
					continue
				}
				switch k {
				case "ext", "always":
					tok = strings.ToLower(tok)
					if !strings.HasPrefix(tok, ".") {
						tok = "." + tok
					}
					if k == "ext" {
						exts = append(exts, tok)
					} else {
						always = append(always, tok)
					}
				case "contains":
					contains = append(contains, tok)
				}
			}
		}
		if !recognised {
			continue // "match: something": prose, not a line
		}
		return exts, always, contains, true
	}
	return nil, nil, nil, false
}

// undecorate strips the markdown a model wraps a match: line in — list
// bullets, inline code, bold — so "- **match:** `ext=.cs`" reads as
// "match: ext=.cs". Tokens inside keep their case and punctuation.
func undecorate(line string) string {
	line = strings.NewReplacer("`", "", "**", "", "__", "").Replace(line)
	line = strings.TrimSpace(line)
	line = strings.TrimLeft(line, "-*+> \t")
	return strings.TrimSpace(line)
}

func firstHeading(content string) string {
	for _, line := range strings.Split(content, "\n") {
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "#") {
			return strings.TrimSpace(strings.TrimLeft(t, "#"))
		}
	}
	return ""
}

// Add inserts a pack unless one of a higher source is already present for the
// id. Version, Match, Exts and Description are computed when empty.
func (c *Catalog) Add(p CatalogPack) {
	if c.packs == nil {
		c.packs = map[string]CatalogPack{}
	}
	if c.specs == nil {
		c.specs = map[string]*PackSpecV2{}
	}
	if cur, ok := c.packs[p.ID]; ok && cur.Source > p.Source {
		return
	}
	if p.Version == "" {
		p.Version = HashContent(p.Content)
	}
	if p.Match == "" {
		p.Match = ExtractMatchSection(p.Content)
	}
	if p.SpecV2 == nil {
		if sp, ok, err := ExtractPackV2Block(p.Content); ok && err == nil {
			p.SpecV2 = sp
		} else if p.Source == SourceBuiltin {
			p.SpecV2 = builtinPackV2ByID[strings.ToLower(p.ID)]
		}
	}
	if exts, always, contains, ok := ParseMatchLine(p.Match); ok {
		p.Structured = true
		p.SpecSelects = false // the match: line selects, as it always did
		if p.Exts == nil {
			p.Exts = exts
		}
		if p.Contains == nil {
			p.Contains = contains
		}
		if p.Always == nil {
			p.Always = always
		}
	} else if p.SpecV2 != nil && len(p.SpecV2.Match.Exts) > 0 {
		p.Structured = true
		p.SpecSelects = true
		if p.Exts == nil {
			p.Exts = append([]string(nil), p.SpecV2.Match.Exts...)
		}
		if p.Always == nil && len(p.SpecV2.Match.Always) > 0 {
			p.Always = append([]string(nil), p.SpecV2.Match.Always...)
		}
		if p.Contains == nil && len(p.SpecV2.Match.Contains) > 0 {
			p.Contains = append([]string(nil), p.SpecV2.Match.Contains...)
		}
	} else if p.Exts == nil {
		p.Exts = MatchExts(p.Match)
	}
	if p.Description == "" {
		p.Description = firstHeading(p.Content)
	}
	if p.SpecV2 != nil {
		c.specs[strings.ToLower(p.ID)] = p.SpecV2
	}
	c.packs[p.ID] = p
}

// AddV2 registers a parsed Technology Pack v2 spec. When spec carries prompt
// text, it also enters the prompt catalog under SourcePriority rules.
func (c *Catalog) AddV2(spec *PackSpecV2, src PackSource) {
	if spec == nil || spec.ID == "" {
		return
	}
	if c.specs == nil {
		c.specs = map[string]*PackSpecV2{}
	}
	id := strings.ToLower(spec.ID)
	if cur, ok := c.packs[id]; ok && cur.Source > src {
		return
	}
	c.specs[id] = spec
	if strings.TrimSpace(spec.Prompt) != "" {
		c.Add(CatalogPack{
			ID:          id,
			Content:     spec.Prompt,
			Source:      src,
			Exts:        append([]string(nil), spec.Match.Exts...),
			Always:      append([]string(nil), spec.Match.Always...),
			Contains:    append([]string(nil), spec.Match.Contains...),
			Structured:  true,
			SpecV2:      spec,
			SpecSelects: true,
		})
	}
}

// AddProjectPacks adds every *.md and *.pack.yaml in dir as a project pack.
// An *.md pack's id is its lowercased file stem; a *.pack.yaml pack's id is
// the spec's own id (spec.ID), not the file name. A missing dir is not an
// error; a malformed *.pack.yaml, or a malformed fenced pack-v2 block in a
// *.md, is.
func (c *Catalog) AddProjectPacks(dir string) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		lower := strings.ToLower(name)
		switch {
		case strings.HasSuffix(lower, ".pack.yaml"):
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return err
			}
			spec, perr := ParsePackV2YAML(data)
			if perr != nil {
				return fmt.Errorf("project pack %s: %w", name, perr)
			}
			c.AddV2(spec, SourceProject)
		case strings.HasSuffix(name, ".md"):
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return err
			}
			if _, _, berr := ExtractPackV2Block(string(data)); berr != nil {
				return fmt.Errorf("project pack %s: malformed pack-v2 block: %w", name, berr)
			}
			c.Add(CatalogPack{ID: strings.ToLower(strings.TrimSuffix(name, ".md")), Content: string(data), Source: SourceProject})
		}
	}
	return nil
}

// SpecsV2 returns all registered v2 specs sorted by id.
func (c *Catalog) SpecsV2() []*PackSpecV2 {
	if c == nil || len(c.specs) == 0 {
		return nil
	}
	out := make([]*PackSpecV2, 0, len(c.specs))
	for _, s := range c.specs {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// SanitizeRulesFor merges declarative PackSanitizeV2 rules from every registered
// v2 spec whose match selectors cover filePath.
func (c *Catalog) SanitizeRulesFor(filePath string) PackSanitizeV2 {
	var merged PackSanitizeV2
	seenPat := map[string]bool{}
	seenMan := map[string]bool{}
	for _, spec := range c.SpecsV2() {
		if !spec.MatchPath(filePath) {
			continue
		}
		for _, p := range spec.Sanitize.TypeDeclPatterns {
			if !seenPat[p] {
				seenPat[p] = true
				merged.TypeDeclPatterns = append(merged.TypeDeclPatterns, p)
			}
		}
		if spec.Sanitize.InlineTypeImports {
			merged.InlineTypeImports = true
		}
		if spec.Sanitize.RejectLowercaseInjects {
			merged.RejectLowercaseInjects = true
		}
		if spec.Sanitize.StripHandlerLoopback {
			merged.StripHandlerLoopback = true
		}
		for _, m := range spec.Sanitize.ManifestBasenames {
			lm := strings.ToLower(m)
			if !seenMan[lm] {
				seenMan[lm] = true
				merged.ManifestBasenames = append(merged.ManifestBasenames, m)
			}
		}
	}
	return merged
}

// PackageIdentities returns all declared PackPackageIdentityV2 specs sorted by ecosystem.
func (c *Catalog) PackageIdentities() []PackPackageIdentityV2 {
	var out []PackPackageIdentityV2
	for _, spec := range c.SpecsV2() {
		if spec.PackageIdentity != nil && spec.PackageIdentity.PublisherPattern != "" {
			out = append(out, *spec.PackageIdentity)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ecosystem < out[j].Ecosystem })
	return out
}

func (c *Catalog) Get(id string) (CatalogPack, bool) {
	p, ok := c.packs[id]
	return p, ok
}

// Metas lists pack metadata sorted by id.
func (c *Catalog) Metas() []PackMeta {
	ids := c.ids()
	out := make([]PackMeta, 0, len(ids))
	for _, id := range ids {
		p := c.packs[id]
		out = append(out, PackMeta{ID: id, Type: "technology", Description: p.Description, AppliesWhen: p.Match})
	}
	return out
}

func (c *Catalog) ids() []string {
	ids := make([]string, 0, len(c.packs))
	for id := range c.packs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (c *Catalog) Known() map[string]bool {
	m := make(map[string]bool, len(c.packs))
	for id := range c.packs {
		m[id] = true
	}
	return m
}

// ForTech returns one pack per tech, in tech order, skipping unknown and duplicate ids.
func (c *Catalog) ForTech(tech []string) []CatalogPack {
	var out []CatalogPack
	seen := map[string]bool{}
	for _, t := range tech {
		t = strings.ToLower(strings.TrimSpace(t))
		if p, ok := c.packs[t]; ok && !seen[t] {
			seen[t] = true
			out = append(out, p)
		}
	}
	return out
}

// ComposeCatalog appends the packs to the core guide.
func ComposeCatalog(core string, packs []CatalogPack) string {
	parts := []string{core}
	for _, p := range packs {
		parts = append(parts, "\n---\n"+p.Content)
	}
	return strings.Join(parts, "\n")
}

// Refs lists the packs as id+version, sorted by id.
func Refs(packs []CatalogPack) []PackRef {
	out := make([]PackRef, 0, len(packs))
	for _, p := range packs {
		out = append(out, PackRef{ID: p.ID, Version: p.Version})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
